package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestSOPPreflightChecksSelectedRunnerBeforeStarting(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	workflow := domain.WorkflowDefinition{
		ID: "runner-preflight", Name: "Runner preflight", ProjectID: "platform", SandboxProfileID: repo.TestNativeSandboxID,
		Nodes: []domain.WorkflowNode{{ID: "gate", Name: "Confirm", Type: "approval"}},
	}
	if err := store.PutWorkflow(workflow); err != nil {
		t.Fatal(err)
	}
	e := New(store, nil)
	runner := domain.Runner{ID: "preflight-runner", Name: "Build machine", Status: domain.RunnerStatusOffline, OS: "linux", RunnerVersion: domain.RunnerVersionGitSSH}
	project, ok := store.Project(workflow.ProjectID)
	if !ok || project.OwnerID == 0 {
		t.Fatal("test project has no owner")
	}
	execution := domain.TelemetryContext{ProjectID: project.ID, ResponsibleUserID: project.OwnerID, ExecutionRunnerID: runner.ID, ExecutionPinned: true}
	repositories := []domain.RepositoryContext{{
		RepositoryID: "preflight-code", Name: "Private code", Provider: domain.RepositoryProviderSSH, CloneURL: "git@git.example.test:repos/code.git",
	}}
	for _, tc := range []struct {
		status         string
		supportsNative bool
		blocker        string
	}{
		{domain.RunnerStatusOffline, false, "当前离线"},
		{domain.RunnerStatusOnline, false, "不支持沙箱"},
		{domain.RunnerStatusOnline, true, ""},
	} {
		runner.Status, runner.NativeSandboxAvailable = tc.status, tc.supportsNative
		if err := store.PutRunner(runner); err != nil {
			t.Fatal(err)
		}
		check, err := e.PreflightSOPRun(t.Context(), workflow.ID, repositories, execution)
		if tc.blocker != "" {
			if err == nil || !strings.Contains(err.Error(), tc.blocker) {
				t.Fatalf("runner status %s, native=%v: got %v, want %q", tc.status, tc.supportsNative, err, tc.blocker)
			}
			continue
		}
		if err != nil || check.Target != "runner" || check.Machine != runner.Name {
			t.Fatalf("ready runner check = %+v, err=%v", check, err)
		}
		if len(check.Warnings) != 1 || !strings.Contains(check.Warnings[0], "SSH 密钥") {
			t.Fatalf("expected an SSH credential warning, got %v", check.Warnings)
		}
	}
	if err := store.SaveGitSSHKey(project.OwnerID, "", "git.example.test", "Fixture key", "key-material-for-test"); err != nil {
		t.Fatal(err)
	}
	check, err := e.PreflightSOPRun(t.Context(), workflow.ID, repositories, execution)
	if err != nil || len(check.Warnings) != 0 {
		t.Fatalf("ready runner with a matching key = %+v, err=%v", check, err)
	}
	if len(store.Runs()) != 0 {
		t.Fatal("preflight created a run")
	}
}

func TestSOPPreflightUnconditionalRepositorySteps(t *testing.T) {
	wf := domain.WorkflowDefinition{
		Nodes: []domain.WorkflowNode{
			{ID: "route", DefaultTarget: "fallback"}, {ID: "optional"}, {ID: "fallback"},
			{ID: "always"}, {ID: "join-all"}, {ID: "join-any", JoinRule: "none_failed_min_one_success"},
		},
		Edges: []domain.WorkflowEdge{
			{Source: "route", Target: "optional", Condition: &domain.WorkflowCondition{Type: "route"}},
			{Source: "route", Target: "fallback"},
			{Source: "route", Target: "always"},
			{Source: "always", Target: "join-all"}, {Source: "optional", Target: "join-all"},
			{Source: "always", Target: "join-any"}, {Source: "optional", Target: "join-any"},
		},
	}
	results := unconditionalSOPSteps(wf)
	for _, id := range []string{"route", "always", "join-any"} {
		if !results[id] {
			t.Errorf("%s is an unconditional step", id)
		}
	}
	for _, id := range []string{"optional", "fallback", "join-all"} {
		if results[id] {
			t.Errorf("%s is a conditional step", id)
		}
	}
}

func TestCodexSandboxPreflight(t *testing.T) {
	f := newAutoAssignFixture(t)
	r := f.machine("selected", 1, false)
	r.Runtimes[1].Version = "0.180.0"
	f.heartbeat(r, time.Now())
	ec := f.ec
	ec.ExecutionPinned, ec.ExecutionRunnerID = true, r.ID
	child := domain.WorkflowDefinition{ID: "subflow", Name: "child", ProjectID: ec.ProjectID, SandboxProfileID: "sub-box", Nodes: []domain.WorkflowNode{{ID: "do", Type: "agent", Name: "do", AgentID: "pinned-codex"}}}
	box := repo.GenericDockerSandbox()
	box.ID, box.Shared, box.ProjectID = child.SandboxProfileID, false, ec.ProjectID
	box.Dockerfile = &domain.SandboxDockerfile{Content: "FROM sample"}
	box.Environment = map[string]string{"PATH": "/sub/bin:/bin"}
	if err := f.s.PutSandbox(box); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"codex", "codebuddy"} {
		if err := f.s.PutAgent(domain.AgentDefinition{ID: "pinned-" + kind, Name: kind, ProjectID: ec.ProjectID, ExecutorID: kind, Model: "fixture"}); err != nil {
			t.Fatal(err)
		}
	}
	f.putWorkflow(child)
	parent := f.wf
	parent.ID = "root-codex"
	parent.ProjectID = ec.ProjectID
	parent.Nodes = []domain.WorkflowNode{{ID: "sub", Name: "sub", Type: "sop", SOPWorkflowID: child.ID}}
	f.putWorkflow(parent)
	var payload string
	calls := 0
	f.e.WorkspaceCheckpointTransport = func(_ context.Context, run domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		calls++
		if run.ExecutionContext.ExecutionRunnerID != r.ID || req.Operation != domain.RunnerWorkspaceOperationCodexProbe || req.CodexProbe == nil || req.CodexProbe.Path == nil || *req.CodexProbe.Path != "/sub/bin:/bin" {
			t.Fatal("wrong target or child profile")
		}
		if payload == "offline" {
			return domain.RunnerWorkspaceResponse{}, errors.New("never-expose")
		}
		return domain.RunnerWorkspaceResponse{Status: 200, Payload: []byte(payload)}, nil
	}
	for _, tc := range []struct{ data, reason string }{
		{`{"version":"0.171.0"}`, "实测 0.171.0"}, {`{"version":"0.177.3"}`, "版本过低"}, {`{"version":"0.177.4"}`, ""}, {`{"version":"0.180.0"}`, ""},
		{`{"version":"0.177.4-never-expose"}`, "版本未知"}, {`{"version":"0.190.0","missingImage":true}`, "镜像未就绪"}, {`{"version":"0.180.0"`, "版本未知"}, {"offline", "版本未知"}, {"{}", "版本未知"},
		{`{"buildNeeded":true}`, ""}, {`{"missingImage":true}`, "镜像未就绪"}, {`{"buildNeeded":true,"missingImage":true}`, "版本未知"},
		{`{"buildNeeded":true,"version":"0.180.0"}`, "版本未知"}, {`{"buildNeeded":false}`, "版本未知"},
		{`{"buildNeeded":true,"buildNeeded":true}`, "版本未知"}, {`{"buildNeeded":"true"}`, "版本未知"},
		{`{"buildNeeded":true`, "版本未知"}, {`{"installNeeded":true}`, ""},
		{`{"installNeeded":true,"buildNeeded":true}`, "版本未知"}, {`{"installNeeded":false}`, "版本未知"},
		{`{"installNeeded":true,"version":"0.180.0"}`, "版本未知"}, {`{"installNeeded":true,"missingImage":true}`, "版本未知"},
		{`{"installNeeded":true,"installNeeded":true}`, "版本未知"}, {`{"InstallNeeded":true}`, "版本未知"},
		{`{"installNeeded":true,"installNeeded":false,"version":"0.180.0"}`, "版本未知"},
		{`{"version":"0.180.0","buildNeeded":true,"buildNeeded":null}`, "版本未知"},
	} {
		payload = tc.data
		prior := calls
		_, err := f.e.PreflightSOPRun(t.Context(), parent.ID, nil, ec)
		if prior+1 != calls {
			t.Fatalf("unprobed child: %v", err)
		}
		if tc.reason == "" {
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.reason) || !strings.Contains(err.Error(), "0.177.4") || strings.Contains(err.Error(), "never-expose") {
			t.Errorf("unexpected blocker: %v", err)
		}
	}
	payload = `{"version":"0.171.0"}`
	for _, target := range []domain.TelemetryContext{ec, f.ec} {
		if _, err := f.e.StartWithRepositories(t.Context(), parent.ID, "", nil, target); err == nil || !strings.Contains(err.Error(), "实测 0.171.0") {
			t.Fatalf("start: %v", err)
		}
	}
	if len(f.s.Runs()) != 0 {
		t.Fatal("preflight persisted a run")
	}
	prior := calls
	if _, err := f.e.StartConversationWorkspace("unrelated", ec, repo.GenericDockerSandboxID); err != nil {
		t.Fatal(err)
	}
	other := child
	other.Nodes = slices.Clone(child.Nodes)
	other.Nodes[0].AgentID = "pinned-codebuddy"
	for _, def := range []domain.WorkflowDefinition{other, f.wf} {
		if _, err := f.e.PreflightSOPDefinition(t.Context(), def, nil, ec); err != nil {
			t.Fatal(err)
		}
	}
	if calls != prior {
		t.Fatal("unrelated step probed")
	}
	r.RunnerVersion = "0.13.12"
	f.heartbeat(r, time.Now())
	if _, err := f.e.PreflightSOPRun(t.Context(), parent.ID, nil, ec); err == nil || !strings.Contains(err.Error(), "不支持沙箱版本预检") || calls != prior {
		t.Fatalf("legacy runner: %v", err)
	}
	r.RunnerVersion = domain.RunnerVersionCodexProbe
	f.heartbeat(r, time.Now())
	payload = `{"version":"0.177.4"}`
	run := f.start(child.ID, ec)
	run.Status = "failed"
	run.Nodes["do"].Status = "failed"
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	before := f.state(run.ID, "failed")
	api := New(f.s, nil)
	api.ConfigureControl(ControlConfig{Token: "fixture"})
	api.WorkspaceCheckpointTransport = f.e.WorkspaceCheckpointTransport
	srv := httptest.NewServer(http.HandlerFunc(api.HandleWorkspaceCheckpoint))
	defer srv.Close()
	worker := New(f.s, nil)
	worker.ConfigureControl(ControlConfig{Token: "fixture", APIURL: srv.URL})
	inherited := run.ExecutionContext
	inherited.ParentRunID = run.ID
	inherited.RunID = ""
	if err := worker.preflightCodex(t.Context(), child, run.WorkflowSnapshot.SandboxSnapshot, inherited, nil); err != nil {
		t.Fatalf("worker probe via parent: %v", err)
	}
	inherited.ParentRunID = "missing"
	if err := worker.preflightCodex(t.Context(), child, run.WorkflowSnapshot.SandboxSnapshot, inherited, nil); err == nil {
		t.Fatal("unbound worker probe accepted")
	}
	payload = `{"version":"0.171.0"}`
	if err := f.e.RetryContext(t.Context(), run.ID, "do", "", ""); err == nil || !strings.Contains(err.Error(), "实测 0.171.0") {
		t.Fatalf("retry: %v", err)
	}
	if f.state(run.ID, "failed").Revision != before.Revision {
		t.Fatal("failed retry changed the run")
	}
}

func TestSplitAPIDefersCodexCheckToPlatformWorker(t *testing.T) {
	f := newAutoAssignFixture(t)
	f.e.ConfigureCloudRunnerPool(CloudRunnerPool{})
	f.e.ConfigureControl(ControlConfig{Role: "api", FallbackURL: "http://127.0.0.1:1", Token: "fixture"})
	worker := New(f.s, runtime.NewManager(t.TempDir()))
	worker.ConfigureExecution("worker-fixture", "worker-host", time.Minute, true)

	profile := repo.GenericDockerSandbox()
	profile.ID, profile.Shared, profile.ProjectID = "worker-box", false, f.ec.ProjectID
	profile.Dockerfile = &domain.SandboxDockerfile{Content: "FROM worker-only-image"}
	if err := f.s.PutSandbox(profile); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutAgent(domain.AgentDefinition{ID: "worker-codex", Name: "worker codex", ProjectID: f.ec.ProjectID, ExecutorID: "codex", Model: "fixture"}); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{ID: "worker-codex-workflow", Name: "worker codex", ProjectID: f.ec.ProjectID, SandboxProfileID: profile.ID,
		Nodes: []domain.WorkflowNode{{ID: "do", Name: "do", Type: "agent", AgentID: "worker-codex"}}}
	f.putWorkflow(wf)
	dir := t.TempDir()
	log := filepath.Join(dir, "docker.log")
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(`#!/bin/sh
set -eu
echo "$PROBE_HOST $1" >> "$PROBE_HOST_LOG"
if [ "$PROBE_HOST_VERSION" = offline ]; then exit 1; fi
case "$1" in
 image) printf 'sha256:%064d 5012:5012\n' 0 ;;
 run) printf 'codex-cli %s\n' "$PROBE_HOST_VERSION" ;;
 *) exit 98 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "")
	t.Setenv("PROBE_HOST_LOG", log)
	for _, tc := range []struct{ name, api, worker, blocker string }{
		{"unavailable-api-healthy-worker", "offline", "0.177.4", ""},
		{"healthy-api-old-worker", "0.180.0", "0.171.0", "实测 0.171.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(log, nil, 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PROBE_HOST", "api")
			t.Setenv("PROBE_HOST_VERSION", tc.api)
			ec := f.ec
			ec.ExecutionPinned = true // explicit platform worker, not a remote Runner.
			if _, err := f.e.PreflightSOPRun(t.Context(), wf.ID, nil, ec); err != nil {
				t.Fatalf("API admission used wrong host: %v", err)
			}
			run, err := f.e.StartWithRepositories(t.Context(), wf.ID, "fixture", nil, ec)
			if err != nil {
				t.Fatal(err)
			}
			if out, err := os.ReadFile(log); err != nil || len(out) != 0 {
				t.Fatalf("API invoked its Docker daemon: %q, %v", out, err)
			}
			if run.ExecutionContext.ExecutionRunnerID != "" || run.WorkflowSnapshot.SandboxSnapshot == nil {
				t.Fatalf("unexpected execution target")
			}
			t.Setenv("PROBE_HOST", "worker")
			t.Setenv("PROBE_HOST_VERSION", tc.worker)
			err = worker.preflightCodex(t.Context(), run.WorkflowSnapshot, run.WorkflowSnapshot.SandboxSnapshot, run.ExecutionContext, nil)
			if (err != nil) != (tc.blocker != "") || err != nil && !strings.Contains(err.Error(), tc.blocker) {
				t.Fatalf("worker probe: %v", err)
			}
			if out, err := os.ReadFile(log); err != nil || string(out) != "worker image\nworker run\n" {
				t.Fatalf("wrong daemon calls: %q, %v", out, err)
			}
		})
	}
}

func TestDescribeSOPRepositoryBranchWithConversationCheckout(t *testing.T) {
	repository := domain.RepositoryContext{DefaultBranch: "master"}
	branch := DescribeSOPRepositoryBranch(repository, true, locale.Chinese)
	if !branch.ReuseCheckout || branch.Continue || branch.StartBranch != "master" || branch.TargetBranch != "master" {
		t.Fatalf("conversation HEAD with a master fallback and MR target: %+v", branch)
	}
	repository.RequireExistingWorkBranch = true
	repository.WorkBranch = "feature/continue"
	branch = DescribeSOPRepositoryBranch(repository, true, locale.Chinese)
	if branch.ReuseCheckout || !branch.Continue || branch.StartBranch != repository.WorkBranch || branch.TargetBranch != "master" {
		t.Fatalf("explicit continuation branch: %+v", branch)
	}
}
