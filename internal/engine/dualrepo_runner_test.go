package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

const testDualRepoFull = "generic-dualrepo-full"

func isReleasedBundleFixture(w domain.WorkflowDefinition) bool {
	return w.BuiltinOrigin != nil && w.BuiltinOrigin.Bundle == repo.DualRepoBundle
}

func copyDualFixture(s *repo.Store, id, name, project string) (domain.WorkflowDefinition, error) {
	request := repo.CatalogCopyRequest{ProjectID: project, RequestID: "fixture-" + id}
	for _, source := range s.GenericTemplates() {
		if !isReleasedBundleFixture(source.Workflow) {
			continue
		}
		target := id + "-" + strings.TrimPrefix(source.Workflow.ID, "generic-dualrepo-")
		if source.Workflow.ID == testDualRepoFull {
			target = id
		}
		request.Items = append(request.Items, repo.CatalogCopyItem{Kind: "workflows", ID: source.Workflow.ID, TargetID: target, Name: name})
	}
	result, err := s.CopyCatalog(request, func(string, bool) bool { return true })
	if err != nil {
		return domain.WorkflowDefinition{}, err
	}
	for _, item := range result.Items {
		if item.ID == testDualRepoFull {
			w, _ := s.Workflow(item.TargetID)
			return w, nil
		}
	}
	return domain.WorkflowDefinition{}, fmt.Errorf("missing fixture root")
}

func sevenGraphRunnerFixture(t *testing.T) (autoAssignFixture, string, string) {
	t.Helper()
	f := newAutoAssignFixture(t)
	issue := domain.Issue{ID: "seven-runner-issue", ProjectID: f.ec.ProjectID, Title: "Runner configuration", Status: "todo"}
	if err := f.s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	f.ec.IssueID = issue.ID
	f.machine("seven-shared", 1, false)
	f.machine("seven-platform", 0, false)
	if _, err := f.s.InstallDualRepoTemplates(); err != nil {
		t.Fatal(err)
	}
	root, err := copyDualFixture(f.s, "seven-follow-project", "七图跟随项目", f.ec.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range f.s.Agents() {
		if role.ProjectID == f.ec.ProjectID {
			role.ExecutorID = "codex"
			role.Model = "gpt-test"
			role.Disabled = false
			if err = f.s.PutAgent(role); err != nil {
				t.Fatal(err)
			}
			if _, err = f.s.SetAgentDisabled(role.ID, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, rule := range f.s.Rules() {
		if rule.ProjectID == f.ec.ProjectID {
			if err = f.s.SetAssetDisabled("rules", rule.ID, f.ec.ProjectID, "", 0, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, skill := range f.s.Skills() {
		if skill.ProjectID == f.ec.ProjectID {
			if err = f.s.SetAssetDisabled("skills", skill.ID, f.ec.ProjectID, "", 0, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, box := range f.s.Sandboxes() {
		if box.ProjectID == f.ec.ProjectID {
			if err = f.s.SetAssetDisabled("sandboxes", box.ID, f.ec.ProjectID, "", 0, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	var children []string
	for _, w := range f.s.Workflows() {
		if w.ProjectID != f.ec.ProjectID || w.BuiltinOrigin == nil {
			continue
		}
		// This executor fixture explicitly tests standalone product without a
		// repository. The released child template itself keeps default policy.
		if w.BuiltinOrigin.Source == "generic-dualrepo-product" {
			w.RepositoryPolicy = "optional"
		}
		for i := range w.Nodes {
			w.Nodes[i].ExecutionRunnerID = ""
			if w.Nodes[i].Type == "approval" {
				w.Nodes[i].Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleOwner}}
			}
		}
		if err = f.s.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
		if w.ID != root.ID {
			children = append(children, w.ID)
		}
	}
	// Publish all definitions, then enable in the configured dependency order.
	for _, id := range append(children, root.ID) {
		if _, err = f.s.PublishWorkflow(id); err != nil {
			t.Fatal(err)
		}
	}
	remaining := append(children, root.ID)
	for len(remaining) > 0 {
		progress := false
		next := []string{}
		for _, id := range remaining {
			w, _ := f.s.Workflow(id)
			ready := true
			for _, input := range w.Inputs {
				source, ok := f.s.Workflow(input.WorkflowID)
				ready = ready && ok && !source.Disabled
			}
			for _, node := range w.Nodes {
				if node.Type == "sop" {
					child, ok := f.s.Workflow(node.SOPWorkflowID)
					ready = ready && ok && !child.Disabled
				}
			}
			if !ready {
				next = append(next, id)
				continue
			}
			if _, err = f.s.SetWorkflowDisabled(id, false); err != nil {
				t.Fatal(err)
			}
			progress = true
		}
		if !progress {
			t.Fatal("fixture has cyclic or invalid configured dependencies", next)
		}
		remaining = next
	}
	f.e.WorkspaceCheckpointTransport = func(_ context.Context, _ domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		raw, _ := json.Marshal(domain.CodexSandboxResult{Version: "0.180.0"})
		return domain.RunnerWorkspaceResponse{Status: 200, Payload: raw}, nil
	}
	return f, root.ID, root.ID + "-product"
}

func sevenGraphChildContext(t *testing.T, e *Engine, parent domain.Run) domain.TelemetryContext {
	t.Helper()
	if err := e.updateRunErr(parent.ID, func(run *domain.Run) {
		run.Status = "running"
		run.Nodes["product"].Status, run.Nodes["product"].Attempt = "running", 1
	}); err != nil {
		t.Fatal(err)
	}
	ec := parent.ExecutionContext
	ec.ParentRunID, ec.ParentNodeID, ec.WorkspaceRunID = parent.ID, "product", workspaceRunID(parent)
	ec.RunID, ec.WorkflowID = "", ""
	return ec
}

func TestSevenGraphsFollowProjectDefaultsForIndependentAndParentStarts(t *testing.T) {
	for _, mode := range []string{domain.RunnerSelectionModeAuto, "fixed", domain.RunnerSelectionModePlatform} {
		t.Run(mode, func(t *testing.T) {
			f, root, product := sevenGraphRunnerFixture(t)
			machine := ""
			if mode == "fixed" {
				machine = "seven-shared"
			}
			if err := f.s.SetProjectRunnerPreference(1, f.ec.ProjectID, machine, map[bool]string{true: mode}[mode != "fixed"]); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{product, root} {
				check, err := f.e.PreflightSOPRun(t.Context(), id, nil, f.ec)
				if err != nil {
					t.Fatal("preflight", id, err)
				}
				run, err := f.e.StartWithRepositories(t.Context(), id, "Isolated execution disabled", nil, f.ec)
				if err != nil {
					t.Fatal("start", id, err)
				}
				if run.ExecutionContext.ExecutionRunnerID == "" || check.Machine == "" {
					t.Fatalf("unresolved target: %+v %+v", run.ExecutionContext, check)
				}
				if mode == "fixed" && run.ExecutionContext.ExecutionRunnerID != "seven-shared" {
					t.Fatal("fixed runner ignored")
				}
				if mode == domain.RunnerSelectionModePlatform && run.ExecutionContext.ExecutionRunnerID != "seven-platform" {
					t.Fatal("platform pool rejected")
				}
				if id == root {
					ec := sevenGraphChildContext(t, f.e, run)
					child, err := f.e.startWithRepositories(t.Context(), product, "Isolated child", nil, ec, true)
					if err != nil {
						t.Fatal("child", err)
					}
					if child.ExecutionContext.ExecutionRunnerID != run.ExecutionContext.ExecutionRunnerID {
						t.Fatal("child changed workspace machine")
					}
				}
			}
		})
	}
}

func TestSevenGraphsExplicitRunnerStillFailsWhenSharingIsRevoked(t *testing.T) {
	f, _, product := sevenGraphRunnerFixture(t)
	w, _ := f.s.Workflow(product)
	w.Nodes[0].ExecutionRunnerID = "seven-shared"
	if err := f.s.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetRunnerSharedProjects("seven-shared", 1, nil); err != nil {
		t.Fatal(err)
	}
	before := len(f.s.Runs())
	if _, err := f.e.PreflightSOPRun(t.Context(), product, nil, f.ec); err == nil {
		t.Fatal("revoked explicit machine passed preflight")
	}
	if _, err := f.e.StartWithRepositories(t.Context(), product, "Rejected", nil, f.ec); err == nil {
		t.Fatal("revoked explicit machine started")
	}
	if len(f.s.Runs()) != before {
		t.Fatal("rejected start created a run")
	}
}

func TestSevenGraphsIssueRunnerUsesOrdinaryPriorityOverUnusedBindings(t *testing.T) {
	for _, scenario := range []string{"root-revoked", "child-revoked", "parent-child-conflict"} {
		t.Run(scenario, func(t *testing.T) {
			f, root, product := sevenGraphRunnerFixture(t)
			f.machine("seven-other", 1, false)
			ec := f.ec
			ec.IssueRunnerID = "seven-other"
			bind := func(id, runner string) {
				w, _ := f.s.Workflow(id)
				w.Nodes[0].ExecutionRunnerID = runner
				if err := f.s.PutWorkflow(w); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "child-revoked" {
				bind(product, "seven-shared")
			} else {
				bind(root, "seven-shared")
			}
			if scenario == "parent-child-conflict" {
				bind(product, "seven-other")
			} else if err := f.s.SetRunnerSharedProjects("seven-shared", 1, nil); err != nil {
				t.Fatal(err)
			}
			before := len(f.s.Runs())
			// Without a requirement override these are the actual selected
			// bindings, and ordinary authorization/conflict checks still reject.
			if _, err := f.e.PreflightSOPRun(t.Context(), root, nil, f.ec); err == nil {
				t.Fatal("invalid effective binding passed preflight")
			}
			if _, err := f.e.StartWithRepositories(t.Context(), root, "Rejected", nil, f.ec); err == nil {
				t.Fatal("invalid effective binding started")
			}
			if len(f.s.Runs()) != before {
				t.Fatal("rejected start created a run")
			}
			if _, err := f.e.PreflightSOPRun(t.Context(), root, nil, ec); err != nil {
				t.Fatal("ordinary requirement priority rejected:", err)
			}
			run, err := f.e.StartWithRepositories(t.Context(), root, "Isolated requirement override; execution disabled", nil, ec)
			if err != nil || run.ExecutionContext.ExecutionRunnerID != "seven-other" {
				t.Fatalf("selected requirement machine: %+v, %v", run.ExecutionContext, err)
			}
		})
	}
}

func TestSevenGraphsValidIssueRunnerKeepsPriority(t *testing.T) {
	f, root, _ := sevenGraphRunnerFixture(t)
	f.machine("seven-other", 1, false)
	w, _ := f.s.Workflow(root)
	w.Nodes[0].ExecutionRunnerID = "seven-shared"
	if err := f.s.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	ec := f.ec
	ec.IssueRunnerID = "seven-other"
	if _, err := f.e.PreflightSOPRun(t.Context(), root, nil, ec); err != nil {
		t.Fatal(err)
	}
	run, err := f.e.StartWithRepositories(t.Context(), root, "Valid issue runner", nil, ec)
	if err != nil || run.ExecutionContext.ExecutionRunnerID != "seven-other" {
		t.Fatal("valid issue selection lost priority", run.ExecutionContext, err)
	}
}

func TestSevenGraphsExplicitOfflineRunnerDoesNotFallBack(t *testing.T) {
	f, _, product := sevenGraphRunnerFixture(t)
	w, _ := f.s.Workflow(product)
	w.Nodes[0].ExecutionRunnerID = "seven-shared"
	if err := f.s.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	if err := f.s.MarkRunnerOffline("seven-shared", time.Now()); err != nil {
		t.Fatal(err)
	}
	before := len(f.s.Runs())
	if _, err := f.e.PreflightSOPRun(t.Context(), product, nil, f.ec); err == nil {
		t.Fatal("offline explicit runner passed preflight")
	}
	if _, err := f.e.StartWithRepositories(t.Context(), product, "Rejected", nil, f.ec); err == nil {
		t.Fatal("offline explicit runner fell back")
	}
	if len(f.s.Runs()) != before {
		t.Fatal("offline start wrote a run")
	}
}

func TestSevenGraphsChildCannotChangeAdmittedWorkspaceMachine(t *testing.T) {
	f, root, product := sevenGraphRunnerFixture(t)
	f.machine("seven-other", 1, false)
	if err := f.s.SetProjectDefaultRunner(1, f.ec.ProjectID, "seven-shared"); err != nil {
		t.Fatal(err)
	}
	parent, err := f.e.StartWithRepositories(t.Context(), root, "Parent", nil, f.ec)
	if err != nil {
		t.Fatal(err)
	}
	w, _ := f.s.Workflow(product)
	w.Nodes[0].ExecutionRunnerID = "seven-other"
	if err = f.s.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	ec := parent.ExecutionContext
	ec.ParentRunID, ec.ParentNodeID, ec.RunID, ec.WorkflowID = parent.ID, "product", "", ""
	before := len(f.s.Runs())
	if _, err = f.e.startWithRepositories(t.Context(), product, "Rejected", nil, ec, true); err == nil {
		t.Fatal("child changed its admitted workspace machine")
	}
	if len(f.s.Runs()) != before {
		t.Fatal("conflicting child wrote a run")
	}
}

func TestSevenGraphsRevokedProjectPreferenceUsesOrdinaryDefaultResolution(t *testing.T) {
	f, _, product := sevenGraphRunnerFixture(t)
	if err := f.s.SetProjectDefaultRunner(1, f.ec.ProjectID, "seven-shared"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetRunnerSharedProjects("seven-shared", 1, nil); err != nil {
		t.Fatal(err)
	}
	if defaults := f.s.ResolveRunnerDefaults(1, f.ec.ProjectID); defaults.ProjectRunnerID != "" {
		t.Fatal("revoked fixed preference remained")
	}
	// Explicit platform selection uses the existing default resolver. It does
	// not turn an invalid explicit workflow binding into automatic fallback.
	if err := f.s.SetProjectRunnerPreference(1, f.ec.ProjectID, "", domain.RunnerSelectionModePlatform); err != nil {
		t.Fatal(err)
	}
	run, err := f.e.StartWithRepositories(t.Context(), product, "Follow current project setting", nil, f.ec)
	if err != nil || run.ExecutionContext.ExecutionRunnerID != "seven-platform" {
		t.Fatal("ordinary project resolution rejected", run.ExecutionContext, err)
	}
}
