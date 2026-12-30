package repo

import (
	"bytes"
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
	Reused       int               `json:"reused"`
}

type catalogCopyNode struct {
	value any
	files []SkillFileInput
	deps  []catalogRef
}

type catalogCopyMatch struct {
	id      string
	private bool
}

func copyID(req CatalogCopyRequest, key catalogRef) string {
	sum := sha256.Sum256([]byte(req.ProjectID + "\x00" + req.RequestID + "\x00" + key.kind + "\x00" + key.id))
	return "copy-" + strings.TrimSuffix(key.kind, "s") + "-" + hex.EncodeToString(sum[:10])
}

// CopyCatalog copies a closed dependency graph under the target project's lock.
// A batch either commits all files and definitions, or commits nothing. Source
// read permission is checked for every dependency, not merely its root card.
// A trusted source identity is unique within a project, including dependencies.
// Reuse never replaces local edits or status; ambiguous historical copies fail
// closed. Projects still own independent mutable copies.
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
		copies, err := catalog.catalogCopyOrigins(req.ProjectID)
		if err != nil {
			return err
		}
		graph := map[catalogRef]catalogCopyNode{}
		ids := map[catalogRef]string{}
		reused := map[catalogRef]bool{}
		virtual := map[catalogRef]any{}
		virtualFiles := map[string][]SkillFileInput{}
		rootNames := map[catalogRef]string{}
		roots := []catalogRef{}
		// Discover the selected workflow closure before resolving asset bindings.
		// A sibling can own a rule/skill used by another sibling; neither map
		// iteration nor the order of selected cards defines that dependency.
		prepared := map[catalogRef]bool{}
		register := func(key catalogRef, value any) error {
			if previous, exists := virtual[key]; exists && !bytes.Equal(mustJSON(previous), mustJSON(value)) {
				return apperr.New(apperr.Conflict, "所选流程包含同标识但内容不同的依赖，未复制任何资产")
			}
			virtual[key] = value
			return nil
		}
		var prepareWorkflow func(catalogRef) error
		prepareWorkflow = func(key catalogRef) error {
			if prepared[key] {
				return nil
			}
			w, found := catalog.Workflow(key.id)
			template, generic := catalog.GenericTemplateByWorkflow(key.id)
			shared := w.Shared
			if generic {
				w, found, shared = template.Workflow, true, true
			}
			if !found {
				return fmt.Errorf("复制依赖 %s %q 不存在", key.kind, key.id)
			}
			if canRead == nil || !canRead(w.ProjectID, shared) {
				return apperr.New(apperr.Forbidden, "无权读取源资产或其依赖")
			}
			prepared[key] = true // Stop cycles without widening the selected closure.
			virtual[key] = w
			for _, a := range template.Agents {
				if err := register(catalogRef{kind: "agents", id: a.ID}, a); err != nil {
					return err
				}
			}
			for _, a := range template.Rules {
				if err := register(catalogRef{kind: "rules", id: a.ID}, a); err != nil {
					return err
				}
			}
			for _, a := range template.Skills {
				if err := register(catalogRef{kind: "skills", id: a.ID}, a); err != nil {
					return err
				}
				files := template.SkillFiles[a.ID]
				if previous, exists := virtualFiles[a.ID]; exists && !bytes.Equal(mustJSON(previous), mustJSON(files)) {
					return apperr.New(apperr.Conflict, "所选流程包含同标识但文件不同的技能，未复制任何资产")
				}
				virtualFiles[a.ID] = files
			}
			for _, a := range template.Sandboxes {
				if err := register(catalogRef{kind: "sandboxes", id: a.ID}, a); err != nil {
					return err
				}
			}
			// Reuse preserves the local copy and its original dependencies, even
			// when the source workflow has since changed. Conflicts are checked
			// by visit, using the same rules as every other asset kind.
			if len(copies[key]) > 0 || w.ProjectID == req.ProjectID && !w.Shared && !w.Generic {
				return nil
			}
			for ref := range catalogBindings(w) {
				if ref.kind == "workflows" {
					ref.slot = ""
					if err := prepareWorkflow(ref); err != nil {
						return err
					}
				}
			}
			return nil
		}
		for _, item := range req.Items {
			if item.Kind == "workflows" {
				if err := prepareWorkflow(catalogRef{kind: item.Kind, id: strings.TrimSpace(item.ID)}); err != nil {
					return err
				}
			}
		}
		var visit func(catalogRef) error
		visit = func(key catalogRef) error {
			if _, ok := graph[key]; ok || reused[key] {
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
			var scope struct {
				ProjectID       string
				Shared, Generic bool
			}
			if err := json.Unmarshal(mustJSON(v), &scope); err != nil {
				return err
			}
			matches := append([]catalogCopyMatch(nil), copies[key]...)
			if scope.ProjectID == req.ProjectID && !scope.Shared && !scope.Generic {
				matches = append(matches, catalogCopyMatch{id: key.id, private: true})
			}
			if len(matches) > 1 {
				return apperr.New(apperr.Conflict, "本项目存在多个同源副本，请先核对；未新增或覆盖任何资产")
			}
			if len(matches) == 1 {
				if !matches[0].private {
					return apperr.New(apperr.Conflict, "已有同源副本不再是本项目私有资产，请先核对；未新增或覆盖任何资产")
				}
				// Source permission was checked above even for a retry. Do not
				// rediscover a reused copy's dependencies from the changed source.
				ids[key], reused[key] = matches[0].id, true
				return nil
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
				if key.kind == "workflows" {
					if _, reserved := catalog.GenericTemplateByWorkflow(item.TargetID); reserved {
						return errors.New("复制目标不能占用内置流程标识")
					}
				}
				if key.kind == "sandboxes" {
					if reserved, err := catalog.IsReservedSandboxID(item.TargetID); err != nil {
						return err
					} else if reserved || strings.EqualFold(item.TargetID, "local") {
						return errors.New("复制目标不能占用系统沙箱标识")
					}
				}
				if !reused[key] {
					ids[key] = item.TargetID
				}
			}
			if item.Name != "" {
				rootNames[key] = item.Name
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
				// Match template adoption: a single-node graph still has an empty edge array.
				v.Edges = append([]domain.WorkflowEdge{}, v.Edges...)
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
				for i := range v.Inputs {
					v.Inputs[i].WorkflowID = ids[catalogRef{kind: "workflows", id: v.Inputs[i].WorkflowID}]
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
				for _, validate := range []func(domain.WorkflowDefinition) error{domain.ValidateWorkflowRepository, domain.ValidateWorkflowReviewDocuments, domain.ValidateWorkflowPreparation, domain.ValidateWorkflowKnowledge, domain.ValidateWorkflowMetricStages, domain.ValidateWorkflowApprovers} {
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
		newRoots := 0
		for _, key := range roots {
			result.Items = append(result.Items, CatalogCopyItem{Kind: key.kind, ID: key.id, TargetID: ids[key], Name: rootNames[key]})
			if !reused[key] {
				newRoots++
			}
		}
		result.Count = len(result.Items)
		result.Reused = len(reused)
		result.Dependencies = len(graph) - newRoots
		return nil
	})
	if err != nil {
		return CatalogCopyResult{}, err
	}
	return result, nil
}

// Only server-owned provenance is evidence of a copy. Names, content, ID
// patterns and editable template tags are not. Keep the immediate source ID:
// a copy shared by another project may be an independently edited fork.
func (r *CatalogRepo) catalogCopyOrigins(projectID string) (map[catalogRef][]catalogCopyMatch, error) {
	result := map[catalogRef][]catalogCopyMatch{}
	for _, kind := range []string{"agents", "rules", "skills", "sandboxes", "workflows"} {
		var rows []payloadRow
		if err := r.DB.Table(kind).Select("id", "payload").Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			var v struct {
				ProjectID       string
				Shared, Generic bool
				CopyOrigin      *domain.CatalogCopyOrigin
			}
			if err := json.Unmarshal(row.Payload, &v); err != nil {
				return nil, err
			}
			if v.ProjectID != projectID || v.CopyOrigin == nil {
				continue
			}
			o := v.CopyOrigin
			if o.RequestID == "" || o.Kind != kind || o.SourceID == "" {
				return nil, errors.New("项目副本来源无效，未新增或覆盖任何资产")
			}
			key := catalogRef{kind: kind, id: o.SourceID}
			result[key] = append(result[key], catalogCopyMatch{id: row.ID, private: !v.Shared && !v.Generic})
		}
	}
	return result, nil
}
