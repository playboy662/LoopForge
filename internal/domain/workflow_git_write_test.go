package domain

import "testing"

func TestConfiguredGitWriteValidation(t *testing.T) {
	ref := WorkflowArtifactRef{NodeID: "approved-targets", Name: "manifest"}
	w := WorkflowDefinition{Nodes: []WorkflowNode{{ID: "gate", Type: "approval", ReviewDocuments: []WorkflowArtifactRef{ref}}, {ID: "push-anything", Type: "script", GitWrite: &WorkflowGitWrite{Target: "base", Scope: ref}}}, Edges: []WorkflowEdge{{Source: "gate", Target: "push-anything"}}}
	if err := ValidateWorkflowGitWrite(w); err != nil {
		t.Fatal(err)
	}
	w.Edges = nil
	if ValidateWorkflowGitWrite(w) == nil {
		t.Fatal("unrelated approval accepted")
	}
	w.Inputs = []WorkflowInput{{Name: "review", ApprovalNodeID: "gate", Artifacts: []WorkflowInputArtifact{{As: "scope"}}}}
	w.Nodes[1].GitWrite.Scope = WorkflowArtifactRef{NodeID: WorkflowInputNode("review"), Name: "scope"}
	if err := ValidateWorkflowGitWrite(w); err != nil {
		t.Fatal(err)
	}
	w.Inputs[0].ApprovalNodeID = ""
	if ValidateWorkflowGitWrite(w) == nil {
		t.Fatal("unreviewed input accepted")
	}
	w.Inputs[0].ApprovalNodeID = "gate"
	w.Nodes[1].GitWrite.CredentialPolicy = "arbitrary-policy"
	if ValidateWorkflowGitWrite(w) == nil {
		t.Fatal("unknown authentication policy accepted")
	}
}
