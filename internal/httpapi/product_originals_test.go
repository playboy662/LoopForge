package httpapi

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestOriginalRestrictedReviewer(t *testing.T) {
	f := newApproverFixture(t)
	const pid = "approver-project"
	w := domain.WorkflowDefinition{ID: "private-product", ProjectID: pid, Tags: []string{"product-originals-v1"}}
	now := time.Now().UTC()
	r := domain.Run{ID: "run-original", Status: "waiting", CreatedAt: now, UpdatedAt: now, WorkflowID: w.ID, Nodes: map[string]*domain.NodeRun{}, ExecutionContext: domain.TelemetryContext{ProjectID: pid, IssueID: "sample", ResponsibleUserID: f.owner.ID}}
	prev := ""
	for _, id := range []string{"start", "product-stage", "ui", "product-check", "product-approval"} {
		n := domain.WorkflowNode{ID: id, Type: "agent"}
		r.Nodes[id] = &domain.NodeRun{NodeID: id, Status: "succeeded", Attempt: 2}
		if id == "product-approval" {
			n.Type = "approval"
			n.ReviewSource = "product-check"
			n.Approvers = &domain.NodeApprovers{UserIDs: []int64{f.designated.ID}}
			r.Nodes[id].Status = "waiting_approval"
		}
		if prev != "" {
			w.Edges = append(w.Edges, domain.WorkflowEdge{Source: prev, Target: id, When: "success"})
		}
		prev = id
		w.Nodes = append(w.Nodes, n)
	}
	r.WorkflowSnapshot = w
	batch := &domain.ReviewBatch{Kind: "product-originals"}
	keys := []any{r.ID, r.WorkflowID, pid, "sample", "", r.ID, 2, 2}
	for i, spec := range [][4]string{
		{"start", "flow", "flow.json", "application/json"},
		{"product-stage", "product-evidence", "draft/product.json", "application/json"},
		{"ui", "ui-evidence", "draft/ui.json", "application/json"},
		{"product-stage", "product", "draft/product/PRD.md", "text/markdown"},
		{"ui", "prototype", "draft/prototype/index.html", "text/html"},
	} {
		body := fmt.Sprintf("%d", i)
		a := domain.Artifact{ID: "doc-" + body, RunID: r.ID, NodeID: spec[0], Attempt: 2, Name: spec[1], Path: ".loopforge-delivery/" + spec[2], MediaType: spec[3], Content: body, Size: 1, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
		keys = append(keys, a.NodeID, a.Attempt, a.ID, a.SHA256)
		r.Artifacts = append(r.Artifacts, a)
		if i >= 3 {
			batch.Files = append(batch.Files, domain.ReviewFile{ID: a.ID, SHA256: a.SHA256})
		}
	}
	raw, _ := json.Marshal(keys)
	batch.Digest = fmt.Sprintf("%x", sha256.Sum256(raw))
	r.Nodes["product-check"].ReviewBatch = batch
	if err := f.store.PutRun(r); err != nil {
		t.Fatal(err)
	}
	pending := requestJSONAuthed[[]domain.Run](t, f.api, f.designated, http.MethodGet, "/api/approvals/pending", nil, 200)
	if len(pending) != 1 || len(pending[0].Artifacts) != 2 || pending[0].Nodes["product-check"].ReviewBatch.Digest != batch.Digest {
		t.Fatalf("receipt unavailable %+v", pending)
	}
	for _, a := range pending[0].Artifacts {
		if a.Content != "" || pending[0].Nodes[a.NodeID].Attempt != a.Attempt {
			t.Fatal("leaked body or wrong attempt")
		}
		path := "/api/runs/" + r.ID + "/artifacts/" + a.ID
		requestJSONAuthed[int](t, f.api, f.designated, http.MethodGet, path, nil, 200)
		requestJSONAuthed[map[string]any](t, f.api, f.bystander, http.MethodGet, path, nil, 403)
	}
	requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodGet, "/api/runs/"+r.ID+"/artifacts/doc-2", nil, 403)
}

func TestOriginalDispatchCaller(t *testing.T) {
	f := newApproverFixture(t)
	issue := domain.Issue{ID: "sample", ProjectID: "approver-project", Title: "sample", AssigneeUserID: f.owner.ID}
	if err := f.store.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	r := f.waitingRun(t, "caller-source")
	r.ExecutionContext.IssueID = issue.ID
	r.ExecutionContext.ResponsibleUserID = f.owner.ID
	if err := f.store.PutRun(r); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"dispatch-preflight", "dispatch"} {
		for _, field := range []string{"productRunId", "technicalRunId", "casesRunId", "developmentRunId"} {
			resp := requestJSONAuthed[map[string]any](t, f.api, f.bystander, http.MethodPost, "/api/issues/sample/"+route, map[string]any{field: r.ID}, 403)
			if resp["error"] != "无权引用该需求的来源运行" {
				t.Fatal(resp)
			}
		}
	}
}
