package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"agentflow/internal/domain"
)

const configuredReviewKind = "workflow-originals"

var errConfiguredReview = errors.New("审核原件、来源或当前版本不一致，请刷新后重新核对")

// The workflow selects producer outputs. The platform binds their immutable
// identities; business acceptance criteria run in the configured upstream step.
func configuredReviewReceipt(r domain.Run, gateID string) ([]domain.Artifact, *domain.ReviewBatch, error) {
	w := r.WorkflowSnapshot
	gate := reviewNode(w, gateID)
	outputs, err := domain.ReviewDocumentOutputs(w, gate)
	evidence, evidenceErr := domain.ReviewEvidenceOutputs(w, gate)
	n, source := r.Nodes[gateID], r.Nodes[gate.ReviewSource]
	if err != nil || evidenceErr != nil || len(outputs) == 0 || n == nil || n.Attempt < 1 || source == nil || source.Attempt < 1 || source.Status != "succeeded" ||
		r.ID == "" || r.WorkflowID != w.ID || r.ExecutionContext.ProjectID == "" || !w.Generic && !w.Shared && w.ProjectID != r.ExecutionContext.ProjectID || r.IsWorkspace() || r.ExecutionContext.IsEvolutionReplay() {
		return nil, nil, errConfiguredReview
	}
	files := []domain.Artifact{}
	keys := []any{r.ID, r.WorkflowID, r.ExecutionContext.ProjectID, r.ExecutionContext.IssueID, r.ExecutionContext.ParentRunID, r.ExecutionContext.ParentNodeID, r.ExecutionContext.InputRevision, r.ExecutionContext.WorkflowInputs, gateID, n.Attempt, gate.ReviewSource, source.Attempt, gate.ReviewDocuments, gate.ReviewEvidence, outputs, evidence}
	batch := &domain.ReviewBatch{Kind: configuredReviewKind}
	refs := append(slices.Clone(gate.ReviewDocuments), gate.ReviewEvidence...)
	outputs = append(outputs, evidence...)
	for i, ref := range refs {
		producer := r.Nodes[ref.NodeID]
		if producer == nil || producer.Status != "succeeded" || producer.Attempt < 1 {
			return nil, nil, errConfiguredReview
		}
		var file domain.Artifact
		for _, a := range r.Artifacts {
			if a.NodeID != ref.NodeID || a.Name != ref.Name || a.Attempt != producer.Attempt {
				continue
			}
			if file.ID != "" || a.ID == "" || a.RunID != r.ID || a.Stale || a.RepositoryDir != "" || a.Path != outputs[i].Path || a.MediaType != outputs[i].MediaType || a.Size <= 0 || len(a.SHA256) != 64 {
				return nil, nil, errConfiguredReview
			}
			file = a
		}
		if file.ID == "" {
			if outputs[i].Required {
				return nil, nil, errConfiguredReview
			}
			continue
		}
		count := 0
		for _, a := range r.Artifacts {
			if a.ID == file.ID {
				count++
			}
		}
		if count != 1 {
			return nil, nil, errConfiguredReview
		}
		files = append(files, file)
		if i < len(gate.ReviewDocuments) {
			batch.Files = append(batch.Files, domain.ReviewFile{ID: file.ID, SHA256: file.SHA256})
		}
		keys = append(keys, file.NodeID, file.Attempt, file.ID, file.SHA256, file.Size)
	}
	if len(batch.Files) == 0 {
		return nil, nil, fmt.Errorf("%w：没有可见的送审文档，请先生成至少一份已声明文档", errConfiguredReview)
	}
	raw, _ := json.Marshal(keys)
	batch.Digest = sha256Hex(raw)
	return files, batch, nil
}

func sameConfiguredReview(a, b *domain.ReviewBatch) bool {
	return a != nil && b != nil && a.Kind == configuredReviewKind && a.Kind == b.Kind && a.Digest == b.Digest && slices.Equal(a.Files, b.Files)
}

// ConfiguredReviewFiles is safe for metadata-only RunView projections. Bodies
// are served by the existing authenticated artifact endpoint after this check.
func ConfiguredReviewFiles(r domain.Run, gateID string) []domain.Artifact {
	files, expected, err := configuredReviewReceipt(r, gateID)
	if err != nil || !sameConfiguredReview(r.Nodes[reviewNode(r.WorkflowSnapshot, gateID).ReviewSource].ReviewBatch, expected) {
		return nil
	}
	// The complete set above is verified and bound; this projection exposes
	// only documents explicitly selected for the human reviewer.
	gate := reviewNode(r.WorkflowSnapshot, gateID)
	files = slices.DeleteFunc(files, func(file domain.Artifact) bool {
		return !slices.Contains(gate.ReviewDocuments, domain.WorkflowArtifactRef{NodeID: file.NodeID, Name: file.Name})
	})
	for i := range files {
		files[i].Content = ""
	}
	return files
}

// ApprovedReviewFiles projects only a still-valid accepted batch. It does not
// grant access; callers must authorize the run and its conversation first.
func ApprovedReviewFiles(r domain.Run, gateID string) []domain.Artifact {
	gate := reviewNode(r.WorkflowSnapshot, gateID)
	n, source := r.Nodes[gateID], r.Nodes[gate.ReviewSource]
	if n == nil || n.Status != "succeeded" || source == nil || source.ReviewBatch == nil || !source.ReviewBatch.Accepted {
		return nil
	}
	return ConfiguredReviewFiles(r, gateID)
}

// Read only the selected IDs. A metadata-only run must never turn a missing
// body into an empty successful verification, nor require loading unrelated blobs.
func (e *Engine) verifyConfiguredReviewBytes(ctx context.Context, r domain.Run, files []domain.Artifact) error {
	for _, frozen := range files {
		stored, body, err := e.repo.OpenArtifactContent(ctx, r.ID, frozen.ID)
		if err != nil {
			return errConfiguredReview
		}
		hash := sha256.New()
		size, readErr := io.Copy(hash, io.LimitReader(body, frozen.Size+1))
		closeErr := body.Close()
		if readErr != nil || closeErr != nil || stored.ID != frozen.ID || stored.RunID != frozen.RunID || stored.NodeID != frozen.NodeID || stored.Attempt != frozen.Attempt || stored.Name != frozen.Name || stored.Path != frozen.Path || stored.MediaType != frozen.MediaType || stored.RepositoryDir != frozen.RepositoryDir || stored.BlobID != frozen.BlobID || stored.Size != frozen.Size || stored.SHA256 != frozen.SHA256 || size != frozen.Size || fmt.Sprintf("%x", hash.Sum(nil)) != frozen.SHA256 {
			return errConfiguredReview
		}
	}
	return nil
}

func (e *Engine) prepareConfiguredReview(ctx context.Context, runID string, gate domain.WorkflowNode, generation, attempt int) error {
	r, ok := e.repo.RunProgress(runID)
	if !ok {
		return errConfiguredReview
	}
	files, batch, err := configuredReviewReceipt(r, gate.ID)
	if err != nil {
		return err
	}
	if err := e.verifyConfiguredReviewBytes(ctx, r, files); err != nil {
		return err
	}
	bound := false
	updated, err := e.updateRunAtErr(runID, false, func(current *domain.Run) {
		if current.Revision != r.Revision || !shouldCommitNodeOutcome(*current, current.Nodes[gate.ID], generation, attempt, false) {
			return
		}
		_, now, err := configuredReviewReceipt(*current, gate.ID)
		if err != nil || !sameConfiguredReview(batch, now) {
			return
		}
		current.Nodes[gate.ReviewSource].ReviewBatch = batch
		current.Nodes[gate.ID].Status = "waiting_approval"
		current.Nodes[gate.ID].RecoveryState = domain.RunRecoveryNone
		current.Nodes[gate.ID].FinishedAt = time.Now().UTC()
		bound = true
		e.event(current, gate.ID, "gate.waiting", "等待人工确认流程声明的原件")
	})
	if !updated || err != nil || !bound {
		return errConfiguredReview
	}
	return nil
}

func (e *Engine) approveConfiguredReview(r domain.Run, gate string, actor int64, expected []NodeExpectation) error {
	if len(expected) != 1 || expected[0].NodeID != gate || expected[0].Review == nil || !e.configuredReviewer(r, gate, actor) {
		return errConfiguredReview
	}
	files, batch, err := configuredReviewReceipt(r, gate)
	if err != nil {
		return err
	}
	stored := r.Nodes[reviewNode(r.WorkflowSnapshot, gate).ReviewSource].ReviewBatch
	choice := expected[0].Review
	if !sameConfiguredReview(stored, batch) || stored.Accepted || choice.Digest != batch.Digest || !slices.Equal(choice.Files, batch.Files) {
		return errConfiguredReview
	}
	if err := e.verifyConfiguredReviewBytes(context.Background(), r, files); err != nil {
		return err
	}
	stored.Accepted = true
	return nil
}

func (e *Engine) configuredReviewer(r domain.Run, gate string, actor int64) bool {
	p, ok := e.repo.Project(r.ExecutionContext.ProjectID)
	u, found := e.repo.User(actor)
	if !ok || !found || u.Disabled() || p.ArchivedAt != nil {
		return false
	}
	roles := r.WorkflowSnapshot.ApprovalNodeApprovers(gate)
	return e.repo.IsPlatformAdmin(u.LoginName) || p.HasWritableMember(actor) && (roles.Empty() || roles.Allows(actor, p, r.ExecutionContext.ResponsibleUserID))
}
