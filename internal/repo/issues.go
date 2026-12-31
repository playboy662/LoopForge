package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ---------- Issues ----------

// IssueAnalyticsViews loads the columns analytics needs without hydrating the
// full issue payload (clarification, comments, and delivery lock blobs).
func (r *IssuesRepo) IssueAnalyticsViews() []domain.Issue {
	type liteRow struct {
		ID                     string    `gorm:"column:id"`
		ProjectID              string    `gorm:"column:project_id"`
		Title                  string    `gorm:"column:title"`
		Status                 string    `gorm:"column:status"`
		Kind                   string    `gorm:"column:kind"`
		Source                 string    `gorm:"column:source"`
		WorkflowID             string    `gorm:"column:workflow_id"`
		AssigneeUserID         *int64    `gorm:"column:assignee_user_id"`
		ExternalID             string    `gorm:"column:external_id"`
		ExternalURL            string    `gorm:"column:external_url"`
		TapdID                 string    `gorm:"column:tapd_id"`
		ClarificationStartedAt string    `gorm:"column:clarification_started_at"`
		DeliveryState          string    `gorm:"column:delivery_state"`
		CreatedAt              time.Time `gorm:"column:created_at"`
		DeliveryMRURL          string    `gorm:"column:delivery_mr_url"`
		DeliveryMRState        string    `gorm:"column:delivery_mr_state"`
		DeliveryMRs            string    `gorm:"column:delivery_mrs"`
	}
	var rows []liteRow
	if err := r.DB.Table("issues").Where("deleted = ?", false).Select(
		"id", "project_id", "title", "status", "kind", "source", "workflow_id", "assignee_user_id", "external_id", "created_at",
		r.sqlPayloadJSONText("externalRef.externalUrl")+" AS external_url",
		r.sqlPayloadJSONText("tapdId")+" AS tapd_id",
		r.sqlPayloadJSONText("clarification.startedAt")+" AS clarification_started_at",
		r.sqlPayloadJSONText("deliveryState")+" AS delivery_state",
		r.sqlPayloadJSONText("deliveryMrUrl")+" AS delivery_mr_url",
		r.sqlPayloadJSONText("deliveryMrState")+" AS delivery_mr_state",
		r.sqlPayloadJSONText("deliveryMrs")+" AS delivery_mrs",
	).Find(&rows).Error; err != nil {
		return []domain.Issue{}
	}
	out := make([]domain.Issue, 0, len(rows))
	for _, row := range rows {
		issue := domain.Issue{
			ID:              row.ID,
			ProjectID:       row.ProjectID,
			Title:           row.Title,
			Status:          row.Status,
			Kind:            row.Kind,
			Source:          row.Source,
			TapdID:          strings.TrimSpace(row.TapdID),
			WorkflowID:      row.WorkflowID,
			DeliveryState:   strings.TrimSpace(row.DeliveryState),
			DeliveryMRURL:   strings.TrimSpace(row.DeliveryMRURL),
			DeliveryMRState: strings.TrimSpace(row.DeliveryMRState),
			CreatedAt:       row.CreatedAt,
		}
		if row.DeliveryMRs != "" {
			_ = jsonUnmarshal([]byte(row.DeliveryMRs), &issue.DeliveryMRs)
		}
		if started, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(row.ClarificationStartedAt)); err == nil {
			issue.Clarification.StartedAt = started
		}
		if row.AssigneeUserID != nil {
			issue.AssigneeUserID = *row.AssigneeUserID
		}
		extID := strings.TrimSpace(row.ExternalID)
		extURL := strings.TrimSpace(row.ExternalURL)
		if extID != "" || extURL != "" {
			issue.ExternalRef = &domain.ExternalRef{Source: issue.Source, ExternalID: extID, ExternalURL: extURL}
		}
		out = append(out, issue)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (r *IssuesRepo) Issues() []domain.Issue {
	var rows []issueRow
	if err := r.DB.Where("deleted = ?", false).Find(&rows).Error; err != nil {
		return []domain.Issue{}
	}
	out := make([]domain.Issue, 0, len(rows))
	for _, row := range rows {
		var issue domain.Issue
		if jsonUnmarshal(row.Payload, &issue) != nil {
			continue
		}
		if row.AssigneeUserID != nil {
			issue.AssigneeUserID = *row.AssigneeUserID
		} else {
			issue.AssigneeUserID = 0
		}
		out = append(out, issue)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProjectID == out[j].ProjectID {
			return out[i].Number > out[j].Number
		}
		return out[i].ProjectID < out[j].ProjectID
	})
	if len(out) == 0 {
		// 与 master 保持同一 wire 行为：空结果序列化为 null 而非 []。
		return nil
	}
	return out
}

func (r *IssuesRepo) Issue(id string) (domain.Issue, bool) {
	var row issueRow
	if err := r.DB.Where("id = ? AND deleted = ?", id, false).Take(&row).Error; err != nil {
		return domain.Issue{}, false
	}
	var issue domain.Issue
	if jsonUnmarshal(row.Payload, &issue) != nil {
		return domain.Issue{}, false
	}
	if row.AssigneeUserID != nil {
		issue.AssigneeUserID = *row.AssigneeUserID
	} else {
		issue.AssigneeUserID = 0
	}
	return issue, true
}

// preserveIssueDeliveryFields keeps delivery lock metadata when Gongfeng/TAPD sync
// writes an issue snapshot that omitted those fields (race with MR reconcile).
func preserveIssueDeliveryFields(v *domain.Issue, old domain.Issue) {
	if strings.TrimSpace(old.DeliveryState) == "" {
		return
	}
	if strings.TrimSpace(v.DeliveryState) == "" {
		v.DeliveryState = old.DeliveryState
	}
	if strings.TrimSpace(v.DeliveryMRURL) == "" {
		v.DeliveryMRURL = old.DeliveryMRURL
	}
	if strings.TrimSpace(v.DeliveryMRState) == "" {
		v.DeliveryMRState = old.DeliveryMRState
	}
	if len(v.DeliveryMRs) == 0 && domain.SameGongfengMR(v.DeliveryMRURL, old.DeliveryMRURL) {
		v.DeliveryMRs = old.DeliveryMRs
	}
	if v.DeliveryUpdatedAt.IsZero() {
		v.DeliveryUpdatedAt = old.DeliveryUpdatedAt
	}
}

func (r *IssuesRepo) PutIssue(v domain.Issue) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.putIssueLocked(v)
}

// CreateDefectIssue inserts once and leaves subsequent manual edits intact.
func (r *IssuesRepo) CreateDefectIssue(ctx context.Context, issue domain.Issue, origin domain.IssueDefectOrigin) (domain.Issue, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	loadExisting := func() (domain.Issue, error) {
		stored, ok := r.Issue(issue.ID)
		if !ok {
			return domain.Issue{}, ErrIssueNotFound
		}
		if stored.ID != issue.ID || stored.ProjectID != issue.ProjectID ||
			stored.DefectOrigin == nil || *stored.DefectOrigin != origin {
			return domain.Issue{}, errors.New("缺陷工单 ID 已被其他来源使用")
		}
		return stored, nil
	}
	if stored, err := loadExisting(); !errors.Is(err, ErrIssueNotFound) {
		return stored, err
	}
	issue, err := r.prepareIssueForSave(issue, false, false)
	if err != nil {
		return domain.Issue{}, err
	}
	issue.DefectOrigin = &origin
	if err := r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := prepareIssueNumber(tx, &issue); err != nil {
			return err
		}
		if err := checkReservedIssueNumber(tx, issue); err != nil {
			return err
		}
		if err := checkNewBindings(tx, issue, nil); err != nil {
			return err
		}
		return tx.Table("issues").Create(issueValues(issue)).Error
	}); err != nil {
		// Another engine may have created it just before a lease takeover.
		if stored, lookupErr := loadExisting(); !errors.Is(lookupErr, ErrIssueNotFound) {
			return stored, lookupErr
		}
		return domain.Issue{}, err
	}
	return issue, nil
}

// ReserveIssueDispatch holds the issue row lock through task reservation so
// dispatch and the final delete cannot both succeed.
func (r *IssuesRepo) ReserveIssueDispatch(task domain.Task) (domain.Task, bool, error) {
	return r.reserveIssueDispatch(task, nil)
}

func (r *IssuesRepo) reserveIssueDispatch(task domain.Task, guard func(*gorm.DB) error) (domain.Task, bool, error) {
	var stored domain.Task
	var created bool
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var issue issueRow
		err := r.locking(tx).Select("id").Where("id = ? AND deleted = ?", task.IssueID, false).Take(&issue).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrIssueNotFound
		}
		if err != nil {
			return err
		}
		if task.ScheduleJobID != "" {
			var existing taskRow
			err := tx.Select("id").Where("issue_id = ?", task.IssueID).Take(&existing).Error
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		if task.RetryOfTaskID != "" {
			var rows []taskRow
			if err := tx.Where("issue_id = ?", task.IssueID).Order("created_at DESC, id DESC").Find(&rows).Error; err != nil {
				return err
			}
			latest := ""
			for _, row := range rows {
				var current domain.Task
				if err := json.Unmarshal(row.Payload, &current); err != nil {
					return err
				}
				if current.WorkflowID != task.WorkflowID {
					continue
				}
				if latest == "" {
					latest = current.ID
				}
				if current.ID == task.RetryOfTaskID && (current.Status != "failed" || current.RunID != "" || current.StartFailure == nil || current.DispatchInput == nil || current.ScheduleJobID != "" || current.DispatchMode == "scheduled" || (current.TriggerOrigin != "" && current.TriggerOrigin != "manual" && current.TriggerOrigin != "manual_run")) {
					return ErrIssueRecoveryStale
				}
				if current.Status == "queued" || current.Status == "dispatched" || current.Status == "running" {
					return ErrIssueRecoveryStale
				}
			}
			if latest != task.RetryOfTaskID || guard == nil {
				return ErrIssueRecoveryStale
			}
			if err := guard(tx); err != nil {
				return err
			}
		}
		stored, created, err = r.tasks.createTask(tx, task)
		return err
	})
	if err != nil {
		return domain.Task{}, false, err
	}
	return stored, created, nil
}

// PutSyncedIssue refreshes tracker data without changing an existing issue's
// local lifecycle. Reload under the write lock so an edit made after the
// tracker snapshot was read is preserved too.
func (r *IssuesRepo) PutSyncedIssue(v domain.Issue) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.saveIssueLocked(v, true, false)
}

// PatchIssue loads the current row, applies fn, and writes it back under the
// same lock as PutIssue so a clarification job cannot clobber a concurrent save.
func (r *IssuesRepo) PatchIssue(id string, fn func(*domain.Issue) error) (domain.Issue, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return domain.Issue{}, errors.New("issue id is required")
	}
	if fn == nil {
		return domain.Issue{}, errors.New("patch function is required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	issue, ok := r.Issue(id)
	if !ok {
		return domain.Issue{}, ErrIssueNotFound
	}
	if err := fn(&issue); err != nil {
		return issue, err
	}
	if err := r.saveIssueLocked(issue, false, true); err != nil {
		return issue, err
	}
	stored, ok := r.Issue(id)
	if ok {
		return stored, nil
	}
	return issue, nil
}

func (r *IssuesRepo) putIssueLocked(v domain.Issue) error {
	return r.saveIssueLocked(v, false, false)
}

func (r *IssuesRepo) saveIssueLocked(v domain.Issue, fromSync, existingOnly bool) error {
	v, err := r.prepareIssueForSave(v, fromSync, existingOnly)
	if err != nil {
		return err
	}
	return r.persistIssue(v, existingOnly)
}

func (r *IssuesRepo) prepareIssueForSave(v domain.Issue, fromSync, existingOnly bool) (domain.Issue, error) {
	now := time.Now().UTC()
	old, ok := r.Issue(v.ID)
	v.DefectOrigin = old.DefectOrigin
	if existingOnly && !ok {
		return v, ErrIssueNotFound
	}
	preserveStatus := fromSync && ok
	if ok {
		if preserveStatus {
			v.Status = old.Status
			v.CloseSource = old.CloseSource
			v.AutomationState = old.AutomationState
			if v.WorkflowID == "" && v.SOPBindings == nil {
				v.WorkflowID, v.PlaybookID, v.SOPBindings = old.WorkflowID, old.PlaybookID, old.SOPBindings
			}
			// Trackers know nothing of the platform's requirement breakdown.
			v.ParentID, v.DependsOn, v.AutoDispatch = old.ParentID, old.DependsOn, old.AutoDispatch
		}
		v.CreatedAt = old.CreatedAt
		if v.Number == 0 {
			v.Number = old.Number
		}
		if strings.TrimSpace(v.AutomationState) == "" {
			v.AutomationState = old.AutomationState
			// sopMode=sop lifts the no-LOOP choice, and with it the "ignored"
			// that choice set, as binding or running a LOOP from the page does.
			if old.WithoutSOP() && strings.EqualFold(strings.TrimSpace(v.SOPMode), domain.IssueSOPUse) && v.AutomationState == "ignored" {
				v.AutomationState = "eligible"
			}
		}
		if len(v.Operations) == 0 && len(old.Operations) > 0 {
			v.Operations = old.Operations
		}
		if strings.TrimSpace(v.ConversationSessionID) == "" {
			v.ConversationSessionID = old.ConversationSessionID
		}
		if strings.TrimSpace(v.SOPMode) == "" {
			v.SOPMode = old.SOPMode
		}
		if !old.Clarification.StartedAt.IsZero() && (v.Clarification.StartedAt.IsZero() || v.Clarification.StartedAt.After(old.Clarification.StartedAt)) {
			v.Clarification.StartedAt = old.Clarification.StartedAt
		}
		preserveIssueDeliveryFields(&v, old)
	} else {
		v.CreatedAt = now
	}
	if !preserveStatus {
		if v.TrackerClosed() && v.Status != "closed" {
			v.Status = "closed"
			v.CloseSource = "external"
		}
		if v.Status == "closed" {
			if v.CloseSource == "" {
				if ok && old.Status == "closed" {
					v.CloseSource = old.CloseSource
					if v.CloseSource == "" {
						v.CloseSource = "manual" // pre-CloseSource manual close
					}
				} else if v.TrackerClosed() {
					v.CloseSource = "external"
				} else {
					v.CloseSource = "manual"
				}
			}
		} else {
			v.CloseSource = ""
		}
		if v.Status == "done" || v.Status == "closed" || v.Status == "cancelled" || v.GongfengClosed() {
			v.AutomationState = "ignored"
		}
	}
	if v.AssigneeUserID == 0 {
		if project, found := r.projects.Project(v.ProjectID); found {
			v.AssigneeUserID = project.OwnerID
		}
	}
	// Completion is a lifecycle event, not an editable client timestamp. Keep
	// legacy unknown times unknown on ordinary edits, and clear on reopening.
	v.CompletedAt = time.Time{}
	if ok && v.Completed() {
		if old.Completed() {
			v.CompletedAt = old.CompletedAt
		} else {
			v.CompletedAt = now
		}
	}
	if v.WithoutSOP() {
		v.SOPMode = domain.IssueSOPNone
		v.WorkflowID, v.PlaybookID, v.SOPBindings = "", "", nil
		v.AutomationState = "ignored"
	} else {
		v.SOPMode = ""
		bindDefaultWorkflow(&v, r.projectWorkflowID(v.ProjectID), r.projectIssueWorkflowID(v.ProjectID))
	}
	domain.NormalizeIssueRelations(&v)
	v.UpdatedAt = now
	return v, nil
}

func (r *IssuesRepo) writeIssue(v domain.Issue) error {
	return r.persistIssue(v, false)
}

func (r *IssuesRepo) persistIssue(v domain.Issue, existingOnly bool) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		return saveIssueTx(tx, v, existingOnly)
	})
}

// Keep the tombstone under the same row lock as every update. A stale sync or
// writer may not overwrite its identity or turn it back into a live issue.
func saveIssueTx(tx *gorm.DB, v domain.Issue, existingOnly bool) error {
	if err := prepareIssueNumber(tx, &v); err != nil {
		return err
	}
	var row issueRow
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", v.ID).Take(&row).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	exists := err == nil
	if row.Deleted || (existingOnly && !exists) {
		return ErrIssueNotFound
	}
	var old domain.Issue
	if exists {
		if err := jsonUnmarshal(row.Payload, &old); err != nil {
			return err
		}
	}
	if err := checkNewBindings(tx, v, old); err != nil {
		return err
	}
	if !exists || row.ProjectID != v.ProjectID || row.Number != v.Number {
		if err := checkReservedIssueNumber(tx, v); err != nil {
			return err
		}
	}
	if !exists {
		return tx.Table("issues").Create(issueValues(v)).Error
	}
	return tx.Model(&issueRow{}).Where("id = ? AND deleted = ?", v.ID, false).Updates(issueValues(v)).Error
}

// Serialize number allocation and deletion on the project's primary key before
// touching requirement rows. Plain number reads under this lock avoid InnoDB
// next-key range locks conflicting with the deleted index update.
func lockIssueProject(tx *gorm.DB, projectID string) error {
	if projectID == "" {
		return nil
	}
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id = ?", projectID).Take(&projectRow{}).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	return err
}

func prepareIssueNumber(tx *gorm.DB, issue *domain.Issue) error {
	if err := lockIssueProject(tx, issue.ProjectID); err != nil {
		return err
	}
	if issue.Number == 0 {
		var maxNumber sql.NullInt64
		if err := tx.Raw("SELECT MAX(number) FROM issues WHERE project_id=?", issue.ProjectID).Scan(&maxNumber).Error; err != nil {
			return err
		}
		issue.Number = 1
		if maxNumber.Valid {
			issue.Number = int(maxNumber.Int64) + 1
		}
	}
	return nil
}

func checkReservedIssueNumber(tx *gorm.DB, issue domain.Issue) error {
	var rows []issueRow
	if err := tx.Select("id", "deleted").Where("project_id = ? AND number = ? AND id <> ? AND deleted = ?", issue.ProjectID, issue.Number, issue.ID, true).Limit(1).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if row.Deleted {
			return fmt.Errorf("需求编号已被删除记录保留")
		}
	}
	return nil
}

func issueValues(v domain.Issue) map[string]any {
	ext := ""
	if v.ExternalRef != nil {
		ext = v.ExternalRef.ExternalID
	}
	var assignee any
	if v.AssigneeUserID > 0 {
		assignee = v.AssigneeUserID
	}
	return map[string]any{
		"id": v.ID, "project_id": v.ProjectID, "number": v.Number, "title": v.Title,
		"status": v.Status, "kind": v.Kind, "source": v.Source, "workflow_id": v.WorkflowID,
		"assignee_user_id": assignee, "external_id": ext, "payload": mustJSON(v),
		"created_at": timePtr(v.CreatedAt), "updated_at": timePtr(v.UpdatedAt),
	}
}

// ResponsibleUser resolves the explicit issue responsibility first and falls
// back to the project's separately configured owner.
func (r *IssuesRepo) ResponsibleUser(issue domain.Issue) (domain.User, error) {
	userID := issue.AssigneeUserID
	if userID == 0 {
		project, ok := r.projects.Project(issue.ProjectID)
		if !ok || project.OwnerID == 0 {
			return domain.User{}, errors.New("项目未配置 Owner，需求也未配置责任人")
		}
		userID = project.OwnerID
	}
	user, ok := r.users.User(userID)
	if !ok {
		return domain.User{}, errors.New("需求责任人或项目 Owner 未关联有效用户")
	}
	return user, nil
}

// DefaultIssueWorkflow returns the LOOP a new issue of the project would be
// bound to when it is saved without one (see bindDefaultWorkflow).
func (r *IssuesRepo) DefaultIssueWorkflow(projectID, source, kind string) string {
	v := domain.Issue{ProjectID: projectID, Source: source, Kind: kind}
	bindDefaultWorkflow(&v, r.projectWorkflowID(projectID), r.projectIssueWorkflowID(projectID))
	return v.WorkflowID
}

func (r *IssuesRepo) projectWorkflowID(projectID string) string {
	if strings.TrimSpace(projectID) == "" {
		return ""
	}
	if p, ok := payloadOne[domain.Project](r.DB, "projects", projectID); ok {
		return r.catalog.AvailableDefaultWorkflowID(projectID, p.WorkflowID, requirementWorkflowID)
	}
	return ""
}

func (r *IssuesRepo) projectIssueWorkflowID(projectID string) string {
	id := ProjectIssueWorkflowID(projectID)
	if id == "" {
		return ""
	}
	return r.catalog.AvailableDefaultWorkflowID(projectID, id)
}

func (r *IssuesRepo) IssueHasTask(issueID string) bool {
	return r.IssueHasTaskForWorkflow(issueID, "")
}

func (r *IssuesRepo) IssueHasTaskForWorkflow(issueID, workflowID string) bool {
	issueID = strings.TrimSpace(issueID)
	if issueID == "" {
		return false
	}
	workflowID = strings.TrimSpace(workflowID)
	for _, task := range r.tasks.Tasks() {
		if task.IssueID != issueID {
			continue
		}
		taskWF := strings.TrimSpace(task.WorkflowID)
		// 旧 Task 可能没有 workflowId，按「这条需求已经跑过」处理，避免定时任务重复派发。
		if workflowID == "" || taskWF == "" || taskWF == workflowID {
			return true
		}
	}
	if workflowID != "" {
		return false
	}
	if issue, ok := r.Issue(issueID); ok && strings.TrimSpace(issue.LatestTaskID) != "" {
		return true
	}
	return false
}

// ---------- Issue comments ----------

func (r *IssuesRepo) Comments(issueID string) []domain.IssueComment {
	out := payloadList[domain.IssueComment](r.DB, "issue_comments", "issue_id = ?", issueID)
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (r *IssuesRepo) PutComment(v domain.IssueComment) error {
	if v.CreatedAt.IsZero() {
		v.CreatedAt = time.Now().UTC()
	}
	return r.DB.Transaction(func(tx *gorm.DB) error {
		if err := r.lockIssueAttachmentOwner(tx, v.IssueID); err != nil {
			return err
		}
		return upsert(tx, "issue_comments", map[string]any{
			"id": v.ID, "issue_id": v.IssueID, "payload": mustJSON(v), "created_at": timePtr(v.CreatedAt),
		})
	})
}
