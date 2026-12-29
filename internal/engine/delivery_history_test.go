package engine

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func installHistoricalDeliveryCatalog(t *testing.T, s *repo.Store) {
	t.Helper()
	raw, err := os.ReadFile("../../migrations/seed/001_public_catalog.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "INSERT IGNORE INTO generic_templates ") {
			continue
		}
		query := strings.NewReplacer("INSERT IGNORE", "INSERT OR IGNORE", "UTC_TIMESTAMP()", "CURRENT_TIMESTAMP", "\\\\", "\\").Replace(line)
		if err := s.DB.Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
}

// Restore a pre-policy run with its frozen definition and genuine handoff
// inputs. This is not a new-start bypass and never supplies successful nodes.
func resumeHistoricalDeliveryStage(t *testing.T, e *Engine, s *repo.Store, id string, repos []domain.RepositoryContext, ec domain.TelemetryContext) (domain.Run, error) {
	t.Helper()
	wf, ok := s.Workflow(id)
	if !ok {
		t.Fatal("missing historical stage")
	}
	var inputs []domain.Artifact
	var err error
	if repo.IsDeliveryStage(id) {
		inputs, err = e.deliveryInputs(&wf, repos, ec)
		if err != nil {
			return domain.Run{}, err
		}
	} else if err = e.resolveDelivery(&wf, repos, ec); err != nil {
		return domain.Run{}, err
	}
	profile, ok := s.Sandbox(repo.TestNativeSandboxID)
	if !ok {
		t.Fatal("missing frozen sandbox")
	}
	wf.AutoSelectSandbox = false
	wf.SandboxProfileID, wf.SandboxSnapshot = profile.ID, &domain.RunnerSandboxSpec{Profile: profile}
	now := time.Now().UTC()
	run := domain.Run{ID: fmt.Sprintf("historical-%d", now.UnixNano()), WorkflowID: wf.ID, WorkflowSnapshot: wf, Input: "Filter by date", Status: "running", ExecutionContext: ec, Repositories: repos, Nodes: map[string]*domain.NodeRun{}, CreatedAt: now, UpdatedAt: now}
	if len(repos) > 0 {
		run.Repository = repos[0]
	}
	run.ExecutionContext.RunID, run.ExecutionContext.WorkflowID = run.ID, wf.ID
	for _, node := range wf.Nodes {
		run.Nodes[node.ID] = &domain.NodeRun{NodeID: node.ID, Status: "pending"}
	}
	for _, a := range inputs {
		run.Artifacts = append(run.Artifacts, newArtifact(run.ID, deliveryInputNode, 0, a.Name, a.Path, a.MediaType, []byte(a.Content)))
	}
	if err := s.PutRun(run); err != nil {
		return domain.Run{}, err
	}
	found := false
	for _, resumed := range e.ResumeInterruptedRuns() {
		found = found || resumed == run.ID
	}
	if !found {
		t.Fatal("historical run was not resumed")
	}
	return run, nil
}

// Exercise the actual script and approval gates, replacing only the model
// nodes with deterministic local fixture producers in an isolated database.
func TestHistoricalDeliveryPlanningOriginals(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	installHistoricalDeliveryCatalog(t, s)
	p, _ := s.Project("platform")
	for _, id := range []string{repo.DeliveryProductID, repo.DeliveryArchitectureID, repo.DeliveryDevelopmentID, repo.DeliveryTestingTemplateID, repo.DeliveryAcceptanceID, repo.GenericFullDeliveryWorkflowID} {
		row, ok := s.GenericTemplateByWorkflow(id)
		if !ok {
			t.Fatal("missing template")
		}
		row.Workflow.AutoSelectSandbox = false
		row.Workflow.SandboxProfileID = repo.TestNativeSandboxID
		for i, n := range row.Workflow.Nodes {
			if n.Type != "agent" {
				continue
			}
			n.Type, n.AgentID, n.NodePrompt, n.ScriptLanguage = "script", "", "", "python"
			n.Script = "from pathlib import Path\nimport os\nR=Path('delivery/.lf-review')/os.environ['AGENTFLOW_RUN_ID']\n"
			documents := map[string]struct{ path, body string }{
				"design":       {"product/requirements/spec.md", "# Requirements\nDate filtering"},
				"prototype":    {"product/prototypes/index.html", "<!doctype html><button>Filter</button>"},
				"database":     {"technical/sql/schema.sql", "CREATE TABLE fixture (id int);"},
				"architecture": {"technical/technical/design.md", "# Technical design"},
				"cases": {"cases/cases/tests.md", `# Cases
## [C1] Restart
验收条件 {"mode":"restart","inputs":["nonce"],"control":"echo","expected":"nonce"}
## [C2] Recover
验收条件 {"mode":"change","inputs":["fresh"],"control":"save","expected":"busy","response":"POST /items 503"}`},
			}
			if doc, ok := documents[n.ID]; ok {
				n.Script += fmt.Sprintf("p=R/%q\np.parent.mkdir(parents=True,exist_ok=True)\np.write_text(%q)\n", doc.path, doc.body)
			}
			for _, out := range n.ArtifactOutputs {
				body := "review fixture"
				switch out.Name {
				case "decision":
					body = `{"ready":true,"reason":"reviewed"}`
				case "results":
					body = `{"executed":1,"defects":[],"port":0,"manualSteps":"verify filter"}`
				}
				n.Script += fmt.Sprintf("Path(%q).write_text(%q)\n", out.Path, body)
			}
			row.Workflow.Nodes[i] = n
		}
		if err := s.PutGenericTemplate(row); err != nil {
			t.Fatal(err)
		}
	}
	e := New(s, runtime.NewManagerWithLimit(t.TempDir(), 1))
	for _, issueID := range []string{"plans", "technical"} {
		if err := s.PutIssue(domain.Issue{ID: issueID, ProjectID: p.ID, Title: "Filter", Description: "Filter by date", Source: "local", Kind: "requirement"}); err != nil {
			t.Fatal(err)
		}
		ec := domain.TelemetryContext{ProjectID: p.ID, IssueID: issueID, ResponsibleUserID: p.OwnerID}
		for _, id := range []string{repo.DeliveryProductID, repo.DeliveryArchitectureID} {
			if issueID == "technical" && id != repo.DeliveryArchitectureID {
				continue
			}
			var repos []domain.RepositoryContext
			if _, err := e.StartWithRepositoriesContext(id, "new start is forbidden", repos, ec); err == nil {
				t.Fatal("legacy shared stage accepted a new run")
			}
			started, err := resumeHistoricalDeliveryStage(t, e, s, id, repos, ec)
			if err != nil {
				t.Fatal(err)
			}
			approvals := 0
			deadline := time.Now().Add(35 * time.Second)
			for {
				time.Sleep(30 * time.Millisecond)
				run, ok := s.RunState(started.ID)
				if !ok || time.Now().After(deadline) {
					t.Fatalf("%s timeout %s", id, run.Status)
				}
				if run.Status == "failed" || run.Status == "cancelled" {
					for _, node := range run.Nodes {
						if node.Error != "" {
							t.Log(node.NodeID, node.Error, node.Output)
						}
					}
					t.Fatalf("%s %s", id, run.Status)
				}
				if run.OwnerInstanceID != "" {
					continue
				}
				if run.Status == "waiting" {
					if id == repo.DeliveryAcceptanceID {
						if run.Nodes["accept"].Status != "waiting_approval" || run.Nodes["mr"].Status == "succeeded" {
							t.Fatal("owner approval bypassed")
						}
						if err := e.Cancel(run.ID); err != nil {
							t.Fatal(err)
						}
						break
					}
					for _, n := range run.Nodes {
						if n.Status == "waiting_approval" {
							if n.Error != "" {
								t.Fatal(n.Error)
							}
							source := reviewNode(run.WorkflowSnapshot, n.NodeID).ReviewSource
							batch := run.Nodes[source].ReviewBatch
							if batch == nil {
								t.Fatal("missing real review batch")
							}
							if err := e.ApproveBy(p.OwnerID, run.ID, n.NodeID, "no selection"); err == nil {
								t.Fatal("accepted missing original selection")
							}
							expected := NodeExpectation{NodeID: n.NodeID, Status: n.Status, Attempt: n.Attempt, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}}
							if err := e.ApproveBy(p.OwnerID, run.ID, n.NodeID, "fixture review", expected); err != nil {
								t.Fatal(n.NodeID, err)
							}
							approvals++
							break
						}
					}
				}
				if run.Status == "succeeded" {
					if id == repo.DeliveryAcceptanceID {
						t.Fatal("did not stop for Owner")
					}
					expected := map[string]int{repo.DeliveryProductID: 1, repo.DeliveryArchitectureID: 2}[id]
					if run.Nodes["handoff"].Status != "succeeded" || approvals != expected {
						t.Fatalf("%s handoff/review mismatch %d", id, approvals)
					}
					approved := false
					for _, a := range run.Artifacts {
						if strings.HasPrefix(a.Path, "delivery/confirmed/requirements/") {
							approved = true
						}
					}
					if (issueID == "plans") != approved {
						t.Fatal("wrong or fabricated upstream review")
					}
					break
				}
			}
		}
	}
	if len(s.Runs()) != 3 {
		t.Fatal("unexpected follow-up")
	}
	for _, id := range []string{repo.GenericFullDeliveryWorkflowID, repo.DeliveryDevelopmentID, repo.DeliveryTestingTemplateID, repo.DeliveryAcceptanceID} {
		if _, err := e.StartWithRepositoriesContext(id, "new legacy use", nil, domain.TelemetryContext{ProjectID: p.ID}); err == nil {
			t.Fatalf("new legacy entry admitted %s", id)
		}
	}
}
