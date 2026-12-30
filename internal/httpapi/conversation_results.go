package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/engine"
)

// This is a read-only presentation derived from the authorized run snapshot.
// Never persist chat messages or infer origin from titles, text or issue IDs.
func conversationResults(run domain.Run) []domain.ConversationResult {
	if run.SourceTarget == nil || run.SourceTarget.Status != "available" || run.SourceTarget.Kind != "conversation" || domain.ValidateWorkflowConversationResults(run.WorkflowSnapshot) != nil {
		return nil
	}
	var results []domain.ConversationResult
	for _, node := range run.WorkflowSnapshot.Nodes {
		cfg, state := node.ConversationResult, run.Nodes[node.ID]
		if cfg == nil || state == nil || state.Status != "succeeded" || state.Attempt < 1 {
			continue
		}
		if cfg.When == "run_succeeded" && run.Status != "succeeded" {
			continue
		}
		candidates := run.Artifacts
		if node.Type == "approval" {
			candidates = engine.ApprovedReviewFiles(run, node.ID)
		}
		files := []domain.Artifact{}
		valid := true
		for _, ref := range domain.ConversationResultRefs(node) {
			producer := run.Nodes[ref.NodeID]
			var output *domain.ArtifactContract
			for _, n := range run.WorkflowSnapshot.Nodes {
				if n.ID == ref.NodeID {
					for _, a := range n.ArtifactOutputs {
						if a.Name == ref.Name {
							output = &a
						}
					}
				}
			}
			matches := []domain.Artifact{}
			for _, file := range candidates {
				if producer != nil && file.NodeID == ref.NodeID && file.Name == ref.Name && file.Attempt == producer.Attempt {
					matches = append(matches, file)
				}
			}
			if output != nil && !output.Required && len(matches) == 0 {
				continue
			}
			if output == nil || producer == nil || producer.Status != "succeeded" || len(matches) != 1 {
				valid = false
				break
			}
			file := matches[0]
			identities := 0
			for _, candidate := range run.Artifacts {
				if candidate.ID == file.ID {
					identities++
				}
			}
			if identities != 1 {
				valid = false
				break
			}
			if file.ID == "" || file.RunID != run.ID || file.Stale || file.Path != output.Path || file.MediaType != output.MediaType || file.Size <= 0 || len(file.SHA256) != 64 {
				valid = false
				break
			}
			file.Content = ""
			files = append(files, file)
		}
		if valid && len(files) > 0 {
			results = append(results, domain.ConversationResult{NodeID: node.ID, When: cfg.When, Artifacts: files})
		}
	}
	return results
}
