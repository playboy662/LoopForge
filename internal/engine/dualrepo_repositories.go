package engine

import (
	"errors"
	"path"
	"regexp"
	"strings"

	"agentflow/internal/domain"
)

var deliveryCommitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Git writes are selected only by the frozen node configuration.
func (e *Engine) guardDualRepoRepositories(run domain.Run, nodeID, command string) (string, error) {
	node := reviewNode(run.WorkflowSnapshot, nodeID)
	if node.GitWrite == nil {
		return command, nil
	}
	return e.guardConfiguredGitWrite(run, node, command)
}

func deliveryRepositoryPath(value string) (string, error) {
	if strings.Contains(value, "\\") || path.IsAbs(value) {
		return "", errors.New("invalid repository path")
	}
	p := path.Clean(value)
	if p == ".." || strings.HasPrefix(p, "../") {
		return "", errors.New("invalid repository path")
	}
	return p, nil
}
