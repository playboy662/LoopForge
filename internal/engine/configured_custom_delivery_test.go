package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"testing"
	"time"

	"agentflow/internal/domain"
	lfRuntime "agentflow/internal/runtime"
)

// This sample uses no built-in provenance, stage ID, Java, dist folder, Linux
// process probe or HTTP service. Its released workflow alone chooses the files,
// the acceptance script, the reviewer and the final download.
func TestConfiguredCustomArchiveDelivery(t *testing.T) {
	s, err := openPrivateExecutionTestStore()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	e := New(s, lfRuntime.NewManagerWithLimit(t.TempDir(), 1))
	e.ConfigureExecution("custom-delivery", "isolated", time.Minute, true)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = e.Drain(ctx)
		for _, r := range s.Runs() {
			if err := e.sandboxes.DestroyRun(r.ID); err != nil {
				t.Error(err)
			}
		}
	})
	ec := domain.TelemetryContext{ProjectID: "platform", IssueID: "measurement-issue", ResponsibleUserID: 1}
	if err := s.PutIssue(domain.Issue{ID: ec.IssueID, ProjectID: ec.ProjectID, Title: "测量数据归档"}); err != nil {
		t.Fatal(err)
	}
	producer := domain.WorkflowDefinition{ID: "measurement-producer", Name: "测量数据打包", ProjectID: ec.ProjectID, RepositoryPolicy: "none", RequiresIssue: true, SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{{
		ID: "pack-measurements", Name: "生成测量档案", Type: "script", ScriptLanguage: "python",
		Script: `import io,tarfile,pathlib
p=pathlib.Path('measurements');p.mkdir()
with tarfile.open(p/'samples.tar.gz','w:gz') as archive:
    for name,body,mode in [('samples.dat',bytes([0,255,42])*50000,0o640),('inspect.sh',b'#!/bin/sh\necho inspected\n',0o751)]:
        row=tarfile.TarInfo(name);row.size=len(body);row.mode=mode;archive.addfile(row,io.BytesIO(body))
`, ArtifactOutputs: []domain.ArtifactContract{{Name: "samples", Path: "measurements/samples.tar.gz", MediaType: "application/gzip", Required: true}},
	}}}
	produced := waitConfiguredBundle(t, e, startConfiguredBundle(t, e, producer, ec), "")
	consumer := domain.WorkflowDefinition{ID: "measurement-inspection", Name: "测量档案验收", ProjectID: ec.ProjectID, RepositoryPolicy: "none", RequiresIssue: true, SandboxProfileID: "test-native",
		Inputs: []domain.WorkflowInput{{Name: "measurements", WorkflowID: producer.ID, Artifacts: []domain.WorkflowInputArtifact{{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "pack-measurements", Name: "samples"}, As: "archive"}}}},
		Nodes: []domain.WorkflowNode{
			{ID: "inspect-measurements", Name: "核对测量字节", Type: "script", RequireExecution: true, ScriptLanguage: "python", Script: `import os,json,pathlib,hashlib,tarfile
f=json.loads(os.environ['AGENTFLOW_INPUTS_JSON'])['measurements'][0]
p=pathlib.Path(f['path']);body=p.read_bytes()
assert len(body)==f['size'] and hashlib.sha256(body).hexdigest()==f['sha256']
with tarfile.open(p,'r:gz') as archive:
    assert archive.getnames()==['samples.dat','inspect.sh']
    assert archive.extractfile('samples.dat').read()==bytes([0,255,42])*50000
    assert archive.getmember('inspect.sh').mode==0o751
r=pathlib.Path('inspection');r.mkdir()
(r/'verdict.md').write_text('# 测量数据验收\n已核对150000字节和执行权限。\n')
(r/'receipt.json').write_text(json.dumps({'source':f['sourceRunId'],'sha256':f['sha256'],'size':f['size']}))
`, ArtifactOutputs: []domain.ArtifactContract{{Name: "verdict", Path: "inspection/verdict.md", MediaType: "text/markdown", Required: true}, {Name: "receipt", Path: "inspection/receipt.json", MediaType: "application/json", Required: true}}},
			{ID: "approve-measurements", Name: "责任人验收", Type: "approval", ReviewSource: "inspect-measurements", ReviewDocuments: []domain.WorkflowArtifactRef{{NodeID: "inspect-measurements", Name: "verdict"}}, ReviewEvidence: []domain.WorkflowArtifactRef{{NodeID: "inspect-measurements", Name: "receipt"}}, RequireApprovers: true, Approvers: &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}},
			{ID: "download-measurements", Name: "交付测量档案", Type: "script", ScriptLanguage: "python", Script: `import os,json,pathlib,hashlib,shutil
f=json.loads(os.environ['AGENTFLOW_INPUTS_JSON'])['measurements'][0]
p=pathlib.Path(f['path']);assert hashlib.sha256(p.read_bytes()).hexdigest()==f['sha256']
r=pathlib.Path('accepted');r.mkdir();shutil.copyfile(p,r/'measurements.tar.gz')
`, ArtifactOutputs: []domain.ArtifactContract{{Name: "accepted-archive", Path: "accepted/measurements.tar.gz", MediaType: "application/gzip", Required: true}}},
		}, Edges: []domain.WorkflowEdge{{Source: "inspect-measurements", Target: "approve-measurements", When: "success"}, {Source: "approve-measurements", Target: "download-measurements", When: "success"}},
	}
	run := waitConfiguredBundle(t, e, startConfiguredBundle(t, e, consumer, ec), "approve-measurements")
	if len(run.ExecutionContext.WorkflowInputs) != 1 || run.ExecutionContext.WorkflowInputs[0].RunID != produced.ID {
		t.Fatal("custom input was not frozen")
	}
	files := ConfiguredReviewFiles(run, "approve-measurements")
	if len(files) != 1 || files[0].Name != "verdict" {
		t.Fatal("private receipt became a public review file")
	}
	batch := run.Nodes["inspect-measurements"].ReviewBatch
	expected := NodeExpectation{NodeID: "approve-measurements", Status: "waiting_approval", Attempt: 1, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}}
	if err := e.ApproveBy(99, run.ID, expected.NodeID, "", expected); err == nil {
		t.Fatal("unauthorized reviewer accepted")
	}
	if err := e.ApproveBy(1, run.ID, expected.NodeID, "", expected); err != nil {
		t.Fatal(err)
	}
	run = waitConfiguredBundle(t, e, run, "")
	for _, a := range run.Artifacts {
		if a.Name != "accepted-archive" {
			continue
		}
		_, stream, err := s.OpenArtifactContent(t.Context(), run.ID, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(stream)
		stream.Close()
		if err != nil || int64(len(body)) != a.Size || sha256Hex(body) != a.SHA256 {
			t.Fatal("download digest mismatch", err)
		}
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer gz.Close()
		tarReader := tar.NewReader(gz)
		first, err := tarReader.Next()
		if err != nil || first.Name != "samples.dat" || first.Size != 150000 {
			t.Fatal("download does not restore the selected archive", err)
		}
		got, err := io.ReadAll(tarReader)
		if err != nil || !bytes.Equal(got, bytes.Repeat([]byte{0, 255, 42}, 50000)) {
			t.Fatal("download changed binary bytes", err)
		}
		second, err := tarReader.Next()
		if err != nil || second.Name != "inspect.sh" || second.Mode != 0751 {
			t.Fatal("download changed executable mode", err)
		}
		return
	}
	t.Fatal("final archive was not persisted")
}
