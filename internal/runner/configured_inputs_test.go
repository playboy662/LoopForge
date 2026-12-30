package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestConfiguredInputCrossRunUsesRealRunnerTransfer(t *testing.T) {
	t.Setenv("GIN_MODE", "release")
	server, store, eng := newDaemonTestServer(t)
	root := t.TempDir()
	daemon, err := New(Config{ExtraBinaries: artifactTestBinaries(root), ServerURL: server.URL, BootstrapToken: "boot-secret", StatePath: filepath.Join(root, "state.json"), DefaultWorkspaceRoot: filepath.Join(root, "workspaces"), HeartbeatInterval: time.Second, LongPollTimeout: time.Second, DisableAutoUpdate: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- daemon.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, 10*time.Second, "runner artifact capability", func() bool {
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
	if err = store.PutSandbox(domain.SandboxProfile{ID: "configured-input-native", Name: "Private input sandbox", ProjectID: "platform", Driver: domain.SandboxDriverNative}); err != nil {
		t.Fatal(err)
	}
	issue := domain.Issue{ID: "runner-input-issue", ProjectID: "platform", Title: "跨运行二进制原件", AssigneeUserID: 1, Status: "todo"}
	if err = store.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	source := domain.WorkflowDefinition{ID: "runner-source-config", Name: "Runner来源", ProjectID: "platform", RepositoryPolicy: "optional", SandboxProfileID: "configured-input-native", Nodes: []domain.WorkflowNode{{ID: "emit-binary", Type: "script", ScriptLanguage: "shell", Script: "printf '\\000\\377\\014*' > payload.bin", ArtifactOutputs: []domain.ArtifactContract{{Name: "archive", Path: "payload.bin", MediaType: "application/octet-stream", Required: true}}}}}
	if err = store.PutWorkflow(source); err != nil {
		t.Fatal(err)
	}
	if _, err = store.PublishWorkflow(source.ID); err != nil {
		t.Fatal(err)
	}
	ec := domain.TelemetryContext{ProjectID: "platform", IssueID: issue.ID, ResponsibleUserID: 1, ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: machine.ID}
	run, err := eng.StartWithExecutionContext(source.ID, "source", domain.RepositoryContext{}, ec)
	if err != nil {
		t.Fatal(err)
	}
	if run.ExecutionContext.ExecutionRunnerID != machine.ID {
		t.Fatal("source did not bind actual runner", run.ExecutionContext)
	}
	var producer domain.Run
	waitFor(t, 20*time.Second, "source archive", func() bool { producer, _ = store.RunProgress(run.ID); return domain.TerminalRunStatus(producer.Status) })
	if producer.Status != "succeeded" {
		t.Fatal(producer.Nodes)
	}
	consumer := domain.WorkflowDefinition{ID: "runner-consumer-config", Name: "Runner消费", ProjectID: "platform", RepositoryPolicy: "optional", SandboxProfileID: "configured-input-native", Inputs: []domain.WorkflowInput{{Name: "package", WorkflowID: source.ID, Artifacts: []domain.WorkflowInputArtifact{{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "emit-binary", Name: "archive"}, As: "input-file"}}}}, Nodes: []domain.WorkflowNode{{ID: "consume-binary", Type: "script", ScriptLanguage: "python", Script: `import os,json,hashlib
from pathlib import Path
item=json.loads(os.environ['AGENTFLOW_INPUTS_JSON'])['package'][0]
data=Path(item['path']).read_bytes()
assert data==bytes([0,255,12,42]) and hashlib.sha256(data).hexdigest()==item['sha256']
assert item['sourceRevision'] > 0 and item['sourceAttempt'] == 1
assert item['sourceWorkflowId'] == 'runner-source-config'
print('cross-run binary checked')`}}}
	if err = store.PutWorkflow(consumer); err != nil {
		t.Fatal(err)
	}
	if _, err = store.PublishWorkflow(consumer.ID); err != nil {
		t.Fatal(err)
	}
	result, err := eng.StartWithExecutionContext(consumer.ID, "consume", domain.RepositoryContext{}, ec)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "consumer archive transfer", func() bool { result, _ = store.RunProgress(result.ID); return domain.TerminalRunStatus(result.Status) })
	if result.Status != "succeeded" || !strings.Contains(result.Nodes["consume-binary"].Output, "cross-run binary checked") {
		t.Fatalf("consumer=%s nodes=%+v", result.Status, result.Nodes)
	}
	if len(result.ExecutionContext.WorkflowInputs) != 1 || result.ExecutionContext.WorkflowInputs[0].RunID != producer.ID {
		t.Fatal("source identity lost")
	}
	if result.ExecutionContext.ExecutionRunnerID != machine.ID {
		t.Fatal("consumer did not bind actual runner")
	}
	for _, id := range []string{producer.ID, result.ID} {
		found := false
		for _, task := range store.RunnerTasks() {
			if task.RunID == id && task.Status == domain.RunnerTaskSuccess {
				found = true
			}
		}
		if !found {
			t.Fatal("no successful real runner task", id)
		}
	}
}
