package repo

import "agentflow/internal/domain"

// RunOriginRecords reads just the ancestry and reciprocal child links used to
// verify an origin. It does not load prompts, workflow bodies or transcripts.
func (r *RunsRepo) RunOriginRecords(ids []string) (map[string]domain.Run, error) {
	out := map[string]domain.Run{}
	for start := 0; start < len(ids); start += 500 {
		batch := ids[start:min(start+500, len(ids))]
		var rows []runRow
		if err := r.DB.Select("id", "kind", "workflow_id", "execution_context").Where("id IN ?", batch).Find(&rows).Error; err != nil {
			return nil, err
		}
		nodes, err := r.runNodeSummaries(batch)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			run := runFromRow(row)
			run.Nodes = nodes[run.ID]
			out[run.ID] = run
		}
	}
	return out, nil
}
