package repo

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrAssistantReplyNotFound: the conversation, as its owner holds it, has no
// reply to mark read.
var ErrAssistantReplyNotFound = errors.New("对话不存在或还没有回复")

// assistantSessionReadRow is the latest reply a reader has seen in a
// conversation. The history list marks a reply that completed after it as
// unread until the reader opens the conversation, on any device.
type assistantSessionReadRow struct {
	UserID       int64     `gorm:"column:user_id;primaryKey;autoIncrement:false"`
	SessionID    string    `gorm:"column:session_id;primaryKey;size:64;index:idx_assistant_session_reads_session"`
	GenerationID string    `gorm:"column:generation_id;size:64"`
	Updated      time.Time `gorm:"column:updated_at"`
}

func (assistantSessionReadRow) TableName() string { return "assistant_session_reads" }

// MarkAssistantSessionRead records that the reader has seen the reply of a
// conversation owned by ownerID. Only the latest reply is recorded, so a
// stale tab reporting an older one cannot bring back a mark another tab
// cleared; it reports false and changes nothing.
func (r *AssistantRepo) MarkAssistantSessionRead(readerID, ownerID int64, sessionID, generationID string) (bool, error) {
	sessionID = assistantRecordID(sessionID)
	generationID = strings.TrimSpace(generationID)
	if readerID <= 0 || ownerID <= 0 || sessionID == "" || generationID == "" {
		return false, ErrAssistantReplyNotFound
	}
	var latest assistantGenerationRow
	err := r.DB.Select("generation_id").Where("session_id = ? AND user_id = ?", sessionID, ownerID).Take(&latest).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, ErrAssistantReplyNotFound
	}
	if err != nil {
		return false, err
	}
	if latest.GenerationID != generationID {
		return false, nil
	}
	row := assistantSessionReadRow{UserID: readerID, SessionID: sessionID, GenerationID: generationID, Updated: time.Now().UTC()}
	err = r.DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "session_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"generation_id", "updated_at"}),
	}).Create(&row).Error
	return err == nil, err
}

// Dismissal is personal even when the transcript is shared. Keeping one row
// per instance makes concurrent acknowledgements from two devices idempotent.
type assistantRunAlertRow struct {
	UserID      int64     `gorm:"column:user_id;primaryKey;autoIncrement:false;not null;default:0;comment:关闭提醒的账号 ID"`
	SessionID   string    `gorm:"column:session_id;primaryKey;size:64;not null;default:'';index:idx_assistant_run_alerts_session;comment:会话 ID"`
	AlertKey    string    `gorm:"column:alert_key;primaryKey;size:320;not null;default:'';comment:运行、节点、尝试、返工和状态组成的提醒实例"`
	DismissedAt time.Time `gorm:"column:dismissed_at;type:datetime;not null;default:CURRENT_TIMESTAMP;comment:关闭时间"`
}

func (assistantRunAlertRow) TableName() string { return "assistant_run_alerts" }

func (r *AssistantRepo) DismissRunAlert(userID int64, sessionID, key string) error {
	return r.DB.Clauses(clause.OnConflict{DoNothing: true}).Create(&assistantRunAlertRow{UserID: userID, SessionID: sessionID, AlertKey: key, DismissedAt: time.Now().UTC()}).Error
}

func (r *AssistantRepo) DismissedRunAlerts(userID int64, sessionID string) ([]string, error) {
	keys := []string{}
	err := r.DB.Model(&assistantRunAlertRow{}).Where("user_id = ? AND session_id = ?", userID, sessionID).Pluck("alert_key", &keys).Error
	return keys, err
}
