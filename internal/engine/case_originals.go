package engine

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"agentflow/internal/domain"
)

const caseCheck = "test-plan-check"
const caseGate = "test-plan-approval"
const caseKind = "case-originals"

var errCases = errors.New("请核对当前需求已审核的用例、提测包和产品版本")

func caseOriginals(w domain.WorkflowDefinition) bool {
	return slices.Contains(w.Tags, "cases-originals-v1") || originalCasesV2(w)
}

func workflowTag(w domain.WorkflowDefinition, prefix string) string {
	for _, tag := range w.Tags {
		if id, ok := strings.CutPrefix(tag, prefix); ok {
			return id
		}
	}
	return ""
}
func testConsumer(w domain.WorkflowDefinition) bool {
	return workflowTag(w, "approved-cases-v1:") != ""
}

func currentFile(r domain.Run, node, name, path, media string) (domain.Artifact, error) {
	var file domain.Artifact
	n := r.Nodes[node]
	if n == nil || n.Status != "succeeded" || n.Attempt < 1 || reviewNode(r.WorkflowSnapshot, node).ID == "" {
		return file, errCases
	}
	for _, a := range r.Artifacts {
		if a.NodeID != node || a.Attempt != n.Attempt || a.Name != name {
			continue
		}
		if a.ID == "" || file.ID != "" || a.RunID != r.ID || a.RepositoryDir != "" || a.MediaType != media || a.Path != path || a.Stale || a.Content == "" || a.Size != int64(len(a.Content)) || sha256Hex([]byte(a.Content)) != a.SHA256 {
			return file, errCases
		}
		file = a
	}
	if file.ID == "" {
		return file, errCases
	}
	return file, nil
}

// Normal case approval shows the original Markdown. Bind the verified
// package to those exact bytes and to this approval attempt.
func caseReceipt(r domain.Run) (domain.Artifact, *domain.ReviewBatch, error) {
	if originalCasesV2(r.WorkflowSnapshot) {
		return caseReceiptV2(r)
	}
	w := r.WorkflowSnapshot
	ec := r.ExecutionContext
	doc, err := currentFile(r, "testplan", "test-plan", ".loopforge-delivery/draft/testplan/测试用例.md", "text/markdown")
	if err != nil {
		return doc, nil, err
	}
	pkg, err := currentFile(r, caseCheck, "test-plan-package", ".loopforge-delivery/test-plan-package.json", "application/json")
	if err != nil {
		return pkg, nil, err
	}
	var data struct {
		Document         string
		ProductReference productRef
		Evidence         json.RawMessage
	}
	n := r.Nodes[caseGate]
	if alignOnlyRun(r) || !caseOriginals(w) || productConsumer(w) == "" || reviewNode(w, caseGate).Type != "approval" || !ancestors(w, caseGate)[caseCheck] || !ancestors(w, caseCheck)["testplan"] || n == nil || n.Attempt <= 0 || ec.ProductRunID == "" || ec.ProductReviewDigest == "" ||
		json.Unmarshal([]byte(pkg.Content), &data) != nil || data.Document != doc.Content || data.ProductReference != (productRef{ec.ProductRunID, ec.ProductReviewDigest}) {
		return pkg, nil, errCases
	}
	ev, err := currentFile(r, "testplan", "test-plan-evidence", ".loopforge-delivery/draft/testplan/evidence.json", "application/json")
	if err != nil {
		return pkg, nil, err
	}
	var actual, packed any
	if json.Unmarshal([]byte(ev.Content), &actual) != nil || json.Unmarshal(data.Evidence, &packed) != nil || actual == nil {
		return pkg, nil, errCases
	}
	a, _ := json.Marshal(actual)
	b, _ := json.Marshal(packed)
	if string(a) != string(b) {
		return pkg, nil, errCases
	}
	raw, _ := json.Marshal([]any{r.ID, w.ID, ec.ProjectID, ec.IssueID, ec.ParentRunID, n.Attempt, pkg.ID, pkg.SHA256, pkg.Attempt, doc.ID, doc.SHA256, doc.Attempt, ev.ID, ev.SHA256})
	batch := &domain.ReviewBatch{Kind: caseKind, Digest: sha256Hex(raw), Files: []domain.ReviewFile{{ID: doc.ID, SHA256: doc.SHA256}, {ID: pkg.ID, SHA256: pkg.SHA256}}}
	return pkg, batch, nil
}

func approvedCases(r domain.Run) (domain.Artifact, productRef, error) {
	pkg, batch, err := caseReceipt(r)
	if err != nil || r.Status != "succeeded" || r.Nodes[caseGate].Status != "succeeded" {
		return pkg, productRef{}, errCases
	}
	source := caseCheck
	if originalCasesV2(r.WorkflowSnapshot) {
		source = "testplan"
	}
	stored := r.Nodes[source].ReviewBatch
	if stored == nil || !stored.Accepted || stored.Kind != batch.Kind || stored.Digest != batch.Digest || !slices.Equal(stored.Files, batch.Files) {
		return pkg, productRef{}, errCases
	}
	return pkg, productRef{r.ID, batch.Digest}, nil
}

// Never export case bodies to development. Only the downstream testing
// workflow receives the approved package.
func caseReference(parentID string, node domain.WorkflowNode, attempt int, child domain.Run) ([]domain.Artifact, error) {
	_, ref, err := approvedCases(child)
	if err != nil || child.ExecutionContext.ParentRunID != parentID || child.ExecutionContext.ParentNodeID != node.ID || node.SOPWorkflowID != child.WorkflowID || len(node.ArtifactOutputs) != 0 {
		return nil, errCases
	}
	raw, _ := json.Marshal(ref)
	return []domain.Artifact{newArtifact(parentID, node.ID, attempt, "cases-reference", ".loopforge-delivery/cases-reference.json", "application/json", raw)}, nil
}

func (e *Engine) testingInputs(w domain.WorkflowDefinition, ec *domain.TelemetryContext) ([]domain.Artifact, error) {
	casesID, devID := workflowTag(w, "approved-cases-v1:"), workflowTag(w, "build-input-v1:")
	if w.Generic || w.Shared || w.Disabled || w.Status != "published" || casesID == "" || devID == "" || ec.ProjectID == "" || w.ProjectID != ec.ProjectID || ec.IssueID == "" || ec.IsEvolutionReplay() || ec.ScheduleJobID != "" || ec.SharedScheduleID != "" {
		return nil, errCases
	}
	var parent domain.Run
	nested := ec.ParentRunID != ""
	if nested {
		var ok bool
		parent, ok = e.repo.RunState(ec.ParentRunID)
		if !ok || parent.ExecutionContext.ProjectID != ec.ProjectID || parent.ExecutionContext.IssueID != ec.IssueID || parent.ExecutionContext.ResponsibleUserID != ec.ResponsibleUserID || workspaceRunID(parent) != ec.WorkspaceRunID || reviewNode(parent.WorkflowSnapshot, ec.ParentNodeID).SOPWorkflowID != w.ID {
			return nil, errCases
		}
		prior := ancestors(parent.WorkflowSnapshot, ec.ParentNodeID)
		for _, id := range []string{"cases", "development"} {
			n := parent.Nodes[id]
			if !prior[id] || n == nil || n.ChildRunID == "" || n.Attempt <= 0 || n.Status != "succeeded" {
				return nil, errCases
			}
		}
		a, err := currentFile(parent, "cases", "cases-reference", ".loopforge-delivery/cases-reference.json", "application/json")
		var ref productRef
		if err != nil || json.Unmarshal([]byte(a.Content), &ref) != nil || ref.RunID != parent.Nodes["cases"].ChildRunID || ref.Digest == "" {
			return nil, errCases
		}
		dev := parent.Nodes["development"].ChildRunID
		if ec.CasesRunID != "" && (ec.CasesRunID != ref.RunID || ec.CasesReviewDigest != ref.Digest || ec.DevelopmentRunID != dev) {
			return nil, errCases
		}
		ec.CasesRunID, ec.CasesReviewDigest, ec.DevelopmentRunID = ref.RunID, ref.Digest, dev
	} else if ec.WorkspaceRunID != "" || ec.CasesRunID == "" || ec.CasesReviewDigest == "" || ec.DevelopmentRunID == "" || ec.TestPackagesArtifactID == "" {
		return nil, errCases
	}
	p, ok := e.repo.Project(ec.ProjectID)
	u, found := e.repo.User(ec.ResponsibleUserID)
	if !ok || !found || u.Disabled() || p.ArchivedAt != nil {
		return nil, errCases
	}
	load := func(id, wf, step string) (domain.Run, bool) {
		r, ok := e.repo.RunProgress(id)
		c := r.ExecutionContext
		if !ok || r.IsWorkspace() || r.WorkflowSnapshot.Generic || r.WorkflowSnapshot.Shared || r.Status != "succeeded" || r.WorkflowID != wf || r.WorkflowSnapshot.ID != wf || r.WorkflowSnapshot.ProjectID != p.ID || c.IsEvolutionReplay() || c.IssueID != ec.IssueID || c.ProjectID != ec.ProjectID || !e.repo.IsPlatformAdmin(u.LoginName) && (!p.HasWritableMember(u.ID) || p.OwnerID != u.ID && c.ResponsibleUserID != u.ID) {
			return domain.Run{}, false
		}
		if nested && (c.ParentRunID != parent.ID || c.ParentNodeID != step || workspaceRunID(r) != ec.WorkspaceRunID || reviewNode(parent.WorkflowSnapshot, step).SOPWorkflowID != wf) {
			return domain.Run{}, false
		}
		full, ok := e.repo.RunState(id)
		return full, ok && full.Revision == r.Revision
	}
	cases, ok := load(ec.CasesRunID, casesID, "cases")
	if !ok || !caseOriginals(cases.WorkflowSnapshot) || testConsumer(cases.WorkflowSnapshot) || productConsumer(cases.WorkflowSnapshot) == "" || e.checkProductInputs(cases) != nil {
		return nil, errCases
	}
	pkg, ref, err := approvedCases(cases)
	if err != nil || ref.Digest != ec.CasesReviewDigest {
		return nil, errCases
	}
	dev, ok := load(ec.DevelopmentRunID, devID, "development")
	if !ok {
		return nil, errCases
	}
	build, err := currentFile(dev, "package-test", "test-packages", ".loopforge-delivery/test-packages.json", "application/json")
	if err != nil || ec.TestPackagesArtifactID != "" && ec.TestPackagesArtifactID != build.ID {
		return nil, errCases
	}
	var data struct{ ProductReference productRef }
	prod := productRef{cases.ExecutionContext.ProductRunID, cases.ExecutionContext.ProductReviewDigest}
	if json.Unmarshal([]byte(build.Content), &data) != nil || data.ProductReference != prod {
		return nil, errCases
	}
	if nested {
		imported, err := currentFile(parent, "development", "test-packages", build.Path, build.MediaType)
		if err != nil || imported.SHA256 != build.SHA256 {
			return nil, errCases
		}
	}
	ec.TestPackagesArtifactID = build.ID
	caseRaw, _ := json.Marshal(ref)
	prodRaw, _ := json.Marshal(prod)
	return []domain.Artifact{pkg, build, newArtifact(cases.ID, deliveryInputNode, 0, "cases-reference", ".loopforge-delivery/cases-reference.json", "application/json", caseRaw), newArtifact(cases.ID, deliveryInputNode, 0, "product-reference", ".loopforge-delivery/product-reference.json", "application/json", prodRaw)}, nil
}
