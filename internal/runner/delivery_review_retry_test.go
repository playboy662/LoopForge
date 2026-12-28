package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/httpapi"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestDeliveryReviewRunnerRetry(t *testing.T) {
	for _, mode := range []string{"lost", "missing", "conflict"} {
		t.Run(mode, func(t *testing.T) { testReviewRunnerRetry(t, mode) })
	}
}
func testReviewRunnerRetry(t *testing.T, mode string) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN", "boot-secret")
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
	st, err := repo.OpenTest()
	must(err)
	t.Cleanup(st.Close)
	e := engine.New(st, runtime.NewManager(t.TempDir()))
	h := httpapi.New(st, e, tracker.NewService(), "", "")
	var puts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/output-file") && strings.HasSuffix(r.URL.Query().Get("path"), "/product.json") && puts.Add(1) <= 3 {
			if mode != "lost" {
				http.Error(w, "no commit", 503)
				return
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != 200 {
				t.Errorf("expected committed upload, got %d", rec.Code)
			}
			if puts.Load() == 1 {
				conflict := r.Clone(r.Context())
				conflict.Body = io.NopCloser(strings.NewReader("conflict"))
				conflict.ContentLength = 8
				rejected := httptest.NewRecorder()
				h.ServeHTTP(rejected, conflict)
				if rejected.Code != http.StatusConflict {
					t.Errorf("conflicting duplicate returned %d", rejected.Code)
				}
			}
			t.Log("lost ACK, stored", rec.Code)
			http.Error(w, "lost ACK", 503)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	root := t.TempDir()
	d, err := New(Config{ExtraBinaries: artifactTestBinaries(root), ServerURL: server.URL, BootstrapToken: "boot-secret", StatePath: filepath.Join(t.TempDir(), "state.json"), Name: "lab", MaxConcurrency: 1, HeartbeatInterval: time.Second, LongPollTimeout: 2 * time.Second, DefaultWorkspaceRoot: root, DisableAutoUpdate: true})
	must(err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() { defer close(done); _ = d.Run(ctx) }()
	waitFor(t, 30*time.Second, "runner", d.wsOnline.Load)
	raw, err := os.ReadFile("../../migrations/seed/001_public_catalog.sql")
	must(err)
	var template repo.GenericTemplate
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "INSERT IGNORE INTO generic_templates ") || !strings.Contains(line, "VALUES ('"+repo.DeliveryProductID+"'") {
			continue
		}
		_, payload, ok := strings.Cut(line, "','{")
		if !ok {
			t.Fatal("missing product template")
		}
		payload, _, _ = strings.Cut(payload, "}',UTC_TIMESTAMP")
		must(json.Unmarshal([]byte(strings.NewReplacer(`\\`, `\`, `''`, `'`).Replace("{"+payload+"}")), &template))
	}
	src := template.Workflow
	var pack, clean, review domain.WorkflowNode
	for _, n := range src.Nodes {
		switch {
		case n.ReviewKind == "product":
			pack = n
		case n.ReviewCleanup != "":
			clean = n
		case n.ReviewSource != "":
			review = n
		}
	}
	if pack.ID != "review-pack" || clean.ID == "" || review.ID != "review" {
		t.Fatal("missing product review nodes")
	}
	design := domain.WorkflowNode{ID: "design", Type: "script", Name: "draft", ExecutionScope: "run", ScriptLanguage: "python", MaxAttempts: 1, Script: `import os
from pathlib import Path
r=Path("delivery/.lf-review")/os.environ["AGENTFLOW_RUN_ID"]/"product"
(r/"requirements").mkdir(parents=True,exist_ok=True)
(r/"prototypes").mkdir(parents=True,exist_ok=True)
v="V2" if os.environ.get("AGENTFLOW_NODE_FEEDBACK") else "V1"
(r/"requirements/a.md").write_text("KEEP-"+v)
(r/"prototypes/a.html").write_text("HTML-"+v+"A"*4500000)
(r/"prototypes/b.html").write_text("DROP-"+v+"B"*4500000)`}
	down := domain.WorkflowNode{ID: "down", Name: "downstream", Type: "script", ExecutionScope: "run", ScriptLanguage: "python", MaxAttempts: 1, Script: `import os,json
from pathlib import Path
f=json.loads(os.environ["AGENTFLOW_REVIEW_FILES"])
print("downstream",sorted(f))
assert len(f)==2 and Path("delivery/confirmed/requirements/a.md").read_text()=="KEEP-V2"
assert Path("delivery/confirmed/prototypes/a.html").read_text()=="HTML-V2"+"A"*4500000
assert not Path("delivery/confirmed/prototypes/b.html").exists()`}
	w := domain.WorkflowDefinition{ID: "lab", Name: "lab", Tags: src.Tags, SandboxProfileID: repo.TestNativeSandboxID, Nodes: []domain.WorkflowNode{design, pack, clean, review, down}}
	for i := 1; i < len(w.Nodes); i++ {
		w.Edges = append(w.Edges, domain.WorkflowEdge{Source: w.Nodes[i-1].ID, Target: w.Nodes[i].ID, When: "success"})
	}
	must(st.PutWorkflow(w))
	run, err := e.StartWithRepositoriesContext(w.ID, "", nil, domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1, ExecutionMode: domain.ExecutionModeRunner, ExecutionPinned: true, ExecutionRunnerID: st.Runners()[0].ID})
	must(err)
	id := run.ID
	inspect := func(stage string) domain.Run {
		var r domain.Run
		for i := 0; i < 400; i++ {
			r, _ = st.RunState(id)
			if r.Status == "failed" || r.Status == "succeeded" || r.Status == "waiting" && r.Nodes["review"].Status == "waiting_approval" {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		var blobs, chunks int64
		must(st.DB.Table("run_artifact_blobs").Where("run_id=?", id).Count(&blobs).Error)
		must(st.DB.Table("run_artifact_blob_chunks").Where("run_id=?", id).Count(&chunks).Error)
		var files []string
		filepath.Walk(root, func(p string, f os.FileInfo, err error) error {
			if err == nil && !f.IsDir() && strings.Contains(p, "delivery/") {
				files = append(files, strings.TrimPrefix(p, root))
			}
			return nil
		})
		if r.Status == "waiting" && len(files) != 0 {
			t.Fatal("review staging not cleared")
		}
		if r.Status == "succeeded" && (len(files) != 2 || blobs != 1 || chunks != 2) {
			t.Fatal("unexpected retained files", files, blobs, chunks)
		}
		t.Log(stage, r.Status, "arts", len(r.Artifacts), "blobs", blobs, "chunks", chunks, "files", files)
		for k, n := range r.Nodes {
			if n.Error != "" {
				t.Log(k, n.Error)
			}
		}
		return r
	}
	r := inspect("first upload")
	if puts.Load() != 3 {
		t.Fatalf("expected 3 transport attempts, got %d", puts.Load())
	}
	if mode == "lost" && r.Status != "waiting" {
		t.Fatal("lost ACK unrecovered")
	}
	if mode != "lost" {
		if r.Status != "failed" || r.Nodes["review-pack"].ReviewRetryTask == "" {
			t.Fatal("missing retry receipt")
		}
		if mode == "conflict" {
			must(os.WriteFile(filepath.Join(root, "runs", id, "workspace", "delivery", ".lf-review", id, "product", "requirements", "a.md"), []byte("conflict"), 0600))
		}
		must(e.Retry(id, "review-pack", "technical retry", ""))
		r = inspect("retried")
		if mode == "conflict" {
			var blobs int64
			must(st.DB.Table("run_artifact_blobs").Where("run_id=?", id).Count(&blobs).Error)
			if r.Status != "failed" || blobs != 0 {
				t.Fatal("conflicting approval or stale upload")
			}
			return
		}
	}
	choice := func(r domain.Run) engine.NodeExpectation {
		n := r.Nodes["review"]
		b := r.Nodes["review-pack"].ReviewBatch
		if b == nil {
			t.Fatal("no batch")
		}
		c := &domain.ReviewChoice{Digest: b.Digest}
		for _, a := range r.Artifacts {
			if strings.HasPrefix(a.Path, "delivery/confirmed/") && !strings.Contains(a.Path, "b.html") {
				c.Files = append(c.Files, domain.ReviewFile{ID: a.ID, SHA256: a.SHA256})
			}
		}
		return engine.NodeExpectation{NodeID: n.NodeID, Status: n.Status, Attempt: n.Attempt, ReworkCount: n.ReworkCount, Review: c}
	}
	old := choice(r)
	prev := r.Artifacts
	must(e.RejectBy(1, id, domain.RejectRequest{NodeID: "review", TargetID: "design", Reason: "second round"}, old))
	r = inspect("round2")
	next := choice(r)
	if e.ApproveBy(1, id, "review", "", old) == nil {
		t.Fatal("stale approval")
	}
	must(e.ApproveBy(1, id, "review", "", next))
	final := inspect("final")
	for _, a := range append(prev, r.Artifacts...) {
		resp, err := http.Get(server.URL + "/api/runs/" + id + "/artifacts/" + a.ID + "?download=1")
		must(err)
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		must(err)
		if strings.HasPrefix(a.Path, "delivery/confirmed/") {
			if a.Attempt != r.Nodes["review-pack"].Attempt || strings.HasSuffix(a.Path, "b.html") {
				if resp.StatusCode != 404 {
					t.Fatal("old link accessible")
				}
			} else if resp.StatusCode != 200 || string(body) != a.Content {
				t.Fatal("selected bytes changed")
			}
		}
		t.Log("link", a.Attempt, a.Path, resp.StatusCode, len(body), "exact", string(body) == a.Content)
	}
	for _, task := range st.RunnerTasks() {
		b, _ := json.Marshal(task)
		if bytes.Contains(b, []byte("DROP-V1")) || bytes.Contains(b, []byte("DROP-V2")) {
			t.Fatal("task contains excluded bytes", task.NodeID)
		}
	}
	var count int64
	must(st.DB.Raw("select count(*) from run_artifact_blobs b where b.run_id=? and not exists(select 1 from run_artifacts a where a.run_id=b.run_id and a.blob_id=b.id)", id).Scan(&count).Error)
	if count != 0 {
		t.Fatal("ORPHANS", count)
	}
	t.Log("orphan blobs", count)
	must(st.DB.Raw("select count(*) from run_artifact_blob_chunks c where c.run_id=? and not exists(select 1 from run_artifacts a where a.run_id=c.run_id and a.blob_id=c.blob_id)", id).Scan(&count).Error)
	if count != 0 {
		t.Fatal("orphan chunks")
	}
	t.Log("orphan chunks", count)
	if final.Status != "succeeded" {
		t.Fatal("terminal", final.Status)
	}
}
