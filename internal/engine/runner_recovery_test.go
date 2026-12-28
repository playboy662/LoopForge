package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

func TestRunnerTakeoverWaitsForRemoteExit(t *testing.T) {
	for _, tc := range []struct {
		name, provider string
		leased, parked bool
		sameInstance   bool
		approveDuring  string
		docker, expire bool
		dockerExit     string
		manualRetry    bool
	}{
		{name: "script", provider: "terminal"},
		{name: "agent", provider: "codex"},
		{name: "claimed before start", provider: "terminal", leased: true},
		{name: "parked while stopping", provider: "codex", parked: true},
		{name: "restart before lease release", provider: "codex", parked: true, sameInstance: true},
		{name: "parallel approval while stopping", provider: "codex", parked: true, approveDuring: "stop"},
		{name: "parallel approval while live", provider: "codex", approveDuring: "execution"},
		{name: "legacy docker cancellation", provider: "codex", parked: true, approveDuring: "stop", docker: true, manualRetry: true},
		{name: "docker confirmed", provider: "codex", docker: true, dockerExit: domain.RunnerDockerExitConfirmed},
		{name: "docker cleanup failed", provider: "terminal", docker: true, dockerExit: domain.RunnerDockerExitUnconfirmed, manualRetry: true},
		{name: "docker stopped before start", provider: "terminal", docker: true, leased: true},
		{name: "expired runner lease", provider: "terminal", expire: true, manualRetry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, s := newRecoveryEngine(t)
			instance := "replacement"
			if tc.sameInstance {
				instance = "previous"
			}
			e.ConfigureExecution(instance, "host", time.Minute, true)
			now := time.Now().UTC()
			runner := domain.Runner{
				ID: "machine", OwnerUserID: 1, Name: "Machine", Status: domain.RunnerStatusOnline,
				RunnerVersion: domain.RunnerVersionRunLimitConcurrency, MaxConcurrency: 4, LastSeenAt: &now,
				Runtimes: []domain.RunnerRuntime{{Provider: tc.provider, Status: domain.RuntimeStatusOnline, AuthMode: domain.RuntimeAuthLocal}},
			}
			if err := s.PutRunner(runner); err != nil {
				t.Fatal(err)
			}
			node := domain.WorkflowNode{ID: "work", Name: "Work", Type: "script", ScriptLanguage: "shell", Script: "true", MaxAttempts: 1}
			session := ""
			if tc.provider == "codex" {
				agent := domain.AgentDefinition{ID: "agent", Name: "Agent", ExecutorID: "codex"}
				if err := s.PutAgent(agent); err != nil {
					t.Fatal(err)
				}
				node = domain.WorkflowNode{ID: "work", Name: "Work", Type: "agent", AgentID: agent.ID, MaxAttempts: 1}
				session = "original-thread"
			}
			wf := domain.WorkflowDefinition{ID: "wf", Name: "Restart", SandboxSnapshot: &domain.RunnerSandboxSpec{}, Nodes: []domain.WorkflowNode{node}}
			run := domain.Run{
				ID: "interrupted", Status: "running", WorkflowID: wf.ID, WorkflowSnapshot: wf, CreatedAt: now, UpdatedAt: now,
				ExecutionContext: domain.TelemetryContext{
					ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: runner.ID, ExecutionPinned: true,
					RunnerWorkspaceLayout: domain.RunnerWorkspaceLayoutShared, ResponsibleUserID: 1,
				},
				Nodes: map[string]*domain.NodeRun{node.ID: {NodeID: node.ID, Status: "running", StartedAt: now, Attempt: 1, SessionID: session}},
			}
			if tc.parked {
				resetInFlightNodesForResume(&run, "执行实例退出，等待恢复")
			}
			if tc.approveDuring != "" {
				run.WorkflowSnapshot.Nodes = append(run.WorkflowSnapshot.Nodes, domain.WorkflowNode{ID: "gate", Name: "Gate", Type: "approval"})
				run.Nodes["gate"] = &domain.NodeRun{NodeID: "gate", Status: "waiting_approval", Attempt: 1}
			}
			if err := s.PutRun(run); err != nil {
				t.Fatal(err)
			}
			old := domain.RunnerTask{
				ID: "previous", RunnerID: runner.ID, RunID: run.ID, NodeID: node.ID, Provider: tc.provider,
				Workspace: runnerWorkspaceRel(run, node.ID), Command: node.Script,
				Invocation: &domain.RunnerInvocation{RunID: run.ID, NodeID: node.ID, ResumeSessionID: session},
			}
			if tc.docker {
				old.Sandbox = domain.RunnerSandbox(domain.SandboxProfile{Driver: "docker"})
			}
			if err := s.PutRunnerTask(old); err != nil {
				t.Fatal(err)
			}
			claim := func() domain.RunnerTask {
				t.Helper()
				task, ok, err := s.ClaimRunnerTask(runner.ID, []string{tc.provider}, time.Now().UTC(), time.Minute)
				if err != nil || !ok {
					t.Fatalf("claim: ok=%v err=%v", ok, err)
				}
				return task
			}
			if got := claim(); got.ID != old.ID {
				t.Fatalf("first task = %q", got.ID)
			}
			if !tc.leased {
				if err := s.StartRunnerTask(old.ID, runner.ID, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.TryAcquireRunLease(run.ID, "previous", 0, 10*time.Millisecond); err != nil {
				t.Fatal(err)
			}
			owned, _ := s.RunState(run.ID)
			if tc.parked {
				if err := s.CancelRunnerTask(old.ID, now); err != nil {
					t.Fatal(err)
				}
			}
			// A restart may reuse the same host and PID after a crash between
			// parking the node and releasing the scheduler lease.
			if tc.parked && !tc.sameInstance {
				if err := s.ReleaseRunLease(run.ID, "previous", owned.Generation); err != nil {
					t.Fatal(err)
				}
			} else {
				time.Sleep(time.Until(owned.LeaseUntil) + time.Millisecond)
			}
			dispatch := make(chan string, 4)
			e.SetRunnerDispatchNotify(func(provider string) { dispatch <- provider })
			var controls int
			e.SetRunnerControlNotify(func(id, taskID, state string) {
				if id == runner.ID && taskID == old.ID && state == domain.RunnerTaskDesiredCancel {
					controls++
				}
			})
			approve := func() {
				t.Helper()
				if err := e.Approve(run.ID, "gate", "approved"); err != nil {
					t.Fatal(err)
				}
				if got, _ := s.RunState(run.ID); got.Nodes["gate"].Status != "succeeded" {
					t.Fatal("lost approval of the parallel branch")
				}
			}
			for scan := range 2 {
				if resumed := e.ResumeInterruptedRuns(); len(resumed) != 0 {
					t.Fatalf("resumed before runner acknowledged cancellation: %v", resumed)
				}
				if tc.approveDuring == "stop" && scan == 0 {
					approve()
				}
				state, err := s.RenewRunnerTaskLease(old.ID, runner.ID, time.Minute, time.Now().UTC())
				if err != nil || state != domain.RunnerTaskDesiredCancel {
					t.Fatalf("runner did not receive durable stop: state=%q err=%v", state, err)
				}
				if tc.leased && s.StartRunnerTask(old.ID, runner.ID, time.Now().UTC()) == nil {
					t.Fatal("a canceled task started after its preparation phase")
				}
				got, _ := s.RunState(run.ID)
				if got.OwnerInstanceID != "" || e.isRunSchedulerActive(run.ID) || got.Nodes[node.ID].Status != run.Nodes[node.ID].Status || len(s.RunnerTasks()) != 1 {
					t.Fatalf("recovery changed the in-flight node or dispatched a duplicate: owner=%q node=%+v", got.OwnerInstanceID, got.Nodes[node.ID])
				}
			}
			if (!tc.parked && controls != 1) || (tc.parked && controls != 0) {
				t.Fatalf("unexpected stop notifications: %d", controls)
			}
			if tc.expire {
				if _, err := s.ExpireRunnerTasks(time.Now().UTC().Add(2 * time.Minute)); err != nil {
					t.Fatal(err)
				}
			} else {
				status := domain.RunnerTaskCanceled
				var report *domain.RunnerTaskOutputs
				if tc.dockerExit != "" {
					report = &domain.RunnerTaskOutputs{DockerExit: tc.dockerExit}
					if tc.dockerExit == domain.RunnerDockerExitUnconfirmed {
						status = domain.RunnerTaskFailed
					}
				}
				if err := s.CompleteRunnerTask(old.ID, runner.ID, status, nil, "", "", nil, report, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			}
			attempt := 1
			// A stopped process may already have performed writes. Only
			// a task canceled before Start can resume automatically.
			if !tc.leased && !tc.manualRetry {
				e.ResumeInterruptedRuns()
				state := waitRun(t, s, run.ID, 3*time.Second, func(r domain.Run) bool { return r.Nodes[node.ID].Status == "failed" && !e.isRunSchedulerActive(run.ID) })
				if state.Nodes[node.ID].Status != "failed" || len(s.RunnerTasks()) != 1 {
					t.Fatal("automatically repeated a started command")
				}
				if err := e.Retry(run.ID, node.ID, "operator checked earlier writes", ""); err != nil {
					t.Fatal(err)
				}
				attempt++
			} else if tc.manualRetry {
				_, err := e.awaitRunnerTask(t.Context(), old.ID, nil)
				if err == nil || shouldRetryFailedAttempt(domain.WorkflowNode{MaxAttempts: 3}, 1, err) {
					t.Fatal("an active scheduler could automatically retry the same task")
				}
				for range 2 {
					if resumed := e.ResumeInterruptedRuns(); len(resumed) != 0 {
						t.Fatalf("resumed without proof of process exit: %v", resumed)
					}
				}
				got, _ := s.RunState(run.ID)
				if got.Status != "failed" || got.Nodes[node.ID].Status != "failed" || !strings.Contains(got.Nodes[node.ID].Error, old.ID) ||
					got.OwnerInstanceID != "" || len(s.RunnerTasks()) != 1 || e.isRunSchedulerActive(run.ID) {
					t.Fatalf("expected a retryable stop for %s, got status=%s node=%+v", old.ID, got.Status, got.Nodes[node.ID])
				}
				if err := e.Retry(run.ID, node.ID, "verified previous process exited", ""); err != nil {
					t.Fatal(err)
				}
				attempt++
			} else if resumed := e.ResumeInterruptedRuns(); len(resumed) != 1 || resumed[0] != run.ID {
				t.Fatalf("not resumed after runner exit: %v", resumed)
			}
			select {
			case <-dispatch:
			case <-time.After(5 * time.Second):
				got, _ := s.RunState(run.ID)
				t.Fatalf("no replacement: %+v", got.Nodes[node.ID])
			}
			next := claim()
			if next.ID == old.ID || next.NodeID != node.ID || next.Workspace != old.Workspace || next.Invocation == nil || next.Invocation.InvocationID == "" || next.Invocation.ResumeSessionID != session {
				t.Fatalf("wrong replacement: id=%s node=%s workspace=%s", next.ID, next.NodeID, next.Workspace)
			}
			if err := s.StartRunnerTask(next.ID, runner.ID, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			if tc.approveDuring == "execution" {
				approve()
				if task, ok := s.RunnerTaskControl(next.ID); !ok || task.DesiredState != "" || !e.isRunSchedulerActive(run.ID) {
					t.Fatal("approval interrupted a live parallel branch")
				}
			}
			var outputs *domain.RunnerTaskOutputs
			if tc.provider == "codex" {
				outputs = &domain.RunnerTaskOutputs{Files: map[string]string{
					next.Invocation.GateResultPath: `{"decision":"pass","reason":"finished"}`,
				}}
			}
			if err := s.CompleteRunnerTask(next.ID, runner.ID, domain.RunnerTaskSuccess, nil, "finished", "", nil, outputs, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			e.NotifyRunnerTaskChanged(next.ID)
			got := waitRun(t, s, run.ID, 5*time.Second, func(r domain.Run) bool { return domain.TerminalRunStatus(r.Status) })
			if nr := got.Nodes[node.ID]; got.Status != "succeeded" || nr.Attempt != attempt || nr.Output != "finished" {
				t.Fatalf("unexpected recovery outcome: run=%s node=%+v", got.Status, nr)
			}
		})
	}
}

func TestRunnerTakeoverStaleDecisionCannotStopANewerLease(t *testing.T) {
	t.Parallel()
	e, s := newRecoveryEngine(t)
	old, err := e.acquireLease(leaseRun(t, s, "run", "running", "running"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseRunLease(old.ID, old.OwnerInstanceID, old.Generation); err != nil {
		t.Fatal(err)
	}
	next, err := e.acquireLease(old)
	if err != nil {
		t.Fatal(err)
	}
	task := domain.RunnerTask{ID: "new", RunID: next.ID, NodeID: "node", Provider: "terminal"}
	if err := s.QueueRunnerTaskAtLease(task, next.OwnerInstanceID, next.Generation); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.claimResumption(old); ok {
		t.Fatal("stale decision started a scheduler")
	}
	if got, ok := s.RunnerTaskControl(task.ID); !ok || got.Status != domain.RunnerTaskQueued {
		t.Fatalf("stale decision stopped the new owner's task: %q", got.Status)
	}
}

func TestRunnerTakeoverIsolatesQueueAndMaintenance(t *testing.T) {
	t.Parallel()
	e, s := newRecoveryEngine(t)
	r := leaseRun(t, s, "interrupted", "running", "running")
	for _, task := range []domain.RunnerTask{
		{ID: "queued", RunID: r.ID, NodeID: "node", Provider: "terminal"},
		{ID: "other", RunID: "other-run", NodeID: "node", Provider: "terminal"},
		{ID: "archive", RunID: r.ID, NodeID: "node", Provider: "terminal", Action: domain.RunnerTaskActionArchivePreview},
	} {
		if err := s.PutRunnerTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if resumed := e.ResumeInterruptedRuns(); len(resumed) != 0 {
		t.Fatalf("recovered on a scan with outstanding work: %v", resumed)
	}
	for id, want := range map[string]string{"queued": domain.RunnerTaskCanceled, "other": domain.RunnerTaskQueued, "archive": domain.RunnerTaskQueued} {
		if task, ok := s.RunnerTaskControl(id); !ok || task.Status != want {
			t.Errorf("task %s: status=%q, want %q", id, task.Status, want)
		}
	}
	if resumed := e.ResumeInterruptedRuns(); len(resumed) != 1 || resumed[0] != r.ID {
		t.Fatalf("unrelated tasks blocked recovery: %v", resumed)
	}
}

func TestRetrySafetyInterruptedReceipt(t *testing.T) {
	for _, kind := range []string{"success", "credits", "unknown", "expired", "never-started", "valid", "wrong-id", "multiple", "clock-skew"} {
		t.Run(kind, func(t *testing.T) {
			e, s := newRecoveryEngine(t)
			e.ConfigureExecution("other", "host", time.Minute, true)
			must := func(err error) {
				if err != nil {
					t.Fatal(err)
				}
			}

			now := time.Now().UTC().Add(-time.Minute)
			r := domain.Runner{ID: "machine", OwnerUserID: 1, Name: "fake", Status: "online", RunnerVersion: domain.RunnerVersionRunLimitConcurrency, MaxConcurrency: 4, LastSeenAt: &now, Runtimes: []domain.RunnerRuntime{{Provider: "codex", Status: "online", AuthMode: domain.RuntimeAuthLocal}}}
			must(s.PutRunner(r))
			must(s.PutAgent(domain.AgentDefinition{ID: "agent", Name: "agent", ExecutorID: "codex"}))
			wf := domain.WorkflowDefinition{ID: "wf", Name: "restart", SandboxSnapshot: &domain.RunnerSandboxSpec{}, Nodes: []domain.WorkflowNode{{ID: "work", Type: "agent", AgentID: "agent", MaxAttempts: 1}}}
			run := domain.Run{ID: "from-crash", WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "running", CreatedAt: now, UpdatedAt: now, ExecutionContext: domain.TelemetryContext{ResponsibleUserID: 1, ExecutionMode: "runner", ExecutionRunnerID: r.ID, ExecutionPinned: true, RunnerWorkspaceLayout: domain.RunnerWorkspaceLayoutShared}, Nodes: map[string]*domain.NodeRun{"work": {NodeID: "work", Status: "running", StartedAt: now, Attempt: 1, SessionID: "thread"}}}
			must(s.PutRun(run))
			old := domain.RunnerTask{ID: "old", RunnerID: r.ID, RunID: run.ID, NodeID: "work", Provider: "codex", Workspace: runnerWorkspaceRel(run, "work"), Invocation: &domain.RunnerInvocation{RunID: run.ID, NodeID: "work", ResumeSessionID: "thread"}}
			if kind == "valid" || kind == "multiple" || kind == "clock-skew" {
				old.Invocation.InvocationID = "work-1-1"
			}
			if kind == "wrong-id" {
				old.Invocation.InvocationID = "work-2-1"
			}
			must(s.PutRunnerTask(old))
			_, ok, err := s.ClaimRunnerTask(r.ID, []string{"codex"}, time.Now().UTC(), time.Minute)
			must(err)
			if !ok {
				t.Fatal("claim")
			}
			if kind != "never-started" {
				must(s.StartRunnerTask(old.ID, r.ID, time.Now().UTC()))
			}
			if kind == "expired" || kind == "never-started" {
				_, err := s.ExpireRunnerTasks(time.Now().UTC().Add(2 * time.Minute))
				must(err)
			} else {
				status := domain.RunnerTaskFailed
				msg := "unexpected EOF"
				if kind == "success" || kind == "valid" || kind == "wrong-id" || kind == "multiple" || kind == "clock-skew" {
					status = domain.RunnerTaskSuccess
					msg = ""
				}
				if kind == "credits" {
					msg = "insufficient credits"
				}
				outputs := &domain.RunnerTaskOutputs{}
				if kind != "success" {
					outputs.Files = map[string]string{gateResultPath("work", 1): `{"decision":"pass","reason":"receipt"}`}
				}
				must(s.CompleteRunnerTask(old.ID, r.ID, status, nil, "partial", msg, nil, outputs, time.Now().UTC()))
				if kind == "clock-skew" {
					receipt, _ := s.RunnerTask(old.ID)
					receipt.CreatedAt = now.Truncate(time.Millisecond).Add(-time.Millisecond)
					must(s.PutRunnerTask(receipt))
				}
				if kind == "multiple" {
					copy, _ := s.RunnerTask(old.ID)
					copy.ID = "another"
					must(s.PutRunnerTask(copy))
				}
			}
			ch := make(chan string, 4)
			e.SetRunnerDispatchNotify(func(p string) { ch <- p })
			ids := e.ResumeInterruptedRuns()
			if kind == "never-started" {
				select {
				case <-ch:
				case <-time.After(3 * time.Second):
					t.Fatal("never started not recovered")
				}
			} else {
				waitRun(t, s, run.ID, 3*time.Second, func(r domain.Run) bool { return r.Status != "running" })
			}
			got, _ := s.RunState(run.ID)
			existing, _ := s.RunnerTask(old.ID)
			n := 0
			for _, q := range s.RunnerTasks() {
				if q.ID != "another" && q.ID != old.ID && q.RunID == run.ID && q.NodeID == "work" {
					n++
					must(s.CancelRunnerTask(q.ID, time.Now()))
					e.NotifyRunnerTaskChanged(q.ID)
				}
			}
			t.Logf("old=%s/%s recovered=%d node=%s attempt=%d new tasks=%d", kind, existing.Status, len(ids), got.Nodes["work"].Status, got.Nodes["work"].Attempt, n)
			nr := got.Nodes["work"]
			if kind == "valid" && (nr.Status != "succeeded" || nr.Output != "partial") {
				t.Fatal("valid receipt not consumed", nr)
			}
			if kind == "success" && nr.Status != "waiting_approval" {
				t.Fatal("skipped missing gate")
			}
			if kind != "valid" && kind != "never-started" && kind != "success" && nr.Status != "failed" {
				t.Fatal("unknown outcome", nr.Status)
			}
			if n > 0 && kind != "never-started" {
				t.Error("re-dispatched previous attempt despite stored receipt")
			}
		})
	}
}

func TestRetrySafetyScriptReceiptTakeover(t *testing.T) {
	for _, kind := range []string{"confirmed", "early", "failed-early", "inverted-start", "inverted-end", "missing-id"} {
		t.Run(kind, func(t *testing.T) {
			first, s := newRecoveryEngine(t)
			first.ConfigureExecution("original", "host", time.Minute, true)
			must := func(err error) {
				if err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now().UTC().Add(-time.Minute)
			machine := domain.Runner{ID: "machine", Name: "machine", OwnerUserID: 1, Status: "online", LastSeenAt: &now, RunnerVersion: domain.RunnerVersionRunLimitConcurrency, MaxConcurrency: 4, Runtimes: []domain.RunnerRuntime{{Provider: "terminal", Status: "online"}}}
			must(s.PutRunner(machine))
			node := domain.WorkflowNode{ID: "work", Type: "script", ScriptLanguage: "shell", Script: "echo fixture", MaxAttempts: 1}
			wf := domain.WorkflowDefinition{ID: "wf", Name: "script", SandboxSnapshot: &domain.RunnerSandboxSpec{}, Nodes: []domain.WorkflowNode{node}}
			run := domain.Run{ID: "interrupted", WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "running", CreatedAt: now, UpdatedAt: now, ExecutionContext: domain.TelemetryContext{ResponsibleUserID: 1, ExecutionMode: "runner", ExecutionRunnerID: machine.ID, ExecutionPinned: true, RunnerWorkspaceLayout: domain.RunnerWorkspaceLayoutShared}, Nodes: map[string]*domain.NodeRun{"work": {NodeID: "work", Status: "running", Attempt: 2, StartedAt: now}}}
			must(s.PutRun(run))
			must(s.TryAcquireRunLease(run.ID, "original", 1, time.Minute))
			run, _ = s.RunState(run.ID)
			targets, err := executionTargets(run, "")
			must(err)
			command := first.bindScriptContext(run, node.ID, bindExecutionTarget(node.Script, targets[0]))
			first.SetRunnerDispatchNotify(func(string) {
				task, ok, err := s.ClaimRunnerTask(machine.ID, []string{"terminal"}, time.Now(), time.Minute)
				must(err)
				if !ok || task.Invocation == nil || task.Invocation.InvocationID != "work-2-1" {
					t.Fatal("missing dispatch identity")
				}
				must(s.StartRunnerTask(task.ID, machine.ID, time.Now().UTC()))
				must(s.CompleteRunnerTask(task.ID, machine.ID, domain.RunnerTaskSuccess, nil, "confirmed", "", nil, nil, time.Now().UTC()))
			})
			sb := &runEnvironment{sandbox: &cvESandbox{id: "sb", workspace: t.TempDir()}}
			_, err = first.dispatchRunnerScript(t.Context(), machine.ID, run, run.Generation, node.ID, "work-2-1", runnerWorkspaceRel(run, node.ID), "shell", command, "", nil, sb, "", "", "", domain.AgentAssetBundle{}, nil)
			must(err)
			receipt := s.RunnerTasks()[0]
			if receipt.Invocation.InvocationID != "work-2-1" {
				t.Fatal("completion lost invocation")
			}
			early := now.Truncate(time.Millisecond).Add(-time.Millisecond)
			switch kind {
			case "early", "failed-early":
				receipt.CreatedAt = early
				if kind == "failed-early" {
					receipt.Status = domain.RunnerTaskFailed
					receipt.Error = "unexpected EOF"
				}
			case "inverted-start":
				receipt.StartedAt = &early
			case "inverted-end":
				receipt.CompletedAt = &early
			case "missing-id":
				receipt.Invocation.InvocationID = ""
			}
			if kind != "confirmed" {
				must(s.PutRunnerTask(receipt))
			}
			must(s.ReleaseRunLease(run.ID, "original", run.Generation))
			second := New(s, runtime.NewManager(t.TempDir()))
			second.ConfigureExecution("second", "host", time.Minute, true)
			defer second.Drain(context.Background())
			third := New(s, runtime.NewManager(t.TempDir()))
			third.ConfigureExecution("third", "host", time.Minute, true)
			defer third.Drain(context.Background())
			winners := make(chan int, 2)
			for _, e := range []*Engine{second, third} {
				go func() { winners <- len(e.ResumeInterruptedRuns()) }()
			}
			if n := <-winners + <-winners; n != 1 {
				t.Fatalf("takeover count %d", n)
			}
			got := waitRun(t, s, run.ID, 4*time.Second, func(r domain.Run) bool { return r.Status != "running" })
			n := got.Nodes[node.ID]
			t.Log(kind, n.Status, n.Attempt, "tasks", len(s.RunnerTasks()))
			if len(s.RunnerTasks()) != 1 || n.Attempt != 2 {
				t.Fatal("replayed")
			}
			switch kind {
			case "confirmed":
				if n.Status != "succeeded" || n.Output != "confirmed" {
					t.Fatalf("not consumed %s %s", n.Status, n.Error)
				}
			case "missing-id":
				if !n.AwaitingRetryDecision() || n.Output != "" {
					t.Fatal("unverified receipt")
				}
			default:
				if n.Status != "failed" {
					t.Fatal("bad receipt accepted")
				}
			}
		})
	}
}
