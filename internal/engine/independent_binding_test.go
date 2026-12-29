package engine

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"testing"
	"time"
)

func TestIndependentBinding(t *testing.T) {
	for _, k := range []string{"pExistingChildDiffers", "pWorkflowDiffers", "pNodeSucceeded", "childSucceeded", "childCancelled", "resumeWorkflowDiffers", "resumeChildStatusRewritten", "valid"} {
		t.Run(k, func(t *testing.T) {
			s, err := repo.OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			p := syntheticFlow("owner", domain.TelemetryContext{}, "branch")
			p.WorkflowSnapshot.Tags = []string{"delivery-review-v1"}
			p.Status, p.Nodes["branch"].Status, p.Nodes["branch"].ChildRunID = "running", "failed", "run-branch"
			c := syntheticFlow("branch", domain.TelemetryContext{ParentRunID: p.ID, ParentNodeID: "branch", WorkspaceRunID: p.ID}, "task")
			c.Status, c.Nodes["task"].Status = "failed", "failed"
			switch k {
			case "pExistingChildDiffers":
				p.Nodes["branch"].ChildRunID = "run-other"
			case "pWorkflowDiffers":
				p.WorkflowSnapshot.Nodes[0].SOPWorkflowID = "other"
			case "pNodeSucceeded":
				p.Nodes["branch"].Status = "succeeded"
			case "childSucceeded":
				c.Status, c.Nodes["task"].Status = "succeeded", "succeeded"
			case "childCancelled":
				c.Status = "cancelled"
			}
			must(s.PutRun(p))
			must(s.PutRun(c))
			must(s.TryAcquireRunLease(p.ID, "p", p.Generation, time.Minute))
			p, _ = s.RunState(p.ID)
			c, _ = s.RunState(c.ID)
			p.Nodes["branch"].Status = "pending"
			p.Nodes["branch"].ChildRunID = c.ID
			c.Status, c.Nodes["task"].Status = "running", "pending"
			err = s.PutRecoveredRun(p, []domain.Run{c})
			if k != "valid" && k != "resumeWorkflowDiffers" && k != "resumeChildStatusRewritten" {
				if err == nil {
					t.Fatal("accepted invalid recovery")
				}
				return
			}
			must(err)
			p, _ = s.RunState(p.ID)
			c, _ = s.RunState(c.ID)
			p.Nodes["branch"].Status = "running"
			p.Nodes["branch"].Attempt++
			if k == "resumeWorkflowDiffers" {
				p.WorkflowSnapshot.Nodes[0].SOPWorkflowID = "other"
			}
			must(s.PutRun(p))
			must(s.TryAcquireRunLease(c.ID, "waiter", c.Generation, time.Minute))
			c, _ = s.RunState(c.ID)
			p, _ = s.RunState(p.ID)
			c.Status = "running"
			if k == "resumeChildStatusRewritten" {
				c.Status = "succeeded"
			}
			err = s.ResumeParkedChild(c, p, p.Nodes["branch"].Attempt)
			if k == "valid" {
				must(err)
			} else if err == nil {
				t.Fatal("accepted invalid resume")
			}
		})
	}
}
