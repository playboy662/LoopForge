package domain

import (
	"fmt"
	"strings"
	"time"
)

// AssistantDefaults applies to new selections made with the user's own credentials.
type AssistantDefaults struct {
	Executor string `json:"executor,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	Approval string `json:"approval,omitempty"`
}

// ValidateCLIModelID checks the literal model identifier accepted by CLI settings.
func ValidateCLIModelID(id string) error {
	const maxCLIModelIDLen = 128
	if id == "" {
		return fmt.Errorf("模型 ID 不能为空")
	}
	if len(id) > maxCLIModelIDLen {
		return fmt.Errorf("模型 ID 长度不能超过 %d 个字符", maxCLIModelIDLen)
	}
	for _, r := range id {
		if r <= ' ' || r == 0x7f || r == '"' || r == '\'' || r == '`' || r == '\\' {
			return fmt.Errorf("模型 ID %q 不能包含空格、引号、反斜杠或控制字符", id)
		}
	}
	return nil
}

// Built-in guidance is server-only and never part of a preference payload.
const (
	AssistantRuleScope           = "先确认当前项目、交付目标和所处阶段。答疑、查状态、打开已有原型或局部小改直接处理，不启动整套流程。用户说“继续”或“最新版”时，先核对关联需求、运行、当前节点和产物版本。已有运行就从原处接续，运行中不重复派发，等待时说明谁还需要确认什么。多个版本无法判断时先问清。"
	AssistantRuleRole            = "开启主动派角色时，独立评审、专项测试和高风险改动复核优先匹配当前项目可用的对应角色。交代范围、依据、验收标准和预期证据，核对返回结果。已有节点负责的工作不要另派。"
	AssistantRuleLoop            = "开启主动走 LOOP 时，多阶段交付优先匹配当前项目已发布且可用的流程。按入口条件、目标产物和当前阶段选择。没有合适流程时给出可执行的下一步，多个候选会影响交付时请用户选择。缺关键材料时列出缺项和影响，先做不依赖它们的工作。"
	AssistantRulePrototype       = "产品与原型阶段，保留原件，核对需求版本、业务规则、异常分支和动作权限。按验收项记录本版可复现的交互结果，区分仅能进入页面、已验证和未覆盖。说明验证环境与替代验证的局限。待审稿标明待审，只有指定人员确认后才能按流程冻结或进入下一阶段。"
	AssistantRuleDevelopment     = "技术评审和开发以已确认的范围为准。核对仓库与分支、接口和数据变更、关联影响、测试环境与回滚办法。需联调时确认隔离数据和授权条件。按当前审批模式推进，遇人工关口停下等有权人员决定，不代批、不跳关。"
	AssistantRuleEvidence        = "失败时先定位首个失败节点，区分脚本或环境异常、实现缺口和证据不足。说明影响、修复办法和复验范围，保留原记录，具备条件并获授权后再重试。返工后对照未通过项补证并回归受影响路径，未完成就如实标明。"
	AssistantRuleDelivery        = "项目使用 GitLab 且已授权交付时，核对目标分支、实际提交、合并请求和流水线结果。分开说明已实现、已验证、已合并和已部署的状态，提供可核查的产物或记录，注明剩余风险。"
	AssistantRuleMemory          = "开启跨会话记忆时，只记本人长期偏好和已确认的稳定约定。项目约定限定在所属项目，无法隔离时不写入通用记忆。不记凭据、个人敏感信息、业务原文或临时状态。更新前核对已有内容，保留无关条目，同一范围以最新明确更正为准，冲突不明先询问。"
	DefaultAssistantInstructions = AssistantRuleScope + "\n" + AssistantRuleRole + "\n" + AssistantRuleLoop + "\n" + AssistantRulePrototype + "\n" + AssistantRuleDevelopment + "\n" + AssistantRuleEvidence + "\n" + AssistantRuleDelivery + "\n" + AssistantRuleMemory
)

// AssistantPreferencesMemoryMax caps what Main Bot remembers across conversations.
const AssistantPreferencesMemoryMax = 4000

// AssistantPreferencesSkillsMax caps the skills bound to Main Bot.
const AssistantPreferencesSkillsMax = 20

// Approval review modes for "帮我批准".
const (
	ApprovalReviewModeFollow = "follow"
	ApprovalReviewModeCLI    = "cli"
	ApprovalReviewModeAPI    = "api"
)

// ApprovalReviewAPIConfig stores an optional standalone HTTP API configuration
// used solely for "帮我批准" AI review without requiring a configured CLI.
type ApprovalReviewAPIConfig struct {
	Protocol         string `json:"protocol,omitempty"`
	BaseURL          string `json:"baseUrl,omitempty"`
	Model            string `json:"model,omitempty"`
	APIKey           string `json:"apiKey,omitempty"`
	APIKeyConfigured bool   `json:"apiKeyConfigured,omitempty"`
	APIKeyClear      bool   `json:"apiKeyClear,omitempty"`
}

// AssistantPreferences is how one user wants Main Bot to work: whether it
// hands work to roles and LOOPs more readily (on by default), extra rules
// added to every turn, and optional "帮我批准" review model settings.
// SteerOnSend interrupts a running reply when sending a message; the default
// queues it until the reply finishes. WorkspaceDriver is the sandbox driver
// Main Bot prefers for conversation workspaces it opens. An empty value leaves
// the choice to the agent. Skills are bound to Main Bot in every conversation
// they are visible in. With MemoryEnabled, Memory joins every turn and Main
// Bot may rewrite it.
type AssistantPreferences struct {
	ProactiveRoles      bool                     `json:"proactiveRoles"`
	ProactiveSOPs       bool                     `json:"proactiveSops"`
	SteerOnSend         bool                     `json:"steerOnSend"`
	WorkspaceDriver     string                   `json:"workspaceDriver"`
	Instructions        string                   `json:"-"`
	Skills              []string                 `json:"skills"`
	MemoryEnabled       bool                     `json:"memoryEnabled"`
	Memory              string                   `json:"memory"`
	ApprovalReviewMode  string                   `json:"approvalReviewMode,omitempty"`
	ApprovalReviewModel string                   `json:"approvalReviewModel,omitempty"`
	ApprovalReviewAPI   *ApprovalReviewAPIConfig `json:"approvalReviewApi,omitempty"`
	UpdatedAt           time.Time                `json:"updatedAt,omitempty"`
}

// EffectiveApprovalReviewMode returns the normalized review mode, preserving
// backward compatibility when ApprovalReviewModel was saved without a mode.
func (p AssistantPreferences) EffectiveApprovalReviewMode() string {
	switch strings.TrimSpace(p.ApprovalReviewMode) {
	case ApprovalReviewModeFollow, ApprovalReviewModeCLI, ApprovalReviewModeAPI:
		return strings.TrimSpace(p.ApprovalReviewMode)
	}
	if strings.TrimSpace(p.ApprovalReviewModel) != "" {
		return ApprovalReviewModeCLI
	}
	return ApprovalReviewModeFollow
}

// Sanitized returns a copy safe to send in API responses: the raw custom
// review API key is stripped and replaced with APIKeyConfigured.
func (p AssistantPreferences) Sanitized() AssistantPreferences {
	out := p
	out.ApprovalReviewMode = p.EffectiveApprovalReviewMode()
	if p.ApprovalReviewAPI != nil {
		cp := *p.ApprovalReviewAPI
		cp.APIKeyConfigured = strings.TrimSpace(cp.APIKey) != "" || cp.APIKeyConfigured
		cp.APIKey = ""
		cp.APIKeyClear = false
		out.ApprovalReviewAPI = &cp
	}
	return out
}

// ValidAssistantWorkspaceDriver accepts the drivers a conversation workspace
// can prefer, and empty for no preference.
func ValidAssistantWorkspaceDriver(driver string) bool {
	switch driver {
	case "", SandboxDriverDocker, SandboxDriverNative:
		return true
	}
	return false
}
