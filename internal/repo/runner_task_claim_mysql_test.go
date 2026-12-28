package repo

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// Legacy runners receive input files inline, so a queued task payload can
// exceed MySQL's default 256 KiB sort buffer. Claims and the task list must
// not sort whole rows, or one large task blocks every claim for its provider.
func TestMySQLRunnerTaskClaimWithLargePayload(t *testing.T) {
	dsn := os.Getenv("AGENTFLOW_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("AGENTFLOW_TEST_MYSQL_DSN is not set")
	}
	store, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	prefix := fmt.Sprintf("claim-large-%d", time.Now().UnixNano())
	provider := prefix + "-provider"
	runner := domain.Runner{ID: prefix + "-runner", OwnerUserID: 1, Name: "Large payload runner", Status: domain.RunnerStatusOnline}
	if err := store.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = store.DB.Where("id LIKE ?", prefix+"%").Delete(&runnerTaskRow{}).Error
		_ = store.DeregisterRunner(runner.ID, time.Now().UTC())
	})
	created := time.Now().UTC().Add(-time.Minute)
	ids := []string{prefix + "-older", prefix + "-newer"}
	for i, id := range ids {
		if err := store.PutRunnerTask(domain.RunnerTask{
			ID: id, Provider: provider, Status: domain.RunnerTaskQueued, MaxAttempts: 1,
			Prompt:    strings.Repeat("x", 2<<20),
			CreatedAt: created.Add(time.Duration(i) * time.Second), UpdatedAt: created,
		}); err != nil {
			t.Fatal(err)
		}
	}
	listed := map[string]bool{}
	for _, task := range store.RunnerTasks() {
		listed[task.ID] = len(task.Prompt) == 2<<20
	}
	if !listed[ids[0]] || !listed[ids[1]] {
		t.Fatalf("task list omitted large tasks: %v", listed)
	}
	task, ok, err := store.ClaimRunnerTask(runner.ID, []string{provider}, time.Now().UTC(), time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim with a large queued payload = %v, %v", ok, err)
	}
	if task.ID != ids[0] || task.Status != domain.RunnerTaskLeased || task.Attempt != 1 || len(task.Prompt) != 2<<20 {
		t.Fatalf("claimed %s status=%s attempt=%d prompt=%d, want the oldest task leased with its payload", task.ID, task.Status, task.Attempt, len(task.Prompt))
	}
}

// A JSON filter can make MySQL filesort copy payload even when the result
// contains only id and attempt. Exercise the actual scoped claim transaction.
func TestMySQLScopedClaimLargePayload(t *testing.T) {
	dsn := os.Getenv("AGENTFLOW_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("AGENTFLOW_TEST_MYSQL_DSN is not set")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := Open(dsn)
	must(err)
	defer db.Close()
	tx := db.DB.Begin()
	must(tx.Error)
	defer tx.Rollback()
	store := newStore(tx)
	prefix := fmt.Sprintf("claim-scoped-%d", time.Now().UnixNano())
	must(store.PutUser(domain.User{LoginName: prefix}))
	user, ok := store.UserByLoginName(prefix)
	if !ok {
		t.Fatal("missing claim owner")
	}
	now := time.Now().UTC().Truncate(time.Second)
	until := now.Add(time.Hour)
	runner := domain.Runner{ID: prefix, Name: prefix, OwnerUserID: user.ID, Status: domain.RunnerStatusOnline,
		RunnerVersion: domain.RunnerVersionDefaultSelection, SessionTokenHash: prefix, SessionExpiresAt: &until,
		Runtimes: []domain.RunnerRuntime{{Provider: "codex", Status: "online", AuthMode: domain.RuntimeAuthPersonal}}}
	must(store.PutProject(domain.Project{ID: prefix, Name: prefix, OwnerID: user.ID}))
	must(store.PutRunner(runner))
	must(store.SetRunnerSharedProjects(prefix, user.ID, []string{prefix}))
	store.RunnersRepo.scope = &executionScope{Project: prefix, Runner: prefix, Owner: user.ID}
	ec := domain.TelemetryContext{ProjectID: prefix, ExecutionRunnerID: prefix, ResponsibleUserID: user.ID, ExecutionMode: "runner", RunnerWorkspaceLayout: domain.RunnerWorkspaceLayoutShared, IssueID: prefix}
	must(store.PutRun(domain.Run{ID: prefix, WorkflowID: prefix, ExecutionContext: ec, Status: "running", OwnerInstanceID: prefix, Generation: 1, LeaseUntil: until}))
	sizes := []int{2 << 20, 32}
	for i, n := range sizes {
		task := domain.RunnerTask{ID: fmt.Sprintf("%s-%d", prefix, i), Provider: "codex", RunnerID: prefix, RunID: prefix, NodeID: "work",
			Workspace: "runs/" + prefix + "/workspace", Sandbox: &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{Driver: domain.SandboxDriverDocker}},
			Prompt: strings.Repeat("x", n), CreatedAt: now.Add(time.Duration(i) * time.Second)}
		must(store.QueueRunnerTaskAtLease(task, prefix, 1))
	}
	for i, n := range sizes {
		got, ok, err := store.ClaimRunnerTask(prefix, []string{"codex", "terminal"}, now, time.Minute)
		must(err)
		if !ok || got.ID != fmt.Sprintf("%s-%d", prefix, i) || got.Attempt != 1 || got.LeaseOwner != prefix || got.Prompt != strings.Repeat("x", n) {
			t.Fatalf("unexpected claim %q attempt %d size %d", got.ID, got.Attempt, len(got.Prompt))
		}
	}
}
