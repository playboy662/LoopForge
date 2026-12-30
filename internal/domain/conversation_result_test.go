package domain

import (
	"encoding/json"
	"testing"
)

func TestWorkflowConversationResultValidation(t *testing.T) {
	base := WorkflowDefinition{ID: "four-stage", Nodes: []WorkflowNode{
		{ID: "author", Type: "script", ArtifactOutputs: []ArtifactContract{{Name: "plan", Path: "deliverables/plan.md", MediaType: "text/markdown", Required: true}}},
		{ID: "check", Type: "script"},
		{ID: "accept", Type: "approval", ReviewSource: "check", ReviewDocuments: []WorkflowArtifactRef{{NodeID: "author", Name: "plan"}}},
	}, Edges: []WorkflowEdge{{Source: "author", Target: "check"}, {Source: "check", Target: "accept"}}}
	for _, tc := range []struct {
		name   string
		node   int
		config *ConversationResultConfig
		valid  bool
	}{
		{"off", 0, nil, true},
		{"step", 0, &ConversationResultConfig{When: "succeeded"}, true},
		{"whole", 0, &ConversationResultConfig{When: "run_succeeded"}, true},
		{"approval", 2, &ConversationResultConfig{When: "approved"}, true},
		{"final-approval", 2, &ConversationResultConfig{When: "run_succeeded"}, true},
		{"unknown-time", 0, &ConversationResultConfig{When: "later"}, false},
		{"not-approval", 0, &ConversationResultConfig{When: "approved"}, false},
		{"unbound-approval", 2, &ConversationResultConfig{When: "succeeded"}, false},
		{"foreign-node", 0, &ConversationResultConfig{When: "succeeded", Artifacts: []WorkflowArtifactRef{{NodeID: "elsewhere", Name: "plan"}}}, false},
		{"undeclared", 2, &ConversationResultConfig{When: "approved", Artifacts: []WorkflowArtifactRef{{NodeID: "author", Name: "secret"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(base)
			var wf WorkflowDefinition
			_ = json.Unmarshal(raw, &wf)
			wf.Nodes[tc.node].ConversationResult = tc.config
			if err := ValidateWorkflowReviewDocuments(wf); (err == nil) != tc.valid {
				t.Fatalf("validation=%v, want valid=%v", err, tc.valid)
			}
		})
	}
}
