package domain

import (
	"fmt"
	"strings"
)

// WorkflowInput selects immutable outputs of another successful workflow for
// the same saved requirement. MatchInputs names earlier input groups whose
// frozen source selection must also be present on the producer (for example,
// the exact build that a test workflow verified).
type WorkflowInput struct {
	Name           string                  `json:"name"`
	WorkflowID     string                  `json:"workflowId"`
	ApprovalNodeID string                  `json:"approvalNodeId,omitempty"`
	Artifacts      []WorkflowInputArtifact `json:"artifacts"`
	MatchInputs    []string                `json:"matchInputs,omitempty"`
}

type WorkflowInputArtifact struct {
	WorkflowArtifactRef
	As string `json:"as"`
}

// WorkflowInputBinding is server-owned execution context, never accepted from
// a public start request. Files are copied into the consumer's own archive so
// retries do not depend on the source workspace or its continued existence.
type WorkflowInputBinding struct {
	Name         string              `json:"name"`
	RunID        string              `json:"runId"`
	WorkflowID   string              `json:"workflowId"`
	ReviewDigest string              `json:"reviewDigest,omitempty"`
	Revision     int                 `json:"revision"`
	Files        []WorkflowInputFile `json:"files"`
}

type WorkflowInputFile struct {
	SourceID  string `json:"sourceId"`
	TargetID  string `json:"targetId"`
	NodeID    string `json:"nodeId"`
	Name      string `json:"name"`
	As        string `json:"as"`
	Path      string `json:"path"`
	MediaType string `json:"mediaType"`
	SHA256    string `json:"sha256"`
	Attempt   int    `json:"attempt"`
	Size      int64  `json:"size"`
}

func WorkflowInputNode(name string) string { return "workflow-input-" + name }

func ValidateWorkflowInputs(w WorkflowDefinition) error {
	if len(w.Inputs) > 32 {
		return fmt.Errorf("流程输入组最多32个")
	}
	seen, nodes, count := map[string]bool{}, map[string]bool{}, 0
	for _, node := range w.Nodes {
		nodes[node.ID] = true
	}
	for _, input := range w.Inputs {
		if ValidateResourceID(input.Name) != nil || len(input.Name) > 40 || strings.TrimSpace(input.Name) != input.Name || seen[input.Name] || nodes[WorkflowInputNode(input.Name)] {
			return fmt.Errorf("流程输入组名称无效、重复或与节点冲突：%q", input.Name)
		}
		if ValidateResourceID(input.WorkflowID) != nil || input.WorkflowID == w.ID {
			return fmt.Errorf("流程输入必须引用另一条有效流程")
		}
		if input.ApprovalNodeID != "" && ValidateResourceID(input.ApprovalNodeID) != nil {
			return fmt.Errorf("输入审批节点无效")
		}
		for _, match := range input.MatchInputs {
			if !seen[match] {
				return fmt.Errorf("输入来源约束只能引用前面的输入组：%q", match)
			}
		}
		seen[input.Name] = true
		if len(input.Artifacts) == 0 {
			return fmt.Errorf("输入组 %q 必须选择原件", input.Name)
		}
		aliases, refs := map[string]bool{}, map[WorkflowArtifactRef]bool{}
		for _, file := range input.Artifacts {
			if ValidateResourceID(file.NodeID) != nil || file.Name == "" || ValidateResourceID(file.As) != nil || len(file.As) > 128 || aliases[file.As] || refs[file.WorkflowArtifactRef] {
				return fmt.Errorf("输入组 %q 原件名称、别名或引用无效", input.Name)
			}
			aliases[file.As], refs[file.WorkflowArtifactRef] = true, true
			count++
		}
	}
	if count > 256 {
		return fmt.Errorf("流程输入原件最多256个")
	}
	return nil
}
