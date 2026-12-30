package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
)

func TestConfiguredReviewPublishedExecutionHTTP(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	f := cvBNewPrivateHTTPFixture(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = f.e.Drain(ctx)
	})
	if err := f.s.PutUser(domain.User{LoginName: "custom-reviewer"}); err != nil {
		t.Fatal(err)
	}
	checker, _ := f.s.UserByLoginName("custom-reviewer")
	if err := f.s.PutUser(domain.User{LoginName: "unassigned-reviewer"}); err != nil {
		t.Fatal(err)
	}
	unassigned, _ := f.s.UserByLoginName("unassigned-reviewer")
	project, _ := f.s.Project("platform")
	project.Members = append(project.Members, domain.ProjectMember{UserID: checker.ID, Role: domain.ProjectRoleMember})
	if err := f.s.PutProject(project); err != nil {
		t.Fatal(err)
	}
	const content = "<!doctype html><button>Customer review</button>"
	w := domain.WorkflowDefinition{ID: "configured-document-flow", Name: "任意客户文档", ProjectID: project.ID, SandboxProfileID: privateHTTPNativeSandbox(t, f.s, project.ID), Nodes: []domain.WorkflowNode{
		{ID: "map-writer", Name: "输出客户页面", Type: "script", ScriptLanguage: "shell", Script: "mkdir -p audit; printf '%s' '" + content + "' > audit/view.html; printf '%s' 'private' > audit/internal.txt", ArtifactOutputs: []domain.ArtifactContract{
			{Name: "map", Path: "audit/view.html", MediaType: "text/html", Required: true},
			{Name: "internal", Path: "audit/internal.txt", MediaType: "text/plain", Required: true},
		}},
		{ID: "optional-writer", Name: "可选补充", Type: "script", ScriptLanguage: "shell", Script: "true", ArtifactOutputs: []domain.ArtifactContract{{Name: "optional-note", Path: "audit/optional.md", MediaType: "text/markdown"}}},
		{ID: "script-validation", Name: "脚本核验", Type: "script", RequireExecution: true, ScriptLanguage: "shell", Script: "test -s audit/view.html"},
		{ID: "customer-accepts", Name: "客户确认", Type: "approval", RequireApprovers: true, Approvers: &domain.NodeApprovers{UserIDs: []int64{checker.ID}}, ReviewSource: "script-validation", ReviewDocuments: []domain.WorkflowArtifactRef{{NodeID: "map-writer", Name: "map"}, {NodeID: "optional-writer", Name: "optional-note"}}, ReviewEvidence: []domain.WorkflowArtifactRef{{NodeID: "map-writer", Name: "internal"}}},
	}, Edges: []domain.WorkflowEdge{{ID: "one", Source: "map-writer", Target: "optional-writer"}, {ID: "two", Source: "optional-writer", Target: "script-validation"}, {ID: "three", Source: "script-validation", Target: "customer-accepts"}}}
	w.Nodes[3].ConversationResult = &domain.ConversationResultConfig{When: "approved"}
	if err := f.s.PutAssistantSession(f.user.ID, domain.AssistantSession{ID: "results-chat", UserID: f.user.ID, ProjectID: project.ID}); err != nil {
		t.Fatal(err)
	}
	requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "PUT", "/api/workflows", w, 200)
	requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/workflows/"+w.ID+"/publish", nil, 200)
	stored := requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "GET", "/api/workflows/"+w.ID, nil, 200)
	if stored.Nodes[3].ConversationResult == nil || stored.Nodes[3].ConversationResult.When != "approved" || len(stored.Nodes[3].ReviewDocuments) != 2 || len(stored.Nodes[3].ReviewEvidence) != 1 || !stored.Nodes[2].RequireExecution {
		t.Fatal("published selection lost")
	}
	other := domain.Project{ID: "review-copy-project", Name: "另一项目", OwnerID: f.user.ID, Members: []domain.ProjectMember{{UserID: checker.ID, Role: domain.ProjectRoleMember}}}
	if err := f.s.PutProject(other); err != nil {
		t.Fatal(err)
	}
	copy := requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "POST", "/api/workflows/"+w.ID+"/clone", map[string]string{"id": "copied-custom-review", "name": "任意审核副本", "projectId": other.ID}, 201)
	if copy.Nodes[3].ConversationResult == nil || copy.Nodes[3].ConversationResult.When != "approved" || copy.ProjectID != other.ID || copy.Nodes[3].ReviewSource != "script-validation" || len(copy.Nodes[3].ReviewDocuments) != 2 || !copy.Nodes[2].RequireExecution {
		t.Fatal("copy lost configured review")
	}
	copy.Nodes[3].ReviewDocuments = copy.Nodes[3].ReviewDocuments[:1]
	requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "PUT", "/api/workflows", copy, 200)
	source, _ := f.s.Workflow(w.ID)
	if len(source.Nodes[3].ReviewDocuments) != 2 {
		t.Fatal("editing copy changed source project")
	}
	startHandler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		request.Header.Set(chatSessionHeader, "results-chat")
		f.h.ServeHTTP(writer, request)
	})
	started := requestJSONAuthed[domain.Run](t, startHandler, f.user, "POST", "/api/runs", map[string]any{"workflowId": w.ID, "projectId": project.ID}, 201)
	var run domain.Run
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		run, _ = f.s.RunState(started.ID)
		if run.Nodes["customer-accepts"].Status == "waiting_approval" || run.Status == "failed" {
			break
		}
	}
	if run.Nodes["customer-accepts"].Status != "waiting_approval" {
		t.Fatalf("execution did not reach review: %+v", run.Nodes)
	}
	pending := requestJSONAuthed[[]domain.Run](t, f.h, checker, "GET", "/api/approvals/pending", nil, 200)
	if len(pending) != 1 || len(pending[0].Artifacts) != 1 || pending[0].Artifacts[0].Content != "" || pending[0].Nodes["map-writer"].Status != "succeeded" || pending[0].Nodes["optional-writer"].Status != "succeeded" {
		t.Fatalf("invalid metadata-only review: %+v", pending)
	}
	for _, visible := range pending[0].WorkflowSnapshot.Nodes {
		if visible.Script != "" || visible.NodePrompt != "" {
			t.Fatal("review projection exposed executable source")
		}
	}
	a := pending[0].Artifacts[0]
	if a.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(content))) {
		t.Fatal("artifact bytes were changed")
	}
	// Feed the actual restricted HTTP response to the browser layer. The
	// browser must approve only this receipt, without requesting the full run.
	fixture, err := json.Marshal(map[string]any{"run": pending[0], "data": map[string]string{a.ID: content}})
	if err != nil {
		t.Fatal(err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required for the restricted review UI regression")
	}
	cmd := exec.Command(node, "--test", "--test-name-pattern=restricted HTTP response", "tests/configured-review.test.mjs")
	cmd.Dir = filepath.Join("..", "..", "webtest")
	cmd.Env = append(os.Environ(), "LOOPFORGE_PENDING_REVIEW_FIXTURE="+string(fixture))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restricted review cannot render or retain its receipt: %v\n%s", err, output)
	} else {
		t.Logf("restricted review browser regression:\n%s", output)
	}
	raw := httptest.NewRequest(http.MethodGet, "/api/runs/"+run.ID+"/artifacts/"+a.ID, nil)
	token, err := auth.NewClientFromEnv().SignUser(&auth.User{ID: checker.ID, LoginName: checker.LoginName, AuthTime: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	raw.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	reply := httptest.NewRecorder()
	f.h.ServeHTTP(reply, raw)
	if reply.Code != 200 || reply.Body.String() != content {
		t.Fatalf("download: %d %s", reply.Code, reply.Body)
	}
	// Approval-only access grants the declared originals, not run ownership.
	requestJSONAuthed[map[string]any](t, f.h, unassigned, "GET", "/api/runs/"+run.ID+"/artifacts/"+a.ID, nil, 403)
	requestJSONAuthed[map[string]any](t, f.h, checker, "GET", "/api/runs/"+run.ID, nil, 403)
	requestJSONAuthed[map[string]any](t, f.h, checker, "DELETE", "/api/runs/"+run.ID, nil, 403)
	for _, suffix := range []string{"/cancel", "/pause", "/resume", "/pass"} {
		requestJSONAuthed[map[string]any](t, f.h, checker, "POST", "/api/runs/"+run.ID+suffix, nil, 403)
	}
	for _, other := range run.Artifacts {
		if other.Name == "internal" {
			requestJSONAuthed[map[string]any](t, f.h, checker, "GET", "/api/runs/"+run.ID+"/artifacts/"+other.ID, nil, 403)
		}
	}
	before := requestJSONAuthed[domain.Run](t, f.h, f.user, "GET", "/api/runs/"+run.ID, nil, 200)
	if len(before.ConversationResults) != 0 {
		t.Fatal("unapproved result was returned")
	}
	batch := pending[0].Nodes["script-validation"].ReviewBatch
	body := domain.HumanDecision{NodeID: "customer-accepts", Expected: &domain.NodeDecisionExpectation{Status: "waiting_approval", Attempt: 1}, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}}
	requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/runs/"+run.ID+"/approve", body, 403)
	requestJSONAuthed[map[string]any](t, f.h, checker, "POST", "/api/runs/"+run.ID+"/approve", body, 200)
	got, _ := f.s.RunState(run.ID)
	if !got.Nodes["script-validation"].ReviewBatch.Accepted || got.Nodes["customer-accepts"].Status != "succeeded" {
		t.Fatal("review did not persist")
	}
	requestJSONAuthed[map[string]any](t, f.h, checker, "GET", "/api/runs/"+run.ID+"/artifacts/"+a.ID, nil, 403)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		got, _ = f.s.RunState(run.ID)
		if got.Status == "succeeded" {
			break
		}
	}
	approved := requestJSONAuthed[domain.Run](t, f.h, f.user, "GET", "/api/runs/"+run.ID, nil, 200)
	if len(approved.ConversationResults) != 1 || len(approved.ConversationResults[0].Artifacts) != 1 || approved.ConversationResults[0].Artifacts[0].ID != a.ID || approved.ConversationResults[0].Artifacts[0].Content != "" {
		t.Fatalf("approved projection: %+v", approved.ConversationResults)
	}
	archiveURL := "/api/runs/" + run.ID + "/artifacts/" + a.ID + "?current=1&resultNode=customer-accepts"
	requestJSONAuthed[map[string]any](t, f.h, unassigned, "GET", archiveURL, nil, 403)
	// Failure later in a LOOP leaves the approved phase visible, without
	// making the whole run successful. Rework and changed receipts remove it.
	baseline, _ := json.Marshal(got)
	for _, scenario := range []string{"later-failure", "rejected", "old-attempt", "wrong-original", "changed-evidence", "unaccepted", "revoked-source"} {
		t.Run("conversation-result-"+scenario, func(t *testing.T) {
			var current domain.Run
			if err := json.Unmarshal(baseline, &current); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "later-failure":
				current.Status = "failed"
			case "rejected":
				current.Nodes["customer-accepts"].Status = "pending"
			case "old-attempt":
				current.Nodes["map-writer"].Attempt++
			case "wrong-original":
				for i := range current.Artifacts {
					if current.Artifacts[i].ID == a.ID {
						current.Artifacts[i].ID += "-wrong-original"
						current.Artifacts[i].BlobID = ""
						current.Artifacts[i].Content = "different original"
					}
				}
			case "changed-evidence":
				current.Nodes["script-validation"].Attempt++
			case "unaccepted":
				current.Nodes["script-validation"].ReviewBatch.Accepted = false
			case "revoked-source":
				if err := f.s.PutAssistantSession(f.user.ID, domain.AssistantSession{ID: "results-chat", UserID: f.user.ID, ProjectID: "other-project"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.s.PutRun(current); err != nil {
				t.Fatal(err)
			}
			view := requestJSONAuthed[domain.Run](t, f.h, f.user, "GET", "/api/runs/"+run.ID, nil, 200)
			if scenario == "later-failure" {
				if len(view.ConversationResults) != 1 || view.Status != "failed" {
					t.Fatal("later failure hid approved stage or changed run status")
				}
			} else {
				if len(view.ConversationResults) != 0 {
					t.Fatal("invalid result remained visible")
				}
				requestJSONAuthed[map[string]any](t, f.h, f.user, "GET", archiveURL, nil, 410)
			}
		})
	}
}

func TestConfiguredReviewVisibleDocumentsHTTP(t *testing.T) {
	for _, scenario := range []string{"all-visible-missing", "partial-visible", "required-missing", "same-length-evidence", "ordinary-approval"} {
		t.Run(scenario, func(t *testing.T) {
			t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
			f := cvBNewPrivateHTTPFixture(t)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = f.e.Drain(ctx)
			})
			writer := domain.WorkflowNode{ID: "write", Type: "script", ScriptLanguage: "shell", Script: "mkdir -p audit; printf internal > audit/check.txt", ArtifactOutputs: []domain.ArtifactContract{
				{Name: "public", Path: "audit/public.md", MediaType: "text/markdown", Required: scenario == "required-missing"},
				{Name: "optional", Path: "audit/optional.md", MediaType: "text/markdown"},
				{Name: "hidden", Path: "audit/check.txt", MediaType: "text/plain", Required: true},
			}}
			gate := domain.WorkflowNode{ID: "approve", Type: "approval", RequireApprovers: true, Approvers: &domain.NodeApprovers{UserIDs: []int64{f.user.ID}}, ReviewSource: "write", ReviewDocuments: []domain.WorkflowArtifactRef{{NodeID: "write", Name: "public"}, {NodeID: "write", Name: "optional"}}, ReviewEvidence: []domain.WorkflowArtifactRef{{NodeID: "write", Name: "hidden"}}}
			if scenario == "partial-visible" || scenario == "same-length-evidence" {
				writer.Script += "; printf document > audit/public.md"
			}
			if scenario == "ordinary-approval" {
				gate.ReviewSource, gate.ReviewDocuments, gate.ReviewEvidence = "", nil, nil
			}
			w := domain.WorkflowDefinition{ID: "visible-review", ProjectID: "platform", Name: "送审文档检查", SandboxProfileID: privateHTTPNativeSandbox(t, f.s, "platform"), Nodes: []domain.WorkflowNode{writer, gate, {ID: "after", Type: "script", ScriptLanguage: "shell", Script: "echo advanced"}}, Edges: []domain.WorkflowEdge{{Source: "write", Target: "approve"}, {Source: "approve", Target: "after"}}}
			requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "PUT", "/api/workflows", w, 200)
			requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/workflows/"+w.ID+"/publish", nil, 200)
			started := requestJSONAuthed[domain.Run](t, f.h, f.user, "POST", "/api/runs", map[string]any{"workflowId": w.ID, "projectId": "platform"}, 201)
			var run domain.Run
			for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				run, _ = f.s.RunState(started.ID)
				if run.Nodes[gate.ID].Status == "waiting_approval" || run.Status == "failed" {
					break
				}
			}
			batch := run.Nodes["write"].ReviewBatch
			if scenario == "all-visible-missing" || scenario == "required-missing" {
				if run.Status != "failed" || batch != nil || run.Nodes["after"].Status == "succeeded" {
					t.Fatal("missing public document left approvable state", run.Nodes)
				}
				if scenario == "all-visible-missing" && !strings.Contains(run.Nodes[gate.ID].Error, "没有可见的送审文档") {
					t.Fatal("missing visible document message", run.Nodes[gate.ID].Error)
				}
				requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/runs/"+run.ID+"/approve", domain.HumanDecision{NodeID: gate.ID, Expected: &domain.NodeDecisionExpectation{Status: "waiting_approval", Attempt: 1}, Review: &domain.ReviewChoice{}}, 400)
				return
			}
			if run.Nodes[gate.ID].Status != "waiting_approval" {
				t.Fatal("valid review did not wait", run.Nodes)
			}
			decision := domain.HumanDecision{NodeID: gate.ID, Expected: &domain.NodeDecisionExpectation{Status: "waiting_approval", Attempt: 1}}
			if scenario != "ordinary-approval" {
				if batch == nil || len(batch.Files) != 1 {
					t.Fatal("partial optional documents or privacy changed", batch)
				}
				decision.Review = &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}
			}
			if scenario == "same-length-evidence" {
				for _, artifact := range run.Artifacts {
					if artifact.Name == "hidden" {
						// Artifact IDs are immutable through PutRun. Simulate a
						// corrupted/replaced stored file, retaining its byte length.
						blob, err := f.s.SaveArtifactBlob(t.Context(), run.ID, artifact.ID+"-changed", strings.NewReader("mutated!"))
						if err != nil {
							t.Fatal(err)
						}
						if blob.Size != artifact.Size {
							t.Fatal("fixture changed evidence length")
						}
						if err = f.s.DB.Table("run_artifacts").Where("run_id = ? AND id = ?", run.ID, artifact.ID).Updates(map[string]any{"blob_id": blob.ID, "content": "", "sha256": blob.SHA256}).Error; err != nil {
							t.Fatal(err)
						}
					}
				}
				requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/runs/"+run.ID+"/approve", decision, 400)
				stored, _ := f.s.RunState(run.ID)
				if stored.Nodes["write"].ReviewBatch.Accepted || stored.Nodes["after"].Status == "succeeded" {
					t.Fatal("changed internal evidence advanced")
				}
				return
			}
			requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/runs/"+run.ID+"/approve", decision, 200)
			stored, _ := f.s.RunState(run.ID)
			if stored.Nodes[gate.ID].Status != "succeeded" {
				t.Fatal("valid approval did not persist")
			}
		})
	}
}
