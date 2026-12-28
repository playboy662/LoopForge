package httpapi

import (
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRunDetailAndPublicLiveIncludeAutoAssignFailure(t *testing.T) {
	f := newApproverFixture(t)
	s, h := f.store, f.api
	if _, err := s.GrantPlatformAdmin(f.bystander.LoginName); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, scenario := range []struct {
		name              string
		autoSelectSandbox bool
		executionMode     string
	}{
		{name: "fixed-sandbox"},
		{name: "automatic-sandbox", autoSelectSandbox: true},
		{name: "already-bound", autoSelectSandbox: true, executionMode: domain.ExecutionModeCloud},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			run := domain.Run{
				ID: scenario.name, WorkflowID: "wf", Status: "failed", CreatedAt: now,
				ExecutionContext: domain.TelemetryContext{
					ProjectID: "approver-project", ExecutionPool: domain.ExecutionPoolProjectAuto, ExecutionMode: scenario.executionMode,
				},
				WorkflowSnapshot: domain.WorkflowDefinition{
					ID: "wf", AutoSelectSandbox: scenario.autoSelectSandbox,
					Nodes: []domain.WorkflowNode{{ID: "work", Type: "script"}},
				},
				Nodes: map[string]*domain.NodeRun{"work": {NodeID: "work", Status: "pending"}},
			}
			var want []domain.RunEvent
			if scenario.autoSelectSandbox {
				selected := domain.RunEvent{ID: "sandbox", RunID: run.ID, Type: domain.RunEventSandboxSelected, Message: "已选择沙箱", Timestamp: now}
				run.Events = append(run.Events, selected)
				want = append(want, selected)
			}
			run.Events = append(run.Events, domain.RunEvent{
				ID: "first-failure", RunID: run.ID, Type: domain.RunEventFailed, Message: "上次自动分配失败", Timestamp: now,
			})
			// Published snapshots may contain more events than the detail history cap.
			for i := range 80 {
				run.Events = append(run.Events, domain.RunEvent{ID: "queued-" + strconv.Itoa(i), RunID: run.ID, Type: "run.queued", Timestamp: now})
			}
			failed := domain.RunEvent{
				ID: "latest-failure", RunID: run.ID, Type: domain.RunEventFailed, Timestamp: now,
				Message: "兼容的项目执行机器已离线超过 2 分钟，请启动执行机器后重试",
			}
			run.Events = append(run.Events, failed)
			if scenario.executionMode == "" {
				want = append(want, failed)
			}
			if err := s.PutRun(run); err != nil {
				t.Fatal(err)
			}

			// The project owner sees the same event identity without the
			// infrastructure diagnosis. Only the platform admin gets the original.
			visible := slices.Clone(want)
			if scenario.executionMode == "" {
				visible[len(visible)-1].Message = "执行未完成，请查看步骤状态。"
			}
			member := requestJSONAuthed[domain.Run](t, h, f.owner, http.MethodGet, "/api/runs/"+run.ID, nil, http.StatusOK)
			if !slices.Equal(member.Events, visible) {
				t.Fatalf("project GET events = %+v, want %+v", member.Events, visible)
			}
			detail := requestJSONAuthed[domain.Run](t, h, f.bystander, http.MethodGet, "/api/runs/"+run.ID, nil, http.StatusOK)
			if !slices.Equal(detail.Events, want) {
				t.Fatalf("GET events = %+v, want %+v", detail.Events, want)
			}
			stream, ok := s.RunStreamView(run.ID)
			if !ok {
				t.Fatal("run stream view is unavailable")
			}
			if live := publicLiveRun(stream); !slices.Equal(live.Events, want) {
				t.Fatalf("initial SSE events = %+v, want %+v", live.Events, want)
			}
			full, ok := s.RunState(run.ID)
			if !ok {
				t.Fatal("full run state is unavailable")
			}
			for _, view := range []domain.Run{stream, full} {
				if got := runForViewer(publicLiveRun(view), false); !slices.Equal(got.Events, visible) {
					t.Fatalf("project SSE events = %+v, want %+v", got.Events, visible)
				}
			}
			if live := publicLiveRun(full); !slices.Equal(live.Events, want) {
				t.Fatalf("published SSE events = %+v, want %+v", live.Events, want)
			}
		})
	}
}
