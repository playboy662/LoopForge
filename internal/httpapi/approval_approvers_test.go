package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

type approverFixture struct {
	store                        *repo.Store
	api                          http.Handler
	owner, designated, bystander domain.User
}

func newApproverFixture(t *testing.T) approverFixture {
	t.Helper()
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	st := openPassTestStore(t)
	users := map[string]domain.User{}
	for _, login := range []string{"approver-owner", "approver-designated", "approver-bystander"} {
		if err := st.PutUser(domain.User{LoginName: login, ChineseName: strings.TrimPrefix(login, "approver-")}); err != nil {
			t.Fatal(err)
		}
		users[login], _ = st.UserByLoginName(login)
	}
	f := approverFixture{store: st, owner: users["approver-owner"], designated: users["approver-designated"], bystander: users["approver-bystander"]}
	project := domain.Project{ID: "approver-project", Name: "Approvers", OwnerID: f.owner.ID, Members: []domain.ProjectMember{
		{UserID: f.designated.ID, Role: domain.ProjectRoleMember},
		{UserID: f.bystander.ID, Role: domain.ProjectRoleMember},
	}}
	if err := st.PutProject(project); err != nil {
		t.Fatal(err)
	}
	e := engine.New(st, runtime.NewManager(t.TempDir()))
	e.ConfigureExecution("", "", 0, false)
	f.api = New(st, e, tracker.NewService(), "", "")
	return f
}

func (f approverFixture) waitingRun(t *testing.T, id string) domain.Run {
	t.Helper()
	now := time.Now().UTC()
	run := domain.Run{ID: id, Status: "waiting", CreatedAt: now, UpdatedAt: now,
		ExecutionContext: domain.TelemetryContext{ProjectID: "approver-project"},
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "accept", Name: "Accept", Nodes: []domain.WorkflowNode{
			{ID: "build", Name: "Build", Type: "script"},
			{ID: "gate", Name: "产品验收", Type: "approval", RejectTo: "build", Approvers: &domain.NodeApprovers{UserIDs: []int64{f.designated.ID}}},
		}, Edges: []domain.WorkflowEdge{{ID: "e1", Source: "build", Target: "gate", When: "success"}}},
		Nodes: map[string]*domain.NodeRun{
			"build": {NodeID: "build", Status: "succeeded", Attempt: 1},
			"gate":  {NodeID: "gate", Status: "waiting_approval", Attempt: 1},
		},
	}
	if err := f.store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestApprovalNodeDesignatedUsersDecide(t *testing.T) {
	f := newApproverFixture(t)
	f.waitingRun(t, "approver-run")
	path := "/api/runs/approver-run"

	detail := requestJSONAuthed[domain.Run](t, f.api, f.owner, http.MethodGet, path, nil, http.StatusOK)
	if got := detail.Nodes["gate"].Approvers; got == nil || !got.Allows(f.designated.ID, domain.Project{}, 0) || got.Allows(f.bystander.ID, domain.Project{}, 0) {
		t.Fatalf("run detail approvers = %+v", got)
	}
	summaries := requestJSONAuthed[[]domain.Run](t, f.api, f.owner, http.MethodGet, "/api/runs", nil, http.StatusOK)
	found := false
	for _, run := range summaries {
		if run.ID == "approver-run" {
			found = true
			if got := run.Nodes["gate"].Approvers; got == nil || !got.Allows(f.designated.ID, domain.Project{}, 0) {
				t.Fatalf("run summary approvers = %+v", got)
			}
			if len(run.WorkflowSnapshot.Nodes) != 0 {
				t.Fatal("run summaries must keep dropping the workflow graph")
			}
		}
	}
	if !found {
		t.Fatal("waiting run missing from summaries")
	}

	for _, action := range []struct {
		path string
		body map[string]any
	}{
		{path + "/approve", map[string]any{"nodeId": "gate"}},
		{path + "/reject", map[string]any{"nodeId": "gate", "targetId": "build", "reason": "no"}},
		{path + "/retry", map[string]any{"nodeId": "gate"}},
		// Declining a retry fails the node, so it is a decision like the rest.
		{path + "/decline-retry", map[string]any{"nodeId": "gate"}},
	} {
		for _, user := range []domain.User{f.bystander, f.owner} {
			resp := requestJSONAuthed[map[string]any](t, f.api, user, http.MethodPost, action.path, action.body, http.StatusForbidden)
			if msg, _ := resp["error"].(string); !strings.Contains(msg, "产品验收") || !strings.Contains(msg, "approver-designated(designated)") {
				t.Fatalf("%s by %s: %v", action.path, user.LoginName, resp)
			}
		}
	}
	if stored, _ := f.store.Run("approver-run"); stored.Nodes["gate"].Status != "waiting_approval" {
		t.Fatalf("denied decisions changed the run: %+v", stored.Nodes["gate"])
	}

	body := map[string]any{"nodeId": "gate", "expected": domain.NodeDecisionExpectation{Status: "waiting_approval", Attempt: 1}}
	requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodPost, path+"/decline-retry", body, http.StatusBadRequest)
	if stored, _ := f.store.Run("approver-run"); stored.Nodes["gate"].Status != "waiting_approval" {
		t.Fatalf("ordinary approval was declined: %+v", stored.Nodes["gate"])
	}

	decline := f.waitingRun(t, "approver-decline-run")
	decline.Nodes["gate"].RecoveryState = domain.RunRecoveryRetryDecision
	if err := f.store.PutRun(decline); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"retry", "decline-retry"} {
		for _, stale := range []any{nil, domain.NodeDecisionExpectation{Status: "failed", Attempt: 1}, domain.NodeDecisionExpectation{Status: "waiting_approval", Attempt: 2}, domain.NodeDecisionExpectation{Status: "waiting_approval", Attempt: 1, ReworkCount: 1}} {
			requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodPost, "/api/runs/"+decline.ID+"/"+action, map[string]any{"nodeId": "gate", "expected": stale}, http.StatusBadRequest)
		}
	}
	requestJSONAuthed[map[string]any](t, f.api, f.owner, http.MethodPost, "/api/runs/approver-decline-run/decline-retry", map[string]any{"nodeId": "gate"}, http.StatusForbidden)
	requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodPost, "/api/runs/approver-decline-run/decline-retry", body, http.StatusOK)
	if stored, _ := f.store.Run(decline.ID); stored.Nodes["gate"].Status != "failed" {
		t.Fatalf("decline-retry status = %+v", stored.Nodes["gate"])
	}

	approve := f.waitingRun(t, "approver-approve-run")
	requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodPost, "/api/runs/approver-approve-run/approve", map[string]any{"nodeId": "gate"}, http.StatusOK)
	if stored, _ := f.store.Run(approve.ID); stored.Nodes["gate"].Status != "succeeded" {
		t.Fatalf("designated approval not recorded: %+v", stored.Nodes["gate"])
	}
}

func TestGateTraceRecordsActingUser(t *testing.T) {
	f := newApproverFixture(t)
	for action, want := range map[string]string{"approve": "gate.approved", "reject": "gate.rejected"} {
		t.Run(action, func(t *testing.T) {
			run := f.waitingRun(t, "actor-"+action)
			run.ExecutionContext.ResponsibleUserID = f.owner.ID
			if err := f.store.PutRun(run); err != nil {
				t.Fatal(err)
			}
			path := "/api/runs/" + run.ID
			body := map[string]any{"nodeId": "gate", "reason": "review", "context": "handoff"}
			requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodPost, path+"/"+action, body, http.StatusOK)
			for _, query := range []string{"", "&expanded=true"} {
				page := requestJSONAuthed[repo.TelemetryPage](t, f.api, f.owner, http.MethodGet, path+"/telemetry?nodeId=gate"+query, nil, http.StatusOK)
				if len(page.Events) != 1 || page.Events[0].Name != want || page.Events[0].ActorUserID != f.designated.ID {
					t.Fatalf("decision trace %s = %+v, want reviewer %d", query, page.Events, f.designated.ID)
				}
			}
		})
	}
}

func TestApprovalNodeApproversPlatformAdminAndOpenNodes(t *testing.T) {
	f := newApproverFixture(t)
	if _, err := f.store.GrantPlatformAdmin(f.bystander.LoginName); err != nil {
		t.Fatal(err)
	}
	f.waitingRun(t, "approver-admin-run")
	requestJSONAuthed[map[string]any](t, f.api, f.bystander, http.MethodPost, "/api/runs/approver-admin-run/approve", map[string]any{"nodeId": "gate"}, http.StatusOK)

	run := f.waitingRun(t, "approver-open-run")
	run.WorkflowSnapshot.Nodes[1].Approvers = nil
	if err := f.store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	requestJSONAuthed[map[string]any](t, f.api, f.owner, http.MethodPost, "/api/runs/approver-open-run/approve", map[string]any{"nodeId": "gate"}, http.StatusOK)
}

func TestApprovalNodeDesignatedRolesDecide(t *testing.T) {
	f := newApproverFixture(t)
	project, _ := f.store.Project("approver-project")
	project.Members[0].Role = domain.ProjectRoleMaintainer
	if err := f.store.PutProject(project); err != nil {
		t.Fatal(err)
	}
	roleRun := func(id string) {
		run := f.waitingRun(t, id)
		run.ExecutionContext.ResponsibleUserID = f.bystander.ID
		run.WorkflowSnapshot.Nodes[1].Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleMaintainer, domain.ApproverRoleResponsible}}
		if err := f.store.PutRun(run); err != nil {
			t.Fatal(err)
		}
	}
	roleRun("approver-role-run")
	denied := requestJSONAuthed[map[string]any](t, f.api, f.owner, http.MethodPost, "/api/runs/approver-role-run/approve", map[string]any{"nodeId": "gate"}, http.StatusForbidden)
	if msg, _ := denied["error"].(string); !strings.Contains(msg, "项目维护者、运行负责人（approver-bystander(bystander)）") {
		t.Fatalf("role denial = %v", denied)
	}
	summaries := requestJSONAuthed[[]domain.Run](t, f.api, f.owner, http.MethodGet, "/api/runs", nil, http.StatusOK)
	for _, run := range summaries {
		if run.ID == "approver-role-run" && (run.Nodes["gate"].Approvers == nil || len(run.Nodes["gate"].Approvers.Roles) != 2) {
			t.Fatalf("run summary role approvers = %+v", run.Nodes["gate"].Approvers)
		}
	}
	requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodPost, "/api/runs/approver-role-run/approve", map[string]any{"nodeId": "gate"}, http.StatusOK)

	roleRun("approver-responsible-run")
	requestJSONAuthed[map[string]any](t, f.api, f.bystander, http.MethodPost, "/api/runs/approver-responsible-run/approve", map[string]any{"nodeId": "gate"}, http.StatusOK)
}

func TestWorkflowSaveValidatesApprovers(t *testing.T) {
	f := newApproverFixture(t)
	workflow := func(node domain.WorkflowNode) domain.WorkflowDefinition {
		return domain.WorkflowDefinition{ID: "approver-loop", Name: "Approvers", ProjectID: "approver-project", SandboxProfileID: privateHTTPNativeSandbox(t, f.store, "approver-project"),
			Nodes: []domain.WorkflowNode{node}}
	}
	missing := requestJSONAuthed[map[string]any](t, f.api, f.owner, http.MethodPut, "/api/workflows",
		workflow(domain.WorkflowNode{ID: "gate", Name: "研发交接", Type: "approval", Approvers: &domain.NodeApprovers{UserIDs: []int64{987654}}}), http.StatusBadRequest)
	if msg, _ := missing["error"].(string); !strings.Contains(msg, "研发交接") {
		t.Fatalf("missing approver error = %v", missing)
	}
	requestJSONAuthed[map[string]any](t, f.api, f.owner, http.MethodPut, "/api/workflows",
		workflow(domain.WorkflowNode{ID: "script", Name: "Build", Type: "script", Script: "true", Approvers: &domain.NodeApprovers{UserIDs: []int64{f.designated.ID}}}), http.StatusBadRequest)
	saved := requestJSONAuthed[domain.WorkflowDefinition](t, f.api, f.owner, http.MethodPut, "/api/workflows",
		workflow(domain.WorkflowNode{ID: "gate", Name: "研发交接", Type: "approval", Approvers: &domain.NodeApprovers{UserIDs: []int64{f.designated.ID, f.designated.ID}}}), http.StatusOK)
	if got := saved.Nodes[0].Approvers; got == nil || len(got.UserIDs) != 1 || got.UserIDs[0] != f.designated.ID {
		t.Fatalf("saved approvers = %+v", got)
	}
	requestJSONAuthed[map[string]any](t, f.api, f.owner, http.MethodPut, "/api/workflows",
		workflow(domain.WorkflowNode{ID: "gate", Name: "研发交接", Type: "approval", Approvers: &domain.NodeApprovers{Roles: []string{"viewer"}}}), http.StatusBadRequest)
	roles := workflow(domain.WorkflowNode{ID: "gate", Name: "研发交接", Type: "approval", Approvers: &domain.NodeApprovers{Roles: []string{"owner", "responsible", "owner"}}})
	roles.Revision = saved.Revision
	saved = requestJSONAuthed[domain.WorkflowDefinition](t, f.api, f.owner, http.MethodPut, "/api/workflows", roles, http.StatusOK)
	if got := saved.Nodes[0].Approvers; got == nil || len(got.Roles) != 2 || got.UserIDs != nil {
		t.Fatalf("saved role approvers = %+v", got)
	}
}

func TestApprovalHistoryPersonalRounds(t *testing.T) {
	f := newApproverFixture(t)
	run := f.waitingRun(t, "history-run")
	history := func(user domain.User) []repo.ApprovalEntry {
		return requestJSONAuthed[[]repo.ApprovalEntry](t, f.api, user, http.MethodGet, "/api/approvals/history?actorId=1", nil, http.StatusOK)
	}
	if len(history(f.designated)) != 0 {
		t.Fatal("pending gate in history")
	}
	requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodPost, "/api/runs/history-run/reject", map[string]any{"nodeId": "gate", "reason": "补充材料"}, http.StatusOK)
	run, _ = f.store.RunState(run.ID)
	run.Status = "waiting"
	run.Nodes["build"].Status = "succeeded"
	run.Nodes["gate"].Status = "waiting_approval"
	run.Nodes["gate"].Attempt++
	if err := f.store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodPost, "/api/runs/history-run/approve", map[string]any{"nodeId": "gate", "context": "审核完成", "expected": domain.NodeDecisionExpectation{Status: "waiting_approval", Attempt: 2, ReworkCount: run.Nodes["gate"].ReworkCount}}, http.StatusOK)
	for range 2 {
		got := history(f.designated)
		if len(got) != 2 || got[0].NodeID != "gate" || got[1].NodeID != "gate" || got[0].Result != "gate.approved" || got[0].Note != "审核完成" || got[0].Attempt != 2 || got[1].Result != "gate.rejected" || got[1].Note != "补充材料" || got[1].Attempt != 1 {
			t.Fatalf("history %+v", got)
		}
	}
	if len(history(f.owner)) != 0 {
		t.Fatal("owner saw another user's decisions")
	}
	project, _ := f.store.Project("approver-project")
	project.Members = []domain.ProjectMember{}
	if err := f.store.PutProject(project); err != nil {
		t.Fatal(err)
	}
	if len(history(f.designated)) != 0 {
		t.Fatal("removed member still sees history")
	}
}

func TestCatalogEnabledSwitch(t *testing.T) {
	f := newApproverFixture(t)
	s := f.store
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	p, _ := s.Project("approver-project")
	p.Members[1].Role = "viewer"
	must(s.PutProject(p))
	a := domain.AgentDefinition{ID: "switch-role", Name: "role", ProjectID: p.ID, Version: 3}
	must(s.PutAgent(a))
	a, _ = s.Agent(a.ID)
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "switch-loop", Name: "loop", ProjectID: p.ID, AutoSelectSandbox: true, Nodes: []domain.WorkflowNode{{ID: "work", Name: "work", Type: "agent", AgentID: a.ID}}}))
	w, err := s.PublishWorkflow("switch-loop")
	must(err)
	must(s.PutRun(domain.Run{ID: "old", Status: "succeeded", WorkflowID: w.ID, WorkflowSnapshot: w}))
	post := func(u domain.User, path string, on bool, status int) {
		t.Helper()
		requestJSONAuthed[map[string]any](t, f.api, u, "POST", "/api/"+path+"/enabled", map[string]bool{"enabled": on}, status)
	}
	for _, path := range []string{"agents/" + a.ID, "workflows/" + w.ID} {
		post(f.bystander, path, false, 403)
		if strings.HasPrefix(path, "agents/") {
			post(f.designated, path, false, 409)
			if got, _ := s.Agent(a.ID); got.Disabled || !got.UpdatedAt.Equal(a.UpdatedAt) {
				t.Fatal("referenced agent changed")
			}
			// A pre-guard binding must still block new runs and permit recovery.
			legacy := a
			legacy.Disabled = true
			raw, err := json.Marshal(legacy)
			must(err)
			must(s.DB.Table("agents").Where("id = ?", a.ID).Update("payload", raw).Error)
		} else {
			post(f.designated, path, false, 200)
		}
		post(f.designated, path, false, 200)
		got, _ := s.Workflow(w.ID)
		role, _ := s.Agent(a.ID)
		if got.Disabled != strings.HasPrefix(path, "workflows/") || role.Disabled != strings.HasPrefix(path, "agents/") || role.Version != a.Version || got.Status != "published" || got.Version != w.Version || got.Revision != w.Revision || got.PublishedRevision != w.PublishedRevision || got.Nodes[0].AgentID != a.ID {
			t.Fatalf("invalid saved state after %s", path)
		}
		if err := engine.ValidateWorkflowEnabled(s, got, "zh"); err == nil {
			t.Fatal("disabled workflow admitted")
		}
		if _, err := planIssueDispatch(&deps{repo: s}, dispatchRequest{WorkflowID: w.ID}, domain.Issue{ID: "demo", ProjectID: p.ID}, f.owner.ID); err == nil || !strings.Contains(err.Error(), "禁用") {
			t.Fatalf("dispatch: %v", err)
		}
		if role.Disabled {
			h := catalogHandlers{deps: &deps{repo: s}}
			must(h.validateWorkflowEnabledSelections(got, w, true, "zh"))
			if h.validateWorkflowEnabledSelections(got, domain.WorkflowDefinition{}, false, "zh") == nil {
				t.Fatal("new disabled role reference allowed")
			}
		}
		old, ok := s.RunState("old")
		if !ok || old.Status != "succeeded" || old.WorkflowSnapshot.Disabled || old.WorkflowSnapshot.Nodes[0].AgentID != a.ID {
			t.Fatal("history changed")
		}
		post(f.owner, path, true, 200)
		restored, _ := s.Workflow(w.ID)
		must(engine.ValidateWorkflowEnabled(s, restored, "zh"))
	}
}

func TestCatalogEnabledSwitchStaleSave(t *testing.T) {
	f := newApproverFixture(t)
	s := f.store
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	a := domain.AgentDefinition{ID: "edit-role", Name: "role", ProjectID: "approver-project"}
	must(s.PutAgent(a))
	_, err := s.SetAgentDisabled(a.ID, true)
	must(err)
	a.Name = "renamed"
	must(s.PutAgentWithSharing(a))
	if got, _ := s.Agent(a.ID); !got.Disabled {
		t.Error("agent enabled by edit")
	}
	w := domain.WorkflowDefinition{ID: "edit-loop", Name: "loop", ProjectID: a.ProjectID, AutoSelectSandbox: true}
	must(s.PutWorkflow(w))
	w, _ = s.Workflow(w.ID)
	_, err = s.SetWorkflowDisabled(w.ID, true)
	must(err)
	w.Name = "renamed"
	must(s.PutWorkflow(w))
	if got, _ := s.Workflow(w.ID); !got.Disabled {
		t.Error("workflow enabled by edit")
	}
	g := domain.WorkflowDefinition{ID: "edit-generic", Name: "generic"}
	must(s.PutGenericTemplate(repo.GenericTemplate{Workflow: g}))
	_, err = s.SetWorkflowDisabled(g.ID, true)
	must(err)
	g.Name = "renamed"
	saved, err := s.UpdateGenericWorkflow(g)
	must(err)
	if !saved.Disabled {
		t.Error("template enabled by edit")
	}
	h := catalogHandlers{deps: &deps{repo: s}}
	for _, n := range []domain.WorkflowNode{{ID: "a", Type: "agent", AgentID: a.ID}, {ID: "a", Type: "sop", SOPWorkflowID: w.ID}} {
		old := domain.WorkflowDefinition{Nodes: []domain.WorkflowNode{n}}
		n.Name = "renamed"
		edit := domain.WorkflowDefinition{Nodes: []domain.WorkflowNode{n}}
		must(h.validateWorkflowEnabledSelections(edit, old, true, "zh"))
		n.ID = "b"
		edit.Nodes = append(edit.Nodes, n)
		if h.validateWorkflowEnabledSelections(edit, old, true, "zh") == nil {
			t.Errorf("duplicate disabled %s reference allowed", n.Type)
		}
	}
}

func TestCatalogAssetReferencesAndRecovery(t *testing.T) {
	f := newApproverFixture(t)
	s := f.store
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	p, _ := s.Project("approver-project")
	p.Members[1].Role = "viewer"
	must(s.PutProject(p))
	rule := domain.RuleDefinition{ID: "ref-rule", Name: "rule", ProjectID: p.ID}
	skill := domain.SkillDefinition{ID: "ref-skill", Name: "skill", ProjectID: p.ID}
	box := domain.SandboxProfile{ID: "ref-box", Name: "box", ProjectID: p.ID, Driver: domain.SandboxDriverNative}
	server := domain.MCPServerDefinition{ID: "ref-mcp", Name: "mcp", Scope: "project", ProjectID: p.ID, Transport: "stdio", Command: "mock", Environment: map[string]string{"VALUE": "fixture"}}
	must(s.PutRule(rule))
	must(s.PutSkill(skill))
	must(s.PutSandbox(box))
	must(s.PutMCPServer(server))
	files := []repo.SkillFileInput{{Path: "SKILL.md", Content: []byte("fixture")}}
	must(s.PutSkillFiles(skill.ID, files))
	must(s.PutMCPFiles(server.ID, files))
	skill, _ = s.Skill(skill.ID)
	server, _ = s.MCPServer(server.ID)
	a := domain.AgentDefinition{ID: "ref-agent", Name: "private-name", ProjectID: p.ID, Rules: []string{rule.ID}, Skills: []string{skill.ID}, MCPServers: []string{server.ID}}
	must(s.PutAgent(a))
	wf := domain.WorkflowDefinition{ID: "ref-loop", Name: "private-workflow", ProjectID: p.ID, SandboxProfileID: box.ID, Nodes: []domain.WorkflowNode{{Type: "agent", ID: "a", AgentID: a.ID}}}
	must(s.PutWorkflow(wf))
	p, _ = s.Project(p.ID)
	p.BusinessModules = []domain.BusinessModule{{Name: "private-module", WorkflowID: wf.ID}}
	must(s.PutProject(p))
	paths := []string{"agents/" + a.ID, "workflows/" + wf.ID, "rules/" + rule.ID, "skills/" + skill.ID, "mcp-servers/" + server.ID, "sandboxes/" + box.ID}
	post := func(user domain.User, path string, enabled bool, want int) {
		t.Helper()
		body := requestJSONAuthed[map[string]any](t, f.api, user, http.MethodPost, "/api/"+path+"/enabled", map[string]bool{"enabled": enabled}, want)
		if want == 409 {
			msg, _ := body["error"].(string)
			if !strings.Contains(msg, "引用") || !strings.Contains(msg, "解除") || strings.Contains(msg, "private-") {
				t.Fatalf("%s unsafe or unclear: %q", path, msg)
			}
		}
		if want == 200 && !strings.HasPrefix(path, "agents/") && !strings.HasPrefix(path, "workflows/") && (len(body) != 2 || body["disabled"] != !enabled || body["id"] != strings.Split(path, "/")[1]) {
			t.Fatalf("%s unexpected response fields", path)
		}
	}
	before, _ := s.Workflow(wf.ID)
	for _, path := range paths {
		post(f.bystander, path, false, 403)
		post(f.designated, path, false, 409)
	}
	after, _ := s.Workflow(wf.ID)
	if after.Disabled || after.Revision != before.Revision || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("conflict mutated workflow")
	}
	must(engine.ValidateWorkflowEnabled(s, after, "zh"))
	must(s.PutRepository(domain.Repository{ID: "ref-repo", Name: "repo", ProjectID: p.ID, PreferredSandboxID: box.ID}))
	must(s.PutScheduleJob(domain.ScheduleJob{ID: "ref-job", Name: "job", ProjectID: p.ID, WorkflowID: wf.ID}))
	p, _ = s.Project(p.ID)
	p.BusinessModules = nil
	must(s.PutProject(p))
	post(f.owner, paths[1], false, 409)
	must(s.DeleteScheduleJob("ref-job"))
	wf = after
	wf.Nodes = nil
	wf.AutoSelectSandbox = true
	must(s.PutWorkflow(wf))
	post(f.owner, paths[5], false, 409)
	must(s.DeleteRepository("ref-repo"))
	a.Rules = nil
	a.Skills = nil
	a.MCPServers = nil
	must(s.PutAgent(a))
	for _, path := range paths {
		post(f.owner, path, false, 200)
		post(f.owner, path, false, 200)
	}
	rule.Name = "edited"
	must(s.PutRule(rule))
	skill.Name = "edited"
	must(s.PutSkill(skill))
	box.Name = "edited"
	must(s.PutSandbox(box))
	_, err := s.SaveMCPServers(repo.MCPServerChange{Definition: server, Previous: server})
	must(err)
	savedRule, _ := s.Rule(rule.ID)
	savedSkill, _ := s.Skill(skill.ID)
	savedBox, _ := s.Sandbox(box.ID)
	savedMCP, _ := s.MCPServer(server.ID)
	if !savedRule.Disabled || !savedSkill.Disabled || !savedBox.Disabled || !savedMCP.Disabled || len(savedMCP.FileRefs) != 1 || len(savedSkill.FileRefs) != 1 || savedMCP.Environment["VALUE"] != "fixture" {
		t.Fatal("stale edit changed status or files")
	}
	if data, _ := s.SkillFileContent(skill.ID, "SKILL.md"); string(data) != "fixture" {
		t.Fatal("skill content changed")
	}
	if data, _ := s.MCPFileContent(server.ID, "SKILL.md"); string(data) != "fixture" {
		t.Fatal("MCP content changed")
	}
	for _, role := range []domain.AgentDefinition{{Rules: []string{"rules/" + rule.ID + ".md"}}, {Skills: []string{"skills/" + skill.ID + ".md"}}, {MCPServers: []string{server.ID}}} {
		role.ID, role.Name, role.ProjectID = "other", "other", p.ID
		if err := s.PutAgentWithSharing(role); err == nil || !strings.Contains(err.Error(), "禁用") {
			t.Fatalf("disabled binding: %v", err)
		}
	}
	if err := s.PutWorkflow(domain.WorkflowDefinition{ID: "other", Name: "other", ProjectID: p.ID, SandboxProfileID: box.ID}); err == nil || !strings.Contains(err.Error(), "禁用") {
		t.Fatalf("disabled sandbox: %v", err)
	}
	for _, path := range paths {
		post(f.owner, path, true, 200)
	}
	must(s.PutAgent(domain.AgentDefinition{ID: "other", Name: "other", ProjectID: p.ID, Rules: []string{rule.ID}, Skills: []string{skill.ID}, MCPServers: []string{server.ID}}))
	personal := domain.MCPServerDefinition{ID: "ref-personal", Name: "personal", Scope: "personal", OwnerUserID: f.designated.ID, Transport: "stdio", Command: "mock"}
	must(s.PutMCPServer(personal))
	post(f.owner, "mcp-servers/"+personal.ID, false, 403)
	post(f.designated, "mcp-servers/"+personal.ID, false, 200)
	requestJSONAuthed[map[string]any](t, f.api, f.designated, "POST", "/api/mcp-servers/"+personal.ID+"/enabled", map[string]string{"enabled": "false"}, 400)
	requestJSONAuthed[map[string]any](t, f.api, f.designated, "POST", "/api/mcp-servers/"+personal.ID+"/enabled", map[string]any{}, 400)
}

func TestRetryDecisionSafeReason(t *testing.T) {
	for _, summary := range []bool{false, true} {
		for _, activity := range []string{"历史回执缺少调用标识", "对话轮次用尽"} {
			original := domain.Run{Nodes: map[string]*domain.NodeRun{"n": {Status: "waiting_approval", Attempt: 2, ReworkCount: 3, RecoveryState: domain.RunRecoveryRetryDecision, Activity: activity + " private", Error: "private"}}}
			view := runForViewer(publicRun(original, summary), false).Nodes["n"]
			if view.Attempt != 2 || view.ReworkCount != 3 || strings.Contains(view.Activity+view.Error, "private") || !strings.Contains(view.Activity, strings.ReplaceAll(activity, "轮次用尽", "轮次已用尽")) {
				t.Fatal(view)
			}
		}
	}
}

func TestPendingApprovalBadgeVisibility(t *testing.T) {
	f := newApproverFixture(t)
	pending := func(user domain.User) []domain.Run {
		t.Helper()
		out := requestJSONAuthed[[]domain.Run](t, f.api, user, http.MethodGet, "/api/approvals/pending", nil, http.StatusOK)
		if out == nil {
			t.Fatal("expected a JSON array, not null")
		}
		return out
	}
	if len(pending(f.designated)) != 0 {
		t.Fatal("unexpected initial approval")
	}
	r := f.waitingRun(t, "parallel-badge")
	r.Status = "running"
	r.ExecutionContext.ResponsibleUserID = f.owner.ID
	if err := f.store.PutRun(r); err != nil {
		t.Fatal(err)
	}
	items := pending(f.designated)
	if len(items) != 1 || items[0].ID != r.ID || items[0].Status != "running" || len(items[0].Nodes) != 1 || items[0].Nodes["gate"] == nil || items[0].Nodes["gate"].Status != "waiting_approval" {
		t.Fatalf("parallel gate missing or overexposed: %+v", items)
	}
	if len(pending(f.bystander)) != 0 || len(pending(f.owner)) != 0 {
		t.Fatal("extra approval visible to bystander or duplicated for owner")
	}
	for _, flags := range []map[string]any{
		{"pause_requested": true},
		{"pause_requested": false, "cancel_requested": true},
		{"cancel_requested": false, "status": "failed"},
	} {
		if err := f.store.DB.Table("runs").Where("id = ?", r.ID).Updates(flags).Error; err != nil {
			t.Fatal(err)
		}
		if len(pending(f.designated)) != 0 {
			t.Fatalf("inactive gate still pending: %v", flags)
		}
	}
}
