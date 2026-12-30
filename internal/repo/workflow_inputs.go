package repo

import (
	"encoding/json"
	"errors"

	"agentflow/internal/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func workflowInputFile(run domain.Run, id string) (domain.WorkflowInputBinding, domain.WorkflowInputFile, bool) {
	for _, binding := range run.ExecutionContext.WorkflowInputs {
		for _, file := range binding.Files {
			if file.TargetID == id {
				return binding, file, true
			}
		}
	}
	return domain.WorkflowInputBinding{}, domain.WorkflowInputFile{}, false
}

// Called inside the consumer's ordinary run transaction. Metadata, object
// references/chunks and the new artifact commit together; no source mutation,
// workspace read or unbounded body hydration is needed.
func copyWorkflowInput(tx *gorm.DB, run domain.Run, target domain.Artifact, binding domain.WorkflowInputBinding, file domain.WorkflowInputFile) (domain.Artifact, error) {
	invalid := errors.New("流程输入原件在保存前发生变化")
	var sourceRun runRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "workflow_id", "status", "revision", "execution_context").Where("id = ?", binding.RunID).Take(&sourceRun).Error; err != nil {
		return target, err
	}
	var sourceContext domain.TelemetryContext
	if json.Unmarshal(sourceRun.ExecutionContext, &sourceContext) != nil || sourceRun.Status != "succeeded" || sourceRun.WorkflowID != binding.WorkflowID || sourceRun.Revision != binding.Revision || sourceContext.ProjectID != run.ExecutionContext.ProjectID || sourceContext.IssueID != run.ExecutionContext.IssueID {
		return target, invalid
	}
	var source runArtifactRow
	if err := tx.Where("run_id = ? AND id = ?", binding.RunID, file.SourceID).Take(&source).Error; err != nil {
		return target, err
	}
	if source.NodeID != file.NodeID || source.Name != file.Name || source.Path != file.Path || source.MediaType != file.MediaType || source.Attempt != file.Attempt || source.SHA256 != file.SHA256 || source.SizeBytes != file.Size || source.RepositoryDir != "" ||
		target.NodeID != domain.WorkflowInputNode(binding.Name) || target.Name != file.As || target.Path != file.Path || target.MediaType != file.MediaType || target.SHA256 != file.SHA256 || target.Size != file.Size {
		return target, invalid
	}
	if source.BlobID == "" {
		target.Content = source.Content
		return target, nil
	}
	var blob runArtifactBlobRow
	if err := tx.Where("run_id = ? AND id = ?", binding.RunID, source.BlobID).Take(&blob).Error; err != nil {
		return target, err
	}
	if blob.Size != file.Size || blob.Digest != file.SHA256 {
		return target, invalid
	}
	if blob.ObjectID != "" {
		updated := tx.Model(&fileObjectRow{}).Where("id = ? AND refs > 0 AND size = ? AND digest = ?", blob.ObjectID, blob.Size, blob.Digest).Update("refs", gorm.Expr("refs + 1"))
		if updated.Error != nil {
			return target, updated.Error
		}
		if updated.RowsAffected != 1 {
			return target, ErrFileStorage
		}
	} else {
		if err := tx.Exec("INSERT INTO run_artifact_blob_chunks (run_id, blob_id, sequence, data) SELECT ?, ?, sequence, data FROM run_artifact_blob_chunks WHERE run_id = ? AND blob_id = ?", run.ID, target.ID, binding.RunID, source.BlobID).Error; err != nil {
			return target, err
		}
	}
	blob.RunID, blob.ID = run.ID, target.ID
	if err := tx.Create(&blob).Error; err != nil {
		return target, err
	}
	target.BlobID = blob.ID
	return target, nil
}
