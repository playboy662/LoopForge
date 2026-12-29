package repo

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"agentflow/internal/domain"
)

var ErrSharedScheduleReferences = errors.New("共享任务引用资产不可用")

// ResolveSharedScheduleCopies binds only explicit copies made by CopyCatalog.
// New subscriptions require one unambiguous copy; existing subscriptions keep
// their saved IDs and fail closed if a copy disappears or changes scope.
func (r *CatalogRepo) ResolveSharedScheduleCopies(v domain.SharedScheduleVersion, projectID string, pinned []domain.AssistantReference) ([]domain.AssistantReference, error) {
	if pinned != nil && len(pinned) != len(v.References) {
		return nil, fmt.Errorf("%w：订阅副本与共享版本不匹配", ErrSharedScheduleReferences)
	}
	out := make([]domain.AssistantReference, 0, len(v.References))
	for i, source := range v.References {
		kind := map[string]string{"agent": "agents", "skill": "skills", "sop": "workflows"}[source.Type]
		if kind == "" || strings.TrimSpace(source.ID) == "" {
			return nil, fmt.Errorf("%w：共享版本引用无效", ErrSharedScheduleReferences)
		}
		var ids []string
		if pinned != nil {
			if pinned[i].Type == source.Type && r.isScheduleCopy(kind, pinned[i].ID, source.ID, projectID) {
				ids = []string{pinned[i].ID}
			}
		} else {
			add := func(id string) {
				if r.isScheduleCopy(kind, id, source.ID, projectID) {
					ids = append(ids, id)
				}
			}
			switch kind {
			case "agents":
				for _, a := range r.Agents() {
					add(a.ID)
				}
			case "skills":
				for _, a := range r.Skills() {
					add(a.ID)
				}
			case "workflows":
				for _, a := range r.Workflows() {
					add(a.ID)
				}
			}
		}
		if len(ids) != 1 {
			return nil, fmt.Errorf("%w：%s/%s 需要本项目唯一的已复制私有副本，请先复制并启用；已有订阅不得替换副本", ErrSharedScheduleReferences, source.Type, source.ID)
		}
		if err := r.ValidateProjectPrivateAsset(kind, ids[0], projectID); err != nil {
			return nil, fmt.Errorf("%w：%w", ErrSharedScheduleReferences, err)
		}
		out = append(out, domain.AssistantReference{Type: source.Type, ID: ids[0]})
	}
	return out, nil
}

func (r *CatalogRepo) isScheduleCopy(kind, id, sourceID, projectID string) bool {
	var origin *domain.CatalogCopyOrigin
	var owner string
	var shared bool
	var disabled bool
	switch kind {
	case "agents":
		v, ok := r.Agent(id)
		if !ok {
			return false
		}
		origin, owner, shared, disabled = v.CopyOrigin, v.ProjectID, v.Shared, v.Disabled
	case "skills":
		v, ok := r.Skill(id)
		if !ok {
			return false
		}
		origin, owner, shared, disabled = v.CopyOrigin, v.ProjectID, v.Shared, v.Disabled
	case "workflows":
		v, ok := r.Workflow(id)
		if !ok {
			return false
		}
		origin, owner, shared, disabled = v.CopyOrigin, v.ProjectID, v.Shared || v.Generic, v.Disabled || v.Status == "archived"
	}
	return !disabled && origin != nil && origin.RequestID != "" && origin.Kind == kind && origin.SourceID == sourceID && domain.CatalogPrivate(owner, shared, projectID)
}

// SharedScheduleHasWorkflowCopy checks an explicit run target, never a name or
// another project's copy. Normal run admission validates the full private graph.
func (r *CatalogRepo) SharedScheduleHasWorkflowCopy(v domain.SharedScheduleVersion, projectID, jobID, workflowID string) bool {
	job, ok := r.ScheduleJob(jobID)
	if !ok || job.ProjectID != projectID || job.SharedTaskID != v.ID || job.SharedTaskVersion != v.Version {
		return false
	}
	refs, err := r.ResolveSharedScheduleCopies(v, projectID, append([]domain.AssistantReference{}, job.References...))
	if err != nil {
		return false
	}
	for _, ref := range refs {
		if ref.Type == "sop" && ref.ID == workflowID {
			return true
		}
	}
	return false
}

// sharedScheduleAssets resolves only the direct references of a shared
// schedule. Nested dependencies remain owned by the referenced asset's
// existing resolver and are intentionally not pinned into the schedule.
func (r *CatalogRepo) sharedScheduleAssets(refs []domain.AssistantReference) ([]domain.SharedScheduleAsset, error) {
	refs, err := r.directScheduleReferences(refs)
	if err != nil {
		return nil, err
	}
	out := make([]domain.SharedScheduleAsset, 0, len(refs))
	for _, ref := range refs {
		_, shared, found := r.sharedScheduleReference(ref)
		if !found || !shared {
			return nil, fmt.Errorf("%w：%s/%s 不存在或尚未共享", ErrSharedScheduleReferences, ref.Type, ref.ID)
		}
		out = append(out, domain.SharedScheduleAsset{Type: ref.Type, ID: ref.ID, ProjectID: ref.ProjectID})
	}
	return out, nil
}

func (r *CatalogRepo) directScheduleReferences(refs []domain.AssistantReference) ([]domain.AssistantReference, error) {
	if len(refs) > 12 {
		return nil, fmt.Errorf("%w：最多引用 12 个资产", ErrSharedScheduleReferences)
	}
	out := make([]domain.AssistantReference, 0, len(refs))
	seen := map[string]bool{}
	for _, raw := range refs {
		ref := domain.AssistantReference{Type: strings.TrimSpace(raw.Type), ID: strings.TrimSpace(raw.ID)}
		if ref.Type != "agent" && ref.Type != "skill" && ref.Type != "sop" {
			return nil, fmt.Errorf("%w：%s 不支持随 AI 定时任务共享", ErrSharedScheduleReferences, ref.Type)
		}
		key := ref.Type + "/" + ref.ID
		if seen[key] {
			continue
		}
		canonical, _, found := r.sharedScheduleReference(ref)
		if ref.ID == "" || !found {
			return nil, fmt.Errorf("%w：%s 不存在", ErrSharedScheduleReferences, key)
		}
		seen[key] = true
		out = append(out, canonical)
	}
	return out, nil
}

// shareScheduleReference delegates the next dependency boundary to the
// referenced asset's sharing path. The caller supplies the publish transaction.
func (r *CatalogRepo) shareScheduleReference(ref domain.AssistantReference, projectID string) error {
	canonical, shared, found := r.sharedScheduleReference(ref)
	if !found {
		return fmt.Errorf("%w：%s/%s 不存在", ErrSharedScheduleReferences, ref.Type, ref.ID)
	}
	// Reusing any shared original must not republish its nested assets.
	if shared {
		return nil
	}
	if canonical.ProjectID != projectID {
		return fmt.Errorf("%w：%s/%s 不属于当前项目且尚未共享", ErrSharedScheduleReferences, ref.Type, ref.ID)
	}
	var err error
	switch ref.Type {
	case "agent":
		err = r.ShareAgent(ref.ID)
	case "skill":
		err = r.ShareSkill(ref.ID)
	case "sop":
		err = r.ShareWorkflow(ref.ID)
	default:
		return fmt.Errorf("%w：%s 不支持随 AI 定时任务共享", ErrSharedScheduleReferences, ref.Type)
	}
	if err != nil {
		return fmt.Errorf("%w：共享 %s/%s 失败：%w", ErrSharedScheduleReferences, ref.Type, ref.ID, err)
	}
	return nil
}

// Resolve direct references through the same catalog records used by chat.
// Template-internal roles and skills are resolved by the LOOP engine, not here.
func (r *CatalogRepo) sharedScheduleReference(ref domain.AssistantReference) (domain.AssistantReference, bool, bool) {
	ref = domain.AssistantReference{Type: strings.TrimSpace(ref.Type), ID: strings.TrimSpace(ref.ID)}
	switch ref.Type {
	case "agent":
		v, ok := r.Agent(ref.ID)
		ref.Name, ref.ProjectID = v.Name, v.ProjectID
		return ref, v.Shared, ok
	case "skill":
		v, ok := r.Skill(ref.ID)
		ref.Name, ref.ProjectID = v.Name, v.ProjectID
		return ref, v.Shared, ok
	case "sop":
		v, ok := r.Workflow(ref.ID)
		ref.Name, ref.ProjectID = v.Name, v.ProjectID
		return ref, v.Shared || v.Generic, ok
	default:
		return ref, false, false
	}
}

// ValidateSharedScheduleAssets rechecks current permissions against the
// version's direct references. Nested dependencies remain governed by the
// referenced asset's own resolver.
func (r *CatalogRepo) ValidateSharedScheduleAssets(v domain.SharedScheduleVersion) error {
	assets, err := r.sharedScheduleAssets(v.References)
	if err != nil {
		return err
	}
	if len(assets) != len(v.Assets) {
		return fmt.Errorf("%w：直接引用列表与共享版本不一致", ErrSharedScheduleReferences)
	}
	for _, asset := range assets {
		if !slices.Contains(v.Assets, asset) {
			return fmt.Errorf("%w：%s/%s 的归属已变更，请发布新版本", ErrSharedScheduleReferences, asset.Type, asset.ID)
		}
	}
	return nil
}

// PreviewSharedSchedulePublish performs a read-only preflight of the exact
// sharing side effects and blocking dependencies that PublishSharedSchedule
// would encounter, without mutating any catalog record.
func (r *CatalogRepo) PreviewSharedSchedulePublish(jobID, projectID string) (domain.SharedSchedulePublishPreview, error) {
	out := domain.SharedSchedulePublishPreview{
		AutoShared:    []domain.SharedSchedulePublishAsset{},
		AlreadyShared: []domain.SharedSchedulePublishAsset{},
		Blockers:      []domain.SharedSchedulePublishBlocker{},
	}
	job, ok := r.ScheduleJob(jobID)
	if !ok {
		return out, fmt.Errorf("定时任务不存在")
	}
	if !job.SkipDispatch || job.SharedTaskID != "" || job.ProjectID != projectID {
		return out, fmt.Errorf("只能从当前项目的独立 AI 定时任务发布共享版本")
	}
	if len(job.References) > 12 {
		out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
			Message: "最多引用 12 个资产",
		})
	}
	autoSeen := map[string]bool{}
	alreadySeen := map[string]bool{}
	addAuto := func(typ, id, name, via string) {
		key := typ + "\x00" + id
		if autoSeen[key] {
			return
		}
		autoSeen[key] = true
		if strings.TrimSpace(name) == "" {
			name = id
		}
		out.AutoShared = append(out.AutoShared, domain.SharedSchedulePublishAsset{
			Type: typ, ID: id, Name: name, Via: via,
		})
	}
	addAlready := func(typ, id, name string) {
		key := typ + "\x00" + id
		if alreadySeen[key] || autoSeen[key] {
			return
		}
		alreadySeen[key] = true
		if strings.TrimSpace(name) == "" {
			name = id
		}
		out.AlreadyShared = append(out.AlreadyShared, domain.SharedSchedulePublishAsset{
			Type: typ, ID: id, Name: name,
		})
	}
	collectPrivateAgent := func(agent domain.AgentDefinition, via string) {
		if !agent.Shared {
			addAuto("agent", agent.ID, agent.Name, via)
		}
		agentLabel := agent.Name
		if strings.TrimSpace(agentLabel) == "" {
			agentLabel = agent.ID
		}
		for _, ruleID := range agent.Rules {
			item, exists := r.Rule(ruleID)
			if exists && item.Shared && !item.Disabled {
				continue
			}
			out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{Type: "rule", ID: ruleID, Name: item.Name, Message: fmt.Sprintf("角色「%s」的规则 %q 必须先明确共享并启用", agentLabel, ruleID)})
		}
		for _, skillID := range agent.Skills {
			item, exists := r.Skill(skillID)
			if exists && item.Shared && !item.Disabled {
				continue
			}
			out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{Type: "skill", ID: skillID, Name: item.Name, Message: fmt.Sprintf("角色「%s」的技能 %q 必须先明确共享并启用", agentLabel, skillID)})
		}
	}

	seenRef := map[string]bool{}
	for _, raw := range job.References {
		ref := domain.AssistantReference{Type: strings.TrimSpace(raw.Type), ID: strings.TrimSpace(raw.ID)}
		key := ref.Type + "\x00" + ref.ID
		if seenRef[key] {
			continue
		}
		seenRef[key] = true
		if ref.Type != "agent" && ref.Type != "skill" && ref.Type != "sop" {
			out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
				Type:    ref.Type,
				ID:      ref.ID,
				Message: fmt.Sprintf("%s/%s 不支持随 AI 定时任务共享（仅支持角色、技能、LOOP）", ref.Type, ref.ID),
			})
			continue
		}
		canonical, shared, found := r.sharedScheduleReference(ref)
		if ref.ID == "" || !found {
			out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
				Type:    ref.Type,
				ID:      ref.ID,
				Message: fmt.Sprintf("%s/%s 不存在", ref.Type, ref.ID),
			})
			continue
		}
		if !shared && canonical.ProjectID != projectID {
			out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
				Type:    ref.Type,
				ID:      ref.ID,
				Name:    canonical.Name,
				Message: fmt.Sprintf("%s「%s」不属于当前项目且尚未共享", ref.Type, canonical.Name),
			})
			continue
		}
		disabled := false
		switch ref.Type {
		case "agent":
			asset, _ := r.Agent(canonical.ID)
			disabled = asset.Disabled
		case "skill":
			asset, _ := r.Skill(canonical.ID)
			disabled = asset.Disabled
		case "sop":
			asset, _ := r.Workflow(canonical.ID)
			disabled = asset.Disabled
		}
		if disabled {
			out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{Type: ref.Type, ID: canonical.ID, Name: canonical.Name, Message: fmt.Sprintf("%s「%s」已禁用，请先启用或更换", ref.Type, canonical.Name)})
			continue
		}
		switch ref.Type {
		case "skill":
			if shared {
				addAlready("skill", canonical.ID, canonical.Name)
			} else {
				addAuto("skill", canonical.ID, canonical.Name, "直接引用")
			}
		case "agent":
			if shared {
				addAlready("agent", canonical.ID, canonical.Name)
			} else if ag, ok := r.Agent(canonical.ID); ok {
				collectPrivateAgent(ag, "直接引用")
			}
		case "sop":
			wf, ok := r.Workflow(canonical.ID)
			if !ok {
				continue
			}
			if shared {
				addAlready("sop", canonical.ID, canonical.Name)
				continue
			}
			wfLabel := wf.Name
			if strings.TrimSpace(wfLabel) == "" {
				wfLabel = wf.ID
			}
			if !shared && !wf.Generic {
				candidate := wf
				candidate.Shared = true
				if err := r.ValidateWorkflowSharing(candidate); err != nil {
					msg := fmt.Sprintf("LOOP「%s」无法共享：%s", wfLabel, err.Error())
					blocker := domain.SharedSchedulePublishBlocker{Type: "sandbox", ID: wf.SandboxProfileID, Message: msg}
					if strings.TrimSpace(wf.SandboxProfileID) != "" {
						if profile, exists := r.Sandbox(wf.SandboxProfileID); exists {
							blocker.Name = profile.Name
							if !profile.Shared {
								blocker.Message = fmt.Sprintf("LOOP「%s」绑定的沙箱「%s」尚未共享（共享 LOOP 只能使用已共享的沙箱，请先共享该沙箱或开启自动选择沙箱）", wfLabel, profile.Name)
							}
						}
					}
					out.Blockers = append(out.Blockers, blocker)
				}
				addAuto("sop", wf.ID, wf.Name, "直接引用")
			} else {
				addAlready("sop", wf.ID, wf.Name)
			}
			if !wf.Generic && strings.TrimSpace(wf.ProjectID) != "" {
				wfOwner := strings.TrimSpace(wf.ProjectID)
				agentSeen := map[string]bool{}
				for _, node := range wf.Nodes {
					if node.Type != "agent" {
						continue
					}
					agentID := strings.TrimSpace(node.AgentID)
					if agentID == "" || domain.IsPreviewBuildAgent(agentID) || agentSeen[agentID] {
						continue
					}
					agentSeen[agentID] = true
					ag, exists := r.Agent(agentID)
					if !exists {
						out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
							Type:    "agent",
							ID:      agentID,
							Message: fmt.Sprintf("LOOP「%s」引用的角色「%s」不存在", wfLabel, agentID),
						})
						continue
					}
					owner := strings.TrimSpace(ag.ProjectID)
					if !ag.Shared && (owner == "" || owner != wfOwner) {
						out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{
							Type:    "agent",
							ID:      ag.ID,
							Name:    ag.Name,
							Message: fmt.Sprintf("LOOP「%s」引用的角色「%s」不属于当前项目且尚未共享", wfLabel, ag.Name),
						})
						continue
					}
					if !shared && !ag.Shared {
						out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{Type: "agent", ID: ag.ID, Name: ag.Name, Message: fmt.Sprintf("LOOP「%s」的角色「%s」必须先明确共享", wfLabel, ag.Name)})
					} else if !shared {
						if err := r.ValidateSharedCatalogAsset("agents", ag.ID); err != nil {
							out.Blockers = append(out.Blockers, domain.SharedSchedulePublishBlocker{Type: "agent", ID: ag.ID, Name: ag.Name, Message: err.Error()})
						}
					}
				}
			}
		}
	}
	out.CanPublish = len(out.Blockers) == 0
	return out, nil
}
