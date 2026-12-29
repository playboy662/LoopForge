package engine

import (
	"context"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestStageOriginalGateExecution(t *testing.T) {
	for _, mode := range []string{"ddl", "noddl", "cases"} {
		t.Run(mode, func(t *testing.T) {
			e, p := stageProduct(t)
			r := stageSample(t, e, p, mode != "cases", mode == "ddl")
			source, gate := "technical", technicalGate
			if mode == "cases" {
				source, gate = "testplan", caseGate
			}
			prior := r.Nodes[source].ReviewBatch
			r.Nodes[source].ReviewBatch = nil
			r.Status = "running"
			r.Nodes[gate].Status = "pending"
			r.Nodes[gate].Attempt = 1
			if err := e.repo.PutRun(r); err != nil {
				t.Fatal(err)
			}
			active := leaseEngine(t, e.repo, "original")
			if _, err := active.acquireLease(r); err != nil {
				t.Fatal(err)
			}
			active.executeNode(context.Background(), r.ID, r.WorkflowSnapshot, reviewNode(r.WorkflowSnapshot, gate))
			got, _ := e.repo.RunProgress(r.ID)
			n := got.Nodes[gate]
			if n.Status != "waiting_approval" || got.Nodes[source].ReviewBatch == nil || got.Nodes[source].ReviewBatch.Digest != prior.Digest || len(StageReviewFiles(got, gate)) != len(prior.Files) {
				t.Fatalf("gate=%s status=%s err=%s batch=%v expected files=%d", gate, n.Status, n.Error, got.Nodes[source].ReviewBatch, len(prior.Files))
			}
			choice := &domain.ReviewChoice{Digest: prior.Digest, Files: prior.Files}
			if err := active.ApproveBy(1, r.ID, gate, "", NodeExpectation{NodeID: gate, Status: n.Status, Attempt: n.Attempt, Review: choice}); err != nil {
				t.Fatal(err)
			}
			finished := waitRun(t, e.repo, r.ID, 5*time.Second, func(v domain.Run) bool { return v.Status == "succeeded" })
			if !finished.Nodes[source].ReviewBatch.Accepted {
				t.Fatal("executed gate lost its accepted originals")
			}
		})
	}
}
