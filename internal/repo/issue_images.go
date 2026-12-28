package repo

import (
	"agentflow/internal/domain"

	"gorm.io/gorm"
)

type IssueImage struct {
	ID        string `gorm:"primaryKey;size:32" json:"id"`
	Name      string `gorm:"size:255" json:"name"`
	MediaType string `gorm:"size:32" json:"-"`
	Data      []byte `gorm:"type:mediumblob" json:"-"`
}

type issueImageRow struct {
	ObjectID   string `gorm:"size:32;not null;default:'';comment:文件对象编号，空表示数据库正文" json:"-"`
	IssueID    string `gorm:"primaryKey;size:64"`
	IssueImage `gorm:"embedded"`
	Position   int
}

func (issueImageRow) TableName() string { return "issue_images" }

func (r *IssuesRepo) IssueImages(issueID string) ([]IssueImage, error) {
	var images []IssueImage
	err := r.DB.Model(&issueImageRow{}).Select("id", "name").Where("issue_id = ?", issueID).Order("position").Find(&images).Error
	return images, err
}

func (r *IssuesRepo) IssueImage(issueID, imageID string) (IssueImage, error) {
	var row issueImageRow
	err := r.DB.Where("issue_id = ? AND id = ?", issueID, imageID).Take(&row).Error
	if err == nil {
		err = loadAsset(r.DB, r.users, row.ObjectID, &row.Data)
	}
	return row.IssueImage, err
}

func (r *IssuesRepo) CreateIssueWithImages(issue domain.Issue, images []IssueImage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	issue, err := r.prepareIssueForSave(issue, false, false)
	if err != nil {
		return err
	}
	return fileTransaction(r.DB, r.users, func(tx *gorm.DB) error {
		return createIssueWithAssets(tx, issue, images, nil)
	})
}

// PutIssueWithCopiedImages saves the tracker issue before its local predecessor
// is removed. If the predecessor has execution history, both issues keep their images.
func (r *IssuesRepo) PutIssueWithCopiedImages(issue domain.Issue, previousID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	issue, err := r.prepareIssueForSave(issue, false, false)
	if err != nil {
		return err
	}
	return fileTransaction(r.DB, r.users, func(tx *gorm.DB) error {
		if err := upsert(tx, "issues", issueValues(issue)); err != nil {
			return err
		}
		var images []issueImageRow
		if err := tx.Where("issue_id = ?", previousID).Find(&images).Error; err != nil {
			return err
		}
		for _, image := range images {
			image.IssueID = issue.ID
			var exists int64
			if err := tx.Model(&issueImageRow{}).Where("issue_id = ? AND id = ?", image.IssueID, image.ID).Count(&exists).Error; err != nil {
				return err
			}
			if exists > 0 {
				continue
			}
			if err := saveAsset(tx, &image.ObjectID, &image.Data); err != nil {
				return err
			}
			if err := tx.Create(&image).Error; err != nil {
				return err
			}
		}
		return copyIssueAttachmentsTx(tx, previousID, issue.ID)
	})
}
