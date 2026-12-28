package repo

import (
	"errors"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

// RunIssueAsset is a frozen issue attachment or legacy issue image.
type RunIssueAsset struct {
	ID          string `gorm:"primaryKey;size:32"`
	LegacyImage bool   `gorm:"primaryKey"`
	Name        string `gorm:"size:255"`
	Kind        string `gorm:"size:16"`
	MediaType   string `gorm:"size:128"`
	Data        []byte `gorm:"type:mediumblob"`
}

type runIssueAssetRow struct {
	ObjectID      string `gorm:"size:32;not null;default:'';comment:文件对象编号，空表示数据库正文" json:"-"`
	RunID         string `gorm:"primaryKey;size:64"`
	RunIssueAsset `gorm:"embedded"`
	Position      int
}

func (runIssueAssetRow) TableName() string { return "run_issue_assets" }

func (r *RunsRepo) RunIssueAssets(runID string) ([]RunIssueAsset, error) {
	var rows []runIssueAssetRow
	if err := r.DB.Where("run_id = ?", runID).Order("legacy_image DESC, position, id").Find(&rows).Error; err != nil {
		return nil, err
	}
	assets := make([]RunIssueAsset, 0, len(rows))
	for _, row := range rows {
		if err := loadAsset(r.DB, r.issues.users, row.ObjectID, &row.Data); err != nil {
			return nil, err
		}
		assets = append(assets, row.RunIssueAsset)
	}
	return assets, nil
}

func (r *RunsRepo) RunIssueAsset(runID, assetID string, legacyImage bool) (RunIssueAsset, error) {
	var row runIssueAssetRow
	err := r.DB.Where("run_id = ? AND id = ? AND legacy_image = ?", runID, assetID, legacyImage).Take(&row).Error
	if err == nil {
		err = loadAsset(r.DB, r.issues.users, row.ObjectID, &row.Data)
	}
	return row.RunIssueAsset, err
}

// freezeRunIssueAssets runs in the admission transaction before any worker
// can claim the run. A sub-LOOP uses the inputs its parent was started with.
func (r *RunsRepo) freezeRunIssueAssets(tx *gorm.DB, run domain.Run) error {
	if run.IsWorkspace() || run.ExecutionContext.IssueID == "" {
		return nil
	}
	if parentID := run.ExecutionContext.ParentRunID; parentID != "" {
		return copyRunAssets(tx, run.ID, tx.Table("run_issue_assets").Where("run_id = ?", parentID), "id, legacy_image, name, kind, media_type, position, object_id")
	}
	issueID := run.ExecutionContext.IssueID
	if err := r.issues.lockIssueAttachmentOwner(tx, issueID); err != nil {
		if errors.Is(err, ErrIssueNotFound) {
			return nil
		}
		return err
	}
	if err := copyRunAssets(tx, run.ID, tx.Table("issue_images").Where("issue_id = ?", issueID), "id, 1 AS legacy_image, name, 'image' AS kind, media_type, position, object_id"); err != nil {
		return err
	}
	return copyRunAssets(tx, run.ID, tx.Table("issue_attachments").Where("issue_id = ?", issueID), "id, 0 AS legacy_image, name, kind, media_type, position, object_id")
}

// Read metadata first, then at most one legacy body per insert. Image IDs
// and attachment IDs can overlap in the same parent.
func copyRunAssets(tx *gorm.DB, runID string, source *gorm.DB, columns string) error {
	var rows []runIssueAssetRow
	if err := source.Session(&gorm.Session{}).Select(columns).Order("position,id").Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if row.ObjectID == "" {
			q := source.Session(&gorm.Session{}).Where("id = ?", row.ID)
			if source.Statement.Table == "run_issue_assets" {
				q = q.Where("legacy_image = ?", row.LegacyImage)
			}
			var payload struct{ Data []byte }
			if err := q.Select("data").Take(&payload).Error; err != nil {
				return err
			}
			row.Data = payload.Data
		}
		row.RunID = runID
		if err := saveAsset(tx, &row.ObjectID, &row.Data); err != nil {
			return err
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
	}
	return nil
}
