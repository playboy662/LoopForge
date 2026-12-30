package engine

import (
	"bytes"
	"testing"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

func TestConfiguredInputRevisionSurvivesWorkspaceCleanup(t *testing.T) {
	e, source, w, ec := configuredInputFixture(t)
	if err := e.FreezeWorkflowInputs(t.Context(), w, &ec); err != nil {
		t.Fatal(err)
	}
	confirmed := ec.InputRevision
	previous := ec.WorkflowInputs[0].Revision
	source.WorkspaceCleanedAt = time.Now()
	if err := e.repo.PutRun(source); err != nil {
		t.Fatal(err)
	}
	if err := e.FreezeWorkflowInputs(t.Context(), w, &ec); err != nil {
		t.Fatal("storage-only cleanup invalidated unchanged originals", err)
	}
	if ec.InputRevision != confirmed || ec.WorkflowInputs[0].Revision <= previous {
		t.Fatal("did not keep confirmation and refresh the final transaction revision")
	}
}

func TestConfiguredInputRevisionKeepsAutomaticSelection(t *testing.T) {
	e, source, w, ec := configuredInputFixture(t)
	if err := e.FreezeWorkflowInputs(t.Context(), w, &ec); err != nil {
		t.Fatal(err)
	}
	version := ec.InputRevision
	other, _ := e.repo.RunState(source.ID)
	other.ID = "new-successful-source"
	other.Artifacts = []domain.Artifact{newArtifact(other.ID, "make-binary", 1, "opaque", "results/data.bin", "application/octet-stream", bytes.Repeat([]byte{0, 255, 42}, 50000))}
	if err := e.repo.PutRun(other); err != nil {
		t.Fatal(err)
	}
	if err := e.FreezeWorkflowInputs(t.Context(), w, &ec); err != nil || ec.InputRevision != version || ec.WorkflowInputs[0].RunID != source.ID {
		t.Fatal("automatic recovery did not keep original source", err)
	}
	for _, field := range []string{"project", "issue", "responsible", "definition", "attempt", "sha", "receipt"} {
		t.Run(field, func(t *testing.T) {
			copy, workflow := ec, w
			switch field {
			case "project":
				copy.ProjectID = "other"
			case "issue":
				copy.IssueID = "other"
			case "responsible":
				copy.ResponsibleUserID++
			case "definition":
				workflow.Revision++
			default:
				copy.WorkflowInputs = append([]domain.WorkflowInputBinding(nil), ec.WorkflowInputs...)
				copy.WorkflowInputs[0].Files = append([]domain.WorkflowInputFile(nil), ec.WorkflowInputs[0].Files...)
				switch field {
				case "attempt":
					copy.WorkflowInputs[0].Files[0].Attempt++
				case "sha":
					copy.WorkflowInputs[0].Files[0].SHA256 = "changed"
				case "receipt":
					copy.WorkflowInputs[0].ReviewDigest = "changed"
				}
			}
			if err := e.FreezeWorkflowInputs(t.Context(), workflow, &copy); err == nil {
				t.Fatal("accepted changed frozen selection", field)
			}
		})
	}
}

func TestConfiguredInputRevisionRejectsChangeInsideFinalTransaction(t *testing.T) {
	e, source, w, ec := configuredInputFixture(t)
	if err := e.FreezeWorkflowInputs(t.Context(), w, &ec); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "changed-during-insert", WorkflowID: w.ID, WorkflowSnapshot: w, Status: "running", ExecutionContext: ec}
	seedWorkflowInputs(&run)
	const callback = "change-input-during-insert"
	if err := e.repo.DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "runs" {
			tx.Exec("UPDATE runs SET revision = revision + 1 WHERE id = ?", source.ID)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.repo.DB.Callback().Create().Remove(callback) })
	if err := e.repo.PutRun(run); err == nil {
		t.Fatal("accepted source change inside final write")
	}
	if e.repo.RunExists(run.ID) {
		t.Fatal("partial run survived rejected transaction")
	}
	for _, table := range []string{"run_artifacts", "run_artifact_blobs", "run_artifact_blob_chunks"} {
		var count int64
		if err := e.repo.DB.Table(table).Where("run_id = ?", run.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("partial archive survived", table, count, err)
		}
	}
	unchanged, _ := e.repo.RunProgress(source.ID)
	if unchanged.Revision != source.Revision {
		t.Fatal("rejected transaction changed original source")
	}
}
