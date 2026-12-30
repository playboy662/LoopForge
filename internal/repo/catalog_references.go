package repo

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Only live configuration participates. Do not inspect runs, revisions,
// chat transcripts, task executions or old shared schedule versions.
type catalogRef struct{ kind, id, slot string }
type catalogRefs map[catalogRef]string

// Use the same binding identities for reverse checks and write-time checks.
// The slot distinguishes a second node from an unchanged legacy binding.
func catalogBindings(value any) catalogRefs {
	refs := catalogRefs{}
	add := func(kind, id, slot, source string) {
		if id = strings.TrimSpace(id); id != "" {
			refs[catalogRef{kind, id, slot}] = source
		}
	}
	chain := func(items []domain.IssueSOPBinding, slot, source string) {
		for _, b := range items {
			add("workflows", b.WorkflowID, slot+"/"+b.ID, source)
		}
	}
	scheduled := func(items []domain.AssistantReference, source string) {
		for _, ref := range items {
			switch strings.TrimSpace(ref.Type) {
			case "agent":
				add("agents", ref.ID, "", source)
			case "sop":
				add("workflows", ref.ID, "", source)
			case "skill":
				add("skills", ref.ID, "", source)
			}
		}
	}
	switch v := value.(type) {
	case domain.AgentDefinition:
		for _, id := range v.Rules {
			add("rules", id, "", "角色")
		}
		for _, id := range v.Skills {
			add("skills", id, "", "角色")
		}
		for _, id := range v.MCPServers {
			add("mcp-servers", id, "", "角色")
		}
	case domain.WorkflowDefinition:
		for _, input := range v.Inputs {
			add("workflows", input.WorkflowID, "input/"+input.Name, "流程原件输入")
		}
		if !v.AutoSelectSandbox {
			add("sandboxes", v.SandboxProfileID, "", "LOOP 固定沙箱配置")
		}
		for _, n := range v.Nodes {
			switch n.Type {
			case "agent":
				if !v.Generic {
					add("agents", n.AgentID, n.ID, "LOOP 角色节点")
				}
			case "sop":
				add("workflows", n.SOPWorkflowID, n.ID, "子 LOOP 节点")
			}
		}
	case domain.RuleDefinition:
		if v.Global {
			for _, id := range v.WorkflowIDs {
				add("workflows", id, "", "全局规则")
			}
		}
	case domain.Project:
		add("workflows", v.WorkflowID, "default", "项目默认流程")
		chain(v.SOPBindings, "legacy", "项目流程组合")
		for _, p := range v.SOPPlaybooks {
			chain(p.Bindings, "playbook/"+p.ID, "项目流程组合")
		}
		for _, m := range v.BusinessModules {
			add("workflows", m.WorkflowID, "module/"+m.Name, "项目业务模块")
		}
	case domain.Issue:
		if !v.WithoutSOP() {
			add("workflows", v.WorkflowID, "default", "需求")
			chain(v.SOPBindings, "issue", "需求流程组合")
		}
		if v.AssigneeType == "agent" {
			add("agents", v.AssigneeID, "", "需求负责人")
		}
	case domain.SpaceArtifact:
		if v.Kind == "sop" {
			add("workflows", v.WorkflowID, "", "需求空间的流程配置")
		}
	case domain.Repository:
		add("sandboxes", v.PreferredSandboxID, "", "仓库首选沙箱配置")
	case domain.ScheduleJob:
		add("workflows", v.WorkflowID, "trigger", "计划任务")
		scheduled(v.References, "计划任务")
	case domain.AssistantTask:
		scheduled(v.References, "助手定时任务")
	case domain.SharedScheduleVersion:
		scheduled(v.References, "共享任务发布")
	case domain.AssistantPreferences:
		for _, id := range v.Skills {
			add("skills", id, "", "助手偏好设置")
		}
	case domain.AssistantSession:
		if v.RunID == "" && !v.Archived && !v.Shared {
			add("sandboxes", v.SandboxProfileID, "", "对话工作区设置")
		}
	}
	return refs
}

func inUse(source string) error {
	// The caller may have no access to the referencing project or user.
	return apperr.New(apperr.Conflict, source+"仍在引用此项，不能禁用。请先在对应配置中更换或解除全部绑定。")
}

// Fail closed on read errors. Stream rows rather than keeping the entire
// catalog in memory. Project only the setting for large/private tables.
func checkRefRows[T any](q *gorm.DB, check func(T) error) error {
	rows, err := q.Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		var v T
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		if err := check(v); err != nil {
			return err
		}
	}
	return rows.Err()
}

func checkBindings[T any](q *gorm.DB, check func(any) error) error {
	return checkRefRows(q, func(v T) error { return check(v) })
}

// CheckDeleteReferences also covers legacy bindings on already disabled assets.
// Drafts only preview the result. Deletion repeats the check under the row lock.
func (r *CatalogRepo) CheckDeleteReferences(kind, id string) error {
	err := checkCatalogUnused(r.DB, kind, id)
	if _, ok := apperr.As(err); ok {
		return apperr.New(apperr.Conflict, "仍有配置引用此项，不能删除。请先更换或解除全部绑定。")
	}
	return err
}

func checkCatalogUnused(tx *gorm.DB, kind, id string) error {
	catalog := CatalogRepo{deps: &deps{DB: tx}}
	var server domain.MCPServerDefinition
	if kind == "mcp-servers" {
		var found bool
		server, found = catalog.MCPServer(id)
		if !found {
			return errors.New("MCP 读取失败")
		}
	}
	check := func(value any) error {
		for ref, source := range catalogBindings(value) {
			if ref.kind != kind {
				continue
			}
			if ref.id == id || (kind == "sandboxes" || catalog.isMySQL()) && strings.EqualFold(ref.id, id) {
				return inUse(source)
			}
			if role, ok := value.(domain.AgentDefinition); ok && server.Scope == "project" && role.ProjectID == server.ProjectID && projectMarketMCPMatches(server, ref.id) {
				return inUse(source)
			}
		}
		return nil
	}
	table := func(name string) *gorm.DB { return tx.Table(name).Select("payload") }
	switch kind {
	case "rules", "skills", "mcp-servers":
		if err := checkBindings[domain.AgentDefinition](table("agents"), check); err != nil {
			return err
		}
		if kind == "rules" {
			rule, ok := catalog.Rule(id)
			if !ok {
				return errors.New("规则读取失败")
			}
			if len(catalogBindings(rule)) > 0 {
				return inUse("全局规则的 LOOP 绑定")
			}
		}
	case "agents", "workflows", "sandboxes":
		if err := checkBindings[domain.WorkflowDefinition](table("workflows"), check); err != nil {
			return err
		}
	}
	if kind != "agents" {
		if err := checkRefRows(table("generic_templates"), func(t GenericTemplate) error {
			t.Workflow.Generic = true
			if err := check(t.Workflow); err != nil {
				return err
			}
			for _, a := range t.Agents {
				if err := check(a); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	switch kind {
	case "sandboxes":
		if err := checkBindings[domain.Repository](table("repositories"), check); err != nil {
			return err
		}
		q := tx.Table("assistant_sessions").Select("JSON_OBJECT('sandboxProfileId',JSON_EXTRACT(payload,'$.sandboxProfileId'))").
			Where("JSON_EXTRACT(payload,'$.sandboxProfileId') IS NOT NULL AND COALESCE(JSON_EXTRACT(payload,'$.archived'),0)=0 AND COALESCE(JSON_EXTRACT(payload,'$.shared'),0)=0 AND JSON_EXTRACT(payload,'$.runId') IS NULL")
		return checkBindings[domain.AssistantSession](q, check)
	case "workflows":
		if err := checkBindings[domain.Project](table("projects"), check); err != nil {
			return err
		}
		if err := checkBindings[domain.RuleDefinition](table("rules"), check); err != nil {
			return err
		}
		// An issue space keeps versioned copies of its LOOPs. Only independent
		// space configurations are blockers, not the issue's saved artifacts.
		q := tx.Table("space_artifacts AS a").Select("JSON_OBJECT('workflowId',JSON_EXTRACT(a.payload,'$.workflowId'))").
			Joins("LEFT JOIN requirement_spaces AS s ON s.id = a.space_id").
			Where("a.kind = ? AND COALESCE(s.issue_id, '') = ''", "sop")
		if err := checkRefRows(q, func(v domain.SpaceArtifact) error {
			if v.WorkflowID == id {
				return inUse("需求空间的流程配置")
			}
			return nil
		}); err != nil {
			return err
		}
	case "skills":
		q := tx.Table("assistant_preferences").Select("skills_json").Where("skills_json IS NOT NULL AND skills_json <> ''")
		if err := checkRefRows(q, func(ids []string) error { return check(domain.AssistantPreferences{Skills: ids}) }); err != nil {
			return err
		}
	}
	// Existing issue LOOP selections are retained after deletion. The issue
	// assignee is still a live role reference; new selections use checkNewBindings.
	if kind == "agents" {
		q := tx.Table("issues").Select("JSON_OBJECT('assigneeType',JSON_EXTRACT(payload,'$.assigneeType'),'assigneeId',JSON_EXTRACT(payload,'$.assigneeId'))")
		if err := checkBindings[domain.Issue](q, check); err != nil {
			return err
		}
	}
	switch kind {
	case "agents", "skills", "workflows":
		if err := checkBindings[domain.ScheduleJob](table("schedule_jobs"), check); err != nil {
			return err
		}
		if err := checkBindings[domain.AssistantTask](table("assistant_tasks"), check); err != nil {
			return err
		}
		latest, err := catalog.SharedScheduleTasks()
		if err != nil {
			return err
		}
		for _, v := range latest {
			if v.HasAsset(map[string]string{"agents": "agent", "skills": "skill", "workflows": "sop"}[kind], id) {
				return inUse("共享计划任务")
			}
		}
	}
	return nil
}

// A new binding holds the target lock until its own write commits. If the
// switch won the lock first, read its committed status instead of relying on
// the handler's earlier check. Retained legacy references remain editable.
func checkNewBindings(tx *gorm.DB, next, previous any) error {
	before := catalogBindings(previous)
	after := catalogBindings(next)
	sharedOriginal := false
	switch v := next.(type) {
	case domain.AgentDefinition:
		sharedOriginal = v.Shared
	case domain.WorkflowDefinition:
		sharedOriginal = v.Shared && !v.Generic
	case domain.RuleDefinition:
		sharedOriginal = v.Shared
	}
	if sharedOriginal {
		wasShared := false
		switch v := previous.(type) {
		case domain.AgentDefinition:
			wasShared = v.Shared
		case domain.WorkflowDefinition:
			wasShared = v.Shared && !v.Generic
		case domain.RuleDefinition:
			wasShared = v.Shared
		}
		if !wasShared {
			// Publishing changes visibility, so all dependencies are new to
			// the shared original even if the private definition kept them.
			before = nil
		}
	}
	keys := slices.Collect(maps.Keys(after))
	// Acquire dependency locks in a stable order even on different engines.
	slices.SortFunc(keys, func(a, b catalogRef) int { return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(a.id, b.id)) })
	for _, ref := range keys {
		source := after[ref]
		if _, kept := before[ref]; kept {
			continue
		}
		project := bindingProject(next)
		if artifact, ok := next.(domain.SpaceArtifact); ok {
			space, found := payloadOne[domain.RequirementSpace](tx, "requirement_spaces", artifact.SpaceID)
			if !found || space.ProjectID == "" {
				return fmt.Errorf("需求空间不存在或未绑定项目")
			}
			project = space.ProjectID
		}
		if project != "" && ref.kind != "mcp-servers" {
			catalog := CatalogRepo{deps: &deps{DB: tx}}
			if err := catalog.ValidateProjectPrivateAsset(ref.kind, ref.id, project); err != nil {
				return err
			}
		}
		table := ref.kind
		if table == "mcp-servers" {
			table = "mcp_servers"
		}
		var row payloadRow
		read := func(table string) error {
			return tx.Table(table).Select("payload").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", ref.id).Take(&row).Error
		}
		var err error
		if table == "workflows" {
			err = read("generic_templates")
			if err == nil {
				if sharedOriginal {
					return fmt.Errorf("共享原件的新绑定不能使用内置 LOOP %q", ref.id)
				}
				t, err := decodeGenericTemplate(row.Payload)
				if err != nil {
					return err
				}
				if IsDeliveryStage(ref.id) {
					// A stored composite must pin QA to the consuming project.
					if wf, nested := next.(domain.WorkflowDefinition); nested && (!IsFullDelivery(wf) || ref.id == DeliveryTestingTemplateID) {
						return fmt.Errorf("%s请独立派发该阶段，或使用 00 完整交付组合", source)
					}
					if t.Workflow.Status != "published" {
						return fmt.Errorf("%s引用的阶段未发布", source)
					}
				}
				if t.Workflow.Disabled {
					return fmt.Errorf("%s引用的 LOOP %q 已禁用，请先启用或更换", source, ref.id)
				}
				continue
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		err = read(table)
		if errors.Is(err, gorm.ErrRecordNotFound) && table == "mcp_servers" {
			if role, ok := next.(domain.AgentDefinition); ok && role.ProjectID != "" {
				catalog := CatalogRepo{deps: &deps{DB: tx}}
				if install, ok := catalog.ProjectMarketMCP(ref.id, role.ProjectID); ok {
					ref.id = install.ID
					err = read(table)
				}
			}
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Legacy imports may receive a conventional default without a local
			// definition. Explicit issue choices are also validated before save.
			_, issue := next.(domain.Issue)
			_, artifact := next.(domain.SpaceArtifact)
			implicitDefault := ref.slot == "default" && (ref.id == issueFixWorkflowID || ref.id == requirementWorkflowID)
			if table == "workflows" && (artifact || issue && !implicitDefault) {
				return fmt.Errorf("%s引用的 LOOP %q 不存在，请重新选择流程", source, ref.id)
			}
			continue
		}
		if err != nil {
			return err
		}
		if project != "" && ref.kind != "mcp-servers" {
			if err := privateBindingState(row.Payload, project); err != nil {
				return err
			}
		}
		if table == "workflows" && strings.HasPrefix(ref.id, "delivery-qa-") {
			var qa domain.WorkflowDefinition
			if err := json.Unmarshal(row.Payload, &qa); err != nil {
				return err
			}
			if IsProjectTestingStage(qa) {
				if wf, nested := next.(domain.WorkflowDefinition); !nested || !IsFullDelivery(wf) || wf.ProjectID != qa.ProjectID || wf.Shared {
					return fmt.Errorf("%s只能通过本项目 00 完整交付引用私有测试阶段", source)
				}
			}
		}
		var state struct {
			Disabled, Shared, Generic bool
			Status                    string
		}
		if err := json.Unmarshal(row.Payload, &state); err != nil {
			return err
		}
		if sharedOriginal && ref.kind != "mcp-servers" && !state.Shared {
			return fmt.Errorf("共享原件的新绑定必须使用共享资产，不能绑定项目私有资产 %q", ref.id)
		}
		if sharedOriginal && table == "workflows" && (state.Generic || state.Status == "archived") {
			return fmt.Errorf("共享原件的新绑定不能使用内置或已归档 LOOP %q", ref.id)
		}
		if state.Disabled {
			label := map[string]string{"agents": "角色", "skills": "技能", "workflows": "LOOP", "mcp-servers": "MCP", "rules": "规则", "sandboxes": "沙箱"}[ref.kind]
			return fmt.Errorf("%s引用的%s %q 已禁用，请先启用或更换", source, label, ref.id)
		}
	}
	return nil
}
