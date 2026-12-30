package engine

import "agentflow/internal/domain"

func syntheticFlow(id string, ec domain.TelemetryContext, ids ...string) domain.Run {
	r := domain.Run{ID: "run-" + id, WorkflowID: id, Status: "succeeded", ExecutionContext: ec, Nodes: map[string]*domain.NodeRun{}}
	w := domain.WorkflowDefinition{ID: id, Status: "published", ProjectID: ec.ProjectID}
	for i, name := range ids {
		step := domain.WorkflowNode{ID: name, Type: "sop", SOPWorkflowID: name}
		w.Nodes = append(w.Nodes, step)
		r.Nodes[name] = &domain.NodeRun{NodeID: name, Attempt: 2, Status: "succeeded"}
		if i > 0 {
			w.Edges = append(w.Edges, domain.WorkflowEdge{Source: ids[i-1], Target: name, When: "success"})
		}
	}
	r.WorkflowSnapshot = w
	return r
}
