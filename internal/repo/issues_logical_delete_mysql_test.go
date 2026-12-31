package repo

import (
	"agentflow/internal/domain"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Pin each Store to a distinct physical connection. Query the server's wait
// graph from a third connection instead of guessing when a lock was requested.
func mysqlDeleteDispatchStores(t *testing.T, isolation string) (*Store, *Store, *sql.DB, int64, int64) {
	t.Helper()
	dsn := os.Getenv("AGENTFLOW_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated MySQL DSN not configured")
	}
	open := func() (*Store, int64) {
		s, err := Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		db, err := s.DB.DB()
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		if err := s.DB.Exec("SET SESSION TRANSACTION ISOLATION LEVEL " + isolation).Error; err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := s.DB.Raw("SELECT CONNECTION_ID()").Scan(&id).Error; err != nil {
			t.Fatal(err)
		}
		return s, id
	}
	a, aid := open()
	b, bid := open()
	if aid == bid {
		t.Fatal("Stores must use different physical connections")
	}
	monitor, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = monitor.Close() })
	t.Logf("isolation=%s dispatch_connection=%d delete_connection=%d", isolation, aid, bid)
	return a, b, monitor, aid, bid
}

func waitForMySQLIssueLock(t *testing.T, monitor *sql.DB, waiter, blocker int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		var count int
		err := monitor.QueryRowContext(ctx, `SELECT COUNT(*) FROM performance_schema.data_lock_waits w
JOIN performance_schema.threads a ON a.THREAD_ID=w.REQUESTING_THREAD_ID
JOIN performance_schema.threads b ON b.THREAD_ID=w.BLOCKING_THREAD_ID
WHERE a.PROCESSLIST_ID=? AND b.PROCESSLIST_ID=?`, waiter, blocker).Scan(&count)
		if err != nil {
			t.Fatal("cannot observe server lock wait", err)
		}
		if count > 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("server did not observe expected lock wait")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func pauseMySQLIssueLock(t *testing.T, s *Store) (<-chan struct{}, func()) {
	t.Helper()
	locked, release := make(chan struct{}), make(chan struct{})
	var pauseOnce, releaseOnce sync.Once
	name := fmt.Sprintf("issue-race-%d", time.Now().UnixNano())
	if err := s.DB.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "issues" && strings.Contains(tx.Statement.SQL.String(), "FOR UPDATE") {
			pauseOnce.Do(func() { close(locked); <-release })
		}
	}); err != nil {
		t.Fatal(err)
	}
	resume := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() { resume(); _ = s.DB.Callback().Query().Remove(name) })
	return locked, resume
}

func mysqlDeleteOperation(s *Store, id, operation string) error {
	switch operation {
	case "preflight":
		_, err := s.IssueDeletionRuns(id, IssueDeleteNormal)
		return err
	case "force":
		return s.DeleteIssueAfterRunCleanup(id, IssueDeleteForce)
	case "tracker":
		return s.RemoveIssueFromTracker(id)
	default:
		return s.DeleteIssueAfterRunCleanup(id, IssueDeleteNormal)
	}
}

func assertMySQLIssueAndTask(t *testing.T, s *Store, issueID, taskID string, deleted bool, tasks int64) {
	t.Helper()
	var row issueRow
	if err := s.DB.Where("id = ?", issueID).Take(&row).Error; err != nil {
		t.Fatal("physical issue row", err)
	}
	var total, queued int64
	if err := s.DB.Model(&taskRow{}).Where("id = ?", taskID).Count(&total).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Model(&taskRow{}).Where("id = ? AND status = ?", taskID, "queued").Count(&queued).Error; err != nil {
		t.Fatal(err)
	}
	if row.Deleted != deleted || total != tasks || queued != tasks {
		t.Fatalf("physical rows: deleted=%v tasks=%d queued=%d; want deleted=%v tasks=%d queued=%d", row.Deleted, total, queued, deleted, tasks, tasks)
	}
}

func TestMySQLDispatchCommitPreventsIssueDeletion(t *testing.T) {
	for _, isolation := range []string{"REPEATABLE READ", "READ COMMITTED"} {
		t.Run(isolation, func(t *testing.T) {
			dispatch, deletion, monitor, dispatchID, deletionID := mysqlDeleteDispatchStores(t, isolation)
			for _, operation := range []string{"preflight", "normal", "force", "tracker"} {
				for attempt := 0; attempt < 3; attempt++ {
					t.Run(fmt.Sprintf("%s/%d", operation, attempt), func(t *testing.T) {
						id := fmt.Sprintf("synthetic-dispatch-delete-%d", time.Now().UnixNano())
						if err := dispatch.PutProject(domain.Project{ID: id}); err != nil {
							t.Fatal(err)
						}
						if err := dispatch.PutIssue(domain.Issue{ID: id, ProjectID: id}); err != nil {
							t.Fatal(err)
						}
						locked, resume := pauseMySQLIssueLock(t, dispatch)
						dispatched, deleted := make(chan error, 1), make(chan error, 1)
						go func() {
							_, _, err := dispatch.ReserveIssueDispatch(domain.Task{ID: id + "-task", IssueID: id, Status: "queued"})
							dispatched <- err
						}()
						select {
						case <-locked:
						case <-time.After(10 * time.Second):
							t.Fatal("dispatch did not lock issue")
						}
						go func() { deleted <- mysqlDeleteOperation(deletion, id, operation) }()
						waitForMySQLIssueLock(t, monitor, deletionID, dispatchID)
						resume()
						if err := <-dispatched; err != nil {
							t.Fatal("dispatch failed", err)
						}
						err := <-deleted
						// Read the actual rows even if the gate returned the wrong result.
						assertMySQLIssueAndTask(t, deletion, id, id+"-task", false, 1)
						if !errors.Is(err, ErrIssueBusy) {
							t.Fatalf("%s returned %v, want ErrIssueBusy after queued task commit", operation, err)
						}
						t.Logf("%s: dispatch committed, delete rejected, issue live, queued task retained", operation)
					})
				}
			}
		})
	}
}

func TestMySQLIssueDeletionCommitPreventsDispatch(t *testing.T) {
	for _, isolation := range []string{"REPEATABLE READ", "READ COMMITTED"} {
		t.Run(isolation, func(t *testing.T) {
			dispatch, deletion, monitor, dispatchID, deletionID := mysqlDeleteDispatchStores(t, isolation)
			for _, operation := range []string{"normal", "force", "tracker"} {
				t.Run(operation, func(t *testing.T) {
					id := fmt.Sprintf("synthetic-delete-dispatch-%d", time.Now().UnixNano())
					if err := deletion.PutProject(domain.Project{ID: id}); err != nil {
						t.Fatal(err)
					}
					if err := deletion.PutIssue(domain.Issue{ID: id, ProjectID: id}); err != nil {
						t.Fatal(err)
					}
					locked, resume := pauseMySQLIssueLock(t, deletion)
					dispatched, deleted := make(chan error, 1), make(chan error, 1)
					go func() { deleted <- mysqlDeleteOperation(deletion, id, operation) }()
					select {
					case <-locked:
					case <-time.After(10 * time.Second):
						t.Fatal("delete did not lock issue")
					}
					go func() {
						_, _, err := dispatch.ReserveIssueDispatch(domain.Task{ID: id + "-task", IssueID: id, Status: "queued"})
						dispatched <- err
					}()
					waitForMySQLIssueLock(t, monitor, dispatchID, deletionID)
					resume()
					if err := <-deleted; err != nil {
						t.Fatal("delete failed", err)
					}
					if err := <-dispatched; !errors.Is(err, ErrIssueNotFound) {
						t.Fatalf("dispatch returned %v, want ErrIssueNotFound", err)
					}
					assertMySQLIssueAndTask(t, deletion, id, id+"-task", true, 0)
				})
			}
		})
	}
}

// Use distinct Store/connection pools: a process-local repo mutex must not hide
// the lock inversion that occurs between two platform instances under MySQL RR.
func TestMySQLLogicalDeleteAndNumberAllocation(t *testing.T) {
	dsn := os.Getenv("AGENTFLOW_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated MySQL DSN not configured")
	}
	del, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer del.Close()
	create, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer create.Close()
	if err := del.DB.Exec("SET SESSION TRANSACTION ISOLATION LEVEL REPEATABLE READ").Error; err != nil {
		t.Fatal(err)
	}
	if err := create.DB.Exec("SET SESSION TRANSACTION ISOLATION LEVEL REPEATABLE READ").Error; err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 5; n++ {
		project := fmt.Sprintf("synthetic-delete-number-%d-%d", time.Now().UnixNano(), n)
		if err := del.PutProject(domain.Project{ID: project, Name: "Synthetic"}); err != nil {
			t.Fatal(err)
		}
		for _, number := range []int{105, 106} {
			if err := del.PutIssue(domain.Issue{ID: fmt.Sprintf("%s-%d", project, number), ProjectID: project, Number: number}); err != nil {
				t.Fatal(err)
			}
		}
		locked, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		hook := fmt.Sprintf("delete-lock-%d", n)
		if err := del.DB.Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "issues" && strings.Contains(tx.Statement.SQL.String(), "FOR UPDATE") {
				once.Do(func() { close(locked); <-release })
			}
		}); err != nil {
			t.Fatal(err)
		}
		deleted, created := make(chan error, 1), make(chan error, 1)
		go func() { deleted <- del.DeleteIssueAfterRunCleanup(project+"-106", IssueDeleteNormal) }()
		select {
		case <-locked:
		case <-time.After(10 * time.Second):
			t.Fatal("delete did not acquire target lock")
		}
		go func() { created <- create.PutIssue(domain.Issue{ID: project + "-107", ProjectID: project}) }()
		time.Sleep(100 * time.Millisecond)
		close(release)
		for _, done := range []chan error{deleted, created} {
			select {
			case err := <-done:
				if err != nil {
					t.Fatal("concurrent operation failed", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("concurrent operation blocked")
			}
		}
		_ = del.DB.Callback().Query().Remove(hook)
		got, ok := create.Issue(project + "-107")
		if !ok || got.Number != 107 {
			t.Fatalf("next number: %+v", got)
		}
		if err := create.PutIssue(domain.Issue{ID: project + "-reuse", ProjectID: project, Number: 106}); err == nil {
			t.Fatal("deleted number reused")
		}
	}
}

func TestMySQLLogicalDeleteConcurrentAutoNumbers(t *testing.T) {
	dsn := os.Getenv("AGENTFLOW_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated MySQL DSN not configured")
	}
	a, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	p := fmt.Sprintf("synthetic-number-%d", time.Now().UnixNano())
	if err := a.PutProject(domain.Project{ID: p}); err != nil {
		t.Fatal(err)
	}
	if err := a.PutIssue(domain.Issue{ID: p + "-old", ProjectID: p, Number: 1}); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteIssueAfterRunCleanup(p+"-old", IssueDeleteNormal); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	done := make(chan error, 2)
	for i, store := range []*Store{a, b} {
		go func(i int, s *Store) {
			<-start
			done <- s.PutIssue(domain.Issue{ID: fmt.Sprintf("%s-new%d", p, i), ProjectID: p})
		}(i, store)
	}
	close(start)
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("allocation blocked")
		}
	}
	x, _ := a.Issue(p + "-new0")
	y, _ := a.Issue(p + "-new1")
	if x.Number == y.Number || x.Number < 2 || y.Number < 2 {
		t.Fatalf("numbers=%d,%d", x.Number, y.Number)
	}
	t.Logf("distinct connections allocated %d and %d after deleted number 1", x.Number, y.Number)
}
