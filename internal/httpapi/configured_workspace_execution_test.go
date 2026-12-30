package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// The exact released start payload runs after HTTP save/publish/dispatch. Only
// downstream model work is replaced with a deterministic input consumer.
func TestConfiguredWorkspacePublishedStartExecutesWithoutProvenance(t *testing.T) {
	for _, id := range []string{"sop-my9fgw29-xhmg-product", "custom-document-pipeline"} {
		t.Run(id, func(t *testing.T) {
			f := cvBNewPrivateHTTPFixture(t)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = f.e.Drain(ctx)
			})
			released, err := repo.ReleasedDualRepoWorkflow("generic-dualrepo-product")
			if err != nil {
				t.Fatal(err)
			}
			start := released.Nodes[0]
			if start.ID != "start" || start.WorkspaceExecution == nil {
				t.Fatal("released start payload missing")
			}
			if id == "custom-document-pipeline" {
				start.ID, start.Name = "initialize-files", "初始化独立工作区"
			}
			consumer := `import json, os
from pathlib import Path
flow = json.loads(Path('.agentflow/inputs/` + start.ID + `/flow.json').read_text())
assert os.environ['AGENTFLOW_DELIVERY_MODE'] == flow['deliveryMode'] == 'workspace_v1'
assert os.environ['AGENTFLOW_WORKSPACE_OWNER'] == os.environ['AGENTFLOW_RUN_ID'] == flow['workspaceRunId']
assert flow['issueKey'] == os.environ['AGENTFLOW_REQUIREMENT_KEY']
assert Path('app').is_dir()
Path('received.json').write_text(json.dumps(flow))
print('下一节点收到当前运行原件')`
			w := domain.WorkflowDefinition{ID: id, Name: "改名后的产品流程", ProjectID: "platform", RepositoryPolicy: "optional", RequiresIssue: true,
				SandboxProfileID: privateHTTPNativeSandbox(t, f.s, "platform"),
				Nodes:            []domain.WorkflowNode{start, {ID: "consume-original", Type: "script", ScriptLanguage: "python", Script: consumer, ArtifactOutputs: []domain.ArtifactContract{{Name: "received", Path: "received.json", MediaType: "application/json", Required: true}}}, {ID: "stop-for-review", Type: "approval"}},
				Edges:            []domain.WorkflowEdge{{Source: start.ID, Target: "consume-original"}, {Source: "consume-original", Target: "stop-for-review"}}}
			// A later package digest is not runtime permission; no origin is needed.
			if id != "custom-document-pipeline" {
				w.BuiltinOrigin = &domain.BuiltinOrigin{Bundle: "46c47b28", Source: "generic-dualrepo-product"}
			}
			requestJSON[domain.WorkflowDefinition](t, f.h, http.MethodPut, "/api/workflows", w, 200)
			requestJSON[map[string]any](t, f.h, http.MethodPost, "/api/workflows/"+id+"/publish", nil, 200)
			issue := domain.Issue{ID: "TESTA-1", ProjectID: "platform", Title: "已有需求原文", Description: "必须保留的需求内容", WorkflowID: id, Status: "todo", AssigneeUserID: f.user.ID}
			if err = f.s.PutIssue(issue); err != nil {
				t.Fatal(err)
			}
			requestJSON[map[string]any](t, f.h, http.MethodPost, "/api/issues/"+issue.ID+"/dispatch", nil, 201)
			var run domain.Run
			for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				for _, summary := range f.s.Runs() {
					if summary.ExecutionContext.IssueID == issue.ID {
						run, _ = f.s.RunState(summary.ID)
					}
				}
				if run.ID != "" && (run.Status == "failed" || run.Nodes["stop-for-review"].Status == "waiting_approval") {
					break
				}
			}
			if run.ID == "" || run.Nodes[start.ID].Status != "succeeded" || run.Nodes["consume-original"].Status != "succeeded" || run.Nodes["stop-for-review"].Status != "waiting_approval" {
				t.Fatalf("execution did not consume real start output: %+v", run.Nodes)
			}
			if run.WorkflowSnapshot.Nodes[0].Script != start.WorkspaceExecution.Script || run.WorkflowID != id || run.ExecutionContext.DeliveryMode != "workspace_v1" || len(run.RepositoryContexts()) != 0 {
				t.Fatal("published start or admission changed")
			}
			var flow domain.Artifact
			for _, a := range run.Artifacts {
				if a.NodeID == "consume-original" && a.Name == "received" {
					flow = a
				}
			}
			_, body, err := f.s.OpenArtifactContent(t.Context(), run.ID, flow.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer body.Close()
			var received map[string]any
			if err = json.NewDecoder(body).Decode(&received); err != nil || received["workspaceRunId"] != run.ID {
				t.Fatal(received, err)
			}
			stored, _ := f.s.Issue(issue.ID)
			if stored.Title != issue.Title || stored.Description != issue.Description || stored.WorkflowID != id {
				t.Fatal("dispatch changed original requirement")
			}
			project, _ := f.s.Project("platform")
			project.DefaultRepositoryID = "invalid-binding"
			if err = f.s.PutProject(project); err != nil {
				t.Fatal(err)
			}
			if _, err = planIssueDispatch(&deps{repo: f.s, engine: f.e}, dispatchRequest{IssueID: issue.ID, WorkflowID: id, Rerun: true, TriggerUserID: f.user.ID}, stored, f.user.ID); err == nil {
				t.Fatal("invalid repository binding passed actual dispatch planning")
			}
			response := cvBRequest(t, f, http.MethodPost, "/api/issues/"+issue.ID+"/dispatch", map[string]bool{"rerun": true}, true)
			if response.Code < 400 || len(f.s.Runs()) != 1 {
				t.Fatal("invalid binding did not reject without another run", response.Code, response.Body.String())
			}
			if !strings.Contains(run.Nodes["consume-original"].Output, "下一节点收到当前运行原件") {
				t.Fatal("consumer did not execute")
			}
		})
	}
}
