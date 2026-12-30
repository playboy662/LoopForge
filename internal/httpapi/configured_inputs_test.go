package httpapi

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestConfiguredInputsPublishedReviewAndExecutionHTTP(t *testing.T) {
	f := cvBNewPrivateHTTPFixture(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = f.e.Drain(ctx)
	})
	sandbox := privateHTTPNativeSandbox(t, f.s, "platform")
	source := domain.WorkflowDefinition{ID: "source-documents", Name: "自定义原件来源", ProjectID: "platform", RepositoryPolicy: "optional", SandboxProfileID: sandbox, RequiresIssue: true, Nodes: []domain.WorkflowNode{
		{ID: "draw-originals", Type: "script", ScriptLanguage: "python", Script: "from pathlib import Path\nPath('raw.bin').write_bytes(bytes([0,255,12,42]))\nPath('note.txt').write_text('reviewed original')", ArtifactOutputs: []domain.ArtifactContract{{Name: "raw", Path: "raw.bin", MediaType: "application/octet-stream", Required: true}, {Name: "note", Path: "note.txt", MediaType: "text/plain", Required: true}}},
		{ID: "check-originals", Type: "script", ScriptLanguage: "shell", Script: "test -s note.txt"},
		{ID: "authorize-note", Type: "approval", RequireApprovers: true, Approvers: &domain.NodeApprovers{UserIDs: []int64{f.user.ID}}, ReviewSource: "check-originals", ReviewDocuments: []domain.WorkflowArtifactRef{{NodeID: "draw-originals", Name: "note"}}},
	}, Edges: []domain.WorkflowEdge{{Source: "draw-originals", Target: "check-originals"}, {Source: "check-originals", Target: "authorize-note"}}}
	requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "PUT", "/api/workflows", source, 200)
	requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/workflows/"+source.ID+"/publish", nil, 200)
	issue := domain.Issue{ID: "input-http-issue", ProjectID: "platform", Title: "自定义两阶段需求", Description: "保留需求原文", WorkflowID: source.ID, AssigneeUserID: f.user.ID, Status: "todo"}
	if err := f.s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch", nil, 201)
	waitRun := func(workflow, status string) domain.Run {
		t.Helper()
		var run domain.Run
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			summaries, err := f.s.RunSummaries()
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range summaries {
				if r.WorkflowID == workflow {
					run, _ = f.s.RunProgress(r.ID)
				}
			}
			if run.Status == status {
				return run
			}
			if run.Status == "failed" {
				t.Fatalf("failed nodes: %+v", run.Nodes)
			}
		}
		t.Fatalf("workflow %s did not reach %s: %+v", workflow, status, run.Nodes)
		return run
	}
	var producer domain.Run
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		for _, r := range f.s.Runs() {
			if r.WorkflowID == source.ID {
				producer, _ = f.s.RunProgress(r.ID)
			}
		}
		if producer.ID != "" && producer.Nodes["authorize-note"].Status == "waiting_approval" {
			break
		}
	}
	if producer.ID == "" || producer.Nodes["authorize-note"].Status != "waiting_approval" {
		t.Fatal("source did not request review", producer.Nodes)
	}
	batch := producer.Nodes["check-originals"].ReviewBatch
	requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/runs/"+producer.ID+"/approve", domain.HumanDecision{NodeID: "authorize-note", Expected: &domain.NodeDecisionExpectation{Status: "waiting_approval", Attempt: 1}, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}}, 200)
	producer = waitRun(source.ID, "succeeded")
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		stored, _ := f.s.Issue(issue.ID)
		if stored.DeliveryLocked() {
			break
		}
	}
	// Reopen through the normal issue update; a completed work item cannot
	// dispatch another stage until its owner explicitly reopens it.
	requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/reopen", nil, 200)
	consumer := domain.WorkflowDefinition{ID: "consume-reviewed-input", Name: "任意消费流程", ProjectID: "platform", RepositoryPolicy: "optional", SandboxProfileID: sandbox, RequiresIssue: true,
		Inputs: []domain.WorkflowInput{{Name: "approved", WorkflowID: source.ID, ApprovalNodeID: "authorize-note", Artifacts: []domain.WorkflowInputArtifact{{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "draw-originals", Name: "note"}, As: "document"}}}, {Name: "package", WorkflowID: source.ID, Artifacts: []domain.WorkflowInputArtifact{{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "draw-originals", Name: "raw"}, As: "binary"}}}},
		Nodes: []domain.WorkflowNode{{ID: "check-imported", Type: "script", ScriptLanguage: "python", Script: `import os,json,hashlib
from pathlib import Path
inputs=json.loads(os.environ['AGENTFLOW_INPUTS_JSON'])
for key,expected in [('approved',b'reviewed original'),('package',bytes([0,255,12,42]))]:
    item=inputs[key][0]
    data=Path(item['path']).read_bytes()
    assert data==expected and hashlib.sha256(data).hexdigest()==item['sha256']
assert all(item['sourceRevision'] > 0 and item['sourceAttempt'] == 1 for group in inputs.values() for item in group)
Path('result.txt').write_text('selected originals verified')`, ArtifactOutputs: []domain.ArtifactContract{{Name: "result", Path: "result.txt", MediaType: "text/plain", Required: true}}}}}
	requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "PUT", "/api/workflows", consumer, 200)
	requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/workflows/"+consumer.ID+"/publish", nil, 200)
	other := domain.Run{ID: "other-successful-source", WorkflowID: source.ID, WorkflowSnapshot: source, Status: "succeeded", ExecutionContext: producer.ExecutionContext}
	if err := f.s.PutRun(other); err != nil {
		t.Fatal(err)
	}
	check := requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch-preflight", map[string]any{"workflowId": consumer.ID}, 200)
	if check["blocker"] == nil || check["blocker"] == "" {
		t.Fatal("ambiguous source did not block preflight")
	}
	selected := map[string]string{"approved": producer.ID, "package": producer.ID}
	check = requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch-preflight", map[string]any{"workflowId": consumer.ID, "inputRunIds": selected}, 200)
	requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch", map[string]any{"workflowId": consumer.ID, "inputRunIds": selected, "inputRevision": check["inputRevision"]}, 201)
	result := waitRun(consumer.ID, "succeeded")
	if len(result.ExecutionContext.WorkflowInputs) != 2 || result.ExecutionContext.WorkflowInputs[0].ReviewDigest != batch.Digest {
		t.Fatal("lost frozen selection")
	}
	if err := f.s.DeleteRun(producer.ID); err != nil {
		t.Fatal(err)
	}
	for _, binding := range result.ExecutionContext.WorkflowInputs {
		for _, file := range binding.Files {
			metadata, body, err := f.s.OpenArtifactContent(t.Context(), result.ID, file.TargetID)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(body)
			body.Close()
			if err != nil || metadata.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
				t.Fatal("independent archive lost after source removal", err)
			}
		}
	}
	if err := f.s.PutProject(domain.Project{ID: "other-input-project", Name: "另一输入项目", OwnerID: f.user.ID}); err != nil {
		t.Fatal(err)
	}
	copy := requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "POST", "/api/workflows/"+consumer.ID+"/clone", map[string]string{"id": "copied-inputs", "name": "输入副本", "projectId": "other-input-project"}, 201)
	if !copy.Disabled || len(copy.Inputs) != 2 || copy.Inputs[0].WorkflowID == source.ID || copy.Inputs[0].WorkflowID != copy.Inputs[1].WorkflowID {
		t.Fatal("copy did not remap shared source once", copy.Inputs)
	}
	dependency, ok := f.s.Workflow(copy.Inputs[0].WorkflowID)
	if !ok || dependency.ProjectID != copy.ProjectID || !dependency.Disabled || !dependency.Nodes[2].Approvers.Empty() {
		t.Fatal("copied source permissions not reset")
	}
}

func TestConfiguredInputDispatchEnforcesSourceAccess(t *testing.T) {
	f := newApproverFixture(t)
	issue := domain.Issue{ID: "input-access", ProjectID: "approver-project", Title: "input access", AssigneeUserID: f.owner.ID}
	if err := f.store.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	run := f.waitingRun(t, "input-cross-issue")
	run.ExecutionContext.IssueID = "different-issue"
	if err := f.store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"dispatch-preflight", "dispatch"} {
		requestJSONAuthed[map[string]any](t, f.api, f.owner, "POST", "/api/issues/"+issue.ID+"/"+route, map[string]any{"inputRunIds": map[string]string{"document": run.ID}}, 403)
	}
	req := dispatchRequest{InputRunIDs: map[string]string{"document": "source"}}
	stored := dispatchInput(req, "consumer")
	if stored == nil || stored.InputRunIDs["document"] != "source" {
		t.Fatal("retry lost explicit source selection")
	}
}
