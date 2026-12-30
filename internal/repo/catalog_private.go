package repo

import (
	"encoding/json"
	"fmt"
	"strings"

	"agentflow/internal/domain"
)

func bindingProject(value any) string {
	switch v := value.(type) {
	case domain.Project:
		return v.ID
	case domain.AgentDefinition:
		if !v.Shared {
			return v.ProjectID
		}
	case domain.WorkflowDefinition:
		if !v.Generic && !v.Shared {
			return v.ProjectID
		}
	case domain.RuleDefinition:
		if !v.Shared {
			return v.ProjectID
		}
	case domain.Issue:
		return v.ProjectID
	case domain.Repository:
		return v.ProjectID
	case domain.ScheduleJob:
		return v.ProjectID
	case domain.AssistantTask:
		return v.ProjectID
	case domain.AssistantSession:
		return v.ProjectID
	}
	return ""
}

// ValidateProjectPrivateAsset is also used at admission, so an unchanged old
// default or a nested dependency cannot bypass a new-use restriction. Runs and
// revisions are never inspected or rewritten here.
func (r *CatalogRepo) ValidateProjectPrivateAsset(kind, id, projectID string) error {
	return r.validatePrivateAsset(kind, id, projectID, map[string]bool{})
}

// ValidateSharedCatalogAsset checks a new dependency of a shared original.
// Editing a blueprint is not admission to execute it in a project. Its new
// dependency closure must nevertheless exist, be shared and remain enabled.
func (r *CatalogRepo) ValidateSharedCatalogAsset(kind, id string) error {
	return r.validateSharedCatalogAsset(kind, id, map[string]bool{})
}

func (r *CatalogRepo) validateSharedCatalogAsset(kind, id string, seen map[string]bool) error {
	if kind == "mcp-servers" {
		return nil // MCP installations retain their separate authorization policy.
	}
	key := kind + "/" + id
	if seen[key] {
		return nil
	}
	seen[key] = true
	var value any
	var shared, disabled, found bool
	switch kind {
	case "workflows":
		v, ok := r.Workflow(id)
		value, found, shared, disabled = v, ok, v.Shared && !v.Generic, v.Disabled || v.Status == "archived"
	case "agents":
		if domain.IsPreviewBuildAgent(id) {
			return nil
		}
		v, ok := r.Agent(id)
		value, found, shared, disabled = v, ok, v.Shared, v.Disabled
	case "rules":
		v, ok := r.Rule(id)
		found, shared, disabled = ok, v.Shared, v.Disabled
	case "skills":
		v, ok := r.Skill(id)
		found, shared, disabled = ok, v.Shared, v.Disabled
	case "sandboxes":
		v, ok := r.Sandbox(id)
		found, shared, disabled = ok, v.Shared, v.Disabled
	default:
		return fmt.Errorf("不支持的共享依赖类型 %q", kind)
	}
	if !found || !shared {
		return fmt.Errorf("共享原件的新依赖 %s %q 必须是已存在的共享原件", kind, id)
	}
	if disabled {
		return fmt.Errorf("共享依赖 %s %q 已禁用或归档，请先启用", kind, id)
	}
	for ref := range catalogBindings(value) {
		if err := r.validateSharedCatalogAsset(ref.kind, ref.id, seen); err != nil {
			return err
		}
	}
	return nil
}

func (r *CatalogRepo) ValidatePrivateWorkflowDefinition(w domain.WorkflowDefinition, projectID string) error {
	if !domain.CatalogPrivate(w.ProjectID, w.Generic || w.Shared, projectID) {
		return fmt.Errorf("请先复制LOOP到本项目，只有本项目私有副本可启动新运行")
	}
	if !w.AutoSelectSandbox && strings.TrimSpace(w.SandboxProfileID) == "" {
		return fmt.Errorf("请先复制或新建本项目私有沙箱，再明确选择或开启自动选择")
	}
	seen := map[string]bool{"workflows/" + w.ID: true}
	for ref := range catalogBindings(w) {
		if err := r.validatePrivateAsset(ref.kind, ref.id, projectID, seen); err != nil {
			return err
		}
	}
	return r.validatePrivateGlobalRules(w.ID, projectID)
}

func (r *CatalogRepo) validatePrivateGlobalRules(workflowID, projectID string) error {
	for _, rule := range r.Rules() {
		if rule.Disabled || !rule.Global {
			continue
		}
		for _, id := range rule.WorkflowIDs {
			if id == workflowID && (rule.Shared || rule.ProjectID == projectID) && !domain.CatalogPrivate(rule.ProjectID, rule.Shared, projectID) {
				return fmt.Errorf("全局规则 %q 请先复制到本项目并重新绑定", rule.ID)
			}
		}
	}
	return nil
}

func (r *CatalogRepo) validatePrivateAsset(kind, id, projectID string, seen map[string]bool) error {
	if kind == "mcp-servers" {
		return nil
	} // MCP installs have their own identity policy.
	key := kind + "/" + id
	if seen[key] {
		return nil
	}
	seen[key] = true
	var value any
	var owner string
	var shared, found bool
	var disabled bool
	switch kind {
	case "workflows":
		v, ok := r.Workflow(id)
		found = ok
		owner, shared, value = v.ProjectID, v.Shared || v.Generic, v
		disabled = v.Disabled || v.Status == "archived"
		if found && !v.AutoSelectSandbox && strings.TrimSpace(v.SandboxProfileID) == "" {
			return fmt.Errorf("子LOOP %q 未选择本项目私有沙箱", id)
		}
	case "agents":
		if domain.IsPreviewBuildAgent(id) {
			return nil
		} // Engine-owned build step.
		v, ok := r.Agent(id)
		found = ok
		owner, shared, value = v.ProjectID, v.Shared, v
		disabled = v.Disabled
	case "rules":
		v, ok := r.Rule(id)
		found = ok
		owner, shared = v.ProjectID, v.Shared
		disabled = v.Disabled
	case "skills":
		v, ok := r.Skill(id)
		found = ok
		owner, shared = v.ProjectID, v.Shared
		disabled = v.Disabled
	case "sandboxes":
		v, ok := r.Sandbox(id)
		found = ok
		owner, shared = v.ProjectID, v.Shared
		disabled = v.Disabled
	default:
		return nil
	}
	if !found || !domain.CatalogPrivate(owner, shared, projectID) {
		return fmt.Errorf("%s %q 请先复制到本项目，只有本项目私有副本可用于新配置或执行", kind, id)
	}
	if disabled {
		return fmt.Errorf("%s %q 已禁用或归档，请先启用本项目副本", kind, id)
	}
	if kind == "workflows" {
		if err := r.validatePrivateGlobalRules(id, projectID); err != nil {
			return err
		}
	}
	for ref := range catalogBindings(value) {
		if err := r.validatePrivateAsset(ref.kind, ref.id, projectID, seen); err != nil {
			return err
		}
	}
	return nil
}

func privateBindingState(raw []byte, project string) error {
	var state struct {
		ProjectID       string
		Shared, Generic bool
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	if !domain.CatalogPrivate(strings.TrimSpace(state.ProjectID), state.Shared || state.Generic, project) {
		return fmt.Errorf("请先复制到本项目，只有本项目私有副本可用于新绑定")
	}
	return nil
}
