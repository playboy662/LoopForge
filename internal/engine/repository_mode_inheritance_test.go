package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

func TestRepositoryModeChildUsesFrozenParent(t *testing.T) {
	for _, mode := range []string{workspaceDeliveryMode, gitDeliveryMode} {
		t.Run(mode, func(t *testing.T) {
			e, st := cvEEngine(t)
			child := domain.WorkflowDefinition{ID: "renamed-child", ProjectID: "platform"}
			parent := domain.Run{ID: "frozen-parent", WorkflowID: "arbitrary-root", Status: "running",
				WorkflowSnapshot: domain.WorkflowDefinition{ID: "arbitrary-root", Nodes: []domain.WorkflowNode{{ID: "invoke", Type: "sop", SOPWorkflowID: child.ID}}},
				ExecutionContext: domain.TelemetryContext{ProjectID: "platform", IssueID: "one-issue", ResponsibleUserID: 1, DeliveryMode: mode},
				Nodes:            map[string]*domain.NodeRun{"invoke": {Status: "running", Attempt: 1}}}
			if mode == gitDeliveryMode {
				parent.Repositories = []domain.RepositoryContext{{RepositoryID: "a", CloneURL: "https://example.invalid/a", WorkspaceDir: "service", BaseBranch: "release", WorkBranch: "feature/frozen"}}
			}
			if err := st.PutRun(parent); err != nil {
				t.Fatal(err)
			}
			project, _ := st.Project("platform")
			project.DefaultRepositoryID = "changed-after-parent-start"
			if err := st.PutProject(project); err != nil {
				t.Fatal(err)
			}
			base := parent.ExecutionContext
			base.ParentRunID, base.ParentNodeID, base.WorkspaceRunID = parent.ID, "invoke", parent.ID
			for _, policy := range []string{"", "optional"} {
				child.RepositoryPolicy = policy
				ec := base
				if err := e.BindWorkflowRepositoryMode(child, parent.RepositoryContexts(), &ec); err != nil || ec.DeliveryMode != mode {
					t.Fatalf("default child re-inferred current project binding: %+v %v", ec, err)
				}
			}
			for _, scenario := range []string{"mode", "parent-node", "workspace", "user", "repositories", "policy"} {
				t.Run(scenario, func(t *testing.T) {
					ec, w := base, child
					repositories := slices.Clone(parent.RepositoryContexts())
					switch scenario {
					case "mode":
						ec.DeliveryMode = ""
					case "parent-node":
						ec.ParentNodeID = "other"
					case "workspace":
						ec.WorkspaceRunID = "other-workspace"
					case "user":
						ec.ResponsibleUserID++
					case "repositories":
						if len(repositories) == 0 {
							repositories = []domain.RepositoryContext{{RepositoryID: "injected"}}
						} else {
							repositories[0].WorkBranch = "feature/replaced"
						}
					case "policy":
						w.RepositoryPolicy = "required"
						if mode == gitDeliveryMode {
							w.RepositoryPolicy = "none"
						}
					}
					if err := e.BindWorkflowRepositoryMode(w, repositories, &ec); err == nil {
						t.Fatal("changed frozen context was accepted")
					}
				})
			}
		})
	}
}

func TestRepositoryModeRejectsNestedPolicyBeforeStart(t *testing.T) {
	for _, withRepo := range []bool{false, true} {
		e, st := cvEEngine(t)
		child := domain.WorkflowDefinition{ID: "policy-child", Name: "子流程", ProjectID: "platform", Nodes: []domain.WorkflowNode{{ID: "wait", Type: "approval"}}, RepositoryPolicy: "required"}
		repositories := []domain.RepositoryContext(nil)
		if withRepo {
			child.RepositoryPolicy = "none"
			repositories = []domain.RepositoryContext{{RepositoryID: "selected", CloneURL: "https://example.invalid/r"}}
		}
		if err := st.PutWorkflow(child); err != nil {
			t.Fatal(err)
		}
		root := domain.WorkflowDefinition{ID: "policy-root", Name: "任意主流程", ProjectID: "platform", RepositoryPolicy: "optional", Nodes: []domain.WorkflowNode{{ID: "child", Type: "sop", SOPWorkflowID: child.ID}}}
		if err := st.PutWorkflow(root); err != nil {
			t.Fatal(err)
		}
		ec := domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1}
		if _, err := e.PreflightSOPRun(t.Context(), root.ID, repositories, ec); err == nil || !strings.Contains(err.Error(), "模式冲突") {
			t.Fatalf("preflight: %v", err)
		}
		if _, err := e.StartWithRepositories(t.Context(), root.ID, "", repositories, ec); err == nil || !strings.Contains(err.Error(), "模式冲突") {
			t.Fatalf("start: %v", err)
		}
		if len(st.Runs()) != 0 {
			t.Fatal("conflicting root was persisted")
		}
	}
}

func TestRepositoryModeRealChildKeepsWorkspaceAfterProjectEdit(t *testing.T) {
	st, err := openPrivateExecutionTestStore()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	e := New(st, runtime.NewManagerWithLimit(t.TempDir(), 2))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = e.Drain(ctx)
	})
	child := domain.WorkflowDefinition{ID: "renamed-default-child", Name: "改名子流程", ProjectID: "platform", SandboxProfileID: "test-native",
		Nodes: []domain.WorkflowNode{{ID: "consume", Type: "script", ScriptLanguage: "shell", Script: "exit 51", WorkspaceExecution: &domain.WorkspaceExecution{ScriptLanguage: "shell", Script: "test \"$AGENTFLOW_DELIVERY_MODE\" = workspace_v1; test \"$AGENTFLOW_WORKSPACE_OWNER\" != \"$AGENTFLOW_RUN_ID\"; printf inherited > result.txt", ArtifactOutputs: []domain.ArtifactContract{{Name: "receipt", Path: "result.txt", Required: true}}}}}}
	root := domain.WorkflowDefinition{ID: "optional-root", Name: "可选仓库主流程", ProjectID: "platform", SandboxProfileID: "test-native", RepositoryPolicy: "optional",
		Nodes: []domain.WorkflowNode{{ID: "pause", Type: "approval"}, {ID: "child", Type: "sop", SOPWorkflowID: child.ID}}, Edges: []domain.WorkflowEdge{{Source: "pause", Target: "child"}}}
	for _, w := range []domain.WorkflowDefinition{child, root} {
		if err := st.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
	}
	run, err := e.StartWithRepositories(t.Context(), root.ID, "original request", nil, domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, st, run.ID, "waiting")
	project, _ := st.Project("platform")
	project.DefaultRepositoryID = "later-invalid-binding"
	if err := st.PutProject(project); err != nil {
		t.Fatal(err)
	}
	if err := e.Approve(run.ID, "pause", "continue original mode"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, st, run.ID, "succeeded")
	finished, _ := st.RunState(run.ID)
	nested, ok := st.RunState(finished.Nodes["child"].ChildRunID)
	if !ok || nested.Status != "succeeded" || nested.ExecutionContext.DeliveryMode != workspaceDeliveryMode || len(nested.RepositoryContexts()) != 0 || nested.WorkflowSnapshot.Nodes[0].Script != child.Nodes[0].WorkspaceExecution.Script {
		t.Fatalf("child lost frozen mode: %+v", nested)
	}
	stored, _ := st.Workflow(child.ID)
	if stored.RepositoryPolicy != "" || stored.Nodes[0].Script != "exit 51" {
		t.Fatal("runtime changed default child configuration")
	}
}
