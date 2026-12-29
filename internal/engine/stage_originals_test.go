package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func configuredStage(t *testing.T, r domain.Run) domain.Run {
	t.Helper()
	for i := range r.WorkflowSnapshot.Nodes {
		n := &r.WorkflowSnapshot.Nodes[i]
		switch n.ID {
		case technicalGate:
			n.ReviewDocuments = []domain.WorkflowArtifactRef{{NodeID: "technical", Name: "technical-design"}, {NodeID: "database", Name: "database-ddl"}}
		case "technical":
			n.ArtifactOutputs = []domain.ArtifactContract{{Name: "technical-design", Path: ".loopforge-delivery/draft/tech/技术方案.md", MediaType: "text/markdown", Required: true}}
		case "database":
			n.ArtifactOutputs = []domain.ArtifactContract{{Name: "database-ddl", Path: ".loopforge-delivery/draft/dba/建表.sql", MediaType: "text/plain"}}
		}
	}
	r.Artifacts = append(r.Artifacts, newArtifact(r.ID, "technical", r.Nodes["technical"].Attempt, "technical-design", ".loopforge-delivery/draft/tech/技术方案.md", "text/markdown", []byte("# 技术方案\n\n原始设计正文。\n")))
	_, batch, err := technicalReceipt(r)
	if err != nil {
		t.Fatal(err)
	}
	r.Nodes["technical"].ReviewBatch = batch
	return r
}

func TestConfiguredStageOriginalsAndDownstream(t *testing.T) {
	for _, ddl := range []bool{false, true} {
		e, product := stageProduct(t)
		r := configuredStage(t, stageSample(t, e, product, true, ddl))
		batch := r.Nodes["technical"].ReviewBatch
		want := 4
		if ddl {
			want++
		}
		if len(batch.Files) != want || len(StageReviewFiles(r, technicalGate)) != want {
			t.Fatal("display original missing from full evidence manifest")
		}
		if err := e.repo.PutRun(r); err != nil {
			t.Fatal(err)
		}
		expected := NodeExpectation{NodeID: technicalGate, Status: "waiting_approval", Attempt: 2, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: slices.Clone(batch.Files)}}
		if err := e.ApproveBy(1, r.ID, technicalGate, "", expected); err != nil {
			t.Fatal(err)
		}
		r, _ = e.repo.RunState(r.ID)
		r.Status = "succeeded"
		if err := e.repo.PutRun(r); err != nil {
			t.Fatal(err)
		}
		w := domain.WorkflowDefinition{ID: "development", ProjectID: r.ExecutionContext.ProjectID, Status: "published", Tags: []string{"approved-technical-v1:" + r.WorkflowID}}
		ec := r.ExecutionContext
		ec.TechnicalRunID, ec.TechnicalReviewDigest = r.ID, batch.Digest
		files, err := e.ApprovedProductInputs(w, &ec)
		if err != nil {
			t.Fatal(err)
		}
		var markdown domain.Artifact
		for _, a := range files {
			if a.Name == "technical-design" {
				if markdown.ID != "" {
					t.Fatal("original imported twice")
				}
				markdown = a
			}
		}
		var original domain.Artifact
		for _, a := range r.Artifacts {
			if a.Name == "technical-design" {
				original = a
			}
		}
		if markdown.ID != original.ID || markdown.SHA256 != original.SHA256 || markdown.Content != original.Content {
			t.Fatal("downstream did not receive approved original bytes")
		}
		consumer := domain.Run{ID: "consumer", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: ec}
		byID := map[string]domain.Artifact{}
		for _, a := range files {
			input := newArtifact(consumer.ID, deliveryInputNode, 0, a.Name, a.Path, a.MediaType, []byte(a.Content))
			consumer.Artifacts = append(consumer.Artifacts, input)
			byID[input.ID] = input
		}
		if err := e.checkProductInputs(consumer); err != nil {
			t.Fatal("admission failed to validate approved inputs", err)
		}
		workspace, changed := t.TempDir(), true
		open := func(id string) (io.ReadCloser, error) {
			a := byID[id]
			body := a.Content
			if changed && a.Name == "technical-design" {
				body += "tampered in transfer"
			}
			return io.NopCloser(strings.NewReader(body)), nil
		}
		if _, err := materializeInputs(workspace, w, domain.WorkflowNode{ID: "entry"}, consumer, open); err == nil {
			t.Fatal("first input transfer accepted bytes outside approved SHA")
		}
		rel := ".agentflow/inputs/consumer--delivery-input/technical-design.md"
		if _, err := os.Stat(filepath.Join(workspace, rel)); !os.IsNotExist(err) {
			t.Fatal("failed transfer left an unverified original")
		}
		changed = false
		if _, err := materializeInputs(workspace, w, domain.WorkflowNode{ID: "entry"}, consumer, open); err != nil {
			t.Fatal(err)
		}
		mounted, err := os.ReadFile(filepath.Join(workspace, rel))
		if err != nil || string(mounted) != original.Content || sha256Hex(mounted) != original.SHA256 {
			t.Fatal("first mount differs from signed original", err)
		}
		if ddl {
			sql, err := os.ReadFile(filepath.Join(workspace, ".agentflow/inputs/consumer--delivery-input/database-ddl.txt"))
			if err != nil || len(sql) == 0 {
				t.Fatal("legacy SQL input filename changed", err)
			}
		}
	}
}

func TestConfiguredStageGateLifecycle(t *testing.T) {
	for _, ddl := range []bool{false, true} {
		e, product := stageProduct(t)
		r := configuredStage(t, stageSample(t, e, product, true, ddl))
		r.Status = "running"
		r.Nodes[technicalGate].Status, r.Nodes[technicalGate].Attempt = "pending", 1
		r.Nodes["technical"].ReviewBatch = nil
		if err := e.repo.PutRun(r); err != nil {
			t.Fatal(err)
		}
		active := leaseEngine(t, e.repo, "configured-originals")
		if _, err := active.acquireLease(r); err != nil {
			t.Fatal(err)
		}
		active.executeNode(context.Background(), r.ID, r.WorkflowSnapshot, reviewNode(r.WorkflowSnapshot, technicalGate))
		got, _ := e.repo.RunProgress(r.ID)
		want := 4
		if ddl {
			want++
		}
		if len(StageReviewFiles(got, technicalGate)) != want || got.Nodes[technicalGate].Status != "waiting_approval" {
			t.Fatalf("new original gate did not bind complete receipt: %+v", got.Nodes[technicalGate])
		}
	}
}

func TestConfiguredStageRejectsWrongOriginalsAndSelection(t *testing.T) {
	e, product := stageProduct(t)
	r := configuredStage(t, stageSample(t, e, product, true, true))
	for _, kind := range []string{"missing", "attempt", "run", "path", "bytes", "metadata", "duplicate", "selection", "declaration", "parallel"} {
		t.Run(kind, func(t *testing.T) {
			var bad domain.Run
			raw, _ := json.Marshal(r)
			_ = json.Unmarshal(raw, &bad)
			a := &bad.Artifacts[len(bad.Artifacts)-1]
			switch kind {
			case "missing":
				bad.Artifacts = bad.Artifacts[:len(bad.Artifacts)-1]
			case "attempt":
				a.Attempt--
			case "run":
				a.RunID = "other"
			case "path":
				a.Path = "other.md"
			case "bytes":
				a.Content += "changed"
			case "metadata":
				setArtifactBody(a, []byte("# A different design"))
			case "duplicate":
				bad.Artifacts = append(bad.Artifacts, *a)
			case "selection":
				for i := range bad.WorkflowSnapshot.Nodes {
					if bad.WorkflowSnapshot.Nodes[i].ID == technicalGate {
						slices.Reverse(bad.WorkflowSnapshot.Nodes[i].ReviewDocuments)
					}
				}
			case "declaration":
				bad.WorkflowSnapshot.Nodes[1].ArtifactOutputs[0].Path = "secret.md"
			case "parallel":
				bad.WorkflowSnapshot.Edges = nil
			}
			files, batch, _, err := stageOriginalReceipt(bad, technicalGate)
			if err == nil && batch.Digest == r.Nodes["technical"].ReviewBatch.Digest {
				t.Fatal("wrong original retained approved digest", len(files))
			}
			if kind != "bytes" && len(StageReviewFiles(bad, technicalGate)) != 0 {
				t.Fatal("wrong original exposed to restricted reviewer")
			}
		})
	}
}

func TestConfiguredStageRefreshAndRework(t *testing.T) {
	e, product := stageProduct(t)
	cases := stageSample(t, e, product, false, false)
	caseBatch := cases.Nodes["testplan"].ReviewBatch
	if err := e.ApproveBy(1, cases.ID, caseGate, "", NodeExpectation{NodeID: caseGate, Status: "waiting_approval", Attempt: 2, Review: &domain.ReviewChoice{Digest: caseBatch.Digest, Files: slices.Clone(caseBatch.Files)}}); err != nil {
		t.Fatal(err)
	}
	old := stageSample(t, e, product, true, true)
	old.Nodes["upstream"] = &domain.NodeRun{NodeID: "upstream", Status: "succeeded", Attempt: 3}
	for i := 0; i < 62; i++ {
		name := fmt.Sprintf("preserved-%02d", i)
		old.Artifacts = append(old.Artifacts, newArtifact(old.ID, "upstream", 3, name, name+".md", "text/markdown", []byte(name)))
	}
	var upgraded domain.Run
	raw, _ := json.Marshal(old)
	_ = json.Unmarshal(raw, &upgraded)
	latest := configuredStage(t, upgraded).WorkflowSnapshot
	latest.Name, latest.AutoSelectSandbox, latest.Version = "技术审核", true, old.WorkflowSnapshot.Version+1
	// Catalog role bindings are irrelevant to this offline rework fixture.
	for i := range latest.Nodes {
		if latest.Nodes[i].ID == technicalGate {
			latest.Nodes[i].TaskPrompt = "只核对当轮技术方案与原SQL"
		}
		if latest.Nodes[i].Type == "agent" {
			latest.Nodes[i].Type = "script"
		}
	}
	if err := e.repo.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.PutRun(old); err != nil {
		t.Fatal(err)
	}
	if err := e.RefreshRunSOP(old.ID); err == nil {
		t.Fatal("refresh silently changed pending review originals")
	}
	kept, _ := e.repo.RunState(old.ID)
	if len(reviewNode(kept.WorkflowSnapshot, technicalGate).ReviewDocuments) != 0 || !reflect.DeepEqual(kept.Nodes["technical"].ReviewBatch, old.Nodes["technical"].ReviewBatch) {
		t.Fatal("blocked refresh modified the old receipt")
	}
	beforeDB, err := currentFile(kept, "database", "database-ddl", ".loopforge-delivery/draft/dba/建表.sql", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.RejectBy(1, kept.ID, domain.RejectRequest{NodeID: technicalGate, TargetID: "technical", Reason: "补交技术方案原件"}, NodeExpectation{NodeID: technicalGate, Status: "waiting_approval", Attempt: 2}); err != nil {
		t.Fatal(err)
	}
	kept, _ = e.repo.RunState(old.ID)
	if len(reviewNode(kept.WorkflowSnapshot, technicalGate).ReviewDocuments) != 2 || reviewNode(kept.WorkflowSnapshot, technicalGate).TaskPrompt != "只核对当轮技术方案与原SQL" || kept.Nodes["database"].Attempt != old.Nodes["database"].Attempt {
		t.Fatal("rework did not adopt display contract while preserving DBA")
	}
	if _, _, err := technicalReceipt(kept); err == nil {
		t.Fatal("new review accepted old producer without Markdown")
	}
	afterDB, err := currentFile(kept, "database", "database-ddl", ".loopforge-delivery/draft/dba/建表.sql", "text/plain")
	if err != nil || afterDB.ID != beforeDB.ID || afterDB.SHA256 != beforeDB.SHA256 || kept.Nodes["database"].Status != "succeeded" || kept.Nodes["technical"].ReviewBatch != nil {
		t.Fatalf("native rework: err=%v db=%s old=%s state=%+v batch=%+v", err, afterDB.ID, beforeDB.ID, kept.Nodes["database"], kept.Nodes["technical"].ReviewBatch)
	}
	count := 0
	for _, a := range kept.Artifacts {
		if a.NodeID != "upstream" {
			continue
		}
		count++
		if a.Stale || sha256Hex([]byte(a.Content)) != a.SHA256 || !slices.ContainsFunc(old.Artifacts, func(b domain.Artifact) bool { return b.ID == a.ID && b.SHA256 == a.SHA256 }) {
			t.Fatal("technical rework modified upstream history")
		}
	}
	gotProduct, _ := e.repo.RunState(product.ID)
	gotCases, _ := e.repo.RunState(cases.ID)
	if count != 62 || !reflect.DeepEqual(gotProduct.Nodes[productCheck].ReviewBatch, product.Nodes[productCheck].ReviewBatch) || !gotCases.Nodes["testplan"].ReviewBatch.Accepted || gotCases.Nodes["testplan"].ReviewBatch.Digest != caseBatch.Digest {
		t.Fatal("technical rework changed preserved artifacts or approved product/cases")
	}
}

func stageProduct(t *testing.T) (*Engine, domain.Run) {
	t.Helper()
	e, product := fixtureOriginals(t, "", true)
	for i := range product.Artifacts {
		a := &product.Artifacts[i]
		if a.Name == "product-evidence" && a.Attempt == 2 {
			setArtifactBody(a, []byte(`{"flowId":"F","status":"ready","acceptance":[{"id":"A1"},{"id":"A2"}]}`))
		}
	}
	var digest string
	for _, a := range product.Artifacts {
		if a.Name == "product-evidence" && a.Attempt == 2 {
			digest = a.SHA256
		}
	}
	for i := range product.Artifacts {
		a := &product.Artifacts[i]
		if a.Name == "ui-evidence" && a.Attempt == 2 {
			var ui map[string]any
			if json.Unmarshal([]byte(a.Content), &ui) != nil {
				t.Fatal("invalid UI fixture")
			}
			ui["productEvidenceSha256"] = digest
			setArtifactBody(a, canonicalJSON(ui))
		}
	}
	files, err := e.verifiedOriginals(product)
	if err != nil {
		t.Fatal(err)
	}
	product.Nodes[productCheck].ReviewBatch = originalBatch(product, files)
	product.Nodes[productCheck].ReviewBatch.Accepted = true
	product.Status, product.Nodes[productGate].Status = "succeeded", "succeeded"
	if err := e.repo.PutRun(product); err != nil {
		t.Fatal(err)
	}
	return e, product
}

func stageSample(t *testing.T, e *Engine, product domain.Run, technical, database bool) domain.Run {
	t.Helper()
	id, tag, gate, source := "cases", "cases-originals-v2", caseGate, "testplan"
	ids := []string{source, gate}
	if technical {
		id, tag, gate, source = "architecture", "technical-originals-v1", technicalGate, "technical"
		ids = []string{"database", source, gate}
	}
	w := domain.WorkflowDefinition{ID: id, ProjectID: product.ExecutionContext.ProjectID, Status: "published", Tags: []string{tag, "approved-product-v1:" + product.WorkflowID}}
	r := domain.Run{ID: "stage-" + id, WorkflowID: id, Status: "waiting", ExecutionContext: product.ExecutionContext, Nodes: map[string]*domain.NodeRun{}}
	r.ExecutionContext.ProductRunID, r.ExecutionContext.ProductReviewDigest = product.ID, product.Nodes[productCheck].ReviewBatch.Digest
	for i, key := range ids {
		n := domain.WorkflowNode{ID: key, Type: "agent"}
		r.Nodes[key] = &domain.NodeRun{NodeID: key, Status: "succeeded", Attempt: 2}
		if key == gate {
			n.Type, n.ReviewSource, n.RejectTo = "approval", source, ids[0]
			r.Nodes[key].Status = "waiting_approval"
		}
		w.Nodes = append(w.Nodes, n)
		if i > 0 {
			w.Edges = append(w.Edges, domain.WorkflowEdge{Source: ids[i-1], Target: key, When: "success"})
		}
	}
	r.WorkflowSnapshot = w
	inputs, err := e.ApprovedProductInputs(w, &r.ExecutionContext)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range inputs {
		r.Artifacts = append(r.Artifacts, newArtifact(r.ID, deliveryInputNode, 0, a.Name, a.Path, a.MediaType, []byte(a.Content)))
	}
	prd, _ := originalInput(r, "product")
	if technical {
		d := map[string]any{"flowId": "F", "status": "ready", "productDigest": prd.SHA256, "changesRequired": database, "reason": "无需调整表", "engine": "mysql", "version": "8.4", "design": "表结构", "rollback": "回退脚本"}
		docs := map[string]any{"database-design": "# 表设计\n"}
		r.Artifacts = append(r.Artifacts, newArtifact(r.ID, "database", 2, "database-design", ".loopforge-delivery/draft/dba/表设计.md", "text/markdown", []byte(docs["database-design"].(string))))
		if database {
			docs["database-ddl"] = "CREATE TABLE sample (id INT NOT NULL);"
			r.Artifacts = append(r.Artifacts, newArtifact(r.ID, "database", 2, "database-ddl", ".loopforge-delivery/draft/dba/建表.sql", "text/plain", []byte(docs["database-ddl"].(string))))
		}
		tc := map[string]any{"flowId": "F", "status": "ready", "productDigest": prd.SHA256, "databaseDigest": sha256Hex(canonicalJSON(map[string]any{"evidence": d, "documents": docs})), "missing": []string{}, "verificationLimits": []string{}, "repositories": []any{map[string]any{"id": "repo", "repoPath": "repo", "baseSha": strings.Repeat("a", 40), "access": "change", "workBranch": "feature/sample"}}, "services": []any{map[string]any{"id": "api", "repoId": "repo", "path": ".", "kind": "backend", "changeRequired": true, "buildCommand": "go build", "testCommand": "go test", "deployableIds": []any{}}}, "deployables": []any{}, "deliveryPolicy": map[string]any{"scope": "code_only"}, "acceptanceServices": map[string]any{"A1": []string{"api"}}}
		r.Artifacts = append(r.Artifacts, newArtifact(r.ID, "database", 2, "database-evidence", ".loopforge-delivery/draft/dba/evidence.json", "application/json", canonicalJSON(d)), newArtifact(r.ID, "technical", 2, "technical-evidence", ".loopforge-delivery/draft/tech/evidence.json", "application/json", canonicalJSON(tc)))
	} else {
		q := map[string]any{"flowId": "F", "status": "ready", "productDigest": prd.SHA256, "cases": []any{map[string]any{"id": "C1", "acceptanceId": "A1", "steps": []string{"调用接口"}, "expected": "成功"}, map[string]any{"id": "C2", "acceptanceId": "A2", "steps": []string{"读取结果"}, "expected": "完整"}}, "requiredCaseIds": []string{"C1", "C2"}}
		r.Artifacts = append(r.Artifacts, newArtifact(r.ID, source, 2, "test-plan", ".loopforge-delivery/draft/testplan/测试用例.md", "text/markdown", []byte("# 测试用例\nC1、C2\n")), newArtifact(r.ID, source, 2, "test-plan-evidence", ".loopforge-delivery/draft/testplan/evidence.json", "application/json", canonicalJSON(q)))
	}
	_, batch, _, err := stageOriginalReceipt(r, gate)
	if err != nil {
		t.Fatal(err)
	}
	r.Nodes[source].ReviewBatch = batch
	if err := e.repo.PutRun(r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestStageOriginalApprovalAndReferences(t *testing.T) {
	for _, technical := range []bool{false, true} {
		for _, database := range []bool{false, true} {
			e, product := stageProduct(t)
			r := stageSample(t, e, product, technical, database)
			gate, source := caseGate, "testplan"
			if technical {
				gate, source = technicalGate, "technical"
			}
			batch := r.Nodes[source].ReviewBatch
			decision := NodeExpectation{NodeID: gate, Status: "waiting_approval", Attempt: 2, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: slices.Clone(batch.Files)}}
			for _, bad := range []string{"missing", "subset", "digest", "attempt", "outsider"} {
				t.Run(source+"-"+bad, func(t *testing.T) {
					ex := decision
					choice := *ex.Review
					ex.Review = &choice
					actor := int64(1)
					switch bad {
					case "missing":
						ex.Review = nil
					case "subset":
						ex.Review.Files = ex.Review.Files[:1]
					case "digest":
						ex.Review.Digest = "old"
					case "attempt":
						ex.Attempt--
					case "outsider":
						actor = 99
					}
					if e.ApproveBy(actor, r.ID, gate, "", ex) == nil {
						t.Fatal("invalid approval accepted")
					}
				})
			}
			if len(StageReviewFiles(r, gate)) != len(batch.Files) {
				t.Fatal("assigned reviewer lost producer metadata")
			}
			if err := e.ApproveBy(1, r.ID, gate, "", decision); err != nil {
				t.Fatal(err)
			}
			r, _ = e.repo.RunState(r.ID)
			if !r.Nodes[source].ReviewBatch.Accepted || r.Nodes[gate].Status != "succeeded" {
				t.Fatal("missing approval")
			}
			if e.ApproveBy(1, r.ID, gate, "", decision) == nil {
				t.Fatal("duplicate approval accepted")
			}
			r.Status = "succeeded"
			if err := e.repo.PutRun(r); err != nil {
				t.Fatal(err)
			}
			if technical {
				consumer := domain.WorkflowDefinition{ID: "development", ProjectID: r.ExecutionContext.ProjectID, Status: "published", Tags: []string{"approved-technical-v1:" + r.WorkflowID}}
				ec := r.ExecutionContext
				ec.TechnicalRunID, ec.TechnicalReviewDigest = r.ID, batch.Digest
				files, err := e.ApprovedProductInputs(consumer, &ec)
				if err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"flow", "product", "product-evidence", "ui-evidence", "product-reference", "database-design", "database-evidence", "technical-evidence", "technical-reference"} {
					if !slices.ContainsFunc(files, func(a domain.Artifact) bool { return a.Name == name }) {
						t.Fatal("missing input", name)
					}
				}
				ec.TechnicalReviewDigest = "old"
				if _, err := e.ApprovedProductInputs(consumer, &ec); err == nil {
					t.Fatal("wrong technical revision accepted")
				}
			} else if _, _, err := approvedCases(r); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestStageOriginalEvidenceFences(t *testing.T) {
	e, product := stageProduct(t)
	for _, technical := range []bool{false, true} {
		r := stageSample(t, e, product, technical, true)
		for _, kind := range []string{"duplicate", "wrong-attempt", "changed", "flow", "coverage"} {
			var bad domain.Run
			raw, _ := json.Marshal(r)
			_ = json.Unmarshal(raw, &bad)
			gate, name := caseGate, "test-plan-evidence"
			if technical {
				gate, name = technicalGate, "technical-evidence"
			}
			for i := range bad.Artifacts {
				a := &bad.Artifacts[i]
				if a.Name != name {
					continue
				}
				switch kind {
				case "duplicate":
					bad.Artifacts = append(bad.Artifacts, *a)
				case "wrong-attempt":
					a.Attempt--
				case "changed":
					a.Content += " "
				case "flow", "coverage":
					v, _ := originalEvidence(*a)
					if kind == "flow" {
						v["flowId"] = "other"
					} else if technical {
						v["acceptanceServices"] = map[string]any{"foreign": []string{"api"}}
					} else {
						v["requiredCaseIds"] = []string{"C1"}
					}
					setArtifactBody(a, canonicalJSON(v))
				}
				break
			}
			if _, _, _, err := stageOriginalReceipt(bad, gate); err == nil {
				t.Fatal("invalid evidence accepted", technical, kind)
			}
		}
	}
}

func TestOriginalCanonicalJSONMatchesProducer(t *testing.T) {
	var value map[string]any
	decoder := json.NewDecoder(strings.NewReader(`{"unicode":"中\u2028\u2029<&\\u2028","float":1.0,"small":1e-5,"large":1e15,"big":1e16}`))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	expected := "{\"big\":1e+16,\"float\":1.0,\"large\":1000000000000000.0,\"small\":1e-05,\"unicode\":\"中\u2028\u2029<&\\\\u2028\"}"
	if string(canonicalJSON(value)) != expected {
		t.Fatalf("canonical JSON = %s", canonicalJSON(value))
	}
}

func TestStageOriginalConsumerDoesNotImportInheritedInputs(t *testing.T) {
	child := domain.Run{ID: "development", WorkflowSnapshot: domain.WorkflowDefinition{Tags: []string{"approved-technical-v1:architecture"}, Nodes: []domain.WorkflowNode{{ID: "package-test"}}}, Nodes: map[string]*domain.NodeRun{"package-test": {Status: "succeeded", Attempt: 2}}}
	for _, spec := range [][3]string{{deliveryInputNode, "database-design", "inherited"}, {"deleted", "old-output", "historical"}, {"package-test", "test-packages", "current"}} {
		a := newArtifact(child.ID, spec[0], 2, spec[1], spec[1]+".json", "application/json", []byte(spec[2]))
		child.Artifacts = append(child.Artifacts, a)
	}
	stale := child.Artifacts[2]
	stale.ID, stale.Attempt, stale.Name = "stale", 1, "stale-package"
	child.Artifacts = append(child.Artifacts, stale)
	files, err := importChildArtifacts("parent", domain.WorkflowNode{ID: "development"}, 3, child)
	if err != nil || len(files) != 1 || files[0].Name != "test-packages" || files[0].Content != "current" {
		t.Fatalf("inherited originals leaked into parent: %+v %v", files, err)
	}
}

func TestStageOriginalDownstreamKeepsLegacyApproval(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		e, product := stageProduct(t)
		tech := stageSample(t, e, product, true, false)
		tech.Nodes[technicalGate].Status, tech.Status = "succeeded", "succeeded"
		tech.Nodes["technical"].ReviewBatch.Accepted = true
		if err := e.repo.PutRun(tech); err != nil {
			t.Fatal(err)
		}
		cases := stageSample(t, e, product, false, false)
		source := "testplan"
		if legacy {
			source = caseCheck
			cases.WorkflowSnapshot.Tags[0] = "cases-originals-v1"
			cases.WorkflowSnapshot.Nodes[1].ReviewSource = ""
			cases.WorkflowSnapshot.Nodes = append(cases.WorkflowSnapshot.Nodes, domain.WorkflowNode{ID: caseCheck, Type: "script"})
			cases.WorkflowSnapshot.Edges = []domain.WorkflowEdge{{Source: "testplan", Target: caseCheck}, {Source: caseCheck, Target: caseGate}}
			cases.Nodes[caseCheck] = &domain.NodeRun{NodeID: caseCheck, Status: "succeeded", Attempt: 2}
			doc, _ := currentFile(cases, "testplan", "test-plan", ".loopforge-delivery/draft/testplan/测试用例.md", "text/markdown")
			ev, _ := currentFile(cases, "testplan", "test-plan-evidence", ".loopforge-delivery/draft/testplan/evidence.json", "application/json")
			data, _ := originalEvidence(ev)
			body := canonicalJSON(map[string]any{"productReference": productRef{product.ID, product.Nodes[productCheck].ReviewBatch.Digest}, "evidence": data, "document": doc.Content})
			cases.Artifacts = append(cases.Artifacts, newArtifact(cases.ID, caseCheck, 2, "test-plan-package", ".loopforge-delivery/test-plan-package.json", "application/json", body))
			_, batch, err := caseReceipt(cases)
			if err != nil {
				t.Fatal(err)
			}
			cases.Nodes[source].ReviewBatch = batch
		}
		cases.Nodes[source].ReviewBatch.Accepted = true
		cases.Nodes[caseGate].Status, cases.Status = "succeeded", "succeeded"
		if err := e.repo.PutRun(cases); err != nil {
			t.Fatal(err)
		}
		oldDigest := cases.Nodes[source].ReviewBatch.Digest
		_, caseRef, err := approvedCases(cases)
		if err != nil {
			t.Fatal(err)
		}
		devW := domain.WorkflowDefinition{ID: "development", ProjectID: product.ExecutionContext.ProjectID, Status: "published", Tags: []string{"approved-technical-v1:" + tech.WorkflowID}}
		ec := product.ExecutionContext
		ec.TechnicalRunID, ec.TechnicalReviewDigest = tech.ID, tech.Nodes["technical"].ReviewBatch.Digest
		inputs, err := e.ApprovedProductInputs(devW, &ec)
		if err != nil {
			t.Fatal(err)
		}
		devW.Nodes = []domain.WorkflowNode{{ID: "package-test", Type: "script"}}
		dev := domain.Run{ID: "dev", WorkflowID: devW.ID, WorkflowSnapshot: devW, ExecutionContext: ec, Status: "succeeded", Nodes: map[string]*domain.NodeRun{"package-test": {NodeID: "package-test", Status: "succeeded", Attempt: 1}}}
		for _, a := range inputs {
			dev.Artifacts = append(dev.Artifacts, newArtifact(dev.ID, deliveryInputNode, 0, a.Name, a.Path, a.MediaType, []byte(a.Content)))
		}
		build := newArtifact(dev.ID, "package-test", 1, "test-packages", ".loopforge-delivery/test-packages.json", "application/json", canonicalJSON(map[string]any{"productReference": productRef{ec.ProductRunID, ec.ProductReviewDigest}, "technicalReference": productRef{ec.TechnicalRunID, ec.TechnicalReviewDigest}, "baseId": ec.TechnicalRunID, "planDigest": ec.TechnicalReviewDigest}))
		dev.Artifacts = append(dev.Artifacts, build)
		if err := e.repo.PutRun(dev); err != nil {
			t.Fatal(err)
		}
		for _, phase := range []string{"testing", "acceptance"} {
			w := domain.WorkflowDefinition{ID: phase, ProjectID: devW.ProjectID, Status: "published", Tags: []string{"approved-technical-v1:" + tech.WorkflowID, "approved-cases-v1:" + cases.WorkflowID, "build-input-v1:" + devW.ID}}
			selected := ec
			selected.CasesRunID, selected.CasesReviewDigest, selected.DevelopmentRunID, selected.TestPackagesArtifactID = cases.ID, caseRef.Digest, dev.ID, build.ID
			files, err := e.ApprovedProductInputs(w, &selected)
			if err != nil {
				t.Fatal(legacy, phase, err)
			}
			for _, name := range []string{"flow", "product", "technical-reference", "database-design", "technical-evidence", "test-plan", "test-plan-evidence", "cases-reference", "test-packages"} {
				if !slices.ContainsFunc(files, func(a domain.Artifact) bool { return a.Name == name }) {
					t.Fatal("missing downstream input", name)
				}
			}
			for _, name := range []string{"base", "database-input", "test-plan-package"} {
				if slices.ContainsFunc(files, func(a domain.Artifact) bool { return a.Name == name }) {
					t.Fatal("legacy package leaked into new handoff", name)
				}
			}
			if cases.Nodes[source].ReviewBatch.Digest != oldDigest {
				t.Fatal("old approval was rewritten")
			}
			selected.CasesReviewDigest = "wrong"
			if _, err := e.ApprovedProductInputs(w, &selected); err == nil {
				t.Fatal("wrong case revision accepted")
			}
		}
	}
}
