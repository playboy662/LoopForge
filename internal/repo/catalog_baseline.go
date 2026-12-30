package repo

import (
	"agentflow/internal/domain"
	"gorm.io/gorm"
	"time"
)

const BaselineAlignWorkflowVersion = 8

// baselineAlignVerifyScript is the hard gate after the resolve agent: the run
// only finishes (and the platform pushes the baseline) when a real merge
// commit exists and no unresolved conflicts / markers remain. Plan-only
// output is rejected back to the resolve node automatically.
// git diff --check also reports trailing whitespace; only leftover conflict
// markers fail the gate, so a whitespace-only warning cannot stall the schedule.
const baselineAlignVerifyScript = `set -e
if git diff --name-only --diff-filter=U | grep -q .; then echo "仍有未解决冲突（git status 显示 unmerged）"; exit 1; fi
p=$(git log -1 --format=%P 2>/dev/null || true)
case "$p" in *\ *) ;; *) echo "HEAD 不是合并提交：尚未实际执行 git merge，只输出了计划"; exit 1;; esac
check=$(git diff --check HEAD^ HEAD || true)
markers=$(printf '%s\n' "$check" | grep 'leftover conflict marker' || true)
if [ -n "$markers" ]; then
  echo "提交中残留冲突标记，请逐块解决后再提交"
  printf '%s\n' "$check"
  exit 1
fi
if [ -n "$check" ]; then
  echo "提示：合并提交含空白类 diff --check 告警，不阻断基线合入"
  printf '%s\n' "$check"
fi
echo "校验通过：HEAD 为合并提交，无未解决冲突与残留标记"`

func baselineAlignWorkflow() domain.WorkflowDefinition {
	now := time.Now().UTC()
	wf := domain.WorkflowDefinition{
		ID:               domain.BaselineAlignWorkflowID,
		Name:             "对齐默认分支到基线",
		ProjectID:        "platform",
		Version:          BaselineAlignWorkflowVersion,
		Status:           "published",
		Description:      "定时任务开工前把默认分支合入集成分支。全平台共用对齐角色实际执行 merge，平台校验后自动合入基线，无需人工确认。",
		SandboxProfileID: DefaultSandboxProfileID,
		Nodes: []domain.WorkflowNode{
			{ID: "resolve", Name: "解决冲突", Type: "agent", AgentID: domain.BaselineAlignAgentID, MaxAttempts: 2, MaxReworks: 2, RejectTo: "resolve", Position: domain.Position{X: 80, Y: 80}},
			{
				ID: "verify", Name: "校验真实合并", Type: "script",
				ScriptLanguage: "shell", Script: baselineAlignVerifyScript, ExecutionScope: domain.ExecutionScopeRepositories,
				MaxAttempts: 1, MaxReworks: 2, OnFailure: "reject", RejectTo: "resolve", Position: domain.Position{X: 360, Y: 80},
			},
		},
		Edges: []domain.WorkflowEdge{
			{ID: "e-align-1", Source: "resolve", Target: "verify"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	return wf
}

// PutBaselineAlignWorkflow only writes the platform-defined scheduled merge graph.
// No caller-provided workflow or dependency can use this system-only path.
func (r *CatalogRepo) PutBaselineAlignWorkflow() error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		catalog := *r
		catalog.deps = &deps{DB: tx}
		wf := baselineAlignWorkflow()
		if old, ok := catalog.storedWorkflow(wf.ID); ok {
			wf.CreatedAt, wf.Revision = old.CreatedAt, old.Revision
		}
		// System resources remain required, shared and enabled. This is not
		// a project binding and may never inherit private dependencies.
		shared := wf
		shared.Shared = true
		if err := checkNewBindings(tx, shared, nil); err != nil {
			return err
		}
		return catalog.putWorkflowDefinition(wf, false, true)
	})
}
