package repo

import (
	"encoding/json"
	"fmt"
	"time"

	"agentflow/internal/domain"
)

// SaveGenericTemplateSandbox edits a disabled draft's owned recipe explicitly.
// It never installs a shared sandbox or changes provenance and execution state.
func (r *CatalogRepo) SaveGenericTemplateSandbox(id string, revision int, profile domain.SandboxProfile) (domain.WorkflowDefinition, error) {
	if err := domain.ValidateSandboxAssets(profile); err != nil {
		return domain.WorkflowDefinition{}, err
	}
	if profile.ProjectID != "" || profile.Shared || profile.Privileged || profile.CopyOrigin != nil || !profile.Disabled {
		return domain.WorkflowDefinition{}, fmt.Errorf("模板配方必须为未共享、非特权且禁用的自有配置")
	}
	return r.withLockedGenericWorkflow(id, func(c *CatalogRepo) (domain.WorkflowDefinition, error) {
		template, ok := c.GenericTemplateByWorkflow(id)
		if !ok || !template.Workflow.Disabled || template.Workflow.Status != "draft" {
			return domain.WorkflowDefinition{}, fmt.Errorf("仅禁用的通用草稿可编辑自有沙箱配方")
		}
		w := template.Workflow
		if w.Revision != revision {
			return domain.WorkflowDefinition{}, fmt.Errorf("workflow revision conflict: current revision is %d", w.Revision)
		}
		if w.AutoSelectSandbox || profile.ID == "" || profile.ID != w.SandboxProfileID {
			return domain.WorkflowDefinition{}, fmt.Errorf("模板配方必须对应草稿当前绑定的沙箱")
		}
		index := -1
		for i, current := range template.Sandboxes {
			if current.ID == profile.ID {
				index = i
				old, _ := json.Marshal(current)
				next, _ := json.Marshal(profile)
				if string(old) == string(next) {
					return w, nil
				}
				break
			}
		}
		if index >= 0 {
			template.Sandboxes[index] = profile
		} else {
			template.Sandboxes = append(template.Sandboxes, profile)
		}
		if err := c.snapshotRevision("workflow", w.ID, w.Name, w.Version, w.Revision, w); err != nil {
			return domain.WorkflowDefinition{}, err
		}
		template.Workflow.Revision++
		template.Workflow.UpdatedAt = time.Now().UTC()
		if err := c.putGenericTemplate(template); err != nil {
			return domain.WorkflowDefinition{}, err
		}
		return template.Workflow, nil
	})
}
