package runner

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	lfruntime "agentflow/internal/runtime"
)

// Run the published graph through the platform and the actual HTTP Runner
// transport. A patch inventory must stay a summary, never a file manifest row.
func TestArtifactFileMetadataMatchesMountedFiles(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "platform", true: "network-runner"}[remote], func(t *testing.T) {
			t.Setenv("GIN_MODE", "release")
			server, store, eng := newDaemonTestServer(t)
			cache := lfruntime.RepositoryCacheRoot()
			t.Cleanup(func() { _ = os.RemoveAll(cache) })
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = eng.Drain(ctx)
			})
			ec := domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1, ExecutionMode: domain.ExecutionModeCloud}
			if remote {
				root := t.TempDir()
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
				waitFor(t, 10*time.Second, "file-transfer runner", func() bool {
					r := store.Runners()
					return len(r) == 1 && r[0].Status == domain.RunnerStatusOnline && r[0].SupportsArtifactTransfer()
				})
				machine := store.Runners()[0]
				machine.OwnerUserID = 1
				for _, err := range []error{store.PutRunner(machine), store.SetDefaultRunner(1, machine.ID, time.Now()), store.SetRunnerSharedProjects(machine.ID, 1, []string{"platform"}), store.SetProjectRunnerPreference(1, "platform", machine.ID, "")} {
					if err != nil {
						t.Fatal(err)
					}
				}
				ec.ExecutionMode, ec.ExecutionRunnerID = domain.ExecutionModeRunner, machine.ID
			}
			if err := store.PutSandbox(domain.SandboxProfile{ID: "metadata-native", Name: "Metadata fixture", ProjectID: "platform", Driver: domain.SandboxDriverNative}); err != nil {
				t.Fatal(err)
			}
			url := bareRemoteWithBaseline(t)
			if err := store.PutRepository(domain.Repository{ID: "metadata-code", ProjectID: "platform", Name: "Metadata code", CloneURL: url, DefaultBranch: "master"}); err != nil {
				t.Fatal(err)
			}
			for _, scenario := range []string{"mixed", "patch-only", "implicit-result"} {
				t.Run(scenario, func(t *testing.T) {
					producer := domain.WorkflowNode{ID: "arbitrary-writer", Type: "script", ScriptLanguage: "python", Script: `import json,os,pathlib
rc=json.loads(os.environ["AGENTFLOW_RUN_REPOSITORIES_JSON"])[0]
p=pathlib.Path(rc.get("workspaceDir") or ".","README.md")
p.write_text(p.read_text()+"changed\n")
print("producer output")`, MaxAttempts: 1}
					expected := []string{}
					switch scenario {
					case "mixed":
						producer.Script += "\npathlib.Path(\"declared.json\").write_text(\"{\\\"value\\\":42}\")"
						producer.ArtifactOutputs = []domain.ArtifactContract{{Name: "declared", Path: "declared.json", MediaType: "application/json", Required: true}}
						expected = []string{"declared"}
					case "patch-only":
						producer.ArtifactOutputs = []domain.ArtifactContract{{Name: "optional", Path: "not-produced.json", MediaType: "application/json"}}
					case "implicit-result":
						expected = []string{"result"}
					}
					want, _ := json.Marshal(expected)
					consumer := domain.WorkflowNode{ID: "arbitrary-reader", Type: "script", ScriptLanguage: "python", MaxAttempts: 1, Script: `import hashlib,json,os,pathlib
items=json.loads(os.environ['AGENTFLOW_ARTIFACTS_JSON'])
assert sorted(x['name'] for x in items)==` + string(want) + `, items
for item in items:
    p=pathlib.Path(item['path'])
    assert p.is_file(), item
    body=p.read_bytes()
    assert len(body)==item['size'], item
    assert hashlib.sha256(body).hexdigest()==item['sha256'], item
    assert item['nodeId']=='arbitrary-writer' and item['attempt']==1, item
assert not list(pathlib.Path('.agentflow/inputs').glob('**/repository-patch*'))
rc=json.loads(os.environ['AGENTFLOW_RUN_REPOSITORIES_JSON'])[0]
assert 'changed' in pathlib.Path(rc.get('workspaceDir') or '.', 'README.md').read_text()
print('mounted metadata verified')`}
					w := domain.WorkflowDefinition{ID: "metadata-" + scenario, Name: "Manifest " + scenario, ProjectID: "platform", SandboxProfileID: "metadata-native", Nodes: []domain.WorkflowNode{producer, consumer}, Edges: []domain.WorkflowEdge{{Source: producer.ID, Target: consumer.ID}}}
					if err := store.PutWorkflow(w); err != nil {
						t.Fatal(err)
					}
					if _, err := store.PublishWorkflow(w.ID); err != nil {
						t.Fatal(err)
					}
					rc := domain.RepositoryContext{RepositoryID: "metadata-code", Name: "Metadata code", WorkspaceDir: "application", CloneURL: url, DefaultBranch: "master", BaseBranch: "master", WorkBranch: "feature/" + scenario}
					run, err := eng.StartWithExecutionContext(w.ID, "metadata", rc, ec)
					if err != nil {
						t.Fatal(err)
					}
					waitFor(t, 30*time.Second, "manifest graph", func() bool { run, _ = store.RunProgress(run.ID); return domain.TerminalRunStatus(run.Status) })
					if run.Status != "succeeded" || !strings.Contains(run.Nodes[consumer.ID].Output, "mounted metadata verified") {
						body, _ := json.Marshal(run.Nodes)
						t.Fatalf("run=%s nodes=%s", run.Status, body)
					}
					patch, ok := latestArtifact(run, producer.ID, "repository-patch")
					if !ok {
						t.Fatal("repository summary lost", patch)
					}
					_, body, err := store.OpenArtifactContent(t.Context(), run.ID, patch.ID)
					if err != nil {
						t.Fatal(err)
					}
					summary, err := io.ReadAll(body)
					body.Close()
					if err != nil || !strings.Contains(string(summary), "README.md") {
						t.Fatal("repository summary lost", string(summary), err)
					}
					if remote {
						found := false
						for _, task := range store.RunnerTasks() {
							if task.RunID == run.ID && task.NodeID == consumer.ID && task.Status == domain.RunnerTaskSuccess {
								found = true
								for _, file := range task.Invocation.Inputs {
									if strings.Contains(file.Path, "repository-patch") {
										t.Fatal("patch was added to Runner transport", file)
									}
								}
							}
						}
						if !found {
							t.Fatal("missing successful HTTP Runner task")
						}
					}
				})
			}
		})
	}
}
