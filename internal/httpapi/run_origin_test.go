package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
			if tc.status != "available" && (got.IssueTarget == nil || got.IssueTarget.Status != "unavailable" || got.IssueTarget.ID != "" || got.IssueTarget.Title != "" || got.IssueTarget.ProjectID != "") {
				t.Fatalf("unavailable source leaked linked requirement: %+v", got.IssueTarget)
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
	if legacy.IssueTarget == nil || legacy.IssueTarget.Title != "" {
		t.Fatal("unverified origin gained requirement identity")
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
	if got.IssueTarget == nil || got.IssueTarget.Title != "" {
		t.Fatal("orphan borrowed requirement identity")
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
		if run.ID == "shared" && (run.IssueTarget == nil || run.IssueTarget.Status != "unavailable" || run.IssueTarget.Title != "" || run.IssueTarget.ID != "") {
			t.Fatalf("revoked source retained requirement identity: %+v", run.IssueTarget)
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

func TestRunIssueTitlesForConversationApprovals(t *testing.T) {
	f := newApproverFixture(t)
	const pid = "approver-project"
	for _, title := range []string{"字典管理", "仓库管理"} {
		t.Run(title, func(t *testing.T) {
			issue := domain.Issue{ID: title + "-issue", ProjectID: pid, Title: title}
			if err := f.store.PutIssue(issue); err != nil {
				t.Fatal(err)
			}
			chat := domain.AssistantSession{ID: title + "-chat", ProjectID: pid, UserID: f.owner.ID, Title: title + " · 新需求"}
			if err := f.store.PutAssistantSession(chat.UserID, chat); err != nil {
				t.Fatal(err)
			}
			root := domain.Run{ID: title + "-parent", Status: "running", WorkflowID: "parent", Nodes: map[string]*domain.NodeRun{"architecture": {NodeID: "architecture", ChildRunID: title + "-child"}}, ExecutionContext: domain.TelemetryContext{ProjectID: pid, IssueID: issue.ID, ResponsibleUserID: f.owner.ID, RunOrigin: &domain.RunOrigin{Kind: "conversation", ID: chat.ID}}}
			child := domain.Run{ID: title + "-child", Status: "waiting", WorkflowID: "architecture",
				WorkflowSnapshot: domain.WorkflowDefinition{ID: "architecture", Nodes: []domain.WorkflowNode{{ID: "gate", Type: "approval", Name: "技术负责人 · 确认表结构与技术设计", Approvers: &domain.NodeApprovers{UserIDs: []int64{f.designated.ID}}}}},
				Nodes:            map[string]*domain.NodeRun{"gate": {NodeID: "gate", Status: "waiting_approval", Attempt: 1}},
				ExecutionContext: domain.TelemetryContext{ProjectID: pid, IssueID: issue.ID, ResponsibleUserID: f.owner.ID, ParentRunID: root.ID, ParentNodeID: "architecture"}}
			if err := f.store.PutRun(root); err != nil {
				t.Fatal(err)
			}
			if err := f.store.PutRun(child); err != nil {
				t.Fatal(err)
			}
			path := "/api/runs/" + child.ID
			check := func(want string) {
				t.Helper()
				got := requestJSONAuthed[domain.Run](t, f.api, f.owner, http.MethodGet, path, nil, 200)
				if got.IssueTarget == nil || got.IssueTarget.Status != "available" || got.IssueTarget.Kind != "issue" || got.IssueTarget.ID != issue.ID || got.IssueTarget.ProjectID != pid || got.IssueTarget.Title != want {
					t.Fatalf("linked requirement title = %+v, want %q", got.IssueTarget, want)
				}
				if got.SourceTarget == nil || got.SourceTarget.Kind != "conversation" || got.SourceTarget.ID != chat.ID || got.SourceTarget.Title != chat.Title {
					t.Fatalf("creation source changed: %+v", got.SourceTarget)
				}
				rows := requestJSONAuthed[[]domain.Run](t, f.api, f.owner, http.MethodGet, "/api/runs?ids="+child.ID, nil, 200)
				if len(rows) != 1 || rows[0].IssueTarget == nil || *rows[0].IssueTarget != *got.IssueTarget {
					t.Fatalf("list/detail title mismatch: %+v", rows)
				}
			}
			check(title)
			issue.Title = title + "新名称"
			if err := f.store.PutIssue(issue); err != nil {
				t.Fatal(err)
			}
			check(issue.Title)
			stored, _ := f.store.RunState(child.ID)
			if stored.IssueTarget != nil || stored.SourceTarget != nil {
				t.Fatal("viewer projection was persisted")
			}
			// A designated approver's restricted receipt must not gain a title.
			requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodGet, path, nil, 403)
			pending := requestJSONAuthed[[]domain.Run](t, f.api, f.designated, http.MethodGet, "/api/approvals/pending", nil, 200)
			found := false
			for _, row := range pending {
				if row.ID == child.ID {
					found = true
					if row.IssueTarget != nil {
						t.Fatal("approval-only response gained requirement metadata")
					}
				}
			}
			if !found {
				t.Fatal("restricted approval receipt missing")
			}
			// Isolated fixture: emulate a historical run retaining a deleted link.
			if err := f.store.DB.Exec("DELETE FROM issues WHERE id = ?", issue.ID).Error; err != nil {
				t.Fatal(err)
			}
			gone := requestJSONAuthed[domain.Run](t, f.api, f.owner, http.MethodGet, path, nil, 200)
			if gone.IssueTarget == nil || gone.IssueTarget.Status != "unavailable" || gone.IssueTarget.ID != "" || gone.IssueTarget.Title != "" || gone.IssueTarget.ProjectID != "" {
				t.Fatalf("deleted title leaked: %+v", gone.IssueTarget)
			}
		})
	}
}

func TestRunIssueTitleRejectsForeignRequirement(t *testing.T) {
	f := newApproverFixture(t)
	if err := f.store.PutIssue(domain.Issue{ID: "foreign-title", ProjectID: "foreign", Title: "不能借用的名称"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.PutAssistantSession(f.owner.ID, domain.AssistantSession{ID: "local-chat", ProjectID: "approver-project", UserID: f.owner.ID, Title: "可见会话"}); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "foreign-title-run", Status: "succeeded", WorkflowID: "wf", WorkflowSnapshot: domain.WorkflowDefinition{ID: "wf"}, Nodes: map[string]*domain.NodeRun{}, ExecutionContext: domain.TelemetryContext{ProjectID: "approver-project", IssueID: "foreign-title", ResponsibleUserID: f.owner.ID, RunOrigin: &domain.RunOrigin{Kind: "conversation", ID: "local-chat"}}}
	if err := f.store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	got := requestJSONAuthed[domain.Run](t, f.api, f.owner, http.MethodGet, "/api/runs/"+run.ID, nil, 200)
	if got.SourceTarget.Status != "available" {
		t.Fatal("test source must remain visible")
	}
	if got.IssueTarget == nil || got.IssueTarget.Status != "unavailable" || got.IssueTarget.ID != "" || got.IssueTarget.Title != "" {
		t.Fatalf("foreign requirement leaked: %+v", got.IssueTarget)
	}
}

func TestRunIssueTitlesUseOneLookup(t *testing.T) {
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "")
	f := newApproverFixture(t)
	if err := f.store.PutAssistantSession(f.owner.ID, domain.AssistantSession{ID: "batch-chat", UserID: f.owner.ID, ProjectID: "approver-project", Title: "Batch conversation"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("batch-issue-%d", i)
		if err := f.store.PutIssue(domain.Issue{ID: id, ProjectID: "approver-project", Title: id}); err != nil {
			t.Fatal(err)
		}
	}
	originalLogger := f.store.DB.Logger
	t.Cleanup(func() { f.store.DB.Logger = originalLogger })
	for _, kind := range []string{"conversation", "issue"} {
		for _, count := range []int{1, 12} {
			t.Run(fmt.Sprintf("%s/%d", kind, count), func(t *testing.T) {
				var runs []domain.Run
				for i := 0; i < count; i++ {
					id := fmt.Sprintf("batch-issue-%d", i)
					originID := id
					if kind == "conversation" {
						originID = "batch-chat"
					}
					runs = append(runs, domain.Run{ID: id, ExecutionContext: domain.TelemetryContext{ProjectID: "approver-project", IssueID: id, RunOrigin: &domain.RunOrigin{Kind: kind, ID: originID}}})
				}
				recorder := &sessionListQueryLog{Interface: originalLogger}
				f.store.DB.Logger = recorder
				c, _ := workbenchContext(f.owner, http.MethodGet, "/api/runs", bytes.NewBuffer(nil))
				got := (deps{repo: f.store}).sourceTargets(c, runs)
				f.store.DB.Logger = originalLogger
				queries := map[string]int{}
				for _, sql := range recorder.queries {
					sql = " " + strings.Join(strings.Fields(strings.ToLower(strings.NewReplacer("`", "", "\"", "").Replace(sql))), " ") + " "
					for _, table := range []string{"users", "issues"} {
						if strings.Contains(sql, " from "+table+" ") {
							queries[table]++
						}
					}
				}
				t.Logf("source=%s rows=%d SQL users=%d issues=%d", kind, count, queries["users"], queries["issues"])
				if queries["users"] != 1 || queries["issues"] != 1 {
					t.Errorf("SQL queries = %+v, want users=1 and issues=1 independent of row count", queries)
				}
				for _, run := range got {
					if run.IssueTarget == nil || run.IssueTarget.Title != run.ID {
						t.Fatalf("missing batched title: %+v", run.IssueTarget)
					}
				}
			})
		}
	}
}

func TestRunIssueTitleProjectReadModes(t *testing.T) {
	for _, mode := range []string{"owner", "viewer", "nonmember", "admin", "auth-disabled", "service-identity"} {
		t.Run(mode, func(t *testing.T) {
			f := newApproverFixture(t)
			project, _ := f.store.Project("approver-project")
			project.Members = []domain.ProjectMember{{UserID: f.designated.ID, Role: domain.ProjectRoleViewer}}
			if err := f.store.PutProject(project); err != nil {
				t.Fatal(err)
			}
			if err := f.store.PutIssue(domain.Issue{ID: "mode-issue", ProjectID: project.ID, Title: "Synthetic requirement"}); err != nil {
				t.Fatal(err)
			}
			user := f.bystander
			switch mode {
			case "owner":
				user = f.owner
			case "viewer":
				user = f.designated
			case "admin":
				if _, err := f.store.GrantPlatformAdmin(user.LoginName); err != nil {
					t.Fatal(err)
				}
			case "auth-disabled":
				t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
			}
			c, _ := workbenchContext(user, http.MethodGet, "/api/runs", bytes.NewBuffer(nil))
			if mode == "service-identity" {
				// Exercise the existing no-user predicate after a caller's own
				// authentication; this does not bypass HTTP authentication.
				c.Request = c.Request.WithContext(context.Background())
			}
			run := domain.Run{ID: "mode-run", ExecutionContext: domain.TelemetryContext{ProjectID: project.ID, IssueID: "mode-issue", RunOrigin: &domain.RunOrigin{Kind: "issue", ID: "mode-issue"}}}
			got := (deps{repo: f.store}).sourceTargets(c, []domain.Run{run})[0]
			want := "available"
			if mode == "nonmember" {
				want = "unavailable"
			}
			if got.SourceTarget.Status != want || got.IssueTarget.Status != want {
				t.Fatalf("%s: source=%+v linked=%+v", mode, got.SourceTarget, got.IssueTarget)
			}
			if want == "unavailable" && (got.IssueTarget.ID != "" || got.IssueTarget.Title != "") {
				t.Fatal("nonmember learned requirement identity")
			}
		})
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
