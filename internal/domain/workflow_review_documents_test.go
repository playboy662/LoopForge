package domain

import (
	"encoding/json"
	"testing"
)

func TestWorkflowReviewDocuments(t *testing.T) {
	w := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "writer", Type: "agent", ArtifactOutputs: []ArtifactContract{{Name: "design", Path: "draft/技术方案.md", MediaType: "text/markdown", Required: true}}},
		{ID: "review", Type: "approval", ReviewSource: "writer", ReviewDocuments: []WorkflowArtifactRef{{NodeID: "writer", Name: "design"}}},
	}, Edges: []WorkflowEdge{{Source: "writer", Target: "review"}}}
	if err := ValidateWorkflowReviewDocuments(w); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"path", "undeclared", "duplicate", "parallel", "scope", "type", "media", "alias"} {
		t.Run(kind, func(t *testing.T) {
			var bad WorkflowDefinition
			raw, _ := json.Marshal(w)
			_ = json.Unmarshal(raw, &bad)
			switch kind {
			case "path":
				bad.Nodes[0].ArtifactOutputs[0].Path = "../secret.md"
			case "undeclared":
				bad.Nodes[1].ReviewDocuments[0].Name = "secret"
			case "duplicate":
				bad.Nodes[1].ReviewDocuments = append(bad.Nodes[1].ReviewDocuments, bad.Nodes[1].ReviewDocuments[0])
			case "parallel":
				bad.Edges = nil
			case "scope":
				bad.Nodes[0].ExecutionScope = "repositories"
			case "type":
				bad.Nodes[1].Type = "script"
			case "media":
				bad.Nodes[0].ArtifactOutputs[0].MediaType = "text/html"
			case "alias":
				bad.Nodes[0].ArtifactOutputs = append(bad.Nodes[0].ArtifactOutputs, ArtifactContract{Name: "alias", Path: "draft/技术方案.md"})
			}
			if ValidateWorkflowReviewDocuments(bad) == nil {
				t.Fatal("unsafe display selection accepted")
			}
		})
	}
	// Older templates need neither declarations nor the new optional field.
	w.Nodes[1].ReviewDocuments = nil
	w.Edges = nil
	if err := ValidateWorkflowReviewDocuments(w); err != nil {
		t.Fatal(err)
	}
}
