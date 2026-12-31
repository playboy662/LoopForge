package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"

	"github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

func childAdmissionDefinitions() (domain.WorkflowDefinition, domain.WorkflowDefinition) {
	child := domain.WorkflowDefinition{ID: "admission-child", Name: "Child", ProjectID: "platform", SandboxProfileID: "test-native",
		Nodes: []domain.WorkflowNode{{ID: "review", Name: "Review", Type: "approval"}}}
	parent := domain.WorkflowDefinition{ID: "admission-parent", Name: "Parent", ProjectID: "platform", SandboxProfileID: "test-native",
		Nodes: []domain.WorkflowNode{
			{ID: "product", Name: "Product", Type: "approval"},
			{ID: "architecture", Name: "Architecture", Type: "sop", SOPWorkflowID: child.ID, MaxAttempts: 1},
			{ID: "cases", Name: "Cases", Type: "sop", SOPWorkflowID: child.ID, MaxAttempts: 1},
		},
		Edges: []domain.WorkflowEdge{{Source: "product", Target: "architecture", When: "success"}, {Source: "product", Target: "cases", When: "success"}}}
	return parent, child
}

func childAdmissionFixture(t *testing.T) (*Engine, *repo.Store, domain.Run, domain.Run) {
	t.Helper()
	s, err := openPrivateExecutionTestStore()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	e := New(s, runtime.NewManagerWithLimit(t.TempDir(), 2))
	e.ConfigureExecution("admission-test", "isolated", time.Minute, false)
	parent, child := childAdmissionDefinitions()
	for _, wf := range []domain.WorkflowDefinition{child, parent} {
		if err := s.PutWorkflow(wf); err != nil {
			t.Fatal(err)
		}
	}
	r, err := e.startWorkflowDefinitionSeeded(t.Context(), parent, "approved requirement", nil, domain.TelemetryContext{ProjectID: "platform"}, false, func(r *domain.Run) {
		r.Nodes["product"].Status, r.Nodes["product"].Attempt = "succeeded", 1
		r.Nodes["product"].Output = "approved product"
		r.HumanContext = "keep the accepted product and architecture"
		r.Artifacts = append(r.Artifacts, newArtifact(r.ID, "product", 1, "prd", "prd.md", "text/markdown", []byte("approved original")))
	})
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := e.startWithRepositories(t.Context(), child.ID, "architecture in progress", nil, domain.TelemetryContext{ProjectID: "platform", ParentRunID: r.ID, ParentNodeID: "architecture"}, true)
	if err != nil {
		t.Fatal(err)
	}
	r.Nodes["architecture"].ChildRunID, r.Nodes["architecture"].Status = sibling.ID, "running"
	if err := s.PutRun(r); err != nil {
		t.Fatal(err)
	}
	r, _ = s.Run(r.ID)
	return e, s, r, sibling
}

func assertChildAdmissionUnchanged(t *testing.T, s *repo.Store, before ...domain.Run) {
	t.Helper()
	for _, want := range before {
		got, ok := s.Run(want.ID)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("existing run %s changed during admission retry", want.ID)
		}
	}
}

func TestChildAdmissionDeadlockRetry(t *testing.T) {
	deadlock := &mysql.MySQLError{Number: 1213, Message: "deadlock victim"}
	for _, tc := range []struct {
		name, stage string
		fault       error
		failures    int
		cancel      bool
		wantCalls   int
		wantError   bool
	}{
		{"parent-lock", "parent", deadlock, 1, false, 2, false},
		{"run-insert", "runs", deadlock, 1, false, 2, false},
		{"rollback-partial-child", "run_nodes", deadlock, 1, false, 2, false},
		{"exhausted", "parent", deadlock, 10, false, 6, true},
		{"exhausted-partial-child", "run_nodes", deadlock, 10, false, 6, true},
		{"lock-timeout", "parent", &mysql.MySQLError{Number: 1205, Message: "timeout"}, 1, false, 1, true},
		{"ordinary-error", "runs", errors.New("write failed"), 1, false, 1, true},
		{"untyped-deadlock-text", "runs", errors.New("Error 1213: deadlock"), 1, false, 1, true},
		{"cancel-after-deadlock", "parent", deadlock, 1, true, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, s, parent, sibling := childAdmissionFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var ids []string
			var transactions []gorm.ConnPool
			inject := func(tx *gorm.DB, id string) {
				ids, transactions = append(ids, id), append(transactions, tx.Statement.ConnPool)
				if len(ids) <= tc.failures {
					if tc.cancel {
						cancel()
					}
					tx.AddError(tc.fault)
				}
			}
			var childID string
			if err := s.DB.Callback().Query().After("gorm:query").Register("test:child-parent-deadlock", func(tx *gorm.DB) {
				if _, ok := tx.Statement.ConnPool.(*sql.Tx); !ok || tx.Statement.Table != "runs" || len(tx.Statement.Vars) == 0 {
					return
				}
				id, _ := tx.Statement.Vars[0].(string)
				if errors.Is(tx.Error, gorm.ErrRecordNotFound) {
					childID = id
				}
				if tc.stage == "parent" && tx.Error == nil && id == parent.ID {
					inject(tx, childID)
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.DB.Callback().Create().After("gorm:create").Register("test:child-write-deadlock", func(tx *gorm.DB) {
				values, ok := tx.Statement.Dest.(map[string]any)
				if !ok || tx.Statement.Table != tc.stage || tx.Error != nil {
					return
				}
				key := "run_id"
				if tc.stage == "runs" {
					key = "id"
				}
				id, _ := values[key].(string)
				inject(tx, id)
			}); err != nil {
				t.Fatal(err)
			}
			got, err := e.startWithRepositories(ctx, "admission-child", "new cases", nil, domain.TelemetryContext{ProjectID: "platform", ParentRunID: parent.ID, ParentNodeID: "cases"}, true)
			if (err != nil) != tc.wantError || len(ids) != tc.wantCalls {
				t.Fatalf("err=%v, attempts=%d; want error=%v, attempts=%d", err, len(ids), tc.wantError, tc.wantCalls)
			}
			if tc.cancel && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %v", err)
			}
			if tc.name == "exhausted" && (!errors.Is(err, deadlock) || !strings.Contains(err.Error(), "parent run unavailable")) {
				t.Fatalf("parent lock error lost its cause or wrapper: %v", err)
			}
			for i, id := range ids {
				if id == "" || id != ids[0] {
					t.Fatalf("child identity changed: %v", ids)
				}
				for j := 0; j < i; j++ {
					if transactions[j] == transactions[i] {
						t.Fatal("retried in the failed transaction")
					}
				}
			}
			wantRuns := 2
			if !tc.wantError {
				wantRuns++
				if got.ID != ids[0] || got.Revision != 1 || got.AdmissionState != "held" || got.Nodes["review"].Attempt != 0 {
					t.Fatalf("duplicate admission or premature execution: %+v", got)
				}
			}
			if len(s.Runs()) != wantRuns {
				t.Fatalf("unexpected or orphan runs: got %d, want %d", len(s.Runs()), wantRuns)
			}
			if tc.wantError {
				for _, table := range []string{"run_nodes", "run_events", "run_telemetry", "run_artifacts"} {
					var count int64
					if err := s.DB.Table(table).Where("run_id = ?", ids[0]).Count(&count).Error; err != nil || count != 0 {
						t.Fatalf("partial child left in %s: count=%d err=%v", table, count, err)
					}
				}
			}
			assertChildAdmissionUnchanged(t, s, parent, sibling)
		})
	}
}

func TestChildAdmissionAlreadyCanceled(t *testing.T) {
	e, s, parent, sibling := childAdmissionFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := e.startWithRepositories(ctx, "admission-child", "new cases", nil, domain.TelemetryContext{ProjectID: "platform", ParentRunID: parent.ID, ParentNodeID: "cases"}, true)
	if !errors.Is(err, context.Canceled) || len(s.Runs()) != 2 {
		t.Fatalf("canceled start persisted a child: %v", err)
	}
	assertChildAdmissionUnchanged(t, s, parent, sibling)
}

func TestChildAdmissionDoesNotRetryOtherStarts(t *testing.T) {
	for _, workspace := range []bool{false, true} {
		t.Run(fmt.Sprintf("workspace=%t", workspace), func(t *testing.T) {
			e, s, parent, sibling := childAdmissionFixture(t)
			calls := 0
			fault := &mysql.MySQLError{Number: 1213, Message: "deadlock victim"}
			if err := s.DB.Callback().Create().Before("gorm:create").Register("test:unrelated-start", func(tx *gorm.DB) {
				if tx.Statement.Table == "runs" {
					calls++
					tx.AddError(fault)
				}
			}); err != nil {
				t.Fatal(err)
			}
			_, child := childAdmissionDefinitions()
			ec := domain.TelemetryContext{ProjectID: "platform"}
			if workspace {
				ec.ParentRunID = parent.ID
			}
			_, err := e.startWorkflowDefinition(t.Context(), child, "unrelated", nil, ec, workspace)
			if !errors.Is(err, fault) || calls != 1 {
				t.Fatalf("unrelated path retried: calls=%d err=%v", calls, err)
			}
			assertChildAdmissionUnchanged(t, s, parent, sibling)
		})
	}
}

// Exercise a lost COMMIT reply both before and after the server commits. Neither
// case is evidence of a MySQL deadlock rollback and neither may be replayed.
func TestChildAdmissionUnknownCommit(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed=%t", committed), func(t *testing.T) {
			e, s, parent, sibling := childAdmissionFixture(t)
			db, err := s.DB.DB()
			if err != nil {
				t.Fatal(err)
			}
			pool := &childAdmissionCommitPool{DB: db, committed: committed}
			oldStatement, oldConfig := s.DB.Statement.ConnPool, s.DB.Config.ConnPool
			s.DB.Statement.ConnPool, s.DB.Config.ConnPool = pool, pool
			defer func() { s.DB.Statement.ConnPool, s.DB.Config.ConnPool = oldStatement, oldConfig }()
			_, err = e.startWithRepositories(t.Context(), "admission-child", "new cases", nil, domain.TelemetryContext{ProjectID: "platform", ParentRunID: parent.ID, ParentNodeID: "cases"}, true)
			if !errors.Is(err, io.ErrUnexpectedEOF) || pool.commits != 1 {
				t.Fatalf("unknown commit replayed: commits=%d err=%v", pool.commits, err)
			}
			wantRuns := 2
			if committed {
				wantRuns++
			}
			if len(s.Runs()) != wantRuns {
				t.Fatalf("unexpected run count: %d, want %d", len(s.Runs()), wantRuns)
			}
			assertChildAdmissionUnchanged(t, s, parent, sibling)
		})
	}
}

type childAdmissionCommitPool struct {
	*sql.DB
	committed bool
	commits   int
}

func (p *childAdmissionCommitPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &childAdmissionCommitTx{Tx: tx, pool: p}, nil
}

type childAdmissionCommitTx struct {
	*sql.Tx
	pool *childAdmissionCommitPool
}

func (tx *childAdmissionCommitTx) Commit() error {
	tx.pool.commits++
	finish := tx.Tx.Rollback
	if tx.pool.committed {
		finish = tx.Tx.Commit
	}
	if err := finish(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

func TestMySQLChildAdmissionParallel(t *testing.T) {
	dsn := os.Getenv("AGENTFLOW_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("AGENTFLOW_TEST_MYSQL_DSN must point to disposable MySQL")
	}
	config, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.DBName = ""
	admin, err := sql.Open("mysql", config.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	database := fmt.Sprintf("loopforge_child_admission_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE `"+database+"`"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE `" + database + "`"); err != nil {
			t.Error(err)
		}
	})
	config.DBName, config.ParseTime = database, true
	s, err := repo.Open(config.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	for _, err := range []error{
		s.PutProject(domain.Project{ID: "platform", Name: "Admission test", Key: "ADMIT"}),
		s.PutSandbox(domain.SandboxProfile{ID: "test-native", Name: "Admission test", ProjectID: "platform", Driver: domain.SandboxDriverNative}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	parentDefinition, child := childAdmissionDefinitions()
	for _, wf := range []domain.WorkflowDefinition{child, parentDefinition} {
		if err := s.PutWorkflow(wf); err != nil {
			t.Fatal(err)
		}
	}
	e := New(s, runtime.NewManagerWithLimit(t.TempDir(), 2))
	t.Cleanup(func() { drainTestEngine(t, e) })
	parent, err := e.Start(parentDefinition.ID, "two parallel children after product approval")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, s, parent.ID, "waiting")
	// Hold the first two absent child-ID locks before either locks the parent.
	// Under InnoDB REPEATABLE READ this recreates the gap-lock/parent-lock cycle;
	// the database, not this callback, chooses and rolls back the 1213 victim.
	ready := make(chan struct{})
	var arrived, deadlocks atomic.Int32
	var mu sync.Mutex
	identities := map[string]bool{}
	if err := s.DB.Callback().Query().After("gorm:query").Register("test:parallel-child-gap", func(tx *gorm.DB) {
		var mysqlErr *mysql.MySQLError
		if errors.As(tx.Error, &mysqlErr) && mysqlErr.Number == 1213 {
			deadlocks.Add(1)
		}
		if _, ok := tx.Statement.ConnPool.(*sql.Tx); !ok || tx.Statement.Table != "runs" || !errors.Is(tx.Error, gorm.ErrRecordNotFound) || len(tx.Statement.Vars) == 0 {
			return
		}
		id, _ := tx.Statement.Vars[0].(string)
		if !strings.HasPrefix(id, "run-") {
			return
		}
		mu.Lock()
		identities[id] = true
		mu.Unlock()
		n := arrived.Add(1)
		if n == 2 {
			close(ready)
		}
		if n <= 2 {
			select {
			case <-ready:
			case <-time.After(5 * time.Second):
				tx.AddError(errors.New("parallel child barrier timed out"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Callback().Create().After("gorm:create").Register("test:parallel-child-victim", func(tx *gorm.DB) {
		var mysqlErr *mysql.MySQLError
		if errors.As(tx.Error, &mysqlErr) && mysqlErr.Number == 1213 {
			deadlocks.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Approve(parent.ID, "product", "approved original; do not repeat product"); err != nil {
		t.Fatal(err)
	}
	current := waitRun(t, s, parent.ID, 15*time.Second, func(run domain.Run) bool {
		for _, nodeID := range []string{"architecture", "cases"} {
			n := run.Nodes[nodeID]
			if n == nil || n.ChildRunID == "" {
				return false
			}
			child, ok := s.RunState(n.ChildRunID)
			if !ok || child.Status != "waiting" {
				return false
			}
		}
		return true
	})
	if deadlocks.Load() == 0 || current.Nodes["product"].Status != "succeeded" || current.Nodes["product"].Attempt != 1 || len(s.Runs()) != 3 {
		t.Fatalf("deadlocks=%d, runs=%d, parent=%+v", deadlocks.Load(), len(s.Runs()), current)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(identities) != 2 || current.Nodes["architecture"].ChildRunID == current.Nodes["cases"].ChildRunID {
		t.Fatalf("duplicate/orphan child identities: %v", identities)
	}
	for _, nodeID := range []string{"architecture", "cases"} {
		n := current.Nodes[nodeID]
		child, _ := s.Run(n.ChildRunID)
		if n.Attempt != 1 || child.Nodes["review"].Attempt != 1 || !identities[child.ID] || !strings.Contains(child.Input, "approved original") {
			t.Fatalf("child dispatched repeatedly or approval lost: %+v", child)
		}
	}
	var roots int64
	if err := s.DB.Table("runs").Where("admission_state = ? AND quota_parent_run_id = ?", "held", "").Count(&roots).Error; err != nil || roots != 1 {
		t.Fatalf("quota counted twice: roots=%d err=%v", roots, err)
	}
	t.Logf("real InnoDB deadlock victims=%d, missing-ID reads=%d, distinct children=%d", deadlocks.Load(), arrived.Load(), len(identities))
}
