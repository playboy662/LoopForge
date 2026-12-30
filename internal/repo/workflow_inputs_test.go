package repo

import (
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestConfiguredInputObjectReferencesCommitAndRollback(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	digest := strings.Repeat("a", 64)
	object := fileObjectRow{ID: "immutable-input-object", Size: 4, Digest: digest, Refs: 1}
	if err = s.DB.Create(&object).Error; err != nil {
		t.Fatal(err)
	}
	blob := runArtifactBlobRow{RunID: "object-source", ID: "source-blob", ObjectID: object.ID, Size: 4, Digest: digest}
	if err = s.DB.Create(&blob).Error; err != nil {
		t.Fatal(err)
	}
	ctx := domain.TelemetryContext{ProjectID: "platform", IssueID: "same-issue", ResponsibleUserID: 1}
	file := domain.Artifact{ID: "source-file", RunID: blob.RunID, NodeID: "writer", Attempt: 1, Name: "binary", Path: "original.bin", MediaType: "application/octet-stream", SHA256: digest, Size: 4, BlobID: blob.ID}
	source := domain.Run{ID: blob.RunID, WorkflowID: "producer", Status: "succeeded", ExecutionContext: ctx, Artifacts: []domain.Artifact{file}}
	if err = s.PutRun(source); err != nil {
		t.Fatal(err)
	}
	source, _ = s.RunProgress(source.ID)
	input := domain.WorkflowInputFile{SourceID: file.ID, TargetID: "copied-file", NodeID: file.NodeID, Name: file.Name, As: "package", Path: file.Path, MediaType: file.MediaType, SHA256: digest, Attempt: 1, Size: 4}
	ctx.WorkflowInputs = []domain.WorkflowInputBinding{{Name: "source", RunID: source.ID, WorkflowID: source.WorkflowID, Revision: source.Revision, Files: []domain.WorkflowInputFile{input}}}
	target := file
	target.ID, target.RunID, target.NodeID, target.Name, target.BlobID = input.TargetID, "object-consumer", domain.WorkflowInputNode("source"), input.As, ""
	consumer := domain.Run{ID: target.RunID, Status: "succeeded", ExecutionContext: ctx, Artifacts: []domain.Artifact{target}}
	// A second invalid file must roll back the first object's reference increment.
	bad := target
	bad.ID, bad.Name = "bad-file", "absent"
	badInput := input
	badInput.TargetID, badInput.SourceID, badInput.As = bad.ID, "missing-source", bad.Name
	consumer.ExecutionContext.WorkflowInputs[0].Files = append(consumer.ExecutionContext.WorkflowInputs[0].Files, badInput)
	consumer.Artifacts = append(consumer.Artifacts, bad)
	if err = s.PutRun(consumer); err == nil {
		t.Fatal("partial object copy committed")
	}
	var got fileObjectRow
	if err = s.DB.First(&got, "id = ?", object.ID).Error; err != nil || got.Refs != 1 || s.RunExists(consumer.ID) {
		t.Fatal("rollback leaked object reference", got.Refs, err)
	}
	consumer.ExecutionContext.WorkflowInputs[0].Files = []domain.WorkflowInputFile{input}
	consumer.Artifacts = []domain.Artifact{target}
	if err = s.PutRun(consumer); err != nil {
		t.Fatal(err)
	}
	var copied runArtifactBlobRow
	if err = s.DB.First(&copied, "run_id = ? AND id = ?", consumer.ID, target.ID).Error; err != nil || copied.ObjectID != object.ID {
		t.Fatal("object manifest not copied", copied, err)
	}
	if err = s.DeleteRun(source.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.First(&got, "id = ?", object.ID).Error; err != nil || got.Refs != 1 {
		t.Fatal("source deletion released consumer bytes", got.Refs, err)
	}
}
