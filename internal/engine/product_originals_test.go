package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func fixtureOriginals(t *testing.T, parent string, noUI bool) (*Engine, domain.Run) {
	t.Helper()
	e, st := cvEEngine(t)
	e.executeRuns = false
	issue := domain.Issue{ID: "original-issue", ProjectID: "platform", Title: "synthetic", Number: 7}
	if err := st.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	issue, _ = st.Issue(issue.ID)
	w := domain.WorkflowDefinition{ID: "private-product", ProjectID: "platform", Status: "published", Tags: []string{"product-originals-v1"}}
	r := domain.Run{ID: "run-100", WorkflowID: w.ID, Status: "waiting", ExecutionContext: domain.TelemetryContext{IssueID: issue.ID, IssueNumber: issue.Number, ProjectID: "platform", ResponsibleUserID: 1}, Nodes: map[string]*domain.NodeRun{}}
	if parent != "" {
		r.ExecutionContext.WorkspaceRunID = parent
		r.ExecutionContext.ParentRunID = parent
		r.ExecutionContext.ParentNodeID = "product"
	}
	prev := ""
	for _, id := range []string{"start", "product-stage", "ui", productCheck, productGate} {
		n := domain.WorkflowNode{ID: id, Type: "agent", MaxAttempts: 3}
		r.Nodes[id] = &domain.NodeRun{NodeID: id, Status: "succeeded", Attempt: 2}
		if id == productGate {
			n.Type = "approval"
			n.ReviewSource = productCheck
			n.RejectTo = "product-stage"
			r.Nodes[id].Status = "waiting_approval"
		}
		if prev != "" {
			w.Edges = append(w.Edges, domain.WorkflowEdge{Source: prev, Target: id, When: "success"})
		}
		prev = id
		w.Nodes = append(w.Nodes, n)
	}
	r.WorkflowSnapshot = w
	r.Nodes["product-draft"] = &domain.NodeRun{NodeID: "product-draft", Status: "failed", Attempt: 3}
	key := fmt.Sprintf("AFP-%d", issue.Number)
	prd := "# 合成需求\r\n"
	evidence := `{"flowId":"F","status":"ready"}`
	html := "<html><body>synthetic</body></html>"
	ui := map[string]any{"flowId": "F", "identity": map[string]any{"sourceRunId": r.ID, "workspaceRunId": workspaceRunID(r), "issueKey": key}, "productDigest": sha256Hex([]byte(prd)), "productEvidenceSha256": sha256Hex([]byte(evidence)), "uiRequired": !noUI}
	if noUI {
		ui["reason"] = "无界面"
	} else {
		ui["prototype"] = map[string]any{"generation": 2, "sha256": sha256Hex([]byte(html))}
		ui["verification"] = map[string]any{"browser": map[string]any{"prototypeSha256": sha256Hex([]byte(html)), "generation": 2}}
	}
	raw, _ := json.Marshal(ui)
	bodies := []string{fmt.Sprintf(`{"flowId":"F","workspaceRunId":%q,"issueKey":%q}`, workspaceRunID(r), key), evidence, string(raw), prd, html}
	for i, f := range productFiles {
		r.Artifacts = append(r.Artifacts, newArtifact(r.ID, f.node, 1, f.name, f.path, f.media, []byte("old")))
		if i == 4 && noUI {
			continue
		}
		r.Artifacts = append(r.Artifacts, newArtifact(r.ID, f.node, 2, f.name, f.path, f.media, []byte(bodies[i])))
	}
	r.Artifacts = append(r.Artifacts, newArtifact(r.ID, "product-draft", 3, "product-package", "stale.json", "application/json", []byte("old")))
	files, err := e.verifiedOriginals(r)
	if err != nil {
		t.Fatal(err)
	}
	r.Nodes[productCheck].ReviewBatch = originalBatch(r, files)
	return e, r
}
func originalDecision(r domain.Run) NodeExpectation {
	b := r.Nodes[productCheck].ReviewBatch
	return NodeExpectation{NodeID: productGate, Status: "waiting_approval", Attempt: r.Nodes[productGate].Attempt, Review: &domain.ReviewChoice{Digest: b.Digest, Files: slices.Clone(b.Files)}}
}

func TestOriginalApproval(t *testing.T) {
	e, r := fixtureOriginals(t, "", false)
	if err := e.repo.PutRun(r); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []string{"anonymous", "outsider", "digest", "subset", "wrong-id", "wrong-sha", "old-attempt", "missing"} {
		t.Run(tc, func(t *testing.T) {
			ex := originalDecision(r)
			actor := int64(1)
			switch tc {
			case "anonymous":
				actor = 0
			case "outsider":
				actor = 99
			case "digest":
				ex.Review.Digest = "old"
			case "subset":
				ex.Review.Files = ex.Review.Files[:1]
			case "wrong-id":
				ex.Review.Files[0].ID = "other"
			case "wrong-sha":
				ex.Review.Files[1].SHA256 = "other"
			case "old-attempt":
				ex.Attempt--
			case "missing":
				ex.Review = nil
			}
			if err := e.ApproveBy(actor, r.ID, productGate, "", ex); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	if err := e.ApproveBy(1, r.ID, productGate, "", originalDecision(r)); err != nil {
		t.Fatal(err)
	}
	got, ok := e.repo.RunState(r.ID)
	if !ok || !got.Nodes[productCheck].ReviewBatch.Accepted || got.Nodes[productGate].Status != "succeeded" {
		t.Fatal("approval missing")
	}
	if err := e.ApproveBy(1, r.ID, productGate, "", originalDecision(r)); err == nil {
		t.Fatal("duplicate")
	}
}
func TestOriginalBinding(t *testing.T) {
	e, r := fixtureOriginals(t, "", false)
	if len(ProductReviewFiles(r)) != 2 {
		t.Fatal("two originals expected")
	}
	for _, tc := range []string{"removed", "history", "duplicate", "tamper", "identity", "generation", "stale", "cross-run", "wrong-path", "cross-iteration"} {
		t.Run(tc, func(t *testing.T) {
			bad := r
			bad.Artifacts = slices.Clone(r.Artifacts)
			switch tc {
			case "removed":
				bad.WorkflowSnapshot.Nodes = bad.WorkflowSnapshot.Nodes[1:]
			case "history":
				bad.Artifacts = bad.Artifacts[:9]
			case "duplicate":
				bad.Artifacts = append(bad.Artifacts, bad.Artifacts[7])
			case "tamper":
				bad.Artifacts[7].Content += "!"
			case "identity":
				setArtifactBody(&bad.Artifacts[5], []byte(strings.ReplaceAll(bad.Artifacts[5].Content, r.ID, "wrong")))
			case "generation":
				setArtifactBody(&bad.Artifacts[5], []byte(strings.Replace(bad.Artifacts[5].Content, `"generation":2`, `"generation":1`, 1)))
			case "stale":
				bad.Artifacts[7].Stale = true
			case "cross-run":
				bad.Artifacts[9].RunID = "foreign"
			case "wrong-path":
				bad.Artifacts[7].Path = "wrong"
			case "cross-iteration":
				bad.Artifacts[7].ID = "fresh"
				if e.approveOriginals(bad, 1, []NodeExpectation{originalDecision(r)}) == nil {
					t.Fatal("old receipt")
				}
				return
			}
			if _, err := e.verifiedOriginals(bad); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	if err := discardReviewDrafts(&r, map[string]bool{productCheck: true}); err != nil || r.Nodes[productCheck].ReviewBatch != nil || len(r.DiscardReviewIDs) > 0 {
		t.Fatal("must preserve producer history")
	}
	_, none := fixtureOriginals(t, "", true)
	if len(ProductReviewFiles(none)) != 1 || !none.Nodes[productCheck].ReviewBatch.NoUI {
		t.Fatal("no UI")
	}
}
func TestOriginalGateLifecycle(t *testing.T) {
	e, r := fixtureOriginals(t, "", false)
	r.Status = "running"
	r.Nodes[productGate].Status = "pending"
	r.Nodes[productGate].Attempt = 1
	r.Nodes[productCheck].ReviewBatch = nil
	if err := e.repo.PutRun(r); err != nil {
		t.Fatal(err)
	}
	active := leaseEngine(t, e.repo, "original")
	if _, err := active.acquireLease(r); err != nil {
		t.Fatal(err)
	}
	active.executeNode(context.Background(), r.ID, r.WorkflowSnapshot, reviewNode(r.WorkflowSnapshot, productGate))
	got, _ := e.repo.RunProgress(r.ID)
	if len(ProductReviewFiles(got)) != 2 || got.Nodes[productGate].Status != "waiting_approval" {
		t.Fatalf("missing gate %+v", got.Nodes[productGate])
	}
}

func syntheticFlow(id string, ec domain.TelemetryContext, ids ...string) domain.Run {
	r := domain.Run{ID: "run-" + id, WorkflowID: id, Status: "succeeded", ExecutionContext: ec, Nodes: map[string]*domain.NodeRun{}}
	w := domain.WorkflowDefinition{ID: id, Status: "published", ProjectID: ec.ProjectID}
	for i, name := range ids {
		step := domain.WorkflowNode{ID: name, Type: "sop", SOPWorkflowID: name}
		if name == caseGate {
			step.Type = "approval"
		}
		w.Nodes = append(w.Nodes, step)
		r.Nodes[name] = &domain.NodeRun{NodeID: name, Attempt: 2, Status: "succeeded"}
		if i > 0 {
			w.Edges = append(w.Edges, domain.WorkflowEdge{Source: ids[i-1], Target: name, When: "success"})
		}
	}
	r.WorkflowSnapshot = w
	return r
}

func TestOriginalBranches(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(fmt.Sprint("nested=", nested), func(t *testing.T) {
			owner := ""
			if nested {
				owner = "run-parent"
			}
			e, src := fixtureOriginals(t, owner, false)
			save := func(r domain.Run) {
				t.Helper()
				if err := e.repo.PutRun(r); err != nil {
					t.Fatal(err)
				}
			}
			save(src)
			ec := src.ExecutionContext
			ec.ParentRunID = ""
			ec.WorkspaceRunID = ""
			ec.ParentNodeID = ""
			parent := syntheticFlow("parent", ec, "product", "architecture", "cases", "development", "testing")
			parent.WorkflowSnapshot.Nodes[0].SOPWorkflowID = src.WorkflowID
			parent.WorkflowSnapshot.Edges = []domain.WorkflowEdge{{Source: "product", Target: "architecture"}, {Source: "product", Target: "cases"}, {Source: "architecture", Target: "development"}, {Source: "development", Target: "testing"}, {Source: "cases", Target: "testing"}}
			child := func(id string, nodes ...string) domain.Run {
				c := ec
				if nested {
					c.ParentRunID = owner
					c.ParentNodeID = id
					c.WorkspaceRunID = owner
				}
				r := syntheticFlow(id, c, nodes...)
				if id == "architecture" || id == "cases" {
					r.WorkflowSnapshot.Tags = []string{"approved-product-v1:" + src.WorkflowID}
					if !nested {
						r.ExecutionContext.ProductRunID = src.ID
						r.ExecutionContext.ProductReviewDigest = src.Nodes[productCheck].ReviewBatch.Digest
					}
				}
				return r
			}
			importNode := func(node string, child domain.Run) {
				t.Helper()
				refs, err := importChildArtifacts(parent.ID, reviewNode(parent.WorkflowSnapshot, node), 2, child)
				if err != nil {
					t.Fatal(err)
				}
				parent.Nodes[node].ChildRunID = child.ID
				parent.Artifacts = append(parent.Artifacts, refs...)
				save(parent)
			}
			input := func(r *domain.Run) error {
				files, err := e.ApprovedProductInputs(r.WorkflowSnapshot, &r.ExecutionContext)
				if err != nil {
					return err
				}
				for _, a := range files {
					r.Artifacts = append(r.Artifacts, newArtifact(r.ID, deliveryInputNode, 0, a.Name, a.Path, a.MediaType, []byte(a.Content)))
				}
				return e.checkProductInputs(*r)
			}
			if nested {
				parent.Status = "running"
				save(parent)
			}
			arch := child("architecture", "stage-entry")
			if input(&arch) == nil {
				t.Fatal("unapproved accepted")
			}
			if err := e.ApproveBy(1, src.ID, productGate, "", originalDecision(src)); err != nil {
				t.Fatal(err)
			}
			src, _ = e.repo.RunState(src.ID)
			src.Status = "succeeded"
			save(src)
			if nested {
				importNode("product", src)
				if len(parent.Artifacts) != 1 || parent.Artifacts[0].Name != "product-reference" {
					t.Fatal("copied parent")
				}
			}
			if err := input(&arch); err != nil {
				t.Fatal("architecture", err)
			}
			manifest, files, _ := runnerArtifactInputs(arch.WorkflowSnapshot, arch.WorkflowSnapshot.Nodes[0], arch, true)
			if len(files) != 6 || !strings.Contains(manifest, arch.ID+"--delivery-input/product.md") {
				t.Fatal(manifest)
			}
			for _, key := range []string{"wrong project", "wrong issue", "wrong digest", "wrong run", "unauthorized", "wrong source"} {
				bad := arch
				switch key {
				case "wrong project":
					bad.ExecutionContext.ProjectID = "foreign"
				case "wrong issue":
					bad.ExecutionContext.IssueID = "foreign"
				case "wrong digest":
					bad.ExecutionContext.ProductReviewDigest = "old"
				case "wrong run":
					bad.ExecutionContext.ProductRunID = "other"
				case "unauthorized":
					bad.ExecutionContext.ResponsibleUserID = 33
				case "wrong source":
					bad.WorkflowSnapshot.Tags = []string{"approved-product-v1:other"}
				}
				if e.checkProductInputs(bad) == nil {
					t.Fatal(key)
				}
			}
			cases := child("cases", "testplan", caseCheck, caseGate)
			cases.WorkflowSnapshot.Tags = append(cases.WorkflowSnapshot.Tags, "cases-originals-v1")
			if err := input(&cases); err != nil {
				t.Fatal(err)
			}
			ref := productRef{src.ID, src.Nodes[productCheck].ReviewBatch.Digest}
			raw, _ := json.Marshal(map[string]any{"productReference": ref, "document": "sample", "evidence": map[string]string{"id": "one"}})
			cases.Artifacts = append(cases.Artifacts, newArtifact(cases.ID, "testplan", 2, "test-plan", ".loopforge-delivery/draft/testplan/测试用例.md", "text/markdown", []byte("sample")), newArtifact(cases.ID, "testplan", 2, "test-plan-evidence", ".loopforge-delivery/draft/testplan/evidence.json", "application/json", []byte(`{"id":"one"}`)), newArtifact(cases.ID, caseCheck, 2, "test-plan-package", ".loopforge-delivery/test-plan-package.json", "application/json", raw))
			cases.Nodes[caseGate].Status = "waiting_approval"
			cases.Status = "waiting"
			save(cases)
			bad := cases
			bad.Artifacts = slices.Clone(cases.Artifacts)
			setArtifactBody(&bad.Artifacts[6], []byte("different"))
			if _, _, err := caseReceipt(bad); err == nil {
				t.Fatal("accepted other document")
			}
			if _, _, err := approvedCases(cases); err == nil {
				t.Fatal("case approval pending")
			}
			if err := e.ApproveBy(1, cases.ID, caseGate, "", NodeExpectation{NodeID: caseGate, Attempt: 2, Status: "waiting_approval"}); err != nil {
				t.Fatal("case approval", err)
			}
			cases, _ = e.repo.RunState(cases.ID)
			cases.Status = "succeeded"
			save(cases)
			dev := child("development", "package-test")
			pack, _ := json.Marshal(map[string]any{"productReference": ref})
			build := newArtifact(dev.ID, "package-test", 2, "test-packages", ".loopforge-delivery/test-packages.json", "application/json", pack)
			dev.Artifacts = []domain.Artifact{build}
			save(dev)
			qa := child("testing", "qa-prepare")
			qa.WorkflowSnapshot.Tags = []string{"approved-cases-v1:cases", "build-input-v1:development"}
			if nested {
				importNode("cases", cases)
				if input(&qa) == nil {
					t.Fatal("unlinked build")
				}
				importNode("development", dev)
			} else {
				qa.ExecutionContext.CasesRunID = cases.ID
				qa.ExecutionContext.CasesReviewDigest = cases.Nodes[caseCheck].ReviewBatch.Digest
				qa.ExecutionContext.DevelopmentRunID = dev.ID
				qa.ExecutionContext.TestPackagesArtifactID = build.ID
			}
			if err := input(&qa); err != nil {
				t.Fatal("testing", err)
			}
			m, files, _ := runnerArtifactInputs(qa.WorkflowSnapshot, qa.WorkflowSnapshot.Nodes[0], qa, true)
			if len(files) != 4 || !strings.Contains(m, qa.ID+"--delivery-input/test-plan-package.json") || !strings.Contains(m, qa.ID+"--delivery-input/test-packages.json") {
				t.Fatal(m)
			}
			wrong := qa
			wrong.ExecutionContext.TestPackagesArtifactID = "old"
			if e.checkProductInputs(wrong) == nil {
				t.Fatal("old build allowed")
			}
			wrong = qa
			wrong.ExecutionContext.CasesReviewDigest = "old"
			if e.checkProductInputs(wrong) == nil {
				t.Fatal("old approval allowed")
			}
			cases.Nodes[caseGate].Attempt++
			save(cases)
			if e.checkProductInputs(qa) == nil {
				t.Fatal("another case review")
			}
			src.Nodes[productGate].Status = "pending"
			save(src)
			if e.checkProductInputs(arch) == nil {
				t.Fatal("revoked review")
			}
		})
	}
}

func TestOriginalRejection(t *testing.T) {
	e, r := fixtureOriginals(t, "", false)
	if err := e.repo.PutRun(r); err != nil {
		t.Fatal(err)
	}
	ex := originalDecision(r)
	req := domain.RejectRequest{NodeID: productGate, Reason: "修改需求", TargetID: "product-draft"}
	if err := e.RejectBy(1, r.ID, req, ex); err == nil {
		t.Fatal("removed node")
	}
	req.TargetID = "product-stage"
	if err := e.RejectBy(1, r.ID, req, ex); err != nil {
		t.Fatal(err)
	}
	stored, _ := e.repo.RunState(r.ID)
	if stored.Nodes["product-stage"].Status != "pending" || stored.Nodes[productCheck].ReviewBatch != nil || stored.Nodes["start"].Status != "succeeded" || len(stored.Artifacts) != len(r.Artifacts) {
		t.Fatal("rework corrupted earlier history")
	}
	if err := e.ApproveBy(1, r.ID, productGate, "", ex); err == nil {
		t.Fatal("stale approval")
	}
}

func TestOriginalRetest(t *testing.T) {
	_, r := fixtureOriginals(t, "", false)
	html, proof := productFiles[4], productFiles[2]
	ui := domain.WorkflowNode{ID: "ui", ArtifactOutputs: []domain.ArtifactContract{{Name: html.name, Path: html.path}, {Name: proof.name, Path: proof.path, Required: true}}}
	r.Nodes["ui"].Attempt = 3
	for _, optIn := range []bool{true, false} {
		if !optIn {
			r.WorkflowSnapshot.Tags = nil
		}
		out := newReportedOutputs(nil)
		if _, err := trackReplayedOutputs(out, r, ui); err != nil {
			t.Fatal(err)
		}
		unchanged := r.Artifacts[9].Content
		out.absorb(&domain.RunnerTaskOutputs{Files: map[string]string{html.path: unchanged, proof.path: r.Artifacts[5].Content}})
		if _, err := out.readFile(proof.path); err == nil {
			t.Fatal("stale proof accepted")
		}
		if _, err := out.readFile(html.path); (err == nil) != optIn {
			t.Fatal("wrong replay scope")
		}
	}
}
