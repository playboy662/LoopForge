package engine

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeliveryReviewHandoff(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	r := domain.Run{ID: "run-review", WorkflowID: "product", Status: "waiting", Nodes: map[string]*domain.NodeRun{"pack": {NodeID: "pack", Status: "succeeded", Attempt: 2}}}
	rel := reviewPackagePath(r.ID, "product")
	node := domain.WorkflowNode{ID: "pack", Type: "script", ReviewKind: "product", ArtifactOutputs: []domain.ArtifactContract{{Path: rel}}}
	r.WorkflowSnapshot = domain.WorkflowDefinition{ID: "product", Tags: []string{"delivery-review-v1"}, Nodes: []domain.WorkflowNode{node}}
	var files []map[string]string
	for _, name := range []string{"requirements/仓库.md", "prototypes/仓库/index.html", "prototypes/库位/index.html"} {
		body := "仓库规则"
		if strings.HasSuffix(name, ".html") {
			body = "<button>新增仓库</button>"
		}
		if len(files) == 2 {
			body += strings.Repeat(" ", domain.MaxInlineRunnerArtifactBytes)
		}
		files = append(files, map[string]string{"path": name, "content": body, "sha256": sha256Hex([]byte(body))})
	}
	raw, _ := json.Marshal(map[string]any{"run": r.ID, "kind": "product", "files": files})
	if err = st.PutRun(r); err != nil {
		t.Fatal(err)
	}
	b, err := st.SaveArtifactBlob(ctx, r.ID, domain.RunnerOutputBlobID("task-review", rel), bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	out := newReportedOutputs(nil)
	out.transfer = true
	out.blobs[rel] = b
	out.openBlob = func(id string) (io.ReadCloser, error) {
		_, body, err := st.OpenArtifactBlob(ctx, r.ID, id)
		return body, err
	}
	arts, batch, transfer, err := readReviewBatch(r, node, out)
	if err != nil {
		t.Fatal(err)
	}
	r.Nodes["pack"].ReviewBatch = batch
	r.Artifacts = arts
	r.DiscardTransfer = transfer
	if err = st.PutRun(r); err != nil {
		t.Fatal(err)
	}
	if _, err = st.ArtifactBlob(ctx, r.ID, b.ID); err == nil {
		t.Fatal("transport retained")
	}
	r, ok := st.RunState(r.ID)
	if !ok || len(currentNodeArtifacts(r)) != 0 {
		t.Fatal("draft escaped")
	}
	if _, err = checkReviewReceipt(r, "pack"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []*domain.ReviewChoice{nil, {Digest: "old", Files: batch.Files}, {Digest: batch.Digest, Files: batch.Files[:1]}, {Digest: batch.Digest, Files: []domain.ReviewFile{{ID: "unknown"}}}} {
		if decideReview(&r, "pack", bad) == nil {
			t.Fatal("unsafe selection")
		}
	}
	old, ok := st.Artifact(r.ID, arts[2].ID)
	if !ok || old.Size <= domain.MaxInlineRunnerArtifactBytes {
		t.Fatal("missing chunked file")
	}
	if err = decideReview(&r, "pack", &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files[:2]}); err != nil {
		t.Fatal(err)
	}
	if err = st.PutRunAtRevision(r, r.Revision); err != nil {
		t.Fatal(err)
	}
	if _, ok = st.Artifact(r.ID, old.ID); ok {
		t.Fatal("old link accessible")
	}
	if _, err = st.ArtifactBlob(ctx, r.ID, old.ID); err == nil {
		t.Fatal("old chunks accessible")
	}
	r, ok = st.RunState(r.ID)
	if !ok || len(currentNodeArtifacts(r)) != 2 {
		t.Fatal("selection lost")
	}
	if _, err = checkReviewReceipt(r, "pack"); err != nil {
		t.Fatal(err)
	}
	e := New(st, nil)
	now := time.Now()
	if err := st.DB.Create(&repo.WorkspaceCheckpoint{RunID: r.ID, SavedAt: &now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := validateConfirmedInputs(r); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	if err := e.restoreLocalArchivedOutputs(ctx, workspace, r, "handoff"); err != nil {
		t.Fatal(err)
	}
	inputs := e.runnerArchivedInputs(r, "handoff")
	if len(inputs) != 2 {
		t.Fatalf("restored %d", len(inputs))
	}
	for _, f := range inputs {
		body, err := os.ReadFile(filepath.Join(workspace, f.Path))
		if err != nil || sha256Hex(body) != f.SHA256 || !f.Restore || !f.VerifyExisting || !strings.HasPrefix(f.Path, "delivery/confirmed/") {
			t.Fatal(f.Path, err)
		}
	}
	name := filepath.Join(workspace, inputs[0].Path)
	if err := os.WriteFile(name, []byte("conflict"), 0600); err != nil {
		t.Fatal(err)
	}
	if e.restoreLocalArchivedOutputs(ctx, workspace, r, "handoff") == nil {
		t.Fatal("conflicting checkpoint accepted")
	}
	if got, _ := os.ReadFile(name); string(got) != "conflict" {
		t.Fatal("user edit replaced")
	}
	if discardReviewDrafts(&r, map[string]bool{"pack": true}) == nil {
		t.Fatal("overwrote confirmed batch")
	}
}
func TestDeliveryReviewScope(t *testing.T) {
	if reviewComplete("technical", true, nil) != nil || reviewComplete("technical", false, nil) == nil {
		t.Fatal("empty technical gate")
	}
	for _, p := range []string{"sql/../secret.sql", "sql/report.md", "sql/a.sql.md", "technical/../x.md", "sql/a\\b.sql"} {
		if reviewPath("technical", p) {
			t.Fatal(p)
		}
	}
	a := newArtifact("r", "n", 1, "sql", "delivery/confirmed/sql/warehouse.sql", "text/plain", []byte("CREATE TABLE warehouse (id int);"))
	if reviewComplete("technical", false, []domain.Artifact{a}) != nil || reviewComplete("technical", true, []domain.Artifact{a}) == nil {
		t.Fatal("SQL scope")
	}
	a.Content = "changed"
	if reviewComplete("technical", false, []domain.Artifact{a}) == nil {
		t.Fatal("changed SQL")
	}
}

func TestDeliveryReviewRejectThenReapprove(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := New(st, nil)
	e.executeRuns = false
	w := domain.WorkflowDefinition{ID: "review", Tags: []string{"delivery-review-v1"}, Nodes: []domain.WorkflowNode{{ID: "design", Type: "agent"}, {ID: "pack", Type: "script", ReviewKind: "product"}, {ID: "clean", Type: "script", ReviewCleanup: "pack"}, {ID: "review", Type: "approval", ReviewSource: "pack", RejectTo: "design"}}}
	for i := 1; i < len(w.Nodes); i++ {
		w.Edges = append(w.Edges, domain.WorkflowEdge{Source: w.Nodes[i-1].ID, Target: w.Nodes[i].ID, When: "success"})
	}
	r := domain.Run{ID: "review-run", WorkflowID: w.ID, WorkflowSnapshot: w, Nodes: map[string]*domain.NodeRun{}}
	seed := func(attempt int) NodeExpectation {
		r.Status = "waiting"
		for _, n := range w.Nodes {
			r.Nodes[n.ID] = &domain.NodeRun{NodeID: n.ID, Attempt: attempt, Status: "succeeded"}
		}
		r.Nodes["review"].Status = "waiting_approval"
		refs := []domain.ReviewFile{}
		for _, path := range []string{"requirements/仓库.md", "prototypes/仓库.html"} {
			a := newArtifact(r.ID, "pack", attempt, "review-"+sha256Hex([]byte(path)), "delivery/confirmed/"+path, "text/plain", []byte("same bytes"))
			r.Artifacts = append(r.Artifacts, a)
			refs = append(refs, domain.ReviewFile{ID: a.ID, SHA256: a.SHA256})
		}
		r.Nodes["pack"].ReviewBatch = &domain.ReviewBatch{Digest: "same", Kind: "product", Files: refs}
		if err := st.PutRun(r); err != nil {
			t.Fatal(err)
		}
		return NodeExpectation{NodeID: "review", Attempt: attempt, Status: "waiting_approval", Review: &domain.ReviewChoice{Digest: "same", Files: refs}}
	}
	old := seed(1)
	if err = e.Approve(r.ID, "review", "", old); err == nil {
		t.Fatal("anonymous approval")
	}
	if err = e.RejectBy(1, r.ID, domain.RejectRequest{NodeID: "review", TargetID: "design", Reason: "修改编号规则"}, old); err != nil {
		t.Fatal(err)
	}
	r, _ = st.RunState(r.ID)
	if len(r.Artifacts) != 0 {
		t.Fatal("rejected draft retained")
	}
	fresh := seed(2)
	if err = e.ApproveBy(1, r.ID, "review", "", old); err == nil {
		t.Fatal("stale round approved")
	}
	old.Attempt = 2
	if err = e.ApproveBy(1, r.ID, "review", "", old); err == nil {
		t.Fatal("same path and bytes replaced identity")
	}
	if err = e.ApproveBy(1, r.ID, "review", "", fresh); err != nil {
		t.Fatal(err)
	}
	r, _ = st.RunState(r.ID)
	if len(r.Artifacts) != 2 || !r.Nodes["pack"].ReviewBatch.Accepted {
		t.Fatal("approved content mismatch")
	}
	imported, err := importChildArtifacts("parent", domain.WorkflowNode{ID: "product"}, 1, r)
	if err != nil || len(imported) != 2 || imported[0].SHA256 != r.Artifacts[0].SHA256 {
		t.Fatal("00 import", err)
	}
}

func TestDeliveryTechnicalReviewPaths(t *testing.T) {
	w := domain.WorkflowDefinition{ID: repo.DeliveryArchitectureID, Tags: []string{"delivery-review-v1"}}
	r := domain.Run{ID: "run-review", WorkflowSnapshot: w, Nodes: map[string]*domain.NodeRun{"lock": {Attempt: 1}}}
	prompt := renderPromptSpec(w, domain.WorkflowNode{ID: "architecture", Type: "agent"}, "review", r)
	for _, name := range []string{"delivery/.lf-review/run-review/technical/technical/", "delivery/confirmed/technical/", "delivery/confirmed/sql/"} {
		if !strings.Contains(prompt, name) {
			t.Fatalf("missing %s in %s", name, prompt)
		}
	}
	rel := reviewPackagePath(r.ID, "technical")
	n := domain.WorkflowNode{ID: "lock", Type: "script", ReviewKind: "technical", ArtifactOutputs: []domain.ArtifactContract{{Name: "review-package", Path: rel, Required: true}}}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(rel)), 0700); err != nil {
		t.Fatal(err)
	}
	type member struct{ Path, Content, SHA256 string }
	file := func(p, c string) member { return member{p, c, sha256Hex([]byte(c))} }
	sql := file("sql/module/schema.sql", "SELECT 1;")
	for _, tc := range []struct {
		doc  member
		want string
	}{
		{file("architecture/module/architecture.md", "design"), "路径不符合"},
		{file("technical/.draft/file.md", "design"), "路径不符合"},
		{file("sql/MODULE/schema.sql", "other"), "路径重复"},
		{member{"technical/module/architecture.md", "changed", sql.SHA256}, "摘要不匹配"},
		{file("technical/module/architecture.md", "a\x00b"), "空字节"},
		{file("technical/module/architecture.md", "design"), ""},
	} {
		raw, err := json.Marshal(map[string]any{"run": r.ID, "kind": "technical", "noDatabaseChange": false, "files": []member{sql, tc.doc}})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(root, rel), raw, 0600); err != nil {
			t.Fatal(err)
		}
		a, b, _, err := readReviewBatch(r, n, workspaceOutputs(root))
		if tc.want != "" {
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), tc.doc.Path) || b != nil || len(a) != 0 {
				t.Fatalf("expected atomic rejection for %q, got %v", tc.doc.Path, err)
			}
		} else if err != nil || b == nil || b.Accepted || len(a) != 2 || a[1].Path != "delivery/confirmed/"+tc.doc.Path || a[1].SHA256 != tc.doc.SHA256 || a[0].SHA256 != sql.SHA256 {
			t.Fatalf("bad receipt: %v", err)
		}
	}
}
