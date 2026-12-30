package repo

import (
	"agentflow/internal/domain"
	"errors"
	mysql "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
	"testing"
	"time"
)

func TestIndependentLease(t *testing.T) {
	for _, k := range []string{"expired", "duringRetry", "reclaimSameRunner"} {
		t.Run(k, func(t *testing.T) {
			s := newTestRunner(t)
			now := time.Now().UTC().Truncate(time.Second)
			end := now.Add(time.Minute)
			if k == "expired" {
				end = now.Add(-time.Minute)
			}
			if err := s.PutRunnerTask(domain.RunnerTask{ID: "task", Provider: "terminal", Status: domain.RunnerTaskLeased, LeaseOwner: "runner", LeaseUntil: &end, Attempt: 1}); err != nil {
				t.Fatal(err)
			}
			reads := 0
			s.DB.Callback().Query().Before("gorm:query").Register("test:lease", func(tx *gorm.DB) {
				if tx.Statement.Table != "runner_tasks" {
					return
				}
				reads++
				if k == "expired" {
					return
				}
				if reads == 1 {
					tx.AddError(&mysql.MySQLError{Number: 1213})
				}
				if reads == 2 {
					q := tx.Session(&gorm.Session{NewDB: true})
					if k == "duringRetry" {
						tx.AddError(q.Exec("UPDATE runner_tasks SET lease_until=? WHERE id=?", now.Add(-time.Minute), "task").Error)
					} else {
						tx.AddError(q.Exec("UPDATE runner_tasks SET attempt=2 WHERE id=?", "task").Error)
					}
				}
			})
			err := s.StartRunnerTask("task", "runner", now)
			if !errors.Is(err, ErrRunnerTaskLeaseLost) {
				t.Errorf("reads=%d err=%v expected lease lost", reads, err)
			}
		})
	}
}
