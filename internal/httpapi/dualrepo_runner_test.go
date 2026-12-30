package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/tracker"
)

func TestSevenGraphsEnableThroughHTTPFollowingProject(t *testing.T) {
	for _, mode := range []string{"existing-explicit", "explicit-no-legacy", "inherited-no-legacy", "executor-only-no-legacy", "auto-defaults"} {
		t.Run(mode, func(t *testing.T) { testSevenGraphsEnableThroughHTTPFollowingProject(t, mode) })
	}
}

func testSevenGraphsEnableThroughHTTPFollowingProject(t *testing.T, mode string) (http.Handler, *repo.Store, string) {
	t.Helper()
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, s := newGenericTemplateServer(t)
	owner, _ := s.UserByLoginName("demo-owner")
	if _, err := s.InstallDualRepoTemplates(); err != nil {
		t.Fatal(err)
	}
	root := requestJSONAuthed[domain.WorkflowDefinition](t, h, owner, http.MethodPost,
		"/api/workflows/generic-dualrepo-full/clone", map[string]string{"id": "follow-http", "name": "跟随项目", "projectId": "alpha"}, 201)
	if err := s.SetProjectRunnerPreference(owner.ID, root.ProjectID, "", domain.RunnerSelectionModeAuto); err != nil {
		t.Fatal(err)
	}
	if mode != "existing-explicit" {
		if err := s.DB.Exec("DELETE FROM executors").Error; err != nil {
			t.Fatal(err)
		}
	}
	// Use actual private resources; leave machines and repositories to the
	// ordinary project settings. Review roles are explicitly configured.
	wantRoles := map[string]domain.AgentDefinition{}
	for _, role := range s.Agents() {
		if role.ProjectID != root.ProjectID {
			continue
		}
		role.ExecutorID, role.Model, role.Effort = "codex", "gpt-6.1-sol", "xhigh"
		if mode == "inherited-no-legacy" || mode == "auto-defaults" {
			role.ExecutorID, role.Model, role.Effort = "", "", ""
		} else if mode == "executor-only-no-legacy" {
			role.Model, role.Effort = "", ""
		}
		if err := s.PutAgent(role); err != nil {
			t.Fatal(err)
		}
		requestJSONAuthed[map[string]any](t, h, owner, http.MethodPost, "/api/agents/"+role.ID+"/enabled", map[string]bool{"enabled": true}, 200)
		wantRoles[role.ID], _ = s.Agent(role.ID)
	}
	assets := map[string][]string{}
	for _, rule := range s.Rules() {
		if rule.ProjectID == root.ProjectID {
			assets["rules"] = append(assets["rules"], rule.ID)
		}
	}
	for _, skill := range s.Skills() {
		if skill.ProjectID == root.ProjectID {
			assets["skills"] = append(assets["skills"], skill.ID)
		}
	}
	for _, box := range s.Sandboxes() {
		if box.ProjectID == root.ProjectID {
			assets["sandboxes"] = append(assets["sandboxes"], box.ID)
		}
	}
	for kind, ids := range assets {
		for _, id := range ids {
			requestJSONAuthed[map[string]any](t, h, owner, http.MethodPost, "/api/"+kind+"/"+id+"/enabled", map[string]bool{"enabled": true}, 200)
		}
	}
	var children []string
	for _, w := range s.Workflows() {
		if !isReleasedBundleFixture(w) || w.ProjectID != root.ProjectID {
			continue
		}
		// The standalone no-repository scenario explicitly opts this fixture
		// into workspace mode; released child defaults are not changed.
		if w.BuiltinOrigin.Source == "generic-dualrepo-product" {
			w.RepositoryPolicy = "optional"
		}
		if mode == "auto-defaults" {
			w.AutoSelectSandbox, w.SandboxProfileID = true, ""
		}
		for i := range w.Nodes {
			w.Nodes[i].ExecutionRunnerID = ""
			if w.Nodes[i].Type == "approval" {
				w.Nodes[i].Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}
				if mode == "existing-explicit" {
					w.Nodes[i].Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleOwner}}
				}
			}
		}
		requestJSONAuthed[domain.WorkflowDefinition](t, h, owner, http.MethodPut, "/api/workflows", w, 200)
		requestJSONAuthed[map[string]any](t, h, owner, http.MethodPost, "/api/workflows/"+w.ID+"/publish", nil, 200)
		if w.ID != root.ID {
			children = append(children, w.ID)
		}
	}
	if len(children) != 6 {
		t.Fatalf("expected six child graphs, got %d", len(children))
	}
	// Enable declared input sources before their consumers, then the parent.
	// The catalog enforces the same dependency order for arbitrary workflows.
	ordered := []string{}
	remaining := append(children, root.ID)
	for len(remaining) > 0 {
		progress := false
		next := []string{}
		for _, id := range remaining {
			w, _ := s.Workflow(id)
			ready := true
			for _, input := range w.Inputs {
				source, ok := s.Workflow(input.WorkflowID)
				ready = ready && ok && !source.Disabled
			}
			for _, node := range w.Nodes {
				if node.Type == "sop" {
					child, ok := s.Workflow(node.SOPWorkflowID)
					ready = ready && ok && !child.Disabled
				}
			}
			if !ready {
				next = append(next, id)
				continue
			}
			requestJSONAuthed[map[string]any](t, h, owner, http.MethodPost, "/api/workflows/"+id+"/enabled", map[string]bool{"enabled": true}, 200)
			ordered = append(ordered, id)
			progress = true
		}
		if !progress {
			t.Fatal("workflow fixture dependencies form a cycle", next)
		}
		remaining = next
	}
	for _, id := range ordered {
		stored := requestJSONAuthed[domain.WorkflowDefinition](t, h, owner, http.MethodGet, "/api/workflows/"+id, nil, 200)
		if stored.Disabled {
			t.Fatal("enable was not persisted", id)
		}
		requestJSONAuthed[domain.WorkflowDefinition](t, h, owner, http.MethodPut, "/api/workflows", stored, 200)
		for _, n := range stored.Nodes {
			if n.Type == "approval" && n.Approvers.Empty() {
				t.Fatal("explicit approval configuration was lost")
			}
		}
	}
	if len(wantRoles) != 7 {
		t.Fatal("expected all seven project roles")
	}
	for id, want := range wantRoles {
		got, _ := s.Agent(id)
		if got.ExecutorID != want.ExecutorID || got.Model != want.Model || got.Effort != want.Effort {
			t.Fatalf("explicit role choice changed: %s", id)
		}
	}
	if len(s.Runs()) != 0 {
		t.Fatal("enabling configuration started execution")
	}
	return h, s, root.ID
}

func TestSevenGraphsHTTPConfiguredReviewsAreResponsibleOnly(t *testing.T) {
	_, s, root := testSevenGraphsEnableThroughHTTPFollowingProject(t, "inherited-no-legacy")
	entry, _ := s.Workflow(root)
	product := ""
	for _, node := range entry.Nodes {
		if node.Type != "sop" {
			continue
		}
		child, ok := s.Workflow(node.SOPWorkflowID)
		if ok && child.CopyOrigin != nil && child.CopyOrigin.SourceID == "generic-dualrepo-product" {
			product = child.ID
		}
	}
	if product == "" {
		t.Fatal("product workflow not found through actual SOP references")
	}
	owner, _ := s.UserByLoginName("demo-owner")
	for _, login := range []string{"seven-member", "seven-viewer"} {
		if err := s.PutUser(domain.User{LoginName: login}); err != nil {
			t.Fatal(err)
		}
	}
	member, _ := s.UserByLoginName("seven-member")
	viewer, _ := s.UserByLoginName("seven-viewer")
	project, _ := s.Project("alpha")
	project.Members = []domain.ProjectMember{{UserID: member.ID, Role: "member"}, {UserID: viewer.ID, Role: "viewer"}}
	if err := s.PutProject(project); err != nil {
		t.Fatal(err)
	}
	runner := domain.Runner{ID: "seven-http-runner", Name: "Isolated runner", OwnerUserID: owner.ID, Status: domain.RunnerStatusOnline, OS: "linux", RunnerVersion: "99.0.0",
		Runtimes: []domain.RunnerRuntime{{Provider: "codex", Status: domain.RuntimeStatusOnline, AuthMode: domain.RuntimeAuthLocal}, {Provider: "terminal", Status: domain.RuntimeStatusOnline}}}
	if err := s.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunnerSharedProjects(runner.ID, owner.ID, []string{project.ID}); err != nil {
		t.Fatal(err)
	}
	e := engine.New(s, nil)
	e.ConfigureExecution("isolated", "isolated", time.Minute, false)
	h := New(s, e, tracker.NewService(), "", "")
	// Only the remote machine capability response is simulated. Start and
	// authorization use the real API/store, with business execution disabled.
	e.WorkspaceCheckpointTransport = func(context.Context, domain.Run, domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		raw, _ := json.Marshal(domain.CodexSandboxResult{Version: "0.180.0"})
		return domain.RunnerWorkspaceResponse{Status: 200, Payload: raw}, nil
	}
	for _, actor := range []domain.User{owner, member} {
		if _, err := s.UpdateUserCredentials(actor.ID, repo.UserCredentialUpdate{CodexAPIKey: "isolated-fixture-key"}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetProjectRunnerPreference(actor.ID, project.ID, runner.ID, ""); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{product, root} {
			issue := domain.Issue{ID: id + "-" + actor.LoginName, ProjectID: project.ID, Title: "Isolated admission only", WorkflowID: id, Status: "todo", AssigneeUserID: actor.ID}
			if err := s.PutIssue(issue); err != nil {
				t.Fatal(err)
			}
			path := "/api/issues/" + issue.ID + "/dispatch"
			check := requestJSONAuthed[map[string]any](t, h, actor, "POST", path+"-preflight", nil, 200)
			if check["blocker"] != nil {
				t.Fatal("default configuration blocked:", check["blocker"])
			}
			task := requestJSONAuthed[domain.Task](t, h, actor, "POST", path, nil, 201)
			run, _ := s.RunState(task.RunID)
			if run.ExecutionContext.ResponsibleUserID != actor.ID {
				t.Fatal("manual starter was reassigned")
			}
			if id == root {
				continue
			}
			gate := "product-approval"
			policy := run.WorkflowSnapshot.ApprovalNodeApprovers(gate)
			if policy == nil || !policy.Allows(actor.ID, project, actor.ID) || policy.Allows(viewer.ID, project, actor.ID) {
				t.Fatal("new snapshot is not responsible-only")
			}
			stored, _ := s.Workflow(id)
			if stored.ApprovalNodeApprovers(gate).Empty() {
				t.Fatal("explicit catalog approval configuration was lost")
			}
			// Simulate only the waiting state to exercise deny paths. No
			// model, business script, approved document or human decision runs.
			run.Status = "waiting"
			run.Nodes[gate].Status, run.Nodes[gate].Attempt = "waiting_approval", 1
			if err := s.PutRun(run); err != nil {
				t.Fatal(err)
			}
			for _, other := range []domain.User{owner, member, viewer} {
				if other.ID == actor.ID {
					continue
				}
				for _, action := range []string{"approve", "reject", "retry"} {
					requestJSONAuthed[map[string]any](t, h, other, "POST", "/api/runs/"+run.ID+"/"+action, map[string]any{"nodeId": gate, "reason": "Denied fixture decision"}, 403)
				}
			}
			if got, _ := s.RunState(run.ID); got.Nodes[gate].Status != "waiting_approval" || len(got.Events) != len(run.Events) {
				t.Fatal("denied decision changed the run")
			}
			stored.Name += " display update"
			requestJSONAuthed[domain.WorkflowDefinition](t, h, actor, http.MethodPut, "/api/workflows", stored, 200)
			requestJSONAuthed[map[string]any](t, h, actor, http.MethodPost, "/api/workflows/"+id+"/publish", nil, 200)
			requestJSONAuthed[map[string]any](t, h, actor, http.MethodPost, "/api/runs/"+run.ID+"/refresh-sop", nil, 200)
			refreshed, _ := s.RunState(run.ID)
			policy = refreshed.WorkflowSnapshot.ApprovalNodeApprovers(gate)
			if policy == nil || !policy.Allows(actor.ID, project, actor.ID) || policy.Allows(viewer.ID, project, actor.ID) {
				t.Fatal("explicit refresh lost the responsible-only review rule")
			}
			for _, other := range []domain.User{owner, member, viewer} {
				if other.ID == actor.ID {
					continue
				}
				for _, action := range []string{"approve", "reject", "retry"} {
					requestJSONAuthed[map[string]any](t, h, other, http.MethodPost, "/api/runs/"+run.ID+"/"+action, map[string]any{"nodeId": gate, "reason": "Denied after refresh"}, 403)
				}
			}
		}
	}
	requestJSONAuthed[map[string]any](t, h, viewer, "POST", "/api/runs", map[string]any{"workflowId": product, "projectId": project.ID}, 403)
}
