package repo

import (
	"agentflow/internal/domain"
	"errors"
	"gorm.io/gorm"
)

// IssueTargets resolves links in one query without loading requirement bodies.
func (r *IssuesRepo) IssueTargets(ids []string) (map[string]domain.Issue, error) {
	out := map[string]domain.Issue{}
	rows, err := r.issueTargetRows(ids, false)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = issueTarget(row)
	}
	return out, nil
}

// LinkedIssueTargets is only for already-authorized conversation projections.
// It includes the original tombstone identity, never a requirement body.
type LinkedIssueTarget struct {
	domain.Issue
	Deleted       bool
	DeletedReason string
}

func (r *IssuesRepo) LinkedIssueTargets(ids []string) (map[string]LinkedIssueTarget, error) {
	out := map[string]LinkedIssueTarget{}
	rows, err := r.issueTargetRows(ids, true)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = LinkedIssueTarget{Issue: issueTarget(row), Deleted: row.Deleted, DeletedReason: row.DeletedReason}
	}
	return out, nil
}

func (r *IssuesRepo) issueTargetRows(ids []string, includeDeleted bool) ([]issueRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []issueRow
	q := r.DB.Select("id", "project_id", "title", "number", "source", "external_id", "deleted", "deleted_reason").Where("id IN ?", ids)
	if !includeDeleted {
		q = q.Where("deleted = ?", false)
	}
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func issueTarget(row issueRow) domain.Issue {
	issue := domain.Issue{ID: row.ID, ProjectID: row.ProjectID, Title: row.Title, Number: row.Number, Source: row.Source, ExternalRef: &domain.ExternalRef{ExternalID: row.ExternalID}}
	// Synced GitHub and Gongfeng rows store their tracker number in Number.
	if row.Source == "github" || row.Source == "gongfeng" {
		issue.ExternalRef.ExternalIID = row.Number
	}
	return issue
}

// IssueIDOccupied reserves IDs of deleted rows as well as live rows for tracker
// imports. Errors must not be interpreted as a free identity.
func (r *IssuesRepo) IssueIDOccupied(id string) (bool, error) {
	var row issueRow
	err := r.DB.Select("id").Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil, err
}
