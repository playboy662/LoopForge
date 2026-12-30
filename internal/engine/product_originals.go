package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"agentflow/internal/domain"
)

// Only the private, opt-in product graph uses original producer files.
// Unlike a delivery review envelope, the reviewer does not own those files.
const productOriginals = "product-originals"
const productCheck = "product-check"
const productGate = "product-approval"

func originalProduct(w domain.WorkflowDefinition) bool {
	return slices.Contains(w.Tags, "product-originals-v1")
}

func productConsumer(w domain.WorkflowDefinition) string {
	return workflowTag(w, "approved-product-v1:")
}

type productFile struct{ node, name, path, media string }

var productFiles = []productFile{
	{"start", "flow", ".loopforge-delivery/flow.json", "application/json"},
	{"product-stage", "product-evidence", ".loopforge-delivery/draft/product.json", "application/json"},
	{"ui", "ui-evidence", ".loopforge-delivery/draft/ui.json", "application/json"},
	{"product-stage", "product", ".loopforge-delivery/draft/product/PRD.md", "text/markdown"},
	{"ui", "prototype", ".loopforge-delivery/draft/prototype/index.html", "text/html"},
}

var errOriginals = errors.New("本轮产品原件、身份或审核版本不一致，请核对本次交接")

// Match only current producers still present in the frozen graph. Removed
// nodes can retain historical state and attachments after a LOOP refresh.
func originalFiles(r domain.Run) ([]domain.Artifact, error) {
	w := r.WorkflowSnapshot
	ec := r.ExecutionContext
	if r.ID == "" || !originalProduct(w) || w.Generic || w.Shared || w.ProjectID == "" || w.ProjectID != ec.ProjectID || w.ID != r.WorkflowID || ec.IssueID == "" || ec.IsEvolutionReplay() || r.IsWorkspace() || alignOnlyRun(r) {
		return nil, errOriginals
	}
	gate := reviewNode(w, productGate)
	if gate.Type != "approval" || gate.ReviewSource != productCheck || r.Nodes[productGate] == nil || r.Nodes[productGate].Attempt <= 0 {
		return nil, errOriginals
	}
	previous := ""
	for _, id := range []string{"start", "product-stage", "ui", productCheck, productGate} {
		step := reviewNode(w, id)
		n := r.Nodes[id]
		if step.ID == "" || id != productGate && id != "start" && step.Type != "agent" || n == nil || n.Attempt <= 0 || id != productGate && n.Status != "succeeded" || previous != "" && !ancestors(w, id)[previous] {
			return nil, errOriginals
		}
		previous = id
	}
	var files []domain.Artifact
	seen := map[string]bool{}
	for _, spec := range productFiles {
		var match domain.Artifact
		for _, a := range r.Artifacts {
			if a.NodeID != spec.node || a.Name != spec.name || a.Attempt != r.Nodes[spec.node].Attempt {
				continue
			}
			if match.ID != "" || a.ID == "" || seen[a.ID] || a.RunID != r.ID || a.Path != spec.path || a.MediaType != spec.media || a.RepositoryDir != "" || a.Stale || a.Size <= 0 || a.SHA256 == "" {
				return nil, errOriginals
			}
			match = a
		}
		if match.ID == "" {
			if spec.name == "prototype" {
				break
			}
			return nil, fmt.Errorf("%w：缺少 %s 的当前附件 %s", errOriginals, spec.node, spec.name)
		}
		seen[match.ID] = true
		files = append(files, match)
	}
	return files, nil
}

func originalBatch(r domain.Run, files []domain.Artifact) *domain.ReviewBatch {
	b := &domain.ReviewBatch{Kind: productOriginals, NoUI: len(files) == 4}
	for _, a := range files[3:] {
		b.Files = append(b.Files, domain.ReviewFile{ID: a.ID, SHA256: a.SHA256})
	}
	// Bind the two visible originals and their internal evidence, including
	// the gate attempt even when a replay produced byte-identical documents.
	ec := r.ExecutionContext
	keys := []any{r.ID, r.WorkflowID, ec.ProjectID, ec.IssueID, ec.ParentRunID, workspaceRunID(r), r.Nodes[productGate].Attempt, r.Nodes[productCheck].Attempt}
	for _, a := range files {
		keys = append(keys, a.NodeID, a.Attempt, a.ID, a.SHA256)
	}
	data, _ := json.Marshal(keys)
	b.Digest = sha256Hex(data)
	return b
}

func matchesOriginalBatch(r domain.Run, b *domain.ReviewBatch, files []domain.Artifact) bool {
	if b == nil || b.Kind != productOriginals {
		return false
	}
	expected := originalBatch(r, files)
	return b.NoUI == expected.NoUI && b.Digest == expected.Digest && slices.Equal(b.Files, expected.Files)
}

// ProductReviewFiles returns only the files exposed to a designated reviewer.
func ProductReviewFiles(r domain.Run) []domain.Artifact {
	files, err := originalFiles(r)
	if err != nil || !matchesOriginalBatch(r, r.Nodes[productCheck].ReviewBatch, files) {
		return nil
	}
	docs := slices.Clone(files[3:])
	for i := range docs {
		docs[i].Content = ""
	}
	return docs
}

// Business checks belong to the model. The engine verifies provenance and
// bytes, including UI applicability and the digest of the tested prototype.
func (e *Engine) verifiedOriginals(r domain.Run) ([]domain.Artifact, error) {
	files, err := originalFiles(r)
	if err != nil {
		return nil, err
	}
	for _, a := range files {
		if int64(len(a.Content)) != a.Size || !utf8.ValidString(a.Content) || sha256Hex([]byte(a.Content)) != a.SHA256 || strings.TrimSpace(a.Content) == "" {
			return nil, errOriginals
		}
	}
	var flow struct{ FlowID, IssueKey, WorkspaceRunID string }
	var product struct{ FlowID string }
	var ui struct {
		FlowID, ProductDigest, ProductEvidenceSHA256, Reason string
		UIRequired                                           *bool
		Identity                                             struct{ SourceRunID, WorkspaceRunID, IssueKey string }
		Prototype                                            struct {
			SHA256     string
			Generation int
		}
		Verification struct {
			Browser struct {
				PrototypeSHA256 string
				Generation      int
			}
		}
	}
	ec := r.ExecutionContext
	issue, ok := e.repo.Issue(ec.IssueID)
	project, found := e.repo.Project(ec.ProjectID)
	if !ok || !found || project.ArchivedAt != nil || issue.ProjectID != project.ID || issue.Number <= 0 || ec.IssueNumber != issue.Number {
		return nil, errOriginals
	}
	key := fmt.Sprintf("%s-%d", strings.ToUpper(strings.TrimSpace(project.Key)), issue.Number)
	if json.Unmarshal([]byte(files[0].Content), &flow) != nil || flow.FlowID == "" || flow.WorkspaceRunID != workspaceRunID(r) || flow.IssueKey != key ||
		json.Unmarshal([]byte(files[1].Content), &product) != nil || product.FlowID != flow.FlowID ||
		json.Unmarshal([]byte(files[2].Content), &ui) != nil || ui.FlowID != flow.FlowID || ui.UIRequired == nil || ui.Identity.SourceRunID != r.ID || ui.Identity.WorkspaceRunID != flow.WorkspaceRunID || ui.Identity.IssueKey != key ||
		ui.ProductDigest != files[3].SHA256 || ui.ProductEvidenceSHA256 != files[1].SHA256 {
		return nil, errOriginals
	}
	if *ui.UIRequired {
		if len(files) != 5 || files[4].Size >= 250000 || ui.Prototype.SHA256 != files[4].SHA256 || ui.Verification.Browser.PrototypeSHA256 != files[4].SHA256 || ui.Prototype.Generation < 1 || ui.Prototype.Generation != ui.Verification.Browser.Generation {
			return nil, errOriginals
		}
	} else if len(files) != 4 || strings.TrimSpace(ui.Reason) == "" {
		return nil, errOriginals
	}
	return files, nil
}

func (e *Engine) approveOriginals(r domain.Run, actor int64, expected []NodeExpectation) error {
	if len(expected) != 1 || expected[0].NodeID != productGate || expected[0].Review == nil || actor <= 0 {
		return errOriginals
	}
	if !e.originalReviewer(r, productGate, actor) {
		return errOriginals
	}
	files, err := e.verifiedOriginals(r)
	if err != nil {
		return err
	}
	b := r.Nodes[productCheck].ReviewBatch
	choice := expected[0].Review
	if !matchesOriginalBatch(r, b, files) || b.Accepted || choice.Digest != b.Digest || !slices.Equal(choice.Files, b.Files) {
		return errOriginals
	}
	b.Accepted = true
	return nil
}

func (e *Engine) originalReviewer(r domain.Run, gate string, actor int64) bool {
	p, ok := e.repo.Project(r.ExecutionContext.ProjectID)
	u, found := e.repo.User(actor)
	if !ok || !found || u.Disabled() || p.ArchivedAt != nil {
		return false
	}
	roles := r.WorkflowSnapshot.ApprovalNodeApprovers(gate)
	return e.repo.IsPlatformAdmin(u.LoginName) || p.HasWritableMember(actor) && (roles.Empty() || roles.Allows(actor, p, r.ExecutionContext.ResponsibleUserID))
}

// The parent records an immutable reference instead of importing child
// attachments by name. No workspace path or user prompt selects a revision.
type productRef struct {
	RunID  string `json:"runId"`
	Digest string `json:"digest"`
}

func acceptedOriginals(r domain.Run) ([]domain.Artifact, error) {
	files, err := originalFiles(r)
	if err != nil || r.Status != "succeeded" || r.Nodes[productGate].Status != "succeeded" {
		return nil, errOriginals
	}
	b := r.Nodes[productCheck].ReviewBatch
	if !matchesOriginalBatch(r, b, files) || !b.Accepted {
		return nil, errOriginals
	}
	return files, nil
}

func productReference(parentID string, node domain.WorkflowNode, attempt int, child domain.Run) ([]domain.Artifact, error) {
	if _, err := acceptedOriginals(child); err != nil || child.ExecutionContext.ParentRunID != parentID || child.ExecutionContext.ParentNodeID != node.ID || node.SOPWorkflowID != child.WorkflowID || len(node.ArtifactOutputs) != 0 {
		return nil, errOriginals
	}
	raw, _ := json.Marshal(productRef{child.ID, child.Nodes[productCheck].ReviewBatch.Digest})
	return []domain.Artifact{newArtifact(parentID, node.ID, attempt, "product-reference", ".loopforge-delivery/product-reference.json", "application/json", raw)}, nil
}

func parentProduct(parent domain.Run, ec domain.TelemetryContext, sourceID string) (productRef, error) {
	var ref productRef
	if parent.ID != ec.ParentRunID || parent.ExecutionContext.ProjectID != ec.ProjectID || parent.ExecutionContext.IssueID != ec.IssueID || parent.ExecutionContext.ResponsibleUserID != ec.ResponsibleUserID || workspaceRunID(parent) != ec.WorkspaceRunID || !ancestors(parent.WorkflowSnapshot, ec.ParentNodeID)["product"] {
		return ref, errOriginals
	}
	n := parent.Nodes["product"]
	if n == nil || n.Status != "succeeded" || n.Attempt < 1 || n.ChildRunID == "" || reviewNode(parent.WorkflowSnapshot, "product").SOPWorkflowID != sourceID {
		return ref, errOriginals
	}
	for _, a := range parent.Artifacts {
		if a.Name != "product-reference" || a.NodeID != "product" || a.Attempt != n.Attempt {
			continue
		}
		if ref.RunID != "" || a.RunID != parent.ID || a.Stale || a.SHA256 != sha256Hex([]byte(a.Content)) || json.Unmarshal([]byte(a.Content), &ref) != nil || ref.RunID != n.ChildRunID || ref.Digest == "" {
			return ref, errOriginals
		}
	}
	if ref.RunID == "" {
		return ref, errOriginals
	}
	return ref, nil
}

// ApprovedProductInputs pins the source at issue dispatch or SOP child start.
// The usual delivery-input transport provides run-scoped, verified files to
// local and remote nodes. A shared checkout is never accepted as evidence.
func (e *Engine) ApprovedProductInputs(w domain.WorkflowDefinition, ec *domain.TelemetryContext) ([]domain.Artifact, error) {
	if technicalConsumer(w) != "" {
		return e.technicalInputs(w, ec)
	}
	if ec.TechnicalRunID != "" || ec.TechnicalReviewDigest != "" {
		return nil, errTechnical
	}
	return e.approvedProductInputs(w, ec)
}

func (e *Engine) approvedProductInputs(w domain.WorkflowDefinition, ec *domain.TelemetryContext) ([]domain.Artifact, error) {
	if (originalProduct(w) || caseOriginals(w) || testConsumer(w) || productConsumer(w) != "") && managedDelivery(w) {
		return nil, errOriginals
	}
	if testConsumer(w) {
		if caseOriginals(w) || productConsumer(w) != "" || ec.ProductRunID != "" || ec.ProductReviewDigest != "" {
			return nil, errCases
		}
		return e.testingInputs(w, ec)
	}
	if ec.CasesRunID != "" || ec.CasesReviewDigest != "" || ec.DevelopmentRunID != "" || ec.TestPackagesArtifactID != "" {
		return nil, errCases
	}
	sourceID := productConsumer(w)
	if sourceID == "" {
		if ec.ProductRunID != "" || ec.ProductReviewDigest != "" {
			return nil, errOriginals
		}
		return nil, nil
	}
	if w.Generic || w.Shared || w.Disabled || w.Status != "published" || w.ProjectID == "" || w.ProjectID != ec.ProjectID || ec.IssueID == "" || ec.IsEvolutionReplay() || ec.SharedScheduleID != "" || ec.ScheduleJobID != "" || ec.ResponsibleUserID <= 0 {
		return nil, errOriginals
	}
	nested := ec.ParentRunID != ""
	if nested {
		parent, ok := e.repo.RunState(ec.ParentRunID)
		if !ok || reviewNode(parent.WorkflowSnapshot, ec.ParentNodeID).SOPWorkflowID != w.ID || parent.WorkflowSnapshot.ProjectID != ec.ProjectID {
			return nil, errOriginals
		}
		ref, err := parentProduct(parent, *ec, sourceID)
		if err != nil || ec.ProductRunID != "" && (ec.ProductRunID != ref.RunID || ec.ProductReviewDigest != ref.Digest) {
			return nil, errOriginals
		}
		ec.ProductRunID, ec.ProductReviewDigest = ref.RunID, ref.Digest
	} else if ec.WorkspaceRunID != "" || ec.ProductRunID == "" || ec.ProductReviewDigest == "" {
		return nil, errors.New("请从当前需求选择已批准的产品运行和审核版本")
	}
	src, ok := e.repo.RunProgress(ec.ProductRunID)
	if ec.DeliveryMode == workspaceDeliveryMode && src.ExecutionContext.DeliveryMode != workspaceDeliveryMode || src.ExecutionContext.DeliveryMode == workspaceDeliveryMode && ec.DeliveryMode != workspaceDeliveryMode {
		return nil, errOriginals
	}
	if !ok || src.WorkflowID != sourceID || src.ExecutionContext.ProjectID != ec.ProjectID || src.ExecutionContext.IssueID != ec.IssueID {
		return nil, errOriginals
	}
	p, exists := e.repo.Project(ec.ProjectID)
	u, found := e.repo.User(ec.ResponsibleUserID)
	if !exists || !found || u.Disabled() || p.ArchivedAt != nil || !e.repo.IsPlatformAdmin(u.LoginName) && (!p.HasWritableMember(u.ID) || p.OwnerID != u.ID && src.ExecutionContext.ResponsibleUserID != u.ID) {
		return nil, errOriginals
	}
	if nested && (src.ExecutionContext.ParentRunID != ec.ParentRunID || src.ExecutionContext.ParentNodeID != "product" || workspaceRunID(src) != ec.WorkspaceRunID) {
		return nil, errOriginals
	}
	selected, err := acceptedOriginals(src)
	if err != nil || src.Nodes[productCheck].ReviewBatch.Digest != ec.ProductReviewDigest {
		return nil, errOriginals
	}
	// Open only the pinned IDs, never a historical file with a matching name.
	src.Artifacts = selected
	for i, a := range selected {
		body, ok := e.repo.Artifact(src.ID, a.ID)
		if !ok || body.SHA256 != a.SHA256 {
			return nil, errOriginals
		}
		src.Artifacts[i].Content = body.Content
	}
	files, err := e.verifiedOriginals(src)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(productRef{src.ID, ec.ProductReviewDigest})
	ref := newArtifact(src.ID, deliveryInputNode, 0, "product-reference", ".loopforge-delivery/product-reference.json", "application/json", raw)
	return append(files, ref), nil
}

// A replay or refreshed graph must not substitute another stage or stale
// workspace file for a previously admitted set of inputs.
func (e *Engine) checkProductInputs(r domain.Run) error {
	ec := r.ExecutionContext
	if technicalConsumer(r.WorkflowSnapshot) != "" && (ec.TechnicalRunID == "" || ec.TechnicalReviewDigest == "") {
		return errTechnical
	}
	if testConsumer(r.WorkflowSnapshot) {
		if ec.CasesRunID == "" || ec.CasesReviewDigest == "" || ec.TestPackagesArtifactID == "" || ec.DevelopmentRunID == "" {
			return errCases
		}
	} else {
		if productConsumer(r.WorkflowSnapshot) == "" && ec.ProductRunID == "" && ec.ProductReviewDigest == "" && ec.CasesRunID == "" {
			return nil
		}
		if ec.ProductRunID == "" || ec.ProductReviewDigest == "" {
			return errOriginals
		}
	}
	files, err := e.ApprovedProductInputs(r.WorkflowSnapshot, &ec)
	if err != nil {
		return err
	}
	want := map[string]domain.Artifact{}
	for _, a := range files {
		want[a.Name] = a
	}
	for _, a := range r.Artifacts {
		if a.NodeID != deliveryInputNode {
			continue
		}
		expected, ok := want[a.Name]
		if !ok || a.RunID != r.ID || a.Attempt != 0 || a.ID == "" || a.Path != expected.Path || a.MediaType != expected.MediaType || a.SHA256 != expected.SHA256 || a.Size != expected.Size || a.RepositoryDir != "" {
			return errOriginals
		}
		delete(want, a.Name)
	}
	if len(want) != 0 {
		return errOriginals
	}
	return nil
}
