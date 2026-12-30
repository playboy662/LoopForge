package domain

import "fmt"

// WorkflowGitWrite selects an approved repository manifest and the bound
// branch to preflight. It never grants credentials or repository permissions.
type WorkflowGitWrite struct {
	Target           string              `json:"target"` // work or base
	Scope            WorkflowArtifactRef `json:"scope"`
	CredentialPolicy string              `json:"credentialPolicy,omitempty"` // empty follows repository authentication; http-token requires a current token
}

// GitWriteScope is a transport contract, independent of a product's design or
// test-report schema. Workflow scripts produce it from their business rules.
type GitWriteScope struct {
	Repositories []GitWriteRepository `json:"repositories"`
}

type GitWriteRepository struct {
	RepositoryID string `json:"repositoryId"`
	Path         string `json:"path"`
	WorkBranch   string `json:"workBranch"`
	BaseBranch   string `json:"baseBranch"`
	Commit       string `json:"commit,omitempty"`
}

func ValidateWorkflowGitWrite(w WorkflowDefinition) error {
	for _, n := range w.Nodes {
		if n.GitWrite == nil {
			continue
		}
		c := n.GitWrite
		if n.Type != "script" || n.ExecutionScope == ExecutionScopeRepositories || c.Target != "work" && c.Target != "base" || c.CredentialPolicy != "" && c.CredentialPolicy != "http-token" || c.Scope.Name == "" || ValidateResourceID(c.Scope.NodeID) != nil {
			return fmt.Errorf("步骤 %s 的 Git 写入配置无效", n.ID)
		}
		// The source must be a declared input or an upstream reviewed original.
		found := false
		for _, input := range w.Inputs {
			if WorkflowInputNode(input.Name) != c.Scope.NodeID || input.ApprovalNodeID == "" {
				continue
			}
			for _, file := range input.Artifacts {
				found = found || file.As == c.Scope.Name
			}
		}
		prior := map[string]bool{}
		queue := []string{n.ID}
		for i := 0; i < len(queue); i++ {
			for _, edge := range w.Edges {
				if edge.Target == queue[i] && !prior[edge.Source] {
					prior[edge.Source] = true
					queue = append(queue, edge.Source)
				}
			}
		}
		for _, gate := range w.Nodes {
			if gate.Type == "approval" && prior[gate.ID] {
				for _, file := range append(append([]WorkflowArtifactRef{}, gate.ReviewDocuments...), gate.ReviewEvidence...) {
					found = found || file == c.Scope
				}
			}
		}
		if !found {
			return fmt.Errorf("步骤 %s 的 Git 写入范围必须来自已审输入或上游原件审批", n.ID)
		}
	}
	return nil
}
