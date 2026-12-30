package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

func TestConfiguredInputRevisionRejectsSameRunReapprovalHTTP(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		for _, recoverFailure := range []bool{false, true} {
			for _, changeSource := range []bool{false, true} {
				if !recoverFailure && !changeSource {
					continue
				}
				name := map[bool]string{false: "auto", true: "explicit"}[explicit] + "/" + map[bool]string{false: "first", true: "recovery"}[recoverFailure]
				if !changeSource {
					name += "/unchanged"
				}
				t.Run(name, func(t *testing.T) {
					f := cvBNewPrivateHTTPFixture(t)
					t.Cleanup(func() {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						_ = f.e.Drain(ctx)
					})
					sandbox := privateHTTPNativeSandbox(t, f.s, "platform")
					source := domain.WorkflowDefinition{ID: "versioned-source", Name: "可重做来源", ProjectID: "platform", RepositoryPolicy: "optional", RequiresIssue: true, SandboxProfileID: sandbox, Nodes: []domain.WorkflowNode{
						{ID: "produce", Type: "script", ScriptLanguage: "python", Script: "import uuid,pathlib\npathlib.Path('original.txt').write_text(uuid.uuid4().hex)", ArtifactOutputs: []domain.ArtifactContract{{Name: "original", Path: "original.txt", MediaType: "text/plain", Required: true}}},
						{ID: "inspect", Type: "script", Script: "test -s original.txt"},
						{ID: "approve", Type: "approval", RequireApprovers: true, Approvers: &domain.NodeApprovers{UserIDs: []int64{f.user.ID}}, ReviewSource: "inspect", ReviewDocuments: []domain.WorkflowArtifactRef{{NodeID: "produce", Name: "original"}}},
					}, Edges: []domain.WorkflowEdge{{Source: "produce", Target: "inspect"}, {Source: "inspect", Target: "approve"}}}
					consumer := domain.WorkflowDefinition{ID: "versioned-consumer", Name: "冻结消费", ProjectID: "platform", RepositoryPolicy: "optional", RequiresIssue: true, SandboxProfileID: sandbox,
						Inputs: []domain.WorkflowInput{{Name: "approved", WorkflowID: source.ID, ApprovalNodeID: "approve", Artifacts: []domain.WorkflowInputArtifact{{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "produce", Name: "original"}, As: "document"}}}},
						Nodes:  []domain.WorkflowNode{{ID: "read", Type: "script", ScriptLanguage: "python", Script: "import os,json,pathlib\na=json.loads(os.environ['AGENTFLOW_INPUTS_JSON'])['approved'][0]\npathlib.Path('result.txt').write_bytes(pathlib.Path(a['path']).read_bytes())", ArtifactOutputs: []domain.ArtifactContract{{Name: "result", Path: "result.txt", MediaType: "text/plain", Required: true}}}}}
					for _, w := range []domain.WorkflowDefinition{source, consumer} {
						requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "PUT", "/api/workflows", w, 200)
						requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/workflows/"+w.ID+"/publish", nil, 200)
					}
					issue := domain.Issue{ID: "frozen-issue", ProjectID: "platform", Title: "冻结版本", WorkflowID: source.ID, AssigneeUserID: f.user.ID, Status: "todo"}
					if err := f.s.PutIssue(issue); err != nil {
						t.Fatal(err)
					}
					task := requestJSONAuthed[domain.Task](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch", nil, 201)
					wait := func(id string, review bool) domain.Run {
						t.Helper()
						for until := time.Now().Add(15 * time.Second); time.Now().Before(until); time.Sleep(15 * time.Millisecond) {
							r, _ := f.s.RunProgress(id)
							if review && r.Nodes["approve"] != nil && r.Nodes["approve"].Status == "waiting_approval" || !review && domain.TerminalRunStatus(r.Status) {
								return r
							}
						}
						t.Fatal("run did not reach expected state")
						return domain.Run{}
					}
					approve := func() domain.Run {
						r := wait(task.RunID, true)
						b := r.Nodes["inspect"].ReviewBatch
						requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/runs/"+r.ID+"/approve", domain.HumanDecision{NodeID: "approve", Expected: &domain.NodeDecisionExpectation{Status: "waiting_approval", Attempt: r.Nodes["approve"].Attempt}, Review: &domain.ReviewChoice{Digest: b.Digest, Files: b.Files}}, 200)
						return wait(r.ID, false)
					}
					first := approve()
					requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/reopen", nil, 200)
					body := map[string]any{"workflowId": consumer.ID}
					if !explicit && !recoverFailure {
						// Use the project default too; it must require the same confirmation.
						project, _ := f.s.Project(issue.ProjectID)
						project.WorkflowID = consumer.ID
						if err := f.s.PutProject(project); err != nil {
							t.Fatal(err)
						}
						current, _ := f.s.Issue(issue.ID)
						current.WorkflowID = ""
						if err := f.s.PutIssue(current); err != nil {
							t.Fatal(err)
						}
						delete(body, "workflowId")
					}
					if explicit {
						body["inputRunIds"] = map[string]string{"approved": first.ID}
					}
					beforeUnconfirmed := len(f.s.Tasks())
					requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch", body, 409)
					if len(f.s.Tasks()) != beforeUnconfirmed {
						t.Fatal("unconfirmed request created a task")
					}
					check := requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch-preflight", body, 200)
					version, _ := check["inputRevision"].(string)
					if len(version) != 64 {
						t.Fatal("missing frozen revision", check)
					}
					body["inputRevision"] = version
					var failed domain.Task
					if recoverFailure {
						var fail atomic.Bool
						fail.Store(true)
						const callback = "configured-input-create-failure"
						if err := f.s.DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
							if fail.Load() && tx.Statement.Table == "runs" {
								tx.AddError(errors.New("fixture interrupted write"))
							}
						}); err != nil {
							t.Fatal(err)
						}
						requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch", body, 409)
						fail.Store(false)
						f.s.DB.Callback().Create().Remove(callback)
						for _, candidate := range f.s.Tasks() {
							if candidate.WorkflowID == consumer.ID {
								failed = candidate
							}
						}
						if failed.DispatchInput == nil || failed.DispatchInput.InputRevision != version || len(failed.DispatchInput.WorkflowInputs) != 1 {
							t.Fatal("failure did not preserve exact sources", failed)
						}
						unchanged := requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch-preflight", map[string]any{"retryTaskId": failed.ID}, 200)
						if unchanged["inputRevision"] != version || unchanged["blocker"] != nil && unchanged["blocker"] != "" {
							t.Fatal("unchanged recovery blocked", unchanged)
						}
					}
					if !changeSource {
						resumed := requestJSONAuthed[domain.Task](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch", map[string]any{"retryTaskId": failed.ID}, 201)
						result := wait(resumed.RunID, false)
						if result.Status != "succeeded" || result.ExecutionContext.InputRevision != version {
							t.Fatal("unchanged recovery failed", result.Status)
						}
						return
					}
					// Re-run the same source ID through the real retry and approval API.
					requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/runs/"+first.ID+"/retry", domain.HumanDecision{NodeID: "produce", Expected: &domain.NodeDecisionExpectation{Status: "succeeded", Attempt: 1}}, 200)
					second := approve()
					if second.Nodes["produce"].Attempt != 2 || second.Nodes["inspect"].ReviewBatch.Digest == first.Nodes["inspect"].ReviewBatch.Digest {
						t.Fatal("fixture did not reapprove a new source")
					}
					current, _ := f.s.Issue(issue.ID)
					if current.DeliveryLocked() {
						requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/reopen", nil, 200)
					}
					if recoverFailure {
						body = map[string]any{"retryTaskId": failed.ID}
					}
					beforeTasks, beforeRuns := len(f.s.Tasks()), len(f.s.Runs())
					requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch-preflight", body, 409)
					requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch", body, 409)
					if len(f.s.Tasks()) != beforeTasks || len(f.s.Runs()) != beforeRuns {
						t.Fatal("rejection created a task or partial run")
					}
					if recoverFailure {
						saved, _ := f.s.Task(failed.ID)
						if !reflect.DeepEqual(saved.DispatchInput, failed.DispatchInput) {
							t.Fatal("rejection changed original selection")
						}
						body["reselectInputs"] = true
					} else {
						delete(body, "inputRevision")
					}
					check = requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch-preflight", body, 200)
					if check["inputRevision"] == version {
						t.Fatal("new approval did not create a new revision")
					}
					body["inputRevision"] = check["inputRevision"]
					created := requestJSONAuthed[domain.Task](t, f.h, f.user, "POST", "/api/issues/"+issue.ID+"/dispatch", body, 201)
					result := wait(created.RunID, false)
					if result.Status != "succeeded" {
						raw, _ := json.Marshal(result.Nodes)
						t.Fatal(string(raw))
					}
					bound := result.ExecutionContext.WorkflowInputs[0]
					if bound.RunID != first.ID || bound.ReviewDigest != second.Nodes["inspect"].ReviewBatch.Digest || bound.Files[0].Attempt != 2 {
						t.Fatal("explicit reconfirmation did not freeze second version", bound)
					}
				})
			}
		}
	}
}
