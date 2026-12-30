package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
)

func TestWorkspaceIssueDispatchUsesRealModeAndPreservesExistingCopies(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	f.e.ConfigureExecution("", "", 0, false)
	if _, err := f.s.InstallDualRepoTemplates(); err != nil {
		t.Fatal(err)
	}
	copied, err := f.s.CopyCatalog(repo.CatalogCopyRequest{ProjectID: "platform", RequestID: "workspace-test-copy", Items: []repo.CatalogCopyItem{{Kind: "workflows", ID: repo.DualRepoFull, TargetID: "existing-yongan-copy", Name: "已有正式七图"}}}, func(string, bool) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	root, _ := f.s.Workflow(copied.Items[0].TargetID)
	for _, role := range f.s.Agents() {
		if role.ProjectID != "platform" || role.CopyOrigin == nil {
			continue
		}
		role.ExecutorID, role.Model, role.Disabled = "codex", "gpt-test", false
		if err := f.s.PutAgent(role); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.SetAgentDisabled(role.ID, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, asset := range f.s.Rules() {
		if asset.ProjectID == "platform" && asset.CopyOrigin != nil {
			if err := f.s.SetAssetDisabled("rules", asset.ID, "platform", "", 0, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, asset := range f.s.Skills() {
		if asset.ProjectID == "platform" && asset.CopyOrigin != nil {
			if err := f.s.SetAssetDisabled("skills", asset.ID, "platform", "", 0, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, asset := range f.s.Sandboxes() {
		if asset.ProjectID == "platform" && asset.CopyOrigin != nil {
			if err := f.s.SetAssetDisabled("sandboxes", asset.ID, "platform", "", 0, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	var ids []string
	for _, w := range f.s.Workflows() {
		if w.ProjectID != "platform" || w.CopyOrigin == nil {
			continue
		}
		for i := range w.Nodes {
			w.Nodes[i].ExecutionRunnerID = ""
			if w.Nodes[i].Type == "approval" {
				w.Nodes[i].Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleOwner}}
			}
			if w.ID == root.ID && w.Nodes[i].ID == "start" {
				w.Nodes[i].WorkspaceExecution.Script += "\nprint('EXISTING-CUSTOM-START')\n"
			}
		}
		if err := f.s.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
		if w.ID != root.ID {
			ids = append(ids, w.ID)
		}
	}
	ids = append(ids, root.ID)
	published := map[string]bool{}
	var publish func(string)
	publish = func(id string) {
		if published[id] {
			return
		}
		w, _ := f.s.Workflow(id)
		for _, input := range w.Inputs {
			publish(input.WorkflowID)
		}
		for _, node := range w.Nodes {
			if node.Type == "sop" {
				publish(node.SOPWorkflowID)
			}
		}
		if _, err := f.s.PublishWorkflow(id); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.SetWorkflowDisabled(id, false); err != nil {
			t.Fatal(err)
		}
		published[id] = true
	}
	for _, id := range ids {
		publish(id)
	}
	runner := domain.Runner{ID: "workspace-http-runner", Name: "isolated", OwnerUserID: f.user.ID, RunnerVersion: "99.0.0", Status: domain.RunnerStatusOnline, OS: "linux", Runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: domain.RuntimeStatusOnline}, {Provider: "codex", Status: domain.RuntimeStatusOnline, AuthMode: domain.RuntimeAuthLocal}}}
	if err := f.s.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetRunnerSharedProjects(runner.ID, f.user.ID, []string{"platform"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetProjectRunnerPreference(f.user.ID, "platform", runner.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.e.WorkspaceCheckpointTransport = func(_ context.Context, _ domain.Run, _ domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		raw, _ := json.Marshal(domain.CodexSandboxResult{Version: "0.180.0"})
		return domain.RunnerWorkspaceResponse{Status: 200, Payload: raw}, nil
	}
	issue := domain.Issue{ID: "workspace-http-issue", ProjectID: "platform", Title: "无仓真实开发", Status: "todo", WorkflowID: root.ID, AssigneeUserID: f.user.ID}
	if err := f.s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	before, _ := f.s.Workflow(root.ID)
	preflight := cvBRequest(t, f, http.MethodPost, "/api/issues/"+issue.ID+"/dispatch-preflight", map[string]any{}, true)
	var plan engine.SOPRunPreflight
	if preflight.Code != http.StatusOK || json.Unmarshal(preflight.Body.Bytes(), &plan) != nil || plan.Blocker != "" {
		t.Fatal(preflight.Code, preflight.Body.String())
	}
	response := cvBRequest(t, f, http.MethodPost, "/api/issues/"+issue.ID+"/dispatch", map[string]any{}, true)
	if response.Code < 200 || response.Code > 299 {
		t.Fatal(response.Code, response.Body.String())
	}
	var admitted domain.Run
	for _, run := range f.s.Runs() {
		if run.ExecutionContext.IssueID == issue.ID {
			admitted = run
		}
	}
	if admitted.ID == "" || admitted.ExecutionContext.DeliveryMode != "workspace_v1" || len(admitted.RepositoryContexts()) != 0 {
		t.Fatal("no real workspace run", response.Body.String())
	}
	if !strings.Contains(admitted.WorkflowSnapshot.Nodes[0].Script, "EXISTING-CUSTOM-START") || !strings.Contains(admitted.WorkflowSnapshot.Nodes[0].Script, "_ws_init()") {
		t.Fatal("existing root not adapted in snapshot")
	}
	after, _ := f.s.Workflow(root.ID)
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	if string(a) != string(b) {
		t.Fatal("dispatch changed existing catalog IDs, references, approval or custom start")
	}
	// Manual standalone stages must show the same missing-original blocker as
	// actual admission, without creating another run or treating them as plans.
	count := len(f.s.Runs())
	for _, suffix := range []string{"architecture", "cases", "development", "testing", "delivery"} {
		body := map[string]any{"workflowId": root.ID + "-" + suffix, "projectId": "platform", "issueId": issue.ID}
		check := cvBRequest(t, f, http.MethodPost, "/api/runs/preflight", body, true)
		start := cvBRequest(t, f, http.MethodPost, "/api/runs", body, true)
		var preflight engine.SOPRunPreflight
		if check.Code != http.StatusOK || json.Unmarshal(check.Body.Bytes(), &preflight) != nil || preflight.Blocker == "" || start.Code < 400 {
			t.Fatal("missing originals accepted", suffix, check.Code, check.Body.String(), start.Code, start.Body.String())
		}
	}
	if len(f.s.Runs()) != count {
		t.Fatal("rejected standalone admission created a run")
	}
	// A newly configured but invalid Git binding may never fall back to workspace.
	project, _ := f.s.Project("platform")
	project.DefaultRepositoryID = "configured-but-invalid"
	if err := f.s.PutProject(project); err != nil {
		t.Fatal(err)
	}
	d := &deps{repo: f.s, engine: f.e}
	if _, err := planIssueDispatch(d, dispatchRequest{IssueID: issue.ID, WorkflowID: root.ID, Rerun: true, TriggerUserID: f.user.ID}, issue, f.user.ID); err == nil {
		t.Fatal("invalid configured Git silently degraded")
	}
}
