package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	lfRuntime "agentflow/internal/runtime"
)

func bundleCanonicalJSON(value any) []byte {
	body, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return body
}

// Keep the bundle's real script, output contracts and approval path. Model
// producers are represented by their durable outputs so no model is invoked.
func configuredBundleProduct(t *testing.T, ui bool) (*Engine, domain.Run) {
	t.Helper()
	s, err := openPrivateExecutionTestStore()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if image := os.Getenv("LOOPFORGE_TEST_CONFIGURED_IMAGE"); image != "" {
		if err := s.PutSandbox(domain.SandboxProfile{ID: "test-native", ProjectID: "platform", Name: "Configured Linux fixture", Driver: domain.SandboxDriverDocker, NetworkDisabled: true, Dockerfile: &domain.SandboxDockerfile{Content: "FROM " + image + "\n"}}); err != nil {
			t.Fatal(err)
		}
	}
	e := New(s, lfRuntime.NewManagerWithLimit(t.TempDir(), 1))
	e.ConfigureExecution("bundle-review", "isolated", time.Minute, true)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = e.Drain(ctx)
		for _, run := range s.Runs() {
			if err := e.sandboxes.DestroyRun(run.ID); err != nil {
				t.Errorf("remove test sandbox %s: %v", run.ID, err)
			}
		}
	})
	if err = s.PutIssue(domain.Issue{ID: "bundle-issue", ProjectID: "platform", Title: "产品原件与用例交接"}); err != nil {
		t.Fatal(err)
	}
	issue, _ := s.Issue("bundle-issue")
	project, _ := s.Project("platform")
	w, err := repo.ReleasedDualRepoWorkflow("generic-dualrepo-product")
	if err != nil {
		t.Fatal(err)
	}
	w.ID, w.ProjectID, w.Generic, w.Shared, w.BuiltinOrigin = "bundle-product", "platform", false, false, nil
	w.Disabled, w.Status, w.SandboxProfileID, w.AutoSelectSandbox = false, "published", "test-native", false
	r := domain.Run{ID: fmt.Sprintf("bundle-product-%d", time.Now().UnixNano()), WorkflowID: w.ID, Status: "running", ExecutionContext: domain.TelemetryContext{ProjectID: project.ID, IssueID: issue.ID, IssueNumber: issue.Number, ResponsibleUserID: 1, DeliveryMode: workspaceDeliveryMode}, Nodes: map[string]*domain.NodeRun{}}
	for i := range w.Nodes {
		n := &w.Nodes[i]
		if n.Type == "agent" {
			n.Type, n.AgentID, n.ScriptLanguage, n.Script, n.WorkspaceExecution = "script", "", "shell", "true", nil
			n.PrototypeArtifact = ""
		}
		if n.Type == "approval" {
			n.Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}
		}
		r.Nodes[n.ID] = &domain.NodeRun{NodeID: n.ID, Status: "succeeded", Attempt: 1}
	}
	for _, id := range []string{"product-validate", "product-approval", "stage-handoff"} {
		r.Nodes[id].Status, r.Nodes[id].Attempt = "pending", 0
	}
	r.WorkflowSnapshot = w
	key := fmt.Sprintf("%s-%d", strings.ToUpper(project.Key), issue.Number)
	flow := map[string]any{"flowId": "bundle-flow", "issueKey": key, "workspaceRunId": r.ID, "deliveryMode": workspaceDeliveryMode}
	product := map[string]any{"flowId": "bundle-flow", "status": "ready", "acceptance": []any{map[string]any{"id": "A1", "text": "查看库存"}}}
	prd := []byte("# 库存产品\n查看库存及其数量。\n")
	productBytes, _ := json.Marshal(product)
	view := map[string]any{"flowId": "bundle-flow", "status": "ready", "uiRequired": ui, "reason": "仅接口功能", "productDigest": sha256Hex(prd), "productEvidenceSha256": sha256Hex(productBytes), "identity": map[string]any{"sourceRunId": r.ID, "workspaceRunId": r.ID, "issueKey": key}}
	add := func(node, name string, data []byte) {
		for _, contract := range reviewNode(w, node).ArtifactOutputs {
			if contract.Name == name {
				r.Artifacts = append(r.Artifacts, newArtifact(r.ID, node, 1, name, contract.Path, contract.MediaType, data))
				return
			}
		}
		t.Fatalf("missing bundle output %s/%s", node, name)
	}
	flowBytes, _ := json.Marshal(flow)
	add("start", "flow", flowBytes)
	add("product-stage", "product", prd)
	add("product-stage", "product-evidence", productBytes)
	if ui {
		html := []byte("<!doctype html><html><body><button>库存</button></body></html>")
		view["prototype"] = map[string]any{"sha256": sha256Hex(html), "generation": 2}
		view["verification"] = map[string]any{"browser": map[string]any{"prototypeSha256": sha256Hex(html), "generation": 2}}
		add("ui", "prototype", html)
	}
	viewBytes, _ := json.Marshal(view)
	add("ui", "ui-evidence", viewBytes)
	if err = s.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	if _, err = s.PublishWorkflow(w.ID); err != nil {
		t.Fatal(err)
	}
	r = leaseRunnerDispatch(t, e, r)
	return e, r
}

func runBundleNode(t *testing.T, e *Engine, run domain.Run, id, status string) domain.Run {
	t.Helper()
	e.executeNode(t.Context(), run.ID, run.WorkflowSnapshot, reviewNode(run.WorkflowSnapshot, id))
	view, _ := e.repo.RunProgress(run.ID)
	if view.Nodes[id].Status != status {
		t.Fatalf("%s: %+v", id, view.Nodes[id])
	}
	return view
}

func approveBundle(t *testing.T, e *Engine, run domain.Run, gate string) domain.Run {
	t.Helper()
	run = runBundleNode(t, e, run, gate, "waiting_approval")
	batch := run.Nodes[reviewNode(run.WorkflowSnapshot, gate).ReviewSource].ReviewBatch
	expected := NodeExpectation{NodeID: gate, Status: "waiting_approval", Attempt: run.Nodes[gate].Attempt, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: slices.Clone(batch.Files)}}
	e.executeRuns = false
	if err := e.ApproveBy(1, run.ID, gate, "", expected); err != nil {
		t.Fatal(err)
	}
	run, _ = e.repo.RunProgress(run.ID)
	e.executeRuns = true
	return leaseRunnerDispatch(t, e, run)
}

func TestConfiguredBundleProductOriginalsAndConsumer(t *testing.T) {
	for _, withUI := range []bool{false, true} {
		t.Run(fmt.Sprint("ui=", withUI), func(t *testing.T) {
			e, run := configuredBundleProduct(t, withUI)
			run = runBundleNode(t, e, run, "product-validate", "succeeded")
			run = approveBundle(t, e, run, "product-approval")
			if got := len(ConfiguredReviewFiles(run, "product-approval")); got != 1+map[bool]int{true: 1}[withUI] {
				t.Fatal("private evidence entered visible documents", got)
			}
			run = runBundleNode(t, e, run, "stage-handoff", "succeeded")
			run.Status = "succeeded"
			if err := e.repo.PutRun(run); err != nil {
				t.Fatal(err)
			}
			consumer, err := repo.ReleasedDualRepoWorkflow("generic-dualrepo-cases")
			if err != nil {
				t.Fatal(err)
			}
			consumer.ID, consumer.ProjectID = "bundle-cases", "platform"
			consumer.Inputs[0].WorkflowID = run.WorkflowID
			bindings, err := e.resolveWorkflowInputs(t.Context(), consumer, run.ExecutionContext)
			if err != nil || len(bindings) != 1 || len(bindings[0].Files) != 4+map[bool]int{true: 1}[withUI] || bindings[0].ReviewDigest == "" {
				t.Fatalf("approved original transfer: %+v %v", bindings, err)
			}
			runConfiguredBundleCases(t, e, consumer, run.ExecutionContext)
		})
	}
}

func runConfiguredBundleCases(t *testing.T, e *Engine, w domain.WorkflowDefinition, ec domain.TelemetryContext) domain.Run {
	t.Helper()
	w.Generic, w.Shared, w.BuiltinOrigin, w.Disabled = false, false, nil, false
	w.Status, w.SandboxProfileID, w.AutoSelectSandbox = "published", "test-native", false
	for i := range w.Nodes {
		n := &w.Nodes[i]
		if n.ID == "testplan" {
			n.Type, n.AgentID, n.ScriptLanguage = "script", "", "python"
			n.Script = "import json,hashlib,os\nfrom pathlib import Path\nr=Path('.loopforge-delivery')\np=r/'draft/testplan';p.mkdir(parents=True,exist_ok=True)\nf=json.loads((r/'flow.json').read_bytes())\ninputs={x['name']:Path(x['path']) for x in json.loads(os.environ['AGENTFLOW_INPUTS_JSON'])['product']}\nq={'status':'ready','flowId':f['flowId'],'productDigest':hashlib.sha256(inputs['product.md'].read_bytes()).hexdigest(),'cases':[{'id':'C1','acceptanceId':'A1','steps':['查看库存'],'expected':'显示数量'}],'requiredCaseIds':['C1']}\n(p/'测试用例.md').write_text('# 测试用例\\n查看库存')\n(p/'evidence.json').write_text(json.dumps(q))\n"
			n.WorkspaceExecution = nil
		}
		if n.Type == "approval" {
			n.Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}
		}
	}
	if err := e.repo.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.PublishWorkflow(w.ID); err != nil {
		t.Fatal(err)
	}
	started, err := e.StartWithExecutionContext(w.ID, "沿用已批准的产品原件", domain.RepositoryContext{}, ec)
	if err != nil {
		t.Fatal(err)
	}
	var run domain.Run
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		run, _ = e.repo.RunProgress(started.ID)
		if run.Nodes["test-plan-approval"].Status == "waiting_approval" || run.Status == "failed" {
			break
		}
	}
	if run.Nodes["test-plan-approval"].Status != "waiting_approval" {
		for id, node := range run.Nodes {
			t.Log(id, node.Status, node.Error, node.Output)
		}
		t.Fatal("real configured cases did not reach review")
	}
	if len(run.ExecutionContext.WorkflowInputs) != 1 || run.Nodes["cases-validate"].Status != "succeeded" || len(ConfiguredReviewFiles(run, "test-plan-approval")) != 1 {
		t.Fatal("cases did not consume and review exact input originals")
	}
	batch := run.Nodes["cases-validate"].ReviewBatch
	if err = e.ApproveBy(1, run.ID, "test-plan-approval", "", NodeExpectation{NodeID: "test-plan-approval", Status: "waiting_approval", Attempt: 1, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, e.repo, run.ID, "succeeded")
	run, _ = e.repo.RunProgress(run.ID)
	return run
}

func TestConfiguredBundleRejectsWrongPrototypeGeneration(t *testing.T) {
	e, run := configuredBundleProduct(t, true)
	for i := range run.Artifacts {
		if run.Artifacts[i].Name != "ui-evidence" {
			continue
		}
		var view map[string]any
		_ = json.Unmarshal([]byte(run.Artifacts[i].Content), &view)
		view["verification"].(map[string]any)["browser"].(map[string]any)["generation"] = 1
		body, _ := json.Marshal(view)
		a := run.Artifacts[i]
		run.Artifacts[i] = newArtifact(run.ID, a.NodeID, a.Attempt, a.Name, a.Path, a.MediaType, body)
	}
	if err := e.repo.PutRun(run); err != nil {
		t.Fatal(err)
	}
	run = runBundleNode(t, e, run, "product-validate", "failed")
	if run.Nodes["product-approval"].Status != "pending" {
		t.Fatal("failed originals reached approval")
	}
}

func TestConfiguredBundleTechnicalValidatesOwnOriginals(t *testing.T) {
	for _, broken := range []bool{false, true} {
		t.Run(fmt.Sprint("wrong-database=", broken), func(t *testing.T) {
			e, source := configuredBundleProduct(t, false)
			source = runBundleNode(t, e, source, "product-validate", "succeeded")
			source = approveBundle(t, e, source, "product-approval")
			source.Status = "succeeded"
			if err := e.repo.PutRun(source); err != nil {
				t.Fatal(err)
			}
			w, err := repo.ReleasedDualRepoWorkflow("generic-dualrepo-architecture")
			if err != nil {
				t.Fatal(err)
			}
			w.ID, w.ProjectID, w.Generic, w.Shared, w.BuiltinOrigin = "bundle-technical", "platform", false, false, nil
			w.SandboxProfileID, w.AutoSelectSandbox = "test-native", false
			w.Inputs[0].WorkflowID = source.WorkflowID
			w = domain.WorkspaceWorkflow(w)
			run := domain.Run{ID: "bundle-technical-run", WorkflowID: w.ID, WorkflowSnapshot: w, Status: "running", ExecutionContext: source.ExecutionContext, Nodes: map[string]*domain.NodeRun{}}
			bindings, err := e.resolveWorkflowInputs(t.Context(), w, run.ExecutionContext)
			if err != nil {
				t.Fatal(err)
			}
			run.ExecutionContext.WorkflowInputs = bindings
			seedWorkflowInputs(&run)
			for i := range w.Nodes {
				n := &w.Nodes[i]
				if n.Type == "agent" {
					n.Type, n.AgentID, n.ScriptLanguage, n.Script = "script", "", "shell", "true"
				}
				if n.Type == "approval" {
					n.Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}
				}
				run.Nodes[n.ID] = &domain.NodeRun{NodeID: n.ID, Status: "succeeded", Attempt: 1}
			}
			for _, id := range []string{"technical-validate", "technical-approval", "stage-handoff"} {
				run.Nodes[id].Status, run.Nodes[id].Attempt = "pending", 0
			}
			run.WorkflowSnapshot = w
			productDigest := ""
			for _, a := range source.Artifacts {
				if a.Name == "product" {
					productDigest = a.SHA256
				}
			}
			db := map[string]any{"flowId": "bundle-flow", "status": "ready", "productDigest": productDigest, "changesRequired": false, "reason": "无数据库", "design": "不适用"}
			doc := "# 表设计\n本需求没有数据库。\n"
			technical := workspaceTechnicalFixture()
			technical["flowId"], technical["status"], technical["productDigest"] = "bundle-flow", "ready", productDigest
			technical["databaseDigest"] = sha256Hex(bundleCanonicalJSON(map[string]any{"evidence": db, "documents": map[string]any{"database-design": doc}}))
			technical["acceptanceServices"] = map[string]any{"A1": []string{"web"}}
			if broken {
				technical["databaseDigest"] = strings.Repeat("0", 64)
			}
			payloads := map[string]map[string][]byte{"database": {"database-design": []byte(doc), "database-evidence": bundleCanonicalJSON(db)}, "technical": {"technical-design": []byte("# 技术方案\n工作区实现。\n"), "technical-evidence": bundleCanonicalJSON(technical)}}
			for node, files := range payloads {
				for name, body := range files {
					for _, contract := range reviewNode(w, node).ArtifactOutputs {
						if contract.Name == name {
							run.Artifacts = append(run.Artifacts, newArtifact(run.ID, node, 1, name, contract.Path, contract.MediaType, body))
						}
					}
				}
			}
			run = leaseRunnerDispatch(t, e, run)
			if broken {
				failed := runBundleNode(t, e, run, "technical-validate", "failed")
				if !strings.Contains(failed.Nodes["technical-validate"].Output, "表设计版本不一致") {
					t.Fatal("rejected for an unrelated reason", failed.Nodes["technical-validate"].Error, failed.Nodes["technical-validate"].Output)
				}
				return
			}
			run = runBundleNode(t, e, run, "technical-validate", "succeeded")
			run = approveBundle(t, e, run, "technical-approval")
			if len(ConfiguredReviewFiles(run, "technical-approval")) != 1 {
				t.Fatal("internal database and scope evidence became visible")
			}
		})
	}
}
