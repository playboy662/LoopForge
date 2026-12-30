package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestConversationResultsRequireCurrentDeclaredOriginal(t *testing.T) {
	base := domain.Run{ID: "run-four", Status: "running", SourceTarget: &domain.RunSourceTarget{Status: "available", Kind: "conversation", ID: "chat"},
		WorkflowSnapshot: domain.WorkflowDefinition{Nodes: []domain.WorkflowNode{{ID: "custom-doc", Type: "script", ConversationResult: &domain.ConversationResultConfig{When: "succeeded"}, ArtifactOutputs: []domain.ArtifactContract{{Name: "plan", Path: "plan.md", MediaType: "text/markdown", Required: true}}}}},
		Nodes:            map[string]*domain.NodeRun{"custom-doc": {Status: "succeeded", Attempt: 2}},
		Artifacts:        []domain.Artifact{{ID: "archive", RunID: "run-four", NodeID: "custom-doc", Name: "plan", Path: "plan.md", MediaType: "text/markdown", Attempt: 2, Size: 8, SHA256: strings.Repeat("a", 64), Content: "original"}}}
	for _, scenario := range []string{"current", "later-failure", "final-before-completion", "final-success", "old-attempt", "stale", "wrong-run", "wrong-path", "duplicate", "unavailable", "off"} {
		t.Run(scenario, func(t *testing.T) {
			raw, _ := json.Marshal(base)
			var r domain.Run
			_ = json.Unmarshal(raw, &r)
			valid := false
			switch scenario {
			case "current":
				valid = true
			case "later-failure":
				r.Status = "failed"
				valid = true
			case "final-before-completion":
				r.WorkflowSnapshot.Nodes[0].ConversationResult.When = "run_succeeded"
			case "final-success":
				r.WorkflowSnapshot.Nodes[0].ConversationResult.When = "run_succeeded"
				r.Status = "succeeded"
				valid = true
			case "old-attempt":
				r.Nodes["custom-doc"].Attempt++
			case "stale":
				r.Artifacts[0].Stale = true
			case "wrong-run":
				r.Artifacts[0].RunID = "other-run"
			case "wrong-path":
				r.Artifacts[0].Path = "other.md"
			case "duplicate":
				r.Artifacts = append(r.Artifacts, r.Artifacts[0])
			case "unavailable":
				r.SourceTarget.Status = "unavailable"
			case "off":
				r.WorkflowSnapshot.Nodes[0].ConversationResult = nil
			}
			results := conversationResults(r)
			if (len(results) == 1) != valid {
				t.Fatalf("results=%+v, expected valid=%v", results, valid)
			}
			if valid && results[0].Artifacts[0].Content != "" {
				t.Fatal("projection included copied original bytes")
			}
		})
	}
}
