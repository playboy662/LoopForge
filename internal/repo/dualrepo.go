package repo

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

const DualRepoBundle = "8ba523eb86a11542a65976077e0e7dac850d15ea753af5ae5614b199e92af35c"
const DualRepoFull = "generic-dualrepo-full"

// This is an explicit administrator installation, never a startup seed. The
// release contains exactly the reviewed bundle; requests cannot supply code,
// URLs, credentials or alternative manifests.
//
//go:embed dualrepo_bundle
var dualRepoFiles embed.FS

type dualRepoPackage struct {
	Templates []GenericTemplate
	Sandbox   domain.SandboxProfile
}

func IsDualRepo(w domain.WorkflowDefinition) bool {
	return w.BuiltinOrigin != nil && w.BuiltinOrigin.Bundle == DualRepoBundle
}

func loadDualRepoPackage(files fs.FS) (dualRepoPackage, error) {
	var result dualRepoPackage
	raw, err := fs.ReadFile(files, "manifest.json")
	if err != nil {
		return result, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != DualRepoBundle {
		return result, errors.New("内置包清单摘要不匹配")
	}
	var manifest struct {
		Assets []struct {
			Kind, ID, Path, SHA256 string
			Files                  []struct {
				Path, Object, SHA256 string
				ByteSize             int64
				UnixMode             uint32
			}
		}
		Order []string
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return result, err
	}
	read := func(name, digest string) ([]byte, error) {
		if err := domain.ValidateRelativeFilePath(name); err != nil {
			return nil, err
		}
		b, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		if fmt.Sprintf("%x", sha256.Sum256(b)) != digest {
			return nil, fmt.Errorf("内置包文件 %s 摘要不匹配", name)
		}
		return b, nil
	}
	byID := map[string]GenericTemplate{}
	allFiles := map[string][]SkillFileInput{}
	for _, a := range manifest.Assets {
		switch a.Kind {
		case "skills":
			var total int64
			seen := map[string]bool{}
			if len(a.Files) > domain.SkillMaxFileCount {
				return result, errors.New("内置技能文件过多")
			}
			for _, f := range a.Files {
				if err := domain.ValidateRelativeFilePath(f.Path); err != nil {
					return result, err
				}
				if seen[f.Path] || f.UnixMode & ^uint32(0777) != 0 {
					return result, errors.New("内置技能路径重复或文件模式无效")
				}
				seen[f.Path] = true
				b, err := read(f.Object, f.SHA256)
				if err != nil {
					return result, err
				}
				if int64(len(b)) != f.ByteSize || f.ByteSize > domain.SkillFileMaxBytes {
					return result, errors.New("内置技能文件大小无效")
				}
				total += int64(len(b))
				if total > domain.SkillTotalMaxBytes {
					return result, errors.New("内置技能过大")
				}
				allFiles[a.ID] = append(allFiles[a.ID], SkillFileInput{Path: f.Path, Content: b, Mode: f.UnixMode})
			}
		case "sandboxes", "workflows":
			b, err := read(a.Path, a.SHA256)
			if err != nil {
				return result, err
			}
			if a.Kind == "sandboxes" {
				if err := json.Unmarshal(b, &result.Sandbox); err != nil {
					return result, err
				}
				continue
			}
			var t GenericTemplate
			if err := json.Unmarshal(b, &t); err != nil {
				return result, err
			}
			if t.Workflow.ID != a.ID {
				return result, errors.New("内置流程标识不匹配")
			}
			t.Workflow.BuiltinOrigin = &domain.BuiltinOrigin{Bundle: DualRepoBundle, Source: a.ID}
			byID[a.ID] = t
		default:
			return result, errors.New("不支持的内置资产类型")
		}
	}
	if len(byID) != 7 || len(allFiles) != 34 || result.Sandbox.ID != "generic-dualrepo-java21-node22" {
		return result, errors.New("内置包不完整")
	}
	for _, id := range manifest.Order {
		t, ok := byID[id]
		if !ok {
			return result, errors.New("内置包顺序无效")
		}
		t.SkillFiles = map[string][]SkillFileInput{}
		for _, s := range t.Skills {
			ff, ok := allFiles[s.ID]
			if !ok {
				return result, fmt.Errorf("缺少技能 %s 文件", s.ID)
			}
			t.SkillFiles[s.ID] = ff
		}
		result.Templates = append(result.Templates, t)
	}
	return result, nil
}

func releasedDualRepoPackage() (dualRepoPackage, error) {
	f, err := fs.Sub(dualRepoFiles, "dualrepo_bundle")
	if err != nil {
		return dualRepoPackage{}, err
	}
	return loadDualRepoPackage(f)
}

// InstallDualRepoTemplates is additive and idempotent. Any pre-existing ID
// outside this exact installation aborts the whole transaction. Admin edits
// of an installed template are never overwritten by a repeated install.
func (r *CatalogRepo) InstallDualRepoTemplates() error {
	p, err := releasedDualRepoPackage()
	if err != nil {
		return err
	}
	return r.installDualRepoTemplates(p)
}

func (r *CatalogRepo) installDualRepoTemplates(p dualRepoPackage) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		catalog := *r
		catalog.deps = &deps{DB: tx}
		for _, t := range p.Templates {
			if _, exists := catalog.storedWorkflow(t.Workflow.ID); exists {
				return fmt.Errorf("内置ID已被项目流程占用：%s", t.Workflow.ID)
			}
			if old, ok := catalog.GenericTemplateByWorkflow(t.Workflow.ID); ok {
				if !IsDualRepo(old.Workflow) {
					return fmt.Errorf("内置ID冲突：%s", t.Workflow.ID)
				}
				continue
			}
			// Insert, never upsert: a concurrent installation either wins in
			// full or rolls back without overwriting a later edit.
			t.Workflow.Disabled = true
			t.Workflow.Status = "draft"
			t.Workflow.Revision = 1
			t.Workflow.Version = 1
			t.Workflow.CreatedAt = time.Now().UTC()
			t.Workflow.UpdatedAt = t.Workflow.CreatedAt
			if err := domain.ValidateWorkflowDAG(t.Workflow); err != nil {
				return err
			}
			row := genericTemplateRow{ID: t.Workflow.ID, Name: t.Workflow.Name, Payload: mustJSON(t), Updated: timePtr(t.Workflow.UpdatedAt)}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// remapDualRepo rewrites structured references and references inside role
// prompts/scripts, including skill mount names. JSON is decoded before any
// replacement, so quotes, escaping and executable text remain intact.
func remapDualRepo[T any](input T, ids map[string]string) T {
	keys := make([]string, 0, len(ids))
	for k := range ids {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	pairs := []string{}
	for _, k := range keys {
		pairs = append(pairs, k, ids[k])
	}
	replacer := strings.NewReplacer(pairs...)
	var visit func(any) any
	visit = func(v any) any {
		switch x := v.(type) {
		case string:
			return replacer.Replace(x)
		case []any:
			for i := range x {
				x[i] = visit(x[i])
			}
			return x
		case map[string]any:
			out := map[string]any{}
			for k, v := range x {
				out[replacer.Replace(k)] = visit(v)
			}
			return out
		default:
			return v
		}
	}
	var value any
	_ = json.Unmarshal(mustJSON(input), &value)
	var out T
	_ = json.Unmarshal(mustJSON(visit(value)), &out)
	return out
}

// CopyDualRepoTemplates makes one independent project group. Locking the
// project serializes same-project copies across engines. A repeated request
// returns the existing root, preserving every subsequent local edit.
func (r *CatalogRepo) CopyDualRepoTemplates(id, name, owner, projectID string) (domain.WorkflowDefinition, error) {
	var result domain.WorkflowDefinition
	p, err := releasedDualRepoPackage()
	if err != nil {
		return result, err
	}
	err = r.DB.Transaction(func(tx *gorm.DB) error {
		catalog := *r
		catalog.deps = &deps{DB: tx}
		if err := r.projects.lockProjectInTx(tx, projectID); err != nil {
			return err
		}
		project, err := r.projects.projectWithMembersInTx(tx, projectID)
		if err != nil || project.ArchivedAt != nil {
			return errors.New("目标项目不存在或已归档")
		}
		stored := payloadList[domain.WorkflowDefinition](tx, "workflows", "")
		for _, w := range stored {
			if w.ProjectID == projectID && IsDualRepo(w) && w.BuiltinOrigin.Source == DualRepoFull {
				sources := map[string]bool{}
				for _, member := range stored {
					if IsDualRepo(member) && member.BuiltinOrigin.Group == w.ID && member.ProjectID == projectID {
						if member.Generic || member.Shared || sources[member.BuiltinOrigin.Source] {
							return errors.New("已有项目副本不完整或来源冲突，未覆盖")
						}
						sources[member.BuiltinOrigin.Source] = true
					}
				}
				for _, t := range p.Templates {
					if !sources[t.Workflow.ID] {
						return errors.New("已有项目七图不完整，未覆盖")
					}
				}
				result = w
				return nil
			}
		}
		if id == "" || name == "" {
			return errors.New("复制需要名称和标识")
		}
		if _, ok := catalog.Workflow(id); ok {
			return errors.New("复制目标ID已占用")
		}
		ids := map[string]string{DualRepoFull: id}
		projectHash := sha256.Sum256([]byte(projectID))
		prefix := "dualrepo-" + hex.EncodeToString(projectHash[:6]) + "-"
		ids[p.Sandbox.ID] = prefix + "sandbox"
		agents := map[string]domain.AgentDefinition{}
		rules := map[string]domain.RuleDefinition{}
		skills := map[string]domain.SkillDefinition{}
		skillFiles := map[string][]SkillFileInput{}
		for i, original := range p.Templates {
			t, ok := catalog.GenericTemplateByWorkflow(original.Workflow.ID)
			if !ok || !IsDualRepo(t.Workflow) {
				return errors.New("七条内置未完整安装")
			}
			p.Templates[i] = t
			if t.Workflow.ID != DualRepoFull {
				ids[t.Workflow.ID] = id + "-" + strings.TrimPrefix(t.Workflow.ID, "generic-dualrepo-")
			}
			for _, a := range t.Agents {
				agents[a.ID] = a
				ids[a.ID] = prefix + strings.TrimPrefix(a.ID, "generic-dualrepo-")
			}
			for _, a := range t.Rules {
				rules[a.ID] = a
				ids[a.ID] = prefix + strings.TrimPrefix(a.ID, "generic-dualrepo-")
			}
			for _, a := range t.Skills {
				skills[a.ID] = a
				ids[a.ID] = prefix + strings.TrimPrefix(a.ID, "generic-dualrepo-")
				skillFiles[a.ID] = t.SkillFiles[a.ID]
			}
		}
		// All IDs must be free. Nothing silently reuses another group's asset.
		for _, table := range []string{"workflows", "agents", "rules", "skills", "sandboxes"} {
			var count int64
			dest := []string{}
			for _, v := range ids {
				dest = append(dest, v)
			}
			if err := tx.Table(table).Where("id IN ?", dest).Count(&count).Error; err != nil {
				return err
			}
			if count != 0 {
				return errors.New("项目副本资产标识已占用，未覆盖")
			}
		}
		sandbox := remapDualRepo(p.Sandbox, ids)
		sandbox.ProjectID = projectID
		sandbox.Shared = false
		sandbox.Disabled = false
		if err := catalog.PutSandbox(sandbox); err != nil {
			return err
		}
		for _, a := range rules {
			a = remapDualRepo(a, ids)
			a.ProjectID = projectID
			a.Shared = false
			a.Disabled = false
			if err := catalog.PutRule(a); err != nil {
				return err
			}
		}
		for source, a := range skills {
			if len(skillFiles[source]) == 0 {
				return fmt.Errorf("技能%s缺少文件快照", source)
			}
			a = remapDualRepo(a, ids)
			a.ProjectID = projectID
			a.Shared = false
			a.Disabled = false
			a.Source = nil
			a.Content = ""
			a.Files = nil
			a.FileRefs = nil
			files := skillFiles[source] // Preserve all approved bytes and Unix modes.

			if err := catalog.PutSkillSnapshot(a, files, true); err != nil {
				return err
			}
		}
		for _, a := range agents {
			a = remapDualRepo(a, ids)
			a.ProjectID = projectID
			a.Shared = false
			a.Disabled = false
			a.ExecutorID = ""
			a.Model = ""
			a.Effort = ""
			a.ExecutionRunnerID = ""
			a.MCPServers = nil
			if err := catalog.PutAgent(a); err != nil {
				return err
			}
		}
		var copies []domain.WorkflowDefinition
		for _, t := range p.Templates {
			w := remapDualRepo(t.Workflow, ids)
			w.BuiltinOrigin = &domain.BuiltinOrigin{Bundle: DualRepoBundle, Source: t.Workflow.ID, Group: id}
			w.ProjectID = projectID
			w.Generic = false
			w.Shared = false
			w.Sharing = nil
			w.Owner = owner
			w.Status = "draft"
			w.Version = 1
			w.Revision = 0
			w.PublishedRevision = 0
			w.CreatedAt = time.Time{}
			w.UpdatedAt = time.Time{}
			w.SourceTemplateVersion = t.Workflow.Version
			w.ProjectCredentialIDs = nil
			w.SandboxSnapshot = nil
			w.Tags = append(w.Tags, "generic-source:"+t.Workflow.ID)
			for i := range w.Nodes {
				w.Nodes[i].ExecutionRunnerID = ""
				if w.Nodes[i].Type == "approval" {
					w.Nodes[i].Approvers = nil
				}
			}
			if t.Workflow.ID == DualRepoFull {
				w.Name = name
			}
			// New definitions are draft throughout this transaction. Stage
			// enabled dependencies to use the ordinary binding validator, then
			// atomically commit ALL seven disabled; no caller can observe the
			// staging state or run an incompletely configured copy.
			w.Disabled = false
			if err := catalog.putWorkflow(w, false); err != nil {
				return err
			}
			stored, _ := catalog.storedWorkflow(w.ID)
			copies = append(copies, stored)
		}
		for _, w := range copies {
			w.Disabled = true
			if err := tx.Table("workflows").Where("id = ?", w.ID).Update("payload", mustJSON(w)).Error; err != nil {
				return err
			}
			if w.ID == id {
				result = w
			}
		}
		// Installation and copying grant no project use. Keep every newly
		// copied resource disabled until a project writer explicitly binds it.
		for _, table := range []string{"agents", "rules", "skills", "sandboxes"} {
			for _, target := range ids {
				var row payloadRow
				if err := tx.Table(table).Where("id = ?", target).Take(&row).Error; errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				} else if err != nil {
					return err
				}
				var value map[string]any
				if err := json.Unmarshal(row.Payload, &value); err != nil {
					return err
				}
				value["disabled"] = true
				if err := tx.Table(table).Where("id = ?", target).Update("payload", mustJSON(value)).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	return result, err
}

// ValidateDualRepoReady is used both when enabling and admitting new work.
// It never fills defaults or grants access on behalf of the copying user.
func (r *CatalogRepo) ValidateDualRepoReady(w domain.WorkflowDefinition) error {
	if !IsDualRepo(w) {
		return nil
	}
	if w.Generic || w.BuiltinOrigin.Group == "" {
		return errors.New("请从00完整交付复制到本项目后配置，内置原件不能直接运行")
	}
	project, projectErr := r.projects.projectWithMembersInTx(r.DB, w.ProjectID)
	if projectErr != nil || project.ArchivedAt != nil {
		return errors.New("副本项目不存在或已归档")
	}
	group := map[string]domain.WorkflowDefinition{}
	for _, v := range payloadList[domain.WorkflowDefinition](r.DB, "workflows", "") {
		if v.ID == w.ID {
			v = w
		}
		if IsDualRepo(v) && v.BuiltinOrigin.Group == w.BuiltinOrigin.Group && v.ProjectID == w.ProjectID {
			if v.Generic || v.Shared {
				return errors.New("交付副本必须是本项目私有")
			}
			if _, duplicate := group[v.BuiltinOrigin.Source]; duplicate {
				return errors.New("交付副本来源重复")
			}
			group[v.BuiltinOrigin.Source] = v
		}
	}
	if len(group) != 7 {
		return errors.New("七图副本不完整")
	}
	p, err := releasedDualRepoPackage()
	if err != nil {
		return err
	}
	root, ok := group[DualRepoFull]
	if !ok {
		return errors.New("缺少00项目副本")
	}
	var runnerID string
	for _, n := range w.Nodes {
		if n.ExecutionRunnerID != "" {
			runnerID = n.ExecutionRunnerID
			break
		}
	}
	if runnerID == "" {
		for _, n := range w.Nodes {
			if n.Type == "agent" {
				if a, ok := r.Agent(n.AgentID); ok && a.ProjectID == w.ProjectID && a.ExecutionRunnerID != "" {
					runnerID = a.ExecutionRunnerID
					break
				}
			}
		}
	}
	if runnerID == "" {
		for _, n := range root.Nodes {
			if n.ID == "start" {
				runnerID = n.ExecutionRunnerID
			}
		}
	}
	runners := RunnersRepo{deps: r.deps, projects: r.projects}
	runner, ok := runners.Runner(runnerID)
	if !ok || !runnerSharedByWritableOwner(runner, project) {
		return errors.New("请在阶段节点或00起点明确选择已共享给本项目的执行机器")
	}
	repositories := 0
	for _, repository := range r.Repositories() {
		if repository.ProjectID == w.ProjectID && repository.CloneURL != "" && repository.DefaultBranch != "" {
			repositories++
		}
	}
	if repositories < 2 {
		return errors.New("请先为本项目配置双仓地址与默认分支")
	}
	for _, t := range p.Templates {
		// A standalone stage only needs its own bindings; selecting 00
		// validates the complete seven-stage closure.
		if w.BuiltinOrigin.Source != DualRepoFull && t.Workflow.ID != w.BuiltinOrigin.Source {
			continue
		}
		v, ok := group[t.Workflow.ID]
		if !ok {
			return errors.New("交付副本来源不完整")
		}
		if v.Status == "archived" {
			return errors.New("请先恢复本阶段项目副本")
		}
		for _, sourceNode := range t.Workflow.Nodes {
			if sourceNode.Type != "sop" {
				continue
			}
			i := slices.IndexFunc(v.Nodes, func(n domain.WorkflowNode) bool { return n.ID == sourceNode.ID })
			if i < 0 || v.Nodes[i].Type != "sop" {
				return errors.New("00必须保留六条项目子流程")
			}
			child, found := r.Workflow(v.Nodes[i].SOPWorkflowID)
			if !found || !IsDualRepo(child) || child.BuiltinOrigin.Source != sourceNode.SOPWorkflowID {
				return errors.New("子流程阶段来源不匹配")
			}
		}
		sandbox, ok := r.Sandbox(v.SandboxProfileID)
		if !ok || sandbox.ProjectID != w.ProjectID || sandbox.Shared || sandbox.Disabled {
			return errors.New("请绑定本项目已启用的独立沙箱")
		}
		for _, n := range v.Nodes {
			if n.ExecutionRunnerID != "" && n.ExecutionRunnerID != runnerID {
				return errors.New("交付七图须使用同一项目执行机器")
			}
			if n.Type == "sop" {
				child, ok := r.Workflow(n.SOPWorkflowID)
				if !ok || !IsDualRepo(child) || child.BuiltinOrigin.Group != root.ID || child.ProjectID != w.ProjectID || child.Shared || child.Generic {
					return errors.New("子流程绑定须来自本项目同组副本")
				}
			}
			if n.Type != "agent" {
				continue
			}
			a, ok := r.Agent(n.AgentID)
			if !ok || a.ProjectID != w.ProjectID || a.Shared || a.Disabled || a.ExecutorID == "" || a.Model == "" {
				return errors.New("请为本项目七岗明确配置执行器和模型")
			}
			if _, ok := r.Executor(a.ExecutorID); !ok {
				return errors.New("项目角色执行器不可用")
			}
			if a.ExecutionRunnerID != "" && a.ExecutionRunnerID != runnerID {
				return errors.New("角色执行机器与00起点不一致")
			}
			for _, id := range a.Skills {
				skill, ok := r.Skill(id)
				if !ok || skill.ProjectID != w.ProjectID || skill.Disabled {
					return errors.New("角色技能须来自本项目且已启用")
				}
			}
			for _, id := range a.Rules {
				rule, ok := r.Rule(id)
				if !ok || rule.ProjectID != w.ProjectID || rule.Disabled {
					return errors.New("角色规则须来自本项目且已启用")
				}
			}
		}
		for _, gate := range t.Workflow.Nodes {
			if gate.Type != "approval" {
				continue
			}
			index := slices.IndexFunc(v.Nodes, func(n domain.WorkflowNode) bool { return n.ID == gate.ID })
			if index < 0 {
				return errors.New("交付副本不能移除人工审批")
			}
			n := v.Nodes[index]
			if n.Type != "approval" || n.Approvers.Empty() || !reflect.DeepEqual(n.ReviewDocuments, gate.ReviewDocuments) || n.ReviewSource != gate.ReviewSource || n.RejectTo != gate.RejectTo || !sameDualRepoRouting(v, t.Workflow) {
				return errors.New("请明确绑定四处审批并保留原件及必经审核路径")
			}
			if err := domain.ValidateWorkflowApprovers(v); err != nil {
				return err
			}
			for _, uid := range n.Approvers.UserIDs {
				if !project.HasWritableMember(uid) {
					return errors.New("审批人必须是本项目可写成员")
				}
			}
		}
	}
	return nil
}

// Admission rechecks the complete group's lifecycle before any start script
// can run. Enabling stages individually remains possible during setup.
func (r *CatalogRepo) ValidateDualRepoStart(w domain.WorkflowDefinition) error {
	if err := r.ValidateDualRepoReady(w); err != nil {
		return err
	}
	if !IsDualRepo(w) {
		return nil
	}
	for _, v := range payloadList[domain.WorkflowDefinition](r.DB, "workflows", "") {
		if IsDualRepo(v) && v.BuiltinOrigin.Group == w.BuiltinOrigin.Group && v.ProjectID == w.ProjectID && (w.BuiltinOrigin.Source == DualRepoFull || v.ID == w.ID) && (v.Disabled || v.Status != "published") {
			return errors.New("请先配置、发布并启用所选阶段；00运行需要完整七图")
		}
	}
	return nil
}

// ValidateDualRepoExecutionRunner checks the machine actually resolved by the
// engine, including a child's inherited workspace. A standalone stage cannot
// silently borrow the untraversed 00 binding and fall back to a platform machine.
func (r *CatalogRepo) ValidateDualRepoExecutionRunner(w domain.WorkflowDefinition, runnerID string) error {
	if !IsDualRepo(w) {
		return nil
	}
	project, err := r.projects.projectWithMembersInTx(r.DB, w.ProjectID)
	runners := RunnersRepo{deps: r.deps, projects: r.projects}
	runner, ok := runners.Runner(strings.TrimSpace(runnerID))
	if err != nil || !ok || !runnerSharedByWritableOwner(runner, project) {
		return errors.New("所选阶段须明确绑定本项目执行机器，或继承已准入父流程的工作区机器")
	}
	return nil
}

// Preserve the reviewed routing, including its explicit upstream-rework exit.
// Edge IDs and ordering are editor details, not routing semantics.
func sameDualRepoRouting(a, b domain.WorkflowDefinition) bool {
	canonical := func(w domain.WorkflowDefinition) []string {
		out := make([]string, 0, len(w.Edges))
		for _, e := range w.Edges {
			e.ID = ""
			out = append(out, string(mustJSON(e)))
		}
		sort.Strings(out)
		return out
	}
	return reflect.DeepEqual(canonical(a), canonical(b))
}
