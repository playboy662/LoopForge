package repo

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

func (r *CatalogRepo) loadGenericTemplate(id string) (GenericTemplate, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return GenericTemplate{}, false
	}
	var row genericTemplateRow
	if err := r.DB.Where("id = ?", id).Take(&row).Error; err != nil || len(row.Payload) == 0 {
		return GenericTemplate{}, false
	}
	template, err := decodeGenericTemplate(row.Payload)
	if err != nil {
		return GenericTemplate{}, false
	}
	return template, true
}

func decodeGenericTemplate(raw []byte) (GenericTemplate, error) {
	var template GenericTemplate
	if err := json.Unmarshal(raw, &template); err != nil {
		return GenericTemplate{}, err
	}
	if strings.TrimSpace(template.Workflow.ID) == "" {
		return GenericTemplate{}, errors.New("generic template missing workflow id")
	}
	template.Workflow.Generic = true
	template.Workflow.ProjectID = ""
	template.Workflow.Shared = false
	return template, nil
}

func (r *CatalogRepo) putGenericTemplate(template GenericTemplate) error {
	if err := domain.ValidateWorkflowRepository(template.Workflow); err != nil {
		return err
	}
	if err := domain.ValidateWorkflowReviewDocuments(template.Workflow); err != nil {
		return err
	}
	id := strings.TrimSpace(template.Workflow.ID)
	if id == "" {
		return errors.New("generic template workflow id is required")
	}
	template.Workflow.ID = id
	template.Workflow.Generic = true
	template.Workflow.ProjectID = ""
	template.Workflow.Shared = false
	if template.Workflow.Status == "published" {
		if err := domain.ValidateWorkflowDAG(template.Workflow); err != nil {
			return err
		}
	}
	if err := r.validateWorkflowNotifications(template.Workflow); err != nil {
		return err
	}
	now := time.Now().UTC()
	if template.Workflow.UpdatedAt.IsZero() {
		template.Workflow.UpdatedAt = now
	}
	name := strings.TrimSpace(template.Workflow.Name)
	if name == "" {
		name = id
	}
	return upsert(r.DB, "generic_templates", map[string]any{
		"id":         id,
		"name":       name,
		"payload":    mustJSON(template),
		"updated_at": timePtr(template.Workflow.UpdatedAt),
	})
}

// PutGenericTemplate replaces a stored generic template. Callers must already
// have checked platform-admin authorization.
func (r *CatalogRepo) PutGenericTemplate(template GenericTemplate) error {
	return r.putGenericTemplate(template)
}

// UpdateGenericWorkflow writes the workflow half of a stored template and
// leaves the bundled roles, rules and skills untouched.
func (r *CatalogRepo) UpdateGenericWorkflow(workflow domain.WorkflowDefinition) (domain.WorkflowDefinition, error) {
	if err := domain.ValidateWorkflowPreparation(workflow); err != nil {
		return domain.WorkflowDefinition{}, err
	}
	if err := domain.ValidateWorkflowKnowledge(workflow); err != nil {
		return domain.WorkflowDefinition{}, err
	}
	if err := domain.ValidateWorkflowMetricStages(workflow); err != nil {
		return domain.WorkflowDefinition{}, err
	}
	if err := domain.ValidateWorkflowApprovers(workflow); err != nil {
		return domain.WorkflowDefinition{}, err
	}
	return r.withLockedGenericWorkflow(workflow.ID, func(catalog *CatalogRepo) (domain.WorkflowDefinition, error) {
		return catalog.updateGenericWorkflow(workflow)
	})
}

func (r *CatalogRepo) updateGenericWorkflow(workflow domain.WorkflowDefinition) (domain.WorkflowDefinition, error) {
	template, ok := r.GenericTemplateByWorkflow(workflow.ID)
	if !ok {
		return domain.WorkflowDefinition{}, errors.New("generic template not found")
	}
	old := template.Workflow
	if IsDualRepo(old) {
		workflow.BuiltinOrigin = old.BuiltinOrigin
	}
	workflow.Disabled = old.Disabled
	if workflow.Revision != old.Revision {
		return domain.WorkflowDefinition{}, fmt.Errorf("workflow revision conflict: current revision is %d", old.Revision)
	}
	workflow.Revision = old.Revision + 1
	now := time.Now().UTC()
	workflow.Generic = true
	workflow.ProjectID = ""
	workflow.Shared = false
	if workflow.Version == 0 {
		workflow.Version = template.Workflow.Version
	}
	if workflow.Version == 0 {
		workflow.Version = 1
	}
	if workflow.Status == "" {
		workflow.Status = template.Workflow.Status
	}
	if workflow.CreatedAt.IsZero() {
		workflow.CreatedAt = template.Workflow.CreatedAt
	}
	if len(workflow.Requirements) == 0 {
		workflow.Requirements = template.Workflow.Requirements
	}
	if workflow.AutoSelectSandbox {
		workflow.SandboxProfileID = ""
	} else if strings.TrimSpace(workflow.SandboxProfileID) == "" {
		workflow.SandboxProfileID = template.Workflow.SandboxProfileID
	}
	if !workflow.AutoSelectSandbox && (old.AutoSelectSandbox || old.SandboxProfileID != workflow.SandboxProfileID) {
		if p, ok := r.Sandbox(workflow.SandboxProfileID); ok && p.Disabled {
			return domain.WorkflowDefinition{}, fmt.Errorf("沙箱 %q 已禁用，请先启用或更换沙箱", p.ID)
		}
	}
	if err := checkNewBindings(r.DB, workflow, old); err != nil {
		return domain.WorkflowDefinition{}, err
	}
	workflow.UpdatedAt = now
	if workflowContent(workflow) == workflowContent(old) {
		return old, nil
	}
	workflow.PublishedRevision = workflowPublishedRevision(old)
	template.Workflow = workflow
	if err := r.snapshotRevision("workflow", old.ID, old.Name, old.Version, old.Revision, old); err != nil {
		return domain.WorkflowDefinition{}, err
	}
	if err := r.putGenericTemplate(template); err != nil {
		return domain.WorkflowDefinition{}, err
	}
	return workflow, nil
}

// UpdateGenericAgent replaces one bundled role on a stored template. The
// workflow graph, rules and skills stay untouched, and nothing is written
// into the project agents table.
func (r *CatalogRepo) UpdateGenericAgent(workflowID string, agent domain.AgentDefinition) (domain.AgentDefinition, error) {
	var result domain.AgentDefinition
	_, err := r.withLockedGenericWorkflow(workflowID, func(c *CatalogRepo) (domain.WorkflowDefinition, error) {
		var err error
		result, err = c.updateGenericAgent(workflowID, agent)
		return domain.WorkflowDefinition{}, err
	})
	return result, err
}
func (r *CatalogRepo) updateGenericAgent(workflowID string, agent domain.AgentDefinition) (domain.AgentDefinition, error) {
	template, ok := r.GenericTemplateByWorkflow(workflowID)
	if !ok {
		return domain.AgentDefinition{}, errors.New("generic template not found")
	}
	id := strings.TrimSpace(agent.ID)
	if id == "" {
		return domain.AgentDefinition{}, errors.New("agent id is required")
	}
	index := -1
	for i, existing := range template.Agents {
		if existing.ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		return domain.AgentDefinition{}, fmt.Errorf("角色 %q 不属于该通用模板", id)
	}
	existing := template.Agents[index]
	if err := checkNewBindings(r.DB, agent, existing); err != nil {
		return domain.AgentDefinition{}, err
	}
	agent.Disabled = existing.Disabled
	agent.ID = id
	agent.ProjectID = ""
	agent.Shared = false
	if err := r.ValidateAgentAssetsEnabled(agent, existing, agent.ProjectID); err != nil {
		return domain.AgentDefinition{}, err
	}
	if agent.Version != 0 && agent.Version != existing.Version {
		return domain.AgentDefinition{}, fmt.Errorf("角色 %q 版本冲突：当前版本已是 %d，请刷新后重改", id, existing.Version)
	}
	agent.Version = existing.Version + 1
	if agent.UpdatedAt.IsZero() {
		agent.UpdatedAt = time.Now().UTC()
	}
	template.Agents[index] = agent
	if err := r.putGenericTemplate(template); err != nil {
		return domain.AgentDefinition{}, err
	}
	return agent, nil
}

// PublishGenericWorkflow publishes only when the stored template has changed.
func (r *CatalogRepo) PublishGenericWorkflow(id string) (domain.WorkflowDefinition, error) {
	return r.withLockedGenericWorkflow(id, func(catalog *CatalogRepo) (domain.WorkflowDefinition, error) {
		return catalog.publishGenericWorkflow(id)
	})
}

// SetGenericWorkflowDisabled toggles a generic template's enabled/disabled
// flag without altering its version, revision, or bundled roles.
func (r *CatalogRepo) SetGenericWorkflowDisabled(id string, disabled bool) (domain.WorkflowDefinition, error) {
	if w, ok := r.GenericWorkflowByID(id); ok && IsDualRepo(w) && !disabled {
		return domain.WorkflowDefinition{}, errors.New("请从00完整交付复制到本项目并绑定审批及资源")
	}
	return r.withLockedGenericWorkflow(id, func(catalog *CatalogRepo) (domain.WorkflowDefinition, error) {
		template, ok := catalog.GenericTemplateByWorkflow(id)
		if !ok {
			return domain.WorkflowDefinition{}, errors.New("generic template not found")
		}
		if template.Workflow.Disabled == disabled {
			return template.Workflow, nil
		}
		if disabled {
			if err := checkCatalogUnused(catalog.DB, "workflows", template.Workflow.ID); err != nil {
				return template.Workflow, err
			}
		}
		template.Workflow.Disabled = disabled
		template.Workflow.UpdatedAt = time.Now().UTC()
		if err := catalog.putGenericTemplate(template); err != nil {
			return domain.WorkflowDefinition{}, err
		}
		return template.Workflow, nil
	})
}

// The revision check, history snapshot and template write must see the same
// stored definition, including when an edit races with publication.
func (r *CatalogRepo) withLockedGenericWorkflow(id string, update func(*CatalogRepo) (domain.WorkflowDefinition, error)) (domain.WorkflowDefinition, error) {
	var saved domain.WorkflowDefinition
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var row struct{ ID string }
		err := r.locking(tx.Table("generic_templates")).Select("id").Where("id = ?", strings.TrimSpace(id)).Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errors.New("generic template not found")
		}
		if err != nil {
			return err
		}
		catalog := *r
		catalog.deps = &deps{DB: tx}
		saved, err = update(&catalog)
		return err
	})
	return saved, err
}

func (r *CatalogRepo) publishGenericWorkflow(id string) (domain.WorkflowDefinition, error) {
	template, ok := r.GenericTemplateByWorkflow(id)
	if !ok {
		return domain.WorkflowDefinition{}, errors.New("generic template not found")
	}
	if !workflowNeedsPublish(template.Workflow) {
		if err := domain.ValidateWorkflowDAG(template.Workflow); err != nil {
			return domain.WorkflowDefinition{}, err
		}
		return template.Workflow, nil
	}
	template.Workflow.Version = nextWorkflowVersion(template.Workflow)
	template.Workflow.Status = "published"
	template.Workflow.Revision++
	template.Workflow.PublishedRevision = template.Workflow.Revision
	template.Workflow.UpdatedAt = time.Now().UTC()
	if err := r.putGenericTemplate(template); err != nil {
		return domain.WorkflowDefinition{}, err
	}
	return template.Workflow, nil
}

// GenericTemplates returns every stored generic LOOP.
func (r *CatalogRepo) GenericTemplates() []GenericTemplate {
	var rows []genericTemplateRow
	if err := r.DB.Order("id ASC").Find(&rows).Error; err != nil {
		return nil
	}
	out := make([]GenericTemplate, 0, len(rows))
	for _, row := range rows {
		template, err := decodeGenericTemplate(row.Payload)
		if err != nil {
			continue
		}
		out = append(out, template)
	}
	return out
}

// GenericTemplateByWorkflow resolves a generic template by workflow id.
func (r *CatalogRepo) GenericTemplateByWorkflow(id string) (GenericTemplate, bool) {
	return r.loadGenericTemplate(id)
}

// GenericWorkflowByID resolves a generic workflow definition by id.
func (r *CatalogRepo) GenericWorkflowByID(id string) (domain.WorkflowDefinition, bool) {
	template, ok := r.GenericTemplateByWorkflow(id)
	if !ok {
		return domain.WorkflowDefinition{}, false
	}
	return template.Workflow, true
}

// GenericAgentByID resolves a template role by id across stored templates.
func (r *CatalogRepo) GenericAgentByID(id string) (domain.AgentDefinition, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return domain.AgentDefinition{}, false
	}
	for _, template := range r.GenericTemplates() {
		for _, agent := range template.Agents {
			if agent.ID == id {
				return agent, true
			}
		}
	}
	return domain.AgentDefinition{}, false
}

// AgentShadowsTemplateOutside reports whether a stored role only binds inside
// its own project because it reuses a template role id: workflows in any other
// project (including the generic template itself) run the built-in role.
func (r *CatalogRepo) AgentShadowsTemplateOutside(agent domain.AgentDefinition, workflowProjectID string) bool {
	if strings.TrimSpace(agent.ProjectID) == "" || agent.Shared || agent.ProjectID == workflowProjectID {
		return false
	}
	_, inTemplate := r.GenericAgentByID(agent.ID)
	return inTemplate
}

// WorkflowNamesUsingAgent lists the LOOPs whose nodes resolve to this stored
// role at run time.
func (r *CatalogRepo) WorkflowNamesUsingAgent(agent domain.AgentDefinition) []string {
	var names []string
	for _, workflow := range r.Workflows() {
		if r.AgentShadowsTemplateOutside(agent, workflow.ProjectID) {
			continue
		}
		for _, node := range workflow.Nodes {
			if strings.TrimSpace(node.AgentID) == agent.ID {
				names = append(names, workflow.Name)
				break
			}
		}
	}
	return names
}

// GenericRuleByID resolves a template rule by id across stored templates.
func (r *CatalogRepo) GenericRuleByID(id string) (domain.RuleDefinition, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return domain.RuleDefinition{}, false
	}
	for _, template := range r.GenericTemplates() {
		for _, rule := range template.Rules {
			if rule.ID == id {
				return rule, true
			}
		}
	}
	return domain.RuleDefinition{}, false
}

// GenericSkillByID resolves a template skill by id across stored templates.
func (r *CatalogRepo) GenericSkillByID(id string) (domain.SkillDefinition, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return domain.SkillDefinition{}, false
	}
	for _, template := range r.GenericTemplates() {
		for _, skill := range template.Skills {
			if skill.ID == id {
				return skill, true
			}
		}
	}
	return domain.SkillDefinition{}, false
}

// GenericWorkflows returns every generic workflow definition from the store.
func (r *CatalogRepo) GenericWorkflows() []domain.WorkflowDefinition {
	templates := r.GenericTemplates()
	out := make([]domain.WorkflowDefinition, 0, len(templates))
	for _, template := range templates {
		out = append(out, template.Workflow)
	}
	return out
}

// Only the QA stage can register defects. It must be a real, private project
// definition, never a generic definition impersonating the caller's project.
func DeliveryTestingID(projectID string) string {
	return fmt.Sprintf("delivery-qa-%.12x", sha256.Sum256([]byte(projectID)))
}

func IsProjectTestingStage(w domain.WorkflowDefinition) bool {
	return w.ProjectID != "" && w.ID == DeliveryTestingID(w.ProjectID) &&
		slices.Contains(w.Tags, "generic-source:"+DeliveryTestingTemplateID)
}

// With a missing or incomplete installation, never use a colliding project
// workflow as a fallback for an internal stage.
func (r *CatalogRepo) deliveryStage(projectID string) (domain.WorkflowDefinition, error) {
	main, ok := r.GenericWorkflowByID(GenericFullDeliveryWorkflowID)
	if !ok || main.Disabled || main.Status != "published" {
		return domain.WorkflowDefinition{}, errors.New("00 完整交付未安装、未发布或已禁用")
	}
	var qa domain.WorkflowDefinition
	seen := map[string]bool{}
	for _, n := range main.Nodes {
		if n.Type != "sop" {
			continue
		}
		w, ok := r.GenericWorkflowByID(n.SOPWorkflowID)
		if !ok || !IsDeliveryStage(n.SOPWorkflowID) || w.ID != n.SOPWorkflowID || w.Disabled || w.Status != "published" {
			return qa, fmt.Errorf("完整交付的内部阶段 %q 不可用，请检查模板安装及启用状态", n.SOPWorkflowID)
		}
		seen[w.ID] = true
		if w.ID == DeliveryTestingTemplateID {
			qa = w
		}
	}
	if len(seen) != 5 || projectID == "" {
		return qa, errors.New("完整交付需要目标项目和完整的 01–05 模板")
	}
	return r.installTestingStage(projectID, qa)
}

func (r *CatalogRepo) installTestingStage(projectID string, qa domain.WorkflowDefinition) (domain.WorkflowDefinition, error) {
	id := DeliveryTestingID(projectID)
	if existing, ok := r.Workflow(id); ok {
		if !IsProjectTestingStage(existing) || existing.ProjectID != projectID || existing.Shared || existing.Generic || existing.Disabled || existing.Status != "published" {
			return qa, errors.New("项目测试阶段 ID 已占用或不可用，未覆盖已有流程")
		}
		return existing, nil
	}
	qa.ID, qa.ProjectID, qa.Generic, qa.Shared = id, projectID, false, false
	qa.SourceTemplateVersion = qa.Version
	qa.Tags = append(qa.Tags, "generic-source:"+DeliveryTestingTemplateID)
	qa.Revision, qa.PublishedRevision = 0, 0
	return qa, r.putWorkflow(qa, true)
}

// BindDeliveryProject installs the private dependency only on selection.
// Both writes roll back together, including on stale project edits.
func (r *CatalogRepo) BindDeliveryProject(project domain.Project, createOnly, full bool) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		catalog := *r
		catalog.deps = &deps{DB: tx}
		projects := *r.projects
		projects.deps = catalog.deps
		if err := projects.writeProject(project, createOnly); err != nil {
			return err
		}
		if !full {
			qa, ok := catalog.GenericWorkflowByID(DeliveryTestingTemplateID)
			if !ok || qa.Disabled || qa.Status != "published" {
				return errors.New("04 测试与缺陷未安装、未发布或已禁用")
			}
			_, err := catalog.installTestingStage(project.ID, qa)
			return err
		}
		_, err := catalog.deliveryStage(project.ID)
		return err
	})
}

// CopyDeliveryWorkflow shares the read-only stages but pins QA to this project.
func (r *CatalogRepo) CopyDeliveryWorkflow(w domain.WorkflowDefinition, sourceProjectID string) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		catalog := *r
		catalog.deps = &deps{DB: tx}
		qa, err := catalog.deliveryStage(w.ProjectID)
		if err != nil {
			return err
		}
		for i, n := range w.Nodes {
			if n.SOPWorkflowID == DeliveryTestingTemplateID || (sourceProjectID != "" && n.SOPWorkflowID == DeliveryTestingID(sourceProjectID)) {
				w.Nodes[i].SOPWorkflowID = qa.ID
			}
		}
		return catalog.putWorkflow(w, false)
	})
}
