package repo

import (
	"agentflow/internal/domain"
	"testing"
)

func TestConfiguredReadinessUsesDeclaredNodesAndProjectBindings(t *testing.T) {
	s := dualStore(t)
	child := domain.WorkflowDefinition{ID: "custom-audit", Name: "Custom audit", ProjectID: "platform", Disabled: true, AutoSelectSandbox: true, Nodes: []domain.WorkflowNode{{ID: "sign-off", Name: "Sign off", Type: "approval", RequireApprovers: true, Approvers: &domain.NodeApprovers{Roles: []string{domain.ApproverRoleOwner}}}}}
	if err := s.PutWorkflow(child); err != nil {
		t.Fatal(err)
	}
	root := domain.WorkflowDefinition{ID: "custom-release", Name: "One stage", ProjectID: "platform", RequirePrivateProjectDependencies: true, Nodes: []domain.WorkflowNode{{ID: "arbitrary-child", Type: "sop", SOPWorkflowID: child.ID}}}
	if err := s.ValidateConfiguredWorkflowReady(root); err != nil {
		t.Fatal(err)
	}
	child, _ = s.Workflow(child.ID)
	child.Nodes[0].Approvers = nil
	if err := s.PutWorkflow(child); err != nil {
		t.Fatal(err)
	}
	if err := s.ValidateConfiguredWorkflowReady(root); err == nil {
		t.Fatal("missing explicit approvers accepted")
	}
	// An ordinary approval without the opt-in flag retains platform behavior.
	child, _ = s.Workflow(child.ID)
	child.Nodes[0].RequireApprovers = false
	if err := s.PutWorkflow(child); err != nil {
		t.Fatal(err)
	}
	if err := s.ValidateConfiguredWorkflowReady(root); err != nil {
		t.Fatal(err)
	}
	child, _ = s.Workflow(child.ID)
	child.Shared = true
	if err := s.PutWorkflow(child); err != nil {
		t.Fatal(err)
	}
	if err := s.ValidateConfiguredWorkflowReady(root); err == nil {
		t.Fatal("shared dependency bypassed private configuration")
	}
}
