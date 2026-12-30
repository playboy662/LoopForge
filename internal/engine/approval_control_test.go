package engine

import (
	"os/exec"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestScriptReceivesHumanFeedbackWithoutShellExpansion(t *testing.T) {
	e := &Engine{}
	reason := "保存失败，请修复\n' $(printf injected)"
	run := domain.Run{Nodes: map[string]*domain.NodeRun{"development": {Feedback: reason}}}
	command := e.bindScriptContext(run, "development", `printf '%s' "$AGENTFLOW_NODE_FEEDBACK"`)
	output, err := exec.Command("sh", "-c", command).Output()
	if err != nil || string(output) != reason {
		t.Fatalf("feedback changed or expanded: %q, %v", output, err)
	}
}

func TestScriptReceivesInvocationIdentityWithoutIssueBinding(t *testing.T) {
	e := &Engine{}
	run := domain.Run{ID: "run-' $(printf injected)"}
	command := e.bindScriptContext(run, "node", `printf '%s\n%s' "$AGENTFLOW_RUN_ID" "$AGENTFLOW_NODE_ID"`)
	output, err := exec.Command("sh", "-c", command).Output()
	if err != nil || string(output) != run.ID+"\nnode" {
		t.Fatalf("run identity lost or expanded: %q, %v", output, err)
	}
}

func TestScriptDeliveryModeFollowsAdmittedWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name, mode, owner, want string
		repository              bool
	}{
		{name: "independent", mode: workspaceDeliveryMode, want: "workspace_v1|child"},
		{name: "nested", mode: workspaceDeliveryMode, owner: "parent", want: "workspace_v1|parent"},
		{name: "git", mode: gitDeliveryMode, repository: true, want: "git_v1|child"},
		{name: "ordinary", want: "|"},
		{name: "workspace with repository", mode: workspaceDeliveryMode, repository: true, want: "|"},
		{name: "git without repository", mode: gitDeliveryMode, want: "|"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &Engine{}
			run := domain.Run{ID: "child", WorkflowSnapshot: domain.WorkflowDefinition{ID: "arbitrary"}, ExecutionContext: domain.TelemetryContext{DeliveryMode: tc.mode, WorkspaceRunID: tc.owner}}
			if tc.repository {
				run.Repositories = []domain.RepositoryContext{{RepositoryID: "source"}}
			}
			command := e.bindScriptContext(run, "renamed", `printf '%s|%s' "${AGENTFLOW_DELIVERY_MODE-}" "${AGENTFLOW_WORKSPACE_OWNER-}"`)
			cmd := exec.Command("sh", "-c", command)
			cmd.Env = []string{"PATH=/usr/bin:/bin"}
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != tc.want {
				t.Fatalf("mode/owner = %q, want %q: %v", out, tc.want, err)
			}
		})
	}
}

func TestAcceptanceRejectionRequiresReasonAndReplaysDevelopment(t *testing.T) {
	e, _ := cvEEngine(t)
	e.executeRuns = false
	wf := domain.WorkflowDefinition{ID: "acceptance", Name: "Acceptance", Nodes: []domain.WorkflowNode{
		{ID: "product", Type: "script"},
		{ID: "development", Type: "script"},
		{ID: "test", Type: "script"},
		{ID: "acceptance", Type: "approval", RejectTo: "development", RequireRejectReason: true},
		{ID: "merge", Type: "script"},
	}, Edges: []domain.WorkflowEdge{
		{Source: "product", Target: "development"}, {Source: "development", Target: "test"},
		{Source: "test", Target: "acceptance"}, {Source: "acceptance", Target: "merge"},
	}}
	run := domain.Run{ID: "acceptance-rejection", Status: "waiting", WorkflowSnapshot: wf,
		Nodes: map[string]*domain.NodeRun{
			"product":     {NodeID: "product", Status: "succeeded"},
			"development": {NodeID: "development", Status: "succeeded"},
			"test":        {NodeID: "test", Status: "succeeded"},
			"acceptance":  {NodeID: "acceptance", Status: "waiting_approval"},
			"merge":       {NodeID: "merge", Status: "pending"},
		}}
	cvEPutRun(t, e, run)
	for _, reason := range []string{"", " \t\u3000\n"} {
		if err := e.Reject(run.ID, domain.RejectRequest{NodeID: "acceptance", Reason: reason}); err == nil {
			t.Fatal("blank rejection reason was accepted")
		}
		got, _ := e.repo.RunState(run.ID)
		if got.Status != "waiting" || got.Nodes["development"].Status != "succeeded" {
			t.Fatal("invalid rejection changed the run")
		}
	}
	if err := e.Reject(run.ID, domain.RejectRequest{NodeID: "acceptance", Reason: "新增保存后列表没有刷新"}); err != nil {
		t.Fatal(err)
	}
	got, _ := e.repo.RunState(run.ID)
	if got.Nodes["product"].Status != "succeeded" || got.Nodes["development"].Status != "pending" ||
		got.Nodes["test"].Status != "pending" || got.Nodes["acceptance"].Status != "pending" ||
		got.Nodes["merge"].Status != "pending" || !strings.Contains(got.Nodes["development"].Feedback, "列表没有刷新") {
		t.Fatalf("rework lost the reason or failed to reset downstream: %+v", got)
	}
}
