package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"agentflow/internal/domain"
)

var errGitWriteScope = errors.New("Git 写入范围未获批准、与当前仓库绑定不符或原件已变更")

// The same receipt used for display authorizes a configured write scope. A
// caller cannot substitute an unreviewed JSON artifact with the same name.
func (e *Engine) configuredGitScopeFile(run domain.Run, node domain.WorkflowNode) (domain.Artifact, error) {
	ref := node.GitWrite.Scope
	var selected domain.Artifact
	for _, binding := range run.ExecutionContext.WorkflowInputs {
		if domain.WorkflowInputNode(binding.Name) != ref.NodeID || binding.ReviewDigest == "" {
			continue
		}
		for _, file := range binding.Files {
			if file.As != ref.Name {
				continue
			}
			for _, a := range run.Artifacts {
				if a.ID == file.TargetID && a.SHA256 == file.SHA256 && a.Size == file.Size {
					selected = a
				}
			}
		}
	}
	if selected.ID == "" {
		prior := ancestors(run.WorkflowSnapshot, node.ID)
		for _, gate := range run.WorkflowSnapshot.Nodes {
			n := run.Nodes[gate.ID]
			if !prior[gate.ID] || gate.Type != "approval" || n == nil || n.Status != "succeeded" {
				continue
			}
			files, receipt, err := configuredReviewReceipt(run, gate.ID)
			accepted := run.Nodes[gate.ReviewSource]
			if err != nil || accepted == nil || !sameConfiguredReview(accepted.ReviewBatch, receipt) || !accepted.ReviewBatch.Accepted {
				continue
			}
			for _, a := range files {
				if a.NodeID == ref.NodeID && a.Name == ref.Name {
					selected = a
				}
			}
		}
	}
	if selected.ID == "" || selected.NodeID != ref.NodeID || selected.Name != ref.Name || selected.MediaType != "application/json" || selected.Stale || selected.RepositoryDir != "" || selected.Size <= 0 || selected.Size > 1<<20 {
		return domain.Artifact{}, errGitWriteScope
	}
	return selected, nil
}

func (e *Engine) configuredGitWriteTargets(run domain.Run, node domain.WorkflowNode) ([]domain.RepositoryContext, domain.GitWriteScope, domain.Artifact, error) {
	empty := domain.GitWriteScope{}
	if node.GitWrite == nil || isWorkspaceDelivery(run) {
		return nil, empty, domain.Artifact{}, nil
	}
	if node.GitWrite.Target != "work" && node.GitWrite.Target != "base" || node.GitWrite.CredentialPolicy != "" && node.GitWrite.CredentialPolicy != "http-token" {
		return nil, empty, domain.Artifact{}, errGitWriteScope
	}
	project, ok := e.repo.Project(run.ExecutionContext.ProjectID)
	user, found := e.repo.User(run.ExecutionContext.ResponsibleUserID)
	if !ok || !found || user.Disabled() || project.ArchivedAt != nil || run.IsWorkspace() || run.ExecutionContext.IsEvolutionReplay() || !project.HasWritableMember(user.ID) && !e.repo.IsPlatformAdmin(user.LoginName) {
		return nil, empty, domain.Artifact{}, errGitWriteScope
	}
	file, err := e.configuredGitScopeFile(run, node)
	if err != nil {
		return nil, empty, file, err
	}
	meta, body, err := e.repo.OpenArtifactContent(context.Background(), run.ID, file.ID)
	if err != nil {
		return nil, empty, file, errGitWriteScope
	}
	data, readErr := io.ReadAll(io.LimitReader(body, file.Size+1))
	closeErr := body.Close()
	var scope domain.GitWriteScope
	if readErr != nil || closeErr != nil || meta.ID != file.ID || meta.SHA256 != file.SHA256 || meta.Size != file.Size || int64(len(data)) != file.Size || sha256Hex(data) != file.SHA256 || json.Unmarshal(data, &scope) != nil || len(scope.Repositories) == 0 || len(scope.Repositories) > 64 {
		return nil, empty, file, errGitWriteScope
	}
	targets, seen := []domain.RepositoryContext{}, map[string]bool{}
	for _, target := range scope.Repositories {
		if seen[target.RepositoryID] || !domain.ValidGitBranchName(target.WorkBranch) || !domain.ValidGitBranchName(target.BaseBranch) || target.WorkBranch == target.BaseBranch || node.GitWrite.Target == "base" && !deliveryCommitSHA.MatchString(target.Commit) {
			return nil, empty, file, errGitWriteScope
		}
		seen[target.RepositoryID] = true
		var matches []domain.RepositoryContext
		for _, rc := range run.RepositoryContexts() {
			if rc.RepositoryID == target.RepositoryID {
				matches = append(matches, rc)
			}
		}
		if len(matches) != 1 {
			return nil, empty, file, errGitWriteScope
		}
		rc := matches[0]
		stored, exists := e.repo.Repository(rc.RepositoryID)
		p, pathErr := deliveryRepositoryPath(rc.WorkspaceDir)
		if !exists || stored.ProjectID != project.ID || stored.CloneURL == "" || stored.CloneURL != rc.CloneURL || rc.ReadOnly || rc.AlignOnly || pathErr != nil || p != target.Path || rc.WorkBranch != target.WorkBranch || repositoryBaseBranch(rc) != target.BaseBranch || rc.WorkBranch == rc.DefaultBranch {
			return nil, empty, file, errGitWriteScope
		}
		targets = append(targets, rc)
	}
	return targets, scope, file, nil
}

func (e *Engine) guardConfiguredGitWrite(run domain.Run, node domain.WorkflowNode, command string) (string, error) {
	targets, scope, file, err := e.configuredGitWriteTargets(run, node)
	if err != nil || len(targets) == 0 {
		return command, err
	}
	probes := []map[string]string{}
	for i, rc := range targets {
		branch, commit := rc.WorkBranch, ""
		if node.GitWrite.Target == "base" {
			branch, commit = repositoryBaseBranch(rc), scope.Repositories[i].Commit
		}
		probes = append(probes, map[string]string{"path": scope.Repositories[i].Path, "remote": rc.CloneURL, "branch": branch, "workBranch": rc.WorkBranch, "commit": commit})
	}
	raw, _ := json.Marshal(probes)
	guard := "import hashlib,json,pathlib,subprocess\nroot=pathlib.Path.cwd().resolve()\np=root/" + fmt.Sprintf("%q", artifactInputRelPath(run, file)) + "\n" +
		"if p.is_symlink() or not p.resolve().is_relative_to(root) or not p.is_file() or hashlib.sha256(p.read_bytes()).hexdigest()!=" + fmt.Sprintf("%q", file.SHA256) + ": raise RuntimeError('Git写入范围原件已变更')\n" +
		"def git(d,*args):\n r=subprocess.run(['git','-C',str(d),*args],capture_output=True,text=True,timeout=30)\n if r.returncode: raise RuntimeError('Git写入授权预检失败，未执行提交或合并')\n return r.stdout.strip()\n" +
		"for item in json.loads(" + fmt.Sprintf("%q", string(raw)) + "):\n" +
		" d=root/item['path']\n if d.is_symlink() or not d.resolve().is_relative_to(root) or git(d,'rev-parse','--show-toplevel')!=str(d.resolve()) or git(d,'remote','get-url','--push','--all','origin')!=item['remote'] or git(d,'branch','--show-current')!=item['workBranch']: raise RuntimeError('Git目标或工作分支与已审绑定不符')\n" +
		" if item['commit'] and git(d,'rev-parse','HEAD')!=item['commit']: raise RuntimeError('Git提交与已审版本不符')\n" +
		" git(d,'push','--dry-run','--porcelain','origin','HEAD:refs/heads/'+item['branch'])\n"
	return "python3 -c " + shellSingleQuote(guard) + " || exit 1\nexport AGENTFLOW_GIT_TARGETS=" + shellSingleQuote(string(raw)) + "\n" + strings.TrimSpace(command), nil
}
