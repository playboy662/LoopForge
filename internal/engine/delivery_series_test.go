package engine

import (
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestDeliverySeriesPrompts(t *testing.T) {
	for _, tc := range []struct {
		id, node string
		fields   []string
	}{
		{repo.DeliveryArchitectureID, "cases", []string{"series", "checks", "rowsPath", "countPath", "successPath", "idField", "bodyKey", "confirmText", "CANCEL", "DELETE", "inputs"}},
		{repo.DeliveryTestingID("demo"), "test", []string{"restart.query", "confirm", "confirmText", "cells", "actions", "series", "只读重查", "after"}},
	} {
		wf := domain.WorkflowDefinition{ID: tc.id, ProjectID: "demo", Tags: []string{"delivery-review-v1", "generic-source:" + repo.DeliveryTestingTemplateID}}
		n := domain.WorkflowNode{ID: tc.node, Type: "agent"}
		got := renderPromptSpec(wf, n, "test role", domain.Run{})
		for _, f := range tc.fields {
			if !strings.Contains(got, f) {
				t.Errorf("%s missing %s", tc.node, f)
			}
		}
		wf.Tags = nil
		if strings.Contains(renderPromptSpec(wf, n, "test role", domain.Run{}), "series") {
			t.Fatal("unexpected instructions outside managed flow")
		}
	}
}
