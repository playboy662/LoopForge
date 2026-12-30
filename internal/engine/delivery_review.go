package engine

import "agentflow/internal/domain"

func reviewNode(w domain.WorkflowDefinition, id string) domain.WorkflowNode {
	for _, n := range w.Nodes {
		if n.ID == id {
			return n
		}
	}
	return domain.WorkflowNode{}
}

func discardReviewDrafts(r *domain.Run, affected map[string]bool) error {
	for id, n := range r.Nodes {
		if n == nil || n.ReviewBatch == nil || !affected[id] {
			continue
		}
		// Only declared review receipts are reset; immutable originals stay archived.
		n.ReviewBatch = nil
	}
	return nil
}
