package engine

import (
	"fmt"
	"testing"

	"agentflow/internal/domain"
)

func TestConfiguredRequiredExecutionCannotBePassed(t *testing.T) {
	for _, paused := range []bool{false, true} {
		for _, required := range []bool{false, true} {
			t.Run(fmt.Sprintf("paused=%t/required=%t", paused, required), func(t *testing.T) {
				e, s := cvEEngine(t)
				e.executeRuns = false
				w := domain.WorkflowDefinition{ID: "custom-required-execution", Nodes: []domain.WorkflowNode{{ID: "measure", Name: "测量", Type: "script", RequireExecution: required, ScriptLanguage: "python", Script: "raise SystemExit(1)"}}}
				r := domain.Run{ID: "failed-measure", WorkflowID: w.ID, WorkflowSnapshot: w, Status: "failed", Nodes: map[string]*domain.NodeRun{"measure": {NodeID: "measure", Status: "failed", Attempt: 1}}}
				if paused {
					r.Status, r.PauseRequested, r.Nodes["measure"].Status = "waiting", true, "waiting_approval"
				}
				if err := s.PutRun(r); err != nil {
					t.Fatal(err)
				}
				err := e.Pass(r.ID, "measure", "independently checked")
				if (err != nil) != required {
					t.Fatalf("required execution did not control pass: %v", err)
				}
				stored, _ := s.RunProgress(r.ID)
				if required && (stored.Nodes["measure"].Status != r.Nodes["measure"].Status || len(stored.Artifacts) != 0) {
					t.Fatal("rejected pass changed the source or forged a decision")
				}
			})
		}
	}
}
