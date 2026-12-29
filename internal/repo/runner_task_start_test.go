package repo

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"agentflow/internal/domain"
	mysql "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

func TestStartRunnerTaskDeadlock(t *testing.T) {
	deadlock := fmt.Errorf("transaction: %w", &mysql.MySQLError{Number: 1213})
	timeout := &mysql.MySQLError{Number: 1205}
	other := errors.New("1213 is just text")
	for _, tc := range []struct {
		name                     string
		err                      error
		failures, reads, updates int
		want                     error
	}{
		{"retry", deadlock, 1, 2, 2, nil},
		{"read", deadlock, 1, 2, 1, nil},
		{"cancel", deadlock, 1, 2, 1, ErrRunnerTaskLeaseLost},
		{"reassign", deadlock, 1, 2, 1, ErrRunnerTaskLeaseLost},
		{"scope", deadlock, 1, 2, 1, ErrRunnerTaskLeaseLost},
		{"exhaust", deadlock, 6, 6, 6, deadlock},
		{"timeout", timeout, 1, 1, 1, timeout},
		{"other", other, 1, 1, 1, other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestRunner(t)
			now := time.Now().UTC().Truncate(time.Second)
			until := now.Add(time.Minute)
			task := domain.RunnerTask{ID: "task", Provider: "terminal", Status: domain.RunnerTaskLeased, LeaseOwner: "runner", LeaseUntil: &until, Attempt: 1}
			if err := s.PutRunnerTask(task); err != nil {
				t.Fatal(err)
			}
			reads, updates := 0, 0
			// Change the control state before the retry takes its new lock.
			if err := s.DB.Callback().Query().Before("gorm:query").Register("test:start-read", func(tx *gorm.DB) {
				if tx.Statement.Table != "runner_tasks" {
					return
				}
				reads++
				if reads == 1 && tc.name == "read" {
					tx.AddError(deadlock)
				}
				if reads != 2 {
					return
				}
				switch tc.name {
				case "cancel":
					tx.AddError(tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE runner_tasks SET desired_state=? WHERE id=?", domain.RunnerTaskDesiredCancel, task.ID).Error)
				case "reassign":
					tx.AddError(tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE runner_tasks SET lease_owner=? WHERE id=?", "other", task.ID).Error)
				case "scope":
					s.RunnersRepo.scope = &executionScope{Runner: "other"}
				}
			}); err != nil {
				t.Fatal(err)
			}
			// Inject after SQL so a leaked first write is visible on final failure.
			if err := s.DB.Callback().Update().After("gorm:update").Register("test:start-update", func(tx *gorm.DB) {
				if tx.Statement.Table != "runner_tasks" {
					return
				}
				updates++
				if tc.name != "read" && updates <= tc.failures {
					tx.AddError(tc.err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			err := s.StartRunnerTask(task.ID, "runner", now)
			if !errors.Is(err, tc.want) || updates != tc.updates || reads != tc.reads {
				t.Fatalf("err=%v reads=%d updates=%d", err, reads, updates)
			}
			got, ok := s.RunnerTask(task.ID)
			if !ok || got.Attempt != 1 {
				t.Fatal("task missing or claimed twice")
			}
			if tc.want == nil {
				if got.Status != domain.RunnerTaskRunning || got.StartedAt == nil || !got.StartedAt.Equal(now) {
					t.Fatal("incorrect start")
				}
			} else if got.Status != domain.RunnerTaskLeased || got.StartedAt != nil {
				t.Fatal("failed launch persisted")
			}
		})
	}
}
