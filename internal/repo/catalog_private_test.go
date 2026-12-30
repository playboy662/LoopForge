package repo

import (
	"testing"

	"agentflow/internal/domain"
)

func TestProjectPrivateNewBindings(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	for _, tc := range []struct {
		kind  string
		value any
		next  any
	}{
		{"rules", domain.RuleDefinition{ID: "source", Name: "共享规则", ProjectID: "platform", Shared: true}, domain.AgentDefinition{ProjectID: "platform", Rules: []string{"source"}}},
		{"skills", domain.SkillDefinition{ID: "source", Name: "共享技能", ProjectID: "other", Shared: true}, domain.AgentDefinition{ProjectID: "platform", Skills: []string{"source"}}},
		{"agents", domain.AgentDefinition{ID: "source", Name: "共享角色", ProjectID: "platform", Shared: true}, domain.WorkflowDefinition{ProjectID: "platform", Nodes: []domain.WorkflowNode{{ID: "work", Type: "agent", AgentID: "source"}}}},
		{"sandboxes", domain.SandboxProfile{ID: "source", Name: "共享沙箱", ProjectID: "platform", Shared: true}, domain.WorkflowDefinition{ProjectID: "platform", SandboxProfileID: "source"}},
		{"workflows", domain.WorkflowDefinition{ID: "source", Name: "共享流程", ProjectID: "platform", Shared: true}, domain.Project{ID: "platform", WorkflowID: "source"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			if err := upsert(s.DB, tc.kind, map[string]any{"id": "source", "name": "source", "payload": mustJSON(tc.value)}); err != nil {
				t.Fatal(err)
			}
			if err := checkNewBindings(s.DB, tc.next, nil); err == nil {
				t.Fatal("shared original accepted as a new project binding")
			}
			if err := checkNewBindings(s.DB, tc.next, tc.next); err != nil {
				t.Fatalf("retained configuration must remain repairable: %v", err)
			}
		})
	}
	if err := checkNewBindings(s.DB, domain.Issue{ProjectID: "platform", WorkflowID: GenericFullDeliveryWorkflowID}, nil); err == nil {
		t.Fatal("built-in default bypassed private-copy requirement")
	}
}

func TestProjectPrivateNestedWorkflowRejectsSharedGlobalRule(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	child := domain.WorkflowDefinition{ID: "private-child", Name: "Child", ProjectID: "platform", AutoSelectSandbox: true}
	if err := s.PutWorkflow(child); err != nil {
		t.Fatal(err)
	}
	rule := domain.RuleDefinition{ID: "global-shared", Name: "Shared", Shared: true, Global: true, WorkflowIDs: []string{child.ID}}
	if err := upsert(s.DB, "rules", map[string]any{"id": rule.ID, "name": rule.Name, "payload": mustJSON(rule)}); err != nil {
		t.Fatal(err)
	}
	parent := domain.WorkflowDefinition{ID: "private-parent", Name: "Parent", ProjectID: "platform", AutoSelectSandbox: true, Nodes: []domain.WorkflowNode{{ID: "child", Type: "sop", SOPWorkflowID: child.ID}}}
	if err := s.ValidatePrivateWorkflowDefinition(parent, "platform"); err == nil {
		t.Fatal("shared rule entered through child workflow")
	}
}

func TestSharedOriginalRejectsNewPrivateDependency(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.PutRule(domain.RuleDefinition{ID: "project-rule", Name: "Project", ProjectID: "platform"}); err != nil {
		t.Fatal(err)
	}
	original := domain.AgentDefinition{ID: "shared-role", Name: "Original", Shared: true, Rules: []string{"project-rule"}}
	if err := s.PutAgent(original); err == nil {
		t.Fatal("new shared original bound project-private rule")
	}
	// Existing historical bindings can still be repaired without converting
	// unrelated project assets into shared originals.
	if err := upsert(s.DB, "agents", map[string]any{"id": original.ID, "name": original.Name, "payload": mustJSON(original)}); err != nil {
		t.Fatal(err)
	}
	original.Description = "repair"
	if err := s.PutAgent(original); err != nil {
		t.Fatal(err)
	}
	rule, _ := s.Rule("project-rule")
	if rule.Shared {
		t.Fatal("editing original widened dependency visibility")
	}
}
