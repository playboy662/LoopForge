package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

type executionTarget struct {
	Scope      string
	Repository *domain.RepositoryContext
	// Repositories lists every run repository for a Run-scoped target, whose
	// command reaches them through AGENTFLOW_WORK_BRANCHES.
	Repositories []domain.RepositoryContext
}

func executionTargetSink(sink runtime.EventSink, target executionTarget) runtime.EventSink {
	if sink == nil || target.Repository == nil {
		return sink
	}
	return func(event domain.TelemetryEvent) {
		attributes := make(map[string]any, len(event.Attributes)+3)
		for key, value := range event.Attributes {
			attributes[key] = value
		}
		attributes["repositoryId"] = target.Repository.RepositoryID
		attributes["repositoryName"] = target.Repository.Name
		attributes["repositoryDir"] = target.Repository.WorkspaceDir
		event.Attributes = attributes
		sink(event)
	}
}

func normalizeExecutionScope(scope string) string {
	if strings.EqualFold(strings.TrimSpace(scope), domain.ExecutionScopeRepositories) {
		return domain.ExecutionScopeRepositories
	}
	return domain.ExecutionScopeRun
}

func executionTargets(run domain.Run, scope string) ([]executionTarget, error) {
	scope = normalizeExecutionScope(scope)
	repositories := run.RepositoryContexts()
	if scope == domain.ExecutionScopeRun {
		return []executionTarget{{Scope: scope, Repositories: repositories}}, nil
	}
	if len(repositories) == 0 {
		return nil, errors.New("逐仓库执行需要 Run 至少绑定一个代码仓库")
	}
	targets := make([]executionTarget, 0, len(repositories))
	for i := range repositories {
		rc := repositories[i]
		targets = append(targets, executionTarget{Scope: scope, Repository: &rc})
	}
	return targets, nil
}

func (t executionTarget) directory() string {
	if t.Repository == nil {
		return ""
	}
	return strings.TrimSpace(t.Repository.WorkspaceDir)
}

func (t executionTarget) label() string {
	if t.Repository == nil {
		return "Run"
	}
	if name := strings.TrimSpace(t.Repository.Name); name != "" {
		return name
	}
	if id := strings.TrimSpace(t.Repository.RepositoryID); id != "" {
		return id
	}
	if dir := t.directory(); dir != "" {
		return dir
	}
	return "repository"
}

// bindExecutionTarget makes script-like commands independent from the
// physical single/multi-repository layout. Repository-scoped commands start
// in the selected checkout; Run-scoped commands start at the workspace root.
// Branches are the ones frozen into the run, so a gate can check what was
// actually pushed instead of trusting whatever the checkout is on.
func bindExecutionTarget(command string, target executionTarget) string {
	var b strings.Builder
	b.WriteString(`export AGENTFLOW_WORKSPACE="$PWD"`)
	b.WriteString("\nexport AGENTFLOW_EXECUTION_SCOPE=" + shellSingleQuote(target.Scope))
	if target.Repository != nil {
		b.WriteString("\nexport AGENTFLOW_REPOSITORY_ID=" + shellSingleQuote(target.Repository.RepositoryID))
		b.WriteString("\nexport AGENTFLOW_REPOSITORY_NAME=" + shellSingleQuote(target.Repository.Name))
		b.WriteString("\nexport AGENTFLOW_REPOSITORY_DIR=" + shellSingleQuote(target.directory()))
		b.WriteString("\nexport AGENTFLOW_WORK_BRANCH=" + shellSingleQuote(writableWorkBranch(*target.Repository)))
		b.WriteString("\nexport AGENTFLOW_BASE_BRANCH=" + shellSingleQuote(repositoryBaseBranch(*target.Repository)))
		if dir := target.directory(); dir != "" {
			b.WriteString("\ncd -- " + shellSingleQuote(dir))
		}
	} else {
		b.WriteString("\nexport AGENTFLOW_WORK_BRANCHES=" + shellSingleQuote(workBranchManifest(target.Repositories)))
		// Preserve the configured default branch separately from the checkout baseline.
		repositories, _ := json.Marshal(target.Repositories)
		b.WriteString("\nexport AGENTFLOW_RUN_REPOSITORIES_JSON=" + shellSingleQuote(string(repositories)))
	}
	b.WriteString("\n" + command)
	return b.String()
}

// bindScriptContext exposes the requirement key and feedback to script nodes.
func (e *Engine) bindScriptContext(run domain.Run, nodeID, command string) string {
	if len(run.ExecutionContext.WorkflowInputs) > 0 {
		inputs := map[string][]map[string]any{}
		for _, binding := range run.ExecutionContext.WorkflowInputs {
			for _, file := range binding.Files {
				artifact := domain.Artifact{NodeID: domain.WorkflowInputNode(binding.Name), Name: file.As, MediaType: file.MediaType}
				inputs[binding.Name] = append(inputs[binding.Name], map[string]any{"name": file.As, "path": artifactInputRelPath(run, artifact), "outputPath": file.Path, "sha256": file.SHA256, "size": file.Size, "sourceRunId": binding.RunID, "sourceArtifactId": file.SourceID, "sourceWorkflowId": binding.WorkflowID, "sourceRevision": binding.Revision, "sourceAttempt": file.Attempt, "reviewDigest": binding.ReviewDigest})
			}
		}
		raw, _ := json.Marshal(inputs)
		command = "export AGENTFLOW_INPUTS_JSON=" + shellSingleQuote(string(raw)) + "\n" + command
	}
	// Describe the same current upstream artifacts that are mounted for this
	// node. Scripts can consume declared IDs without guessing input paths or
	// loading bodies from another run. This does not expose unrelated nodes.
	if node := reviewNode(run.WorkflowSnapshot, nodeID); node.ID != "" {
		_, selected, _ := selectArtifactInputs(run.WorkflowSnapshot, node, run)
		artifacts := make([]map[string]any, 0, len(selected))
		for _, file := range selected {
			if !artifactInputHasFile(file) {
				continue
			}
			artifacts = append(artifacts, map[string]any{"id": file.ID, "nodeId": file.NodeID, "name": file.Name, "path": artifactInputRelPath(run, file), "outputPath": file.Path, "mediaType": file.MediaType, "sha256": file.SHA256, "size": file.Size, "attempt": file.Attempt})
		}
		raw, _ := json.Marshal(artifacts)
		command = "export AGENTFLOW_ARTIFACTS_JSON=" + shellSingleQuote(string(raw)) + "\n" + command
	}
	// The mode is frozen by repository admission, independently of template
	// provenance. Export it only when it agrees with the actual workspace.
	if isWorkspaceDelivery(run) || run.ExecutionContext.DeliveryMode == gitDeliveryMode && len(run.RepositoryContexts()) > 0 {
		command = "export AGENTFLOW_DELIVERY_MODE=" + shellSingleQuote(run.ExecutionContext.DeliveryMode) + "\nexport AGENTFLOW_WORKSPACE_OWNER=" + shellSingleQuote(workspaceRunID(run)) + "\n" + command
	}
	if managedDelivery(run.WorkflowSnapshot) {
		files := map[string]string{}
		for _, a := range currentNodeArtifacts(run) {
			if reviewInputPath(a.Path) {
				files[a.Path] = a.SHA256
			}
		}
		raw, _ := json.Marshal(files)
		command = "export AGENTFLOW_REVIEW_FILES=" + shellSingleQuote(string(raw)) + "\n" + command
	}
	if run.WorkflowID == repo.DeliveryArchitectureID || run.WorkflowID == repo.DeliveryAcceptanceID {
		requirement, approved := false, false
		for _, a := range run.Artifacts {
			if a.NodeID == deliveryInputNode {
				requirement = requirement || a.Name == "requirement.md"
				approved = approved || a.Name == "approved.json"
			}
		}
		if run.ExecutionContext.ParentRunID == "" && requirement && !approved {
			command = "export AGENTFLOW_CONFIRMED_REQUIREMENT=1\n" + command
		} else {
			command = "unset AGENTFLOW_CONFIRMED_REQUIREMENT\n" + command
		}
	}
	command = "export AGENTFLOW_RUN_ID=" + shellSingleQuote(run.ID) + "\nexport AGENTFLOW_NODE_ID=" + shellSingleQuote(nodeID) + "\n" + command
	if node := run.Nodes[nodeID]; node != nil {
		feedback := node.Feedback
		if nodeID == "receive" && managedDelivery(run.WorkflowSnapshot) && run.WorkflowSnapshot.ID == repo.DeliveryAcceptanceID {
			// The frozen 05 receive script interprets any node feedback as rejection.
			gate := run.Nodes["accept"]
			if gate == nil || gate.Attempt <= 0 || node.RejectedGateAttempt != gate.Attempt || node.ReworkCount == 0 {
				command = "export AGENTFLOW_RETRY_FEEDBACK=" + shellSingleQuote(feedback) + "\n" + command
				feedback = ""
			}
		}
		command = "export AGENTFLOW_NODE_FEEDBACK=" + shellSingleQuote(feedback) + "\n" + command
	}
	context := run.ExecutionContext
	if context.IssueID == "" || context.IssueNumber <= 0 {
		return command
	}
	project, ok := e.repo.Project(context.ProjectID)
	if !ok || strings.TrimSpace(project.Key) == "" {
		return command
	}
	key := fmt.Sprintf("%s-%d", strings.ToUpper(strings.TrimSpace(project.Key)), context.IssueNumber)
	return "export AGENTFLOW_REQUIREMENT_KEY=" + shellSingleQuote(key) + "\n" + command
}

func writableWorkBranch(repository domain.RepositoryContext) string {
	if repository.ReadOnly {
		return ""
	}
	return strings.TrimSpace(repository.WorkBranch)
}

// workBranchManifest lists one "dir<TAB>work branch<TAB>target branch" line
// per repository the run may push. A legacy checkout at the workspace root
// is listed as ".".
func workBranchManifest(repositories []domain.RepositoryContext) string {
	var lines []string
	for _, repository := range repositories {
		work := writableWorkBranch(repository)
		if work == "" {
			continue
		}
		dir := strings.TrimSpace(repository.WorkspaceDir)
		if dir == "" {
			dir = "."
		}
		lines = append(lines, dir+"\t"+work+"\t"+repositoryBaseBranch(repository))
	}
	return strings.Join(lines, "\n")
}

func executeForTargets(run domain.Run, scope string, execute func(executionTarget) (string, error)) (string, error) {
	targets, err := executionTargets(run, scope)
	if err != nil {
		return "", err
	}
	if len(targets) == 1 {
		result, runErr := execute(targets[0])
		if runErr != nil {
			return result, fmt.Errorf("%s: %w", targets[0].label(), runErr)
		}
		return result, nil
	}
	var output strings.Builder
	for _, target := range targets {
		result, runErr := execute(target)
		if len(targets) > 1 {
			fmt.Fprintf(&output, "## %s\n\n", target.label())
		}
		if strings.TrimSpace(result) != "" {
			output.WriteString(strings.TrimSpace(result))
			output.WriteString("\n")
		}
		if runErr != nil {
			return strings.TrimSpace(output.String()), fmt.Errorf("%s: %w", target.label(), runErr)
		}
	}
	return strings.TrimSpace(output.String()), nil
}
