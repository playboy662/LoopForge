package repo

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"github.com/minio/minio-go/v7"
	"gorm.io/gorm"
)

func TestFileStorageDefaults(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	if v, err := s.FileStorage(ctx); err != nil || v != (FileStorageView{}) {
		t.Fatal(v, err)
	}
	for _, a := range []string{"ftp://host", "http://user:pw@minio", "https://host/path", "https://host?query", "https://host#frag", "http://127.0.0.1", "https://[::1]", "http://169.254.169.254", "http://8.8.8.8", "https://host:99999"} {
		if _, err := fileEndpoint(a, "test-bucket"); err == nil {
			t.Fatal("invalid endpoint", a)
		}
	}
	if _, err := s.ConfigureFileStorage(ctx, FileStorageInput{Endpoint: "https://example.invalid", Bucket: "bucket"}, false); !errors.Is(err, ErrFileSettings) {
		t.Fatal("missing credentials")
	}
	s.SetCredentialKeyring(nil)
	if _, err := s.ConfigureFileStorage(ctx, FileStorageInput{"https://example.invalid", "bucket", "key", "value"}, false); !errors.Is(err, ErrFileStorage) {
		t.Fatal("missing encryption")
	}
	if err := s.DB.Create(&platformSettingsRow{ID: activeFiles, Payload: []byte("null")}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveArtifactBlob(ctx, "r", "b", strings.NewReader("data")); !errors.Is(err, ErrFileStorage) {
		t.Fatal("corrupt setting silently fell back")
	}
}

// Opt in only with a disposable MinIO and (optionally) an empty test MySQL.
// Unique fixture buckets belong to the test server, never to the admin API.
func TestFileStorageMinIO(t *testing.T) {
	endpoint := os.Getenv("LOOPFORGE_TEST_MINIO_ENDPOINT")
	if endpoint == "" {
		t.Skip("isolated MinIO required")
	}
	for _, name := range []string{"sqlite", "mysql"} {
		t.Run(name, func(t *testing.T) {
			var s *Store
			var err error
			if name == "mysql" {
				dsn := os.Getenv("AGENTFLOW_TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("isolated MySQL required")
				}
				s, err = Open(dsn)
				if err != nil {
					t.Fatal("isolated mysql unavailable")
				}
			} else {
				s, err = OpenTest()
			}
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			s.SetCredentialKeyring(testCredentialKeyring)
			testFiles(t, s, endpoint)
		})
	}
}

func testFiles(t *testing.T, s *Store, endpoint string) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	a := FileStorageInput{endpoint, "test-" + fileID(), os.Getenv("MINIO_ROOT_USER"), os.Getenv("MINIO_ROOT_PASSWORD")}
	b := a
	b.Bucket = "test-" + fileID()
	client, e := fileClient(a)
	must(e)
	for _, in := range []FileStorageInput{a, b} {
		must(client.MakeBucket(ctx, in.Bucket, minio.MakeBucketOptions{}))
	}
	count := func(bucket string) int {
		n := 0
		for obj := range client.ListObjects(ctx, bucket, minio.ListObjectsOptions{Recursive: true}) {
			must(obj.Err)
			n++
		}
		return n
	}
	if v, e := s.FileStorage(ctx); e != nil || v.Enabled {
		t.Fatal("expected isolated empty settings")
	}
	defer s.DisableFileStorage(ctx)
	prefix := fileID()
	issue := domain.Issue{ID: prefix + "i", ProjectID: "platform", Title: "file storage"}
	att := IssueAttachment{ID: "file", Kind: "file", Name: "a.txt", Data: []byte("legacy")}
	must(s.CreateIssueWithAssets(issue, nil, []IssueAttachment{att}))
	run := func(id string) domain.Run {
		return domain.Run{ID: prefix + id, Status: "succeeded", Nodes: map[string]*domain.NodeRun{}, ExecutionContext: domain.TelemetryContext{IssueID: issue.ID}}
	}
	old := run("old")
	old.Artifacts = []domain.Artifact{{ID: "note", Name: "note", Content: "legacy"}}
	must(s.PutRun(old))
	large := bytes.Repeat([]byte("old"), 2<<20)
	_, e = s.SaveArtifactBlob(ctx, old.ID, "legacy", bytes.NewReader(large))
	must(e)
	now := time.Now().UTC().Truncate(time.Millisecond)
	lease, e := s.BeginWorkspaceUse(old.ID, now)
	must(e)
	must(s.SaveWorkspaceCheckpointStream(old.ID, lease, now, bytes.NewReader(large)))
	_, e = s.ConfigureFileStorage(ctx, a, true)
	must(e)
	if v, e := s.FileStorage(ctx); e != nil || v.Enabled || count(a.Bucket) != 0 {
		t.Fatal("test persisted settings or body")
	}
	configure := func(in FileStorageInput) {
		v, e := s.ConfigureFileStorage(ctx, in, false)
		must(e)
		if !v.Enabled || !v.CredentialsConfigured || v.Bucket != in.Bucket {
			t.Fatal("inactive")
		}
	}
	configure(a)
	reuse := FileStorageInput{Endpoint: endpoint, Bucket: a.Bucket}
	configure(reuse)
	for _, change := range []FileStorageInput{{Endpoint: endpoint, Bucket: b.Bucket}, {Endpoint: "https://example.invalid", Bucket: a.Bucket}, {Endpoint: endpoint, Bucket: a.Bucket, SecretKey: "other"}} {
		if _, e = s.ConfigureFileStorage(ctx, change, true); !errors.Is(e, ErrFileSettings) {
			t.Fatal("unsafe reuse")
		}
	}
	var settings []platformSettingsRow
	must(s.DB.Where("id LIKE ?", activeFiles+"%").Find(&settings).Error)
	for _, row := range settings {
		if bytes.Contains(row.Payload, []byte(a.SecretKey)) || bytes.Contains(row.Payload, []byte(a.AccessKey)) {
			t.Fatal("unsealed key")
		}
	}
	read := func(runID, id string, want []byte) {
		_, body, e := s.OpenArtifactContent(ctx, runID, id)
		must(e)
		defer body.Close()
		value, e := io.ReadAll(body)
		must(e)
		if !bytes.Equal(value, want) {
			t.Fatal("artifact body")
		}
	}
	read(old.ID, "note", []byte("legacy"))
	_, src, e := s.OpenArtifactBlob(ctx, old.ID, "legacy")
	must(e)
	data, e := io.ReadAll(src)
	src.Close()
	must(e)
	if !bytes.Equal(data, large) {
		t.Fatal("legacy chunks")
	}
	archive := func(want []byte) {
		v, e := s.WorkspaceCheckpointArchive(old.ID)
		must(e)
		if !bytes.Equal(v, want) {
			t.Fatal("snapshot")
		}
	}
	archive(large)
	img := IssueImage{ID: "image", Name: "test.png", MediaType: "image/png", Data: []byte("image")}
	second := domain.Issue{ID: prefix + "j", ProjectID: "platform", Title: "image"}
	if s.CreateIssueWithImages(second, []IssueImage{img, img}) == nil || count(a.Bucket) != 0 {
		t.Fatal("failed issue leaked object")
	}
	must(s.CreateIssueWithImages(second, []IssueImage{img}))
	im, e := s.IssueImage(second.ID, img.ID)
	must(e)
	if string(im.Data) != "image" {
		t.Fatal("image")
	}
	_, e = s.AddIssueAttachments(issue.ID, []IssueAttachment{{ID: "new", Name: "n", Data: []byte("latest")}}, 10, 1024)
	must(e)
	main := run("main")
	main.Artifacts = []domain.Artifact{{ID: "a", Name: "a", Content: "text"}, {ID: "b", Name: "b", Content: string(large)}}
	must(s.PutRun(main))
	child := run("child")
	child.ExecutionContext.ParentRunID = main.ID
	must(s.PutRun(child))
	_, e = s.DeleteIssueAttachment(issue.ID, "new")
	must(e)
	checkAsset := func(id string) {
		a, e := s.RunIssueAsset(id, "new", false)
		must(e)
		if string(a.Data) != "latest" {
			t.Fatal("copy")
		}
	}
	checkAsset(child.ID)
	for _, table := range []string{"run_issue_assets", "run_artifact_blobs"} {
		var n int64
		must(s.DB.Table(table).Where("run_id = ? AND object_id <> ''", main.ID).Count(&n).Error)
		if n != 2 {
			t.Fatalf("%s remote count %d", table, n)
		}
	}
	var n int64
	must(s.DB.Model(&runArtifactBlobChunk{}).Where("run_id = ?", main.ID).Count(&n).Error)
	if n != 0 {
		t.Fatal("redundant chunks")
	}
	must(s.DB.Model(&runArtifactRow{}).Where("run_id = ? AND content <> ''", main.ID).Count(&n).Error)
	if n != 0 {
		t.Fatal("redundant inline body")
	}
	read(main.ID, "a", []byte("text"))
	read(main.ID, "b", large)
	if art, ok := s.Artifact(main.ID, "b"); !ok || art.Content != string(large) || art.BlobID != "" {
		t.Fatal("hydrate")
	}
	// Even a same-size replacement must fail a digest check. A missing
	// remote body must not be interpreted as an empty SQL value.
	var ref runArtifactBlobRow
	must(s.DB.Where("run_id = ? AND id = ?", main.ID, "a").Take(&ref).Error)
	o, e := lookupObject(s.DB, ref.ObjectID, 10)
	must(e)
	replace := func(value string) {
		_, e = client.PutObject(ctx, a.Bucket, o.key(), strings.NewReader(value), int64(len(value)), minio.PutObjectOptions{})
		must(e)
	}
	replace("fake")
	_, body, e := s.OpenArtifactContent(ctx, main.ID, "a")
	must(e)
	_, e = io.ReadAll(body)
	body.Close()
	if !errors.Is(e, ErrFileStorage) {
		t.Fatal("digest mismatch accepted")
	}
	must(client.RemoveObject(ctx, a.Bucket, o.key(), minio.RemoveObjectOptions{}))
	if _, _, e = s.OpenArtifactContent(ctx, main.ID, "a"); !errors.Is(e, ErrFileStorage) {
		t.Fatal("missing object accepted")
	}
	replace("text")
	mr := run("mr")
	mr.Artifacts = []domain.Artifact{{ID: prefix + "mr", Name: "mr-body", NodeID: "mr", Content: "nonindexed body https://git.example.com/org/repo/merge_requests/286"}}
	must(s.PutRun(mr))
	if !strings.Contains(s.DeliveryRepo.mrTextsByRun([]domain.Run{mr})[mr.ID], "286") {
		t.Fatal("MR index")
	}
	if refs, e := s.AnalyticsRepo.businessDeliveryMRs([]domain.Run{mr}); e != nil || len(refs[mr.ID]) != 1 {
		t.Fatal("MR analytics", e)
	}
	must(s.DiscoverMRDeliveryStatesFromArtifacts())
	must(s.DeleteRun(mr.ID))
	before := count(a.Bucket)
	review := run("review")
	review.ExecutionContext.IssueID = ""
	review.Artifacts = []domain.Artifact{{ID: prefix + "rv", Name: "review-file", Path: "delivery/confirmed/test.txt", Content: "review"}}
	must(s.PutRun(review))
	if count(a.Bucket) != before+1 {
		t.Fatal("review file missing")
	}
	review.DiscardReviewIDs = []string{review.Artifacts[0].ID}
	review.Artifacts = nil
	must(s.PutRun(review))
	if count(a.Bucket) != before {
		t.Fatal("discarded review object remains")
	}
	must(s.DeleteRun(review.ID))
	if _, e = s.SaveArtifactBlob(ctx, main.ID, "retry", io.MultiReader(bytes.NewReader(large), interruptedArtifactBody{})); e == nil || count(a.Bucket) != before {
		t.Fatal("partial upload")
	}
	first, e := s.SaveArtifactBlob(ctx, main.ID, "retry", bytes.NewReader(large))
	must(e)
	repeat, e := s.SaveArtifactBlob(ctx, main.ID, "retry", strings.NewReader("other"))
	must(e)
	if first != repeat || count(a.Bucket) != before+1 {
		t.Fatal("idempotence")
	}
	must(s.SaveWorkspaceCheckpoint(old.ID, lease, now, []byte("small")))
	archive([]byte("small"))
	db, e := s.DB.DB()
	must(e)
	for _, committed := range []bool{false, true} {
		func() {
			pool := &checkpointCommitFaultPool{DB: db, committed: committed, inject: true}
			st, conf := s.DB.Statement.ConnPool, s.DB.Config.ConnPool
			s.DB.Statement.ConnPool, s.DB.Config.ConnPool = pool, pool
			defer func() { s.DB.Statement.ConnPool, s.DB.Config.ConnPool = st, conf }()
			if err := s.SaveWorkspaceCheckpointStream(old.ID, lease, now, strings.NewReader("published")); !errors.Is(err, errCheckpointCommitReply) || pool.inject {
				t.Fatal("commit fault missing", err)
			}
		}()
		if committed {
			archive([]byte("published"))
		} else {
			archive([]byte("small"))
		}
	}
	snapshot := bytes.Repeat([]byte("abcdef"), 3<<20)
	must(s.SaveWorkspaceCheckpointStream(old.ID, lease, now, bytes.NewReader(snapshot)))
	archive(snapshot)
	if err := s.SaveWorkspaceCheckpointStream(old.ID, "stale", now, strings.NewReader("bad")); !errors.Is(err, ErrWorkspaceInUse) {
		t.Fatal("lease")
	}
	archive(snapshot)
	if e := s.SaveWorkspaceCheckpointStream(old.ID, lease, now, &checkpointFailingReader{remaining: 10 << 20}); e == nil {
		t.Fatal("partial snapshot committed")
	}
	archive(snapshot)
	configure(b)
	fresh := run("fresh")
	fresh.ExecutionContext.ParentRunID = child.ID
	must(s.PutRun(fresh))
	checkAsset(fresh.ID)
	if count(b.Bucket) != 2 {
		t.Fatal("new run copy did not switch buckets")
	}
	must(s.DeleteRun(fresh.ID))
	read(main.ID, "b", large)
	archive(snapshot)
	must(s.FinishWorkspaceUse(old.ID, lease, now, []byte("last"), ""))
	archive([]byte("last"))
	if count(b.Bucket) != 1 {
		t.Fatal("bucket switch")
	}
	s.SetCredentialKeyring(nil)
	if _, _, e := s.OpenArtifactContent(ctx, main.ID, "a"); !errors.Is(e, ErrFileStorage) {
		t.Fatal("key failure")
	}
	if _, e := s.SaveArtifactBlob(ctx, main.ID, "lost", strings.NewReader("test")); !errors.Is(e, ErrFileStorage) {
		t.Fatal("silent fallback")
	}
	s.SetCredentialKeyring(testCredentialKeyring)
	if _, e = s.ArtifactBlob(ctx, main.ID, "lost"); !errors.Is(e, gorm.ErrRecordNotFound) {
		t.Fatal("manifest committed on failure")
	}
	pending := run("pending")
	pending.ExecutionContext.IssueID = ""
	pending.Artifacts = []domain.Artifact{{ID: prefix + "pending", Name: "tmp", Content: "tmp"}}
	must(s.PutRun(pending))
	s.SetCredentialKeyring(nil)
	must(s.DeleteRun(pending.ID))
	must(s.DB.Model(&fileObjectRow{}).Where("refs = 0").Count(&n).Error)
	if n == 0 {
		t.Fatal("deletion not retained")
	}
	s.SetCredentialKeyring(testCredentialKeyring)
	must(s.DisableFileStorage(ctx))
	archive([]byte("last"))
	read(main.ID, "a", []byte("text"))
	after := run("db")
	after.Artifacts = []domain.Artifact{{ID: "c", Name: "c", Content: "db"}}
	must(s.PutRun(after))
	read(after.ID, "c", []byte("db"))
	var stored runArtifactRow
	must(s.DB.Where("run_id = ?", after.ID).Take(&stored).Error)
	if stored.Content != "db" || stored.BlobID != "" {
		t.Fatal("database path")
	}
	must(s.DeleteRun(main.ID))
	checkAsset(child.ID)
	must(s.DeleteRun(child.ID))
	must(s.DeleteRun(old.ID))
	must(s.DeleteRun(after.ID))
	must(s.DeleteIssue(second.ID))
	must(s.DeleteIssue(issue.ID))
	if count(a.Bucket) != 0 || count(b.Bucket) != 0 {
		t.Fatal("objects remain after last reference")
	}
	t.Log("legacy, remote, multipart, recovery, leases, rollback, references and cleanup verified")
}
