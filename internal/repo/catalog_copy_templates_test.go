package repo

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func copySiblingTemplates(t *testing.T) (*Store, GenericTemplate, GenericTemplate, GenericTemplate) {
	t.Helper()
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	makeTemplate := func(id string) GenericTemplate {
		return GenericTemplate{
			Workflow: domain.WorkflowDefinition{ID: id, Name: id, Generic: true, AutoSelectSandbox: true, Nodes: []domain.WorkflowNode{{ID: "write", Type: "agent", AgentID: id + "-role"}}},
			Agents:   []domain.AgentDefinition{{ID: id + "-role", Name: "Writer", Prompt: "Write", Rules: []string{"shared-boundary"}, Skills: []string{"shared-handbook"}}},
		}
	}
	first, second := makeTemplate("custom-north"), makeTemplate("custom-south")
	first.Rules = []domain.RuleDefinition{{ID: "shared-boundary", Name: "Boundary", Content: "Keep the contract"}}
	first.Skills = []domain.SkillDefinition{{ID: "shared-handbook", Name: "Handbook"}}
	first.SkillFiles = map[string][]SkillFileInput{"shared-handbook": {{Path: "SKILL.md", Content: []byte("# Handbook"), Mode: 0644}, {Path: "data.bin", Content: []byte{0, 255, 10}, Mode: 0644}}}
	root := GenericTemplate{Workflow: domain.WorkflowDefinition{ID: "custom-orchestra", Name: "Assembly", Generic: true, AutoSelectSandbox: true, Nodes: []domain.WorkflowNode{
		{ID: "beta", Type: "sop", SOPWorkflowID: second.Workflow.ID},
		{ID: "alpha", Type: "sop", SOPWorkflowID: first.Workflow.ID},
	}}}
	for _, template := range []GenericTemplate{first, second, root} {
		if err := s.PutGenericTemplate(template); err != nil {
			t.Fatal(err)
		}
	}
	return s, first, second, root
}

func TestCatalogCopyTemplateClosureIndependentOfSelectionOrder(t *testing.T) {
	s, first, second, root := copySiblingTemplates(t)
	for order, names := range [][]string{{first.Workflow.ID, second.Workflow.ID}, {second.Workflow.ID, first.Workflow.ID}, {root.Workflow.ID}} {
		for iteration := 0; iteration < 8; iteration++ {
			projectID := fmt.Sprintf("closure-%d-%d", order, iteration)
			if err := s.PutProject(domain.Project{ID: projectID, Name: projectID}); err != nil {
				t.Fatal(err)
			}
			req := CatalogCopyRequest{ProjectID: projectID, RequestID: "request-" + projectID}
			for _, name := range names {
				req.Items = append(req.Items, CatalogCopyItem{Kind: "workflows", ID: name})
			}
			result, err := s.CopyCatalog(req, func(_ string, shared bool) bool { return shared })
			if err != nil {
				t.Fatalf("order %v iteration %d: %v", names, iteration, err)
			}
			origins, err := s.catalogCopyOrigins(projectID)
			if err != nil {
				t.Fatal(err)
			}
			rules, skills := origins[catalogRef{kind: "rules", id: "shared-boundary"}], origins[catalogRef{kind: "skills", id: "shared-handbook"}]
			if len(rules) != 1 || len(skills) != 1 {
				t.Fatalf("shared dependency copied more than once: %v", origins)
			}
			files := s.SkillFileContents(skills[0].id)
			if !bytes.Equal(files["data.bin"], []byte{0, 255, 10}) {
				t.Fatal("shared binary snapshot changed")
			}
			for _, name := range []string{first.Workflow.ID, second.Workflow.ID} {
				roles := origins[catalogRef{kind: "agents", id: name + "-role"}]
				if len(roles) != 1 {
					t.Fatal("missing role")
				}
				role, _ := s.Agent(roles[0].id)
				if len(role.Rules) != 1 || role.Rules[0] != rules[0].id || len(role.Skills) != 1 || role.Skills[0] != skills[0].id {
					t.Fatalf("broken sibling mapping: %+v", role)
				}
			}
			req.RequestID += "-again"
			again, err := s.CopyCatalog(req, func(_ string, shared bool) bool { return shared })
			if err != nil || again.Dependencies != 0 || again.Items[0].TargetID != result.Items[0].TargetID {
				t.Fatalf("retry changed copy: %+v %v", again, err)
			}
		}
	}
}

func TestCatalogCopyTemplatePreparationStaysInsideSelectedClosure(t *testing.T) {
	t.Run("unselected provider does not supply missing assets", func(t *testing.T) {
		s, _, second, _ := copySiblingTemplates(t)
		_, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "isolated-template", Items: []CatalogCopyItem{{Kind: "workflows", ID: second.Workflow.ID}}}, func(_ string, shared bool) bool { return shared })
		if err == nil || !strings.Contains(err.Error(), "不存在") {
			t.Fatalf("independent template borrowed unselected dependencies: %v", err)
		}
		assertNoTemplateCopies(t, s)
	})
	t.Run("input workflow contributes its own closure", func(t *testing.T) {
		s, first, second, _ := copySiblingTemplates(t)
		second.Workflow.Inputs = []domain.WorkflowInput{{Name: "source", WorkflowID: first.Workflow.ID}}
		if err := s.PutGenericTemplate(second); err != nil {
			t.Fatal(err)
		}
		result, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "input-template", Items: []CatalogCopyItem{{Kind: "workflows", ID: second.Workflow.ID}}}, func(_ string, shared bool) bool { return shared })
		if err != nil {
			t.Fatal(err)
		}
		flow, _ := s.Workflow(result.Items[0].TargetID)
		if len(flow.Inputs) != 1 || flow.Inputs[0].WorkflowID == first.Workflow.ID || flow.Inputs[0].WorkflowID == "" {
			t.Fatal("input binding was not copied")
		}
	})
	t.Run("private dependency is not borrowed", func(t *testing.T) {
		s, first, _, root := copySiblingTemplates(t)
		first.Rules = nil
		if err := s.PutGenericTemplate(first); err != nil {
			t.Fatal(err)
		}
		if err := s.PutRule(domain.RuleDefinition{ID: "shared-boundary", ProjectID: "another-project", Name: "Private", Content: "private"}); err != nil {
			t.Fatal(err)
		}
		_, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "private-template", Items: []CatalogCopyItem{{Kind: "workflows", ID: root.Workflow.ID}}}, func(_ string, shared bool) bool { return shared })
		if err == nil || !strings.Contains(err.Error(), "无权") {
			t.Fatalf("private dependency was accepted: %v", err)
		}
		assertNoTemplateCopies(t, s)
	})
	t.Run("unreadable workflow cannot provide bundled assets", func(t *testing.T) {
		s, _, _, root := copySiblingTemplates(t)
		if err := upsert(s.DB, "workflows", map[string]any{"id": "private-flow", "name": "private", "payload": mustJSON(domain.WorkflowDefinition{ID: "private-flow", ProjectID: "another-project", AutoSelectSandbox: true})}); err != nil {
			t.Fatal(err)
		}
		root.Workflow.Nodes = append(root.Workflow.Nodes, domain.WorkflowNode{ID: "private", Type: "sop", SOPWorkflowID: "private-flow"})
		if err := s.PutGenericTemplate(root); err != nil {
			t.Fatal(err)
		}
		_, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "denied-template", Items: []CatalogCopyItem{{Kind: "workflows", ID: root.Workflow.ID}}}, func(_ string, shared bool) bool { return shared })
		if err == nil || !strings.Contains(err.Error(), "无权") {
			t.Fatalf("unreadable workflow was accepted: %v", err)
		}
		assertNoTemplateCopies(t, s)
	})
}

func TestCatalogCopyTemplateConflictingDefinitionsRejectAtomically(t *testing.T) {
	for _, part := range []string{"rule", "binary"} {
		t.Run(part, func(t *testing.T) {
			s, first, second, root := copySiblingTemplates(t)
			if part == "rule" {
				second.Rules = append([]domain.RuleDefinition(nil), first.Rules...)
				second.Rules[0].Content = "another contract"
			} else {
				second.Skills = first.Skills
				second.SkillFiles = map[string][]SkillFileInput{"shared-handbook": {{Path: "SKILL.md", Content: []byte("changed"), Mode: 0644}}}
			}
			if err := s.PutGenericTemplate(second); err != nil {
				t.Fatal(err)
			}
			_, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "conflict-template", Items: []CatalogCopyItem{{Kind: "workflows", ID: root.Workflow.ID}}}, func(_ string, shared bool) bool { return shared })
			if err == nil || !strings.Contains(err.Error(), "同标识") {
				t.Fatalf("conflicting definition accepted: %v", err)
			}
			assertNoTemplateCopies(t, s)
		})
	}
}

func TestCatalogCopyTemplateCycleAndExistingCopyKeepTheirBoundaries(t *testing.T) {
	s, first, second, _ := copySiblingTemplates(t)
	// Identical bundled definitions are one source, including binary files.
	second.Rules, second.Skills, second.SkillFiles = first.Rules, first.Skills, first.SkillFiles
	first.Workflow.Nodes = append(first.Workflow.Nodes, domain.WorkflowNode{ID: "next", Type: "sop", SOPWorkflowID: second.Workflow.ID})
	second.Workflow.Nodes = append(second.Workflow.Nodes, domain.WorkflowNode{ID: "next", Type: "sop", SOPWorkflowID: first.Workflow.ID})
	for _, template := range []GenericTemplate{first, second} {
		if err := s.PutGenericTemplate(template); err != nil {
			t.Fatal(err)
		}
	}
	req := CatalogCopyRequest{ProjectID: "platform", RequestID: "cyclic-templates", Items: []CatalogCopyItem{{Kind: "workflows", ID: first.Workflow.ID}}}
	result, err := s.CopyCatalog(req, func(_ string, shared bool) bool { return shared })
	if err != nil {
		t.Fatal(err)
	}
	first.Workflow.Nodes = append(first.Workflow.Nodes, domain.WorkflowNode{ID: "new", Type: "sop", SOPWorkflowID: "missing-new-source"})
	if err := s.PutGenericTemplate(first); err != nil {
		t.Fatal(err)
	}
	req.RequestID += "-again"
	again, err := s.CopyCatalog(req, func(_ string, shared bool) bool { return shared })
	if err != nil || again.Dependencies != 0 || again.Items[0].TargetID != result.Items[0].TargetID {
		t.Fatalf("existing copy rediscovered changed source dependencies: %+v %v", again, err)
	}
}

func assertNoTemplateCopies(t *testing.T, s *Store) {
	t.Helper()
	copies, err := s.catalogCopyOrigins("platform")
	if err != nil || len(copies) != 0 {
		t.Fatalf("failed copy left partial assets: %v %v", copies, err)
	}
}
