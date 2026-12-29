package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func cvERunner(t *testing.T, e *Engine, id string, status string, providers ...string) domain.Runner {
	t.Helper()
	r := domain.Runner{ID: id, Name: id, Status: status, RunnerVersion: domain.RunnerVersionWorkspaceOwnerPreparation}
	for _, provider := range providers {
		r.Runtimes = append(r.Runtimes, domain.RunnerRuntime{Provider: provider, Status: "ready", AuthMode: domain.RuntimeAuthLocal})
	}
	if err := e.repo.PutRunner(r); err != nil {
		t.Fatal(err)
	}
	return r
}

func cvERunnerRun(id, runnerID string) domain.Run {
	return domain.Run{
		ID: id, Status: "failed",
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "wf", SandboxProfileID: "test-native"},
		ExecutionContext: domain.TelemetryContext{
			ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: runnerID,
			RunnerWorkspaceLayout: domain.RunnerWorkspaceLayoutShared, ResponsibleUserID: 1,
		},
		Nodes: map[string]*domain.NodeRun{},
	}
}

func leaseRunnerDispatch(t *testing.T, e *Engine, run domain.Run) domain.Run {
	t.Helper()
	run.Status = "running"
	if err := e.repo.PutRun(run); err != nil {
		t.Fatal(err)
	}
	owned, err := e.acquireLease(run)
	if err != nil {
		t.Fatal(err)
	}
	return owned
}

func TestRunnerCallbacksPathsBindingsAndReconnect(t *testing.T) {
	e, _ := cvEEngine(t)
	var dispatched, controlled string
	e.SetRunnerDispatchNotify(func(provider string) { dispatched = provider })
	e.notifyRunnerDispatch("codex")
	if dispatched != "codex" {
		t.Fatal(dispatched)
	}
	e.SetRunnerControlNotify(func(runnerID, taskID, state string) { controlled = runnerID + taskID + state })
	e.notifyRunnerControl("", "task", "cancel")
	if controlled != "" {
		t.Fatal("empty runner notified")
	}
	e.notifyRunnerControl("runner", "task", "cancel")
	if controlled != "runnertaskcancel" {
		t.Fatal(controlled)
	}

	legacy := cvERunnerRun("run/path", "runner")
	legacy.ExecutionContext.RunnerWorkspaceLayout = ""
	if got := runnerWorkspaceRel(legacy, "node/x"); got != "runs/run-path/node-x" {
		t.Fatal(got)
	}
	shared := legacy
	shared.ExecutionContext.RunnerWorkspaceLayout = domain.RunnerWorkspaceLayoutShared
	if got := runnerWorkspaceRel(shared, "ignored"); got != "runs/run-path/workspace" {
		t.Fatal(got)
	}
	if got := runnerPreviewWorkspaceRel(legacy); got != "runs/run-path" {
		t.Fatal(got)
	}
	if shellSingleQuote("a'b") != `'a'"'"'b'` {
		t.Fatal(shellSingleQuote("a'b"))
	}
	if resolveRunnerResumeSessionID(domain.Run{Nodes: map[string]*domain.NodeRun{"n": {ResumeSessionID: "old"}}}, "n", runtime.InvocationOptions{ResumeSessionID: " new "}) != "new" {
		t.Fatal("option resume ID did not win")
	}
	if resolveRunnerResumeSessionID(domain.Run{Nodes: map[string]*domain.NodeRun{"n": {ResumeSessionID: " old "}}}, "n", runtime.InvocationOptions{}) != "old" {
		t.Fatal("node resume ID missing")
	}

	invocation := &domain.RunnerInvocation{}
	run := domain.Run{
		Repository: domain.RepositoryContext{RepositoryID: "legacy", CloneURL: "https://legacy", BaseBranch: "main", WorkBranch: "work"},
	}
	bindRunnerRepositories(invocation, run, " Name ", " mail ")
	if invocation.Repository == nil || invocation.Repository.GitToken != "" || invocation.GitUserName != "Name" {
		t.Fatalf("legacy binding = %+v", invocation)
	}
	invocation = &domain.RunnerInvocation{}
	run.Repositories = []domain.RepositoryContext{{RepositoryID: "one", CloneURL: "https://one", WorkspaceDir: "one"}, {RepositoryID: "skip"}}
	bindRunnerRepositories(invocation, run, "", "")
	if len(invocation.Repositories) != 1 || invocation.Repositories[0].Dir != "one" {
		t.Fatalf("bindings = %+v", invocation.Repositories)
	}
	bindRunnerRepositories(nil, run, "", "")

	if err := e.requireRunnerProvider("missing", "codex"); err == nil {
		t.Fatal("missing runner accepted")
	}
	cvERunner(t, e, "offline", domain.RunnerStatusOffline, "codex")
	if err := e.requireRunnerProvider("offline", "codex"); err == nil {
		t.Fatal("offline runner accepted")
	}
	cvERunner(t, e, "online", domain.RunnerStatusOnline, "terminal", "codex")
	if err := e.requireRunnerProvider("online", "claude-code"); err == nil {
		t.Fatal("unsupported provider accepted")
	}
	if err := e.requireRunnerProvider("online", "codex"); err != nil {
		t.Fatal(err)
	}
	reconnect := cvERunnerRun("reconnect", "missing")
	reconnect.WorkflowSnapshot.Nodes = []domain.WorkflowNode{{ID: "script", Type: "script"}, {ID: "agent", Type: "agent", AgentID: "missing"}}
	if err := e.validateExecutionReconnect(reconnect, "script"); err == nil {
		t.Fatal("missing reconnect runner accepted")
	}
	reconnect.ExecutionContext.ExecutionRunnerID = "offline"
	if err := e.validateExecutionReconnect(reconnect, "script"); err == nil {
		t.Fatal("offline reconnect accepted")
	}
	reconnect.ExecutionContext.ExecutionRunnerID = "online"
	if err := e.validateExecutionReconnect(reconnect, "unknown"); err == nil {
		t.Fatal("unknown node accepted")
	}
	if err := e.validateExecutionReconnect(reconnect, "agent"); err == nil {
		t.Fatal("missing agent accepted")
	}
	if err := e.validateExecutionReconnect(reconnect, "script"); err != nil {
		t.Fatal(err)
	}
	reconnect.ExecutionContext.ExecutionMode = domain.ExecutionModeCloud
	if err := e.validateExecutionReconnect(reconnect, "anything"); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerQueueAwaitEventsAndArtifacts(t *testing.T) {
	e, _ := cvEEngine(t)
	cvERunner(t, e, "runner", domain.RunnerStatusOnline, "terminal", "codex")
	run := cvERunnerRun("queue-run", "runner")

	if err := e.queueRunnerRunCleanup(domain.Run{ID: "cloud", ExecutionContext: domain.TelemetryContext{ExecutionMode: domain.ExecutionModeCloud}}); err != nil {
		t.Fatal(err)
	}
	missing := cvERunnerRun("missing-runner", "gone")
	if err := e.queueRunnerRunCleanup(missing); err != nil {
		t.Fatal(err)
	}
	if err := e.queueRunnerRunCleanup(run); err != nil {
		t.Fatal(err)
	}
	if err := e.queueRunnerRunCleanup(run); err != nil {
		t.Fatal(err)
	}
	if task, ok := e.repo.RunnerTask("rt-cleanup-queue-run"); !ok || task.Action != domain.RunnerTaskActionCleanupRun {
		t.Fatalf("cleanup task = %+v %v", task, ok)
	}
	if err := e.queueRunnerPreviewArchive(domain.Run{ExecutionContext: domain.TelemetryContext{ExecutionMode: domain.ExecutionModeCloud}}, domain.RunnerPreviewArchiveSpec{}); err == nil {
		t.Fatal("cloud preview archive accepted")
	}
	if err := e.queueRunnerPreviewArchive(missing, domain.RunnerPreviewArchiveSpec{}); err == nil {
		t.Fatal("missing preview runner accepted")
	}
	spec := domain.RunnerPreviewArchiveSpec{PreviewID: "p", RunID: run.ID, SourcePath: "dist"}
	if err := e.queueRunnerPreviewArchive(run, spec); err != nil {
		t.Fatal(err)
	}
	if err := e.queueRunnerPreviewArchive(run, spec); err != nil {
		t.Fatal(err)
	}

	success := domain.RunnerTask{ID: "done", RunnerID: "runner", Provider: "codex", Status: domain.RunnerTaskSuccess, Result: "ok"}
	if err := e.repo.PutRunnerTask(success); err != nil {
		t.Fatal(err)
	}
	got, err := e.awaitRunnerTask(context.Background(), success.ID, nil)
	if err != nil || got.Result != "ok" {
		t.Fatalf("await = %+v %v", got, err)
	}
	if _, err := e.awaitRunnerTask(context.Background(), "missing", nil); err == nil {
		t.Fatal("missing task awaited")
	}
	ctx, cancel := context.WithCancel(context.Background())
	pending := domain.RunnerTask{ID: "pending", RunnerID: "runner", Provider: "terminal", Status: domain.RunnerTaskQueued}
	if err := e.repo.PutRunnerTask(pending); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := e.awaitRunnerTask(ctx, pending.ID, func(domain.TelemetryEvent) {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel await = %v", err)
	}

	now := time.Now().UTC()
	task := domain.RunnerTask{Provider: "codex"}
	events := []domain.RunnerTaskEvent{
		{Seq: 1, Type: "observation", Data: `{"name":"model.done","message":"done"}`, Ts: now},
		{Seq: 2, Type: "observation", Data: `{bad`, Ts: now},
		{Seq: 3, Type: "stdout", Data: "hello", Ts: now},
		{Seq: 4, Type: "stderr", Data: "bad", Ts: now},
		{Seq: 5, Type: "other", Data: "skip", Ts: now},
	}
	var observed []domain.TelemetryEvent
	if after := bridgeRunnerEventsToSink(task, events, 0, func(event domain.TelemetryEvent) { observed = append(observed, event) }); after != 5 || len(observed) != 3 {
		t.Fatalf("bridge after/observed = %d/%d", after, len(observed))
	}
	if after := bridgeRunnerEventsToSink(task, events, 2, nil); after != 5 {
		t.Fatalf("nil bridge after = %d", after)
	}
	task.Invocation = &domain.RunnerInvocation{Executor: domain.ExecutorDefinition{Protocol: "jsonl"}}
	observed = nil
	bridgeRunnerEventsToSink(task, []domain.RunnerTaskEvent{{Seq: 1, Type: "stdout", Data: `{}`}, {Seq: 2, Type: "stderr", Data: "x"}}, 0, func(event domain.TelemetryEvent) { observed = append(observed, event) })
	if len(observed) != 0 {
		t.Fatalf("protocol noise retained: %+v", observed)
	}

	dir := t.TempDir()
	contracts := []domain.ArtifactContract{{Name: "report", Path: "nested/report.md"}, {Name: "empty", Path: ""}}
	if err := restoreRunnerArtifacts(dir, contracts, map[string]string{"report": "body", "unknown": "skip", "empty": "skip"}); err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(filepath.Join(dir, "nested", "report.md")); string(body) != "body" {
		t.Fatalf("restored = %q", body)
	}
	if err := restoreRunnerArtifacts(dir, nil, map[string]string{"x": "x"}); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerDispatchEarlyAndCanceledPaths(t *testing.T) {
	e, _ := cvEEngine(t)
	r := cvERunner(t, e, "dispatch", domain.RunnerStatusOnline, "terminal", "codex", "claude-code", "codebuddy")
	for i := range r.Runtimes {
		r.Runtimes[i].AuthMode = domain.RuntimeAuthPersonal
	}
	if err := e.repo.PutRunner(r); err != nil {
		t.Fatal(err)
	}
	run := leaseRunnerDispatch(t, e, cvERunnerRun("dispatch-run", r.ID))
	node := domain.WorkflowNode{ID: "agent", Type: "agent"}
	sb := &runEnvironment{}
	for _, kind := range []string{"codex", "claude-code", "codebuddy"} {
		_, err := e.dispatchRunnerTask(context.Background(), r.ID, run, run.Generation, node, sb, "workspace", domain.ExecutorDefinition{ID: kind, Kind: kind}, domain.AgentDefinition{ID: "a"}, domain.AgentAssetBundle{}, "prompt", "inv", runtime.InvocationOptions{}, nil)
		if err == nil {
			t.Fatalf("%s missing personal credential accepted", kind)
		}
	}
	sb.credentials.Codex.APIKey = "key"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.dispatchRunnerTask(ctx, r.ID, run, run.Generation, node, sb, "workspace", domain.ExecutorDefinition{ID: "codex", Kind: "codex"}, domain.AgentDefinition{ID: "a"}, domain.AgentAssetBundle{}, "prompt", "inv", runtime.InvocationOptions{GateResultPath: "gate.json", DisableBrowser: true}, func(domain.TelemetryEvent) {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("dispatch cancel = %v", err)
	}
	if tasks := e.repo.RunnerTasks(); len(tasks) != 1 || tasks[0].Invocation == nil || !tasks[0].Invocation.DisableBrowser {
		t.Fatal("runner task did not carry the browser opt-out")
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, err := e.dispatchRunnerScript(ctx, r.ID, run, run.Generation, "script", "script-1-1", "workspace", "python", "print('x')", "", nil, sb, "", "", "", domain.AgentAssetBundle{}, func(domain.TelemetryEvent) {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("script cancel = %v", err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, err := e.dispatchRunnerCommand(ctx, r.ID, run.ID, run.Generation, "gate", "workspace", "echo ok", func(domain.TelemetryEvent) {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("command cancel = %v", err)
	}
}

func TestWorkspaceCheckpointHandlerRunnerValidation(t *testing.T) {
	e, _ := cvEEngine(t)
	cvERunner(t, e, "handler", domain.RunnerStatusOnline, "terminal")
	run := cvERunnerRun("handler-run", "handler")
	if err := e.repo.PutRun(run); err != nil {
		t.Fatal(err)
	}
	e.controlToken = "secret"
	e.WorkspaceCheckpointTransport = func(_ context.Context, _ domain.Run, request domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		return domain.RunnerWorkspaceResponse{Status: 200, Payload: json.RawMessage(`{"operation":"` + request.Operation + `"}`)}, nil
	}
	call := func(token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/internal/workspace-checkpoint", strings.NewReader(body))
		req.Header.Set(controlTokenHeader, token)
		rec := httptest.NewRecorder()
		e.HandleWorkspaceCheckpoint(rec, req)
		return rec
	}
	if rec := call("", `{}`); rec.Code != 401 {
		t.Fatalf("unauthorized = %d", rec.Code)
	}
	if rec := call("secret", `{bad`); rec.Code != 400 {
		t.Fatalf("malformed = %d", rec.Code)
	}
	if rec := call("secret", `{"runId":"missing","operation":"x"}`); rec.Code != 404 {
		t.Fatalf("missing = %d", rec.Code)
	}
	if rec := call("secret", `{"runId":"handler-run","operation":"x"}`); rec.Code != 400 {
		t.Fatalf("unsupported = %d", rec.Code)
	}
	if rec := call("secret", `{"runId":"handler-run","operation":"terminal"}`); rec.Code != 400 {
		t.Fatalf("invalid terminal = %d", rec.Code)
	}
	body := `{"runId":"handler-run","operation":"preparation_status"}`
	if rec := call("secret", body); rec.Code != 200 || !strings.Contains(rec.Body.String(), "operation") {
		t.Fatalf("forward = %d %s", rec.Code, rec.Body.String())
	}
	e.WorkspaceCheckpointTransport = nil
	if rec := call("secret", body); rec.Code != 503 {
		t.Fatalf("missing transport = %d", rec.Code)
	}
}

// This uses only synthetic bytes. Queue and re-read the actual runner payload
// before materializing it, so a missing file in transit cannot pass the test.
func TestDeliveryRunnerStandards(t *testing.T) {
	e, s := cvEEngine(t)
	runner := cvERunner(t, e, "stage-runner", domain.RunnerStatusOnline, "terminal", "codex")
	p := domain.Project{ID: "clean-project", Name: "Test", OwnerID: 1}
	const skillID = "delivery-std-pc-admin-ui"
	files := []repo.SkillFileInput{}
	for _, name := range []string{"SKILL.md", "references/components.md", "references/reference-workflow.md", "references/visual-layout.md", "assets/rbac-reference/index.html", "assets/rbac-reference/style.css", "assets/rbac-reference/app.js", "assets/rbac-reference/codicon.ttf", "assets/rbac-reference/CODICON-LICENSE.txt", "scripts/build-single-html.py"} {
		body := []byte("synthetic " + name)
		if strings.HasSuffix(name, ".ttf") {
			body = []byte{0, 1, 2, 255}
		}
		files = append(files, repo.SkillFileInput{Path: name, Content: body})
	}
	if err := s.PutSkillSnapshot(domain.SkillDefinition{ID: skillID, Name: "shadow", ProjectID: "platform"}, files, true); err != nil {
		t.Fatal(err)
	}
	skill := domain.SkillDefinition{ID: skillID, Name: "fixture", FileRefs: s.SkillFileRefs(skillID)}
	const developmentID = "delivery-std-development-check"
	const briefID = "delivery-std-brief"
	rule := domain.RuleDefinition{ID: "delivery-std-boundaries", Name: "fixture", Content: "synthetic standard"}
	for _, id := range []string{repo.DeliveryProductID, repo.DeliveryDevelopmentID, repo.DeliveryTestingTemplateID} {
		role := domain.AgentDefinition{ID: id + "-role", Name: "fixture", Rules: []string{rule.ID}, Skills: []string{skillID}}
		nodeID := map[string]string{repo.DeliveryProductID: "prototype", repo.DeliveryDevelopmentID: "implement", repo.DeliveryTestingTemplateID: "test"}[id]
		wf := domain.WorkflowDefinition{ID: id, Name: id, Generic: true, Status: "published", SandboxProfileID: repo.TestNativeSandboxID, Nodes: []domain.WorkflowNode{{ID: nodeID, Name: nodeID, Type: "agent", AgentID: role.ID}}}
		row := repo.GenericTemplate{Workflow: wf, Agents: []domain.AgentDefinition{role}}
		if id == repo.DeliveryProductID {
			row.Skills = []domain.SkillDefinition{skill, {ID: briefID, Name: "brief", Content: "only the product manager"}}
			manager := domain.AgentDefinition{ID: "product-manager", Name: "manager", Rules: []string{rule.ID}, Skills: []string{briefID}}
			row.Agents = append(row.Agents, manager)
			row.Workflow.Nodes = append(row.Workflow.Nodes, domain.WorkflowNode{ID: "design", Name: "design", Type: "agent", AgentID: manager.ID})
			row.Rules = []domain.RuleDefinition{rule}
		} else if id == repo.DeliveryDevelopmentID {
			row.Agents[0].Skills = append(row.Agents[0].Skills, developmentID)
			row.Skills = []domain.SkillDefinition{{ID: developmentID, Name: "development", Content: "only the developer"}}
		}
		if err := s.PutGenericTemplate(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	qa, _ := s.Workflow(repo.DeliveryTestingTemplateID)
	qa.ID, qa.ProjectID, qa.Generic, qa.Shared = repo.DeliveryTestingID(p.ID), p.ID, false, false
	qa.Tags = append(qa.Tags, "generic-source:"+repo.DeliveryTestingTemplateID)
	putHistoricalEnginePayload(t, s, "workflows", qa.ID, qa.Name, qa)
	parentRun := cvERunnerRun("full", runner.ID)
	parentRun.ExecutionContext.ProjectID = p.ID
	parentRun.WorkflowID, parentRun.WorkflowSnapshot.ID = repo.GenericFullDeliveryWorkflowID, repo.GenericFullDeliveryWorkflowID
	leaseRunnerDispatch(t, e, parentRun)
	for _, id := range []string{repo.DeliveryProductID, repo.DeliveryDevelopmentID, repo.DeliveryTestingID(p.ID)} {
		wf, ok := s.Workflow(id)
		if !ok {
			t.Fatal(id)
		}
		for _, node := range wf.Nodes {
			role, ok := workflowAgent(s, wf, node.AgentID)
			if !ok {
				t.Fatal("stage role unavailable")
			}
			for _, parent := range []string{"", "full"} {
				run := cvERunnerRun("fixture-"+id+parent+node.ID, runner.ID)
				run.WorkflowID, run.WorkflowSnapshot = id, wf
				run.ExecutionContext.ParentRunID, run.ExecutionContext.ProjectID = parent, p.ID
				run = leaseRunnerDispatch(t, e, run)
				assets, err := e.executionAssets(t.Context(), role, run, wf, node)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				sb := &runEnvironment{}
				sb.credentials.Codex.APIKey = "fixture-only"
				opts := runtime.InvocationOptions{DisableBrowser: true}
				ex := domain.ExecutorDefinition{ID: "codex", Kind: "codex", Binary: "codex"}
				if _, err := e.dispatchRunnerTask(ctx, runner.ID, run, run.Generation, node, sb, "workspace", ex, role, assets, "fixture", "inv", opts, nil); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				var inv *domain.RunnerInvocation
				for _, task := range s.RunnerTasks() {
					if task.RunID == run.ID {
						inv = task.Invocation
					}
				}
				if inv == nil || len(inv.Agent.Skills) != len(role.Skills) || len(inv.Assets.Skills) != len(role.Skills) || len(inv.Assets.Rules) != 1 {
					t.Fatal("missing runner standards")
				}
				dir := t.TempDir()
				if _, err := e.runner.PrepareRemote(dir, runtime.RemoteInvocation{InvocationID: inv.InvocationID, Executor: inv.Executor, Agent: inv.Agent, Assets: inv.Assets, Options: opts, Prompt: "fixture"}); err != nil {
					t.Fatal(err)
				}
				root := filepath.Join(dir, ".agentflow", role.ID)
				prompt, err := os.ReadFile(filepath.Join(root, "agent-system.md"))
				if err != nil || !strings.Contains(string(prompt), rule.Content) || strings.Contains(string(prompt), developmentID) != (node.ID == "implement") || strings.Contains(string(prompt), briefID) != (node.ID == "design") {
					t.Fatal("role does not see standard")
				}
				if node.ID == "design" {
					if strings.Contains(string(prompt), skillID) || len(inv.Assets.SkillFiles) != 0 {
						t.Fatal("manager received design files")
					}
					continue
				}
				if !strings.Contains(string(prompt), skillID) || len(inv.Assets.SkillFiles[skillID]) != len(files) {
					t.Fatal("missing PC samples")
				}
				for _, f := range files {
					body, err := os.ReadFile(filepath.Join(root, "skills", skillID, f.Path))
					if err != nil || !strings.Contains(string(body), string(f.Content)) {
						t.Fatalf("missing %s: %v", f.Path, err)
					}
				}
			}
		}
	}
	if err := s.DeleteSkillFile(skillID, "assets/rbac-reference/style.css"); err != nil {
		t.Fatal(err)
	}
	wf, _ := s.Workflow(repo.DeliveryDevelopmentID)
	role, _ := workflowAgent(s, wf, wf.Nodes[0].AgentID)
	if _, err := deliveryStandards(s, wf, &role); err == nil || !strings.Contains(err.Error(), "style.css") {
		t.Fatalf("missing sample not blocked: %v", err)
	}
}
