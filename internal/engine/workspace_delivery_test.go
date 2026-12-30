package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	lfRuntime "agentflow/internal/runtime"
)

// Legacy archive regression fixture; runtime scripts live in workflow configuration.
//
//go:embed testdata/workspace_delivery.py
var workspaceDeliveryPython string

func workspaceTechnicalFixture() map[string]any {
	return map[string]any{"deliveryMode": workspaceDeliveryMode, "repositories": []any{}, "deployables": []any{}, "missing": []any{},
		"workspace":      map[string]any{"root": "app", "sourcePaths": []any{"src", "assets", "build.py", "test.py", "run.sh"}},
		"services":       []any{map[string]any{"id": "web", "kind": "frontend", "changeRequired": true, "path": ".", "deployableIds": []any{}, "buildCommand": "python3 build.py", "testCommand": "python3 test.py"}},
		"deliveryPolicy": map[string]any{"scope": "workspace"}}
}

func TestWorkspaceTechnicalModeCannotRelaxGitEvidence(t *testing.T) {
	if err := validateTechnicalEvidenceForMode(workspaceTechnicalFixture(), workspaceDeliveryMode); err != nil {
		t.Fatal(err)
	}
	if err := validateTechnicalEvidence(workspaceTechnicalFixture()); err == nil {
		t.Fatal("workspace evidence bypassed Git schema")
	}
	for _, name := range []string{"repositories", "missing-allowlist", "outside", "missing-test", "repo-service", "git-scope", "private-allowlist", "cache-allowlist"} {
		t.Run(name, func(t *testing.T) {
			v := workspaceTechnicalFixture()
			switch name {
			case "repositories":
				v["repositories"] = []any{map[string]any{"id": "pretend"}}
			case "missing-allowlist":
				v["workspace"] = map[string]any{"root": "app"}
			case "outside":
				v["workspace"].(map[string]any)["sourcePaths"] = []any{"../other"}
			case "missing-test":
				delete(v["services"].([]any)[0].(map[string]any), "testCommand")
			case "repo-service":
				v["services"].([]any)[0].(map[string]any)["repoId"] = "real-repo"
			case "git-scope":
				v["deliveryPolicy"].(map[string]any)["scope"] = "code_only"
			case "private-allowlist":
				v["workspace"].(map[string]any)["sourcePaths"] = []any{"src/.env"}
			case "cache-allowlist":
				v["workspace"].(map[string]any)["sourcePaths"] = []any{"node_modules"}
			}
			if validateTechnicalEvidenceForMode(v, workspaceDeliveryMode) == nil {
				t.Fatal("invalid workspace plan accepted")
			}
		})
	}
}

func TestWorkspaceModeIsAdmissionOwnedAndKeepsExistingCopies(t *testing.T) {
	f, root, _ := sevenGraphRunnerFixture(t)
	w, _ := f.s.Workflow(root)
	w.Nodes[0].WorkspaceExecution.Script += "\nprint('CUSTOM-START-RETAINED')\n"
	if err := f.s.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	r, err := f.e.StartWithRepositories(t.Context(), root, "isolated", nil, f.ec)
	if err != nil {
		t.Fatal(err)
	}
	if r.ExecutionContext.DeliveryMode != workspaceDeliveryMode || !strings.Contains(r.WorkflowSnapshot.Nodes[0].Script, "CUSTOM-START-RETAINED") || !strings.Contains(r.WorkflowSnapshot.Nodes[0].Script, "_ws_init()") {
		t.Fatal("existing customized start was not adapted in snapshot")
	}
	stored, _ := f.s.Workflow(root)
	if stored.Nodes[0].WorkspaceExecution.Script != w.Nodes[0].WorkspaceExecution.Script || stored.ID != root {
		t.Fatal("catalog copy was modified")
	}
	p, _ := f.s.Project(f.ec.ProjectID)
	p.DefaultRepositoryID = "configured-but-invalid"
	if err = f.s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	ec := f.ec
	ec.DeliveryMode = workspaceDeliveryMode
	if err = f.e.BindWorkflowRepositoryMode(w, nil, &ec); err == nil {
		t.Fatal("configured repository silently degraded")
	}
	ec.DeliveryMode = workspaceDeliveryMode
	if err = f.e.BindWorkflowRepositoryMode(w, []domain.RepositoryContext{{RepositoryID: "bad", CloneURL: "invalid"}}, &ec); err != nil || ec.DeliveryMode != gitDeliveryMode {
		t.Fatal("invalid/unauthorized repository selected workspace mode", err)
	}
}

func TestWorkspaceRefreshKeepsAdmittedAdapterAndApprovals(t *testing.T) {
	f, root, product := sevenGraphRunnerFixture(t)
	for _, id := range []string{root, product} {
		w, _ := f.s.Workflow(id)
		for i := range w.Nodes {
			if w.Nodes[i].Type == "approval" {
				w.Nodes[i].Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}
			}
		}
		if err := f.s.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
		r, err := f.e.StartWithRepositories(t.Context(), id, "isolated snapshot refresh", nil, f.ec)
		if err != nil {
			t.Fatal(err)
		}
		r.Status = "failed"
		if err = f.s.PutRun(r); err != nil {
			t.Fatal(err)
		}
		w, _ = f.s.Workflow(id)
		w.Name += " renamed"
		if err = f.s.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
		if err = f.e.RefreshRunSOP(r.ID); err != nil {
			t.Fatal(err)
		}
		got, _ := f.s.RunState(r.ID)
		if got.ExecutionContext.DeliveryMode != workspaceDeliveryMode || !strings.Contains(got.WorkflowSnapshot.Nodes[0].Script, "_ws_init()") {
			t.Fatal("refresh replaced the workspace snapshot with Git scripts")
		}
		for _, n := range got.WorkflowSnapshot.Nodes {
			if n.Type == "approval" && (n.Approvers == nil || !n.Approvers.Allows(f.ec.ResponsibleUserID, domain.Project{}, f.ec.ResponsibleUserID)) {
				t.Fatal("refresh lost responsible-only human review")
			}
		}
		stored, _ := f.s.Workflow(id)
		if strings.Contains(stored.Nodes[0].Script, "_ws_init()") {
			t.Fatal("refresh wrote its workspace adapter into the project definition")
		}
	}
}

func TestWorkspaceApprovedProductTechnicalAndCasesRemainMandatory(t *testing.T) {
	e, product := stageProduct(t)
	technical := stageSample(t, e, product, true, false)
	cases := stageSample(t, e, product, false, false)
	product.ID = "workspace-product"
	product.ExecutionContext.DeliveryMode = workspaceDeliveryMode
	for i := range product.Artifacts {
		a := &product.Artifacts[i]
		if a.Name == "flow" && a.Attempt == product.Nodes["start"].Attempt {
			var value map[string]any
			_ = json.Unmarshal([]byte(a.Content), &value)
			value["deliveryMode"] = workspaceDeliveryMode
			value["workspaceRunId"] = product.ID
			setArtifactBody(a, canonicalJSON(value))
		}
		if a.Name == "ui-evidence" && a.Attempt == product.Nodes["ui"].Attempt {
			var value map[string]any
			_ = json.Unmarshal([]byte(a.Content), &value)
			identity := value["identity"].(map[string]any)
			identity["sourceRunId"], identity["workspaceRunId"] = product.ID, product.ID
			setArtifactBody(a, canonicalJSON(value))
		}
		*a = newArtifact(product.ID, a.NodeID, a.Attempt, a.Name, a.Path, a.MediaType, []byte(a.Content))
	}
	files, err := e.verifiedOriginals(product)
	if err != nil {
		t.Fatal(err)
	}
	product.Nodes[productCheck].ReviewBatch = originalBatch(product, files)
	product.Nodes[productCheck].ReviewBatch.Accepted = true
	if err = e.repo.PutRun(product); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*domain.Run{&technical, &cases} {
		r.ID = "workspace-" + r.ID
		r.ExecutionContext.DeliveryMode = workspaceDeliveryMode
		r.ExecutionContext.ProductRunID = product.ID
		r.ExecutionContext.ProductReviewDigest = product.Nodes[productCheck].ReviewBatch.Digest
		inputs, err := e.approvedProductInputs(r.WorkflowSnapshot, &r.ExecutionContext)
		if err != nil {
			t.Fatal(err)
		}
		kept := r.Artifacts[:0]
		for _, a := range r.Artifacts {
			if a.NodeID != deliveryInputNode {
				kept = append(kept, newArtifact(r.ID, a.NodeID, a.Attempt, a.Name, a.Path, a.MediaType, []byte(a.Content)))
			}
		}
		r.Artifacts = kept
		for _, a := range inputs {
			r.Artifacts = append(r.Artifacts, newArtifact(r.ID, deliveryInputNode, 0, a.Name, a.Path, a.MediaType, []byte(a.Content)))
		}
		source, gate := "testplan", caseGate
		if r.ID == technical.ID {
			source, gate = "technical", technicalGate
			for i := range r.Artifacts {
				a := &r.Artifacts[i]
				if a.Name != "technical-evidence" {
					continue
				}
				var value map[string]any
				_ = json.Unmarshal([]byte(a.Content), &value)
				for k, v := range workspaceTechnicalFixture() {
					value[k] = v
				}
				value["acceptanceServices"] = map[string]any{"A1": []string{"web"}, "A2": []string{"web"}}
				setArtifactBody(a, canonicalJSON(value))
			}
		}
		_, batch, _, err := stageOriginalReceipt(*r, gate)
		if err != nil {
			t.Fatal(err)
		}
		batch.Accepted = true
		r.Nodes[source].ReviewBatch = batch
		r.Nodes[gate].Status, r.Status = "succeeded", "succeeded"
		if err = e.repo.PutRun(*r); err != nil {
			t.Fatal(err)
		}
	}
	w := domain.WorkflowDefinition{ID: "workspace-dev-admission", ProjectID: "platform", Status: "published", Tags: []string{"approved-technical-v1:" + technical.WorkflowID}}
	ec := product.ExecutionContext
	ec.TechnicalRunID, ec.TechnicalReviewDigest = technical.ID, technical.Nodes["technical"].ReviewBatch.Digest
	inputs, err := e.ApprovedProductInputs(w, &ec)
	if err != nil {
		t.Fatal("approved workspace originals rejected", err)
	}
	r := domain.Run{ID: "workspace-original-consumer", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: ec}
	for _, a := range inputs {
		r.Artifacts = append(r.Artifacts, newArtifact(r.ID, deliveryInputNode, 0, a.Name, a.Path, a.MediaType, []byte(a.Content)))
	}
	if err = e.checkProductInputs(r); err != nil {
		t.Fatal("pinned workspace originals rejected", err)
	}
	for _, scenario := range []string{"other-mode", "other-technical-digest", "unapproved-product", "unapproved-technical"} {
		t.Run(scenario, func(t *testing.T) {
			selected := ec
			switch scenario {
			case "other-mode":
				selected.DeliveryMode = gitDeliveryMode
			case "other-technical-digest":
				selected.TechnicalReviewDigest = strings.Repeat("f", 64)
			case "unapproved-product":
				product.Nodes[productCheck].ReviewBatch.Accepted = false
				if err := e.repo.PutRun(product); err != nil {
					t.Fatal(err)
				}
				defer func() { product.Nodes[productCheck].ReviewBatch.Accepted = true; _ = e.repo.PutRun(product) }()
			case "unapproved-technical":
				technical.Nodes["technical"].ReviewBatch.Accepted = false
				if err := e.repo.PutRun(technical); err != nil {
					t.Fatal(err)
				}
				defer func() { technical.Nodes["technical"].ReviewBatch.Accepted = true; _ = e.repo.PutRun(technical) }()
			}
			if _, err := e.ApprovedProductInputs(w, &selected); err == nil {
				t.Fatal("invalid workspace originals accepted")
			}
		})
	}
	if _, _, err := approvedCases(cases); err != nil {
		t.Fatal("existing case approval changed", err)
	}
}

func TestWorkspaceQASelectionPinsExactSuccessfulSource(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err = s.InstallDualRepoTemplates(); err != nil {
		t.Fatal(err)
	}
	root, err := s.CopyDualRepoTemplates("qa-pinned", "QA exact source", "", "platform")
	if err != nil {
		t.Fatal(err)
	}
	w, _ := s.Workflow(root.ID + "-delivery")
	qw, _ := s.Workflow(root.ID + "-testing")
	ec := domain.TelemetryContext{ProjectID: "platform", IssueID: "same-issue", ResponsibleUserID: 1, DeliveryMode: workspaceDeliveryMode, DevelopmentRunID: "development", TechnicalRunID: "technical", TechnicalReviewDigest: strings.Repeat("a", 64), ProductRunID: "product", ProductReviewDigest: strings.Repeat("b", 64), CasesRunID: "cases", CasesReviewDigest: strings.Repeat("c", 64)}
	identity := map[string]any{"flowId": "F", "baseId": ec.TechnicalRunID, "planDigest": ec.TechnicalReviewDigest, "roundId": "12345678-1234-4234-8234-123456789abc", "sourceDigest": strings.Repeat("d", 64), "deliveryMode": workspaceDeliveryMode}
	build := newArtifact("development", "package-test", 1, "test-packages", ".loopforge-delivery/test-packages.json", "application/json", canonicalJSON(identity))
	ec.TestPackagesArtifactID = build.ID
	qa := domain.Run{ID: "qa-first", WorkflowID: qw.ID, WorkflowSnapshot: qw, ExecutionContext: ec, Status: "succeeded", Nodes: map[string]*domain.NodeRun{}}
	for _, spec := range []struct{ node, name, path, media string }{
		{"qa-prepare", "qa-checkout", ".loopforge-delivery/qa-checkout.json", "application/json"},
		{"qa-route", "qa-routing", ".loopforge-delivery/qa-routing.json", "application/json"},
		{"qa-execute", "acceptance-runtime", ".loopforge-delivery/acceptance-runtime.json", "application/json"},
		{"qa-execute", "restore-runtime", ".loopforge-delivery/restore-runtime.py", "text/x-python"},
	} {
		qa.Nodes[spec.node] = &domain.NodeRun{NodeID: spec.node, Status: "succeeded", Attempt: 1}
		body := []byte("print('isolated restore fixture')\n")
		if spec.media == "application/json" {
			value := map[string]any{}
			for k, v := range identity {
				value[k] = v
			}
			value["readyForDelivery"] = true
			body = canonicalJSON(value)
		}
		qa.Artifacts = append(qa.Artifacts, newArtifact(qa.ID, spec.node, 1, spec.name, spec.path, spec.media, body))
	}
	if err = s.PutRun(qa); err != nil {
		t.Fatal(err)
	}
	e := New(s, nil)
	selected := ec
	if files, err := e.workspaceQAInputs(w, &selected, build); err != nil || len(files) != 4 || selected.WorkspaceQARunID != qa.ID {
		t.Fatal("unique successful QA not selected", err)
	}
	for _, marker := range []string{"parent-run", "parent-node", "orphan-child"} {
		t.Run(marker, func(t *testing.T) {
			var child domain.Run
			raw, _ := json.Marshal(qa)
			_ = json.Unmarshal(raw, &child)
			child.ID = "qa-residual-" + marker
			if marker != "parent-node" {
				child.ExecutionContext.ParentRunID = "missing-prior-parent"
			}
			if marker != "parent-run" {
				child.ExecutionContext.ParentNodeID = "testing"
			}
			for i, a := range child.Artifacts {
				child.Artifacts[i] = newArtifact(child.ID, a.NodeID, a.Attempt, a.Name, a.Path, a.MediaType, []byte(a.Content))
			}
			if err := s.PutRun(child); err != nil {
				t.Fatal(err)
			}
			ctx := ec
			if _, err := e.workspaceQAInputs(w, &ctx, build); err != nil || ctx.WorkspaceQARunID != qa.ID {
				t.Error("standalone delivery did not ignore a child QA:", err)
			}
			ctx = ec
			ctx.WorkspaceQARunID = child.ID
			if _, err := e.workspaceQAInputs(w, &ctx, build); err == nil {
				t.Error("explicit pin accepted a child/orphan QA as standalone")
			}
			qa.Status = "failed"
			if err := s.PutRun(qa); err != nil {
				t.Fatal(err)
			}
			ctx = ec
			if _, err := e.workspaceQAInputs(w, &ctx, build); err == nil {
				t.Error("child-only QA was accepted by standalone delivery")
			}
			qa.Status = "succeeded"
			if err := s.PutRun(qa); err != nil {
				t.Fatal(err)
			}
		})
	}
	second := qa
	second.ID, second.Artifacts = "qa-second", nil
	for _, a := range qa.Artifacts {
		second.Artifacts = append(second.Artifacts, newArtifact(second.ID, a.NodeID, a.Attempt, a.Name, a.Path, a.MediaType, []byte(a.Content)))
	}
	if err = s.PutRun(second); err != nil {
		t.Fatal(err)
	}
	if _, err := e.workspaceQAInputs(w, &selected, build); err != nil {
		t.Fatal("later QA changed frozen source", err)
	}
	blank := ec
	if _, err := e.workspaceQAInputs(w, &blank, build); err == nil {
		t.Fatal("ambiguous QA guessed")
	}
	for _, scenario := range []string{"exact-parent", "wrong-child", "wrong-parent-project", "wrong-parent-workflow", "wrong-parent-responsible", "wrong-parent-mode", "unfinished-testing"} {
		t.Run(scenario, func(t *testing.T) {
			parentID := "parent-" + scenario
			parentContext := ec
			parentContext.WorkspaceRunID = parentID
			parent := domain.Run{ID: parentID, WorkflowID: root.ID, WorkflowSnapshot: root, ExecutionContext: parentContext, Status: "waiting", Nodes: map[string]*domain.NodeRun{
				"testing":  {NodeID: "testing", Status: "succeeded", Attempt: 2, ChildRunID: qa.ID + "-" + scenario},
				"delivery": {NodeID: "delivery", Status: "pending"},
			}}
			var child domain.Run
			raw, _ := json.Marshal(qa)
			_ = json.Unmarshal(raw, &child)
			child.ID = parent.Nodes["testing"].ChildRunID
			child.ExecutionContext.ParentRunID, child.ExecutionContext.ParentNodeID, child.ExecutionContext.WorkspaceRunID = parentID, "testing", parentID
			for i, a := range child.Artifacts {
				child.Artifacts[i] = newArtifact(child.ID, a.NodeID, a.Attempt, a.Name, a.Path, a.MediaType, []byte(a.Content))
			}
			ctx := parentContext
			ctx.ParentRunID, ctx.ParentNodeID = parentID, "delivery"
			switch scenario {
			case "wrong-child":
				parent.Nodes["testing"].ChildRunID = second.ID
			case "wrong-parent-project":
				parent.ExecutionContext.ProjectID = "other"
			case "wrong-parent-workflow":
				parent.WorkflowID = "other-root"
			case "wrong-parent-responsible":
				parent.ExecutionContext.ResponsibleUserID = 2
			case "wrong-parent-mode":
				parent.ExecutionContext.DeliveryMode = gitDeliveryMode
			case "unfinished-testing":
				parent.Nodes["testing"].Status = "failed"
			}
			for _, run := range []domain.Run{parent, child} {
				if err := s.PutRun(run); err != nil {
					t.Fatal(err)
				}
			}
			_, err := e.workspaceQAInputs(w, &ctx, build)
			if scenario == "exact-parent" {
				if err != nil || ctx.WorkspaceQARunID != child.ID {
					t.Fatal("exact parent selected a different QA child:", err)
				}
			} else if err == nil {
				t.Fatal("invalid parent chain was accepted")
			}
		})
	}
	for _, scenario := range []string{"other-issue", "other-build", "other-review", "stale-output", "missing-runtime", "wrong-source", "other-round"} {
		t.Run(scenario, func(t *testing.T) {
			var bad domain.Run
			raw, _ := json.Marshal(qa)
			_ = json.Unmarshal(raw, &bad)
			ctx := selected
			switch scenario {
			case "other-issue":
				bad.ExecutionContext.IssueID = "other"
			case "other-build":
				bad.ExecutionContext.TestPackagesArtifactID = "other"
			case "other-review":
				bad.ExecutionContext.CasesReviewDigest = "other"
			case "stale-output":
				bad.Nodes["qa-execute"].Attempt++
			case "missing-runtime":
				bad.Artifacts = bad.Artifacts[:2]
			case "wrong-source":
				ctx.WorkspaceQARunID = "missing"
			case "other-round":
				var value map[string]any
				_ = json.Unmarshal([]byte(bad.Artifacts[2].Content), &value)
				value["roundId"] = "other"
				setArtifactBody(&bad.Artifacts[2], canonicalJSON(value))
			}
			bad.ID = "qa-case-" + scenario
			if scenario != "wrong-source" {
				ctx.WorkspaceQARunID = bad.ID
			}
			for i, a := range bad.Artifacts {
				bad.Artifacts[i] = newArtifact(bad.ID, a.NodeID, a.Attempt, a.Name, a.Path, a.MediaType, []byte(a.Content))
			}
			if err := s.PutRun(bad); err != nil {
				t.Fatal(err)
			}
			if _, err := e.workspaceQAInputs(w, &ctx, build); err == nil {
				t.Fatal("untrusted QA source accepted")
			}
		})
	}
}

type workspaceScriptFixture struct {
	e     *Engine
	run   domain.Run
	root  string
	write func(string, []byte)
	exec  func(string) ([]byte, error)
}

func newWorkspaceScriptFixture(t *testing.T, large bool) workspaceScriptFixture {
	t.Helper()
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	w, err := repo.ReleasedDualRepoWorkflow("generic-dualrepo-development")
	if err != nil {
		t.Fatal(err)
	}
	w.ID, w.ProjectID, w.BuiltinOrigin.Group = "workspace-development", "platform", "workspace-root"
	ec := domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1, DeliveryMode: workspaceDeliveryMode}
	w, err = adaptWorkspaceDelivery(w, ec)
	if err != nil {
		t.Fatal(err)
	}
	r := domain.Run{ID: "lab", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: ec, Nodes: map[string]*domain.NodeRun{}}
	for _, n := range w.Nodes {
		r.Nodes[n.ID] = &domain.NodeRun{NodeID: n.ID, Status: "succeeded", Attempt: 1}
	}
	root := t.TempDir()
	write := func(name string, body []byte) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	jsonFile := func(name string, v any) { raw, _ := json.Marshal(v); write(name, raw) }
	input := ".agentflow/inputs/lab--delivery-input/"
	flow := map[string]any{"flowId": "F", "workspaceRunId": "lab", "issueKey": "Q-1", "deliveryMode": workspaceDeliveryMode}
	ref := map[string]string{"runId": "technical", "digest": strings.Repeat("b", 64)}
	identity := map[string]any{"flowId": "F", "baseId": "technical", "planDigest": ref["digest"], "roundId": "12345678-1234-4234-8234-123456789abc"}
	jsonFile(input+"flow.json", flow)
	jsonFile(".loopforge-delivery/flow.json", flow)
	jsonFile(input+"technical-reference.json", ref)
	jsonFile(input+"product-reference.json", map[string]string{"runId": "product", "digest": strings.Repeat("a", 64)})
	technical := workspaceTechnicalFixture()
	product := []byte("# 产品\n\n交付真实 BUILD-CHECK 页面。\n")
	productDigest := sha256Hex(product)
	database := map[string]any{"flowId": "F", "status": "ready", "productDigest": productDigest, "changesRequired": false, "reason": "无数据库", "design": "不适用"}
	databaseDoc := "# 表设计\n本需求没有数据库。\n"
	for k, v := range map[string]any{"flowId": "F", "status": "ready", "productDigest": productDigest, "databaseDigest": sha256Hex(canonicalJSON(map[string]any{"evidence": database, "documents": map[string]any{"database-design": databaseDoc}})), "acceptanceServices": map[string]any{"A1": []string{"web"}}} {
		technical[k] = v
	}
	write(input+"product.md", product)
	jsonFile(input+"product-evidence.json", map[string]any{"flowId": "F", "status": "ready", "acceptance": []any{map[string]any{"id": "A1", "description": "显示 BUILD-CHECK"}}})
	jsonFile(input+"ui-evidence.json", map[string]any{"flowId": "F", "productDigest": productDigest, "identity": map[string]any{"sourceRunId": "product"}, "uiRequired": false, "reason": "隔离测试只核已构建页面"})
	jsonFile(input+"database-evidence.json", database)
	write(input+"database-design.md", []byte(databaseDoc))
	write(input+"technical-design.md", []byte("# 技术方案\n使用已审 app 源码白名单及真实构建、测试与 HTTP。\n"))
	write(input+"test-plan.md", []byte("# 测试用例\nC1：实际 HTTP 响应应含 BUILD-CHECK。\n"))
	jsonFile(input+"test-plan-evidence.json", map[string]any{"flowId": "F", "status": "ready", "productDigest": productDigest, "requiredCaseIds": []string{"C1"}, "cases": []any{map[string]any{"id": "C1", "acceptanceId": "A1", "steps": []string{"请求真实已构建页面"}, "expected": "包含 BUILD-CHECK"}}})
	jsonFile(input+"cases-reference.json", productRef{"cases", strings.Repeat("c", 64)})
	jsonFile(input+"technical-evidence.json", technical)
	jsonFile(".agentflow/inputs/lab--development-ready/current.json", identity)
	jsonFile(".loopforge-delivery/current.json", identity)
	d := map[string]any{}
	for k, v := range identity {
		d[k] = v
	}
	d["scopeChangeRequired"], d["status"], d["summary"] = false, "passed", "隔离工作区真实构建测试"
	d["nacosConfig"] = map[string]any{"files": []any{}, "notes": "本隔离应用不使用Nacos"}
	jsonFile(".agentflow/inputs/lab--development-stage/development-evidence.json", d)
	write("app/src/index.html", []byte("<!doctype html><title>workspace</title><h1>BUILD-CHECK</h1>"))
	write("app/build.py", []byte("from pathlib import Path\nimport shutil\nPath('dist').mkdir(exist_ok=True)\nshutil.copyfile('src/index.html','dist/index.html')\nprint('REAL-BUILD')\n"))
	write("app/test.py", []byte("from pathlib import Path\nassert 'BUILD-CHECK' in Path('dist/index.html').read_text()\nassert Path('src/index.html').read_bytes()==Path('dist/index.html').read_bytes()\nprint('REAL-TEST')\n"))
	write("app/run.sh", []byte("#!/bin/sh\necho workspace\n"))
	if err = os.Chmod(filepath.Join(root, "app/run.sh"), 0751); err != nil {
		t.Fatal(err)
	}
	payload := []byte("binary\x00\xff")
	if large {
		payload = make([]byte, 24<<20)
		if _, err = rand.Read(payload); err != nil {
			t.Fatal(err)
		}
	}
	write("app/assets/payload.bin", payload)
	for _, name := range []string{"technical-evidence"} {
		raw, _ := json.Marshal(technical)
		r.Artifacts = append(r.Artifacts, newArtifact(r.ID, deliveryInputNode, 0, name, "delivery/"+name+".json", "application/json", raw))
	}
	e := New(s, nil)
	execute := func(id string) ([]byte, error) {
		n := reviewNode(w, id)
		command := "python3 -B -c " + shellSingleQuote(n.Script)
		command, err = e.guardDualRepoRepositories(r, id, command)
		if err != nil {
			return nil, err
		}
		command = e.bindScriptContext(r, id, bindExecutionTarget(command, executionTarget{Scope: domain.ExecutionScopeRun}))
		cmd := exec.Command("sh", "-c", command)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "AGENTFLOW_REQUIREMENT_KEY=Q-1", "PYTHONDONTWRITEBYTECODE=1")
		out, err := cmd.CombinedOutput()
		if err == nil {
			for _, contract := range n.ArtifactOutputs {
				p := filepath.Join(root, contract.Path)
				if body, readErr := os.ReadFile(p); readErr == nil {
					write(artifactInputRelPath(r, newArtifact(r.ID, n.ID, 1, contract.Name, contract.Path, contract.MediaType, nil)), body)
				}
			}
		}
		return out, err
	}
	return workspaceScriptFixture{e, r, root, write, execute}
}

func TestWorkspaceRunnerRequiresFormalArtifactTransfer(t *testing.T) {
	f, root, _ := sevenGraphRunnerFixture(t)
	if err := f.s.SetProjectRunnerPreference(1, f.ec.ProjectID, "seven-shared", ""); err != nil {
		t.Fatal(err)
	}
	runner, _ := f.s.Runner("seven-shared")
	runner.RunnerVersion = "0.12.9"
	if err := f.s.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	before := len(f.s.Runs())
	if _, err := f.e.PreflightSOPRun(t.Context(), root, nil, f.ec); err == nil || !strings.Contains(err.Error(), "产物传输") {
		t.Fatal("old runner preflight", err)
	}
	if _, err := f.e.StartWithRepositories(t.Context(), root, "isolated", nil, f.ec); err == nil || !strings.Contains(err.Error(), "产物传输") {
		t.Fatal("old runner admitted", err)
	}
	if len(f.s.Runs()) != before {
		t.Fatal("rejected admission created a run")
	}
	if err := f.e.requireWorkspaceDeliveryRunner(gitDeliveryMode, runner.ID); err != nil {
		t.Fatal("legacy Git changed", err)
	}
	runner.RunnerVersion = domain.RunnerVersionArtifactTransfer
	if err := f.s.PutRunner(runner); err != nil {
		t.Fatal(err)
	}
	if err := f.e.requireWorkspaceDeliveryRunner(workspaceDeliveryMode, runner.ID); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceCustomExecutionScriptRequiresExplicitUpdate(t *testing.T) {
	for source, nodeID := range map[string]string{"generic-dualrepo-development": "package-test", "generic-dualrepo-testing": "qa-prepare", "generic-dualrepo-delivery": "acceptance-merge"} {
		w, err := repo.ReleasedDualRepoWorkflow(source)
		if err != nil {
			t.Fatal(err)
		}
		for i := range w.Nodes {
			if w.Nodes[i].ID == nodeID {
				w.Nodes[i].Script += "\nprint('CUSTOM-KEEP')\n"
				w.Nodes[i].WorkspaceExecution.Script += "\nprint('CUSTOM-WORKSPACE')\n"
			}
		}
		if got, err := adaptWorkspaceDelivery(w, domain.TelemetryContext{DeliveryMode: workspaceDeliveryMode}); err != nil || !strings.Contains(reviewNode(got, nodeID).Script, "CUSTOM-WORKSPACE") || strings.Contains(reviewNode(got, nodeID).Script, "CUSTOM-KEEP") {
			t.Fatal("explicit workspace script was ignored:", nodeID, err)
		}
		if got, err := adaptWorkspaceDelivery(w, domain.TelemetryContext{DeliveryMode: gitDeliveryMode}); err != nil || reviewNode(got, nodeID).Script != reviewNode(w, nodeID).Script {
			t.Fatal("Git snapshot changed:", nodeID, err)
		}
	}
}

func TestWorkspaceOfflineRestoreRejectsLinks(t *testing.T) {
	f := newWorkspaceScriptFixture(t, false)
	for _, id := range []string{"development-submit", "package-test"} {
		if out, err := f.exec(id); err != nil {
			t.Fatal(id, err, string(out))
		}
	}
	program := filepath.Join(f.root, ".loopforge-delivery/release/restore.py")
	for _, scenario := range []string{"target-link", "parent-link"} {
		t.Run(scenario, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(base, "outside")
			link := filepath.Join(base, "linked")
			target := link
			if scenario == "parent-link" {
				if err = os.Mkdir(outside, 0700); err != nil {
					t.Fatal(err)
				}
				target = filepath.Join(link, "restored")
			}
			if err = os.Symlink(outside, link); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command("python3", "-B", program, target).CombinedOutput(); err == nil || !strings.Contains(string(out), "链接") {
				t.Fatal("offline restore followed a target link:", err, string(out))
			}
			if scenario == "target-link" {
				if _, err = os.Stat(outside); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("offline restore wrote through a dangling link")
				}
			} else if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
				t.Fatal("offline restore wrote through a linked parent:", err)
			}
		})
	}
	build, err := os.ReadFile(filepath.Join(f.root, ".loopforge-delivery/test-packages.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.write(".agentflow/inputs/lab--delivery-input/test-packages.json", build)
	for _, scenario := range []string{"export-folder-link", "export-parent-link"} {
		t.Run(scenario, func(t *testing.T) {
			name := ".loopforge-delivery/release"
			if scenario == "export-parent-link" {
				name = ".loopforge-delivery"
			}
			path := filepath.Join(f.root, name)
			backup := path + "-real"
			if err := os.Rename(path, backup); err != nil {
				t.Fatal(err)
			}
			defer os.Rename(backup, path)
			if err := os.Symlink(backup, path); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(path)
			cmd := exec.Command("python3", "-B", "-c", workspaceDeliveryPython+"\n_ws_export_release()\n")
			cmd.Dir, cmd.Env = f.root, append(os.Environ(), "AGENTFLOW_RUN_ID=lab")
			if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "路径越界或涉及链接") {
				t.Fatal("formal export did not reject a linked destination:", err, string(out))
			}
		})
	}
}

func workspaceRestorePath(t *testing.T, name string) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(base, name)
}

func TestWorkspacePackageExecutesFromPersistedMetadata(t *testing.T) {
	for _, scenario := range []string{"valid", "missing-original", "real-test-failure"} {
		t.Run(scenario, func(t *testing.T) {
			f := newWorkspaceScriptFixture(t, false)
			if scenario == "real-test-failure" {
				f.write("app/test.py", []byte("raise RuntimeError('REAL-TEST-REJECTED')\n"))
			}
			if out, err := f.exec("development-submit"); err != nil {
				t.Fatal(err, string(out))
			}
			r := f.run
			r.Artifacts = nil
			for _, group := range []string{deliveryInputNode, "development-ready", "development-stage", "development-submit"} {
				entries, err := os.ReadDir(filepath.Join(f.root, ".agentflow/inputs/lab--"+group))
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if scenario == "missing-original" && entry.Name() == "technical-evidence.json" {
						continue
					}
					body, err := os.ReadFile(filepath.Join(f.root, ".agentflow/inputs/lab--"+group, entry.Name()))
					if err != nil {
						t.Fatal(err)
					}
					media := "application/json"
					if strings.HasSuffix(entry.Name(), ".md") {
						media = "text/markdown"
					}
					attempt := 1
					if group == deliveryInputNode {
						attempt = 0
					}
					name := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
					r.Artifacts = append(r.Artifacts, newArtifact(r.ID, group, attempt, name, "fixture/"+entry.Name(), media, body))
				}
			}
			// Remove all mounted inputs: only production persistence hydration
			// may recreate them for the actual, unchanged package-test script.
			if err := os.RemoveAll(filepath.Join(f.root, ".agentflow")); err != nil {
				t.Fatal(err)
			}
			w := r.WorkflowSnapshot
			node := reviewNode(w, "package-test")
			// Keep the production script and every output contract intact;
			// isolate this one execution from the scheduler's rework loop.
			node.RejectTo, node.OnFailure, node.MaxAttempts = "", "fail", 1
			// Admission/original approvals have independent real-byte tests.
			// This reduced child fixture isolates persistence -> script ->
			// archive and keeps the production child-scoped input namespace.
			w.Tags, w.SandboxProfileID, w.AutoSelectSandbox = nil, "test-native", false
			w.Nodes, w.Edges = nil, nil
			previous := ""
			for _, id := range []string{deliveryInputNode, "development-ready", "development-stage", "development-submit", node.ID} {
				definition := domain.WorkflowNode{ID: id, Type: "script"}
				if id == node.ID {
					definition = node
				}
				w.Nodes = append(w.Nodes, definition)
				if previous != "" {
					w.Edges = append(w.Edges, domain.WorkflowEdge{Source: previous, Target: id})
				}
				previous = id
			}
			r.WorkflowSnapshot = w
			r.ExecutionContext.WorkspaceRunID = "package-workspace-owner"
			r.Nodes[deliveryInputNode] = &domain.NodeRun{NodeID: deliveryInputNode, Status: "succeeded"}
			r.Nodes[node.ID] = &domain.NodeRun{NodeID: node.ID, Status: "pending"}
			manager := lfRuntime.NewManagerWithLimit(t.TempDir(), 1)
			workspace := manager.RunWorkspace(r.ExecutionContext.WorkspaceRunID)
			if err := os.Rename(f.root, workspace); err != nil {
				t.Fatal(err)
			}
			e := New(f.e.repo, manager)
			e.ConfigureExecution("workspace-package-isolated", "isolated", time.Minute, true)
			owner := r
			owner.ID, owner.Status, owner.ExecutionContext.WorkspaceRunID = r.ExecutionContext.WorkspaceRunID, "waiting", ""
			owner.Artifacts = nil
			if err := e.repo.PutRun(owner); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if err := e.Drain(ctx); err != nil {
					t.Error(err)
				}
			})
			leaseRunnerDispatch(t, e, r)
			metadata, _ := e.repo.RunProgress(r.ID)
			for _, a := range metadata.Artifacts {
				if a.Content != "" {
					t.Fatal("fixture bypassed metadata-only artifact loading")
				}
			}
			e.executeNode(t.Context(), r.ID, w, node)
			got, _ := e.repo.RunState(r.ID)
			nr := got.Nodes[node.ID]
			if scenario == "valid" {
				if nr.Status != "succeeded" {
					t.Fatalf("real package execution failed: %+v; events=%+v", nr, got.Events)
				}
				build, err := currentFile(got, node.ID, "test-packages", ".loopforge-delivery/test-packages.json", "application/json")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = workspaceBuildInputs(got, build); err != nil {
					t.Fatal("production output was not a complete formal release:", err)
				}
				var metadata struct {
					Checks []struct {
						Output   string
						ExitCode int
					}
				}
				if json.Unmarshal([]byte(build.Content), &metadata) != nil || len(metadata.Checks) != 2 || metadata.Checks[0].ExitCode != 0 || metadata.Checks[1].ExitCode != 0 || !strings.Contains(metadata.Checks[0].Output, "REAL-BUILD") || !strings.Contains(metadata.Checks[1].Output, "REAL-TEST") {
					t.Fatal("formal package omitted the real build/test outputs")
				}
			} else if nr.Status != "failed" {
				t.Fatalf("untrusted input or real failure was accepted: %+v; events=%+v", nr, got.Events)
			}
			if _, err := os.Stat(filepath.Join(workspace, "app/src/index.html")); err != nil {
				t.Fatal("production execution deleted the only source:", err)
			}
		})
	}
}

// The synthetic application is built for real. Only model decisions and human
// approvals are fixtures; no live project, provider, or business run is used.
func TestWorkspaceIndependentQAAndLinuxAcceptanceRestore(t *testing.T) {
	image := os.Getenv("LOOPFORGE_TEST_LINUX_IMAGE")
	if runtime.GOOS != "linux" && image == "" {
		t.Skip("set LOOPFORGE_TEST_LINUX_IMAGE for real Linux /proc and isolated HTTP")
	}
	f := newWorkspaceScriptFixture(t, false)
	for _, id := range []string{"stage-entry", "development-submit", "package-test"} {
		if out, err := f.exec(id); err != nil {
			t.Fatal(id, err, string(out))
		}
	}
	root := t.TempDir()
	copyInputs := filepath.Join(root, "inputs")
	if err := os.MkdirAll(copyInputs, 0700); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(f.root, ".agentflow/inputs/lab--delivery-input"))
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(f.root, ".agentflow/inputs/lab--delivery-input", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(copyInputs, entry.Name()), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, spec := range append(workspaceReleaseContracts(), domain.ArtifactContract{Name: "test-packages", Path: ".loopforge-delivery/test-packages.json", MediaType: "application/json"}) {
		raw, err := os.ReadFile(filepath.Join(f.root, spec.Path))
		if errors.Is(err, os.ErrNotExist) && !spec.Required {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		ext := extensionFor(spec.MediaType)
		if err = os.WriteFile(filepath.Join(copyInputs, spec.Name+ext), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	commands := map[string]map[string]string{}
	for _, stage := range []string{"testing", "delivery"} {
		w, err := repo.ReleasedDualRepoWorkflow("generic-dualrepo-" + stage)
		if err != nil {
			t.Fatal(err)
		}
		w.ID, w.ProjectID, w.BuiltinOrigin.Group = stage, "platform", "workspace-root"
		ec := domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1, DeliveryMode: workspaceDeliveryMode}
		w, err = adaptWorkspaceDelivery(w, ec)
		if err != nil {
			t.Fatal(err)
		}
		r := domain.Run{ID: stage, WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: ec}
		commands[stage] = map[string]string{}
		for _, n := range w.Nodes {
			if n.Type != "script" {
				continue
			}
			command := "python3 -B -c " + shellSingleQuote(n.Script)
			command = f.e.bindScriptContext(r, n.ID, bindExecutionTarget(command, executionTarget{Scope: domain.ExecutionScopeRun}))
			commands[stage][n.ID] = command
		}
	}
	raw, _ := json.Marshal(commands)
	if err := os.WriteFile(filepath.Join(root, "commands.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"workspace_stage_fixture.py", "workspace_runtime_fixture.py"} {
		body, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(root, name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{filepath.Join(root, "workspace_stage_fixture.py"), root}
	cmd := exec.Command("python3", append([]string{"-B"}, args...)...)
	if runtime.GOOS != "linux" {
		cmd = exec.Command("docker", append([]string{"run", "--rm", "--init", "--platform", "linux/amd64", "--network", "none", "-v", root + ":" + root, "--entrypoint", "python3", image, "-B"}, args...)...)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	} else {
		t.Log(string(out))
	}
	// Exercise the actual Go approval/version guard with the generated receipt.
	w, _ := repo.ReleasedDualRepoWorkflow("generic-dualrepo-delivery")
	w.ID, w.ProjectID, w.BuiltinOrigin.Group = "delivery", "platform", "workspace-root"
	w, _ = adaptWorkspaceDelivery(w, domain.TelemetryContext{DeliveryMode: workspaceDeliveryMode})
	r := domain.Run{ID: "delivery", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1, DeliveryMode: workspaceDeliveryMode}, Nodes: map[string]*domain.NodeRun{"product-acceptance": {NodeID: "product-acceptance", Status: "succeeded", Attempt: 1}, "acceptance-ready": {NodeID: "acceptance-ready", Status: "succeeded", Attempt: 1}}}
	for _, name := range []string{"technical-evidence", "test-packages", "release-manifest"} {
		body, err := os.ReadFile(filepath.Join(root, "delivery/.agentflow/inputs/delivery--delivery-input", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		r.Artifacts = append(r.Artifacts, newArtifact(r.ID, deliveryInputNode, 0, name, "delivery/"+name+".json", "application/json", body))
	}
	body, err := os.ReadFile(filepath.Join(root, "delivery/.loopforge-delivery/acceptance-receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	r.Artifacts = append(r.Artifacts, newArtifact(r.ID, "acceptance-ready", 1, "acceptance-receipt", ".loopforge-delivery/acceptance-receipt.json", "application/json", body))
	if _, err = f.e.guardWorkspaceDelivery(r, "acceptance-merge", "true"); err != nil {
		t.Fatal("real receipt rejected", err)
	}
	for _, scenario := range []string{"no-approval", "other-round", "other-package"} {
		t.Run(scenario, func(t *testing.T) {
			var bad domain.Run
			raw, _ := json.Marshal(r)
			_ = json.Unmarshal(raw, &bad)
			if scenario == "no-approval" {
				bad.Nodes["product-acceptance"].Status = "waiting_approval"
			} else {
				a := &bad.Artifacts[len(bad.Artifacts)-1]
				var value map[string]any
				_ = json.Unmarshal([]byte(a.Content), &value)
				if scenario == "other-round" {
					value["roundId"] = "other"
				} else {
					value["packageHashes"] = map[string]string{"web": strings.Repeat("f", 64)}
				}
				setArtifactBody(a, canonicalJSON(value))
			}
			if _, err := f.e.guardWorkspaceDelivery(bad, "acceptance-merge", "true"); err == nil {
				t.Fatal("invalid approval/version accepted")
			}
		})
	}
}

func TestWorkspaceBuildArchiveAndRestore(t *testing.T) {
	f := newWorkspaceScriptFixture(t, true)
	for _, id := range []string{"development-submit", "package-test"} {
		out, err := f.exec(id)
		if err != nil {
			t.Fatalf("%s: %v %s", id, err, out)
		}
	}
	node := reviewNode(f.run.WorkflowSnapshot, "package-test")
	outputs := archivedWorkspaceOutputs{workspaceOutputs: workspaceOutputs(f.root), save: func(id string, r io.Reader) (domain.ArtifactBlob, error) {
		return f.e.repo.SaveArtifactBlob(t.Context(), f.run.ID, id, r)
	}}
	artifacts, err := collectArtifactsMode(outputs, f.run, node, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = validateWorkspaceReleaseArtifacts(f.run, node, artifacts); err != nil {
		t.Fatal(err)
	}
	f.run.Artifacts = append(f.run.Artifacts, artifacts...)
	if err = f.e.repo.PutRun(f.run); err != nil {
		t.Fatal(err)
	}
	stored, _ := f.e.repo.RunState(f.run.ID)
	build, err := currentFile(stored, "package-test", "test-packages", ".loopforge-delivery/test-packages.json", "application/json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = workspaceBuildInputs(stored, build); err != nil {
		t.Fatal("persisted release handoff", err)
	}
	var release workspaceReleaseManifest
	raw, err := os.ReadFile(filepath.Join(f.root, ".loopforge-delivery/release/release-manifest.json"))
	if err != nil || json.Unmarshal(raw, &release) != nil {
		t.Fatal(err)
	}
	var total int64
	for _, p := range release.Parts {
		total += p.Size
	}
	if total <= 20<<20 {
		t.Fatal("large real archive was not larger than the global single-file limit", total)
	}
	program := filepath.Join(f.root, ".loopforge-delivery/release/restore.py")
	restored := workspaceRestorePath(t, "restored")
	cmd := exec.Command("python3", "-B", program, restored)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	original, _ := os.ReadFile(filepath.Join(f.root, "app/assets/payload.bin"))
	recovered, _ := os.ReadFile(filepath.Join(restored, "app/assets/payload.bin"))
	mode, err := os.Stat(filepath.Join(restored, "app/run.sh"))
	if !bytes.Equal(original, recovered) || err != nil || mode.Mode().Perm() != 0751 {
		t.Fatal("offline restore changed source bytes or mode", err)
	}
	if output := os.Getenv("LOOPFORGE_TEST_WORKSPACE_RELEASE_OUTPUT"); output != "" {
		if err = os.Mkdir(output, 0700); err != nil {
			t.Fatal(err)
		}
		entries, _ := os.ReadDir(filepath.Dir(program))
		for _, entry := range entries {
			body, err := os.ReadFile(filepath.Join(filepath.Dir(program), entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(output, entry.Name()), body, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err = os.WriteFile(filepath.Join(output, "test-packages.json"), []byte(build.Content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("archive-failure-keeps-source", func(t *testing.T) {
		outputs.save = func(string, io.Reader) (domain.ArtifactBlob, error) {
			return domain.ArtifactBlob{}, errors.New("synthetic archive unavailable")
		}
		partial, err := collectArtifactsMode(outputs, f.run, node, "", false)
		if err == nil {
			err = validateWorkspaceReleaseArtifacts(f.run, node, partial)
		}
		if err == nil {
			t.Fatal("missing archived parts reported success")
		}
		if _, err = os.Stat(filepath.Join(f.root, "app/assets/payload.bin")); err != nil {
			t.Fatal("archive failure lost source", err)
		}
	})
	t.Run("missing-part-is-atomic", func(t *testing.T) {
		part := filepath.Join(filepath.Dir(program), release.Parts[0].Name)
		body, _ := os.ReadFile(part)
		if err = os.Remove(part); err != nil {
			t.Fatal(err)
		}
		defer os.WriteFile(part, body, 0600)
		target := workspaceRestorePath(t, "must-not-exist")
		cmd := exec.Command("python3", "-B", program, target)
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatal("missing part restored", string(out))
		}
		if _, err = os.Stat(target); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("failed restore left visible partial source")
		}
	})
	for _, scenario := range []string{"corrupt-part", "escaping-manifest", "duplicate-file"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(filepath.Dir(program), "release-manifest.json")
			if scenario == "corrupt-part" {
				path = filepath.Join(filepath.Dir(program), release.Parts[0].Name)
			}
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			defer os.WriteFile(path, body, 0600)
			changed := bytes.Clone(body)
			if scenario == "corrupt-part" {
				changed[0] ^= 1
			} else {
				var value map[string]any
				if err = json.Unmarshal(body, &value); err != nil {
					t.Fatal(err)
				}
				files := value["files"].([]any)
				if scenario == "escaping-manifest" {
					files[0].(map[string]any)["path"] = "../escape"
				} else {
					value["files"] = append(files, files[0])
				}
				changed, _ = json.Marshal(value)
			}
			if err = os.WriteFile(path, changed, 0600); err != nil {
				t.Fatal(err)
			}
			target := workspaceRestorePath(t, "must-not-exist")
			if out, err := exec.Command("python3", "-B", program, target).CombinedOutput(); err == nil {
				t.Fatal("invalid release restored", string(out))
			}
			if _, err = os.Stat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid release left visible partial source")
			}
		})
	}
}

func TestWorkspaceRejectsUntrustedSourceAndRealFailures(t *testing.T) {
	for _, name := range []string{"source-drift", "private-file", "symlink", "test-failure", "build-mutates-source"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkspaceScriptFixture(t, false)
			if name == "private-file" {
				f.write("app/src/.env", []byte("synthetic-secret=do-not-archive"))
			}
			if name == "symlink" {
				if err := os.Symlink(filepath.Join(f.root, "app/build.py"), filepath.Join(f.root, "app/src/link")); err != nil {
					t.Fatal(err)
				}
			}
			if name == "test-failure" {
				f.write("app/test.py", []byte("raise SystemExit(3)\n"))
			}
			if name == "build-mutates-source" {
				f.write("app/build.py", []byte("from pathlib import Path\nPath('src/index.html').write_text('changed')\n"))
			}
			out, err := f.exec("development-submit")
			if name == "private-file" || name == "symlink" {
				if err == nil {
					t.Fatal("unsafe source was frozen")
				}
				return
			}
			if err != nil {
				t.Fatal(err, string(out))
			}
			if name == "source-drift" {
				f.write("app/src/index.html", []byte("unreviewed source"))
			}
			if out, err = f.exec("package-test"); err == nil {
				t.Fatal("untrusted or failed build/test produced release", string(out))
			}
			if _, err = os.Stat(filepath.Join(f.root, ".loopforge-delivery/release/release-manifest.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed build produced a formal release")
			}
		})
	}
}
