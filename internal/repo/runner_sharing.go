package repo

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

var (
	ErrRunnerShareForbidden = errors.New("只有机器绑定人可以管理共享项目")
	ErrRunnerProjectDenied  = errors.New("执行机器未向该项目共享，或你没有该项目的执行权限")
)

func (r *RunnersRepo) lockRunner(tx *gorm.DB, id string) (runnerRow, error) {
	var row runnerRow
	err := r.locking(tx).Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return row, ErrRunnerNotFound
	}
	return row, err
}

func (r *RunnersRepo) writableRunnerProject(projectID string, userID int64) (domain.Project, bool) {
	if projectID == "" || userID <= 0 {
		return domain.Project{}, false
	}
	project, err := r.projects.projectWithMembersInTx(r.DB, projectID)
	return project, err == nil && writableRunnerProject(project, projectID, userID)
}

func writableRunnerProject(project domain.Project, projectID string, userID int64) bool {
	return project.ID == projectID && project.ArchivedAt == nil && project.HasWritableMember(userID)
}

// canAssignProjectRun checks current membership and sharing on the admission
// transaction's own connection. A nil runner represents the platform.
func (r *RunnersRepo) canAssignProjectRun(tx *gorm.DB, ec domain.TelemetryContext, runner *domain.Runner) (bool, error) {
	project, err := r.projects.projectWithMembersInTx(tx, ec.ProjectID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !writableRunnerProject(project, ec.ProjectID, ec.ResponsibleUserID) {
		return false, nil
	}
	if runner != nil {
		return runner.ID == ec.ExecutionRunnerID && runnerSharedByWritableOwner(*runner, project), nil
	}
	if ec.ExecutionRunnerID == "" {
		return true, nil
	}
	// A pool-backed platform assignment must still point to an online,
	// platform-owned machine when the slot is granted.
	var row runnerRow
	err = tx.Select("owner_user_id", "status").Where("id = ?", ec.ExecutionRunnerID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return (row.OwnerUserID == nil || *row.OwnerUserID == 0) && row.Status == domain.RunnerStatusOnline, err
}

func runnerSharedByWritableOwner(runner domain.Runner, project domain.Project) bool {
	return runner.SharedWithProject(project.ID) && project.HasWritableMember(runner.OwnerUserID)
}

func (r *RunnersRepo) CanUseRunner(runner domain.Runner, projectID string, userID int64) bool {
	if projectID == "" {
		return userID > 0 && runner.OwnerUserID == userID
	}
	project, writable := r.writableRunnerProject(projectID, userID)
	return writable && runnerSharedByWritableOwner(runner, project)
}

// CanUseConversationRunner lets a machine owner use it for their own turns
// in a project where they have write access.
func (r *RunnersRepo) CanUseConversationRunner(runner domain.Runner, projectID string, userID int64) bool {
	project, writable := r.writableRunnerProject(projectID, userID)
	owned := userID > 0 && runner.OwnerUserID == userID
	shared := writable && runnerSharedByWritableOwner(runner, project)
	return canUseRunnerInConversation(projectID, owned, shared, writable)
}

func canUseRunnerInConversation(projectID string, owned, shared, writable bool) bool {
	return shared || (owned && (projectID == "" || writable))
}

type RunnerProjectView struct {
	domain.Runner
	CanUseInProject      bool               `json:"canUseInProject,omitempty"`
	CanUseInConversation bool               `json:"canUseInConversation"`
	SupportsConversation bool               `json:"supportsConversation"`
	Load                 *domain.RunnerLoad `json:"load,omitempty"`
}

func (r *RunnersRepo) RunnersForUser(userID int64, projectID string) []RunnerProjectView {
	project, writable := r.writableRunnerProject(projectID, userID)
	items := r.Runners()
	out := make([]RunnerProjectView, 0, len(items))
	for _, runner := range items {
		owned := userID > 0 && runner.OwnerUserID == userID
		shared := writable && runnerSharedByWritableOwner(runner, project)
		if owned || shared {
			out = append(out, RunnerProjectView{
				Runner:               runner,
				CanUseInProject:      shared,
				CanUseInConversation: canUseRunnerInConversation(projectID, owned, shared, writable),
				SupportsConversation: runner.SupportsConversationCLI(),
			})
		}
	}
	return out
}

// SetRunnerSharedProjects replaces the grant list and clears preferences for
// revoked projects in the same transaction.
func (r *RunnersRepo) SetRunnerSharedProjects(id string, userID int64, projectIDs []string) error {
	projectIDs = append([]string(nil), projectIDs...)
	for i, id := range projectIDs {
		projectIDs[i] = strings.TrimSpace(id)
	}
	slices.Sort(projectIDs)
	projectIDs = slices.Compact(projectIDs)
	for _, projectID := range projectIDs {
		if _, writable := r.writableRunnerProject(projectID, userID); !writable {
			return ErrRunnerProjectDenied
		}
	}
	return r.DB.Transaction(func(tx *gorm.DB) error {
		row, err := r.lockRunner(tx, id)
		if err != nil {
			return err
		}
		if userID <= 0 || row.OwnerUserID == nil || *row.OwnerUserID != userID {
			return ErrRunnerShareForbidden
		}
		if err := tx.Model(&runnerRow{}).Where("id = ?", id).Updates(map[string]any{
			"shared_project_ids": jsonBytes(projectIDs),
			"updated_at":         time.Now().UTC(),
		}).Error; err != nil {
			return err
		}
		revoked := tx.Where("default_runner_id = ?", id)
		if len(projectIDs) > 0 {
			revoked = revoked.Where("project_id NOT IN ?", projectIDs)
		}
		return revoked.Delete(&userProjectRunnerPrefRow{}).Error
	})
}

// ProjectDefaultRunner rechecks both memberships and the grant on each resolution
// so a stale preference cannot allocate a new run on a revoked machine.
func (r *RunnersRepo) ProjectDefaultRunner(userID int64, projectID string) domain.Runner {
	runner, _ := r.projectRunnerPreference(userID, projectID)
	return runner
}

func (r *RunnersRepo) projectRunnerPreference(userID int64, projectID string) (domain.Runner, string) {
	project, writable := r.writableRunnerProject(projectID, userID)
	if !writable {
		return domain.Runner{}, ""
	}
	var pref userProjectRunnerPrefRow
	if err := r.DB.Where("user_id = ? AND project_id = ?", userID, projectID).Take(&pref).Error; err != nil {
		return domain.Runner{}, ""
	}
	switch pref.SelectionMode {
	case domain.RunnerSelectionModeAuto, domain.RunnerSelectionModePlatform:
		return domain.Runner{}, pref.SelectionMode
	}
	runner, ok := r.Runner(pref.DefaultRunnerID)
	if !ok || !runnerSharedByWritableOwner(runner, project) {
		return domain.Runner{}, ""
	}
	return runner, ""
}

type RunnerDefaults struct {
	Runner            domain.Runner
	PersonalRunnerID  string
	ProjectRunnerID   string
	ProjectRunnerMode string
}

// ResolveRunnerDefaults chooses the effective machine and returns the preference
// IDs used by the machine settings, even when a project cannot use the personal default.
func (r *RunnersRepo) ResolveRunnerDefaults(userID int64, projectID string) RunnerDefaults {
	return r.resolveRunnerDefaults(userID, projectID, false)
}

// ResolveConversationRunnerDefaults applies the conversation runtime requirement
// while preserving the saved preference IDs used by the machine settings.
func (r *RunnersRepo) ResolveConversationRunnerDefaults(userID int64, projectID string) RunnerDefaults {
	return r.resolveRunnerDefaults(userID, projectID, true)
}

func (r *RunnersRepo) resolveRunnerDefaults(userID int64, projectID string, conversation bool) RunnerDefaults {
	defaults := RunnerDefaults{PersonalRunnerID: r.DefaultRunner(userID)}
	runner, mode := r.projectRunnerPreference(userID, projectID)
	if mode != "" {
		// Both modes suppress the personal fallback. Conversations use the
		// platform even when SOPs in the same project are assigned automatically.
		defaults.ProjectRunnerMode = mode
		return defaults
	}
	if runner.ID != "" {
		defaults.ProjectRunnerID = runner.ID
		if !conversation || runner.SupportsConversationCLI() {
			defaults.Runner = runner
			return defaults
		}
	}
	if defaults.PersonalRunnerID == "" {
		return defaults
	}
	if runner, ok := r.Runner(defaults.PersonalRunnerID); ok {
		// A personal LOOP can still use a legacy ownerless default.
		switch {
		case conversation:
			if runner.SupportsConversationCLI() && r.CanUseConversationRunner(runner, projectID, userID) {
				defaults.Runner = runner
			}
		case (projectID == "" && runner.OwnerUserID == 0) || r.CanUseRunner(runner, projectID, userID):
			defaults.Runner = runner
		}
	}
	return defaults
}

func (r *RunnersRepo) SetProjectDefaultRunner(userID int64, projectID, runnerID string) error {
	return r.SetProjectRunnerPreference(userID, projectID, runnerID, "")
}

func (r *RunnersRepo) SetProjectRunnerPreference(userID int64, projectID, runnerID, mode string) error {
	if userID <= 0 || projectID == "" {
		return ErrRunnerProjectDenied
	}
	if mode == "" && runnerID == "" {
		return r.DB.Where("user_id = ? AND project_id = ?", userID, projectID).Delete(&userProjectRunnerPrefRow{}).Error
	}
	project, writable := r.writableRunnerProject(projectID, userID)
	if !writable {
		return ErrRunnerProjectDenied
	}
	values := map[string]any{
		"user_id": userID, "project_id": projectID, "default_runner_id": runnerID, "selection_mode": mode,
	}
	if mode != "" {
		if runnerID != "" || (mode != domain.RunnerSelectionModeAuto && mode != domain.RunnerSelectionModePlatform) {
			return errors.New("无效的项目执行模式")
		}
		return upsert(r.DB, "user_project_runner_prefs", values)
	}
	return r.DB.Transaction(func(tx *gorm.DB) error {
		row, err := r.lockRunner(tx, runnerID)
		if err != nil {
			return err
		}
		if !runnerSharedByWritableOwner(runnerFromRow(row), project) {
			return ErrRunnerProjectDenied
		}
		return upsert(tx, "user_project_runner_prefs", values)
	})
}

// A dedicated worker may only narrow normal project authorization. Its
// configuration is captured once, before opening the database.
type executionScope struct {
	Project string `json:"project"`
	Runner  string `json:"runner"`
	Owner   int64  `json:"owner"`
}

func readExecutionScope() (*executionScope, error) {
	raw, set := os.LookupEnv("LOOPFORGE_EXECUTION_SCOPE")
	if !set {
		return nil, nil
	}
	var s executionScope
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&s) != nil || decoder.Decode(new(any)) != io.EOF || s.Project == "" || s.Runner == "" || s.Owner <= 0 || strings.ContainsAny(s.Project+s.Runner, " \t\r\n/*,") {
		return nil, errors.New("invalid LOOPFORGE_EXECUTION_SCOPE")
	}
	return &s, nil
}

func (r *RunnersRepo) ExecutionScoped() bool { return r.scope != nil }

// The routing header never grants access. Marked requests must not reach an
// unconfigured general-purpose queue, even after a deployment rollback.
func (r *RunnersRepo) AcceptsClaim(runner string, projects []string) bool {
	if r.scope == nil {
		return len(projects) == 0
	}
	return runner == r.scope.Runner && len(projects) == 1 && projects[0] == r.scope.Project
}

func (s *executionScope) matches(run domain.Run) bool {
	ec := run.ExecutionContext
	return run.ID != "" && !run.IsWorkspace() && !run.HistoricalGroup() && ec.ProjectID == s.Project && ec.ResponsibleUserID == s.Owner && ec.ExecutionRunnerID == s.Runner && ec.ExecutionMode == "runner" && ec.ExecutionPool == "" && !ec.IsEvolutionReplay() && ec.ScheduleJobID == "" && ec.SharedScheduleID == "" && ec.Purpose == "" && ec.IssueID != ""
}

// Re-read the same memberships and sharing that ordinary admission uses.
// Lock the mutable grants on the transaction performing the write.
func (r *RunnersRepo) scopedGrant(tx *gorm.DB, lock bool) bool {
	s := r.scope
	if s == nil {
		return true
	}
	if lock && r.projects.lockProjectInTx(tx, s.Project) != nil {
		return false
	}
	q := tx
	if lock {
		q = r.locking(tx)
	}
	var rr runnerRow
	if q.Where("id = ?", s.Runner).Take(&rr).Error != nil {
		return false
	}
	machine := runnerFromRow(rr)
	if machine.ID != s.Runner || machine.OwnerUserID != s.Owner || machine.DefaultSelectionBlocker() != "" || machine.AllowPrivilegedSandbox || machine.RuntimeAuthMode("codex") != domain.RuntimeAuthPersonal || len(machine.SharedProjectIDs) != 1 || machine.SessionTokenHash == "" || machine.SessionExpiresAt == nil || !machine.SessionExpiresAt.After(time.Now()) {
		return false
	}
	var u userRow
	if lock {
		q = r.locking(tx)
	}
	if q.Select("id").Where("id=? AND disabled_at IS NULL", s.Owner).Take(&u).Error != nil {
		return false
	}
	project, err := r.projects.projectWithMembersInTx(tx, s.Project)
	return err == nil && project.OwnerID == s.Owner && writableRunnerProject(project, s.Project, s.Owner) && runnerSharedByWritableOwner(machine, project)
}

func (r *RunnersRepo) scopedRun(tx *gorm.DB, run domain.Run, lock bool) bool {
	s := r.scope
	if s == nil {
		return true
	}
	if !s.matches(run) {
		return false
	}
	ec := run.ExecutionContext
	if ec.ParentRunID != "" {
		parent, ok := takeRun(tx, ec.ParentRunID)
		if !ok || parent.ID != ec.ParentRunID || !s.matches(runFromRow(parent)) || runFromRow(parent).ExecutionContext.IssueID != ec.IssueID {
			return false
		}
	}
	if ec.WorkspaceRunID != "" && ec.WorkspaceRunID != run.ID {
		root, ok := takeRun(tx, ec.WorkspaceRunID)
		if !ok || root.ID != ec.WorkspaceRunID || !s.matches(runFromRow(root)) || runFromRow(root).ExecutionContext.IssueID != ec.IssueID {
			return false
		}
	}
	return r.scopedGrant(tx, lock)
}

func (r *RunnersRepo) AllowsExecution(run domain.Run) bool { return r.scopedRun(r.DB, run, false) }

func (r *RunnersRepo) scopedRuns(q *gorm.DB) *gorm.DB {
	if r.scope == nil {
		return q
	}
	return q.Where("quota_project_id = ? AND "+r.sqlExecutionContextJSONText("executionRunnerId")+" = ?", r.scope.Project, r.scope.Runner)
}

func (r *RunnersRepo) scopedTasks(q *gorm.DB, runner string) *gorm.DB {
	if r.scope == nil {
		return q
	}
	if runner != r.scope.Runner {
		return q.Where("1=0")
	}
	ids := r.scopedRuns(q.Session(&gorm.Session{NewDB: true}).Model(&runRow{})).Select("id")
	return q.Where("runner_id = ? AND "+r.sqlPayloadJSONText("runId")+" IN (?) AND COALESCE("+r.sqlPayloadJSONText("action")+",'')=''", runner, ids)
}

func (r *RunnersRepo) scopedTask(tx *gorm.DB, t domain.RunnerTask, lock bool) bool {
	s := r.scope
	if s == nil {
		return true
	}
	if t.Action != "" || t.RunnerID != s.Runner || t.RunID == "" || t.NodeID == "" || t.Sandbox == nil || t.Sandbox.Profile.Driver != domain.SandboxDriverDocker {
		return false
	}
	if inv := t.Invocation; inv != nil && (inv.LoopProjectID != s.Project || inv.RunID != t.RunID || inv.NodeID != t.NodeID) {
		return false
	}
	row, ok := takeRun(tx, t.RunID)
	if !ok || row.ID != t.RunID || row.Status != "running" || row.CancelRequested || row.PauseRequested || row.OwnerInstanceID == "" || row.LeaseUntil == nil || !row.LeaseUntil.After(time.Now()) {
		return false
	}
	run := runFromRow(row)
	root := run.ExecutionContext.WorkspaceRunID
	if root == "" {
		root = run.ID
	}
	return t.Workspace == "runs/"+root+"/workspace" && r.scopedRun(tx, run, lock)
}
