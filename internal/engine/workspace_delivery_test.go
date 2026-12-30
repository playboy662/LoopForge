package engine

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"strings"
	"testing"
)

func workspaceTechnicalFixture() map[string]any {
	return map[string]any{"deliveryMode": workspaceDeliveryMode, "repositories": []any{}, "deployables": []any{}, "missing": []any{},
		"workspace":      map[string]any{"root": "app", "sourcePaths": []any{"src", "assets", "build.py", "test.py", "run.sh"}},
		"services":       []any{map[string]any{"id": "web", "kind": "frontend", "changeRequired": true, "path": ".", "deployableIds": []any{}, "buildCommand": "python3 build.py", "testCommand": "python3 test.py"}},
		"deliveryPolicy": map[string]any{"scope": "workspace"}}
}

func TestWorkspaceModeIsAdmissionOwnedAndKeepsExistingCopies(t *testing.T) {
	f, root, _ := sevenGraphRunnerFixture(t)
	w, _ := f.s.Workflow(root)
	w.Nodes[0].WorkspaceExecution.Script += "\nprint('CUSTOM-START-RETAINED')\n"
	if err := f.s.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	r, err := f.e.StartWithRepositories(t.Context(), root, "isolated", nil, f.ec)
	if err != nil {
		t.Fatal(err)
	}
	if r.ExecutionContext.DeliveryMode != workspaceDeliveryMode || !strings.Contains(r.WorkflowSnapshot.Nodes[0].Script, "CUSTOM-START-RETAINED") || !strings.Contains(r.WorkflowSnapshot.Nodes[0].Script, "_ws_init()") {
		t.Fatal("existing customized start was not adapted in snapshot")
	}
	stored, _ := f.s.Workflow(root)
	if stored.Nodes[0].WorkspaceExecution.Script != w.Nodes[0].WorkspaceExecution.Script || stored.ID != root {
		t.Fatal("catalog copy was modified")
	}
	p, _ := f.s.Project(f.ec.ProjectID)
	p.DefaultRepositoryID = "configured-but-invalid"
	if err = f.s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	ec := f.ec
	ec.DeliveryMode = workspaceDeliveryMode
	if err = f.e.BindWorkflowRepositoryMode(w, nil, &ec); err == nil {
		t.Fatal("configured repository silently degraded")
	}
	ec.DeliveryMode = workspaceDeliveryMode
	if err = f.e.BindWorkflowRepositoryMode(w, []domain.RepositoryContext{{RepositoryID: "bad", CloneURL: "invalid"}}, &ec); err != nil || ec.DeliveryMode != gitDeliveryMode {
		t.Fatal("invalid/unauthorized repository selected workspace mode", err)
	}
}

func TestWorkspaceRefreshKeepsAdmittedAdapterAndApprovals(t *testing.T) {
	f, root, product := sevenGraphRunnerFixture(t)
	for _, id := range []string{root, product} {
		w, _ := f.s.Workflow(id)
		for i := range w.Nodes {
			if w.Nodes[i].Type == "approval" {
				w.Nodes[i].Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}
			}
		}
		if err := f.s.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
		r, err := f.e.StartWithRepositories(t.Context(), id, "isolated snapshot refresh", nil, f.ec)
		if err != nil {
			t.Fatal(err)
		}
		r.Status = "failed"
		if err = f.s.PutRun(r); err != nil {
			t.Fatal(err)
		}
		w, _ = f.s.Workflow(id)
		w.Name += " renamed"
		if err = f.s.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
		if err = f.e.RefreshRunSOP(r.ID); err != nil {
			t.Fatal(err)
		}
		got, _ := f.s.RunState(r.ID)
		if got.ExecutionContext.DeliveryMode != workspaceDeliveryMode || !strings.Contains(got.WorkflowSnapshot.Nodes[0].Script, "_ws_init()") {
			t.Fatal("refresh replaced the workspace snapshot with Git scripts")
		}
		for _, n := range got.WorkflowSnapshot.Nodes {
			if n.Type == "approval" && (n.Approvers == nil || !n.Approvers.Allows(f.ec.ResponsibleUserID, domain.Project{}, f.ec.ResponsibleUserID)) {
				t.Fatal("refresh lost responsible-only human review")
			}
		}
		stored, _ := f.s.Workflow(id)
		if strings.Contains(stored.Nodes[0].Script, "_ws_init()") {
			t.Fatal("refresh wrote its workspace adapter into the project definition")
		}
	}
}

func TestWorkspaceRunnerRequiresFormalArtifactTransfer(t *testing.T) {
	f, root, _ := sevenGraphRunnerFixture(t)
	if err := f.s.SetProjectRunnerPreference(1, f.ec.ProjectID, "seven-shared", ""); err != nil {
		t.Fatal(err)
	}
	runner, _ := f.s.Runner("seven-shared")
	runner.RunnerVersion = "0.12.9"
	if err := f.s.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	before := len(f.s.Runs())
	if _, err := f.e.PreflightSOPRun(t.Context(), root, nil, f.ec); err == nil || !strings.Contains(err.Error(), "产物传输") {
		t.Fatal("old runner preflight", err)
	}
	if _, err := f.e.StartWithRepositories(t.Context(), root, "isolated", nil, f.ec); err == nil || !strings.Contains(err.Error(), "产物传输") {
		t.Fatal("old runner admitted", err)
	}
	if len(f.s.Runs()) != before {
		t.Fatal("rejected admission created a run")
	}
	if err := f.e.requireWorkspaceDeliveryRunner(gitDeliveryMode, runner.ID); err != nil {
		t.Fatal("legacy Git changed", err)
	}
	runner.RunnerVersion = domain.RunnerVersionArtifactTransfer
	if err := f.s.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	if err := f.e.requireWorkspaceDeliveryRunner(workspaceDeliveryMode, runner.ID); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceCustomExecutionScriptRequiresExplicitUpdate(t *testing.T) {
	for source, nodeID := range map[string]string{"generic-dualrepo-development": "package-test", "generic-dualrepo-testing": "qa-prepare", "generic-dualrepo-delivery": "acceptance-merge"} {
		w, err := repo.ReleasedDualRepoWorkflow(source)
		if err != nil {
			t.Fatal(err)
		}
		for i := range w.Nodes {
			if w.Nodes[i].ID == nodeID {
				w.Nodes[i].Script += "\nprint('CUSTOM-KEEP')\n"
				w.Nodes[i].WorkspaceExecution.Script += "\nprint('CUSTOM-WORKSPACE')\n"
			}
		}
		if got, err := adaptWorkspaceDelivery(w, domain.TelemetryContext{DeliveryMode: workspaceDeliveryMode}); err != nil || !strings.Contains(reviewNode(got, nodeID).Script, "CUSTOM-WORKSPACE") || strings.Contains(reviewNode(got, nodeID).Script, "CUSTOM-KEEP") {
			t.Fatal("explicit workspace script was ignored:", nodeID, err)
		}
		if got, err := adaptWorkspaceDelivery(w, domain.TelemetryContext{DeliveryMode: gitDeliveryMode}); err != nil || reviewNode(got, nodeID).Script != reviewNode(w, nodeID).Script {
			t.Fatal("Git snapshot changed:", nodeID, err)
		}
	}
}
