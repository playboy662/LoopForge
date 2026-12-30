package engine

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func configuredGitWriteFixture(t *testing.T) (*Engine, domain.Run, domain.WorkflowNode, string) {
	t.Helper()
	e, _ := cvEEngine(t)
	root := t.TempDir()
	rc := domain.RepositoryContext{RepositoryID: "custom-code", Name: "Custom code", WorkspaceDir: "application", CloneURL: filepath.Join(root, "remote.git"), DefaultBranch: "release-demo", BaseBranch: "release-demo", WorkBranch: "feature/custom"}
	if err := e.repo.PutRepository(domain.Repository{ID: rc.RepositoryID, ProjectID: "platform", Name: rc.Name, CloneURL: rc.CloneURL, DefaultBranch: rc.DefaultBranch}); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Fixture", "GIT_COMMITTER_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--bare", "--initial-branch="+rc.DefaultBranch, rc.CloneURL)
	dir := filepath.Join(root, rc.WorkspaceDir)
	git("clone", rc.CloneURL, dir)
	git("-C", dir, "commit", "--allow-empty", "-m", "初始测试提交")
	git("-C", dir, "push", "origin", rc.DefaultBranch)
	git("-C", dir, "checkout", "-b", rc.WorkBranch)
	git("-C", dir, "commit", "--allow-empty", "-m", "待批准测试提交")
	commit := git("-C", dir, "rev-parse", "HEAD")
	ref := domain.WorkflowArtifactRef{NodeID: "describe-target", Name: "scope"}
	node := domain.WorkflowNode{ID: "publish-reviewed", Type: "script", ScriptLanguage: "shell", GitWrite: &domain.WorkflowGitWrite{Target: "base", Scope: ref}}
	w := domain.WorkflowDefinition{ID: "arbitrary-git-flow", Name: "任意发布图", ProjectID: "platform", Nodes: []domain.WorkflowNode{
		{ID: ref.NodeID, Type: "script", ArtifactOutputs: []domain.ArtifactContract{{Name: ref.Name, Path: "approval/scope.json", MediaType: "application/json", Required: true}}},
		{ID: "check-scope", Type: "script"},
		{ID: "owner-signoff", Type: "approval", ReviewSource: "check-scope", ReviewDocuments: []domain.WorkflowArtifactRef{ref}, RequireApprovers: true, Approvers: &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}}, node,
	}, Edges: []domain.WorkflowEdge{{Source: ref.NodeID, Target: "check-scope"}, {Source: "check-scope", Target: "owner-signoff"}, {Source: "owner-signoff", Target: node.ID}}}
	// Provenance records the original package; Git protection must keep using
	// the published scope even when that package is no longer the release.
	w.BuiltinOrigin = &domain.BuiltinOrigin{Bundle: "8ba523eb86a11542a65976077e0e7dac850d15ea753af5ae5614b199e92af35c", Source: "original-git-template"}
	r := domain.Run{ID: "custom-publish", WorkflowID: w.ID, WorkflowSnapshot: w, Status: "running", ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 1}, Repositories: []domain.RepositoryContext{rc}, Nodes: map[string]*domain.NodeRun{}}
	for _, n := range w.Nodes {
		r.Nodes[n.ID] = &domain.NodeRun{NodeID: n.ID, Status: "succeeded", Attempt: 1}
	}
	scope := domain.GitWriteScope{Repositories: []domain.GitWriteRepository{{RepositoryID: rc.RepositoryID, Path: rc.WorkspaceDir, WorkBranch: rc.WorkBranch, BaseBranch: rc.BaseBranch, Commit: commit}}}
	body, _ := json.Marshal(scope)
	r.Artifacts = []domain.Artifact{newArtifact(r.ID, ref.NodeID, 1, ref.Name, "approval/scope.json", "application/json", body)}
	_, receipt, err := configuredReviewReceipt(r, "owner-signoff")
	if err != nil {
		t.Fatal(err)
	}
	receipt.Accepted = true
	r.Nodes["check-scope"].ReviewBatch = receipt
	if err = e.repo.PutRun(r); err != nil {
		t.Fatal(err)
	}
	metadata, _ := e.repo.RunProgress(r.ID)
	return e, metadata, node, root
}

func TestConfiguredGitWriteUsesApprovedScopeAndCustomBranch(t *testing.T) {
	e, run, node, root := configuredGitWriteFixture(t)
	if err := domain.ValidateWorkflowGitWrite(run.WorkflowSnapshot); err != nil {
		t.Fatal(err)
	}
	if targets, err := e.gitDeliveryNodeRepositories(run, node.ID); err != nil || len(targets) != 0 {
		t.Fatal("repository authentication unexpectedly required HTTP credentials", err)
	}
	targets, scope, file, err := e.configuredGitWriteTargets(run, node)
	if err != nil || len(targets) != 1 || targets[0].BaseBranch != "release-demo" || file.Content != "" {
		t.Fatal("metadata-only scope or custom branch rejected", err)
	}
	command, err := e.guardConfiguredGitWrite(run, node, "git -C application push origin HEAD:refs/heads/release-demo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = materializeInputs(root, run.WorkflowSnapshot, node, run, func(id string) (io.ReadCloser, error) {
		_, stream, err := e.repo.OpenArtifactContent(t.Context(), run.ID, id)
		return stream, err
	}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if out, err := exec.Command("git", "--git-dir="+targets[0].CloneURL, "rev-parse", "refs/heads/release-demo").CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != scope.Repositories[0].Commit {
		t.Fatal(err, string(out))
	}
	inputPath := filepath.Join(root, artifactInputRelPath(run, file))
	info, err := os.Stat(inputPath)
	if err != nil || info.Mode().Perm()&0222 != 0 {
		t.Fatal("runtime did not protect the original", err)
	}
	// Simulate a privileged disk change after materialization, in this test's
	// disposable directory, to exercise the independent pre-command digest check.
	if err = os.Chmod(inputPath, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(inputPath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("sh", "-c", command)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "原件已变更") {
		t.Fatal("mutated scope executed", err, string(out))
	}
}

func TestConfiguredGitWriteRunnerUsesExactCredentialTargets(t *testing.T) {
	e, run, node, _ := configuredGitWriteFixture(t)
	for i := range run.WorkflowSnapshot.Nodes {
		if run.WorkflowSnapshot.Nodes[i].ID == node.ID {
			run.WorkflowSnapshot.Nodes[i].GitWrite.CredentialPolicy = "http-token"
		}
	}
	rc := run.Repositories[0]
	rc.CloneURL = "https://example.invalid/team/custom.git"
	run.Repositories[0] = rc
	if err := e.repo.PutRepository(domain.Repository{ID: rc.RepositoryID, Name: rc.Name, ProjectID: "platform", CloneURL: rc.CloneURL, DefaultBranch: rc.DefaultBranch}); err != nil {
		t.Fatal(err)
	}
	run.Repositories = append(run.Repositories, domain.RepositoryContext{RepositoryID: "readonly-reference", CloneURL: "https://other.invalid/reference.git", WorkspaceDir: "reference", ReadOnly: true})
	run.Repositories = append(run.Repositories, domain.RepositoryContext{RepositoryID: "other-writable", CloneURL: "git@other.invalid:other.git", WorkspaceDir: "other", WorkBranch: "feature/other"})
	inv := e.gateCommandInvocation(run, node.ID)
	if len(inv.Repositories) != 3 || !inv.Repositories[0].RequireHTTPDelivery || inv.Repositories[1].RequireHTTPDelivery || inv.Repositories[2].RequireHTTPDelivery {
		t.Fatal("Runner did not preserve exact approved writable target", inv.Repositories)
	}
	if targets, err := e.gitDeliveryNodeRepositories(run, "describe-target"); err != nil || len(targets) != 0 {
		t.Fatal("another node imposed a run-wide HTTP policy", targets, err)
	}
	if _, err := e.checkGitDeliveryNode(t.Context(), run, node.ID, nil, true); err == nil {
		t.Fatal("missing real credential accepted")
	}
}

func TestConfiguredGitWriteRejectsUnapprovedAndForeignTargets(t *testing.T) {
	for _, scenario := range []string{"unapproved", "readonly", "foreign", "branch", "identity", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			e, run, node, _ := configuredGitWriteFixture(t)
			switch scenario {
			case "unapproved":
				run.Nodes["check-scope"].ReviewBatch.Accepted = false
			case "readonly":
				run.Repositories[0].ReadOnly = true
			case "foreign":
				run.ExecutionContext.ProjectID = "other-project"
			case "branch":
				run.Repositories[0].BaseBranch = "another-base"
			case "identity":
				run.ExecutionContext.ResponsibleUserID = 999999
			case "missing":
				run.Artifacts = nil
			}
			if _, _, _, err := e.configuredGitWriteTargets(run, node); err == nil {
				t.Fatal("unsafe target accepted")
			}
		})
	}
}
