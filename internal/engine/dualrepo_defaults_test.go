package engine

import (
	"reflect"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestSevenGraphsExecutorDefaultsAndResponsibleReviews(t *testing.T) {
	for _, mode := range []string{"explicit", "inherited", "executor-only", "mixed", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			f, root, product := sevenGraphRunnerFixture(t)
			if err := f.s.DB.Exec("DELETE FROM executors").Error; err != nil {
				t.Fatal(err)
			}
			if mode == "legacy" {
				if err := f.s.PutExecutor(domain.ExecutorDefinition{ID: "old-codex", Name: "Legacy Codex", Kind: "codex", Binary: "must-not-run", Model: "legacy-model"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.s.SetProjectRunnerPreference(1, f.ec.ProjectID, "seven-shared", ""); err != nil {
				t.Fatal(err)
			}
			models := []domain.CLIModel{{ID: "inherited-model", ReasoningEfforts: &[]string{"high"}}}
			if err := f.s.SetRunnerLoginModels("seven-shared", 1, "codex", models); err != nil {
				t.Fatal(err)
			}
			roles := map[string]domain.AgentDefinition{}
			for i, role := range f.s.Agents() {
				if role.ProjectID != f.ec.ProjectID {
					continue
				}
				role.ExecutorID, role.Model, role.Effort = "codex", "gpt-6.1-sol", "xhigh"
				if i%2 != 0 {
					role.Effort = "high"
				}
				if mode == "inherited" || mode == "mixed" && i%2 == 0 {
					role.ExecutorID, role.Model, role.Effort = "", "", ""
				} else if mode == "executor-only" {
					role.Model, role.Effort = "", ""
				} else if mode == "legacy" {
					role.ExecutorID, role.Model, role.Effort = "old-codex", "", ""
				}
				if err := f.s.PutAgent(role); err != nil {
					t.Fatal(err)
				}
				roles[role.ID], _ = f.s.Agent(role.ID)
			}
			catalog := map[string]domain.WorkflowDefinition{}
			reviewCount := 0
			for _, wf := range f.s.Workflows() {
				if !repo.IsDualRepo(wf) || wf.ProjectID != f.ec.ProjectID {
					continue
				}
				if mode == "mixed" {
					wf.AutoSelectSandbox, wf.SandboxProfileID = true, ""
				}
				for i := range wf.Nodes {
					if wf.Nodes[i].Type == "approval" {
						wf.Nodes[i].Approvers = nil
					}
				}
				if err := f.s.PutWorkflow(wf); err != nil {
					t.Fatal(err)
				}
				catalog[wf.ID], _ = f.s.Workflow(wf.ID)
				for _, node := range dualRepoRunDefaults(wf).Nodes {
					if node.Type == "approval" {
						reviewCount++
						if !reflect.DeepEqual(node.Approvers, &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}) {
							t.Fatal("a human gate did not keep the responsible-only policy")
						}
					}
				}
			}
			if reviewCount != 4 {
				t.Fatal("the four human gates were not preserved")
			}
			for _, id := range []string{product, root} {
				if _, err := f.e.PreflightSOPRun(t.Context(), id, nil, f.ec); err != nil {
					t.Fatal("ordinary preflight:", err)
				}
				run, err := f.e.StartWithRepositories(t.Context(), id, "Isolated configuration; execution disabled", nil, f.ec)
				if err != nil {
					t.Fatal("ordinary start:", err)
				}
				if id == root {
					ec := run.ExecutionContext
					ec.ParentRunID, ec.ParentNodeID = run.ID, "product"
					run, err = f.e.startWithRepositories(t.Context(), product, "Isolated child", nil, ec, true)
					if err != nil {
						t.Fatal("parent-to-child:", err)
					}
				}
				gates := 0
				for _, node := range run.WorkflowSnapshot.Nodes {
					if node.Type == "approval" {
						gates++
						if !reflect.DeepEqual(node.Approvers, &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}) {
							t.Fatalf("default review is not responsible-only: %+v", node.Approvers)
						}
					} else if node.Type == "agent" {
						role, _ := workflowAgent(f.s, run.WorkflowSnapshot, node.AgentID)
						ex, err := workflowNodeExecutor(f.s, run.WorkflowSnapshot, node, role)
						if err != nil || ex.Kind != "codex" || ex.Binary != "codex" {
							t.Fatalf("ordinary executor: %+v, %v", ex, err)
						}
						switch {
						case role.ExecutorID == "":
							if ex.Model != "inherited-model" || ex.Effort != "high" {
								t.Fatalf("inherited choice: %+v", ex)
							}
						case mode == "legacy":
							if ex.Model != "legacy-model" {
								t.Fatalf("legacy model lost: %+v", ex)
							}
						default:
							if ex.Model != role.Model || ex.Effort != role.Effort {
								t.Fatalf("explicit model or CLI-native default rewritten: %+v", ex)
							}
						}
					}
					if run.Nodes[node.ID].Status == "running" {
						t.Fatal("configuration fixture executed business")
					}
				}
				if gates != 1 {
					t.Fatal("01 lost its human review")
				}
			}
			for id, want := range roles {
				got, _ := f.s.Agent(id)
				if !reflect.DeepEqual(got, want) {
					t.Fatal("stored role changed:", id)
				}
			}
			for id, want := range catalog {
				got, _ := f.s.Workflow(id)
				if !reflect.DeepEqual(got, want) {
					t.Fatal("catalog choices or revisions changed:", id)
				}
			}
		})
	}
}

func TestSevenGraphsOrdinaryAdmissionStillRejectsRealErrors(t *testing.T) {
	for _, kind := range []string{"unknown-executor", "unsupported-legacy", "disabled-role", "disabled-skill", "disabled-sandbox", "missing-child", "revoked-machine"} {
		t.Run(kind, func(t *testing.T) {
			f, root, product := sevenGraphRunnerFixture(t)
			wf, _ := f.s.Workflow(product)
			inject := func(sql string, args ...any) {
				t.Helper()
				if err := f.s.DB.Exec(sql, args...).Error; err != nil {
					t.Fatal(err)
				}
			}
			var role domain.AgentDefinition
			for _, n := range wf.Nodes {
				if n.Type == "agent" {
					role, _ = f.s.Agent(n.AgentID)
					break
				}
			}
			switch kind {
			case "unknown-executor", "unsupported-legacy":
				role.ExecutorID = "not-a-supported-cli"
				if kind == "unsupported-legacy" {
					if err := f.s.PutExecutor(domain.ExecutorDefinition{ID: role.ExecutorID, Name: "Unsupported", Kind: "custom", Binary: "must-not-run"}); err != nil {
						t.Fatal(err)
					}
				}
				if err := f.s.PutAgent(role); err != nil {
					t.Fatal(err)
				}
			case "disabled-role":
				inject("UPDATE agents SET payload = json_set(payload, '$.disabled', json('true')) WHERE id = ?", role.ID)
			case "disabled-skill":
				if len(role.Skills) == 0 {
					t.Fatal("fixture missing required skill")
				}
				inject("UPDATE skills SET payload = json_set(payload, '$.disabled', json('true')) WHERE id = ?", role.Skills[0])
			case "disabled-sandbox":
				inject("UPDATE sandboxes SET payload = json_set(payload, '$.disabled', json('true')) WHERE id = ?", wf.SandboxProfileID)
			case "missing-child":
				product = root
				inject("DELETE FROM workflows WHERE id = ?", root+"-testing")
			case "revoked-machine":
				wf.Nodes[0].ExecutionRunnerID = "seven-shared"
				if err := f.s.PutWorkflow(wf); err != nil {
					t.Fatal(err)
				}
				if err := f.s.SetRunnerSharedProjects("seven-shared", 1, nil); err != nil {
					t.Fatal(err)
				}
			}
			before := len(f.s.Runs())
			if _, err := f.e.PreflightSOPRun(t.Context(), product, nil, f.ec); err == nil {
				t.Fatal("real error passed preflight")
			}
			if _, err := f.e.StartWithRepositories(t.Context(), product, "Must reject before execution", nil, f.ec); err == nil {
				t.Fatal("real error admitted")
			}
			if len(f.s.Runs()) != before {
				t.Fatal("rejected start created a run")
			}
		})
	}
}

func TestSevenGraphsRunDefaultsPreserveExplicitOrdinaryAndHistoricalRules(t *testing.T) {
	w := domain.WorkflowDefinition{BuiltinOrigin: &domain.BuiltinOrigin{Bundle: repo.DualRepoBundle, Group: "group"}, Nodes: []domain.WorkflowNode{
		{ID: "default", Type: "approval"},
		{ID: "explicit", Type: "approval", Approvers: &domain.NodeApprovers{UserIDs: []int64{42}}},
	}}
	got := dualRepoRunDefaults(w)
	if w.Nodes[0].Approvers != nil || got.Nodes[0].Approvers == nil || !reflect.DeepEqual(got.Nodes[1], w.Nodes[1]) {
		t.Fatal("historical input or explicit rule changed")
	}
	for _, ordinary := range []domain.WorkflowDefinition{{ID: "generic-frontend"}, {ID: "old-five-stage"}, {ID: "ordinary-project", Nodes: w.Nodes}} {
		if !reflect.DeepEqual(dualRepoRunDefaults(ordinary), ordinary) {
			t.Fatal("ordinary workflow changed:", ordinary.ID)
		}
	}
	if !reflect.DeepEqual(got.Nodes[0].Approvers.Roles, []string{domain.ApproverRoleResponsible}) {
		t.Fatal("empty configuration did not become responsible-only in the new snapshot")
	}
}

func TestSevenGraphsRefreshPreservesReviewScopeAndFrozenWork(t *testing.T) {
	for _, kind := range []string{"renamed", "same-version", "routed-script", "explicit-reviewer", "ordinary", "historical-unrefreshed"} {
		t.Run(kind, func(t *testing.T) {
			e, s := newRecoveryEngine(t)
			e.executeRuns = false
			// This reduced frozen-graph fixture never enters run admission.
			// Real enabled seven-stage start/refresh is covered through HTTP.
			w := domain.WorkflowDefinition{ID: "refresh-review", Name: "Original", ProjectID: "platform", Disabled: true, Version: 1, Revision: 1,
				BuiltinOrigin: &domain.BuiltinOrigin{Bundle: repo.DualRepoBundle, Group: "private-group"},
				Nodes: []domain.WorkflowNode{
					{ID: "done", Type: "script", Script: "completed original"},
					{ID: "repair", Type: "script", Script: "old body"},
					{ID: "review", Type: "approval", RejectTo: "repair"},
				}, Edges: []domain.WorkflowEdge{{ID: "chosen", Source: "done", Target: "repair"}, {ID: "gate", Source: "repair", Target: "review"}}}
			if kind == "ordinary" {
				w.BuiltinOrigin = nil
			}
			if kind == "explicit-reviewer" {
				w.Nodes[2].Approvers = &domain.NodeApprovers{UserIDs: []int64{42}}
			}
			if err := s.PutWorkflow(w); err != nil {
				t.Fatal(err)
			}
			w, _ = s.Workflow(w.ID)
			r := domain.Run{ID: "refresh-review-run", WorkflowID: w.ID, WorkflowSnapshot: dualRepoRunDefaults(w), Status: "waiting",
				ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1},
				Nodes: map[string]*domain.NodeRun{
					"done":   {NodeID: "done", Status: "succeeded", Attempt: 3, Output: "approved originals", ReviewBatch: &domain.ReviewBatch{Kind: "product", Digest: "frozen", Accepted: true}},
					"repair": {NodeID: "repair", Status: "pending", Attempt: 2},
					"review": {NodeID: "review", Status: "waiting_approval", Attempt: 2},
				}}
			if kind == "routed-script" {
				r.Nodes["done"].RouteDecision = &domain.RouteDecision{SelectedEdges: map[string]bool{"id:chosen": true}}
				r.Nodes["review"].Status = "pending"
			}
			if kind == "historical-unrefreshed" {
				r.WorkflowSnapshot = w
			}
			if err := s.PutRun(r); err != nil {
				t.Fatal(err)
			}
			before, _ := s.RunState(r.ID)
			latest := w
			latest.Nodes = append([]domain.WorkflowNode(nil), w.Nodes...)
			if kind != "same-version" {
				latest.Name, latest.Version = "Display name only", 2
			}
			if kind == "routed-script" {
				latest.Nodes[1].Script = "repaired body"
			}
			if err := s.PutWorkflow(latest); err != nil {
				t.Fatal(err)
			}
			if kind != "historical-unrefreshed" {
				if err := e.RefreshRunSOP(r.ID); err != nil {
					t.Fatal("explicit refresh:", err)
				}
			}
			after, _ := s.RunState(r.ID)
			if !reflect.DeepEqual(before.Nodes, after.Nodes) {
				t.Fatal("refresh changed originals, attempts, gate state or route decision")
			}
			want := before.WorkflowSnapshot.ApprovalNodeApprovers("review")
			if !reflect.DeepEqual(after.WorkflowSnapshot.ApprovalNodeApprovers("review"), want) {
				t.Fatalf("refresh changed the review authorization: got %+v want %+v", after.WorkflowSnapshot.ApprovalNodeApprovers("review"), want)
			}
			if kind == "routed-script" && reviewNode(after.WorkflowSnapshot, "repair").Script != "repaired body" {
				t.Fatal("frozen route prevented a safe pending script repair")
			}
			if kind == "same-version" && !reflect.DeepEqual(before, after) {
				t.Fatal("same revision refresh modified a run")
			}
			stored, _ := s.Workflow(w.ID)
			if !reflect.DeepEqual(stored.ApprovalNodeApprovers("review"), w.ApprovalNodeApprovers("review")) {
				t.Fatal("refresh rewrote catalog approval rules")
			}
		})
	}
}
