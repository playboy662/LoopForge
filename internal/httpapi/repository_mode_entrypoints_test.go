package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
)

func TestRepositoryModeExplicitDirectEntryAndIssueDefault(t *testing.T) {
	f := cvBNewPrivateHTTPFixture(t)
	f.e.ConfigureExecution("", "", 0, false)
	r := domain.Repository{ID: "bound-code", Name: "Bound code", ProjectID: "platform", CloneURL: "https://example.invalid/code.git", DefaultBranch: "release"}
	if err := f.s.PutRepository(r); err != nil {
		t.Fatal(err)
	}
	p, _ := f.s.Project("platform")
	p.DefaultRepositoryID = r.ID
	if err := f.s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	w := domain.WorkflowDefinition{ID: "configured-default-repo", Name: "任意名称", ProjectID: p.ID, SandboxProfileID: repo.TestNativeSandboxID, RepositoryPolicy: "optional", Nodes: []domain.WorkflowNode{{ID: "pause", Type: "approval"}}}
	if err := f.s.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	check := requestJSON[engine.SOPRunPreflight](t, f.h, http.MethodPost, "/api/runs/preflight", map[string]string{"workflowId": w.ID, "projectId": p.ID, "repositoryId": r.ID}, 200)
	if check.Blocker != "" || len(check.Repositories) != 1 {
		t.Fatalf("direct preflight: %+v", check)
	}
	run := requestJSON[domain.Run](t, f.h, http.MethodPost, "/api/runs", map[string]string{"workflowId": w.ID, "projectId": p.ID, "repositoryId": r.ID}, 201)
	if run.ExecutionContext.DeliveryMode != "git_v1" || len(run.RepositoryContexts()) != 1 || run.RepositoryContexts()[0].RepositoryID != r.ID {
		t.Fatalf("direct entry lost default: %+v", run)
	}
	issue := domain.Issue{ID: "default-repo-issue", ProjectID: p.ID, Title: "已有需求", WorkflowID: w.ID, Status: "todo", AssigneeUserID: f.user.ID}
	if err := f.s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	requestJSON[map[string]any](t, f.h, http.MethodPost, "/api/issues/"+issue.ID+"/dispatch", nil, 201)
	for _, saved := range f.s.Runs() {
		if saved.ExecutionContext.IssueID == issue.ID && (saved.ExecutionContext.DeliveryMode != "git_v1" || len(saved.RepositoryContexts()) != 1 || saved.RepositoryContexts()[0].RepositoryID != r.ID) {
			t.Fatal("issue entry differs from direct entry")
		}
	}
	// An explicit empty selection must not silently bypass an existing binding.
	check = requestJSON[engine.SOPRunPreflight](t, f.h, http.MethodPost, "/api/runs/preflight", map[string]string{"workflowId": w.ID, "projectId": p.ID, "repositoryId": ""}, 200)
	if check.Blocker == "" {
		t.Fatal("explicit empty selection downgraded a bound project")
	}
	// Unconfigured private workflows retain the official direct-entry behavior.
	w.ID, w.RepositoryPolicy = "ordinary-official-flow", ""
	if err := f.s.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	ordinary := requestJSON[domain.Run](t, f.h, http.MethodPost, "/api/runs", map[string]string{"workflowId": w.ID, "projectId": p.ID}, 201)
	if ordinary.ExecutionContext.DeliveryMode != "" || len(ordinary.RepositoryContexts()) != 0 {
		t.Fatal("changed the platform default for ordinary flows")
	}
}

func TestRepositoryModeIssueConflictsRejectBeforeTask(t *testing.T) {
	for _, withRepo := range []bool{false, true} {
		f := cvBNewPrivateHTTPFixture(t)
		f.e.ConfigureExecution("", "", 0, false)
		child := domain.WorkflowDefinition{ID: "constrained-child", Name: "子图约束", ProjectID: "platform", SandboxProfileID: repo.TestNativeSandboxID, RepositoryPolicy: "required", Nodes: []domain.WorkflowNode{{ID: "wait", Type: "approval"}}}
		issue := domain.Issue{ID: "conflict-issue", ProjectID: "platform", Title: "原需求保留", WorkflowID: "optional-parent", Status: "todo", AssigneeUserID: f.user.ID}
		if withRepo {
			child.RepositoryPolicy = "none"
			r := domain.Repository{ID: "selected", ProjectID: "platform", Name: "Selected", CloneURL: "https://example.invalid/selected", DefaultBranch: "main"}
			if err := f.s.PutRepository(r); err != nil {
				t.Fatal(err)
			}
			issue.RepositoryIDs = []string{r.ID}
		}
		root := domain.WorkflowDefinition{ID: issue.WorkflowID, Name: "可选仓库父流程", ProjectID: "platform", SandboxProfileID: repo.TestNativeSandboxID, RepositoryPolicy: "optional", Nodes: []domain.WorkflowNode{{ID: "child", Type: "sop", SOPWorkflowID: child.ID}}}
		for _, w := range []domain.WorkflowDefinition{child, root} {
			if err := f.s.PutWorkflow(w); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.s.PutIssue(issue); err != nil {
			t.Fatal(err)
		}
		check := requestJSON[map[string]string](t, f.h, http.MethodPost, "/api/issues/"+issue.ID+"/dispatch-preflight", nil, 409)
		if !strings.Contains(check["error"], "模式冲突") {
			t.Fatalf("preflight missed nested policy: %+v", check)
		}
		resp := cvBRequest(t, f, http.MethodPost, "/api/issues/"+issue.ID+"/dispatch", nil, true)
		if resp.Code < 400 || len(f.s.Runs()) != 0 || len(f.s.Tasks()) != 0 {
			t.Fatalf("created task before policy conflict: %d %s", resp.Code, resp.Body)
		}
	}
}
