package httpapi

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

const deliveryGuidance = `结合本轮用户原话、已确认的上下文、手选 LOOP 和需求绑定判断目的，不根据文中出现的名词派发。陈述、疑问、否定、梳理需求只对话；不明确、缺少真实材料或与既有选项冲突就先问。
用户只要求保存时，只提 issues_save 待确认草稿，body.autoDispatch 设为 false。普通新建用 body.sopMode=none，省略 workflowId。编辑旧单保留原绑定。
明确要交付时核对 workflows_list 和项目权限，按目的选唯一实际 workflowId。generic-full-delivery 是 00 完整实现；在该 ID 后追加 -product 是 01 产品方案与原型，-architecture 是 02 技术方案与用例，-development 是 03 仅开发构建，-testing 是 04 仅测试与缺陷，-delivery 是 05 验收与交付。单阶段到此结束，不能改走 00。
为交付新建需求时，先提 issues_save 待确认草稿。即使项目有默认流程，也必须在 body.workflowId 填写当前项目已核对可用、与用户确认范围一致的真实流程 ID，不能用 sopMode=none。body.title 和 body.description 使用用户已确认的标题和说明，缺少就先问，不能编造。新需求 ID 由平台生成，不适用新建 ID 前缀规则，不传 body.id 或 path.id。body.autoDispatch 必须为 false。
一次只提一张卡，保存确认不授权派发。用户确认保存后，核对真实需求和绑定，再按用户要求另提 issues_dispatch 待确认卡，填写 path.id 和 body.workflowId。已有需求不重复新建。不得自行确认、启动或绕过评审。
`

const deliveryCreateExample = `为交付新建需求时，按下例填写 mcp__agentflow_session__submit_assistant_reply 的 arguments。必须替换全部占位符，业务字段只放在 drafts[0].body 这一层。
{"message":"请确认保存需求，派发需另行确认。","drafts":[{"tool":"issues_save","body":{"projectId":"<当前项目ID>","title":"<已确认标题>","description":"<已确认说明>","workflowId":"<已核对流程ID>","autoDispatch":false}}]}`

// 仅消除并列读操作中的歧义，保留“这部分别提交”和同句其他否定。
var deliverySeparateRead = regexp.MustCompile(`(^|[^部])分别((?:重新)?(?:查询|读取|刷新|核对))`)

func unclearDeliveryIntent(text string) bool {
	text = deliverySeparateRead.ReplaceAllString(text, "${1}分开$2")
	return deliveryUnclear.MatchString(strings.Join(strings.Fields(text), ""))
}

var (
	deliveryTopic   = regexp.MustCompile(`梳理.{0,8}需求|整理.{0,8}需求|产品方案|原型|技术方案|架构方案|完整交付|实现.{0,12}功能|(?:单独|只|仅).{0,6}(开发|测试|验收|保存|建单)|帮我(开发|测试|验收)|(?:不|别|暂缓).{0,4}(建单|派发|执行)|generic-full-delivery`)
	deliveryUnclear = regexp.MustCompile(`[?？吗么]|不要|不用|不能|先不|不想|无需|别|禁止|暂缓|暂不|不需要|不做|不走|不跑|不派|不建|如果|是否|解释|介绍|看看|看下|查看|讨论|如何|为什么|怎么|评估|评价|了解|考虑|总结|对比|分析|比较|建议|例如|比如|假设|还是|或者|已经|提到|说过|[“”「」"]`)
	deliveryRequest = regexp.MustCompile(`^(?:请|麻烦|帮我|给我|帮忙|我要|我需要|直接|只|仅|单独|先|就|现在|做|出|生成|实现|开发|测试|验收|执行|开始|跑|按|根据|基于)`)
	deliveryAction  = regexp.MustCompile(`(?:出|做|产出|生成|编写|写|设计|制作|提供|执行|启动|运行|开始|给我|需要|我要|只要|只做|仅做).{0,20}(?:产品方案|原型|技术方案|架构方案|完整交付)|(?:只|仅|单独|帮我|请|执行|启动|开始)(?:做|跑|进行)?(?:开发|测试|验收)|实现.{0,12}功能`)
	deliveryBare    = regexp.MustCompile(`^(?:请|麻烦|帮我|给我|帮忙|我要|我需要|直接|只|仅|单独|先|就|现在|做|出|生成|执行|开始|跑)*(?:实现这个功能|产品方案(?:和原型)?|原型|技术方案|架构方案|完整交付|开发|测试|验收)[。！!]*$`)
	saveOnly        = regexp.MustCompile(`^(?:请|麻烦|帮我|先|就|仅|只|需要|做|要)*(?:保存|建单|创建需求)(?:需求|这条需求|一下|即可|就好)?(?:[,，。 ]*(?:不要|不|先不|无需|暂不|别)(?:派发|执行|运行|启动|走流程|跑流程))*[。！!]*$`)
)

// A language bound on the model's proposed write, never a trigger. A match
// alone neither creates a draft nor starts a run.
func deliveryRequestLimit(messages []assistantMessage) string {
	if len(messages) == 0 {
		return ""
	}
	last := messages[len(messages)-1]
	if last.Role != "user" || last.Trigger != "" {
		return ""
	}
	text := strings.Join(strings.Fields(last.Content), "")
	if saveOnly.MatchString(text) {
		return "save"
	}
	if !deliveryTopic.MatchString(text) {
		return ""
	}
	if unclearDeliveryIntent(last.Content) || !deliveryRequest.MatchString(text) || !deliveryAction.MatchString(text) || strings.Contains(text, "梳理") || strings.Contains(text, "整理") {
		return "ask"
	}
	choice := ""
	for _, rule := range []struct {
		words []string
		id    string
	}{
		{[]string{"产品方案", "原型"}, repo.DeliveryProductID},
		{[]string{"技术方案", "架构方案"}, repo.DeliveryArchitectureID},
		{[]string{"只开发", "单独开发", "仅开发", "帮我开发", "只做开发", "仅做开发", "单独做开发"}, repo.DeliveryDevelopmentID},
		{[]string{"测试"}, repo.DeliveryTestingTemplateID},
		{[]string{"验收"}, repo.DeliveryAcceptanceID},
		{[]string{"实现", "完整交付"}, repo.GenericFullDeliveryWorkflowID},
	} {
		for _, word := range rule.words {
			if strings.Contains(text, word) {
				if choice != "" && choice != rule.id {
					return "ask"
				}
				choice = rule.id
			}
		}
	}
	if choice == "" {
		return "ask"
	}
	return choice
}

func deliveryWorkflow(id string) bool {
	return id == repo.GenericFullDeliveryWorkflowID || repo.IsDeliveryStage(id)
}

// Inspect a proposed operation even when its workflow is implicit. This
// keeps an assistant in auto mode from bypassing the confirmation card.
func (h *assistantHandlers) deliveryTarget(tool, id string, body map[string]any) string {
	switch tool {
	case "issues_dispatch", "issues_save", "runs_start":
	default:
		return ""
	}
	if tool == "issues_save" {
		// Match the effective update used by automatic writes, including inherited bindings.
		merged := body
		if h != nil && h.deps != nil {
			merged, _ = h.mergeIssueSaveBody(body, map[string]string{"id": id}).(map[string]any)
		}
		var issue domain.Issue
		raw, _ := json.Marshal(merged)
		if json.Unmarshal(raw, &issue) == nil {
			for _, binding := range issue.SOPBindings {
				if deliveryWorkflow(binding.WorkflowID) {
					return binding.WorkflowID
				}
			}
		}
		return assistantPathValue(merged, "workflowId")
	}
	if selected := assistantPathValue(body, "workflowId"); selected != "" {
		return selected
	}
	if tool != "issues_dispatch" || h.deps == nil || h.repo == nil {
		return ""
	}
	issue, ok := h.repo.Issue(id)
	if !ok || issue.WithoutSOP() {
		return ""
	}
	project, _ := h.repo.Project(issue.ProjectID)
	if module, err := resolveBusinessModule(project, issue, assistantPathValue(body, "clarification")); err == nil && module != nil && len(module.RepositoryIDs) > 0 {
		if err := applyBusinessModule(&issue, module); err != nil {
			return ""
		}
	}
	return selectedIssueWorkflow(h.repo, project, issue, "")
}

// Both the structured tool and the legacy JSON reply go through the same
// check. Confirming a save never authorizes dispatch in that turn.
func (h *assistantHandlers) vetDeliveryDraft(session *AgentToolSession, reply *assistantReply) (bool, error) {
	if session == nil || session.sopDesigner() || len(reply.Drafts) == 0 {
		return false, nil
	}
	limit := deliveryRequestLimit(session.turnMessages)
	if limit == "ask" {
		return true, errors.New("本轮只对话，请先确认需求、是否需要执行以及执行到哪一步，不提交写入草稿")
	}
	d := &reply.Drafts[0]
	var body map[string]any
	_ = json.Unmarshal(d.Body, &body)
	if body == nil {
		body = map[string]any{}
	}
	selected := assistantPathValue(body, "workflowId")
	if limit == "" {
		selected = h.deliveryTarget(d.Tool, assistantPathValue(d.Path, "id"), body)
		if !deliveryWorkflow(selected) {
			return false, nil
		}
		// An explicit follow-up may continue a saved binding, never upgrade
		// a plan into a full delivery on the strength of a receipt alone.
		if len(session.turnMessages) == 0 {
			return false, nil
		}
		last := session.turnMessages[len(session.turnMessages)-1]
		if last.Role != "user" || last.Trigger != "" || unclearDeliveryIntent(last.Content) {
			return true, errors.New("请先确认是否要执行所选流程")
		}
		if !h.sopRequested(session.ProjectID, []assistantMessage{last}) && !strings.Contains(last.Content, "派发") && !strings.Contains(last.Content, "运行") && !strings.Contains(last.Content, "执行") {
			return true, errors.New("请先确认要执行的阶段，不能默认开始完整交付")
		}
		limit = selected
	}
	if len(reply.Drafts) != 1 || (d.Tool != "issues_dispatch" && d.Tool != "issues_save") {
		return true, errors.New("请只提交一张真实需求保存或派发确认卡，不要直接启动或附加操作")
	}
	if pid, _ := body["projectId"].(string); session.ProjectID == "" || pid != "" && pid != session.ProjectID {
		return true, errors.New("请先确认当前项目")
	}
	d.Saved, d.Auto = false, false
	d.Proposal = nil
	if limit == "save" {
		if d.Tool != "issues_save" {
			return true, errors.New("用户只要求保存，不要派发")
		}
		body["autoDispatch"] = false
		// A save-only update must leave the existing selection untouched;
		// mergeIssueSaveBody will supply it from the stored issue.
		for _, key := range []string{"workflowId", "sopBindings", "playbookId", "sopMode"} {
			delete(body, key)
		}
		if assistantPathValue(body, "id") == "" && assistantPathValue(d.Path, "id") == "" {
			body["sopMode"] = domain.IssueSOPNone
		}
		d.Body, _ = json.Marshal(body)
		return true, nil
	}
	if selected != "" && selected != limit {
		return true, errors.New("所提流程与用户要求的交付范围不一致，请先澄清，不能扩大执行范围")
	}
	if history := proposalHistory(session.turnMessages); history.Muted || history.Declined[limit] != "" {
		return true, errors.New("用户已拒绝自动建议，请先询问并由用户明确选择 LOOP")
	}
	project, ok := h.repo.Project(session.ProjectID)
	if !ok {
		return true, errors.New("请先确认当前项目")
	}
	wf, ok := h.repo.GenericWorkflowByID(limit)
	if !ok || wf.Disabled || wf.Status != "published" {
		return true, errors.New("所需流程不可用，请先确认，不能替换为其他流程")
	}
	issueID := assistantPathValue(d.Path, "id")
	linked := session.IssueID
	if conv, found := h.repo.AssistantSession(session.ChatOwnerID, session.ChatSessionID); found && conv.IssueID != "" {
		linked = conv.IssueID
	}
	manual := ""
	for _, ref := range lastMessageReferences(session.turnMessages) {
		if ref.Type == "sop" || ref.Type == "issue" {
			if ref.Missing || ref.ProjectID != "" && ref.ProjectID != project.ID {
				return true, errors.New("请重新选择当前项目可用的需求或流程")
			}
		}
		if ref.Type == "sop" {
			if ref.ID != limit {
				return true, errors.New("手选 LOOP 与请求不一致，请确认选择")
			}
			manual = ref.ID
		}
		if ref.Type == "issue" && ref.ID != issueID {
			return true, errors.New("请确认本次操作对应的需求")
		}
	}
	if linked != "" && linked != issueID {
		return true, errors.New("本会话已有关联需求，请确认后再派发")
	}
	var issue domain.Issue
	if d.Tool == "issues_save" {
		if selected == "" {
			return true, errors.New("请用 workflows_list 核对已确认的交付范围，在 issues_save 的 body.workflowId 填写对应流程 ID，无法确定时先询问用户")
		}
		if len(session.turnMessages) == 1 && len(session.turnMessages[0].Attachments) == 0 && deliveryBare.MatchString(strings.Join(strings.Fields(session.turnMessages[0].Content), "")) {
			return true, errors.New("请先提供具体需求或关联已有需求，不能只凭阶段名称创建需求")
		}
		switch {
		case json.Unmarshal(d.Body, &issue) != nil:
			return true, errors.New("issues_save 的 body 格式不符，请用 workbench_tool_schema 核对字段类型后重提")
		case issue.ID != "" || issueID != "":
			return true, errors.New("新建需求由平台生成 ID，请勿填写 body.id 或 path.id。已有需求请先核对绑定，确认派发时另提 issues_dispatch 草稿")
		case strings.TrimSpace(issue.Title) == "":
			return true, errors.New("请在 issues_save 的 body.title 填写用户确认的需求标题")
		case strings.TrimSpace(issue.Description) == "":
			return true, errors.New("请在 issues_save 的 body.description 填写用户确认的需求说明")
		case issue.AutoDispatch:
			return true, errors.New("请将 issues_save 的 body.autoDispatch 设为 false，保存后另行确认派发")
		}
		defaults := project.EffectiveSOPBindings()
		conflicts := func(id string) bool { return id != "" && id != repo.GenericFullDeliveryWorkflowID && id != limit }
		if manual == "" && (conflicts(project.WorkflowID) || len(defaults) > 1 || len(defaults) == 1 && conflicts(defaults[0].WorkflowID)) {
			return true, errors.New("项目已有其他默认流程，请先确认使用哪个流程")
		}
		body["autoDispatch"] = false
	} else {
		issue, ok = h.repo.Issue(issueID)
		if !ok || issue.ProjectID != project.ID {
			return true, errors.New("请先保存并确认本项目的真实需求")
		}
		if history := proposalHistory(session.turnMessages); history.Declined[issueID] != "" {
			return true, errors.New("用户已拒绝该需求的派发建议")
		}
	}
	bindings := domain.ResolveSOPBindings(issue, project)
	wrongBinding := len(bindings) > 1 || len(bindings) == 1 && bindings[0].WorkflowID != limit || issue.WorkflowID != "" && issue.WorkflowID != limit
	if issue.WithoutSOP() || !domain.IsRequirementWorkItem(issue) || issue.Kind != "" && issue.Kind != "requirement" || wrongBinding {
		return true, errors.New("需求已选择其他流程、无流程、组合或缺陷处理方式，请先确认，不要自动换绑")
	}
	clarification, _ := body["clarification"].(string)
	module, err := resolveBusinessModule(project, issue, clarification)
	if err != nil {
		return true, err
	}
	if module != nil && module.WorkflowID != "" && module.WorkflowID != limit {
		return true, errors.New("业务模块流程与本次请求不一致，请先确认")
	}
	body["workflowId"] = limit
	d.Body, _ = json.Marshal(body)
	return true, nil
}
