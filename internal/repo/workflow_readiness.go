package repo

import (
	"agentflow/internal/domain"
	"fmt"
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
