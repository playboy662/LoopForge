package engine

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// Execute the actual terminal task payload after durable Runner dispatch. The
// isolated consumer replaces the network daemon, not the script or its guards.
func TestConfiguredWorkspaceRunnerStartPayload(t *testing.T) {
	for _, owner := range []string{"", "parent-workspace"} {
		t.Run("owner="+owner, func(t *testing.T) {
			e, s := newRecoveryEngine(t)
			e.ConfigureExecution("script-instance", "host", time.Minute, true)
			released, err := repo.ReleasedDualRepoWorkflow("generic-dualrepo-product")
			if err != nil {
				t.Fatal(err)
			}
			node := released.Nodes[0]
			node.ID, node.Name = "renamed-start", "任意起点"
			node.Script = node.WorkspaceExecution.Script
			node.WorkspaceExecution = nil
			wf := domain.WorkflowDefinition{ID: "custom-runner-flow", ProjectID: "platform", RepositoryPolicy: "optional", SandboxSnapshot: &domain.RunnerSandboxSpec{}, Nodes: []domain.WorkflowNode{node}}
			now := time.Now().UTC()
			machine := domain.Runner{ID: "env-runner", Name: "isolated", OwnerUserID: 1, Status: "online", LastSeenAt: &now, RunnerVersion: "99.0.0", Runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: "online"}}}
			if err = s.PutRunner(machine); err != nil {
				t.Fatal(err)
			}
			run := domain.Run{ID: "child-env-run", WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "running", ExecutionContext: domain.TelemetryContext{DeliveryMode: workspaceDeliveryMode, WorkspaceRunID: owner, ResponsibleUserID: 1, ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: machine.ID, ExecutionPinned: true, RunnerWorkspaceLayout: domain.RunnerWorkspaceLayoutShared}, Nodes: map[string]*domain.NodeRun{node.ID: {NodeID: node.ID, Status: "running", Attempt: 1}}}
			if owner != "" {
				parent := domain.Run{ID: owner, Status: "running", WorkflowID: "parent-flow", ExecutionContext: domain.TelemetryContext{DeliveryMode: workspaceDeliveryMode}, Nodes: map[string]*domain.NodeRun{"invoke": {NodeID: "invoke", Status: "running", ChildRunID: run.ID}}}
				if err = s.PutRun(parent); err != nil {
					t.Fatal(err)
				}
				run.ExecutionContext.ParentRunID, run.ExecutionContext.ParentNodeID = owner, "invoke"
			}
			if err = s.PutRun(run); err != nil {
				t.Fatal(err)
			}
			if err = s.TryAcquireRunLease(run.ID, "script-instance", 1, time.Minute); err != nil {
				t.Fatal(err)
			}
			run, _ = s.RunState(run.ID)
			workspace := t.TempDir()
			receipts := make(chan error, 1)
			e.SetRunnerDispatchNotify(func(string) {
				task, ok, claimErr := s.ClaimRunnerTask(machine.ID, []string{"terminal"}, time.Now(), time.Minute)
				if claimErr != nil || !ok {
					receipts <- fmt.Errorf("claim: %v %v", ok, claimErr)
					return
				}
				if task.Workspace != filepath.ToSlash(filepath.Join("runs", workspaceRunID(run), "workspace")) {
					receipts <- fmt.Errorf("workspace: %q", task.Workspace)
					return
				}
				if claimErr = s.StartRunnerTask(task.ID, machine.ID, time.Now()); claimErr != nil {
					receipts <- claimErr
					return
				}
				cmd := exec.CommandContext(t.Context(), "sh", "-c", task.Command)
				cmd.Dir = workspace
				output, scriptErr := cmd.CombinedOutput()
				status, message := domain.RunnerTaskSuccess, ""
				if scriptErr != nil {
					status, message = domain.RunnerTaskFailed, scriptErr.Error()
				}
				claimErr = s.CompleteRunnerTask(task.ID, machine.ID, status, nil, string(output), message, nil, nil, time.Now())
				if claimErr == nil {
					claimErr = scriptErr
				}
				e.NotifyRunnerTaskChanged(task.ID)
				receipts <- claimErr
			})
			script := node.Script + "\nprint(os.environ['AGENTFLOW_WORKSPACE_OWNER'])\n"
			command := e.bindScriptContext(run, node.ID, bindExecutionTarget("python3 -c "+shellSingleQuote(script), executionTarget{Scope: domain.ExecutionScopeRun}))
			sb := &runEnvironment{sandbox: &cvESandbox{id: "isolated", workspace: workspace}}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			output, err := e.dispatchRunnerScript(ctx, machine.ID, run, run.Generation, node.ID, "start-1", runnerWorkspaceRel(run, node.ID), "shell", command, "", nil, sb, "", "", "", domain.AgentAssetBundle{}, nil)
			if err != nil {
				t.Fatal(output, err)
			}
			if err = <-receipts; err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output, "当前需求交接身份已准备") || !strings.HasSuffix(strings.TrimSpace(output), workspaceRunID(run)) {
				t.Fatal(output)
			}
			stored, ok := s.RunnerTask(s.RunnerTasks()[0].ID)
			if !ok || stored.Status != domain.RunnerTaskSuccess {
				t.Fatal("terminal receipt was not committed")
			}
		})
	}
}
