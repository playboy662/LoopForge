package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"agentflow/internal/domain"
)

func failedDispatchFixture(t *testing.T) (cvBHTTPFixture, domain.Issue, *atomic.Value) {
	t.Helper()
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	f := cvBNewPrivateHTTPFixture(t)
	f.e.ConfigureExecution("", "", 0, false)
	setTestDispatchRepository(t, f.s, "platform")
	p, _ := f.s.Project("platform")
	deliveryProbeFixture(t, f.s, f.e, p)
	if err := f.s.PutAgent(domain.AgentDefinition{ID: "failure-role", Name: "failure role", ProjectID: p.ID, ExecutorID: "codex", Model: "fixture"}); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{ID: "failure-loop", Name: "failure loop", ProjectID: p.ID, SandboxProfileID: copyPrivateScheduleAsset(t, f.s, "sandboxes", "generic-docker", p.ID, "dispatch-private-docker"),
		Nodes: []domain.WorkflowNode{{ID: "agent", Name: "agent", Type: "agent", AgentID: "failure-role"}}}
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	issue := domain.Issue{ID: "dispatch-failure", ProjectID: p.ID, WorkflowID: wf.ID, Title: "dispatch fixture", Status: "todo", AssigneeUserID: p.OwnerID}
	if err := f.s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	version := &atomic.Value{}
	version.Store("")
	f.e.WorkspaceCheckpointTransport = func(_ context.Context, _ domain.Run, request domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		if request.Operation != domain.RunnerWorkspaceOperationCodexProbe {
			t.Errorf("unexpected operation: %s", request.Operation)
		}
		raw, _ := json.Marshal(domain.CodexSandboxResult{Version: version.Load().(string)})
		return domain.RunnerWorkspaceResponse{Status: 200, Payload: raw}, nil
	}
	return f, issue, version
}

func TestDispatchFailurePersistsWithoutRunAndRecoversOneGeneration(t *testing.T) {
	f, issue, version := failedDispatchFixture(t)
	path := "/api/issues/" + issue.ID + "/dispatch"
	first := cvBRequest(t, f, "POST", path, map[string]any{"clarification": "用户确认：保留原范围"}, true)
	if first.Code != http.StatusConflict || !strings.Contains(first.Body.String(), "Codex CLI 可执行") {
		t.Fatalf("first: %d %s", first.Code, first.Body.String())
	}
	tasks := f.s.Tasks()
	if len(tasks) != 1 || len(f.s.Runs()) != 0 {
		t.Fatal("failure created a run or lost task")
	}
	failed := tasks[0]
	if failed.RunID != "" || failed.StartFailure == nil || failed.StartFailure.Code != "sandbox_cli_unavailable" || failed.DispatchInput == nil || failed.DispatchInput.Clarification != "用户确认：保留原范围" {
		t.Fatalf("incomplete failure: %+v", failed)
	}
	read := cvBRequest(t, f, "GET", "/api/tasks/"+failed.ID, nil, true)
	if read.Code != 200 || !strings.Contains(read.Body.String(), "Codex CLI 可执行") || strings.Contains(read.Body.String(), "dispatchInput") {
		t.Fatalf("public failure: %d %s", read.Code, read.Body.String())
	}
	denied := cvBRequest(t, f, "GET", "/api/tasks/"+failed.ID, nil, false)
	if denied.Code == 200 {
		t.Fatal("unauthorized task disclosure")
	}
	second := cvBRequest(t, f, "POST", path, nil, true)
	if second.Code != 409 || !strings.Contains(second.Body.String(), "Codex CLI 可执行") || len(f.s.Tasks()) != 1 {
		t.Fatalf("second request masked first cause: %s", second.Body.String())
	}
	bypass := cvBRequest(t, f, "POST", path, map[string]any{"rerun": true}, true)
	if bypass.Code != 409 || len(f.s.Tasks()) != 1 || len(f.s.Runs()) != 0 {
		t.Fatal("ordinary rerun bypassed preserved-input recovery")
	}
	version.Store("0.180.0")
	var group sync.WaitGroup
	codes := make(chan int, 2)
	for range 2 {
		group.Go(func() {
			req := httptest.NewRequest("POST", path, strings.NewReader(`{"retryTaskId":"`+failed.ID+`","workflowId":"failure-loop"}`))
			req.Header.Set("Content-Type", "application/json")
			req = authedRequest(t, req, f.user)
			response := httptest.NewRecorder()
			f.h.ServeHTTP(response, req)
			codes <- response.Code
		})
	}
	group.Wait()
	close(codes)
	success, conflict := 0, 0
	for code := range codes {
		if code == 201 {
			success++
		}
		if code == 409 {
			conflict++
		}
	}
	if success != 1 || conflict != 1 || len(f.s.Runs()) != 1 || len(f.s.Tasks()) != 2 {
		t.Fatalf("concurrent recovery: success=%d conflict=%d tasks=%d runs=%d", success, conflict, len(f.s.Tasks()), len(f.s.Runs()))
	}
	old, _ := f.s.Task(failed.ID)
	if old.Status != "failed" || old.StartFailure.Reason != failed.StartFailure.Reason {
		t.Fatal("history overwritten")
	}
	run := f.s.Runs()[0]
	if !strings.Contains(run.Input, "用户确认：保留原范围") {
		t.Fatal("recovery lost clarification")
	}
	stale := cvBRequest(t, f, "POST", path, map[string]any{"retryTaskId": failed.ID}, true)
	if stale.Code != 409 || len(f.s.Runs()) != 1 {
		t.Fatal("old generation restarted")
	}
}

func TestDispatchRecoveryRejectsHiddenRunAndWrongScope(t *testing.T) {
	for _, scenario := range []string{"hidden-run", "other-issue", "other-loop", "missing-snapshot", "active-task", "scheduled-job", "scheduled-mode", "timer-origin"} {
		t.Run(scenario, func(t *testing.T) {
			f, issue, version := failedDispatchFixture(t)
			path := "/api/issues/" + issue.ID + "/dispatch"
			_ = cvBRequest(t, f, "POST", path, nil, true)
			failed := f.s.Tasks()[0]
			version.Store("0.180.0")
			body := map[string]any{"retryTaskId": failed.ID}
			switch scenario {
			case "hidden-run":
				if err := f.s.PutRun(domain.Run{ID: "unlinked-run", WorkflowID: issue.WorkflowID, Status: "failed", Nodes: map[string]*domain.NodeRun{}, ExecutionContext: domain.TelemetryContext{ProjectID: issue.ProjectID, IssueID: issue.ID, TaskID: failed.ID}}); err != nil {
					t.Fatal(err)
				}
			case "other-issue":
				failed.IssueID = "another-issue"
				_ = f.s.PutTask(failed)
			case "other-loop":
				body["workflowId"] = "another-loop"
			case "missing-snapshot":
				failed.DispatchInput = nil
				_ = f.s.PutTask(failed)
			case "active-task":
				_ = f.s.PutTask(domain.Task{ID: "other-start", IssueID: issue.ID, WorkflowID: issue.WorkflowID, Status: "queued"})
			case "scheduled-job":
				failed.ScheduleJobID = "original-schedule"
				_ = f.s.PutTask(failed)
			case "scheduled-mode":
				failed.DispatchMode = "scheduled"
				_ = f.s.PutTask(failed)
			case "timer-origin":
				failed.TriggerOrigin = "timer"
				_ = f.s.PutTask(failed)
			}
			before := len(f.s.Runs())
			response := cvBRequest(t, f, "POST", path, body, true)
			if response.Code != 409 || len(f.s.Runs()) != before {
				t.Fatalf("unsafe %s: %d %s", scenario, response.Code, response.Body.String())
			}
		})
	}
}

func TestDispatchRecoveryOnlySnapshotsOrdinaryManualStarts(t *testing.T) {
	for _, req := range []dispatchRequest{
		{ScheduleJobID: "timer"}, {WorkspaceRunID: "conversation-workspace"},
		{ChatOrigin: &domain.BotChatOrigin{}}, {TriggerOrigin: "timer"},
	} {
		if dispatchInput(req, "loop") != nil {
			t.Fatalf("unsupported source received a recovery snapshot: %+v", req)
		}
	}
	f, issue, _ := failedDispatchFixture(t)
	_ = cvBRequest(t, f, "POST", "/api/issues/"+issue.ID+"/dispatch", nil, true)
	failed := f.s.Tasks()[0]
	restored, err := restoreDispatchInput(&deps{repo: f.s}, dispatchRequest{IssueID: issue.ID, RetryTaskID: failed.ID, WorkspaceRunID: "new-page-workspace"})
	if err != nil || restored.WorkspaceRunID != "" || restored.ChatOrigin != nil || !restored.Rerun {
		t.Fatalf("recovery borrowed a new workspace: %+v %v", restored, err)
	}
}

func TestDispatchDetailColdPreviewThenAuthorizedPreparation(t *testing.T) {
	for _, authorized := range []bool{false, true} {
		t.Run(fmt.Sprint(authorized), func(t *testing.T) {
			f, issue, _ := failedDispatchFixture(t)
			runner, _ := f.s.Runner("codex-target")
			runner.RunnerVersion = domain.RunnerVersionCodexPrepare
			if err := f.s.PutRunner(runner); err != nil {
				t.Fatal(err)
			}
			prepared := 0
			f.e.WorkspaceCheckpointTransport = func(_ context.Context, _ domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
				if req.Operation == domain.RunnerWorkspaceOperationCodexProbe {
					return domain.RunnerWorkspaceResponse{Status: 200, Payload: []byte(`{"missingImage":true}`)}, nil
				}
				if req.Operation != domain.RunnerWorkspaceOperationCodexPrepare {
					t.Fatalf("unexpected operation %s", req.Operation)
				}
				prepared++
				return domain.RunnerWorkspaceResponse{Status: 200, Payload: []byte(`{"version":"0.180.0"}`)}, nil
			}
			path := "/api/issues/" + issue.ID + "/dispatch"
			preview := cvBRequest(t, f, "POST", path+"-preflight", nil, authorized)
			if authorized && (preview.Code != 200 || strings.Contains(preview.Body.String(), `"blocker"`) || !strings.Contains(preview.Body.String(), "确认启动后")) {
				t.Fatalf("detail cold preview blocked: %d %s", preview.Code, preview.Body.String())
			}
			if prepared != 0 || len(f.s.Tasks()) != 0 || len(f.s.Runs()) != 0 {
				t.Fatal("preview had side effects")
			}
			started := cvBRequest(t, f, "POST", path, nil, authorized)
			if authorized {
				if started.Code != 201 || prepared != 1 || len(f.s.Runs()) != 1 {
					t.Fatalf("authorized detail start: %d %s prepared=%d", started.Code, started.Body.String(), prepared)
				}
			} else if started.Code < 400 || prepared != 0 || len(f.s.Tasks()) != 0 || len(f.s.Runs()) != 0 {
				t.Fatal("unauthorized request prepared or started")
			}
		})
	}
}

func TestUnclassifiedDispatchFailureDoesNotPersistDiagnostics(t *testing.T) {
	f := startFailure(errors.New("docker: TOKEN=secret /private/user URL=https://name:password@example.test"))
	raw, _ := json.Marshal(f)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "password") || strings.Contains(string(raw), "/private") || f.FailedAt.IsZero() {
		t.Fatalf("unsafe failure: %s", raw)
	}
}
