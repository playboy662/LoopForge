package engine

import (
	"encoding/json"
	"strings"

	"agentflow/internal/domain"
)

// Stage references come from this parent's completed node, never a workspace
// filename or the latest run with a matching workflow name.
func (e *Engine) approvedStageSource(w domain.WorkflowDefinition, ec domain.TelemetryContext, workflowID, step, name string, selected productRef) (domain.Run, productRef, error) {
	if workflowID == "" || ec.ProjectID == "" || ec.IssueID == "" || w.ProjectID != ec.ProjectID || w.Shared || w.Generic || w.Disabled || w.Status != "published" || ec.IsEvolutionReplay() || ec.ScheduleJobID != "" || ec.SharedScheduleID != "" {
		return domain.Run{}, productRef{}, errTechnical
	}
	if ec.ParentRunID != "" {
		parent, ok := e.repo.RunState(ec.ParentRunID)
		if !ok || parent.ExecutionContext.ProjectID != ec.ProjectID || parent.ExecutionContext.IssueID != ec.IssueID || parent.ExecutionContext.ResponsibleUserID != ec.ResponsibleUserID || workspaceRunID(parent) != ec.WorkspaceRunID || reviewNode(parent.WorkflowSnapshot, ec.ParentNodeID).SOPWorkflowID != w.ID || !ancestors(parent.WorkflowSnapshot, ec.ParentNodeID)[step] {
			return domain.Run{}, productRef{}, errTechnical
		}
		n := parent.Nodes[step]
		if n == nil || n.Status != "succeeded" || n.Attempt < 1 || n.ChildRunID == "" || reviewNode(parent.WorkflowSnapshot, step).SOPWorkflowID != workflowID {
			return domain.Run{}, productRef{}, errTechnical
		}
		actual := productRef{RunID: n.ChildRunID}
		if name != "" {
			a, err := currentFile(parent, step, name, ".loopforge-delivery/"+name+".json", "application/json")
			if err != nil || json.Unmarshal([]byte(a.Content), &actual) != nil || actual.RunID != n.ChildRunID || actual.Digest == "" {
				return domain.Run{}, productRef{}, errTechnical
			}
		}
		if selected.RunID != "" && selected != actual {
			return domain.Run{}, productRef{}, errTechnical
		}
		selected = actual
	} else if ec.WorkspaceRunID != "" || selected.RunID == "" || name != "" && selected.Digest == "" {
		return domain.Run{}, productRef{}, errTechnical
	}
	src, ok := e.repo.RunProgress(selected.RunID)
	p, exists := e.repo.Project(ec.ProjectID)
	u, userExists := e.repo.User(ec.ResponsibleUserID)
	if ec.DeliveryMode == workspaceDeliveryMode && src.ExecutionContext.DeliveryMode != workspaceDeliveryMode || src.ExecutionContext.DeliveryMode == workspaceDeliveryMode && ec.DeliveryMode != workspaceDeliveryMode {
		return domain.Run{}, productRef{}, errTechnical
	}
	if !ok || !exists || !userExists || p.ArchivedAt != nil || u.Disabled() || src.Status != "succeeded" || src.IsWorkspace() || src.WorkflowID != workflowID || src.WorkflowSnapshot.ID != workflowID || src.WorkflowSnapshot.ProjectID != ec.ProjectID || src.WorkflowSnapshot.Shared || src.WorkflowSnapshot.Generic || src.ExecutionContext.ProjectID != ec.ProjectID || src.ExecutionContext.IssueID != ec.IssueID || src.ExecutionContext.IsEvolutionReplay() || !e.repo.IsPlatformAdmin(u.LoginName) && (!p.HasWritableMember(u.ID) || p.OwnerID != u.ID && src.ExecutionContext.ResponsibleUserID != u.ID) {
		return domain.Run{}, productRef{}, errTechnical
	}
	if ec.ParentRunID != "" && (src.ExecutionContext.ParentRunID != ec.ParentRunID || src.ExecutionContext.ParentNodeID != step || workspaceRunID(src) != ec.WorkspaceRunID) {
		return domain.Run{}, productRef{}, errTechnical
	}
	full, ok := e.repo.RunState(src.ID)
	if !ok || full.Revision != src.Revision {
		return domain.Run{}, productRef{}, errTechnical
	}
	return full, selected, nil
}

func (e *Engine) technicalInputs(w domain.WorkflowDefinition, ec *domain.TelemetryContext) ([]domain.Artifact, error) {
	if technicalOriginals(w) || originalProduct(w) || caseOriginals(w) || managedDelivery(w) {
		return nil, errTechnical
	}
	tech, ref, err := e.approvedStageSource(w, *ec, technicalConsumer(w), "architecture", "technical-reference", productRef{ec.TechnicalRunID, ec.TechnicalReviewDigest})
	if err != nil || e.checkProductInputs(tech) != nil {
		return nil, errTechnical
	}
	technical, accepted, err := approvedTechnical(tech)
	if err != nil || accepted != ref {
		return nil, errTechnical
	}
	ec.TechnicalRunID, ec.TechnicalReviewDigest = ref.RunID, ref.Digest
	productSelection := productRef{tech.ExecutionContext.ProductRunID, tech.ExecutionContext.ProductReviewDigest}
	if ec.ProductRunID != "" && (ec.ProductRunID != productSelection.RunID || ec.ProductReviewDigest != productSelection.Digest) {
		return nil, errTechnical
	}
	// Reuse product admission with the same identity checks and immutable IDs.
	productView := w
	productView.Tags = nil
	for _, tag := range w.Tags {
		if !strings.HasPrefix(tag, "approved-cases-v1:") && !strings.HasPrefix(tag, "approved-technical-v1:") && !strings.HasPrefix(tag, "approved-product-v1:") && !strings.HasPrefix(tag, "build-input-v1:") {
			productView.Tags = append(productView.Tags, tag)
		}
	}
	productID := productConsumer(tech.WorkflowSnapshot)
	if productID == "" {
		return nil, errTechnical
	}
	productView.Tags = append(productView.Tags, "approved-product-v1:"+productID)
	productContext := *ec
	productContext.ProductRunID, productContext.ProductReviewDigest = productSelection.RunID, productSelection.Digest
	productContext.CasesRunID, productContext.CasesReviewDigest, productContext.DevelopmentRunID, productContext.TestPackagesArtifactID = "", "", "", ""
	inputs, err := e.approvedProductInputs(productView, &productContext)
	if err != nil {
		return nil, err
	}
	ec.ProductRunID, ec.ProductReviewDigest = productContext.ProductRunID, productContext.ProductReviewDigest
	inputs = append(inputs, technical...)
	inputs = append(inputs, newArtifact(tech.ID, deliveryInputNode, 0, "technical-reference", ".loopforge-delivery/technical-reference.json", "application/json", canonicalJSON(ref)))
	if !testConsumer(w) {
		if ec.CasesRunID != "" || ec.CasesReviewDigest != "" || ec.DevelopmentRunID != "" || ec.TestPackagesArtifactID != "" {
			return nil, errCases
		}
		return inputs, nil
	}
	cases, caseRef, err := e.approvedStageSource(w, *ec, workflowTag(w, "approved-cases-v1:"), "cases", "cases-reference", productRef{ec.CasesRunID, ec.CasesReviewDigest})
	if err != nil || e.checkProductInputs(cases) != nil || cases.ExecutionContext.ProductRunID != productSelection.RunID || cases.ExecutionContext.ProductReviewDigest != productSelection.Digest {
		return nil, errCases
	}
	_, approved, err := approvedCases(cases)
	if err != nil || approved != caseRef {
		return nil, errCases
	}
	// Legacy v1 approval is still verified against its original package, but
	// new consumers receive only its two byte-identical producer originals.
	doc, err := currentFile(cases, "testplan", "test-plan", ".loopforge-delivery/draft/testplan/测试用例.md", "text/markdown")
	if err != nil {
		return nil, errCases
	}
	evidence, err := currentFile(cases, "testplan", "test-plan-evidence", ".loopforge-delivery/draft/testplan/evidence.json", "application/json")
	if err != nil {
		return nil, errCases
	}
	inputs = append(inputs, doc, evidence, newArtifact(cases.ID, deliveryInputNode, 0, "cases-reference", ".loopforge-delivery/cases-reference.json", "application/json", canonicalJSON(caseRef)))
	ec.CasesRunID, ec.CasesReviewDigest = caseRef.RunID, caseRef.Digest
	dev, _, err := e.approvedStageSource(w, *ec, workflowTag(w, "build-input-v1:"), "development", "", productRef{ec.DevelopmentRunID, ""})
	if err != nil || dev.ExecutionContext.ProductRunID != productSelection.RunID || dev.ExecutionContext.ProductReviewDigest != productSelection.Digest || dev.ExecutionContext.TechnicalRunID != ref.RunID || dev.ExecutionContext.TechnicalReviewDigest != ref.Digest {
		return nil, errCases
	}
	build, err := currentFile(dev, "package-test", "test-packages", ".loopforge-delivery/test-packages.json", "application/json")
	if err != nil || ec.TestPackagesArtifactID != "" && ec.TestPackagesArtifactID != build.ID {
		return nil, errCases
	}
	var metadata struct {
		ProductReference   productRef
		TechnicalReference productRef
		BaseID             string
		PlanDigest         string
	}
	if json.Unmarshal([]byte(build.Content), &metadata) != nil || metadata.ProductReference != productSelection || metadata.TechnicalReference != ref || metadata.BaseID != ref.RunID || metadata.PlanDigest != ref.Digest {
		return nil, errCases
	}
	if ec.ParentRunID != "" {
		parent, ok := e.repo.RunState(ec.ParentRunID)
		if !ok {
			return nil, errCases
		}
		imported, err := currentFile(parent, "development", "test-packages", build.Path, build.MediaType)
		if err != nil || imported.SHA256 != build.SHA256 {
			return nil, errCases
		}
	}
	ec.DevelopmentRunID, ec.TestPackagesArtifactID = dev.ID, build.ID
	inputs = append(inputs, build)
	if ec.DeliveryMode == workspaceDeliveryMode {
		release, err := workspaceBuildInputs(dev, build)
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, release...)
		if w.BuiltinOrigin.Source == "generic-dualrepo-delivery" {
			qa, err := e.workspaceQAInputs(w, ec, build)
			if err != nil {
				return nil, err
			}
			inputs = append(inputs, qa...)
		}
	}
	return inputs, nil
}
