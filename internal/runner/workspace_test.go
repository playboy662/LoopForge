package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

func TestReadRunnerWorkspaceProvidesBoundedReadOnlyViews(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "runs", "run-safe", "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", workspace}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("config", "user.name", "Runner Test")
	git("config", "user.email", "runner@example.com")
	if err := os.WriteFile(filepath.Join(workspace, "main.go"), []byte("package main\n\nfunc value() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "main.go")
	git("commit", "-qm", "base")
	if err := os.WriteFile(filepath.Join(workspace, "main.go"), []byte("package main\n\nfunc value() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".env"), []byte("SECRET=hidden\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".agentflow"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".agentflow", "session.json"), []byte("generated metadata\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	d := &Daemon{cfg: Config{DefaultWorkspaceRoot: root}}
	request := domain.RunnerWorkspaceRequest{RunID: "run-safe", RunStatus: "failed", WorkspaceLayout: domain.RunnerWorkspaceLayoutShared}

	request.Operation = domain.RunnerWorkspaceOperationInfo
	info := d.readRunnerWorkspace(context.Background(), request)
	if info.Error != "" {
		t.Fatal(info.Error)
	}
	if info.HostPath != "" {
		t.Fatalf("unrequested host path: %q", info.HostPath)
	}
	childRequest := request
	childRequest.RunID = "child-run"
	childRequest.WorkspaceRunID = request.RunID
	childRequest.IncludeHostPath = true
	childInfo := d.readRunnerWorkspace(context.Background(), childRequest)
	if childInfo.Error != "" || childInfo.HostPath != workspace {
		t.Fatalf("child returned %q, want owner path %q (error: %s)", childInfo.HostPath, workspace, childInfo.Error)
	}
	var infoPayload struct {
		Available    bool                    `json:"available"`
		Changes      []runnerWorkspaceChange `json:"changes"`
		Repositories []string                `json:"repositories"`
	}
	if err := json.Unmarshal(info.Payload, &infoPayload); err != nil {
		t.Fatal(err)
	}
	if !infoPayload.Available || len(infoPayload.Changes) != 1 || infoPayload.Changes[0].Path != "main.go" {
		t.Fatalf("unexpected info payload: %+v", infoPayload)
	}
	if len(infoPayload.Repositories) != 1 || infoPayload.Repositories[0] != "workspace" || infoPayload.Changes[0].Repository != "workspace" {
		t.Fatalf("root git workspace should report a single repository, got %+v", infoPayload)
	}

	request.Operation = domain.RunnerWorkspaceOperationTree
	tree := d.readRunnerWorkspace(context.Background(), request)
	var treePayload struct {
		Entries []runnerWorkspaceEntry `json:"entries"`
	}
	if err := json.Unmarshal(tree.Payload, &treePayload); err != nil {
		t.Fatal(err)
	}
	for _, entry := range treePayload.Entries {
		if entry.Path == ".env" || entry.Path == ".git" || entry.Path == ".agentflow" || strings.HasPrefix(entry.Path, ".agentflow/") {
			t.Fatalf("sensitive path leaked in tree: %+v", entry)
		}
	}

	request.Operation = domain.RunnerWorkspaceOperationDiff
	request.Path = "main.go"
	diff := d.readRunnerWorkspace(context.Background(), request)
	if diff.Error != "" {
		t.Fatal(diff.Error)
	}
	var diffPayload struct {
		Original string `json:"original"`
		Modified string `json:"modified"`
		Diff     string `json:"diff"`
	}
	if err := json.Unmarshal(diff.Payload, &diffPayload); err != nil {
		t.Fatal(err)
	}
	if diffPayload.Original == diffPayload.Modified || diffPayload.Diff == "" {
		t.Fatalf("expected original and modified diff, got %+v", diffPayload)
	}

	request.Operation = domain.RunnerWorkspaceOperationFile
	request.Path = "../outside"
	if response := d.readRunnerWorkspace(context.Background(), request); response.Error == "" {
		t.Fatal("path traversal should be rejected")
	}
	request.Path = ".env"
	if response := d.readRunnerWorkspace(context.Background(), request); response.Error == "" {
		t.Fatal("sensitive file should be rejected")
	}

	request.Operation = domain.RunnerWorkspaceOperationLog
	request.Path = ""
	logResp := d.readRunnerWorkspace(context.Background(), request)
	if logResp.Error != "" {
		t.Fatal(logResp.Error)
	}
	var logPayload struct {
		Commits []runnerWorkspaceCommit `json:"commits"`
	}
	if err := json.Unmarshal(logResp.Payload, &logPayload); err != nil {
		t.Fatal(err)
	}
	if len(logPayload.Commits) == 0 || logPayload.Commits[0].ID == "" {
		t.Fatalf("unexpected log payload: %+v", logPayload)
	}
	request.Operation = domain.RunnerWorkspaceOperationCommit
	request.Ref = logPayload.Commits[0].ID
	commitResp := d.readRunnerWorkspace(context.Background(), request)
	if commitResp.Error != "" {
		t.Fatal(commitResp.Error)
	}
}

func TestRunnerWorkspaceRejectsUnsafeRunID(t *testing.T) {
	d := &Daemon{cfg: Config{DefaultWorkspaceRoot: t.TempDir()}}
	response := d.readRunnerWorkspace(context.Background(), domain.RunnerWorkspaceRequest{
		RunID: "../escape", Operation: domain.RunnerWorkspaceOperationInfo, WorkspaceLayout: domain.RunnerWorkspaceLayoutShared,
	})
	if response.Error == "" {
		t.Fatal("unsafe run id should be rejected")
	}
}

func TestRunnerRefillsArchivedFilesWithoutOverwritingEdits(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "runs", "legacy-reports", "workspace")
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "change-report.md"), []byte("new edits"), 0600); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{cfg: Config{DefaultWorkspaceRoot: root}}
	files := []domain.WorkspaceArtifactFile{{Path: "design.md", Content: "design", SHA256: runtime.WorkspaceContentSHA("design")}, {Path: "change-report.md", Content: "old", SHA256: runtime.WorkspaceContentSHA("old")}}
	req := domain.RunnerWorkspaceRequest{RunID: "legacy-reports", RunStatus: "waiting", WorkspaceLayout: domain.RunnerWorkspaceLayoutShared, Operation: domain.RunnerWorkspaceOperationArtifacts, ArtifactFiles: files}
	gate := d.workspaceGate(req.RunID)
	gate.RLock()
	result := d.readRunnerWorkspace(context.Background(), req)
	gate.RUnlock()
	if result.Status != 409 {
		t.Fatal("active execution not fenced", result)
	}
	req.RunStatus = "running"
	if result = d.readRunnerWorkspace(context.Background(), req); result.Status != 409 {
		t.Fatal("active LOOP accepted", result)
	}
	req.RunStatus = "waiting"
	result = d.readRunnerWorkspace(context.Background(), req)
	var payload struct {
		Restored []string `json:"restoredArtifacts"`
	}
	if result.Error != "" || json.Unmarshal(result.Payload, &payload) != nil || len(payload.Restored) != 1 || payload.Restored[0] != "design.md" {
		t.Fatal(result, payload)
	}
	got, _ := os.ReadFile(filepath.Join(workspace, "change-report.md"))
	if string(got) != "new edits" {
		t.Fatal("overwrote newer report")
	}
	// Task execution receives the same refill even if no Main Bot/IDE operation preceded it.
	if err := os.Remove(filepath.Join(workspace, "design.md")); err != nil {
		t.Fatal(err)
	}
	inv := &domain.RunnerInvocation{ArchivedFiles: files, Inputs: []domain.RunnerInputFile{{Path: ".agentflow/inputs/design/design.md", Content: "readonly input"}}}
	if err := prepareInvocationWorkspace(workspace, inv); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(filepath.Join(workspace, "design.md"))
	if string(got) != "design" {
		t.Fatal("task cannot read original report path")
	}
	got, _ = os.ReadFile(filepath.Join(workspace, "change-report.md"))
	if string(got) != "new edits" {
		t.Fatal("task overwrote current file")
	}
}

// Node-created files registered with `git add -N` have an empty diff base.
func TestRunnerReadWorkspaceBaseFileForIntentToAdd(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("config", "user.email", "t@example.com")
	git("config", "user.name", "t")
	write("README.md", "baseline\n")
	git("add", "README.md")
	git("commit", "-qm", "init")
	write("README.md", "baseline\nhuman\n")
	write("node.txt", "one\n")
	git("add", "-N", "node.txt")
	for path, want := range map[string]string{"README.md": "baseline\n", "node.txt": ""} {
		got, truncated, err := runnerReadWorkspaceBaseFile(context.Background(), root, nil, path)
		if err != nil || truncated || got != want {
			t.Fatalf("%s: base=%q truncated=%v err=%v", path, got, truncated, err)
		}
	}
}

func TestCodexProbeWorkspace(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("LOG", filepath.Join(dir, "args"))
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(`#!/bin/sh
printf '%s\n' "$@" >>"$LOG"
case "$1" in
 image)
   if [ "$MISSING" = yes ]; then echo "No such image" >&2; exit 1; fi
   if [ "$NO_USER" = yes ]; then
     case "$4" in *'.Config.User'*) exit 1 ;; esac
     printf 'sha256:%064d \n' 0
   else
     printf 'sha256:%064d 5012:5012\n' 0
   fi ;;
 run)
   case "$*" in *'cat /etc/passwd'*) exit 0 ;; esac
   case "$*" in *'>"$probe_home/output" 2>&1'*) exit 2 ;; esac
   echo 'WARNING: temporary HOME' >&2
   if [ "$CONFLICT" = yes ]; then echo 'codex-cli 0.180.0'; fi
   echo 'codex-cli 0.171.0';;
 *) exit 2 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	profile := domain.SandboxProfile{Driver: "docker", Privileged: true, Environment: map[string]string{"PATH": "/fixture/bin:/bin", "SECRET": "never-transfer"}, Dockerfile: &domain.SandboxDockerfile{Content: "FROM never-transfer", Files: map[string]string{"test": "never-transfer"}}}
	p := runtime.CodexProbeFor(domain.RunnerSandbox(profile))
	req := domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationCodexProbe, CodexProbe: &p}
	b, _ := json.Marshal(req)
	if strings.Contains(string(b), "never-transfer") || !req.CancelWithCaller() {
		t.Fatal("probe leaked build context or cannot be canceled")
	}
	d := &Daemon{}
	probe := func() domain.CodexSandboxResult {
		t.Helper()
		res := d.readRunnerWorkspace(t.Context(), req)
		var r domain.CodexSandboxResult
		if res.Status != 200 || json.Unmarshal(res.Payload, &r) != nil {
			t.Fatal("invalid probe response")
		}
		return r
	}
	if got := probe(); got.Version != "0.171.0" || got.MissingImage {
		t.Fatalf("bad result %+v", got)
	}
	log, _ := os.ReadFile(os.Getenv("LOG"))
	args := "\n" + string(log)
	for _, arg := range []string{"agentflow-cache-runner-" + p.Digest, "--network=none", "--read-only", "--pull=never", "--cap-drop=ALL", "--entrypoint=sh", "PATH=/fixture/bin:/bin", "-lc", "codex"} {
		if !strings.Contains(args, "\n"+arg+"\n") {
			t.Errorf("missing %s", arg)
		}
	}
	for _, arg := range []string{"--privileged", "--user", "--mount", "build", "tag", "pull"} {
		if strings.Contains(args, "\n"+arg+"\n") {
			t.Errorf("unexpected %s", arg)
		}
	}
	t.Setenv("MISSING", "yes")
	if got := probe(); got != (domain.CodexSandboxResult{BuildNeeded: true}) {
		t.Fatalf("custom cold cache must defer to startup: %+v", got)
	}
	// Built-in recipes use the executing machine's preloaded image setting.
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "")
	builtin := profile
	builtin.Dockerfile = &domain.SandboxDockerfile{Content: runtime.IsolatedDockerfile}
	p = runtime.CodexProbeFor(domain.RunnerSandbox(builtin))
	if got := probe(); got != (domain.CodexSandboxResult{BuildNeeded: true}) {
		t.Fatalf("standalone built-in cold cache: %+v", got)
	}
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "fixture-preloaded-image")
	if got := probe(); got != (domain.CodexSandboxResult{MissingImage: true}) {
		t.Fatalf("missing preloaded image must not defer: %+v", got)
	}
	p = runtime.CodexProbeFor(domain.RunnerSandbox(profile))
	if got := probe(); got != (domain.CodexSandboxResult{BuildNeeded: true}) {
		t.Fatalf("custom recipe must still build with a preloaded image configured: %+v", got)
	}
	p.Digest = "untrusted"
	if got := probe(); got != (domain.CodexSandboxResult{}) {
		t.Fatal("invalid key accepted")
	}
	log, _ = os.ReadFile(os.Getenv("LOG"))
	if strings.Count(string(log), "\nrun\n") != 1 || strings.Contains(string(log), "untrusted") {
		t.Fatal("missing image ran a probe or accepted arbitrary image")
	}
	t.Setenv("MISSING", "no")
	t.Setenv("NO_USER", "yes")
	p = runtime.CodexProbeFor(domain.RunnerSandbox(profile))
	if got := probe(); got.Version != "0.171.0" {
		t.Fatal("omitted Docker USER or stderr warning hid CLI version")
	}
	log, _ = os.ReadFile(os.Getenv("LOG"))
	if os.Geteuid() != 0 && !strings.Contains(string(log), fmt.Sprintf("\n--user\n%d:%d\n", os.Geteuid(), os.Getegid())) {
		t.Fatal("missing execution user mapping")
	}
	t.Setenv("CONFLICT", "yes")
	if got := probe(); got != (domain.CodexSandboxResult{}) {
		t.Fatal("conflicting stdout versions accepted")
	}
}

func TestRunnerInfoOnlyMarksAnAbsentWorkspaceRoot(t *testing.T) {
	d := &Daemon{cfg: Config{DefaultWorkspaceRoot: t.TempDir()}}
	req := domain.RunnerWorkspaceRequest{RunID: "missing", WorkspaceLayout: domain.RunnerWorkspaceLayoutShared, Operation: domain.RunnerWorkspaceOperationInfo}
	root, err := d.runnerWorkspaceRoot(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{domain.RunnerWorkspaceOperationInfo, domain.RunnerWorkspaceOperationCheckpointStatus} {
		req.Operation = op
		got := d.readRunnerWorkspace(t.Context(), req)
		if got.Status != 404 || got.Code != domain.WorkspaceErrorMissing {
			t.Fatalf("absent root %s: %+v", op, got)
		}
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	req.Operation = domain.RunnerWorkspaceOperationFile
	req.Path = "missing.txt"
	if got := d.readRunnerWorkspace(t.Context(), req); got.Status != 404 || got.Code == domain.WorkspaceErrorMissing {
		t.Fatalf("absent file in an existing checkout: %+v", got)
	}
	req.Operation = domain.RunnerWorkspaceOperationInfo
	req.Path = ""
	if got := d.readRunnerWorkspace(t.Context(), req); got.Error != "" || got.Code != "" {
		t.Fatalf("existing checkout: %+v", got)
	}
}

func TestRunnerInfoDoesNotMarkADanglingWorkspaceLinkAsMissing(t *testing.T) {
	d := &Daemon{cfg: Config{DefaultWorkspaceRoot: t.TempDir()}}
	req := domain.RunnerWorkspaceRequest{RunID: "link", WorkspaceLayout: domain.RunnerWorkspaceLayoutShared, Operation: domain.RunnerWorkspaceOperationInfo}
	root, err := d.runnerWorkspaceRoot(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing-target", root); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got := d.readRunnerWorkspace(t.Context(), req); got.Error == "" || got.Code == domain.WorkspaceErrorMissing {
		t.Fatalf("dangling root link: %+v", got)
	}
}

func TestRunnerMediaPreviewUsesBoundedWorkspaceRead(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "runs", "media", "workspace")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	clip := []byte("\x1a\x45\xdf\xa3\x00\xff")
	for name, data := range map[string][]byte{"clip.webm": clip, "large.webm": make([]byte, runnerWorkspaceFileLimit+1), "wrong.png": clip} {
		if err := os.WriteFile(filepath.Join(workspace, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := &Daemon{cfg: Config{DefaultWorkspaceRoot: root}}
	req := domain.RunnerWorkspaceRequest{RunID: "media", WorkspaceLayout: domain.RunnerWorkspaceLayoutShared, Operation: domain.RunnerWorkspaceOperationFile, Path: "clip.webm"}
	if res := d.readRunnerWorkspace(t.Context(), req); res.Status != 400 {
		t.Fatalf("standard text read got %d", res.Status)
	}
	req.MediaPreview = true
	res := d.readRunnerWorkspace(t.Context(), req)
	var got []byte
	if res.Status != 200 || json.Unmarshal(res.Payload, &got) != nil || string(got) != string(clip) {
		t.Fatalf("media preview got %d %x %s", res.Status, got, res.Error)
	}
	for _, path := range []string{"large.webm", "wrong.png"} {
		req.Path = path
		if res := d.readRunnerWorkspace(t.Context(), req); res.Status != 400 {
			t.Errorf("read %s got %d", path, res.Status)
		}
	}
}
