package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
)

func commitOnBranch(t *testing.T, remote, branch, path, content string) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "c")
	runGitT(t, filepath.Dir(clone), "clone", "-q", "--branch", branch, remote, clone)
	if err := os.WriteFile(filepath.Join(clone, path), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, clone, "add", path)
	runGitT(t, clone, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "change "+path)
	runGitT(t, clone, "push", "-q", "origin", branch)
}

// 基线对齐也在云端执行机器上做：相同基线可通过，无法确认共同祖先时不推送。
func TestAlignBaselineRunsOnPoolRunner(t *testing.T) {
	server, s, e := newDaemonTestServer(t)
	e.ConfigureCloudRunnerPool(engine.CloudRunnerPool{Label: "pool=cloud", Projects: []string{"*"}, Required: true})
	startPoolRunner(t, s, server.URL, "builtin-a")
	remote := bareRemoteWithBaseline(t)
	runGitT(t, remote, "branch", "integration", "master")
	repository := domain.RepositoryContext{RepositoryID: "repo", Name: "svc", CloneURL: remote, DefaultBranch: "master", IntegrateBranch: "integration"}

	if err := e.AlignBaselineForUser(repository, 0); err != nil {
		t.Fatal(err)
	}
	commitOnBranch(t, remote, "master", "README.md", "default side\n")
	commitOnBranch(t, remote, "integration", "README.md", "integration side\n")
	before := runGitT(t, remote, "rev-parse", "refs/heads/integration")
	err := e.AlignBaselineForUser(repository, 0)
	if err == nil || !strings.Contains(err.Error(), "历史不足") {
		t.Fatalf("unsafe alignment result: %v", err)
	}
	if after := runGitT(t, remote, "rev-parse", "refs/heads/integration"); after != before {
		t.Fatal("conflicted align moved the integration branch")
	}
	var tasks int
	for _, task := range s.RunnerTasks() {
		if task.Action == domain.RunnerTaskActionAlignBaseline {
			tasks++
		}
	}
	if tasks != 2 {
		t.Fatalf("align tasks = %d, want 2", tasks)
	}
}
