package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"agentflow/internal/domain"
)

var errWorkflowInput = errors.New("流程输入缺失、存在多份或已变更，请核对本需求的成功来源")

func (e *Engine) requireWorkflowInputRunner(w domain.WorkflowDefinition, runnerID string) error {
	if len(w.Inputs) == 0 || runnerID == "" {
		return nil
	}
	runner, ok := e.repo.Runner(runnerID)
	if !ok || !runner.SupportsArtifactTransfer() {
		return fmt.Errorf("流程原件输入需要执行机器支持产物传输，请升级至 %s 或更新版本", domain.RunnerVersionArtifactTransfer)
	}
	return nil
}

// Resolve only declared sources. Independent runs cannot borrow child results;
// a nested run follows the reciprocal links of its own frozen parent graph.
func (e *Engine) resolveWorkflowInputs(ctx context.Context, w domain.WorkflowDefinition, ec domain.TelemetryContext) ([]domain.WorkflowInputBinding, error) {
	if err := domain.ValidateWorkflowInputs(w); err != nil {
		return nil, err
	}
	for name, id := range ec.InputRunIDs {
		if slices.IndexFunc(w.Inputs, func(input domain.WorkflowInput) bool { return input.Name == name }) < 0 || domain.ValidateResourceID(id) != nil || len(id) > 128 || ec.ParentRunID != "" {
			return nil, errWorkflowInput
		}
	}
	if len(w.Inputs) == 0 {
		return nil, nil
	}
	issue, ok := e.repo.Issue(ec.IssueID)
	project, exists := e.repo.Project(ec.ProjectID)
	user, userExists := e.repo.User(ec.ResponsibleUserID)
	if !ok || !exists || !userExists || issue.ProjectID != ec.ProjectID || project.ArchivedAt != nil || user.Disabled() || ec.IsEvolutionReplay() || ec.ParentRunID == "" && ec.ParentNodeID != "" ||
		!e.repo.IsPlatformAdmin(user.LoginName) && !project.HasWritableMember(user.ID) {
		return nil, errWorkflowInput
	}
	bindings := []domain.WorkflowInputBinding{}
	for _, input := range w.Inputs {
		var candidates []domain.Run
		if ec.ParentRunID != "" {
			parent, found := e.repo.RunProgress(ec.ParentRunID)
			invocation := reviewNode(parent.WorkflowSnapshot, ec.ParentNodeID)
			state := parent.Nodes[ec.ParentNodeID]
			if !found || parent.ExecutionContext.ProjectID != ec.ProjectID || parent.ExecutionContext.IssueID != ec.IssueID || workspaceRunID(parent) != ec.WorkspaceRunID || invocation.Type != "sop" || invocation.SOPWorkflowID != w.ID || state == nil || state.Status != "running" || state.Attempt < 1 {
				return nil, errWorkflowInput
			}
			prior := ancestors(parent.WorkflowSnapshot, ec.ParentNodeID)
			for _, node := range parent.WorkflowSnapshot.Nodes {
				if !prior[node.ID] || node.Type != "sop" || node.SOPWorkflowID != input.WorkflowID {
					continue
				}
				n := parent.Nodes[node.ID]
				if n == nil || n.Status != "succeeded" || n.Attempt < 1 || n.ChildRunID == "" {
					return nil, errWorkflowInput
				}
				source, found := e.repo.RunProgress(n.ChildRunID)
				if !found || source.ExecutionContext.ParentNodeID != node.ID || !linkedSOP(parent, node, source) {
					return nil, errWorkflowInput
				}
				candidates = append(candidates, source)
			}
		} else {
			summaries, err := e.repo.RunSummariesFor(domain.AnalyticsFilter{ProjectID: ec.ProjectID, WorkflowID: input.WorkflowID}, ec.IssueID)
			if err != nil {
				return nil, err
			}
			for _, source := range summaries {
				if source.ExecutionContext.ParentRunID != "" || source.ExecutionContext.ParentNodeID != "" {
					continue
				}
				candidates = append(candidates, source)
			}
		}
		var selected domain.Run
		chosen := ec.InputRunIDs[input.Name]
		if chosen == "" {
			for _, frozen := range ec.WorkflowInputs {
				if frozen.Name == input.Name {
					chosen = frozen.RunID
					break
				}
			}
		}
		for _, source := range candidates {
			if chosen != "" && chosen != source.ID {
				continue
			}
			c := source.ExecutionContext
			if source.Status != "succeeded" || source.IsWorkspace() || source.WorkflowID != input.WorkflowID || c.ProjectID != ec.ProjectID || c.IssueID != ec.IssueID || c.IsEvolutionReplay() ||
				!e.repo.IsPlatformAdmin(user.LoginName) && project.OwnerID != user.ID && c.ResponsibleUserID != user.ID || !matchingWorkflowInputs(input.MatchInputs, bindings, c.WorkflowInputs) {
				continue
			}
			if selected.ID != "" {
				return nil, fmt.Errorf("输入组 %s：%w", input.Name, errWorkflowInput)
			}
			selected = source
		}
		if selected.ID == "" {
			return nil, fmt.Errorf("输入组 %s：%w", input.Name, errWorkflowInput)
		}
		source, found := e.repo.RunProgress(selected.ID)
		if !found || source.Revision != selected.Revision || source.Status != "succeeded" || source.WorkflowSnapshot.ID != input.WorkflowID {
			return nil, errWorkflowInput
		}
		binding := domain.WorkflowInputBinding{Name: input.Name, RunID: source.ID, WorkflowID: source.WorkflowID, Revision: source.Revision}
		approved := map[string]bool{}
		if input.ApprovalNodeID != "" {
			gate := source.Nodes[input.ApprovalNodeID]
			files, receipt, err := configuredReviewReceipt(source, input.ApprovalNodeID)
			stored := source.Nodes[reviewNode(source.WorkflowSnapshot, input.ApprovalNodeID).ReviewSource]
			if err != nil || gate == nil || gate.Status != "succeeded" || stored == nil || !sameConfiguredReview(stored.ReviewBatch, receipt) || !stored.ReviewBatch.Accepted {
				return nil, errWorkflowInput
			}
			binding.ReviewDigest = receipt.Digest
			for _, file := range files {
				approved[file.ID] = true
			}
		}
		for _, wanted := range input.Artifacts {
			producer := reviewNode(source.WorkflowSnapshot, wanted.NodeID)
			n := source.Nodes[wanted.NodeID]
			if n == nil || n.Status != "succeeded" || n.Attempt < 1 {
				return nil, errWorkflowInput
			}
			var contract *domain.ArtifactContract
			for _, output := range producer.ArtifactOutputs {
				if output.Name == wanted.Name {
					if contract != nil {
						return nil, errWorkflowInput
					}
					copy := output
					contract = &copy
				}
			}
			if contract == nil {
				return nil, errWorkflowInput
			}
			var file domain.Artifact
			for _, a := range source.Artifacts {
				if a.NodeID != wanted.NodeID || a.Name != wanted.Name || a.Attempt != n.Attempt {
					continue
				}
				if file.ID != "" || a.RunID != source.ID || a.Stale || a.RepositoryDir != "" || a.Path != contract.Path || a.MediaType != contract.MediaType || a.Size < 0 || a.Size > domain.MaxSOPArtifactBytes || len(a.SHA256) != 64 || input.ApprovalNodeID != "" && !approved[a.ID] {
					return nil, errWorkflowInput
				}
				file = a
			}
			if file.ID == "" {
				if contract.Required {
					return nil, errWorkflowInput
				}
				continue
			}
			if err := e.verifyConfiguredReviewBytes(ctx, source, []domain.Artifact{file}); err != nil {
				return nil, err
			}
			binding.Files = append(binding.Files, domain.WorkflowInputFile{SourceID: file.ID, NodeID: file.NodeID, Name: file.Name, As: wanted.As, Path: file.Path, MediaType: file.MediaType, SHA256: file.SHA256, Attempt: file.Attempt, Size: file.Size})
		}
		if len(binding.Files) == 0 {
			return nil, errWorkflowInput
		}
		bindings = append(bindings, binding)
	}
	return bindings, nil
}

func matchingWorkflowInputs(names []string, selected, candidate []domain.WorkflowInputBinding) bool {
	for _, name := range names {
		current := slices.IndexFunc(selected, func(v domain.WorkflowInputBinding) bool { return v.Name == name })
		other := slices.IndexFunc(candidate, func(v domain.WorkflowInputBinding) bool { return v.Name == name })
		if current < 0 || other < 0 {
			return false
		}
		a, b := selected[current], candidate[other]
		// A run revision fences the read-to-copy transaction, not the identity
		// of an approved input. Ordinary workspace cleanup also increments it.
		// Compare every immutable original and approval below; each newly
		// selected source still uses its current revision in copyWorkflowInput.
		if a.RunID != b.RunID || a.WorkflowID != b.WorkflowID || a.ReviewDigest != b.ReviewDigest || len(a.Files) != len(b.Files) {
			return false
		}
		for i, f := range a.Files {
			g := b.Files[i]
			if f.SourceID != g.SourceID || f.NodeID != g.NodeID || f.Name != g.Name || f.Attempt != g.Attempt || f.Path != g.Path || f.MediaType != g.MediaType || f.SHA256 != g.SHA256 || f.Size != g.Size {
				return false
			}
		}
	}
	return true
}

func seedWorkflowInputs(run *domain.Run) {
	for i := range run.ExecutionContext.WorkflowInputs {
		binding := &run.ExecutionContext.WorkflowInputs[i]
		for j := range binding.Files {
			file := &binding.Files[j]
			artifact := newArtifact(run.ID, domain.WorkflowInputNode(binding.Name), 0, file.As, file.Path, file.MediaType, nil)
			artifact.Size, artifact.SHA256 = file.Size, file.SHA256
			file.TargetID = artifact.ID
			run.Artifacts = append(run.Artifacts, artifact)
		}
	}
}
