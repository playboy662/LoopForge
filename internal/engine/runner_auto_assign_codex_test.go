package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestAutoAssignQueuedCodexPreflight(t *testing.T) {
	for _, transport := range []string{"controller", "split-worker"} {
		t.Run(transport, func(t *testing.T) {
			f := newAutoAssignFixture(t)
			good := f.machine("good-pool", 0, false)
			bad := f.machine("old-shared", 2, false)
			f.limit("", 1)
			f.limit(bad.ID, 1)
			f.fixed("holder-good", "")
			if err := f.s.PutAgent(domain.AgentDefinition{ID: "queue-role", Name: "Queue role", ProjectID: f.ec.ProjectID}); err != nil {
				t.Fatal(err)
			}
			wf := f.wf
			wf.ID, wf.ProjectID = "queued-codex", f.ec.ProjectID
			wf.Nodes = []domain.WorkflowNode{{ID: "work", Name: "Work", Type: "agent", AgentID: "queue-role"}}
			f.putWorkflow(wf)
			if _, err := f.s.UpdateUserCredentials(1, repo.UserCredentialUpdate{CodexAPIKey: "queue-fixture-key"}); err != nil {
				t.Fatal(err)
			}

			var mu sync.Mutex
			versions := map[string]string{good.ID: "0.180.0", bad.ID: "0.171.0"}
			probes := map[string]int{}
			f.e.WorkspaceCheckpointTransport = func(_ context.Context, run domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
				if req.Operation != domain.RunnerWorkspaceOperationCodexProbe || req.CodexProbeRunnerID != "" {
					return domain.RunnerWorkspaceResponse{}, fmt.Errorf("unexpected RPC or leaked candidate selector: %s", req.Operation)
				}
				mu.Lock()
				defer mu.Unlock()
				id := run.ExecutionContext.ExecutionRunnerID
				probes[id]++
				payload, _ := json.Marshal(domain.CodexSandboxResult{Version: versions[id]})
				return domain.RunnerWorkspaceResponse{Status: 200, Payload: payload}, nil
			}
			head, tail := f.start(wf.ID, f.ec), f.start(wf.ID, f.ec)
			f.state(head.ID, "queued")
			f.state(tail.ID, "queued")

			promotion := f.e
			if transport == "split-worker" {
				const token = "queue-fixture-token"
				f.e.ConfigureControl(ControlConfig{Token: token})
				mux := http.NewServeMux()
				mux.HandleFunc("POST /internal/workspace-checkpoint", f.e.HandleWorkspaceCheckpoint)
				srv := httptest.NewServer(mux)
				t.Cleanup(srv.Close)
				promotion = New(f.s, runtime.NewManager(t.TempDir()))
				promotion.ConfigureExecution("promotion-worker", "auto-host", time.Minute, false)
				promotion.ConfigureCloudRunnerPool(CloudRunnerPool{Label: "auto-pool", Projects: []string{"*"}, Required: true})
				promotion.ConfigureControl(ControlConfig{Token: token, APIURL: srv.URL})

				// A worker cannot use an unbound run to probe an unrelated
				// machine, even with the private control-plane token.
				hidden := f.machine("not-shared", 2, false)
				if err := f.s.SetRunnerSharedProjects(hidden.ID, hidden.OwnerUserID, nil); err != nil {
					t.Fatal(err)
				}
				if _, err := postWorkspaceRequest(t.Context(), srv.URL, token, domain.RunnerWorkspaceRequest{
					RunID: head.ID, Operation: domain.RunnerWorkspaceOperationCodexProbe, CodexProbeRunnerID: hidden.ID,
					CodexProbe: &domain.CodexSandboxProbe{OwnerID: hidden.OwnerUserID},
				}); err == nil {
					t.Fatal("private machine accepted as a candidate")
				}
				mu.Lock()
				hiddenProbes := probes[hidden.ID]
				mu.Unlock()
				if hiddenProbes != 0 {
					t.Fatal("noneligible candidate reached its socket")
				}
			}

			mu.Lock()
			clear(probes)
			mu.Unlock()
			promotion.promoteQueuedRuns()
			f.state(head.ID, "queued")
			f.state(tail.ID, "queued")
			mu.Lock()
			goodProbes, badProbes := probes[good.ID], probes[bad.ID]
			mu.Unlock()
			if goodProbes != 1 || badProbes != 1 {
				t.Fatalf("duplicate probes or missing actual backend checks: good=%d bad=%d", goodProbes, badProbes)
			}

			f.release("holder-good")
			promotion.promoteQueuedRuns()
			if admitted := f.state(head.ID, "running"); admitted.ExecutionContext.ExecutionRunnerID != good.ID {
				t.Fatalf("head assigned to incompatible machine: %s", admitted.ExecutionContext.ExecutionRunnerID)
			}
			f.state(tail.ID, "queued")

			mu.Lock()
			versions[bad.ID] = "0.177.4"
			mu.Unlock()
			promotion.promoteQueuedRuns()
			if admitted := f.state(tail.ID, "running"); admitted.ExecutionContext.ExecutionRunnerID != bad.ID {
				t.Fatalf("updated machine was not reconsidered: %s", admitted.ExecutionContext.ExecutionRunnerID)
			}
		})
	}
}
