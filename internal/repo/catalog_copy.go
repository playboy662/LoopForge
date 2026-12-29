package repo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"gorm.io/gorm"
)

type CatalogCopyItem struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	TargetID string `json:"targetId,omitempty"`
	Name     string `json:"name,omitempty"`
}

type CatalogCopyRequest struct {
	ProjectID string            `json:"projectId"`
	RequestID string            `json:"requestId"`
	Items     []CatalogCopyItem `json:"items"`
}

type CatalogCopyResult struct {
	Items        []CatalogCopyItem `json:"items"`
	Count        int               `json:"count"`
	Dependencies int               `json:"dependencies"`
}

type catalogCopyNode struct {
	value any
	files []SkillFileInput
	deps  []catalogRef
}

func copyID(req CatalogCopyRequest, key catalogRef) string {
	sum := sha256.Sum256([]byte(req.ProjectID + "\x00" + req.RequestID + "\x00" + key.kind + "\x00" + key.id))
	return "copy-" + strings.TrimSuffix(key.kind, "s") + "-" + hex.EncodeToString(sum[:10])
}

// CopyCatalog copies a closed dependency graph under the target project's lock.
// A batch either commits all files and definitions, or commits nothing. Source
// read permission is checked for every dependency, not merely its root card.
// Request IDs make transport retries return existing copies without replacing
// edits; different requests and projects never share mutable dependencies.
func (r *CatalogRepo) CopyCatalog(req CatalogCopyRequest, canRead func(string, bool) bool) (CatalogCopyResult, error) {
	result := CatalogCopyResult{Items: []CatalogCopyItem{}}
	if strings.TrimSpace(req.ProjectID) == "" || len(req.RequestID) < 8 || len(req.RequestID) > 160 || len(req.Items) == 0 || len(req.Items) > 100 {
		return result, errors.New("复制需要目标项目、请求标识和1至100项资产")
	}
	for _, item := range req.Items {
		switch item.Kind {
		case "agents", "rules", "skills", "sandboxes", "workflows":
		default:
			return result, errors.New("不支持的复制类型")
		}
	}
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		if err := r.projects.lockProjectInTx(tx, req.ProjectID); err != nil {
			return err
		}
		project, err := r.projects.projectWithMembersInTx(tx, req.ProjectID)
		if err != nil || project.ArchivedAt != nil {
			return errors.New("目标项目不存在或已归档")
		}
		catalog := *r
		catalog.deps = &deps{DB: tx}
		graph := map[catalogRef]catalogCopyNode{}
		ids := map[catalogRef]string{}
		virtual := map[catalogRef]any{}
		virtualFiles := map[string][]SkillFileInput{}
		rootNames := map[catalogRef]string{}
		roots := []catalogRef{}
		bundledDependencies := 0
		var visit func(catalogRef) error
		visit = func(key catalogRef) error {
			if _, ok := graph[key]; ok {
				return nil
			}
			var v any
			var owner string
			var shared, found bool
			if x, ok := virtual[key]; ok {
				v, found = x, true
			} else {
				switch key.kind {
				case "agents":
					x, ok := catalog.Agent(key.id)
					v, found, owner, shared = x, ok, x.ProjectID, x.Shared
				case "rules":
					x, ok := catalog.Rule(key.id)
					v, found, owner, shared = x, ok, x.ProjectID, x.Shared
				case "skills":
					x, ok := catalog.Skill(key.id)
					v, found, owner, shared = x, ok, x.ProjectID, x.Shared
				case "sandboxes":
					x, ok := catalog.Sandbox(key.id)
					v, found, owner, shared = x, ok, x.ProjectID, x.Shared
				case "workflows":
					x, ok := catalog.Workflow(key.id)
					v, found, owner, shared = x, ok, x.ProjectID, x.Shared
					if t, generic := catalog.GenericTemplateByWorkflow(key.id); generic {
						v, found, shared = t.Workflow, true, true
						for _, a := range t.Agents {
							virtual[catalogRef{kind: "agents", id: a.ID}] = a
						}
						for _, a := range t.Rules {
							virtual[catalogRef{kind: "rules", id: a.ID}] = a
						}
						for _, a := range t.Skills {
							virtual[catalogRef{kind: "skills", id: a.ID}] = a
							virtualFiles[a.ID] = t.SkillFiles[a.ID]
						}
					}
				default:
					return fmt.Errorf("不支持复制资产类型 %q", key.kind)
				}
				if found && (canRead == nil || !canRead(owner, shared)) {
					return apperr.New(apperr.Forbidden, "无权读取源资产或其依赖")
				}
			}
			if !found {
				return fmt.Errorf("复制依赖 %s %q 不存在", key.kind, key.id)
			}
			if ids[key] == "" {
				ids[key] = copyID(req, key)
			}
			node := catalogCopyNode{value: v}
			if skill, ok := v.(domain.SkillDefinition); ok {
				node.files = virtualFiles[key.id]
				if len(node.files) == 0 {
					contents := catalog.SkillFileContents(key.id)
					for _, ref := range skill.FileRefs {
						b, exists := contents[ref.Path]
						if !exists {
							return errors.New("技能文件快照不完整")
						}
						node.files = append(node.files, SkillFileInput{Path: ref.Path, Content: b, Mode: ref.Mode})
					}
					paths := map[string]bool{}
					for _, file := range node.files {
						paths[file.Path] = true
					}
					for path, body := range skill.Files {
						if !paths[path] {
							node.files = append(node.files, SkillFileInput{Path: path, Content: []byte(body)})
							paths[path] = true
						}
					}
					if !paths["SKILL.md"] && skill.Content != "" {
						node.files = append(node.files, SkillFileInput{Path: "SKILL.md", Content: []byte(skill.Content)})
					}
				}
				if len(node.files) == 0 {
					return errors.New("技能缺少可复制的文件快照")
				}
			}
			// Global rules do not take their source project's LOOP bindings with
			// them. Role MCP grants and installations must be rebound locally.
			if _, rule := v.(domain.RuleDefinition); !rule {
				if w, ok := v.(domain.WorkflowDefinition); ok && w.Generic {
					w.Generic = false
					v = w
				}
				for ref := range catalogBindings(v) {
					if ref.kind == "mcp-servers" || ref.kind == "agents" && domain.IsPreviewBuildAgent(ref.id) {
						continue
					}
					ref.slot = ""
					node.deps = append(node.deps, ref)
				}
				if w, ok := v.(domain.WorkflowDefinition); ok {
					for _, rule := range catalog.Rules() {
						if !rule.Global || rule.Disabled || !(rule.Shared || rule.ProjectID == w.ProjectID) {
							continue
						}
						for _, target := range rule.WorkflowIDs {
							if target == w.ID {
								node.deps = append(node.deps, catalogRef{kind: "rules", id: rule.ID})
								break
							}
						}
					}
				}
			}
			graph[key] = node // Insert before walking cycles.
			for _, ref := range node.deps {
				if err := visit(ref); err != nil {
					return err
				}
			}
			return nil
		}
		seen := map[catalogRef]bool{}
		for _, item := range req.Items {
			key := catalogRef{kind: item.Kind, id: strings.TrimSpace(item.ID)}
			if key.id == "" {
				return errors.New("源资产标识不能为空")
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			if item.TargetID != "" {
				if err := domain.ValidateResourceID(item.TargetID); err != nil {
					return err
				}
				ids[key] = item.TargetID
			}
			if item.Name != "" {
				rootNames[key] = item.Name
			}
			if key.kind == "workflows" {
				if key.id == GenericFullDeliveryWorkflowID || IsDeliveryStage(key.id) {
					return errors.New("旧五阶段组合不支持批量复制，请使用独立内置或新版00完整交付")
				}
				if w, ok := catalog.Workflow(key.id); ok && IsDualRepo(w) {
					if !w.Generic || w.ID != DualRepoFull {
						return errors.New("七图请从内置00整组复制，已有副本不会覆盖")
					}
					if canRead == nil || !canRead("", true) {
						return apperr.New(apperr.Forbidden, "无权复制内置")
					}
					id := ids[key]
					if id == "" {
						id = copyID(req, key)
					}
					name := w.Name
					copy, err := catalog.CopyDualRepoTemplates(id, name, "", req.ProjectID)
					if err != nil {
						return err
					}
					result.Items = append(result.Items, CatalogCopyItem{Kind: key.kind, ID: key.id, TargetID: copy.ID, Name: copy.Name})
					bundledDependencies += catalog.dualRepoCopyDependencies(copy.ID)
					continue
				}
			}
			// An already completed root short-circuits dependency discovery on
			// retry, preserving local edits even if the source changed later.
			id := ids[key]
			if id == "" {
				id = copyID(req, key)
			}
			var existing payloadRow
			if err := tx.Table(key.kind).Where("id = ?", id).Take(&existing).Error; err == nil {
				var state struct {
					ProjectID, Name string
					Shared          bool
					CopyOrigin      *domain.CatalogCopyOrigin
				}
				if json.Unmarshal(existing.Payload, &state) != nil || state.ProjectID != req.ProjectID || state.Shared || state.CopyOrigin == nil || *state.CopyOrigin != (domain.CatalogCopyOrigin{RequestID: req.RequestID, Kind: key.kind, SourceID: key.id}) {
					return errors.New("复制标识已占用，未覆盖")
				}
				// Do not reveal an unreadable source through a retry receipt.
				var sourceOwner string
				var sourceShared, exists bool
				switch key.kind {
				case "agents":
					v, ok := catalog.Agent(key.id)
					sourceOwner, sourceShared, exists = v.ProjectID, v.Shared, ok
				case "rules":
					v, ok := catalog.Rule(key.id)
					sourceOwner, sourceShared, exists = v.ProjectID, v.Shared, ok
				case "skills":
					v, ok := catalog.Skill(key.id)
					sourceOwner, sourceShared, exists = v.ProjectID, v.Shared, ok
				case "sandboxes":
					v, ok := catalog.Sandbox(key.id)
					sourceOwner, sourceShared, exists = v.ProjectID, v.Shared, ok
				case "workflows":
					v, ok := catalog.Workflow(key.id)
					sourceOwner, sourceShared, exists = v.ProjectID, v.Shared || v.Generic, ok
				}
				if !exists || canRead == nil || !canRead(sourceOwner, sourceShared) {
					return apperr.New(apperr.Forbidden, "无权读取源资产")
				}
				result.Items = append(result.Items, CatalogCopyItem{Kind: key.kind, ID: key.id, TargetID: id, Name: state.Name})
				continue
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			roots = append(roots, key)
			if err := visit(key); err != nil {
				return err
			}
		}
		keys := make([]catalogRef, 0, len(graph))
		for key := range graph {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i].kind+keys[i].id < keys[j].kind+keys[j].id })
		destinations := map[string]bool{}
		for _, key := range keys {
			identity := key.kind + "/" + ids[key]
			if destinations[identity] {
				return errors.New("复制目标标识重复，未写入任何资产")
			}
			destinations[identity] = true
			if key.kind == "sandboxes" {
				if reserved, err := catalog.IsReservedSandboxID(ids[key]); err != nil {
					return err
				} else if reserved || strings.EqualFold(ids[key], "local") {
					return errors.New("复制目标不能占用系统沙箱标识")
				}
			}
			if key.kind == "workflows" {
				if _, reserved := catalog.GenericTemplateByWorkflow(ids[key]); reserved {
					return errors.New("复制目标不能占用内置流程标识")
				}
			}
			var count int64
			if err := tx.Table(key.kind).Where("id = ?", ids[key]).Count(&count).Error; err != nil {
				return err
			}
			if count != 0 {
				return errors.New("复制依赖标识已占用，未覆盖")
			}
		}
		for _, key := range keys {
			node := graph[key]
			id := ids[key]
			origin := &domain.CatalogCopyOrigin{RequestID: req.RequestID, Kind: key.kind, SourceID: key.id}
			name := rootNames[key]
			remap := func(kind string, refs []string) []string {
				out := []string{}
				for _, ref := range refs {
					out = append(out, ids[catalogRef{kind: kind, id: ref}])
				}
				return out
			}
			var value any
			switch v := node.value.(type) {
			case domain.RuleDefinition:
				v.ID, v.ProjectID, v.Shared, v.Disabled = id, req.ProjectID, false, true
				v.CopyOrigin = origin
				targets := []string{}
				for _, source := range v.WorkflowIDs {
					if mapped := ids[catalogRef{kind: "workflows", id: source}]; mapped != "" {
						targets = append(targets, mapped)
					}
				}
				v.WorkflowIDs = targets
				v.Global = v.Global && len(targets) > 0
				v.UpdatedAt = time.Now().UTC()
				if name != "" {
					v.Name = name
				}
				value = v
			case domain.SkillDefinition:
				v.ID, v.ProjectID, v.Shared, v.Disabled = id, req.ProjectID, false, true
				v.CopyOrigin = origin
				v.Source = nil
				v.FileRefs = nil
				v.Content = ""
				v.Files = nil
				v.UpdatedAt = time.Time{}
				if name != "" {
					v.Name = name
				}
				if err := catalog.putSkillSnapshot(v, node.files, true); err != nil {
					return err
				}
				continue
			case domain.SandboxProfile:
				v.ID, v.ProjectID, v.Shared, v.Disabled = id, req.ProjectID, false, true
				v.CopyOrigin = origin
				v.Environment = nil
				v.Privileged = false
				if name != "" {
					v.Name = name
				}
				if err := domain.ValidateSandboxAssets(v); err != nil {
					return err
				}
				value = v
			case domain.AgentDefinition:
				v.ID, v.ProjectID, v.Shared, v.Disabled = id, req.ProjectID, false, true
				v.CopyOrigin = origin
				v.Version = 1
				v.ExecutionRunnerID = ""
				v.MCPServers = nil
				v.UpdatedAt = time.Now().UTC()
				v.Rules = remap("rules", v.Rules)
				v.Skills = remap("skills", v.Skills)
				if name != "" {
					v.Name = name
				}
				v, err = normalizeAgentDefinition(v)
				if err != nil {
					return err
				}
				value = v
			case domain.WorkflowDefinition:
				v.ID, v.ProjectID, v.Shared, v.Generic, v.Disabled = id, req.ProjectID, false, false, true
				v.CopyOrigin = origin
				v.Owner = ""
				v.Sharing = nil
				v.Status = "draft"
				v.Version = 1
				v.Revision = 1
				v.PublishedRevision = 0
				v.SandboxSnapshot = nil
				v.ProjectCredentialIDs = nil
				v.Notifications = nil
				v.ExecutorDefaults = nil
				v.RoutingRoleFingerprints = nil
				v.CreatedAt = time.Now().UTC()
				v.UpdatedAt = v.CreatedAt
				if !v.AutoSelectSandbox {
					v.SandboxProfileID = ids[catalogRef{kind: "sandboxes", id: v.SandboxProfileID}]
				}
				if source := node.value.(domain.WorkflowDefinition); source.Generic {
					v.Tags = append(append([]string{}, v.Tags...), "generic-source:"+key.id)
					v.SourceTemplateVersion = source.Version
				}
				for i := range v.Nodes {
					n := &v.Nodes[i]
					if n.Type == "agent" && !domain.IsPreviewBuildAgent(n.AgentID) {
						n.AgentID = ids[catalogRef{kind: "agents", id: n.AgentID}]
					}
					if n.Type == "sop" {
						n.SOPWorkflowID = ids[catalogRef{kind: "workflows", id: n.SOPWorkflowID}]
					}
					n.ExecutionRunnerID = ""
					n.Approvers = nil
					n.KnowledgeRefs = nil
					n.Notifications = nil
					n.NotificationMentions = nil
					n.RequestedBy = ""
					n.RequestID = ""
				}
				if name != "" {
					v.Name = name
				}
				if err := domain.ValidateWorkflowDAG(v); err != nil {
					return err
				}
				for _, validate := range []func(domain.WorkflowDefinition) error{domain.ValidateWorkflowReviewDocuments, domain.ValidateWorkflowPreparation, domain.ValidateWorkflowKnowledge, domain.ValidateWorkflowMetricStages, domain.ValidateWorkflowApprovers} {
					if err := validate(v); err != nil {
						return err
					}
				}
				value = v
			}
			var raw map[string]any
			if err := json.Unmarshal(mustJSON(value), &raw); err != nil {
				return err
			}
			if err := upsert(tx, key.kind, map[string]any{"id": id, "name": raw["name"], "payload": mustJSON(value)}); err != nil {
				return err
			}
		}
		for _, key := range roots {
			result.Items = append(result.Items, CatalogCopyItem{Kind: key.kind, ID: key.id, TargetID: ids[key], Name: rootNames[key]})
		}
		result.Count = len(result.Items)
		result.Dependencies = len(graph) - len(roots) + bundledDependencies
		return nil
	})
	if err != nil {
		return CatalogCopyResult{}, err
	}
	return result, nil
}

func (r *CatalogRepo) dualRepoCopyDependencies(group string) int {
	items := map[catalogRef]bool{}
	for _, w := range r.Workflows() {
		if w.BuiltinOrigin == nil || w.BuiltinOrigin.Group != group {
			continue
		}
		items[catalogRef{kind: "workflows", id: w.ID}] = true
		for ref := range catalogBindings(w) {
			ref.slot = ""
			items[ref] = true
			if ref.kind == "agents" {
				a, _ := r.Agent(ref.id)
				for dep := range catalogBindings(a) {
					dep.slot = ""
					items[dep] = true
				}
			}
		}
	}
	delete(items, catalogRef{kind: "workflows", id: group})
	return len(items)
}
