package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	lfruntime "agentflow/internal/runtime"
)

// Both modes execute the same published graph, archive the real generated
// scope, approve its receipt and push through an authenticated Git server.
func TestConfiguredGitWritePublishedPlatformAndRunner(t *testing.T) {
	for _, runnerMode := range []bool{false, true} {
		t.Run(map[bool]string{false: "platform", true: "runner"}[runnerMode], func(t *testing.T) {
			t.Setenv("GIN_MODE", "release")
			server, store, eng := newDaemonTestServer(t)
			cacheRoot := lfruntime.RepositoryCacheRoot()
			t.Cleanup(func() { _ = os.RemoveAll(cacheRoot) })
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = eng.Drain(ctx)
			})
			root := t.TempDir()
			git := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Fixture", "GIT_COMMITTER_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatal(args, err, string(out))
				}
				return strings.TrimSpace(string(out))
			}
			remotePath := filepath.Join(root, "code.git")
			git("init", "--bare", "--initial-branch=release-demo", remotePath)
			git("-C", remotePath, "config", "http.receivepack", "true")
			seed := filepath.Join(root, "seed")
			git("clone", remotePath, seed)
			git("-C", seed, "commit", "--allow-empty", "-m", "初始测试提交")
			git("-C", seed, "push", "origin", "release-demo")
			before := git("--git-dir="+remotePath, "rev-parse", "release-demo")
			binary, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			backend := &cgi.Handler{Path: binary, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=fixture"}}
			gitServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, token, _ := r.BasicAuth()
				if user != "fixture" || token != "fixture-only-token" {
					w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				backend.ServeHTTP(w, r)
			}))
			t.Cleanup(gitServer.Close)
			host := repo.PlatformGitHTTPHost{Host: strings.TrimPrefix(gitServer.URL, "http://")}
			if err = store.CreatePlatformGitHTTPHost(t.Context(), &host); err != nil {
				t.Fatal(err)
			}
			if err = store.SaveGitHTTPCredential(1, "", domain.GitHTTPCredentialSecret{GitHTTPCredential: domain.GitHTTPCredential{Host: gitServer.URL, Username: "fixture"}, Token: "fixture-only-token"}); err != nil {
				t.Fatal(err)
			}
			ec := domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1}
			if runnerMode {
				daemon, err := New(Config{ExtraBinaries: artifactTestBinaries(root), ServerURL: server.URL, BootstrapToken: "boot-secret", StatePath: filepath.Join(root, "runner.json"), DefaultWorkspaceRoot: filepath.Join(root, "workspaces"), HeartbeatInterval: time.Second, LongPollTimeout: time.Second, DisableAutoUpdate: true})
				if err != nil {
					t.Fatal(err)
				}
				runnerCache := lfruntime.RepositoryCacheRoot()
				t.Cleanup(func() { _ = os.RemoveAll(runnerCache) })
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- daemon.Run(ctx) }()
				t.Cleanup(func() { cancel(); <-done })
				waitFor(t, 10*time.Second, "runner ready", func() bool {
					r := store.Runners()
					return len(r) == 1 && r[0].Status == domain.RunnerStatusOnline && r[0].SupportsArtifactTransfer()
				})
				machine := store.Runners()[0]
				machine.OwnerUserID = 1
				if err = store.PutRunner(machine); err != nil {
					t.Fatal(err)
				}
				if err = store.SetDefaultRunner(1, machine.ID, time.Now()); err != nil {
					t.Fatal(err)
				}
				if err = store.SetRunnerSharedProjects(machine.ID, 1, []string{"platform"}); err != nil {
					t.Fatal(err)
				}
				if err = store.SetProjectRunnerPreference(1, "platform", machine.ID, ""); err != nil {
					t.Fatal(err)
				}
				ec.ExecutionMode, ec.ExecutionRunnerID = domain.ExecutionModeRunner, machine.ID
			}
			if err = store.PutSandbox(domain.SandboxProfile{ID: "git-config-native", Name: "Git fixture", ProjectID: "platform", Driver: domain.SandboxDriverNative}); err != nil {
				t.Fatal(err)
			}
			rc := domain.RepositoryContext{RepositoryID: "arbitrary-repository", Name: "Configured code", WorkspaceDir: "application", CloneURL: gitServer.URL + "/code.git", DefaultBranch: "release-demo", BaseBranch: "release-demo", WorkBranch: "feature/configured"}
			if err = store.PutRepository(domain.Repository{ID: rc.RepositoryID, ProjectID: "platform", Name: rc.Name, CloneURL: rc.CloneURL, DefaultBranch: rc.DefaultBranch}); err != nil {
				t.Fatal(err)
			}
			ref := domain.WorkflowArtifactRef{NodeID: "prepare-change", Name: "write-scope"}
			w := domain.WorkflowDefinition{ID: "configured-git-real", Name: "可配置提交", ProjectID: "platform", SandboxProfileID: "git-config-native", Nodes: []domain.WorkflowNode{
				{ID: ref.NodeID, Type: "script", ScriptLanguage: "python", Script: `import os,json,subprocess,pathlib
rc=json.loads(os.environ['AGENTFLOW_RUN_REPOSITORIES_JSON'])[0]
def git(*args): return subprocess.check_output(['git','-C',rc['workspaceDir'],*args],text=True).strip()
pathlib.Path(rc['workspaceDir'],'change.txt').write_text('configured write\n')
git('add','change.txt'); git('commit','-m','可配置测试提交')
pathlib.Path('scope.json').write_text(json.dumps({'repositories':[{'repositoryId':rc['repositoryId'],'path':rc['workspaceDir'],'workBranch':rc['workBranch'],'baseBranch':rc['baseBranch'],'commit':git('rev-parse','HEAD')}]}))`, ArtifactOutputs: []domain.ArtifactContract{{Name: ref.Name, Path: "scope.json", MediaType: "application/json", Required: true}}},
				{ID: "validate-change", Type: "script", Script: "test -s scope.json"},
				{ID: "owner-confirms", Type: "approval", ReviewSource: "validate-change", ReviewDocuments: []domain.WorkflowArtifactRef{ref}, RequireApprovers: true, Approvers: &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}},
				{ID: "release-change", Type: "script", ScriptLanguage: "python", Script: "import os,json,subprocess\nfor target in json.loads(os.environ['AGENTFLOW_GIT_TARGETS']): subprocess.run(['git','-C',target['path'],'push','origin','HEAD:refs/heads/'+target['branch']],check=True)", GitWrite: &domain.WorkflowGitWrite{Target: "base", Scope: ref, CredentialPolicy: "http-token"}},
			}, Edges: []domain.WorkflowEdge{{Source: ref.NodeID, Target: "validate-change"}, {Source: "validate-change", Target: "owner-confirms"}, {Source: "owner-confirms", Target: "release-change"}}}
			if err = store.PutWorkflow(w); err != nil {
				t.Fatal(err)
			}
			if _, err = store.PublishWorkflow(w.ID); err != nil {
				t.Fatal(err)
			}
			run, err := eng.StartWithExecutionContext(w.ID, "change", rc, ec)
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, 30*time.Second, "real scope review", func() bool {
				run, _ = store.RunProgress(run.ID)
				return run.Nodes["owner-confirms"].Status == "waiting_approval" || domain.TerminalRunStatus(run.Status)
			})
			if run.Nodes["owner-confirms"].Status != "waiting_approval" {
				t.Fatalf("before approval: %+v", run.Nodes)
			}
			if git("--git-dir="+remotePath, "rev-parse", "release-demo") != before {
				t.Fatal("pushed before approval")
			}
			batch := run.Nodes["validate-change"].ReviewBatch
			expected := engine.NodeExpectation{NodeID: "owner-confirms", Status: "waiting_approval", Attempt: 1, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}}
			if err = eng.ApproveBy(1, run.ID, "owner-confirms", "", expected); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 30*time.Second, "approved push", func() bool { run, _ = store.RunProgress(run.ID); return domain.TerminalRunStatus(run.Status) })
			if run.Status != "succeeded" {
				state, _ := json.Marshal(run.Nodes)
				t.Fatalf("after approval: %s", state)
			}
			var scope domain.GitWriteScope
			for _, a := range run.Artifacts {
				if a.Name == ref.Name {
					_, reader, err := store.OpenArtifactContent(t.Context(), run.ID, a.ID)
					if err != nil {
						t.Fatal(err)
					}
					err = json.NewDecoder(reader).Decode(&scope)
					reader.Close()
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			if len(scope.Repositories) != 1 || git("--git-dir="+remotePath, "rev-parse", "release-demo") != scope.Repositories[0].Commit {
				t.Fatal("approved commit not pushed")
			}
			if runnerMode {
				found := false
				for _, task := range store.RunnerTasks() {
					if task.RunID == run.ID && task.NodeID == "release-change" && task.Status == domain.RunnerTaskSuccess {
						found = true
					}
				}
				if !found {
					t.Fatal("missing real Runner push task")
				}
			}
		})
	}
}
