package repo

import (
	"testing"

	"agentflow/internal/domain"
)

func TestBaselineAlignSystemWriteDoesNotOpenOrdinaryBindings(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.PutAgent(BaselineAlignResolverAgent()); err != nil {
		t.Fatal(err)
	}
	wf := baselineAlignWorkflow()
	if err := s.PutWorkflow(wf); err == nil {
		t.Fatal("client-selected system ID bypassed private binding validation")
	}
	if _, ok := s.Workflow(wf.ID); ok {
		t.Fatal("rejected ordinary write persisted")
	}
	if err := s.PutBaselineAlignWorkflow(); err != nil {
		t.Fatal(err)
	}
	stored, ok := s.Workflow(domain.BaselineAlignWorkflowID)
	if !ok || stored.Nodes[0].AgentID != domain.BaselineAlignAgentID || stored.Nodes[1].Script != baselineAlignVerifyScript {
		t.Fatal("system definition lost its hard gate")
	}
	if err := s.PutBaselineAlignWorkflow(); err != nil {
		t.Fatal(err)
	}
	again, _ := s.Workflow(stored.ID)
	if again.Revision != stored.Revision {
		t.Fatal("identical system installation created a revision")
	}
	wf.ID = "ordinary-system-imitation"
	if err := s.PutWorkflow(wf); err == nil {
		t.Fatal("ordinary graph inherited system binding privileges")
	}
	if _, ok := s.Workflow(wf.ID); ok {
		t.Fatal("rejected imitation persisted")
	}
}
