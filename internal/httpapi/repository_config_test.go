package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"net/http"
	"testing"
)

func TestRepositoryPolicySameIssueSameWorkflowEditPublishRerun(t *testing.T) {
	f := cvBNewPrivateHTTPFixture(t)
	f.e.ConfigureExecution("", "", 0, false)
	wf := domain.WorkflowDefinition{ID: "project-product", Name: "01 产品", ProjectID: "platform", SandboxProfileID: repo.TestNativeSandboxID,
		BuiltinOrigin: &domain.BuiltinOrigin{Bundle: "older-release", Source: "custom-source"},
		Nodes:         []domain.WorkflowNode{{ID: "read-original", Name: "任意产品节点", Type: "approval"}}}
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	issue := domain.Issue{ID: "TESTA-1", Title: "已有需求原文", ProjectID: "platform", Status: "todo", WorkflowID: wf.ID, AssigneeUserID: f.user.ID}
	if err := f.s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	path := "/api/issues/" + issue.ID + "/dispatch"
	requestJSON[map[string]string](t, f.h, http.MethodPost, path, nil, http.StatusConflict)
	wf, _ = f.s.Workflow(wf.ID)
	wf.RepositoryPolicy = "optional"
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PublishWorkflow(wf.ID); err != nil {
		t.Fatal(err)
	}
	check := requestJSON[engine.SOPRunPreflight](t, f.h, http.MethodPost, path+"-preflight", nil, http.StatusOK)
	if check.Blocker != "" {
		t.Fatal(check.Blocker)
	}
	requestJSON[map[string]any](t, f.h, http.MethodPost, path, nil, http.StatusCreated)
	first := f.s.Runs()[0]
	if first.WorkflowID != wf.ID || first.ExecutionContext.DeliveryMode != "workspace_v1" {
		t.Fatal(first.WorkflowID, first.ExecutionContext)
	}
	first.Status = "failed"
	if err := f.s.PutRun(first); err != nil {
		t.Fatal(err)
	}
	for _, task := range f.s.Tasks() {
		task.Status = "failed"
		if err := f.s.PutTask(task); err != nil {
			t.Fatal(err)
		}
	}
	wf, _ = f.s.Workflow(wf.ID)
	wf.Name = "同ID改名后的产品流程"
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PublishWorkflow(wf.ID); err != nil {
		t.Fatal(err)
	}
	requestJSON[map[string]any](t, f.h, http.MethodPost, path, map[string]bool{"rerun": true}, http.StatusCreated)
	if len(f.s.Runs()) != 2 {
		t.Fatal("rerun did not create exactly one new run")
	}
	got, _ := f.s.Issue(issue.ID)
	if got.WorkflowID != wf.ID || got.Title != issue.Title {
		t.Fatal("rerun replaced issue or binding")
	}
	for _, run := range f.s.Runs() {
		if run.ExecutionContext.DeliveryMode != "workspace_v1" || len(run.RepositoryContexts()) != 0 {
			t.Fatal("source digest affected repository selection")
		}
	}
}
