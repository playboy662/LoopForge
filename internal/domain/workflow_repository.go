package domain

import "fmt"

// WorkspaceExecution is a complete alternate payload, not a patch applied to
// script text. Resource bindings, approvals and routing stay on the node.
type WorkspaceExecution struct {
	ScriptLanguage  string             `json:"scriptLanguage,omitempty"`
	Script          string             `json:"script,omitempty"`
	NodePrompt      string             `json:"nodePrompt,omitempty"`
	ArtifactOutputs []ArtifactContract `json:"artifactOutputs,omitempty"`
}

func ValidateWorkflowRepository(w WorkflowDefinition) error {
	if err := ValidateWorkflowPrototype(w); err != nil {
		return err
	}
	switch w.RepositoryPolicy {
	case "", "required", "optional", "none":
	default:
		return fmt.Errorf("不支持的流程仓库策略 %q", w.RepositoryPolicy)
	}
	for _, n := range w.Nodes {
		if n.WorkspaceExecution == nil {
			continue
		}
		if w.RepositoryPolicy != "optional" && w.RepositoryPolicy != "none" {
			return fmt.Errorf("步骤 %s 的无仓执行配置需要可选或无仓策略", n.ID)
		}
		if n.Type != "script" && n.Type != "agent" {
			return fmt.Errorf("步骤 %s 不支持无仓执行配置", n.ID)
		}
		if n.Type == "script" && n.WorkspaceExecution.ScriptLanguage != "python" && n.WorkspaceExecution.ScriptLanguage != "shell" {
			return fmt.Errorf("步骤 %s 的无仓脚本语言无效", n.ID)
		}
		seen := map[string]bool{}
		for _, a := range n.WorkspaceExecution.ArtifactOutputs {
			if a.Name == "" || !SafeWorkspaceRelPath(a.Path) || seen[a.Name] {
				return fmt.Errorf("步骤 %s 的无仓产物契约无效", n.ID)
			}
			seen[a.Name] = true
		}
	}
	// Apply the same output/prototype checks to both executable variants.
	return ValidateWorkflowPrototype(WorkspaceWorkflow(w))
}

func WorkspaceWorkflow(w WorkflowDefinition) WorkflowDefinition {
	w.Nodes = append([]WorkflowNode(nil), w.Nodes...)
	for i := range w.Nodes {
		n := &w.Nodes[i]
		if c := n.WorkspaceExecution; c != nil {
			n.ScriptLanguage, n.Script, n.NodePrompt = c.ScriptLanguage, c.Script, c.NodePrompt
			n.ArtifactOutputs = append([]ArtifactContract(nil), c.ArtifactOutputs...)
			// This payload runs without repository bindings. A Git write on the
			// normal payload must not leak into its explicit workspace variant.
			n.GitWrite = nil
		}
	}
	return w
}
