package engine

import (
	"strings"

	"agentflow/internal/domain"
)

func caseReceiptV2(r domain.Run) (domain.Artifact, *domain.ReviewBatch, error) {
	var empty domain.Artifact
	w := r.WorkflowSnapshot
	if !originalCasesV2(w) || w.Generic || w.Shared || w.ID != r.WorkflowID || w.ProjectID == "" || w.ProjectID != r.ExecutionContext.ProjectID || reviewNode(w, caseGate).ReviewSource != "testplan" || !ancestors(w, caseGate)["testplan"] {
		return empty, nil, errCases
	}
	doc, err := currentFile(r, "testplan", "test-plan", ".loopforge-delivery/draft/testplan/测试用例.md", "text/markdown")
	if err != nil || strings.TrimSpace(doc.Content) == "" {
		return empty, nil, errCases
	}
	ev, err := currentFile(r, "testplan", "test-plan-evidence", ".loopforge-delivery/draft/testplan/evidence.json", "application/json")
	if err != nil {
		return empty, nil, errCases
	}
	q, err := originalEvidence(ev)
	if err != nil {
		return empty, nil, errCases
	}
	flow, err := originalInput(r, "flow")
	if err != nil {
		return empty, nil, errCases
	}
	f, err := originalEvidence(flow)
	if err != nil || !nonemptyText(f["flowId"]) || q["flowId"] != f["flowId"] || q["status"] != "ready" {
		return empty, nil, errCases
	}
	product, err := originalInput(r, "product")
	if err != nil || q["productDigest"] != product.SHA256 || r.ExecutionContext.ProductRunID == "" || r.ExecutionContext.ProductReviewDigest == "" {
		return empty, nil, errCases
	}
	productEvidence, err := originalInput(r, "product-evidence")
	if err != nil {
		return empty, nil, errCases
	}
	p, err := originalEvidence(productEvidence)
	if err != nil || validateCaseEvidence(q, p) != nil {
		return empty, nil, errCases
	}
	files, err := stageDocumentFiles(r, caseGate, []domain.Artifact{doc, ev}, false)
	if err != nil {
		return empty, nil, err
	}
	batch, err := reviewedStageBatch(r, caseGate, caseOriginalKind, files)
	return doc, batch, err
}

func validateCaseEvidence(evidence, product map[string]any) error {
	acceptance, ok := product["acceptance"].([]any)
	if !ok || len(acceptance) == 0 {
		return errCases
	}
	aids := map[string]bool{}
	for _, entry := range acceptance {
		a, ok := entry.(map[string]any)
		if !ok || !nonemptyText(a["id"]) || aids[a["id"].(string)] {
			return errCases
		}
		aids[a["id"].(string)] = true
	}
	cases, ok := evidence["cases"].([]any)
	if !ok || len(cases) == 0 {
		return errCases
	}
	byID := map[string]string{}
	for _, entry := range cases {
		c, ok := entry.(map[string]any)
		if !ok || !nonemptyText(c["id"]) || !nonemptyText(c["acceptanceId"]) || !nonemptyText(c["expected"]) {
			return errCases
		}
		id, aid := c["id"].(string), c["acceptanceId"].(string)
		if byID[id] != "" || !aids[aid] {
			return errCases
		}
		if _, ok := evidenceStrings(c["steps"], false); !ok {
			return errCases
		}
		byID[id] = aid
	}
	required, ok := evidenceStrings(evidence["requiredCaseIds"], false)
	if !ok {
		return errCases
	}
	seen, covered := map[string]bool{}, map[string]bool{}
	for _, id := range required {
		if seen[id] || byID[id] == "" {
			return errCases
		}
		seen[id], covered[byID[id]] = true, true
	}
	if len(covered) != len(aids) {
		return errCases
	}
	return nil
}
