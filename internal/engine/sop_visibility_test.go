package engine

import (
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestPrivateNestedLOOPRejectedAcrossProjects(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for _, project := range []domain.Project{{ID: "sop-proj-a", Name: "A"}, {ID: "sop-proj-b", Name: "B"}} {
		if err := st.PutProject(project); err != nil {
			t.Fatal(err)
		}
	}
	child := domain.WorkflowDefinition{
		ID: "sop-private-child", Name: "Private child", ProjectID: "sop-proj-b",
		SandboxProfileID: privateNativeTestSandbox(t, st, "sop-proj-b"),
		Nodes:            []domain.WorkflowNode{{ID: "approve", Name: "Approve", Type: "approval", MaxAttempts: 1}},
	}
	parent := domain.WorkflowDefinition{
		ID: "sop-parent-a", Name: "Parent A", ProjectID: "sop-proj-a",
		SandboxProfileID: privateNativeTestSandbox(t, st, "sop-proj-a"),
		Nodes:            []domain.WorkflowNode{{ID: "child", Name: "Child", Type: "sop", SOPWorkflowID: child.ID, MaxAttempts: 1}},
	}
	if err := st.PutWorkflow(child); err != nil {
		t.Fatal(err)
	}
	if err := st.PutWorkflow(parent); err == nil {
		t.Fatal("new parent accepted a foreign private child")
	}
	putHistoricalEnginePayload(t, st, "workflows", parent.ID, parent.Name, parent)
	e := New(st, runtime.NewManager(t.TempDir()))
	e.ConfigureExecution("test", "test", time.Second, false)
	exec := domain.TelemetryContext{ProjectID: "sop-proj-a", ResponsibleUserID: 1}
	if _, err := e.PreflightSOPDefinition(t.Context(), parent, nil, exec); err == nil || !strings.Contains(err.Error(), "私有") {
		t.Fatalf("preflight admitted a foreign private nested LOOP: %v", err)
	}
	if _, err := e.StartWithRepositories(t.Context(), parent.ID, "", nil, exec); err == nil || !strings.Contains(err.Error(), "私有") {
		t.Fatalf("start admitted a foreign private nested LOOP: %v", err)
	}
	if _, err := e.PreflightSOPDefinition(t.Context(), child, nil, exec); err == nil {
		t.Fatal("direct preflight accepted a foreign private workflow")
	}
	if runs := st.Runs(); len(runs) != 0 {
		t.Fatalf("rejected runs were created: %d", len(runs))
	}
	legacy := domain.WorkflowDefinition{
		ID: "sop-legacy-child", Name: "Legacy child", SandboxProfileID: repo.TestNativeSandboxID,
		Nodes: []domain.WorkflowNode{{ID: "approve", Name: "Approve", Type: "approval", MaxAttempts: 1}},
	}
	putHistoricalEnginePayload(t, st, "workflows", legacy.ID, legacy.Name, legacy)
	parentWithLegacy := parent
	parentWithLegacy.ID = "sop-parent-legacy"
	parentWithLegacy.Nodes = []domain.WorkflowNode{{ID: "child", Name: "Child", Type: "sop", SOPWorkflowID: legacy.ID, MaxAttempts: 1}}
	if _, err := e.PreflightSOPDefinition(t.Context(), parentWithLegacy, nil, exec); err == nil || !strings.Contains(err.Error(), "私有") {
		t.Fatalf("preflight treated an empty-project child as globally visible: %v", err)
	}
	localChild := child
	localChild.ID, localChild.ProjectID, localChild.SandboxProfileID = "local-child", "sop-proj-a", parent.SandboxProfileID
	if err := st.PutWorkflow(localChild); err != nil {
		t.Fatal(err)
	}
	localParent := parent
	localParent.ID = "local-parent"
	localParent.Nodes[0].SOPWorkflowID = localChild.ID
	if err := st.PutWorkflow(localParent); err != nil {
		t.Fatalf("same-project private graph rejected: %v", err)
	}
	if err := ValidateWorkflowEnabledForProject(st, localParent, "sop-proj-a", ""); err != nil {
		t.Fatalf("same-project private admission rejected: %v", err)
	}
}
