package repo

import (
	"agentflow/internal/domain"
	"fmt"
	"slices"
)

// ValidateConfiguredWorkflowReady enforces only declared binding constraints.
// It does not infer stages, node IDs, routing or the number of review gates.
func (r *CatalogRepo) ValidateConfiguredWorkflowReady(w domain.WorkflowDefinition) error {
	seen := map[string]bool{}
	var visit func(domain.WorkflowDefinition, bool, string) error
	visit = func(v domain.WorkflowDefinition, private bool, projectID string) error {
		private = private || v.RequirePrivateProjectDependencies
		key := fmt.Sprintf("%s:%t:%s", v.ID, private, projectID)
		if seen[key] {
			return nil
		}
		seen[key] = true
		if private && (v.Generic || v.Shared || v.ProjectID == "" || v.ProjectID != projectID) {
			return fmt.Errorf("流程 %s 的依赖必须来自本项目私有流程", v.Name)
		}
		if err := domain.ValidateWorkflowApprovers(v); err != nil {
			return err
		}
		if err := domain.ValidateWorkflowInputs(v); err != nil {
			return err
		}
		if err := domain.ValidateWorkflowGitWrite(v); err != nil {
			return err
		}
		for _, input := range v.Inputs {
			source, ok := r.Workflow(input.WorkflowID)
			if !ok || source.Disabled || source.Status != "published" || private && (source.Generic || source.Shared || source.ProjectID != projectID) {
				return fmt.Errorf("流程输入 %s 的来源未发布、禁用或不属于本项目", input.Name)
			}
			for _, name := range input.MatchInputs {
				found := false
				for _, prior := range source.Inputs {
					found = found || prior.Name == name
				}
				if !found {
					return fmt.Errorf("流程输入 %s 的来源未声明待匹配输入 %s", input.Name, name)
				}
			}
			for _, wanted := range input.Artifacts {
				found := false
				for _, node := range source.Nodes {
					if node.ID == wanted.NodeID {
						for _, output := range node.ArtifactOutputs {
							if output.Name == wanted.Name {
								found = true
							}
						}
						if node.WorkspaceExecution != nil {
							for _, output := range node.WorkspaceExecution.ArtifactOutputs {
								if output.Name == wanted.Name {
									found = true
								}
							}
						}
					}
				}
				if !found {
					return fmt.Errorf("流程输入 %s 未找到声明的来源原件", input.Name)
				}
			}
			if input.ApprovalNodeID != "" {
				found := false
				for _, node := range source.Nodes {
					if node.ID == input.ApprovalNodeID && node.Type == "approval" && len(node.ReviewDocuments) > 0 {
						found = true
						for _, wanted := range input.Artifacts {
							approved := false
							for _, document := range append(slices.Clone(node.ReviewDocuments), node.ReviewEvidence...) {
								if wanted.WorkflowArtifactRef == document {
									approved = true
								}
							}
							if !approved {
								return fmt.Errorf("流程输入 %s 的原件未包含在所选审批中", input.Name)
							}
						}
					}
				}
				if !found {
					return fmt.Errorf("流程输入 %s 必须选择来源的原件审批节点", input.Name)
				}
			}
		}
		for _, n := range v.Nodes {
			if n.RequireApprovers {
				if n.Type != "approval" || n.Approvers.Empty() {
					return fmt.Errorf("审批步骤 %s 尚未指定本项目审批人或角色", n.Name)
				}
				p, err := r.projects.projectWithMembersInTx(r.DB, v.ProjectID)
				if err != nil || p.ArchivedAt != nil {
					return fmt.Errorf("审批项目不存在或已归档")
				}
				for _, id := range n.Approvers.UserIDs {
					if !p.HasWritableMember(id) {
						return fmt.Errorf("审批人必须是本项目可写成员")
					}
				}
			}
			if n.Type == "sop" {
				child, ok := r.Workflow(n.SOPWorkflowID)
				if !ok {
					return fmt.Errorf("子流程 %s 不存在", n.SOPWorkflowID)
				}
				childProject := projectID
				if !private {
					childProject = child.ProjectID
				}
				if err := visit(child, private, childProject); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return visit(w, w.RequirePrivateProjectDependencies, w.ProjectID)
}
