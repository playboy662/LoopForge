package httpapi

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
)

func configuredAdmissionSandbox(t *testing.T, f approverFixture) string {
	t.Helper()
	box, ok := f.store.WorkflowSandbox(repo.TestNativeSandboxID)
	if !ok {
		t.Fatal("missing test sandbox")
	}
	box.ID, box.ProjectID, box.Shared = "configured-private", "approver-project", false
	if err := f.store.PutSandbox(box); err != nil {
		t.Fatal(err)
	}
	return box.ID
}

func TestConfiguredRepositoryPolicyKeepsUpstreamBaselineSelection(t *testing.T) {
	f := newApproverFixture(t)
	project, _ := f.store.Project("approver-project")
	wf := domain.WorkflowDefinition{ID: "custom-readonly-plan", Name: "自定义规划", ProjectID: project.ID, RepositoryPolicy: "optional", RepositoryReadOnly: true, SandboxProfileID: configuredAdmissionSandbox(t, f), Nodes: []domain.WorkflowNode{{ID: "sign", Type: "approval"}}}
	if err := f.store.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	issue := domain.Issue{ProjectID: project.ID}
	if got, err := issueDispatchRepositories(&deps{repo: f.store}, issue, project, wf.ID, true, ""); err != nil || len(got) != 0 {
		t.Fatalf("optional empty repository: %v, %v", got, err)
	}
	repository := domain.Repository{ID: "custom-plan-repo", Name: "Custom", ProjectID: project.ID, DefaultBranch: "main", IntegrateBranch: "integration"}
	if err := f.store.PutRepository(repository); err != nil {
		t.Fatal(err)
	}
	issue.RepositoryID = repository.ID
	issue.RepositoryBaseBranches = map[string]string{repository.ID: "release/selected"}
	got, err := issueDispatchRepositories(&deps{repo: f.store}, issue, project, wf.ID, true, "")
	if err != nil || len(got) != 1 || !got[0].ReadOnly || !got[0].ExplicitBaseBranch || got[0].BaseBranch != "release/selected" || got[0].RequireExistingWorkBranch {
		t.Fatalf("configured read-only lost the explicit scheduled baseline: %+v, %v", got, err)
	}
}

func TestConfiguredIssueAdmissionHTTP(t *testing.T) {
	f := newApproverFixture(t)
	w := domain.WorkflowDefinition{ID: "configured-request", Name: "任意流程", ProjectID: "approver-project", RequiresIssue: true, RepositoryPolicy: "optional", SandboxProfileID: configuredAdmissionSandbox(t, f),
		Nodes: []domain.WorkflowNode{{ID: "custom-signoff", Name: "确认", Type: "approval", RequireApprovers: true, Approvers: &domain.NodeApprovers{UserIDs: []int64{f.designated.ID}}}}}
	if err := f.store.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", "/api/workflows/"+w.ID+"/publish", nil, 200)
	w, _ = f.store.Workflow(w.ID)
	if !w.RequiresIssue {
		t.Fatal("published declaration lost")
	}
	body := map[string]any{"workflowId": w.ID, "projectId": w.ProjectID, "input": "保留原文"}
	check := requestJSONAuthed[engine.SOPRunPreflight](t, f.api, f.owner, "POST", "/api/runs/preflight", body, 200)
	if !strings.Contains(check.Blocker, "已保存的需求") {
		t.Fatalf("missing issue passed preflight: %+v", check)
	}
	requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", "/api/runs", body, 409)
	if len(f.store.Runs()) != 0 {
		t.Fatal("rejected start created a run")
	}
	issue := domain.Issue{ID: "TESTA-1", ProjectID: w.ProjectID, Title: "原需求", Description: "保留原文", WorkflowID: w.ID, Status: "todo", AssigneeUserID: f.owner.ID}
	if err := f.store.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	path := "/api/issues/" + issue.ID + "/dispatch"
	check = requestJSONAuthed[engine.SOPRunPreflight](t, f.api, f.owner, "POST", path+"-preflight", nil, 200)
	if check.Blocker != "" {
		t.Fatal(check.Blocker)
	}
	requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", path, nil, 201)
	runs := f.store.Runs()
	if len(runs) != 1 || runs[0].ExecutionContext.IssueID != issue.ID || runs[0].ExecutionContext.ProjectID != w.ProjectID {
		t.Fatalf("dispatch lost association: %+v", runs)
	}
	// A completed dispatch may be run again through the ordinary explicit path.
	run, _ := f.store.RunState(runs[0].ID)
	run.Status = "failed"
	for _, node := range run.Nodes {
		node.Status = "failed"
	}
	if err := f.store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", path, map[string]any{"rerun": true}, 201)
	if len(f.store.Runs()) != 2 {
		t.Fatal("legal rerun did not create exactly one additional run")
	}
	gotIssue, _ := f.store.Issue(issue.ID)
	if gotIssue.Title != issue.Title || gotIssue.Description != issue.Description {
		t.Fatal("dispatch changed original requirement")
	}
	// Explicitly switching the rule off restores ordinary manual admission.
	w.RequiresIssue = false
	requestJSONAuthed[domain.WorkflowDefinition](t, f.api, f.owner, "PUT", "/api/workflows", w, 200)
	requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", "/api/workflows/"+w.ID+"/publish", nil, 200)
	check = requestJSONAuthed[engine.SOPRunPreflight](t, f.api, f.owner, "POST", "/api/runs/preflight", body, 200)
	if check.Blocker != "" {
		t.Fatal(check.Blocker)
	}
	requestJSONAuthed[domain.Run](t, f.api, f.owner, "POST", "/api/runs", body, http.StatusCreated)
}

func TestConfiguredRefreshRejectsBeforeChangingFrozenStateHTTP(t *testing.T) {
	for _, missing := range []string{"approver", "issue", "rule-off", "replace-reviewer", "remove-gate", "rule-off-routed"} {
		t.Run(missing, func(t *testing.T) {
			f := newApproverFixture(t)
			run := f.waitingRun(t, "configured-refresh-"+missing)
			w := run.WorkflowSnapshot
			w.ProjectID, w.SandboxProfileID = "approver-project", configuredAdmissionSandbox(t, f)
			w.Nodes[0].ScriptLanguage, w.Nodes[0].Script = "shell", "true"
			w.Nodes[1].RequireApprovers = true
			if err := f.store.PutWorkflow(w); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.PublishWorkflow(w.ID); err != nil {
				t.Fatal(err)
			}
			w, _ = f.store.Workflow(w.ID)
			run.WorkflowID, run.WorkflowSnapshot = w.ID, w
			if missing == "rule-off-routed" {
				run.Nodes["build"].RouteDecision = &domain.RouteDecision{}
			}
			run.Events = append(run.Events, domain.RunEvent{ID: "old-decision", RunID: run.ID, NodeID: "build", Type: "node.approved", Decision: &domain.GateDecision{ActorID: f.designated.ID, Workflow: w.Name, Node: "build", Attempt: 1}})
			if err := f.store.PutRun(run); err != nil {
				t.Fatal(err)
			}
			before, _ := f.store.RunState(run.ID)
			requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", "/api/runs/"+run.ID+"/approve", map[string]any{"nodeId": "gate"}, 403)
			requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", "/api/workflows/"+w.ID+"/enabled", map[string]bool{"enabled": false}, 200)
			w, _ = f.store.Workflow(w.ID)
			switch missing {
			case "approver":
				w.Nodes[1].Approvers = nil
			case "issue":
				w.RequiresIssue = true
			case "rule-off", "rule-off-routed":
				w.Nodes[1].RequireApprovers, w.Nodes[1].Approvers = false, nil
			case "replace-reviewer":
				w.Nodes[1].Approvers = &domain.NodeApprovers{UserIDs: []int64{f.owner.ID}}
			case "remove-gate":
				w.Nodes = w.Nodes[:1]
				w.Edges = nil
			}
			requestJSONAuthed[domain.WorkflowDefinition](t, f.api, f.owner, "PUT", "/api/workflows", w, 200)
			requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", "/api/workflows/"+w.ID+"/publish", nil, 200)
			requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", "/api/runs/"+run.ID+"/refresh-sop", nil, 409)
			after, _ := f.store.RunState(run.ID)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("rejected refresh changed snapshot, approval history or run state")
			}
			requestJSONAuthed[map[string]any](t, f.api, f.bystander, "POST", "/api/runs/"+run.ID+"/approve", map[string]any{"nodeId": "gate"}, 403)
			requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", "/api/runs/"+run.ID+"/approve", map[string]any{"nodeId": "gate"}, 403)
			requestJSONAuthed[map[string]any](t, f.api, f.designated, "POST", "/api/runs/"+run.ID+"/approve", map[string]any{"nodeId": "gate", "expected": domain.NodeDecisionExpectation{Status: "waiting_approval", Attempt: 1}}, 200)
		})
	}
}

func TestConfiguredRefreshLeavesUnconfiguredApprovalSemantics(t *testing.T) {
	f := newApproverFixture(t)
	run := f.waitingRun(t, "ordinary-refresh")
	w := run.WorkflowSnapshot
	w.ProjectID, w.SandboxProfileID = "approver-project", configuredAdmissionSandbox(t, f)
	w.Nodes[0].ScriptLanguage, w.Nodes[0].Script = "shell", "true"
	if err := f.store.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.PublishWorkflow(w.ID); err != nil {
		t.Fatal(err)
	}
	w, _ = f.store.Workflow(w.ID)
	run.WorkflowID, run.WorkflowSnapshot = w.ID, w
	if err := f.store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	w.Nodes[1].Approvers = nil
	requestJSONAuthed[domain.WorkflowDefinition](t, f.api, f.owner, "PUT", "/api/workflows", w, 200)
	requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", "/api/workflows/"+w.ID+"/publish", nil, 200)
	requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", "/api/runs/"+run.ID+"/refresh-sop", nil, 200)
	got, _ := f.store.RunState(run.ID)
	if got.WorkflowSnapshot.Nodes[1].RequireApprovers || !got.WorkflowSnapshot.Nodes[1].Approvers.Empty() {
		t.Fatal("ordinary approval refresh semantics changed")
	}
}
