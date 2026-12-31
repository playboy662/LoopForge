package engine

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	lfRuntime "agentflow/internal/runtime"
)

// Exercise the production executor from metadata-only persisted state. Supplying
// RunState directly to the guard would hide a missing original-byte load.
func TestDualRepoAcceptanceReadyLoadsPersistedOriginals(t *testing.T) {
	for _, scenario := range []string{"valid", "missing", "tampered"} {
		t.Run(scenario, func(t *testing.T) {
			fixture, _, w, ec := configuredInputFixture(t)
			e := New(fixture.repo, lfRuntime.NewManagerWithLimit(t.TempDir(), 1))
			node := domain.WorkflowNode{ID: "consume-original", Type: "script", ScriptLanguage: "python", MaxAttempts: 1,
				Script: `import hashlib,json,os,pathlib
f=json.loads(os.environ['AGENTFLOW_INPUTS_JSON'])['build'][0]
b=pathlib.Path(f['path']).read_bytes()
assert len(b)==f['size']==150000 and hashlib.sha256(b).hexdigest()==f['sha256']
print('PERSISTED-ORIGINALS-VERIFIED')`}
			w.Nodes, w.SandboxProfileID = []domain.WorkflowNode{node}, "test-native"
			if err := e.FreezeWorkflowInputs(t.Context(), w, &ec); err != nil {
				t.Fatal(err)
			}
			r := domain.Run{ID: "persisted-original", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: ec,
				Nodes: map[string]*domain.NodeRun{node.ID: {NodeID: node.ID, Status: "pending"}}}
			seedWorkflowInputs(&r)
			leaseRunnerDispatch(t, e, r)
			metadata, _ := e.repo.RunProgress(r.ID)
			if len(metadata.Artifacts) != 1 || metadata.Artifacts[0].Content != "" {
				t.Fatal("not metadata-only")
			}
			if scenario == "missing" {
				if err := e.repo.DB.Table("run_artifacts").Where("run_id = ?", r.ID).Delete(map[string]any{}).Error; err != nil {
					t.Fatal(err)
				}
			} else if scenario == "tampered" {
				if err := e.repo.DB.Table("run_artifacts").Where("run_id = ?", r.ID).Update("sha256", strings.Repeat("0", 64)).Error; err != nil {
					t.Fatal(err)
				}
			}
			e.executeNode(t.Context(), r.ID, w, node)
			got, _ := e.repo.RunProgress(r.ID)
			nr := got.Nodes[node.ID]
			if scenario == "valid" {
				if nr.Status != "succeeded" || !strings.Contains(nr.Output, "PERSISTED-ORIGINALS-VERIFIED") {
					t.Fatalf("production execution: %+v", nr)
				}
			} else if nr.Status != "failed" || strings.Contains(nr.Output, "PERSISTED-ORIGINALS-VERIFIED") {
				t.Fatalf("invalid original executed: %+v", nr)
			}
		})
	}
}

func TestDualRepoDesignRepositorySelfCheck(t *testing.T) {
	w, err := repo.ReleasedDualRepoWorkflow("generic-dualrepo-architecture")
	if err != nil {
		t.Fatal(err)
	}
	node := reviewNode(w, "technical-validate")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "local0", ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	// Execute the published template helpers themselves. The design stage owns
	// duplicate design IDs/roots; downstream merge checks only actual risk.
	const script = `import ast, pathlib, sys
tree=ast.parse(sys.stdin.read())
scope={'Path':pathlib.Path}
names={'need','repo_path','exact'}
helpers=[n for n in tree.body if isinstance(n,ast.FunctionDef) and n.name in names]
assert len(helpers)==len(names)
exec(compile(ast.Module(body=helpers,type_ignores=[]),'<published-design>','exec'),scope)
assert scope['repo_path']({'repoPath':'other/../local0'})==pathlib.Path('local0').resolve()
for action in (
    lambda: scope['repo_path']({'repoPath':'../local0'}),
    lambda: scope['exact']([{'id':'same'},{'id':'same'}],'id',['same','same'],'仓库')):
    try: action()
    except RuntimeError: pass
    else: raise AssertionError('unsafe or duplicate design accepted')
print('published design: equivalent path allowed; escape and duplicate IDs rejected')`
	cmd := exec.Command("python3", "-c", script)
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(node.Script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("published design self-check: %v %s", err, out)
	}
}

func TestDualRepoMergeChecksAllReviewedTargetsBeforeAnyPush(t *testing.T) {
	for _, name := range []string{"zero", "empty-target", "no-binding", "no-decision", "readonly", "wrong-branch", "stale-doc", "stale-target", "stale-source", "package-mismatch", "partial", "extra", "duplicate", "outside", "duplicate-binding", "second-readonly", "no-approval", "revoked-writer", "cross-project", "tampered-input", "wrong-design-id", "swapped-design-id", "ambiguous-design-path", "ambiguous-design-id", "noncanonical-design", "noncanonical-receipt", "swapped-design-commit", "conflicting-design-path", "wrong-design-path", "escaped-design-path", "second-no-grant", "second-denied-write", "remote-reject-second", "single", "dual", "alternate-target", "http-single", "http-dual", "real-single", "real-dual"} {
		t.Run(name, func(t *testing.T) {
			if strings.HasPrefix(name, "real-") && runtime.GOOS != "linux" && os.Getenv("LOOPFORGE_TEST_LINUX_IMAGE") == "" {
				t.Skip("原验收脚本读取 Linux /proc；在 Linux 或显式隔离 Linux 测试镜像中执行")
			}
			s, err := repo.OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			if _, err = s.InstallDualRepoTemplates(); err != nil {
				t.Fatal(err)
			}
			if _, err = copyDualFixture(s, "merge-root", "隔离合并测试", "platform"); err != nil {
				t.Fatal(err)
			}
			var w domain.WorkflowDefinition
			for _, item := range s.Workflows() {
				if isReleasedBundleFixture(item) && item.ProjectID == "platform" && item.BuiltinOrigin.Source == "generic-dualrepo-delivery" {
					w = item
				}
			}
			if w.ID == "" {
				t.Fatal("installed delivery copy missing")
			}
			root := t.TempDir()
			env := append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=file", "GIT_AUTHOR_NAME=QA", "GIT_COMMITTER_NAME=QA", "GIT_AUTHOR_EMAIL=qa@example.invalid", "GIT_COMMITTER_EMAIL=qa@example.invalid", "AGENTFLOW_REQUIREMENT_KEY=Q-1")
			count := "1"
			if name == "zero" {
				count = "0"
			}
			if name == "partial" || name == "dual" || name == "second-readonly" || name == "duplicate" || name == "real-dual" || name == "http-dual" || name == "swapped-design-id" || name == "swapped-design-commit" || name == "wrong-design-path" || name == "second-no-grant" || name == "second-denied-write" || name == "remote-reject-second" {
				count = "2"
			}
			setup := exec.Command("python3", "testdata/dualrepo_merge_fixture.py", root, name, count)
			setup.Env = env
			out, err := setup.CombinedOutput()
			if err != nil {
				t.Fatalf("fixture: %v %s", err, out)
			}
			var fixture struct {
				Bindings []domain.RepositoryContext                      `json:"bindings"`
				Remotes  []struct{ Path, Branch, Before, Source string } `json:"remotes"`
			}
			if err = json.Unmarshal(out, &fixture); err != nil {
				t.Fatalf("fixture JSON: %v %s", err, out)
			}
			if name == "second-no-grant" {
				fixture.Bindings[1].CloneURL = "https://missing-write-grant.example.invalid/repo.git"
			}
			project, _ := s.Project("platform")
			var gitSnapshot map[string]domain.GitHTTPExecutionCredential
			var deniedSecond atomic.Bool
			if name == "second-denied-write" || strings.HasPrefix(name, "http-") {
				env = append(env, "GIT_ALLOW_PROTOCOL=file:http")
				gitBinary, err := exec.LookPath("git")
				if err != nil {
					t.Fatal(err)
				}
				backend := &cgi.Handler{Path: gitBinary, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=isolated-test"}}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if name == "second-denied-write" && strings.HasPrefix(r.URL.Path, "/local1.git/") && (r.URL.Query().Get("service") == "git-receive-pack" || strings.HasSuffix(r.URL.Path, "/git-receive-pack")) {
						deniedSecond.Store(true)
						http.Error(w, "write access denied", http.StatusForbidden)
						return
					}
					backend.ServeHTTP(w, r)
				}))
				defer server.Close()
				entry := repo.PlatformGitHTTPHost{Host: strings.TrimPrefix(server.URL, "http://")}
				if err := s.CreatePlatformGitHTTPHost(t.Context(), &entry); err != nil {
					t.Fatal(err)
				}
				if err := s.SaveGitHTTPCredential(project.OwnerID, "", domain.GitHTTPCredentialSecret{GitHTTPCredential: domain.GitHTTPCredential{Host: server.URL}, Token: "isolated-test-only"}); err != nil {
					t.Fatal(err)
				}
				gitSnapshot = s.GitHTTPCredentialSecrets(t.Context(), project.OwnerID)
				for i := range fixture.Bindings {
					rc := &fixture.Bindings[i]
					rc.CloneURL = server.URL + "/" + rc.RepositoryID + ".git"
					cmd := exec.Command("git", "-C", filepath.Join(root, "lab", rc.WorkspaceDir), "remote", "set-url", "origin", rc.CloneURL)
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("bind isolated HTTP origin: %v %s", err, out)
					}
				}
			}
			run := domain.Run{ID: "lab", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: domain.TelemetryContext{ProjectID: project.ID, ResponsibleUserID: project.OwnerID}, Repositories: fixture.Bindings, Nodes: map[string]*domain.NodeRun{
				"acceptance-ready": {Status: "succeeded", Attempt: 1}, "product-acceptance": {Status: "succeeded", Attempt: 1},
			}}
			if name == "no-approval" {
				run.Nodes["product-acceptance"].Status = "waiting_approval"
			}
			if name == "revoked-writer" {
				run.ExecutionContext.ResponsibleUserID = 987654
			}
			for _, rc := range fixture.Bindings {
				pid := project.ID
				if name == "cross-project" {
					pid = "another-project"
					if err = s.PutProject(domain.Project{ID: pid, Name: pid, OwnerID: project.OwnerID}); err != nil {
						t.Fatal(err)
					}
				}
				if err = s.PutRepository(domain.Repository{ID: rc.RepositoryID, ProjectID: pid, Name: rc.RepositoryID, CloneURL: rc.CloneURL, DefaultBranch: rc.DefaultBranch}); err != nil {
					t.Fatal(err)
				}
			}
			workspace := filepath.Join(root, "lab")
			e := New(s, nil)
			// The fixture feeds real declared input aliases and immutable stored bytes.
			// Source selection/admission is exercised by configured_inputs_test.go.
			attachMergeDeclaredInputs(t, s, &run, workspace)

			if strings.HasPrefix(name, "real-") {
				runOriginalAcceptanceReady(t, e, run, root, env)
			}
			raw, err := os.ReadFile(filepath.Join(workspace, ".agentflow/inputs/lab--acceptance-ready/acceptance-receipt.json"))
			if err != nil {
				t.Fatal(err)
			}
			run.Artifacts = append(run.Artifacts, newArtifact(run.ID, "acceptance-ready", 1, "acceptance-receipt", ".loopforge-delivery/acceptance-receipt.json", "application/json", raw))
			attachMergeApproval(t, s, &run, raw)
			w = run.WorkflowSnapshot
			node := reviewNode(w, "acceptance-merge")
			_, guardErr := e.checkGitDeliveryNode(t.Context(), run, node.ID, gitSnapshot, true)
			var command string
			if guardErr == nil {
				command, guardErr = e.guardDualRepoRepositories(run, node.ID, "python3 -c "+shellSingleQuote(node.Script))
			}
			if name == "second-no-grant" {
				if guardErr == nil || !strings.Contains(guardErr.Error(), "未配置") {
					t.Fatalf("missing second grant was not checked: %v", guardErr)
				}
				inv := e.gateCommandInvocation(run, node.ID)
				if len(inv.Repositories) != 2 || !inv.Repositories[1].RequireHTTPDelivery {
					t.Fatal("runner did not require the reviewed second HTTP target")
				}
			}
			if guardErr == nil {
				materializeMergeInputs(t, e, run, node, workspace)
			}
			var executeErr error
			var executeOutput string
			if guardErr == nil {
				if name == "tampered-input" {
					var inputPath string
					for _, a := range run.Artifacts {
						if a.NodeID == domain.WorkflowInputNode("build") && a.Name == "test-packages.json" {
							inputPath = filepath.Join(workspace, artifactInputRelPath(run, a))
						}
					}
					if inputPath == "" {
						t.Fatal("missing declared package input")
					}
					if err = os.Chmod(inputPath, 0600); err != nil {
						t.Fatal(err)
					}
					if err = os.WriteFile(inputPath, []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				executeOutput, executeErr = executeForTargets(run, node.ExecutionScope, func(target executionTarget) (string, error) {
					cmd := exec.Command("sh", "-c", e.bindScriptContext(run, node.ID, bindExecutionTarget(command, target)))
					cmd.Dir = workspace
					cmd.Env = env
					out, err := cmd.CombinedOutput()
					return string(out), err
				})
			}
			// Display IDs and equivalent in-workspace paths do not change the
			// authorized repository or its reviewed commit. Ambiguous or wrong
			// targets must still fail before any remote write.
			wantSuccess := name == "single" || name == "dual" || name == "alternate-target" || name == "wrong-design-id" || name == "swapped-design-id" || name == "ambiguous-design-path" || name == "noncanonical-design" || name == "noncanonical-receipt" || strings.HasPrefix(name, "real-") || strings.HasPrefix(name, "http-")
			if name == "second-denied-write" && (guardErr != nil || executeErr == nil || !deniedSecond.Load() || !strings.Contains(executeOutput, "写入授权预检失败")) {
				t.Fatalf("did not reach the actual second receive-pack rejection: guard=%v execute=%v %s", guardErr, executeErr, executeOutput)
			}
			if wantSuccess != (guardErr == nil && executeErr == nil) {
				t.Errorf("success=%v guard=%v execute=%v\n%s", wantSuccess, guardErr, executeErr, executeOutput)
			}
			if name == "remote-reject-second" {
				ledger, err := os.ReadFile(filepath.Join(workspace, ".loopforge-delivery/acceptance-merge.json"))
				if err != nil || !strings.Contains(string(ledger), `"status": "incomplete"`) {
					t.Fatal("final remote rejection did not preserve incomplete state", err)
				}
			}
			for i, remote := range fixture.Remotes {
				cmd := exec.Command("git", "-C", remote.Path, "rev-parse", remote.Branch)
				cmd.Env = env
				out, err := cmd.Output()
				if err != nil {
					t.Fatal(err)
				}
				changed := strings.TrimSpace(string(out)) != remote.Before
				wantChanged := wantSuccess || name == "remote-reject-second" && i == 0
				if changed != wantChanged {
					t.Errorf("remote changed=%v wanted=%v", changed, wantChanged)
				}
				source, err := exec.Command("git", "-C", remote.Path, "rev-parse", "work").Output()
				if err != nil || strings.TrimSpace(string(source)) != remote.Source {
					t.Errorf("source branch was not preserved: %v %s", err, source)
				}
				if changed {
					if err := exec.Command("git", "-C", remote.Path, "merge-base", "--is-ancestor", remote.Source, remote.Branch).Run(); err != nil {
						t.Errorf("remote target does not contain reviewed source: %v", err)
					}
				}
				t.Logf("independent remote %d: changed=%v expected=%v source-preserved=%v", i, changed, wantChanged, strings.TrimSpace(string(source)) == remote.Source)
			}
			if name == "remote-reject-second" {
				// Retry only the isolated fixture. The existing write preflight
				// blocks this partial state before the merge script; neither
				// repository may receive a duplicate push on repeated retries.
				if err := os.Remove(filepath.Join(fixture.Remotes[1].Path, "hooks", "pre-receive")); err != nil {
					t.Fatal(err)
				}
				for _, remote := range fixture.Remotes {
					hook := filepath.Join(remote.Path, "hooks", "post-receive")
					if err := os.WriteFile(hook, []byte("#!/bin/sh\necho push >> "+shellSingleQuote(filepath.Join(remote.Path, "resume-pushes"))+"\n"), 0700); err != nil {
						t.Fatal(err)
					}
				}
				first, err := exec.Command("git", "-C", fixture.Remotes[0].Path, "rev-parse", fixture.Remotes[0].Branch).Output()
				if err != nil {
					t.Fatal(err)
				}
				for attempt := 0; attempt < 2; attempt++ {
					output, err := executeForTargets(run, node.ExecutionScope, func(target executionTarget) (string, error) {
						cmd := exec.Command("sh", "-c", e.bindScriptContext(run, node.ID, bindExecutionTarget(command, target)))
						cmd.Dir, cmd.Env = workspace, env
						out, err := cmd.CombinedOutput()
						return string(out), err
					})
					if err == nil || !strings.Contains(output, "Git写入授权预检失败") {
						t.Fatal("unexpected partial retry outcome", err, output)
					}
				}
				after, err := exec.Command("git", "-C", fixture.Remotes[0].Path, "rev-parse", fixture.Remotes[0].Branch).Output()
				if err != nil || string(first) != string(after) {
					t.Fatal("first repository committed twice", err)
				}
				for i, remote := range fixture.Remotes {
					pushes, _ := os.ReadFile(filepath.Join(remote.Path, "resume-pushes"))
					if got, want := strings.Count(string(pushes), "push\n"), 0; got != want {
						t.Fatalf("repository %d pushed %d times during resume, want %d", i, got, want)
					}
				}
			}
		})
	}
}

// Execute the installed, unmodified acceptance-ready script against real bare
// remotes, package bytes, a live loopback page and Linux process state. The
// generated receipt is archived verbatim; its design IDs differ from platform
// repository IDs. Docker is an explicit opt-in only on non-Linux test hosts.
func runOriginalAcceptanceReady(t *testing.T, e *Engine, run domain.Run, root string, env []string) {
	t.Helper()
	node := reviewNode(run.WorkflowSnapshot, "acceptance-ready")
	materializeMergeInputs(t, e, run, node, filepath.Join(root, "lab"))
	command, err := e.guardDualRepoRepositories(run, node.ID, "python3 -c "+shellSingleQuote(node.Script))
	if err != nil {
		t.Fatal(err)
	}
	targets, err := executionTargets(run, node.ExecutionScope)
	if err != nil || len(targets) != 1 {
		t.Fatal("acceptance-ready must execute once at workspace scope", err)
	}
	command = e.bindScriptContext(run, node.ID, bindExecutionTarget(command, targets[0]))
	script := filepath.Join(root, "ready.sh")
	if err = os.WriteFile(script, []byte(command), 0600); err != nil {
		t.Fatal(err)
	}
	helper, err := os.ReadFile("testdata/dualrepo_acceptance_fixture.py")
	if err != nil {
		t.Fatal(err)
	}
	helperPath := filepath.Join(root, "ready.py")
	if err = os.WriteFile(helperPath, helper, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{helperPath, filepath.Join(root, "lab"), script}
	cmd := exec.Command("python3", args...)
	if runtime.GOOS != "linux" {
		args = append([]string{"run", "--rm", "--pull=never", "--init", "--network", "none", "-v", root + ":" + root, "--entrypoint", "python3", os.Getenv("LOOPFORGE_TEST_LINUX_IMAGE")}, args...)
		cmd = exec.Command("docker", args...)
	}
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("original acceptance-ready: %v %s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(root, "lab/.loopforge-delivery/acceptance-receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		Repositories []struct {
			ID string `json:"repoId"`
		} `json:"repositories"`
	}
	if err = json.Unmarshal(raw, &receipt); err != nil {
		t.Fatal(err)
	}
	if len(receipt.Repositories) != len(run.Repositories) {
		t.Fatal("original receipt lost a target")
	}
	for i, row := range receipt.Repositories {
		if row.ID == run.Repositories[i].RepositoryID || !strings.HasPrefix(row.ID, "design") {
			t.Fatal("fixture did not exercise distinct design and platform identities")
		}
	}
	if err = os.WriteFile(filepath.Join(root, "lab/.agentflow/inputs/lab--acceptance-ready/acceptance-receipt.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// Keep the historic multi-repository failure matrix, but supply the current
// configurable transport instead of the removed delivery-input node convention.
func attachMergeDeclaredInputs(t *testing.T, s *repo.Store, run *domain.Run, workspace string) {
	t.Helper()
	groups := []struct {
		name  string
		files map[string]string
	}{
		{"product", map[string]string{"flow.json": ".loopforge-delivery/flow.json"}},
		{"technical", map[string]string{"technical-evidence.json": ".agentflow/inputs/lab--delivery-input/technical-evidence.json", "database-evidence.json": ".agentflow/inputs/lab--delivery-input/database-evidence.json", "technical-design.md": ".agentflow/inputs/lab--delivery-input/technical-design.md"}},
		{"cases", map[string]string{"test-plan.md": ".agentflow/inputs/lab--delivery-input/test-plan.md"}},
		{"build", map[string]string{"test-packages.json": ".agentflow/inputs/lab--delivery-input/test-packages.json"}},
		{"qa", map[string]string{"workspace-qa-routing.json": ".agentflow/inputs/lab--qa-route/qa-routing.json"}},
	}
	src := domain.Run{ID: "b", WorkflowID: "merge-fixture-source", Status: "succeeded", ExecutionContext: run.ExecutionContext,
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "merge-fixture-source"}, Nodes: map[string]*domain.NodeRun{"original": {NodeID: "original", Status: "succeeded", Attempt: 1}}}
	run.WorkflowSnapshot.Inputs = nil
	for _, group := range groups {
		input := domain.WorkflowInput{Name: group.name, WorkflowID: src.WorkflowID}
		for name, path := range group.files {
			body, err := os.ReadFile(filepath.Join(workspace, path))
			if err != nil {
				t.Fatal(err)
			}
			media := "application/json"
			if strings.HasSuffix(name, ".md") {
				media = "text/markdown"
			}
			src.Artifacts = append(src.Artifacts, newArtifact(src.ID, "original", 1, name, path, media, body))
			input.Artifacts = append(input.Artifacts, domain.WorkflowInputArtifact{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "original", Name: name}, As: name})
		}
		run.WorkflowSnapshot.Inputs = append(run.WorkflowSnapshot.Inputs, input)
	}
	if err := s.PutRun(src); err != nil {
		t.Fatal(err)
	}
	src, _ = s.RunProgress(src.ID)
	for _, input := range run.WorkflowSnapshot.Inputs {
		binding := domain.WorkflowInputBinding{Name: input.Name, RunID: src.ID, WorkflowID: src.WorkflowID, Revision: src.Revision, ReviewDigest: strings.Repeat("a", 64)}
		for _, want := range input.Artifacts {
			for _, a := range src.Artifacts {
				if a.Name == want.Name {
					binding.Files = append(binding.Files, domain.WorkflowInputFile{SourceID: a.ID, NodeID: a.NodeID, Name: a.Name, As: want.As, Path: a.Path, MediaType: a.MediaType, SHA256: a.SHA256, Size: a.Size, Attempt: a.Attempt})
				}
			}
		}
		run.ExecutionContext.WorkflowInputs = append(run.ExecutionContext.WorkflowInputs, binding)
	}
	seedWorkflowInputs(run)
	if err := s.PutRun(*run); err != nil {
		t.Fatal(err)
	}
	*run, _ = s.RunProgress(run.ID)
}

func attachMergeApproval(t *testing.T, s *repo.Store, run *domain.Run, receiptBytes []byte) {
	t.Helper()
	var receipt struct {
		Repositories []struct {
			Path   string `json:"repoPath"`
			Branch string `json:"branch"`
			Base   string `json:"targetBranch"`
			Commit string `json:"commit"`
		}
	}
	if err := json.Unmarshal(receiptBytes, &receipt); err != nil {
		t.Fatal(err)
	}
	scope := domain.GitWriteScope{}
	for _, target := range receipt.Repositories {
		id := "unbound"
		for _, rc := range run.Repositories {
			if rc.WorkspaceDir == filepath.ToSlash(filepath.Clean(target.Path)) {
				id = rc.RepositoryID
				break
			}
		}
		scope.Repositories = append(scope.Repositories, domain.GitWriteRepository{RepositoryID: id, Path: filepath.ToSlash(filepath.Clean(target.Path)), WorkBranch: target.Branch, BaseBranch: target.Base, Commit: target.Commit})
	}
	raw, _ := json.Marshal(scope)
	run.Artifacts = append(run.Artifacts, newArtifact(run.ID, "acceptance-ready", 1, "git-scope", ".loopforge-delivery/acceptance-git-scope.json", "application/json", raw),
		newArtifact(run.ID, "acceptance-ready", 1, "acceptance-document", ".loopforge-delivery/产品验收.md", "text/markdown", []byte("# 独立合并验收")))
	_, batch, err := configuredReviewReceipt(*run, "product-acceptance")
	if err != nil {
		t.Fatal(err)
	}
	batch.Accepted = true
	run.Nodes["acceptance-ready"].ReviewBatch = batch
	if err := s.PutRun(*run); err != nil {
		t.Fatal(err)
	}
	*run, _ = s.RunProgress(run.ID)
}

func materializeMergeInputs(t *testing.T, e *Engine, run domain.Run, node domain.WorkflowNode, workspace string) {
	t.Helper()
	_, err := materializeInputs(workspace, run.WorkflowSnapshot, node, run, func(id string) (io.ReadCloser, error) {
		_, body, err := e.repo.OpenArtifactContent(t.Context(), run.ID, id)
		return body, err
	})
	if err != nil {
		t.Fatal(err)
	}
}
