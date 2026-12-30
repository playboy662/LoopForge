package domain

import "fmt"

type ConversationResultConfig struct {
	When string `json:"when"` // approved, succeeded or run_succeeded
	// Omission reuses ReviewDocuments for approved results, or this node's
	// declared outputs for succeeded results.
	Artifacts []WorkflowArtifactRef `json:"artifacts,omitempty"`
}

type ConversationResult struct {
	NodeID    string     `json:"nodeId"`
	When      string     `json:"when"`
	Artifacts []Artifact `json:"artifacts"`
}

func ConversationResultRefs(node WorkflowNode) []WorkflowArtifactRef {
	if node.ConversationResult == nil {
		return nil
	}
	if len(node.ConversationResult.Artifacts) > 0 {
		return node.ConversationResult.Artifacts
	}
	if node.Type == "approval" {
		return node.ReviewDocuments
	}
	refs := []WorkflowArtifactRef{}
	for _, output := range node.ArtifactOutputs {
		refs = append(refs, WorkflowArtifactRef{NodeID: node.ID, Name: output.Name})
	}
	return refs
}

func ValidateWorkflowConversationResults(w WorkflowDefinition) error {
	for _, node := range w.Nodes {
		c := node.ConversationResult
		if c == nil {
			continue
		}
		invalid := func() error {
			return fmt.Errorf("节点 %q 的会话结果必须选择有效时机和本轮声明原件；已审结果仅能选择送审文档", node.ID)
		}
		refs := ConversationResultRefs(node)
		if len(refs) == 0 || len(refs) > 32 {
			return invalid()
		}
		switch c.When {
		case "approved":
			if _, err := ReviewDocumentOutputs(w, node); err != nil || len(node.ReviewDocuments) == 0 {
				return invalid()
			}
		case "run_succeeded":
			if node.Type == "approval" {
				if _, err := ReviewDocumentOutputs(w, node); err != nil || len(node.ReviewDocuments) == 0 {
					return invalid()
				}
			}
		case "succeeded":
			// A completed approval without a bound receipt is not an approved result.
			if node.Type == "approval" {
				return invalid()
			}
		default:
			return invalid()
		}
		seen := map[WorkflowArtifactRef]bool{}
		for _, ref := range refs {
			if seen[ref] {
				return invalid()
			}
			seen[ref] = true
			if node.Type == "approval" {
				found := false
				for _, document := range node.ReviewDocuments {
					if document == ref {
						found = true
					}
				}
				if !found {
					return invalid()
				}
			} else if ref.NodeID != node.ID {
				return invalid()
			}
			matches := 0
			for _, producer := range w.Nodes {
				if producer.ID == ref.NodeID {
					for _, output := range producer.ArtifactOutputs {
						if output.Name == ref.Name && SafeWorkspaceRelPath(output.Path) {
							matches++
						}
					}
				}
			}
			if matches != 1 {
				return invalid()
			}
		}
	}
	return nil
}
