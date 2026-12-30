package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestAutoAssignCodexAvailabilityAndProbeAuthorization(t *testing.T) {
	f := newAutoAssignFixture(t)
	good := f.machine("available-pool", 0, false)
	bad := f.machine("unavailable-shared", 2, false)
	if err := f.s.PutAgent(domain.AgentDefinition{ID: "probe-role", Name: "Probe", ProjectID: f.ec.ProjectID, ExecutorID: "codex", Model: "test-model"}); err != nil {
		t.Fatal(err)
	}
	wf := f.wf
	wf.ID = "availability-codex"
	wf.Nodes = []domain.WorkflowNode{{ID: "work", Type: "agent", AgentID: "probe-role"}}
	f.putWorkflow(wf)
	if _, err := f.s.UpdateUserCredentials(1, repo.UserCredentialUpdate{CodexAPIKey: "isolated-test-key"}); err != nil {
		t.Fatal(err)
	}
	probes := map[string]int{}
	f.e.WorkspaceCheckpointTransport = func(_ context.Context, run domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		if req.Operation != domain.RunnerWorkspaceOperationCodexProbe || req.CodexProbe == nil {
			return domain.RunnerWorkspaceResponse{}, fmt.Errorf("unexpected operation")
		}
		id := run.ExecutionContext.ExecutionRunnerID
		probes[id]++
		result := domain.CodexSandboxResult{Executable: true, Version: "0.171.0"}
		if id == bad.ID {
			result = domain.CodexSandboxResult{Failure: "sandbox_cli_unavailable"}
		}
		payload, _ := json.Marshal(result)
		return domain.RunnerWorkspaceResponse{Status: 200, Payload: payload}, nil
	}
	run := f.start(wf.ID, f.ec)
	if run.ExecutionContext.ExecutionRunnerID != good.ID || probes[good.ID] == 0 || probes[bad.ID] == 0 {
		t.Fatalf("actual availability did not determine initial admission: runner=%s probes=%v", run.ExecutionContext.ExecutionRunnerID, probes)
	}
	const token = "isolated-control-token"
	f.e.ConfigureControl(ControlConfig{Token: token})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/workspace-checkpoint", f.e.HandleWorkspaceCheckpoint)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	worker := New(f.s, runtime.NewManager(t.TempDir()))
	worker.ConfigureControl(ControlConfig{Token: token, APIURL: server.URL})
	ec := run.ExecutionContext
	ec.RunID = run.ID
	probe := runtime.CodexProbeFor(domain.RunnerSandbox(run.WorkflowSnapshot.SandboxSnapshot.Profile))
	if err := worker.checkSandboxCodex(t.Context(), ec, probe); err != nil {
		t.Fatal("bound split worker probe failed", err)
	}
	before := probes[good.ID]
	if _, err := postWorkspaceRequest(t.Context(), server.URL, token, domain.RunnerWorkspaceRequest{
		RunID: run.ID, Operation: domain.RunnerWorkspaceOperationCodexProbe, CodexProbe: &domain.CodexSandboxProbe{OwnerID: bad.OwnerUserID},
	}); err == nil {
		t.Fatal("unrelated owner accepted by the bound run")
	}
	if probes[good.ID] != before {
		t.Fatal("unauthorized probe reached a runner")
	}
}
