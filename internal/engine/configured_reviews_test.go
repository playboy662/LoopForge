package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func configuredReviewFixture(t *testing.T, nested bool) (*Engine, domain.Run) {
	t.Helper()
	e, _ := cvEEngine(t)
	e.executeRuns = false
	w := domain.WorkflowDefinition{ID: "customer-audit", Name: "客户核验", ProjectID: "platform", Nodes: []domain.WorkflowNode{
		{ID: "draw-map", Name: "绘图", Type: "script", ArtifactOutputs: []domain.ArtifactContract{{Name: "map", Path: "audit/view.html", MediaType: "text/html", Required: true}, {Name: "notes", Path: "audit/notes.md", MediaType: "text/markdown"}}},
		{ID: "check-by-script", Name: "脚本验收", Type: "script"},
		{ID: "customer-signoff", Name: "客户确认", Type: "approval", ReviewSource: "check-by-script", ReviewDocuments: []domain.WorkflowArtifactRef{{NodeID: "draw-map", Name: "map"}, {NodeID: "draw-map", Name: "notes"}}, Approvers: &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}, RejectTo: "draw-map"},
	}, Edges: []domain.WorkflowEdge{{Source: "draw-map", Target: "check-by-script"}, {Source: "check-by-script", Target: "customer-signoff"}}}
	r := domain.Run{ID: "customer-audit-run", WorkflowID: w.ID, WorkflowSnapshot: w, Status: "waiting", ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1}, Nodes: map[string]*domain.NodeRun{}}
	if nested {
		r.ExecutionContext.ParentRunID, r.ExecutionContext.ParentNodeID = "parent-audit", "custom-child"
		parent := domain.Run{ID: "parent-audit", Status: "running", WorkflowID: "custom-parent", ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1}, Nodes: map[string]*domain.NodeRun{"custom-child": {NodeID: "custom-child", Status: "running", Attempt: 1, ChildRunID: r.ID}}}
		if err := e.repo.PutRun(parent); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range w.Nodes {
		r.Nodes[n.ID] = &domain.NodeRun{NodeID: n.ID, Status: "succeeded", Attempt: 1}
	}
	r.Nodes["customer-signoff"].Status, r.Nodes["customer-signoff"].Attempt = "pending", 0
	r.Artifacts = []domain.Artifact{newArtifact(r.ID, "draw-map", 1, "map", "audit/view.html", "text/html", []byte("<html><body>Customer map</body></html>"))}
	if err := e.repo.PutRun(r); err != nil {
		t.Fatal(err)
	}
	return e, r
}

func TestConfiguredReviewExecutesAndApprovesExactOriginals(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(map[bool]string{false: "independent", true: "nested"}[nested], func(t *testing.T) {
			e, r := configuredReviewFixture(t, nested)
			e.ConfigureExecution("configured-review", "configured-review", time.Minute, true)
			r = leaseRunnerDispatch(t, e, r)
			e.executeNode(t.Context(), r.ID, r.WorkflowSnapshot, r.WorkflowSnapshot.Nodes[2])
			e.executeRuns = false
			view, _ := e.repo.RunProgress(r.ID)
			if view.Nodes["customer-signoff"].Status != "waiting_approval" {
				t.Fatalf("gate did not wait: %+v", view.Nodes["customer-signoff"])
			}
			if view.Artifacts[0].Content != "" || len(ConfiguredReviewFiles(view, "customer-signoff")) != 1 {
				t.Fatal("metadata-only review failed or optional output became mandatory")
			}
			batch := view.Nodes["check-by-script"].ReviewBatch
			ex := NodeExpectation{NodeID: "customer-signoff", Status: "waiting_approval", Attempt: 1, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: slices.Clone(batch.Files)}}
			for _, actor := range []int64{0, 99} {
				if err := e.ApproveBy(actor, r.ID, ex.NodeID, "", ex); err == nil {
					t.Fatal("unauthorized approval accepted")
				}
			}
			bad := ex
			bad.Review = &domain.ReviewChoice{Digest: batch.Digest, Files: nil}
			if err := e.ApproveBy(1, r.ID, ex.NodeID, "", bad); err == nil {
				t.Fatal("partial approval accepted")
			}
			if err := e.ApproveBy(1, r.ID, ex.NodeID, "", ex); err != nil {
				t.Fatal(err)
			}
			got, _ := e.repo.RunState(r.ID)
			if !got.Nodes["check-by-script"].ReviewBatch.Accepted || got.Nodes[ex.NodeID].Status != "succeeded" {
				t.Fatal("approval did not persist")
			}
			if got.Artifacts[0].Content != r.Artifacts[0].Content {
				t.Fatal("review rewrote original")
			}
		})
	}
}

func TestConfiguredReviewRejectsChangedOrAmbiguousSources(t *testing.T) {
	e, source := configuredReviewFixture(t, false)
	source.Nodes["customer-signoff"].Attempt = 1
	for _, scenario := range []string{"missing", "duplicate", "path", "attempt", "parallel", "project", "body"} {
		t.Run(scenario, func(t *testing.T) {
			r := source
			r.Artifacts = slices.Clone(source.Artifacts)
			switch scenario {
			case "missing":
				r.Artifacts = nil
			case "duplicate":
				r.Artifacts = append(r.Artifacts, r.Artifacts[0])
			case "path":
				r.Artifacts[0].Path = "audit/other.html"
			case "attempt":
				r.Artifacts[0].Attempt--
			case "parallel":
				r.WorkflowSnapshot.Edges = nil
			case "project":
				r.ExecutionContext.ProjectID = "other-project"
			case "body":
				r.Artifacts[0].SHA256 = strings.Repeat("0", 64)
			}
			files, _, err := configuredReviewReceipt(r, "customer-signoff")
			if err == nil {
				err = e.verifyConfiguredReviewBytes(t.Context(), r, files)
			}
			if err == nil {
				t.Fatal("invalid source accepted")
			}
		})
	}
}

func TestConfiguredReviewKeepsEvidencePrivateAndRejectsChangedEvidence(t *testing.T) {
	e, run := configuredReviewFixture(t, false)
	evidence := domain.WorkflowArtifactRef{NodeID: "check-by-script", Name: "private-check"}
	run.WorkflowSnapshot.Nodes[1].ArtifactOutputs = []domain.ArtifactContract{{Name: evidence.Name, Path: "audit/check.bin", MediaType: "application/octet-stream", Required: true}}
	run.WorkflowSnapshot.Nodes[2].ReviewEvidence = []domain.WorkflowArtifactRef{evidence}
	run.Artifacts = append(run.Artifacts, newArtifact(run.ID, evidence.NodeID, 1, evidence.Name, "audit/check.bin", "application/octet-stream", []byte{0, 255, 14}))
	if err := domain.ValidateWorkflowReviewDocuments(run.WorkflowSnapshot); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.PutRun(run); err != nil {
		t.Fatal(err)
	}
	e.ConfigureExecution("evidence-check", "evidence-check", time.Minute, true)
	run = leaseRunnerDispatch(t, e, run)
	e.executeNode(t.Context(), run.ID, run.WorkflowSnapshot, run.WorkflowSnapshot.Nodes[2])
	e.executeRuns = false
	view, _ := e.repo.RunProgress(run.ID)
	batch := view.Nodes["check-by-script"].ReviewBatch
	if view.Nodes["customer-signoff"].Status != "waiting_approval" || batch == nil || len(batch.Files) != 1 {
		t.Fatal("hidden evidence changed visible choices", view.Nodes["customer-signoff"])
	}
	visible := ConfiguredReviewFiles(view, "customer-signoff")
	all, _, err := configuredReviewReceipt(view, "customer-signoff")
	if err != nil || len(visible) != 1 || visible[0].Name != "map" || len(all) != 2 {
		t.Fatal("private evidence projection failed", err)
	}
	expected := NodeExpectation{NodeID: "customer-signoff", Status: "waiting_approval", Attempt: 1, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: slices.Clone(batch.Files)}}
	changed, _ := e.repo.RunState(run.ID)
	changed.Artifacts[1].Content = "changed"
	changed.Artifacts[1].Size = 7
	changed.Artifacts[1].SHA256 = sha256Hex([]byte("changed"))
	if err = e.repo.PutRun(changed); err != nil {
		t.Fatal(err)
	}
	if err = e.ApproveBy(1, run.ID, expected.NodeID, "", expected); err == nil {
		t.Fatal("changed private evidence approved using old receipt")
	}
}

func TestConfiguredReviewRequiresPresentVisibleDocument(t *testing.T) {
	for _, present := range []bool{false, true} {
		t.Run(map[bool]string{false: "all-visible-missing", true: "optional-visible-present"}[present], func(t *testing.T) {
			e, run := configuredReviewFixture(t, false)
			run.WorkflowSnapshot.Nodes[2].ReviewDocuments = []domain.WorkflowArtifactRef{{NodeID: "draw-map", Name: "notes"}}
			run.WorkflowSnapshot.Nodes[2].ReviewEvidence = []domain.WorkflowArtifactRef{{NodeID: "draw-map", Name: "map"}}
			if present {
				run.Artifacts = append(run.Artifacts, newArtifact(run.ID, "draw-map", 1, "notes", "audit/notes.md", "text/markdown", []byte("Visible note")))
			}
			if err := domain.ValidateWorkflowReviewDocuments(run.WorkflowSnapshot); err != nil {
				t.Fatal(err)
			}
			if err := e.repo.PutRun(run); err != nil {
				t.Fatal(err)
			}
			e.ConfigureExecution("visible-review", "isolated", time.Minute, true)
			run = leaseRunnerDispatch(t, e, run)
			e.executeNode(t.Context(), run.ID, run.WorkflowSnapshot, run.WorkflowSnapshot.Nodes[2])
			e.executeRuns = false
			view, _ := e.repo.RunProgress(run.ID)
			batch := view.Nodes["check-by-script"].ReviewBatch
			if !present {
				if view.Nodes["customer-signoff"].Status == "waiting_approval" || batch != nil {
					t.Fatal("empty visible review reached approval")
				}
				if err := e.ApproveBy(1, run.ID, "customer-signoff", "", NodeExpectation{NodeID: "customer-signoff", Review: &domain.ReviewChoice{}}); err == nil {
					t.Fatal("empty visible review approved")
				}
				return
			}
			if batch == nil || len(batch.Files) != 1 || view.Nodes["customer-signoff"].Status != "waiting_approval" {
				t.Fatal("present optional visible document rejected")
			}
			expected := NodeExpectation{NodeID: "customer-signoff", Status: "waiting_approval", Attempt: view.Nodes["customer-signoff"].Attempt, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: slices.Clone(batch.Files)}}
			if err := e.ApproveBy(1, run.ID, "customer-signoff", "", expected); err != nil {
				t.Fatal(err)
			}
		})
	}
}
