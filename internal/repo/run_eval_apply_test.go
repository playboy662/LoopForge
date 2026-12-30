package repo

import (
	"bytes"
	"sync"
	"testing"

	"agentflow/internal/domain"
)

func evalCopyFixture(t *testing.T, owner string, shared bool) (*Store, domain.Run, domain.RunEvalRecord) {
	t.Helper()
	s := openRunEvalTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutProject(domain.Project{ID: "eval-target", Name: "Target"}))
	if owner != "" && owner != "eval-target" {
		must(s.PutProject(domain.Project{ID: owner, Name: "Source"}))
	}
	must(s.PutSkillSnapshot(domain.SkillDefinition{ID: "eval-skill", Name: "Skill", ProjectID: owner, Shared: shared}, []SkillFileInput{{Path: "bin/data", Content: []byte{0, 255, 3}, Mode: 0755}}, true))
	must(s.PutRule(domain.RuleDefinition{ID: "eval-rule", Name: "Rule", ProjectID: owner, Shared: shared, Content: "keep rule"}))
	must(s.PutSandbox(domain.SandboxProfile{ID: "eval-box", Name: "Box", Driver: "native", ProjectID: owner, Shared: shared}))
	must(s.PutAgent(domain.AgentDefinition{ID: "eval-agent", Name: "Role", ProjectID: owner, Shared: shared, Version: 4, Prompt: "original", Skills: []string{"eval-skill"}, Rules: []string{"eval-rule"}}))
	wf := domain.WorkflowDefinition{ID: "eval-flow", Name: "Flow", ProjectID: owner, Shared: shared, SandboxProfileID: "eval-box", Status: "published", Nodes: []domain.WorkflowNode{{ID: "work", Type: "agent", AgentID: "eval-agent"}}}
	must(s.PutWorkflow(wf))
	run := domain.Run{ID: "eval-run", WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "succeeded", ExecutionContext: domain.TelemetryContext{ProjectID: "eval-target"}}
	must(s.PutRun(run))
	rec := domain.RunEvalRecord{ID: "eval-result", RunID: run.ID, Status: domain.RunEvalSucceeded, Result: domain.RunEvalResult{Recommendations: []domain.RunEvalRecommendation{
		{ID: "workflow", Target: "workflow", TargetID: wf.ID, NodeID: "work", Action: "update_node", Set: map[string]any{"maxAttempts": 3}},
		{ID: "agent", Target: "agent", TargetID: "eval-agent", NodeID: "work", Action: "append_task_prompt", Text: "tested"},
	}}}
	must(s.PutRunEval(rec))
	return s, run, rec
}

func TestRunEvalApplicationsCopyClosureAndReuseInEitherOrder(t *testing.T) {
	for _, owner := range []string{"eval-target", "source-project", ""} {
		for _, reverse := range []bool{false, true} {
			t.Run(owner+map[bool]string{true: "-agent-first", false: "-workflow-first"}[reverse], func(t *testing.T) {
				s, run, rec := evalCopyFixture(t, owner, true)
				order := []string{"workflow", "agent"}
				if reverse {
					order = []string{"agent", "workflow"}
				}
				for _, id := range order {
					var err error
					rec, err = s.ApplyRunEvalRecommendations(run.ID, rec.ID, map[string]bool{id: true}, func(string, bool) bool { return true })
					if err != nil {
						t.Fatal(err)
					}
				}
				for _, r := range rec.Result.Recommendations {
					if r.Status != domain.RunEvalRecApplied {
						t.Fatalf("not applied: %+v", r)
					}
				}
				wf, _ := s.Workflow(rec.Result.Recommendations[0].AppliedTargetID)
				agent, _ := s.Agent(rec.Result.Recommendations[1].AppliedTargetID)
				if wf.ID == "eval-flow" || agent.ID == "eval-agent" || !wf.Disabled || !agent.Disabled || wf.Shared || agent.Shared || wf.ProjectID != "eval-target" || wf.Nodes[0].AgentID != agent.ID || wf.Nodes[0].MaxAttempts != 3 || agent.Prompt != "original\n\ntested" {
					t.Fatalf("copies: %+v %+v", wf, agent)
				}
				original, _ := s.Agent("eval-agent")
				source, _ := s.Workflow("eval-flow")
				if original.Prompt != "original" || source.Nodes[0].MaxAttempts != 0 {
					t.Fatal("source changed")
				}
				b, ok := s.SkillFileContent(agent.Skills[0], "bin/data")
				refs := s.SkillFileRefs(agent.Skills[0])
				if !ok || !bytes.Equal(b, []byte{0, 255, 3}) || len(refs) != 1 || refs[0].Mode != 0755 {
					t.Fatal("binary/mode lost")
				}
				before := agent.Version
				var wg sync.WaitGroup
				for i := 0; i < 4; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						if _, err := s.ApplyRunEvalRecommendations(run.ID, rec.ID, map[string]bool{"agent": true, "workflow": true}, func(string, bool) bool { return true }); err != nil {
							t.Error(err)
						}
					}()
				}
				wg.Wait()
				after, _ := s.Agent(agent.ID)
				if after.Version != before {
					t.Fatal("duplicate application")
				}
				count := 0
				for _, a := range s.Agents() {
					if a.CopyOrigin != nil {
						count++
					}
				}
				if count != 1 {
					t.Fatalf("role copies=%d", count)
				}
			})
		}
	}
}

func TestRunEvalApplicationsAtomicFailureAndPrivateReuse(t *testing.T) {
	for _, failure := range []string{"dependency", "copy-write", "receipt-write", "invalid-recommendation", "private"} {
		t.Run(failure, func(t *testing.T) {
			shared := failure != "private"
			s, run, rec := evalCopyFixture(t, "eval-target", shared)
			read := func(string, bool) bool { return true }
			if failure == "dependency" {
				read = func(project string, shared bool) bool { return shared }
				skill, _ := s.Skill("eval-skill")
				skill.Shared = false
				if err := s.PutSkill(skill); err != nil {
					t.Fatal(err)
				}
			}
			if failure == "copy-write" {
				query := "CREATE TRIGGER eval_copy_fail BEFORE INSERT ON agents WHEN NEW.id LIKE 'copy-%' BEGIN SELECT RAISE(ABORT, 'copy failed'); END"
				if s.isMySQL() {
					query = "CREATE TRIGGER eval_copy_fail BEFORE INSERT ON agents FOR EACH ROW BEGIN IF NEW.id LIKE 'copy-%' THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'copy failed'; END IF; END"
				}
				if err := s.DB.Exec(query).Error; err != nil {
					t.Fatal(err)
				}
			}
			if failure == "receipt-write" {
				query := "CREATE TRIGGER eval_receipt_fail BEFORE UPDATE ON run_evals BEGIN SELECT RAISE(ABORT, 'receipt failed'); END"
				if s.isMySQL() {
					query = "CREATE TRIGGER eval_receipt_fail BEFORE UPDATE ON run_evals FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'receipt failed'"
				}
				if err := s.DB.Exec(query).Error; err != nil {
					t.Fatal(err)
				}
			}
			if failure == "invalid-recommendation" {
				rec.Result.Recommendations[0].NodeID = "missing"
				if err := s.PutRunEval(rec); err != nil {
					t.Fatal(err)
				}
			}
			result, err := s.ApplyRunEvalRecommendations(run.ID, rec.ID, map[string]bool{"workflow": true}, read)
			if failure == "receipt-write" {
				if err == nil {
					t.Fatal("receipt write succeeded")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if failure == "private" {
				if result.Result.Recommendations[0].AppliedTargetID != "eval-flow" {
					t.Fatal("private source copied")
				}
				return
			}
			for _, w := range s.Workflows() {
				if w.CopyOrigin != nil {
					t.Fatal("failed operation left workflow")
				}
			}
			for _, a := range s.Agents() {
				if a.CopyOrigin != nil {
					t.Fatal("failed operation left agent")
				}
			}
			original, _ := s.Workflow("eval-flow")
			if original.Nodes[0].MaxAttempts != 0 {
				t.Fatal("source mutated")
			}
		})
	}
}

func TestRunEvalReusedPrivateGraphCannotMutateSharedRole(t *testing.T) {
	s, run, rec := evalCopyFixture(t, "eval-target", false)
	agent, _ := s.Agent("eval-agent")
	agent.Shared = true
	agent.Rules, agent.Skills = nil, nil
	if err := s.PutAgent(agent); err != nil {
		t.Fatal(err)
	}
	result, err := s.ApplyRunEvalRecommendations(run.ID, rec.ID, map[string]bool{"agent": true}, func(string, bool) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if result.Result.Recommendations[1].ApplyError == "" {
		t.Fatal("shared role application was accepted")
	}
	agent, _ = s.Agent(agent.ID)
	if agent.Prompt != "original" || agent.Version != 4 {
		t.Fatal("shared source changed")
	}
}

func TestRunEvalConcurrentDifferentRecommendationsPreserveReceipts(t *testing.T) {
	s, run, rec := evalCopyFixture(t, "eval-target", true)
	synchronizeRunEvalReads(t, s)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, id := range []string{"workflow", "agent"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			<-start
			if _, err := s.ApplyRunEvalRecommendations(run.ID, rec.ID, map[string]bool{id: true}, func(string, bool) bool { return true }); err != nil {
				t.Error(err)
			}
		}(id)
	}
	close(start)
	wg.Wait()
	result, _ := s.RunEval(rec.ID)
	for _, item := range result.Result.Recommendations {
		if item.Status != domain.RunEvalRecApplied {
			t.Fatalf("lost receipt: %+v", item)
		}
	}
}
