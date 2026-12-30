package repo

import (
	"reflect"
	"testing"

	"agentflow/internal/domain"
)

func TestDualRepoConfigurationUsesOrdinaryDefaultsWithoutLegacyExecutors(t *testing.T) {
	for _, mode := range []string{"explicit", "inherited", "executor-only", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			s := dualStore(t)
			root := dualCopy(t, s, "platform", "ordinary-defaults")
			bindDualRepoTestResources(t, s, root)
			if err := s.DB.Exec("DELETE FROM executors").Error; err != nil {
				t.Fatal(err)
			}
			roles := map[string]domain.AgentDefinition{}
			for i, a := range s.Agents() {
				if a.ProjectID != root.ProjectID || a.Shared {
					continue
				}
				a.ExecutorID, a.Model, a.Effort = "codex", "gpt-6.1-sol", "xhigh"
				if mode == "inherited" || mode == "mixed" && i%2 == 0 {
					a.ExecutorID, a.Model, a.Effort = "", "", ""
				} else if mode == "executor-only" {
					a.Model, a.Effort = "", ""
				}
				if err := s.PutAgent(a); err != nil {
					t.Fatal(err)
				}
				roles[a.ID], _ = s.Agent(a.ID)
			}
			var children []string
			for _, w := range s.Workflows() {
				if !IsDualRepo(w) || w.ProjectID != root.ProjectID {
					continue
				}
				if mode == "mixed" {
					w.AutoSelectSandbox, w.SandboxProfileID = true, ""
				}
				for i := range w.Nodes {
					w.Nodes[i].ExecutionRunnerID = ""
					if w.Nodes[i].Type == "approval" {
						w.Nodes[i].Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}
					}
				}
				if err := s.PutWorkflow(w); err != nil {
					t.Fatal("save defaults:", err)
				}
				if _, err := s.PublishWorkflow(w.ID); err != nil {
					t.Fatal("publish defaults:", err)
				}
				if w.ID != root.ID {
					children = append(children, w.ID)
				}
			}
			if len(children) != 6 {
				t.Fatal("expected 02B and five other children")
			}
			for _, id := range dualRepoTestDependencyOrder(root.ID) {
				if _, err := s.SetWorkflowDisabled(id, false); err != nil {
					t.Fatalf("enable %s: %v", id, err)
				}
				w, _ := s.Workflow(id)
				if err := s.ValidateConfiguredWorkflowReady(w); err != nil {
					t.Fatalf("admit %s: %v", id, err)
				}
				if err := s.PutWorkflow(w); err != nil {
					t.Fatalf("save enabled %s: %v", id, err)
				}
				for _, n := range w.Nodes {
					if n.Type == "approval" && n.Approvers.Empty() {
						t.Fatal("explicit configured reviewer was lost")
					}
				}
			}
			for id, want := range roles {
				got, _ := s.Agent(id)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("role choice was rewritten: %s", id)
				}
			}
			if len(s.Executors()) != 0 || len(s.Runs()) != 0 {
				t.Fatal("configuration must not seed executors or execute business")
			}
		})
	}
}

func TestDualRepoIndependentConfigurationIgnoresUnreferencedStages(t *testing.T) {
	s := dualStore(t)
	root := dualCopy(t, s, "platform", "independent-defaults")
	bindDualRepoTestResources(t, s, root)
	// Simulate a legacy incomplete group without using production deletion to
	// bypass its reference protection. The independent 01 does not reference 04.
	if err := s.DB.Exec("DELETE FROM workflows WHERE id = ?", root.ID+"-testing").Error; err != nil {
		t.Fatal(err)
	}
	product, _ := s.Workflow(root.ID + "-product")
	if err := s.ValidateConfiguredWorkflowReady(product); err != nil {
		t.Fatal("unreferenced missing stage blocks independent 01:", err)
	}
	if err := s.ValidateConfiguredWorkflowReady(root); err == nil {
		t.Fatal("00 must retain its actual six correctly sourced children")
	}
	product.Status = "draft"
	product.Disabled = false
	if err := s.ValidateConfiguredWorkflowReady(product); err != nil {
		t.Fatal("ordinary draft lifecycle was rejected:", err)
	}
}
