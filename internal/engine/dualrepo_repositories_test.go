package engine

import (
	"encoding/json"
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
			s, err := repo.OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			if err = s.InstallDualRepoTemplates(); err != nil {
				t.Fatal(err)
			}
			if _, err = s.CopyDualRepoTemplates("persisted-ready", "原件执行加载", "", "platform"); err != nil {
				t.Fatal(err)
			}
			w, _ := s.Workflow("persisted-ready-delivery")
			root := t.TempDir()
			setup := exec.Command("python3", "testdata/dualrepo_merge_fixture.py", root, "single", "1")
			setup.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=file", "GIT_AUTHOR_NAME=QA", "GIT_COMMITTER_NAME=QA", "GIT_AUTHOR_EMAIL=qa@example.invalid", "GIT_COMMITTER_EMAIL=qa@example.invalid")
			out, err := setup.CombinedOutput()
			if err != nil {
				t.Fatal(err, string(out))
			}
			var fixture struct {
				Bindings []domain.RepositoryContext `json:"bindings"`
			}
			if err = json.Unmarshal(out, &fixture); err != nil {
				t.Fatal(err)
			}
			rc := fixture.Bindings[0]
			rc.LocalPath = filepath.Join(root, "lab", rc.WorkspaceDir)
			if err = s.PutRepository(domain.Repository{ID: rc.RepositoryID, ProjectID: "platform", Name: rc.RepositoryID, CloneURL: rc.CloneURL, DefaultBranch: rc.DefaultBranch}); err != nil {
				t.Fatal(err)
			}
			node := domain.WorkflowNode{ID: "acceptance-ready", Type: "script", ScriptLanguage: "shell", Script: "echo PERSISTED-ORIGINALS-VERIFIED", MaxAttempts: 1}
			w.Nodes, w.Edges, w.SandboxProfileID = []domain.WorkflowNode{node}, nil, "test-native"
			// This fixture isolates persistence-to-executor loading. Approved
			// product/technical admission has its own original-byte fixtures.
			w.Tags = nil
			w.Nodes = append(w.Nodes, domain.WorkflowNode{ID: deliveryInputNode, Type: "script"})
			w.Edges = []domain.WorkflowEdge{{Source: deliveryInputNode, Target: node.ID}}
			r := domain.Run{ID: "lab", WorkflowID: w.ID, WorkflowSnapshot: w, Repositories: []domain.RepositoryContext{rc}, ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1}, Nodes: map[string]*domain.NodeRun{node.ID: {NodeID: node.ID, Status: "pending"}}}
			r.Nodes[deliveryInputNode] = &domain.NodeRun{NodeID: deliveryInputNode, Status: "succeeded"}
			for _, name := range []string{"technical-evidence", "test-packages"} {
				if scenario == "missing" && name == "technical-evidence" {
					continue
				}
				raw, err := os.ReadFile(filepath.Join(root, "lab/.agentflow/inputs/lab--delivery-input", name+".json"))
				if err != nil {
					t.Fatal(err)
				}
				if scenario == "tampered" && name == "technical-evidence" {
					raw = []byte(`{"repositories":[]}`)
				}
				r.Artifacts = append(r.Artifacts, newArtifact(r.ID, deliveryInputNode, 0, name, "delivery/"+name+".json", "application/json", raw))
			}
			e := New(s, lfRuntime.NewManagerWithLimit(t.TempDir(), 1))
			leaseRunnerDispatch(t, e, r)
			metadata, _ := s.RunProgress(r.ID)
			for _, a := range metadata.Artifacts {
				if a.Content != "" {
					t.Fatal("fixture did not exercise metadata-only load")
				}
			}
			e.executeNode(t.Context(), r.ID, w, node)
			got, _ := s.RunState(r.ID)
			nr := got.Nodes[node.ID]
			if scenario == "valid" {
				if nr.Status != "succeeded" || !strings.Contains(nr.Output, "PERSISTED-ORIGINALS-VERIFIED") {
					t.Fatalf("production execution: %+v", nr)
				}
			} else if nr.Status != "failed" || strings.Contains(nr.Output, "PERSISTED-ORIGINALS-VERIFIED") {
				t.Fatalf("invalid originals executed: %+v", nr)
			}
			if inv := e.gateCommandInvocation(got, node.ID); inv.Repositories[0].RequireHTTPDelivery {
				t.Fatal("read-only acceptance acquired a write permission requirement")
			}
		})
	}
}

func TestDualRepoMergeChecksAllReviewedTargetsBeforeAnyPush(t *testing.T) {
	for _, name := range []string{"zero", "empty-target", "no-binding", "no-decision", "readonly", "wrong-branch", "stale-doc", "stale-target", "stale-source", "package-mismatch", "partial", "extra", "duplicate", "outside", "duplicate-binding", "second-readonly", "no-approval", "revoked-writer", "cross-project", "tampered-input", "wrong-design-id", "swapped-design-id", "ambiguous-design-path", "ambiguous-design-id", "noncanonical-design", "noncanonical-receipt", "second-no-grant", "second-denied-write", "remote-reject-second", "single", "dual", "http-single", "http-dual", "real-single", "real-dual"} {
		t.Run(name, func(t *testing.T) {
			if strings.HasPrefix(name, "real-") && runtime.GOOS != "linux" && os.Getenv("LOOPFORGE_TEST_LINUX_IMAGE") == "" {
				t.Skip("原验收脚本读取 Linux /proc；在 Linux 或显式隔离 Linux 测试镜像中执行")
			}
			s, err := repo.OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			if err = s.InstallDualRepoTemplates(); err != nil {
				t.Fatal(err)
			}
			if _, err = s.CopyDualRepoTemplates("merge-root", "隔离合并测试", "", "platform"); err != nil {
				t.Fatal(err)
			}
			var w domain.WorkflowDefinition
			for _, item := range s.Workflows() {
				if repo.IsDualRepo(item) && item.ProjectID == "platform" && item.BuiltinOrigin.Source == "generic-dualrepo-delivery" {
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
			if name == "partial" || name == "dual" || name == "second-readonly" || name == "duplicate" || name == "real-dual" || name == "http-dual" || name == "swapped-design-id" || name == "second-no-grant" || name == "second-denied-write" || name == "remote-reject-second" {
				count = "2"
			}
			setup := exec.Command("python3", "testdata/dualrepo_merge_fixture.py", root, name, count)
			setup.Env = env
			out, err := setup.CombinedOutput()
			if err != nil {
				t.Fatalf("fixture: %v %s", err, out)
			}
			var fixture struct {
				Bindings []domain.RepositoryContext      `json:"bindings"`
				Remotes  []struct{ Path, Before string } `json:"remotes"`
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
			for _, name := range []string{"technical-evidence", "test-packages"} {
				raw, err := os.ReadFile(filepath.Join(workspace, ".agentflow/inputs/lab--delivery-input", name+".json"))
				if err != nil {
					t.Fatal(err)
				}
				run.Artifacts = append(run.Artifacts, newArtifact(run.ID, deliveryInputNode, 0, name, "delivery/"+name+".json", "application/json", raw))
			}
			if strings.HasPrefix(name, "real-") {
				runOriginalAcceptanceReady(t, e, run, root, env)
			}
			raw, err := os.ReadFile(filepath.Join(workspace, ".agentflow/inputs/lab--acceptance-ready/acceptance-receipt.json"))
			if err != nil {
				t.Fatal(err)
			}
			run.Artifacts = append(run.Artifacts, newArtifact(run.ID, "acceptance-ready", 1, "acceptance-receipt", ".loopforge-delivery/acceptance-receipt.json", "application/json", raw))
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
				for _, development := range s.Workflows() {
					if development.ProjectID != project.ID || development.BuiltinOrigin == nil || development.BuiltinOrigin.Source != "generic-dualrepo-development" {
						continue
					}
					devRun := run
					devRun.WorkflowID, devRun.WorkflowSnapshot = development.ID, development
					if _, err = e.checkGitDeliveryNode(t.Context(), devRun, "development-submit", nil, true); err == nil {
						t.Fatal("03 ignored the missing second grant")
					}
					if repos, err := e.checkGitDeliveryNode(t.Context(), devRun, "development-stage", nil, true); err != nil || len(repos) != 0 {
						t.Fatal("early development acquired Git write requirements", err)
					}
					devRun.Repositories = append([]domain.RepositoryContext(nil), run.Repositories...)
					devRun.Repositories[1].ReadOnly = true
					devRun.Artifacts = append([]domain.Artifact(nil), run.Artifacts...)
					for i, a := range devRun.Artifacts {
						if a.NodeID != deliveryInputNode || a.Name != "technical-evidence" {
							continue
						}
						var design map[string]any
						if err := json.Unmarshal([]byte(a.Content), &design); err != nil {
							t.Fatal(err)
						}
						design["repositories"].([]any)[1].(map[string]any)["access"] = "read_only"
						raw, _ := json.Marshal(design)
						devRun.Artifacts[i] = newArtifact(run.ID, a.NodeID, 0, a.Name, a.Path, a.MediaType, raw)
					}
					if repos, err := e.checkGitDeliveryNode(t.Context(), devRun, "development-submit", nil, true); err != nil || len(repos) != 1 {
						t.Fatal("read-only repository acquired a write requirement", err)
					}
					if inv := e.gateCommandInvocation(devRun, "development-submit"); inv.Repositories[1].RequireHTTPDelivery {
						t.Fatal("runner required a write grant for a read-only repository")
					}
				}
			}
			var executeErr error
			var executeOutput string
			if guardErr == nil {
				if name == "tampered-input" {
					if err = os.WriteFile(filepath.Join(workspace, ".agentflow/inputs/lab--delivery-input/test-packages.json"), []byte("{}"), 0600); err != nil {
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
			wantSuccess := name == "single" || name == "dual" || strings.HasPrefix(name, "real-") || strings.HasPrefix(name, "http-")
			if name == "second-denied-write" && (guardErr != nil || executeErr == nil || !deniedSecond.Load() || !strings.Contains(executeOutput, "写入授权预检失败")) {
				t.Fatalf("did not reach the actual second receive-pack rejection: guard=%v execute=%v %s", guardErr, executeErr, executeOutput)
			}
			if wantSuccess != (guardErr == nil && executeErr == nil) {
				t.Fatalf("success=%v guard=%v execute=%v\n%s", wantSuccess, guardErr, executeErr, executeOutput)
			}
			if name == "remote-reject-second" {
				ledger, err := os.ReadFile(filepath.Join(workspace, ".loopforge-delivery/acceptance-merge.json"))
				if err != nil || !strings.Contains(string(ledger), `"status": "incomplete"`) {
					t.Fatal("final remote rejection did not preserve incomplete state", err)
				}
			}
			for i, remote := range fixture.Remotes {
				cmd := exec.Command("git", "-C", remote.Path, "rev-parse", "test")
				cmd.Env = env
				out, err := cmd.Output()
				if err != nil {
					t.Fatal(err)
				}
				changed := strings.TrimSpace(string(out)) != remote.Before
				wantChanged := wantSuccess || name == "remote-reject-second" && i == 0
				if changed != wantChanged {
					t.Fatalf("remote changed=%v wanted=%v", changed, wantChanged)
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
		args = append([]string{"run", "--rm", "--init", "--platform", "linux/amd64", "--network", "none", "-v", root + ":" + root, "--entrypoint", "python3", os.Getenv("LOOPFORGE_TEST_LINUX_IMAGE")}, args...)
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
