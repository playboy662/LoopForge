package domain

import (
	"fmt"
	"path"
	"strings"
)

const RunnerVersionPrototype = "0.13.16"

func (r Runner) SupportsPrototype() bool {
	return versionAtLeast(r.RunnerVersion, RunnerVersionPrototype)
}

// PrototypeBinding is frozen by the engine for a single invocation. It contains
// no browser endpoint or credential; the executing host grants those locally.
type PrototypeBinding struct {
	ProjectID    string `json:"projectId"`
	RunID        string `json:"runId"`
	NodeID       string `json:"nodeId"`
	InvocationID string `json:"invocationId"`
	AgentID      string `json:"agentId"`
	Path         string `json:"path"`
}

func ValidatePrototypePath(value string) error {
	ext := strings.ToLower(path.Ext(value))
	if !SafeWorkspaceRelPath(value) || strings.ContainsAny(value, ":\x00\r\n*?[") || (ext != ".html" && ext != ".htm") {
		return fmt.Errorf("离线原型必须引用工作区内的 HTML 产物")
	}
	return nil
}

// PrototypeOutput resolves the effective (role plus node) artifact contracts.
// A prompt, node name, or catalog origin never grants the capability.
func PrototypeOutput(node WorkflowNode) (ArtifactContract, error) {
	var found []ArtifactContract
	for _, output := range node.ArtifactOutputs {
		if output.Name == node.PrototypeArtifact {
			found = append(found, output)
		}
	}
	if node.Type != "agent" || node.PrototypeArtifact == "" || len(found) != 1 {
		return ArtifactContract{}, fmt.Errorf("步骤「%s」的离线原型必须选择唯一的已声明 HTML 产物", node.Name)
	}
	if err := ValidatePrototypePath(found[0].Path); err != nil {
		return ArtifactContract{}, err
	}
	if found[0].MediaType != "text/html" {
		return ArtifactContract{}, fmt.Errorf("离线原型产物的类型必须是 text/html")
	}
	return found[0], nil
}

func ValidateWorkflowPrototype(wf WorkflowDefinition) error {
	for _, node := range wf.Nodes {
		if node.PrototypeArtifact == "" {
			continue
		}
		if node.Type != "agent" || !wf.BrowserVerification || strings.TrimSpace(node.PrototypeArtifact) != node.PrototypeArtifact {
			return fmt.Errorf("离线原型仅适用于已启用浏览器验证的 Agent 节点")
		}
		// Role outputs are resolved by the engine. Validate locally declared
		// outputs now; unresolved role references still fail before execution.
		for _, output := range node.ArtifactOutputs {
			if output.Name == node.PrototypeArtifact {
				if _, err := PrototypeOutput(node); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}
