package repo

import "agentflow/internal/domain"

// IssueTargets resolves links in one query without loading requirement bodies.
func (r *IssuesRepo) IssueTargets(ids []string) (map[string]domain.Issue, error) {
	out := map[string]domain.Issue{}
	if len(ids) == 0 {
		return out, nil
	}
	var rows []issueRow
	if err := r.DB.Select("id", "project_id", "title", "number", "source", "external_id").Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = domain.Issue{ID: row.ID, ProjectID: row.ProjectID, Title: row.Title, Number: row.Number, Source: row.Source, ExternalRef: &domain.ExternalRef{ExternalID: row.ExternalID}}
	}
	return out, nil
}
