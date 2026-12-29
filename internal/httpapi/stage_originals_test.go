package httpapi

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestStageOriginalRestrictedReviewer(t *testing.T) {
	for _, mode := range []string{"cases", "technical", "configured"} {
		technical := mode != "cases"
		configured := mode == "configured"
		f := newApproverFixture(t)
		const pid = "approver-project"
		gate, source, tag, kind := "test-plan-approval", "testplan", "cases-originals-v2", "case-originals-v2"
		specs := [][4]string{{source, "test-plan", "testplan/测试用例.md", "text/markdown"}, {source, "test-plan-evidence", "testplan/evidence.json", "application/json"}}
		if technical {
			gate, source, tag, kind = "technical-approval", "technical", "technical-originals-v1", "technical-originals"
			specs = [][4]string{{"database", "database-design", "dba/表设计.md", "text/markdown"}, {"database", "database-ddl", "dba/建表.sql", "text/plain"}, {"database", "database-evidence", "dba/evidence.json", "application/json"}, {source, "technical-evidence", "tech/evidence.json", "application/json"}}
		}
		if configured {
			specs = append(specs, [4]string{source, "technical-design", "tech/技术方案.md", "text/markdown"})
		}
		w := domain.WorkflowDefinition{ID: "private-stage", ProjectID: pid, Tags: []string{tag}}
		now := time.Now().UTC()
		r := domain.Run{ID: "run-stage", Status: "running", CreatedAt: now, UpdatedAt: now, WorkflowID: w.ID, Nodes: map[string]*domain.NodeRun{}, ExecutionContext: domain.TelemetryContext{ProjectID: pid, IssueID: "sample", ResponsibleUserID: f.owner.ID, ProductRunID: "product", ProductReviewDigest: "approved"}}
		batch := &domain.ReviewBatch{Kind: kind}
		keys := []any{r.ID, r.WorkflowID, pid, pid, "sample", "", r.ID, 2, "product", "approved"}
		selection := []domain.WorkflowArtifactRef{{NodeID: source, Name: "technical-design"}, {NodeID: "database", Name: "database-ddl"}}
		if configured {
			outputs := []domain.ArtifactContract{{Name: "technical-design", Path: ".loopforge-delivery/draft/tech/技术方案.md", MediaType: "text/markdown"}, {Name: "database-ddl", Path: ".loopforge-delivery/draft/dba/建表.sql", MediaType: "text/plain"}}
			keys = append(keys, selection, outputs)
		}
		for i, spec := range specs {
			if r.Nodes[spec[0]] == nil {
				w.Nodes = append(w.Nodes, domain.WorkflowNode{ID: spec[0], Type: "agent"})
				r.Nodes[spec[0]] = &domain.NodeRun{NodeID: spec[0], Status: "succeeded", Attempt: 3}
			}
			for j := range w.Nodes {
				if w.Nodes[j].ID == spec[0] {
					w.Nodes[j].ArtifactOutputs = append(w.Nodes[j].ArtifactOutputs, domain.ArtifactContract{Name: spec[1], Path: ".loopforge-delivery/draft/" + spec[2], MediaType: spec[3]})
				}
			}
			body := fmt.Sprintf("%d", i)
			a := domain.Artifact{ID: "stage-" + body, RunID: r.ID, NodeID: spec[0], Attempt: 3, Name: spec[1], Path: ".loopforge-delivery/draft/" + spec[2], MediaType: spec[3], Content: body, Size: 1, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
			r.Artifacts = append(r.Artifacts, a)
			batch.Files = append(batch.Files, domain.ReviewFile{ID: a.ID, SHA256: a.SHA256})
			keys = append(keys, a.NodeID, a.Attempt, a.ID, a.SHA256)
		}
		w.Nodes = append(w.Nodes, domain.WorkflowNode{ID: gate, Type: "approval", ReviewSource: source, Approvers: &domain.NodeApprovers{UserIDs: []int64{f.designated.ID}}})
		if configured {
			w.Nodes[len(w.Nodes)-1].ReviewDocuments = selection
			w.Edges = []domain.WorkflowEdge{{Source: "database", Target: source}, {Source: source, Target: gate}}
			for i := range w.Nodes {
				if w.Nodes[i].ID != gate {
					w.Nodes[i].Script = "private-runner-script"
					w.Nodes[i].Command = "private-runner-command"
					w.Nodes[i].TaskPrompt = "private-producer-prompt"
					w.Nodes[i].CredentialEnv = map[string]string{"SECRET": "private-credential"}
					w.Nodes[i].ArtifactOutputs = append(w.Nodes[i].ArtifactOutputs, domain.ArtifactContract{Name: "private-output", Path: "private/output.md", MediaType: "text/markdown"})
				}
			}
			w.Nodes = append(w.Nodes, domain.WorkflowNode{ID: "other-branch", Type: "script", Script: "private-other-script", ArtifactOutputs: []domain.ArtifactContract{{Name: "other", Path: "private/other.md"}}, ReviewDocuments: selection})
			w.Edges = append(w.Edges, domain.WorkflowEdge{Source: "other-branch", Target: "database", Condition: &domain.WorkflowCondition{Type: "artifact", Artifact: "private-routing-data"}})
		}
		r.WorkflowSnapshot = w
		r.Nodes[gate] = &domain.NodeRun{NodeID: gate, Status: "waiting_approval", Attempt: 2}
		raw, _ := json.Marshal(keys)
		var sorted any
		_ = json.Unmarshal(raw, &sorted)
		raw, _ = json.Marshal(sorted)
		batch.Digest = fmt.Sprintf("%x", sha256.Sum256(raw))
		r.Nodes[source].ReviewBatch = batch
		outside := r.Artifacts[0]
		outside.ID, outside.Name = "outside", "private"
		r.Artifacts = append(r.Artifacts, outside)
		old := r.Artifacts[0]
		old.ID, old.Attempt = "old", 2
		r.Artifacts = append(r.Artifacts, old)
		if err := f.store.PutRun(r); err != nil {
			t.Fatal(err)
		}
		pending := requestJSONAuthed[[]domain.Run](t, f.api, f.designated, http.MethodGet, "/api/approvals/pending", nil, 200)
		if len(pending) != 1 || len(pending[0].Artifacts) != len(specs) || pending[0].Nodes[source].ReviewBatch == nil || pending[0].Nodes[source].ReviewBatch.Digest != batch.Digest {
			t.Fatalf("lost stage manifest or producer metadata: %+v", pending)
		}
		if configured {
			wf := pending[0].WorkflowSnapshot
			var gotSelection []domain.WorkflowArtifactRef
			for _, node := range wf.Nodes {
				if node.ID == gate {
					gotSelection = node.ReviewDocuments
				} else if len(node.ReviewDocuments) != 0 || node.TaskPrompt != "" {
					t.Fatal("leaked unrelated display contract or producer prompt")
				}
				for _, output := range node.ArtifactOutputs {
					if output.Name != "technical-design" && output.Name != "database-ddl" {
						t.Fatalf("leaked unrelated output declaration: %+v", output)
					}
				}
			}
			if !reflect.DeepEqual(gotSelection, selection) || len(wf.Edges) != 2 {
				t.Fatal("lost frozen display order or minimum dependency paths")
			}
			if outputs, err := domain.ReviewDocumentOutputs(wf, findReviewGate(wf, gate)); err != nil || len(outputs) != 2 {
				t.Fatalf("restricted contract no longer resolves: %v", err)
			}
			raw, _ := json.Marshal(wf)
			for _, secret := range []string{"private-runner", "private-producer", "private-credential", "private-output", "private-other", "private-routing"} {
				if strings.Contains(string(raw), secret) {
					t.Fatal("leaked producer script, credentials, output or routing condition")
				}
			}
			data := map[string]string{}
			for _, a := range r.Artifacts {
				data[a.ID] = a.Content
			}
			// Drive the browser with real missing-material and revoked-assignment
			// responses as well as the valid pending item, without fetching a full run.
			for _, a := range r.Artifacts {
				if a.Name == "technical-design" {
					// PutRun intentionally preserves immutable artifacts. Remove only
					// this synthetic fixture row to model a genuinely missing original.
					if err := f.store.RunsRepo.DB.Exec("DELETE FROM run_artifacts WHERE run_id = ? AND id = ?", r.ID, a.ID).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			missingPending := requestJSONAuthed[[]domain.Run](t, f.api, f.designated, http.MethodGet, "/api/approvals/pending", nil, 200)
			if len(missingPending) != 1 || len(missingPending[0].Artifacts) != 0 {
				t.Fatal("missing original did not withhold the receipt")
			}
			revoked := r
			revoked.WorkflowSnapshot.Nodes = append([]domain.WorkflowNode(nil), r.WorkflowSnapshot.Nodes...)
			for i := range revoked.WorkflowSnapshot.Nodes {
				if revoked.WorkflowSnapshot.Nodes[i].ID == gate {
					revoked.WorkflowSnapshot.Nodes[i].Approvers = &domain.NodeApprovers{UserIDs: []int64{f.owner.ID}}
				}
			}
			if err := f.store.PutRun(revoked); err != nil {
				t.Fatal(err)
			}
			revokedPending := requestJSONAuthed[[]domain.Run](t, f.api, f.designated, http.MethodGet, "/api/approvals/pending", nil, 200)
			if len(revokedPending) != 0 {
				t.Fatal("revoked reviewer still receives a pending contract")
			}
			requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodGet, "/api/runs/"+r.ID+"/artifacts/stage-0", nil, 403)
			if err := f.store.PutRun(r); err != nil {
				t.Fatal(err)
			}
			fixture, _ := json.Marshal(map[string]any{"run": pending[0], "data": data, "missing": missingPending[0], "revoked": revokedPending})
			node, err := exec.LookPath("node")
			if err != nil {
				t.Fatal("Node.js is required for the actual restricted-response UI regression")
			}
			cmd := exec.Command(node, "--test", "--test-name-pattern=restricted HTTP response", "tests/stage-originals.test.mjs")
			cmd.Dir = filepath.Join("..", "..", "webtest")
			cmd.Env = append(os.Environ(), "LOOPFORGE_PENDING_STAGE_FIXTURE="+string(fixture))
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("actual restricted HTTP response cannot render/approve: %v\n%s", err, output)
			} else {
				t.Logf("actual restricted HTTP response UI regression:\n%s", output)
			}
		}
		if denied := requestJSONAuthed[[]domain.Run](t, f.api, f.bystander, http.MethodGet, "/api/approvals/pending", nil, 200); len(denied) != 0 {
			t.Fatal("leaked review contract to an unassigned user")
		}
		for _, a := range pending[0].Artifacts {
			if a.Content != "" || pending[0].Nodes[a.NodeID].Attempt != a.Attempt {
				t.Fatal("leaked body or lost producer attempt")
			}
			url := "/api/runs/" + r.ID + "/artifacts/" + a.ID
			requestJSONAuthed[int](t, f.api, f.designated, http.MethodGet, url, nil, 200)
			requestJSONAuthed[map[string]any](t, f.api, f.bystander, http.MethodGet, url, nil, 403)
		}
		for _, id := range []string{"outside", "old"} {
			requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodGet, "/api/runs/"+r.ID+"/artifacts/"+id, nil, 403)
		}
		// A changed producer attempt invalidates even the previously listed URL.
		r.Nodes[source].Attempt++
		if err := f.store.PutRun(r); err != nil {
			t.Fatal(err)
		}
		requestJSONAuthed[map[string]any](t, f.api, f.designated, http.MethodGet, "/api/runs/"+r.ID+"/artifacts/stage-0", nil, 403)
	}
}

func findReviewGate(w domain.WorkflowDefinition, id string) domain.WorkflowNode {
	for _, n := range w.Nodes {
		if n.ID == id {
			return n
		}
	}
	return domain.WorkflowNode{}
}
