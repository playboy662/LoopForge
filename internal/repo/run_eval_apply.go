package repo

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runeval"
	"gorm.io/gorm"
)

// ApplyRunEvalRecommendations serializes applications with the target project
// and run. Each recommendation has a savepoint; its copies and edits either
// succeed together or are discarded. The result record commits with all edits,
// so a failed receipt cannot make a retry apply an edit twice.
func (r *RunsRepo) ApplyRunEvalRecommendations(runID, evalID string, wanted map[string]bool, canRead func(string, bool) bool) (domain.RunEvalRecord, error) {
	var result domain.RunEvalRecord
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		runs := *r
		runs.deps = &deps{DB: tx}
		catalog := *r.catalog
		catalog.deps = runs.deps
		runs.catalog = &catalog
		// READ COMMITTED ensures a waiter reads the latest receipt after acquiring
		// the project/run locks, including on MySQL. Take project before run.
		run, ok := runs.Run(runID)
		if !ok {
			return errors.New("run not found")
		}
		projectID := strings.TrimSpace(run.ExecutionContext.ProjectID)
		if projectID == "" {
			return errors.New("评测应用需要目标项目")
		}
		if err := catalog.projects.lockProjectInTx(tx, projectID); err != nil {
			return err
		}
		if _, err := runs.takeRunForUpdate(tx, runID); err != nil {
			return err
		}
		// Read after locking, not the caller's possibly stale evaluation payload.
		rec, ok := runs.RunEval(evalID)
		if !ok || rec.RunID != runID {
			return errors.New("eval not found")
		}
		if rec.Status != domain.RunEvalSucceeded {
			return errors.New("评测尚未完成")
		}
		project, err := catalog.projects.projectWithMembersInTx(tx, projectID)
		if err != nil || project.ArchivedAt != nil {
			return errors.New("目标项目不存在或已归档")
		}
		sum := sha256.Sum256([]byte(runID + "\x00" + evalID))
		requestID := "run-eval-" + hex.EncodeToString(sum[:16])
		changed := false
		for i, item := range rec.Result.Recommendations {
			if !wanted[item.ID] || item.Status == domain.RunEvalRecApplied {
				continue
			}
			changed = true
			if !item.Applyable() {
				rec.Result.Recommendations[i].ApplyError = "这条建议只能查看，不能一键应用"
				continue
			}
			var applied domain.RunEvalRecommendation
			err := tx.Transaction(func(step *gorm.DB) error {
				scoped := catalog
				scoped.deps = &deps{DB: step}
				var err error
				applied, err = scoped.applyEvalRecommendation(run, projectID, requestID, item, canRead)
				return err
			})
			if err != nil {
				rec.Result.Recommendations[i].ApplyError = err.Error()
				continue
			}
			now := time.Now().UTC()
			applied.Status, applied.AppliedAt, applied.ApplyError = domain.RunEvalRecApplied, &now, ""
			rec.Result.Recommendations[i] = applied
		}
		if changed {
			if err := runs.putRunEval(tx, rec); err != nil {
				return err
			}
		}
		result = rec
		return nil
	}, r.admissionTxOptions()...)
	if err != nil {
		return domain.RunEvalRecord{}, err
	}
	return result, nil
}

func (r *CatalogRepo) evalWorkflow(projectID, requestID, workflowID string, forceCopy bool, canRead func(string, bool) bool) (domain.WorkflowDefinition, error) {
	wf, ok := r.Workflow(workflowID)
	if !ok {
		return wf, fmt.Errorf("LOOP %q 不存在", workflowID)
	}
	if canRead == nil || !canRead(wf.ProjectID, wf.Shared || wf.Generic) {
		return wf, errors.New("无权读取源 LOOP")
	}
	if !forceCopy && !wf.Generic && !wf.Shared && wf.ProjectID == projectID {
		return wf, nil
	}
	copied, err := r.CopyCatalog(CatalogCopyRequest{ProjectID: projectID, RequestID: requestID, Items: []CatalogCopyItem{{Kind: "workflows", ID: wf.ID, Name: wf.Name + "（评测副本）"}}}, canRead)
	if err != nil {
		return wf, err
	}
	if len(copied.Items) != 1 {
		return wf, errors.New("评测 LOOP 副本缺失")
	}
	wf, ok = r.Workflow(copied.Items[0].TargetID)
	if !ok {
		return wf, errors.New("评测 LOOP 副本缺失")
	}
	return wf, nil
}

func (r *CatalogRepo) applyEvalRecommendation(run domain.Run, projectID, requestID string, rec domain.RunEvalRecommendation, canRead func(string, bool) bool) (domain.RunEvalRecommendation, error) {
	action := domain.NormalizeRunEvalAction(rec.Target, rec.Action)
	switch {
	case strings.HasPrefix(action, "workflow."):
		id := run.WorkflowID
		if _, ok := r.Workflow(strings.TrimSpace(rec.TargetID)); ok {
			id = strings.TrimSpace(rec.TargetID)
		}
		wf, err := r.evalWorkflow(projectID, requestID, id, false, canRead)
		if err != nil {
			return rec, err
		}
		if err := runeval.ApplyRecommendation(rec, &wf, nil); err != nil {
			return rec, err
		}
		if err := r.PutWorkflow(wf); err != nil {
			return rec, err
		}
		rec.AppliedTargetID = wf.ID
	case strings.HasPrefix(action, "agent."):
		id := strings.TrimSpace(rec.TargetID)
		agent, ok := r.Agent(id)
		if !ok {
			for _, node := range run.WorkflowSnapshot.Nodes {
				if node.ID == rec.NodeID {
					id = node.AgentID
					break
				}
			}
			agent, ok = r.Agent(id)
		}
		if !ok {
			return rec, fmt.Errorf("角色 %q 不存在", id)
		}
		if canRead == nil || !canRead(agent.ProjectID, agent.Shared) {
			return rec, errors.New("无权读取源角色")
		}
		if agent.Shared || agent.ProjectID != projectID {
			// Copy the run graph first when it owns this reference. This gives both
			// application orders the same role and keeps the original graph untouched.
			source, exists := r.Workflow(run.WorkflowID)
			mapped := ""
			if exists {
				for _, node := range source.Nodes {
					if node.AgentID != id {
						continue
					}
					wf, err := r.evalWorkflow(projectID, requestID, source.ID, true, canRead)
					if err != nil {
						return rec, err
					}
					for _, copied := range wf.Nodes {
						if copied.ID == node.ID {
							mapped = copied.AgentID
							break
						}
					}
					break
				}
			}
			if mapped == "" {
				copied, err := r.CopyCatalog(CatalogCopyRequest{ProjectID: projectID, RequestID: requestID, Items: []CatalogCopyItem{{Kind: "agents", ID: id, Name: agent.Name + "（评测副本）"}}}, canRead)
				if err != nil {
					return rec, err
				}
				if len(copied.Items) != 1 {
					return rec, errors.New("评测角色副本缺失")
				}
				mapped = copied.Items[0].TargetID
			}
			agent, ok = r.Agent(mapped)
			if !ok {
				return rec, errors.New("评测角色副本缺失")
			}
			// A reused, locally edited graph may intentionally still reference a
			// shared role. Reuse must never turn an evaluation into a source edit.
			if agent.Shared || agent.ProjectID != projectID {
				return rec, errors.New("现有 LOOP 副本仍引用共享或其他项目角色，请先绑定本项目私有角色后再应用评测建议")
			}
		}
		if err := runeval.ApplyRecommendation(rec, nil, &agent); err != nil {
			return rec, err
		}
		if agent.Version < 1 {
			agent.Version = 1
		} else {
			agent.Version++
		}
		if err := r.PutAgent(agent); err != nil {
			return rec, err
		}
		rec.AppliedTargetID = agent.ID
	default:
		return rec, errors.New("unsupported action")
	}
	return rec, nil
}
