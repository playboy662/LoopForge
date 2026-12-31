package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/runtime"
)

func TestConfiguredInputCrossRunUsesRealRunnerTransfer(t *testing.T) {
	t.Setenv("GIN_MODE", "release")
	server, store, eng := newDaemonTestServer(t)
	root := t.TempDir()
	cli := filepath.Join(root, "fixture-codebuddy")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nprintf '{\"type\":\"result\",\"result\":\"isolated fixture\"}\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTFLOW_CODEBUDDY_BIN", cli)
	binaries := artifactTestBinaries(root)
	binaries["codebuddy"] = cli
	daemon, err := New(Config{ExtraBinaries: binaries, ServerURL: server.URL, BootstrapToken: "boot-secret", StatePath: filepath.Join(root, "state.json"), DefaultWorkspaceRoot: filepath.Join(root, "workspaces"), HeartbeatInterval: time.Second, LongPollTimeout: time.Second, DisableAutoUpdate: true})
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
	consumer.Nodes[0].RunOnWorkspaceRebuild = true
	consumer.Nodes[0].Script += "\nPath('review.md').write_text('verified frozen binary')"
	consumer.Nodes[0].ArtifactOutputs = []domain.ArtifactContract{{Name: "review", Path: "review.md", MediaType: "text/markdown", Required: true}}
	consumer.Nodes = append(consumer.Nodes, domain.WorkflowNode{ID: "review", Type: "approval", ReviewSource: "consume-binary", ReviewDocuments: []domain.WorkflowArtifactRef{{NodeID: "consume-binary", Name: "review"}}, Approvers: &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}})
	consumer.Nodes = append(consumer.Nodes, domain.WorkflowNode{ID: "hold", Name: "保留隔离工作区", Type: "approval"})
	consumer.Edges = []domain.WorkflowEdge{{Source: "consume-binary", Target: "review", When: "success"}, {Source: "review", Target: "hold", When: "success"}}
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
	t.Cleanup(func() { _ = eng.Cancel(result.ID) })
	waitFor(t, 20*time.Second, "consumer archive transfer", func() bool {
		result, _ = store.RunProgress(result.ID)
		return result.Status == "waiting" || domain.TerminalRunStatus(result.Status)
	})
	if result.Status != "waiting" || !strings.Contains(result.Nodes["consume-binary"].Output, "cross-run binary checked") {
		t.Fatalf("consumer=%s nodes=%+v", result.Status, result.Nodes)
	}
	batch := result.Nodes["consume-binary"].ReviewBatch
	if batch == nil {
		t.Fatal("missing formal review")
	}
	if err = eng.ApproveBy(1, result.ID, "review", "approved fixture", engine.NodeExpectation{NodeID: "review", Status: "waiting_approval", Attempt: 1, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "formal approval completion", func() bool {
		result, _ = store.RunProgress(result.ID)
		return result.Nodes["hold"].Status == "waiting_approval" || domain.TerminalRunStatus(result.Status)
	})
	if result.Nodes["review"].Status != "succeeded" || result.Nodes["hold"].Status != "waiting_approval" {
		t.Fatal(result.Nodes)
	}
	before, _ := json.Marshal(result.Nodes)
	// Cold replay must use the consumer copy, even after its source disappears.
	if err = store.DeleteRun(producer.ID); err != nil {
		t.Fatal(err)
	}
	workspace, err := daemon.runnerWorkspaceRoot(domain.RunnerWorkspaceRequest{RunID: result.ID, WorkspaceLayout: result.ExecutionContext.RunnerWorkspaceLayout})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := runtime.CreateWorkspaceCheckpoint(workspace)
	if err != nil {
		t.Fatal(err)
	}
	daemon.closeRunSandboxes(t.Context(), result.ID)
	if err = os.RemoveAll(workspace); err != nil {
		t.Fatal(err)
	}
	if err = runtime.RestoreWorkspaceCheckpoint(workspace, archive); err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(filepath.Join(workspace, ".agentflow", "inputs")); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(workspace, "review.md")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if state, err := eng.EnsureWorkspaceReady(t.Context(), result.ID); err != nil || state.Status != "ready" {
		t.Fatalf("cold runner replay: %+v %v", state, err)
	}
	if data, err := os.ReadFile(filepath.Join(workspace, "review.md")); err != nil || string(data) != "verified frozen binary" {
		t.Fatalf("replayed file %q: %v", data, err)
	}
	result, _ = store.RunProgress(result.ID)
	after, _ := json.Marshal(result.Nodes)
	if string(before) != string(after) || !result.Nodes["consume-binary"].ReviewBatch.Accepted {
		t.Fatal("rebuild changed formal approval or node history")
	}
	// The real conversation entry must carry the same frozen input binding,
	// even when its sandbox and preparation stamp have both disappeared.
	daemon.closeRunSandboxes(t.Context(), result.ID)
	if err = os.RemoveAll(workspace); err != nil {
		t.Fatal(err)
	}
	if err = runtime.RestoreWorkspaceCheckpoint(workspace, archive); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(workspace, "review.md")); err != nil {
		t.Fatal(err)
	}
	request, err := eng.TrustedWorkspaceRequest(result.ID, domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationConversationCLI})
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("d", 64)
	request.Conversation = conversationRequest(t, runtime.ConversationProcessRequest{Operation: "start", SessionKey: key, Command: &runtime.ConversationCommand{Provider: "codebuddy", Argv: []string{cli}}})
	response := daemon.conversationProcess(t.Context(), request)
	var process runtime.ConversationProcessResult
	if err = json.Unmarshal(response.Payload, &process); err != nil || response.Status != 200 {
		t.Fatalf("conversation cold replay: %+v %v", response, err)
	}
	processID := process.ID
	waitFor(t, 10*time.Second, "isolated conversation completion", func() bool {
		request.Conversation = conversationRequest(t, runtime.ConversationProcessRequest{Operation: "poll", SessionKey: key, ID: processID})
		response = daemon.conversationProcess(t.Context(), request)
		if err = json.Unmarshal(response.Payload, &process); err != nil || response.Status != 200 {
			t.Fatalf("poll isolated conversation: %+v %v", response, err)
		}
		return process.Done
	})
	if process.Error != "" {
		t.Fatal("isolated conversation failed:", process.Error)
	}
	if data, err := os.ReadFile(filepath.Join(workspace, "review.md")); err != nil || string(data) != "verified frozen binary" {
		t.Fatalf("conversation replayed file %q: %v", data, err)
	}
	result, _ = store.RunProgress(result.ID)
	after, _ = json.Marshal(result.Nodes)
	if string(before) != string(after) {
		t.Fatal("conversation replay changed approval")
	}
	// A valid metadata reference with corrupted stored bytes must fail the
	// same streaming checksum verification, without revoking the approval.
	inputID := result.ExecutionContext.WorkflowInputs[0].Files[0].TargetID
	blob, err := store.SaveArtifactBlob(t.Context(), result.ID, "corrupt-fixture", strings.NewReader("wrong bytes"))
	if err != nil {
		t.Fatal(err)
	}
	if err = store.DB.Table("run_artifacts").Where("run_id = ? AND id = ?", result.ID, inputID).Update("blob_id", blob.ID).Error; err != nil {
		t.Fatal(err)
	}
	daemon.closeRunSandboxes(t.Context(), result.ID)
	if err = os.RemoveAll(workspace); err != nil {
		t.Fatal(err)
	}
	if err = runtime.RestoreWorkspaceCheckpoint(workspace, archive); err != nil {
		t.Fatal(err)
	}
	if _, err = eng.EnsureWorkspaceReady(t.Context(), result.ID); err == nil {
		t.Fatal("corrupt original was replayed")
	}
	result, _ = store.RunProgress(result.ID)
	after, _ = json.Marshal(result.Nodes)
	if string(before) != string(after) {
		t.Fatal("failed rebuild changed approval")
	}
	if len(result.ExecutionContext.WorkflowInputs) != 1 || result.ExecutionContext.WorkflowInputs[0].RunID != producer.ID {
		t.Fatal("source identity lost")
	}
	if result.ExecutionContext.ExecutionRunnerID != machine.ID {
		t.Fatal("consumer did not bind actual runner")
	}
	for _, id := range []string{result.ID} {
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
