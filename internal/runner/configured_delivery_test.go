package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
)

// Exercise the configured delivery contract over the actual HTTP daemon. The
// archive is larger than inline transfer, and neither the names nor the format
// belongs to the bundled application workflow.
func TestConfiguredArchiveDeliveryThroughNetworkRunner(t *testing.T) {
	t.Setenv("GIN_MODE", "release")
	server, store, eng := newDaemonTestServer(t)
	root := t.TempDir()
	d, err := New(Config{ExtraBinaries: artifactTestBinaries(root), ServerURL: server.URL, BootstrapToken: "boot-secret", StatePath: filepath.Join(root, "state.json"), DefaultWorkspaceRoot: filepath.Join(root, "workspaces"), HeartbeatInterval: time.Second, LongPollTimeout: time.Second, DisableAutoUpdate: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, 10*time.Second, "delivery runner", func() bool {
		r := store.Runners()
		return len(r) == 1 && r[0].Status == domain.RunnerStatusOnline && r[0].SupportsArtifactTransfer()
	})
	machine := store.Runners()[0]
	machine.OwnerUserID = 1
	for _, err := range []error{store.PutRunner(machine), store.SetDefaultRunner(1, machine.ID, time.Now()), store.SetRunnerSharedProjects(machine.ID, 1, []string{"platform"}), store.SetProjectRunnerPreference(1, "platform", machine.ID, ""), store.PutSandbox(domain.SandboxProfile{ID: "archive-native", ProjectID: "platform", Name: "Archive validation", Driver: domain.SandboxDriverNative}), store.PutIssue(domain.Issue{ID: "archive-issue", ProjectID: "platform", Title: "测量档案交付", AssigneeUserID: 1})} {
		if err != nil {
			t.Fatal(err)
		}
	}
	ec := domain.TelemetryContext{ProjectID: "platform", IssueID: "archive-issue", ResponsibleUserID: 1, ExecutionMode: domain.ExecutionModeRunner, ExecutionRunnerID: machine.ID}
	start := func(w domain.WorkflowDefinition) domain.Run {
		t.Helper()
		w.ProjectID, w.SandboxProfileID, w.RepositoryPolicy, w.RequiresIssue = "platform", "archive-native", "none", true
		if err := store.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
		if _, err := store.PublishWorkflow(w.ID); err != nil {
			t.Fatal(err)
		}
		r, err := eng.StartWithExecutionContext(w.ID, "真实网络交付", domain.RepositoryContext{}, ec)
		if err != nil {
			for _, source := range store.Runs() {
				t.Logf("source %s workflow=%s status=%s revision=%d inputs=%+v", source.ID, source.WorkflowID, source.Status, source.Revision, source.ExecutionContext.WorkflowInputs)
			}
			t.Fatal(err)
		}
		return r
	}
	await := func(r domain.Run, gate string) domain.Run {
		t.Helper()
		waitFor(t, 30*time.Second, "configured delivery stage", func() bool {
			r, _ = store.RunProgress(r.ID)
			return domain.TerminalRunStatus(r.Status) || gate != "" && r.Nodes[gate].Status == "waiting_approval"
		})
		if gate == "" && r.Status != "succeeded" || gate != "" && r.Nodes[gate].Status != "waiting_approval" {
			t.Fatalf("run %s state=%s nodes=%+v", r.ID, r.Status, r.Nodes)
		}
		return r
	}
	approve := func(r domain.Run, gate, producer string) domain.Run {
		t.Helper()
		batch := r.Nodes[producer].ReviewBatch
		expect := engine.NodeExpectation{NodeID: gate, Status: "waiting_approval", Attempt: r.Nodes[gate].Attempt, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}}
		if err := eng.ApproveBy(99, r.ID, gate, "", expect); err == nil {
			t.Fatal("unbound reviewer approved delivery")
		}
		if err := eng.ApproveBy(1, r.ID, gate, "", expect); err != nil {
			t.Fatal(err)
		}
		return await(r, "")
	}
	produced := await(start(domain.WorkflowDefinition{ID: "sensor-package", Name: "传感器封装", Nodes: []domain.WorkflowNode{{ID: "encode", Type: "script", RequireExecution: true, ScriptLanguage: "python", Script: `import io,tarfile,hashlib
with tarfile.open('samples.tar.gz','w:gz') as archive:
    for name,body,mode in [('samples.dat',hashlib.shake_256(b'sensor-test').digest(1300000),0o640),('inspect.sh',b'#!/bin/sh\necho inspected\n',0o751)]:
        row=tarfile.TarInfo(name);row.size=len(body);row.mode=mode;archive.addfile(row,io.BytesIO(body))
`, ArtifactOutputs: []domain.ArtifactContract{{Name: "samples", Path: "samples.tar.gz", MediaType: "application/gzip", Required: true}}}}}), "")
	sourceInput := domain.WorkflowInput{Name: "source", WorkflowID: produced.WorkflowID, Artifacts: []domain.WorkflowInputArtifact{{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "encode", Name: "samples"}, As: "archive"}}}
	qa := await(start(domain.WorkflowDefinition{ID: "sensor-inspection", Name: "传感器校验", Inputs: []domain.WorkflowInput{sourceInput}, Nodes: []domain.WorkflowNode{
		{ID: "inspect", Type: "script", RequireExecution: true, ScriptLanguage: "python", Script: `import os,json,pathlib,tarfile,hashlib
item=json.loads(os.environ['AGENTFLOW_INPUTS_JSON'])['source'][0]
p=pathlib.Path(item['path']);body=p.read_bytes()
assert len(body)==item['size'] and hashlib.sha256(body).hexdigest()==item['sha256']
with tarfile.open(p,'r:gz') as archive:
    assert archive.extractfile('samples.dat').read()==hashlib.shake_256(b'sensor-test').digest(1300000)
    assert archive.getmember('inspect.sh').mode==0o751
pathlib.Path('verdict.md').write_text('测量档案字节及权限已核实')
pathlib.Path('receipt.json').write_text(json.dumps({'source':item['sourceRunId'],'sha256':item['sha256']}))
`, ArtifactOutputs: []domain.ArtifactContract{{Name: "verdict", Path: "verdict.md", MediaType: "text/markdown", Required: true}, {Name: "receipt", Path: "receipt.json", MediaType: "application/json", Required: true}}},
		{ID: "assess", Type: "approval", RequireApprovers: true, Approvers: &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}, ReviewSource: "inspect", ReviewDocuments: []domain.WorkflowArtifactRef{{NodeID: "inspect", Name: "verdict"}}, ReviewEvidence: []domain.WorkflowArtifactRef{{NodeID: "inspect", Name: "receipt"}}},
	}, Edges: []domain.WorkflowEdge{{Source: "inspect", Target: "assess"}}}), "assess")
	if files := engine.ConfiguredReviewFiles(qa, "assess"); len(files) != 1 || files[0].Name != "verdict" {
		t.Fatal("private machine receipt exposed to public review", files)
	}
	qa = approve(qa, "assess", "inspect")
	delivered := await(start(domain.WorkflowDefinition{ID: "sensor-distribution", Name: "测量档案发放", Inputs: []domain.WorkflowInput{sourceInput, {Name: "inspection", WorkflowID: qa.WorkflowID, ApprovalNodeID: "assess", MatchInputs: []string{"source"}, Artifacts: []domain.WorkflowInputArtifact{{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "inspect", Name: "receipt"}, As: "receipt"}}}}, Nodes: []domain.WorkflowNode{{ID: "distribute", Type: "script", RequireExecution: true, ScriptLanguage: "python", Script: `import os,json,pathlib,hashlib,shutil
inputs=json.loads(os.environ['AGENTFLOW_INPUTS_JSON'])
source=inputs['source'][0]; receipt=inputs['inspection'][0]
body=pathlib.Path(source['path']).read_bytes()
proof=json.loads(pathlib.Path(receipt['path']).read_bytes())
assert proof=={'source':source['sourceRunId'],'sha256':hashlib.sha256(body).hexdigest()}
shutil.copyfile(source['path'],'accepted.tar.gz')
`, ArtifactOutputs: []domain.ArtifactContract{{Name: "accepted", Path: "accepted.tar.gz", MediaType: "application/gzip", Required: true}}}}}), "")
	if len(delivered.ExecutionContext.WorkflowInputs) != 2 || delivered.ExecutionContext.WorkflowInputs[1].RunID != qa.ID {
		t.Fatal("delivery did not freeze the approved matching QA")
	}
	read := func(r domain.Run, name string) []byte {
		t.Helper()
		for _, a := range r.Artifacts {
			if a.Name != name {
				continue
			}
			_, reader, err := store.OpenArtifactContent(t.Context(), r.ID, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(reader)
			reader.Close()
			hash := sha256.Sum256(body)
			if err != nil || a.Size != int64(len(body)) || a.SHA256 != hex.EncodeToString(hash[:]) {
				t.Fatal("stored download failed integrity", err)
			}
			return body
		}
		t.Fatal("missing stored download", name)
		return nil
	}
	if !bytes.Equal(read(produced, "samples"), read(delivered, "accepted")) {
		t.Fatal("delivery changed the source archive")
	}
	for _, r := range []domain.Run{produced, qa, delivered} {
		found := false
		for _, task := range store.RunnerTasks() {
			if task.RunID == r.ID && task.Status == domain.RunnerTaskSuccess {
				found = true
			}
		}
		if !found || r.ExecutionContext.ExecutionRunnerID != machine.ID {
			t.Fatal("stage did not execute through the selected real runner", r.ID)
		}
	}
}
