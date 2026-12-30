package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

func TestAuthorizedCodexPreparationBeforeRun(t *testing.T) {
	for _, outcome := range []string{"0.180.0", "0.100.1", "0.177.3", "nightly-custom", "", "sandbox_cli_missing", "sandbox_prepare_failed", "sandbox_prepare_timeout", "revoke", "legacy"} {
		t.Run(outcome, func(t *testing.T) {
			f := newAutoAssignFixture(t)
			r := f.machine("prepare-machine", 1, false)
			r.RunnerVersion = domain.RunnerVersionCodexPrepare
			if outcome == "legacy" {
				r.RunnerVersion = domain.RunnerVersionCodexProbe
			}
			f.heartbeat(r, time.Now())
			ec := f.ec
			ec.ExecutionPinned, ec.ExecutionRunnerID = true, r.ID
			box := domain.SandboxProfile{ID: "prepare-box", Name: "Prepare box", ProjectID: ec.ProjectID, Driver: domain.SandboxDriverDocker,
				Environment: map[string]string{"PATH": "/image/bin:/bin", "PRIVATE_TOKEN": "must-not-transport"},
				Dockerfile:  &domain.SandboxDockerfile{Content: "FROM fixture", Files: map[string]string{"ca.crt": "new-ca"}}}
			if err := f.s.PutSandbox(box); err != nil {
				t.Fatal(err)
			}
			if err := f.s.PutAgent(domain.AgentDefinition{ID: "prepare-role", Name: "prepare", ProjectID: ec.ProjectID, ExecutorID: "codex", Model: "fixture"}); err != nil {
				t.Fatal(err)
			}
			wf := f.wf
			wf.ID = "codex-prepare-loop"
			wf.SandboxProfileID, wf.ProjectID = box.ID, ec.ProjectID
			wf.Nodes = []domain.WorkflowNode{{ID: "agent", Name: "agent", Type: "agent", AgentID: "prepare-role"}}
			f.putWorkflow(wf)
			prepared := 0
			f.e.WorkspaceCheckpointTransport = func(_ context.Context, run domain.Run, request domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
				if run.ExecutionContext.ExecutionRunnerID != r.ID {
					t.Fatal("wrong execution machine")
				}
				if request.Operation == domain.RunnerWorkspaceOperationCodexProbe {
					if request.Sandbox != nil {
						t.Fatal("read probe transported recipe")
					}
					return domain.RunnerWorkspaceResponse{Status: 200, Payload: []byte(`{"missingImage":true}`)}, nil
				}
				if request.Operation != domain.RunnerWorkspaceOperationCodexPrepare {
					t.Fatal("unexpected operation")
				}
				prepared++
				if request.Sandbox == nil || request.Sandbox.Dockerfile.Files["ca.crt"] != "new-ca" || request.Sandbox.Profile.Environment["PRIVATE_TOKEN"] != "" || request.CodexProbe.OwnerID != r.OwnerUserID {
					t.Fatal("recipe, owner or secret transport mismatch")
				}
				if len(f.s.Runs()) != 0 {
					t.Fatal("run persisted before preparation")
				}
				if outcome == "revoke" {
					if err := f.s.SetRunnerSharedProjects(r.ID, r.OwnerUserID, nil); err != nil {
						t.Fatal(err)
					}
				}
				result := fmt.Sprintf(`{"executable":true,"version":%q}`, outcome)
				if strings.HasPrefix(outcome, "sandbox_") {
					result = fmt.Sprintf(`{"failure":%q}`, outcome)
				}
				if outcome == "revoke" {
					result = `{"version":"0.180.0"}`
				}
				return domain.RunnerWorkspaceResponse{Status: 200, Payload: []byte(result)}, nil
			}
			check, err := f.e.PreflightSOPRun(t.Context(), wf.ID, nil, ec)
			if err != nil || prepared != 0 || !strings.Contains(strings.Join(check.Warnings, " "), "确认启动后") {
				t.Fatalf("preview built or blocked: %+v %v", check, err)
			}
			run, err := f.e.StartWithRepositories(t.Context(), wf.ID, "authorized", nil, ec)
			if outcome != "revoke" && outcome != "legacy" && !strings.HasPrefix(outcome, "sandbox_") {
				if err != nil || run.ID == "" || prepared != 1 {
					t.Fatalf("start failed: %+v %v", run, err)
				}
			} else if err == nil || len(f.s.Runs()) != 0 || outcome == "legacy" && prepared != 0 {
				t.Fatalf("unsafe start: prepared=%d run=%s err=%v", prepared, run.ID, err)
			}
		})
	}
}

func TestCodexPreparationServiceUsesFrozenRecipe(t *testing.T) {
	f := newAutoAssignFixture(t)
	runner := f.machine("service-prepare", 1, false)
	runner.RunnerVersion = domain.RunnerVersionCodexPrepare
	f.heartbeat(runner, time.Now())
	ec := f.ec
	ec.ExecutionPinned, ec.ExecutionRunnerID = true, runner.ID
	ec.ExecutionMode = domain.ExecutionModeRunner
	spec := &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{ID: "frozen", Driver: domain.SandboxDriverDocker}, Dockerfile: &domain.DockerfileDefinition{Content: "FROM frozen-fixture", Files: map[string]string{"ca.crt": "frozen-certificate"}}}
	wf := domain.WorkflowDefinition{ID: "frozen-loop", SandboxSnapshot: spec, Nodes: []domain.WorkflowNode{{ID: "agent", Type: "agent"}}}
	run := domain.Run{ID: "frozen-run", WorkflowID: wf.ID, Status: "failed", WorkflowSnapshot: wf, ExecutionContext: ec, Nodes: map[string]*domain.NodeRun{}}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	api := New(f.s, nil)
	api.ConfigureControl(ControlConfig{Token: "fixture"})
	forwarded := 0
	api.WorkspaceCheckpointTransport = func(_ context.Context, _ domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		forwarded++
		if req.Sandbox == nil || req.Sandbox.Dockerfile.Content != "FROM frozen-fixture" || req.Sandbox.Dockerfile.Files["ca.crt"] != "frozen-certificate" {
			t.Fatal("service forwarded an arbitrary worker recipe")
		}
		return domain.RunnerWorkspaceResponse{Status: 200, Payload: []byte(`{"version":"0.180.0"}`)}, nil
	}
	for _, scenario := range []string{"no-token", "wrong-run", "wrong-owner", "wrong-key", "untrusted-recipe"} {
		t.Run(scenario, func(t *testing.T) {
			probe := runtime.CodexProbeFor(spec)
			probe.OwnerID = runner.OwnerUserID
			req := domain.RunnerWorkspaceRequest{RunID: run.ID, Operation: domain.RunnerWorkspaceOperationCodexPrepare, CodexProbe: &probe,
				Sandbox: &domain.RunnerSandboxSpec{Dockerfile: &domain.DockerfileDefinition{Content: "FROM arbitrary-worker-recipe"}}}
			switch scenario {
			case "wrong-run":
				req.RunID = "missing"
			case "wrong-owner":
				probe.OwnerID++
			case "wrong-key":
				probe.Digest = "0011223344556677"
			}
			raw, _ := json.Marshal(req)
			request := httptest.NewRequest("POST", "/internal/workspace-checkpoint", bytes.NewReader(raw))
			if scenario != "no-token" {
				request.Header.Set(controlTokenHeader, "fixture")
			}
			response := httptest.NewRecorder()
			before := forwarded
			api.HandleWorkspaceCheckpoint(response, request)
			if scenario == "untrusted-recipe" {
				if response.Code != 200 || forwarded != before+1 {
					t.Fatalf("valid frozen request rejected: %d %s", response.Code, response.Body.String())
				}
			} else if response.Code < 400 || forwarded != before {
				t.Fatalf("unbound request forwarded: %d %s", response.Code, response.Body.String())
			}
		})
	}
}
