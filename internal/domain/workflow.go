package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type VerificationGate struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Mode      string   `json:"mode"`            // command, manual, mr
	Stage     string   `json:"stage,omitempty"` // after_execution, before_publish
	Commands  []string `json:"commands,omitempty"`
	Required  bool     `json:"required"`
	OnFailure string   `json:"onFailure,omitempty"` // loop, reject, fail, human
	// ExecutionScope is required for command gates: run or repositories.
	ExecutionScope string `json:"executionScope,omitempty"`
	ScriptLanguage string `json:"scriptLanguage,omitempty"` // command gates default to shell
}

type Position struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

const WorkflowNodeDefectIssue = "defect_issue"

type WorkflowArtifactRef struct {
	NodeID string `json:"nodeId"`
	Name   string `json:"name"`
}

type DefectIssueConfig struct {
	Routing WorkflowArtifactRef `json:"routing"`
	Defects WorkflowArtifactRef `json:"defects"`
}

// WorkflowRequirement declares an external capability a LOOP needs before it can
// deliver end to end. Studio renders the list as a preflight checklist when a
// project adopts a template, so a missing Git Token or tracker MCP config
// surfaces before the first run instead of failing in the middle of a pipeline.
type WorkflowRequirement struct {
	Key    string `json:"key"`              // stable id: gongfeng-git-token, gongfeng-mcp
	NodeID string `json:"nodeId,omitempty"` // node that depends on the capability
	Label  string `json:"label"`
	Hint   string `json:"hint,omitempty"`
	Setup  string `json:"setup,omitempty"` // settings (personal credentials) | mcp (MCP management)
}

// CodexToolLimits narrows project grants for a node. Preserve an explicit
// empty object across workflow and run JSON round trips. Only omission inherits.
type CodexToolLimits map[string][]string

func (limits *CodexToolLimits) UnmarshalJSON(raw []byte) error {
	var supplied map[string][]string
	if err := json.Unmarshal(raw, &supplied); err != nil {
		return err
	}
	if supplied == nil {
		supplied = map[string][]string{}
	}
	*limits = supplied
	return nil
}

type WorkflowNode struct {
	// ConversationResult returns selected originals to the initiating chat. It
	// changes presentation only; it never approves or schedules a step.
	ConversationResult *ConversationResultConfig `json:"conversationResult,omitempty"`
	// WorkspaceExecution replaces this node's executable payload only when
	// repository policy admits a run without any repository binding.
	WorkspaceExecution *WorkspaceExecution `json:"workspaceExecution,omitempty"`
	// ReviewDocuments selects ordered producer originals for display. Omission
	// uses the ordinary card; paths are resolved only from declared outputs.
	ReviewDocuments []WorkflowArtifactRef `json:"reviewDocuments,omitempty"`
	// ReviewEvidence participates in the approval digest and input binding,
	// while remaining hidden from a reviewer who only has approval access.
	ReviewEvidence     []WorkflowArtifactRef `json:"reviewEvidence,omitempty"`
	ReviewSource       string                `json:"reviewSource,omitempty"`
	CodexReadOnlyTools CodexToolLimits       `json:"codexReadOnlyTools,omitzero"`

	KnowledgeRefs []KnowledgeRef `json:"knowledgeRefs,omitempty"`
	// TaskPrompt is what an approval node asks its approver to check
	// (「需要确认什么」). Role nodes take their whole brief from the role's
	// prompt; the field is not read for them.
	TaskPrompt string `json:"taskPrompt,omitempty"`
	// Approvers restricts who may decide an approval node.
	Approvers *NodeApprovers `json:"approvers,omitempty"`
	// RequireApprovers keeps a configured gate disabled until its project
	// explicitly designates users or roles. Omission keeps ordinary approvals.
	RequireApprovers bool `json:"requireApprovers,omitempty"`
	// NodePrompt adds execution-specific instructions after the bound role
	// prompt. Approval nodes keep using TaskPrompt for their human question.
	NodePrompt   string             `json:"nodePrompt,omitempty"`
	RequestedBy  string             `json:"requestedBy,omitempty"`
	RequestID    string             `json:"requestId,omitempty"`
	ClaimedFiles []string           `json:"claimedFiles,omitempty"`
	PlanItemID   string             `json:"planItemId,omitempty"`
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	Type         string             `json:"type"` // agent, script, approval, sop, defect_issue
	DefectIssue  *DefectIssueConfig `json:"defectIssue,omitempty"`
	// MetricStage explicitly assigns this node's execution time to a Loop phase.
	// Empty means a legacy workflow without a classification; "none" opts out.
	MetricStage string `json:"metricStage,omitempty"` // clarification, development, testing, none
	AgentID     string `json:"agentId,omitempty"`
	ExecutorID  string `json:"executorId,omitempty"`
	// ExecutionRunnerID binds this step to a project-shared machine and
	// overrides its role's binding.
	ExecutionRunnerID string `json:"executionRunnerId,omitempty"`
	// SOPWorkflowID is the referenced workflow when Type is "sop".
	SOPWorkflowID string `json:"sopWorkflowId,omitempty"`
	// RunOnWorkspaceRebuild replays this script when restoring an already-used environment.
	RunOnWorkspaceRebuild bool `json:"runOnWorkspaceRebuild,omitempty"`
	// RequireExecution forbids manually passing this script after failure or
	// pause. Omission preserves the ordinary workflow recovery controls.
	RequireExecution bool   `json:"requireExecution,omitempty"`
	ScriptLanguage   string `json:"scriptLanguage,omitempty"` // shell, python
	Script           string `json:"script,omitempty"`
	// CredentialEnv requests platform-managed credentials as environment
	// variables for script and verification commands.
	CredentialEnv   map[string]string  `json:"credentialEnv,omitempty"`
	ExecutionScope  string             `json:"executionScope,omitempty"` // run, repositories; empty = run
	Command         string             `json:"command,omitempty"`        // legacy command-node payload
	ArtifactOutputs []ArtifactContract `json:"artifactOutputs,omitempty"`
	GitWrite        *WorkflowGitWrite  `json:"gitWrite,omitempty"`
	// PrototypeArtifact opts this agent node into isolated, offline interaction
	// with one declared HTML output. Names and paths remain workflow data.
	PrototypeArtifact string `json:"prototypeArtifact,omitempty"`
	JoinRule          string `json:"joinRule,omitempty"`
	DefaultTarget     string `json:"defaultTarget,omitempty"`
	RejectTo          string `json:"rejectTo,omitempty"`
	// RequireRejectReason makes a human rejection require explicit feedback.
	RequireRejectReason bool `json:"requireRejectReason,omitempty"`
	// RetainEnvironment keeps the live workspace until this approval is decided.
	RetainEnvironment bool               `json:"retainEnvironment,omitempty"`
	OnFailure         string             `json:"onFailure,omitempty"`     // fail, reject
	RetryStrategy     string             `json:"retryStrategy,omitempty"` // targeted_fix, full_redo
	CarryOver         []string           `json:"carryOver,omitempty"`
	MaxAttempts       int                `json:"maxAttempts"`
	MaxReworks        int                `json:"maxReworks"`
	Notifications     []NodeNotification `json:"notifications,omitempty"`
	// NotificationMentions are who this node's failure and waiting reminders
	// @ through a WeCom group webhook; nil keeps the LOOP notification's members.
	NotificationMentions *BotMentions `json:"notificationMentions,omitempty"`
	Position             Position     `json:"position"`
}

// ValidateWorkflowRunnerBindings limits machine bindings to executable project nodes.
func ValidateWorkflowRunnerBindings(wf WorkflowDefinition) error {
	for _, node := range wf.Nodes {
		if strings.TrimSpace(node.ExecutionRunnerID) == "" {
			continue
		}
		if wf.Generic || strings.TrimSpace(wf.ProjectID) == "" {
			return fmt.Errorf("请在项目 LOOP 中绑定执行机器")
		}
		switch node.Type {
		case "agent", "script", "command", "sop":
		default:
			return fmt.Errorf("步骤「%s」不能绑定执行机器", node.Name)
		}
	}
	return nil
}

// ValidateWorkflowMetricStages prevents silently dropping a mistyped stage.
func ValidateWorkflowMetricStages(workflow WorkflowDefinition) error {
	for _, node := range workflow.Nodes {
		switch node.MetricStage {
		case "", "clarification", "development", "testing", "none":
		default:
			return fmt.Errorf("workflow node %q has unsupported metricStage %q", node.ID, node.MetricStage)
		}
	}
	return nil
}

// ArtifactContract is the declared output contract of a workflow node. Paths are
// relative to the node workspace; Markdown is the default interchange format.
type ArtifactContract struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	MediaType string `json:"mediaType,omitempty"`
	Required  bool   `json:"required"`
}

// ReviewDocumentOutputs resolves a frozen template selection, never a caller
// supplied path. Only unique outputs from dependency ancestors may be shown.
func ReviewDocumentOutputs(wf WorkflowDefinition, gate WorkflowNode) ([]ArtifactContract, error) {
	return reviewArtifactOutputs(wf, gate, gate.ReviewDocuments, true)
}

func ReviewEvidenceOutputs(wf WorkflowDefinition, gate WorkflowNode) ([]ArtifactContract, error) {
	return reviewArtifactOutputs(wf, gate, gate.ReviewEvidence, false)
}

func reviewArtifactOutputs(wf WorkflowDefinition, gate WorkflowNode, references []WorkflowArtifactRef, visible bool) ([]ArtifactContract, error) {
	if len(references) == 0 {
		return nil, nil
	}
	invalid := func() ([]ArtifactContract, error) {
		return nil, fmt.Errorf("审核节点 %q 的展示原件必须引用上游节点唯一声明的文档输出", gate.ID)
	}
	if gate.Type != "approval" || gate.ReviewSource == "" || len(gate.ReviewDocuments)+len(gate.ReviewEvidence) > 32 || !visible && len(gate.ReviewDocuments) == 0 {
		return invalid()
	}
	nodes := make(map[string]WorkflowNode, len(wf.Nodes))
	for _, n := range wf.Nodes {
		if _, exists := nodes[n.ID]; exists {
			return invalid()
		}
		nodes[n.ID] = n
	}
	upstream := map[string]bool{gate.ID: true}
	queue := []string{gate.ID}
	for i := 0; i < len(queue); i++ {
		for _, edge := range wf.Edges {
			if edge.Target == queue[i] && !upstream[edge.Source] {
				upstream[edge.Source] = true
				queue = append(queue, edge.Source)
			}
		}
	}
	if !upstream[gate.ReviewSource] {
		return invalid()
	}
	seen := map[WorkflowArtifactRef]bool{}
	paths := map[string]bool{}
	var outputs []ArtifactContract
	for _, ref := range references {
		n, ok := nodes[ref.NodeID]
		if !ok || ref.NodeID == gate.ID || !upstream[ref.NodeID] || ref.Name == "" || seen[ref] || n.ExecutionScope == "repositories" {
			return invalid()
		}
		seen[ref] = true
		var matches []ArtifactContract
		for _, output := range n.ArtifactOutputs {
			if output.Name == ref.Name {
				matches = append(matches, output)
			}
		}
		if len(matches) != 1 {
			return invalid()
		}
		output := matches[0]
		if !visible {
			for _, public := range gate.ReviewDocuments {
				for _, declared := range nodes[public.NodeID].ArtifactOutputs {
					if public == ref || declared.Name == public.Name && declared.Path == output.Path {
						return invalid()
					}
				}
			}
		}
		if !SafeWorkspaceRelPath(output.Path) || strings.ContainsAny(output.Path, ":\x00\r\n*?[") || len(output.Path) > 450 || paths[output.Path] ||
			visible && !ReviewDocumentType(output.Path, output.MediaType) {
			return invalid()
		}
		paths[output.Path] = true
		for _, other := range n.ArtifactOutputs {
			if other.Name != ref.Name && other.Path == output.Path {
				return invalid()
			}
		}
		outputs = append(outputs, output)
	}
	return outputs, nil
}

func ReviewDocumentType(path, media string) bool {
	return strings.HasSuffix(path, ".md") && media == "text/markdown" ||
		(strings.HasSuffix(path, ".sql") || strings.HasSuffix(path, ".txt")) && media == "text/plain" ||
		strings.HasSuffix(path, ".html") && media == "text/html" ||
		strings.HasSuffix(path, ".json") && media == "application/json"
}

func ValidateWorkflowReviewDocuments(wf WorkflowDefinition) error {
	if err := ValidateWorkflowConversationResults(wf); err != nil {
		return err
	}
	sources := map[string]bool{}
	for _, node := range wf.Nodes {
		if _, err := ReviewDocumentOutputs(wf, node); err != nil {
			return err
		}
		if _, err := ReviewEvidenceOutputs(wf, node); err != nil {
			return err
		}
		for _, hidden := range node.ReviewEvidence {
			for _, visible := range node.ReviewDocuments {
				if hidden == visible {
					return fmt.Errorf("审核节点 %q 的同一原件不能同时作为展示文档和内部证据", node.ID)
				}
			}
		}
		if len(node.ReviewDocuments) > 0 {
			if sources[node.ReviewSource] {
				return fmt.Errorf("审核收件节点 %q 只能绑定一个原件审批，请为不同审批使用独立收件节点", node.ReviewSource)
			}
			sources[node.ReviewSource] = true
		}
	}
	return nil
}

type WorkflowEdge struct {
	ID        string             `json:"id"`
	Source    string             `json:"source"`
	Target    string             `json:"target"`
	When      string             `json:"when"` // success
	Condition *WorkflowCondition `json:"condition,omitempty"`
}

// WorkflowCondition is intentionally declarative; it is not an expression language.
type WorkflowCondition struct {
	Type     string          `json:"type"` // route, artifact
	Values   []string        `json:"values,omitempty"`
	Artifact string          `json:"artifact,omitempty"` // declared artifact name
	Pointer  string          `json:"pointer,omitempty"`  // JSON Pointer
	Equals   json.RawMessage `json:"equals,omitempty"`
}

// DefinitionRevision is an immutable snapshot of a workflow or agent so
// operators can diff and restore a previous version.
type DefinitionRevision struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"` // workflow, agent
	EntityID  string          `json:"entityId"`
	Version   int             `json:"version"`
	Revision  int             `json:"revision"`
	Name      string          `json:"name"`
	Summary   string          `json:"summary,omitempty"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"createdAt"`
}

// SOPCheckpoint is frozen in the run JSON, never in a catalog definition.
type SOPCheckpoint struct {
	Workflow WorkflowDefinition  `json:"workflow"`
	Nodes    map[string]*NodeRun `json:"nodes"`
}
type GroupTaskHistory struct {
	Node  WorkflowNode `json:"node"`
	State NodeRun      `json:"state"`
}

// GroupSOPHandoff points at immutable, archived context for resumed LOOP nodes.
// It belongs to a run snapshot, never to the catalog template.
type GroupSOPHandoff struct {
	ID                   string    `json:"id"`
	NodeID               string    `json:"nodeId"`
	SummaryPath          string    `json:"summaryPath"`
	TranscriptPath       string    `json:"transcriptPath"`
	SummaryArtifactID    string    `json:"summaryArtifactId"`
	TranscriptArtifactID string    `json:"transcriptArtifactId"`
	CreatedAt            time.Time `json:"createdAt"`
}

type WorkflowSharing struct {
	By string    `json:"by,omitempty"`
	At time.Time `json:"at"`
}

type WorkflowDefinition struct {
	Inputs     []WorkflowInput    `json:"inputs,omitempty"`
	CopyOrigin *CatalogCopyOrigin `json:"copyOrigin,omitempty"`
	// BuiltinOrigin identifies an installed bundle or its private project copy.
	// Catalog writes preserve this provenance; it is not an authorization grant.
	BuiltinOrigin     *BuiltinOrigin        `json:"builtinOrigin,omitempty"`
	GroupSOPHandoff   *GroupSOPHandoff      `json:"groupSopHandoff,omitempty"`
	GroupCompletion   *GroupCompletion      `json:"groupCompletion,omitempty"`
	GroupMembers      []string              `json:"groupMembers,omitempty"`
	SOPCheckpoint     *SOPCheckpoint        `json:"sopCheckpoint,omitempty"`
	GroupHistory      []GroupTaskHistory    `json:"groupHistory,omitempty"`
	GroupPlan         []GroupPlanItem       `json:"groupPlan,omitempty"`
	CollaborationMode string                `json:"collaborationMode,omitempty"`
	TaskTitle         string                `json:"taskTitle,omitempty"`
	Notifications     []NotificationBinding `json:"notifications,omitempty"` // LOOP completion reports
	ID                string                `json:"id"`
	Name              string                `json:"name"`
	Version           int                   `json:"version"`
	Revision          int                   `json:"revision"`
	PublishedRevision int                   `json:"publishedRevision,omitempty"`
	Status            string                `json:"status"` // draft, published, archived
	Disabled          bool                  `json:"disabled,omitempty"`
	ProjectID         string                `json:"projectId,omitempty"`
	Shared            bool                  `json:"shared,omitempty"`
	Sharing           *WorkflowSharing      `json:"sharing,omitempty"`
	Owner             string                `json:"owner,omitempty"`
	Tags              []string              `json:"tags,omitempty"`
	Description       string                `json:"description"`
	// RequiresIssue routes execution through a saved requirement and its
	// confirmation/preflight path. ExecutionSummary is display text only.
	RequiresIssue    bool   `json:"requiresIssue,omitempty"`
	ExecutionSummary string `json:"executionSummary,omitempty"`
	// Empty preserves the platform's existing repository behavior.
	RepositoryPolicy                  string `json:"repositoryPolicy,omitempty"` // required, optional, none
	RepositoryReadOnly                bool   `json:"repositoryReadOnly,omitempty"`
	RequirePrivateProjectDependencies bool   `json:"requirePrivateProjectDependencies,omitempty"`
	SandboxProfileID                  string `json:"sandboxProfileId"`
	// AutoSelectSandbox resolves a sandbox for each new run in its target project.
	AutoSelectSandbox bool `json:"autoSelectSandbox,omitempty"`
	// BrowserVerification opts LOOP agents into preparing the built-in browser.
	BrowserVerification bool `json:"browserVerification,omitempty"`

	ProjectCredentialIDs []string `json:"projectCredentialIds,omitempty"`
	// MetricCategory 是受控的统计标签（需求开发/Bug 修复/…），用于交付指标归类。
	// Run 创建时随 WorkflowSnapshot 冻结，历史执行不受后续编辑影响。
	MetricCategory string `json:"metricCategory,omitempty"`
	// SOPLane 是受控的角色链标签（产品/前端/后端/修复），一条需求上可并列多条。
	// 和 MetricCategory 正交：category 回答「需求还是 Bug」，lane 回答「哪条角色链」。
	SOPLane string `json:"sopLane,omitempty"`
	Generic bool   `json:"generic,omitempty"`
	// SourceTemplateVersion records the platform version at copy time. Older
	// copies only have the generic-source tag and leave the version unset.
	SourceTemplateVersion int                   `json:"sourceTemplateVersion,omitempty"`
	Requirements          []WorkflowRequirement `json:"requirements,omitempty"`
	// SandboxSnapshot is populated only on Run.WorkflowSnapshot. It freezes
	// the resolved profile plus Dockerfile/environment payload so retries can
	// reconstruct the original environment after catalog definitions change.
	SandboxSnapshot *RunnerSandboxSpec `json:"sandboxSnapshot,omitempty"`
	// Preview is the optional frontend delivery contract. It is frozen into
	// the run snapshot so later LOOP edits cannot change an in-flight archive.
	Preview   *PreviewContract `json:"preview,omitempty"`
	Nodes     []WorkflowNode   `json:"nodes"`
	Edges     []WorkflowEdge   `json:"edges"`
	CreatedAt time.Time        `json:"createdAt"`
	UpdatedAt time.Time        `json:"updatedAt"`
	// ExecutorDefaults is populated on a run snapshot for roles
	// that inherit the responsible user's executor. An empty entry defers
	// selection until the role starts on the bound machine.
	ExecutorDefaults map[string]AssistantDefaults `json:"executorDefaults,omitempty"`
	// RoutingRoleFingerprints records the role definitions of artifact-routing
	// nodes when a Run starts or explicitly refreshes its SOP.
	RoutingRoleFingerprints map[string]string `json:"routingRoleFingerprints,omitempty"`
}

type BuiltinOrigin struct {
	Bundle string `json:"bundle"`
	Source string `json:"source"`
	Group  string `json:"group,omitempty"`
}

// UnmarshalJSON migrates the pre-workflow-sandbox shape while the legacy node
// field is still visible. Conflicting node profiles cannot describe one shared
// workflow sandbox and are rejected instead of being silently guessed.
func (w *WorkflowDefinition) UnmarshalJSON(raw []byte) error {
	type workflowAlias WorkflowDefinition
	type legacyNode struct {
		WorkflowNode
		SandboxProfileID      string `json:"sandboxProfileId,omitempty"`
		RunOnWorkspaceRebuild *bool  `json:"runOnWorkspaceRebuild,omitempty"`
		LegacyPreparation     string `json:"workspacePreparation,omitempty"`
	}
	var value struct {
		workflowAlias
		Nodes []legacyNode `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	*w = WorkflowDefinition(value.workflowAlias)
	w.Nodes = make([]WorkflowNode, len(value.Nodes))
	legacyProfile := ""
	for i, node := range value.Nodes {
		w.Nodes[i] = node.WorkflowNode
		if node.RunOnWorkspaceRebuild != nil {
			w.Nodes[i].RunOnWorkspaceRebuild = *node.RunOnWorkspaceRebuild
		} else if node.LegacyPreparation == "environment" || node.LegacyPreparation == "code" {
			// Read earlier local prototypes as the single opt-in flag. New JSON only writes the flag.
			w.Nodes[i].RunOnWorkspaceRebuild = true
		}
		profile := strings.TrimSpace(node.SandboxProfileID)
		if profile == "" {
			continue
		}
		if legacyProfile != "" && profile != legacyProfile {
			return fmt.Errorf("workflow %q has conflicting legacy node sandbox profiles %q and %q", w.ID, legacyProfile, profile)
		}
		legacyProfile = profile
	}
	if w.SandboxProfileID == "" {
		w.SandboxProfileID = legacyProfile
	} else if legacyProfile != "" && w.SandboxProfileID != legacyProfile {
		return fmt.Errorf("workflow %q sandbox profile %q conflicts with legacy node profile %q", w.ID, w.SandboxProfileID, legacyProfile)
	}
	return nil
}

type WorkflowMetrics struct {
	WorkflowID      string               `json:"workflowId"`
	TotalRuns       int                  `json:"totalRuns"`
	ActiveRuns      int                  `json:"activeRuns"`
	WaitingRuns     int                  `json:"waitingRuns"`
	SucceededRuns   int                  `json:"succeededRuns"`
	FailedRuns      int                  `json:"failedRuns"`
	CancelledRuns   int                  `json:"cancelledRuns"`
	ReworkedRuns    int                  `json:"reworkedRuns"`
	ClosureRate     float64              `json:"closureRate"`
	SuccessRate     float64              `json:"successRate"`
	ReworkRate      float64              `json:"reworkRate"`
	AverageDuration int64                `json:"averageDurationMs"`
	TotalTokens     int64                `json:"totalTokens"`
	TotalToolCalls  int                  `json:"totalToolCalls"`
	TotalArtifacts  int                  `json:"totalArtifacts"`
	LastRunAt       *time.Time           `json:"lastRunAt,omitempty"`
	LastRunStatus   string               `json:"lastRunStatus,omitempty"`
	RecentRuns      []RunSummary         `json:"recentRuns,omitempty"`
	NodeMetrics     []WorkflowNodeMetric `json:"nodeMetrics,omitempty"`
}

type RunSummary struct {
	ID          string    `json:"id"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	DurationMs  int64     `json:"durationMs"`
	ReworkCount int       `json:"reworkCount"`
	TotalTokens int64     `json:"totalTokens"`
	ToolCalls   int       `json:"toolCalls"`
	Artifacts   int       `json:"artifacts"`
}

type WorkflowNodeMetric struct {
	NodeID          string  `json:"nodeId"`
	Name            string  `json:"name"`
	Executions      int     `json:"executions"`
	Succeeded       int     `json:"succeeded"`
	Failed          int     `json:"failed"`
	Waiting         int     `json:"waiting"`
	Reworks         int     `json:"reworks"`
	SuccessRate     float64 `json:"successRate"`
	AverageDuration int64   `json:"averageDurationMs"`
}
