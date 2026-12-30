package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRunOriginTargetsRespectCurrentAccessAndParentLinks(t *testing.T) {
	f := newApproverFixture(t)
	s := f.store
	pid := "approver-project"
	if err := s.PutIssue(domain.Issue{ID: "origin-issue", ProjectID: pid, Title: "正式需求", Number: 7}); err != nil {
		t.Fatal(err)
	}
	for _, session := range []domain.AssistantSession{
		{ID: "own-chat", ProjectID: pid, UserID: f.owner.ID, Title: "本人会话"},
		{ID: "private-peer", ProjectID: pid, UserID: f.designated.ID, Title: "秘密标题"},
		{ID: "shared-peer", ProjectID: pid, UserID: f.designated.ID, Title: "共享会话", ProjectShared: true},
		{ID: "foreign-chat", ProjectID: "other-project", UserID: f.owner.ID, Title: "跨项目标题"},
	} {
		if err := s.PutAssistantSession(session.UserID, session); err != nil {
			t.Fatal(err)
		}
	}
	base := domain.Run{Status: "succeeded", WorkflowID: "wf", WorkflowSnapshot: domain.WorkflowDefinition{ID: "wf"}, Nodes: map[string]*domain.NodeRun{}, ExecutionContext: domain.TelemetryContext{ProjectID: pid, IssueID: "origin-issue", ResponsibleUserID: f.owner.ID}}
	put := func(id string, origin *domain.RunOrigin) domain.Run {
		run := base
		run.ID = id
		run.ExecutionContext.RunOrigin = origin
		if err := s.PutRun(run); err != nil {
			t.Fatal(err)
		}
		return run
	}
	for _, tc := range []struct{ id, kind, target, status, title string }{
		{"own", "conversation", "own-chat", "available", "本人会话"},
		{"peer", "conversation", "private-peer", "unavailable", ""},
		{"shared", "conversation", "shared-peer", "available", "共享会话"},
		{"foreign", "conversation", "foreign-chat", "unavailable", ""},
		{"missing", "conversation", "deleted-chat", "unavailable", ""},
		{"issue", "issue", "origin-issue", "available", "正式需求"},
		{"direct", "direct", "", "available", ""},
	} {
		t.Run(tc.id, func(t *testing.T) {
			put(tc.id, &domain.RunOrigin{Kind: tc.kind, ID: tc.target})
			got := requestJSONAuthed[domain.Run](t, f.api, f.owner, http.MethodGet, "/api/runs/"+tc.id, nil, 200)
			if got.SourceTarget == nil || got.SourceTarget.Status != tc.status || got.SourceTarget.Title != tc.title {
				t.Fatalf("target %+v", got.SourceTarget)
			}
			if tc.status != "available" && (got.SourceTarget.ID != "" || got.SourceTarget.Kind != "" || got.SourceTarget.ProjectID != "") {
				t.Fatalf("private metadata leaked: %+v", got.SourceTarget)
			}
			// The current run list is paginated; preserve its envelope and apply
			// the same authorization as the individual detail response.
			page := requestJSONAuthed[runListPage](t, f.api, f.owner, http.MethodGet, "/api/runs?limit=1&ids="+tc.id, nil, 200)
			if page.Total != 1 || page.Limit != 1 || page.HasMore || len(page.Items) != 1 || page.Items[0].ID != tc.id {
				t.Fatalf("changed run page: %+v", page)
			}
			listed := page.Items[0].SourceTarget
			if listed == nil || *listed != *got.SourceTarget {
				t.Fatalf("list/detail source mismatch: %+v / %+v", listed, got.SourceTarget)
			}
		})
	}
	// An issue's creator conversation cannot establish this run's origin.
	put("legacy", nil)
	legacy := requestJSONAuthed[domain.Run](t, f.api, f.owner, http.MethodGet, "/api/runs/legacy", nil, 200)
	if legacy.SourceTarget.Status != "unrecorded" {
		t.Fatal("legacy origin inferred")
	}
	parent := put("root", &domain.RunOrigin{Kind: "conversation", ID: "own-chat"})
	parent.Nodes = map[string]*domain.NodeRun{"nested": {NodeID: "nested", ChildRunID: "child", Status: "succeeded"}}
	if err := s.PutRun(parent); err != nil {
		t.Fatal(err)
	}
	child := base
	child.ID = "child"
	child.ExecutionContext.ParentRunID, child.ExecutionContext.ParentNodeID = parent.ID, "nested"
	if err := s.PutRun(child); err != nil {
		t.Fatal(err)
	}
	got := requestJSONAuthed[domain.Run](t, f.api, f.owner, http.MethodGet, "/api/runs/child", nil, 200)
	if got.SourceTarget.ID != "own-chat" {
		t.Fatal("verified root origin was not inherited", got.SourceTarget)
	}
	child.ID = "orphan"
	if err := s.PutRun(child); err != nil {
		t.Fatal(err)
	}
	got = requestJSONAuthed[domain.Run](t, f.api, f.owner, http.MethodGet, "/api/runs/orphan", nil, 200)
	if got.SourceTarget.Status != "unrecorded" {
		t.Fatal("orphan borrowed source")
	}
	for _, id := range []string{"missing-parent", "foreign-parent", "cycle-a", "cycle-b", "node-only"} {
		run := base
		run.ID = id
		run.ExecutionContext.RunOrigin = &domain.RunOrigin{Kind: "conversation", ID: "own-chat"}
		switch id {
		case "missing-parent":
			run.ExecutionContext.ParentRunID = "gone"
		case "foreign-parent":
			run.ExecutionContext.ParentRunID = "root"
			run.ExecutionContext.ProjectID = "other-project"
		case "cycle-a", "cycle-b":
			other := "cycle-a"
			if id == other {
				other = "cycle-b"
			}
			run.ExecutionContext.ParentRunID = other
			run.Nodes = map[string]*domain.NodeRun{"nested": {NodeID: "nested", ChildRunID: other}}
		}
		run.ExecutionContext.ParentNodeID = "nested"
		if err := s.PutRun(run); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"missing-parent", "cycle-a", "cycle-b", "node-only"} {
		got := requestJSONAuthed[domain.Run](t, f.api, f.owner, http.MethodGet, "/api/runs/"+id, nil, 200)
		if got.SourceTarget.Status != "unrecorded" {
			t.Fatalf("invalid ancestry %s borrowed an origin: %+v", id, got.SourceTarget)
		}
	}
	// A platform administrator may inspect a run, but cannot open its owner's private chat.
	if _, err := s.GrantPlatformAdmin(f.bystander.LoginName); err != nil {
		t.Fatal(err)
	}
	private := requestJSONAuthed[domain.Run](t, f.api, f.bystander, http.MethodGet, "/api/runs/own", nil, 200)
	if private.SourceTarget.Status != "unavailable" || private.SourceTarget.ID != "" {
		t.Fatal("administrator learned private origin", private.SourceTarget)
	}
	// Revoking sharing immediately removes target identity from list and detail.
	if _, err := s.SetAssistantSessionSharing(f.designated.ID, "shared-peer", pid, false); err != nil {
		t.Fatal(err)
	}
	list := requestJSONAuthed[[]domain.Run](t, f.api, f.owner, http.MethodGet, "/api/runs", nil, 200)
	for _, run := range list {
		raw, _ := json.Marshal(run)
		if strings.Contains(string(raw), "秘密标题") || strings.Contains(string(raw), "private-peer") || strings.Contains(string(raw), "shared-peer") || strings.Contains(string(raw), "共享会话") {
			t.Fatalf("revoked identity leaked: %s", raw)
		}
	}
}

func TestRequestRunOriginRejectsUnrelatedConversation(t *testing.T) {
	f := newApproverFixture(t)
	d := deps{repo: f.store}
	session := domain.AssistantSession{ID: "private-source", UserID: f.designated.ID, ProjectID: "approver-project"}
	if err := f.store.PutAssistantSession(session.UserID, session); err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequest(http.MethodPost, "/api/runs", nil)
	r.Header.Set(chatSessionHeader, session.ID)
	if origin := d.requestRunOrigin(r, f.owner.ID, session.ProjectID, "issue", "i"); origin.Kind != "issue" {
		t.Fatal("private session accepted")
	}
	if origin := d.requestRunOrigin(r, f.designated.ID, session.ProjectID, "issue", "i"); origin.Kind != "conversation" || origin.ID != session.ID {
		t.Fatal("authenticated origin lost")
	}
	if origin := d.requestRunOrigin(r, f.designated.ID, "foreign", "direct", ""); origin.Kind != "direct" {
		t.Fatal("cross-project origin accepted")
	}
}

func TestRunOriginSurvivesRealNestedExecution(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = f.e.Drain(ctx)
	})
	pid := "nested-origin"
	if err := f.s.PutProject(domain.Project{ID: pid, Name: "Nested origin", OwnerID: f.user.ID}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutAssistantSession(f.user.ID, domain.AssistantSession{ID: "nested-chat", UserID: f.user.ID, ProjectID: pid, Title: "Nested conversation"}); err != nil {
		t.Fatal(err)
	}
	box := privateHTTPNativeSandbox(t, f.s, pid)
	for _, wf := range []domain.WorkflowDefinition{
		{ID: "origin-child", ProjectID: pid, Name: "Same title", SandboxProfileID: box, Nodes: []domain.WorkflowNode{{ID: "finish", Name: "Finish", Type: "approval"}}},
		{ID: "origin-parent", ProjectID: pid, Name: "Same title", SandboxProfileID: box, Nodes: []domain.WorkflowNode{{ID: "nest", Name: "Nested stage", Type: "sop", SOPWorkflowID: "origin-child"}}},
	} {
		if err := f.s.PutWorkflow(wf); err != nil {
			t.Fatal(err)
		}
	}
	c, rec := workbenchContext(f.user, http.MethodPost, "/api/runs", bytes.NewBufferString(`{"projectId":"nested-origin","workflowId":"origin-parent"}`))
	c.Request.Header.Set(chatSessionHeader, "nested-chat")
	f.h.ServeHTTP(rec, c.Request)
	if rec.Code != 201 {
		t.Fatalf("start %d: %s", rec.Code, rec.Body)
	}
	var root domain.Run
	if err := json.Unmarshal(rec.Body.Bytes(), &root); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		stored, _ := f.s.RunState(root.ID)
		if node := stored.Nodes["nest"]; node != nil && node.ChildRunID != "" {
			child, ok := f.s.RunState(node.ChildRunID)
			if !ok {
				continue
			}
			if child.ExecutionContext.RunOrigin == nil || child.ExecutionContext.RunOrigin.ID != "nested-chat" {
				t.Fatal("engine lost inherited source")
			}
			got := requestJSONAuthed[domain.Run](t, f.h, f.user, http.MethodGet, "/api/runs/"+child.ID, nil, 200)
			if got.SourceTarget.ID != "nested-chat" {
				t.Fatal("nested response lost verified root", got.SourceTarget)
			}
			return
		}
	}
	t.Fatal("nested execution did not create its child")
}
