package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

// Queue and read back the real Runner invocation before materializing it.
// Asset selection is entirely declared by a custom role, without stage IDs.
func TestConfiguredRunnerRoleAssetsReachIndependentAndNestedRuns(t *testing.T) {
	e, s := cvEEngine(t)
	runner := cvERunner(t, e, "asset-runner", domain.RunnerStatusOnline, "terminal", "codex")
	p := domain.Project{ID: "asset-project", Name: "Assets", OwnerID: 1}
	if err := s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	files := []repo.SkillFileInput{{Path: "SKILL.md", Content: []byte("# Custom manual")}, {Path: "samples/data.bin", Content: []byte{0, 1, 2, 255}}}
	skill := domain.SkillDefinition{ID: "asset-handbook", Name: "Handbook", ProjectID: p.ID}
	if err := s.PutSkillSnapshot(skill, files, true); err != nil {
		t.Fatal(err)
	}
	rule := domain.RuleDefinition{ID: "asset-rule", Name: "Boundary", ProjectID: p.ID, Content: "custom asset boundary"}
	if err := s.PutRule(rule); err != nil {
		t.Fatal(err)
	}
	role := domain.AgentDefinition{ID: "asset-author", Name: "Author", ProjectID: p.ID, Prompt: "Read the declared handbook", Skills: []string{skill.ID}, Rules: []string{rule.ID}}
	if err := s.PutAgent(role); err != nil {
		t.Fatal(err)
	}
	node := domain.WorkflowNode{ID: "compose", Type: "agent", AgentID: role.ID}
	wf := domain.WorkflowDefinition{ID: "custom-writing", ProjectID: p.ID, Nodes: []domain.WorkflowNode{node}}
	parentRun := leaseRunnerDispatch(t, e, cvERunnerRun("asset-parent", runner.ID))
	for _, parent := range []string{"", parentRun.ID} {
		run := cvERunnerRun("assets-"+parent, runner.ID)
		run.WorkflowID, run.WorkflowSnapshot = wf.ID, wf
		run.ExecutionContext.ProjectID, run.ExecutionContext.ParentRunID = p.ID, parent
		run = leaseRunnerDispatch(t, e, run)
		assets, err := e.executionAssets(t.Context(), role, run, wf, node)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		sb := &runEnvironment{}
		sb.credentials.Codex.APIKey = "fixture-only"
		opts := runtime.InvocationOptions{DisableBrowser: true}
		ex := domain.ExecutorDefinition{ID: "codex", Kind: "codex", Binary: "codex"}
		if _, err := e.dispatchRunnerTask(ctx, runner.ID, run, run.Generation, node, sb, "workspace", ex, role, assets, "fixture", "inv", opts, nil); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		var inv *domain.RunnerInvocation
		for _, task := range s.RunnerTasks() {
			if task.RunID == run.ID {
				inv = task.Invocation
			}
		}
		if inv == nil || len(inv.Assets.SkillFiles[skill.ID]) != len(files) || len(inv.Assets.Rules) != 1 {
			t.Fatal("Runner lost declared role assets")
		}
		dir := t.TempDir()
		if _, err := e.runner.PrepareRemote(dir, runtime.RemoteInvocation{InvocationID: inv.InvocationID, Executor: inv.Executor, Agent: inv.Agent, Assets: inv.Assets, Options: opts, Prompt: "fixture"}); err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(dir, ".agentflow", role.ID)
		prompt, err := os.ReadFile(filepath.Join(root, "agent-system.md"))
		if err != nil || !strings.Contains(string(prompt), rule.Content) || !strings.Contains(string(prompt), skill.ID) {
			t.Fatal("materialized role lost its selected rule or skill")
		}
		for _, file := range files {
			body, err := os.ReadFile(filepath.Join(root, "skills", skill.ID, file.Path))
			// The existing runtime supplies SKILL.md frontmatter. Other
			// uploaded files, including binary assets, must remain exact.
			matches := string(body) == string(file.Content)
			if file.Path == "SKILL.md" {
				matches = strings.Contains(string(body), string(file.Content))
			}
			if err != nil || !matches {
				t.Fatalf("file %s changed: %v", file.Path, err)
			}
		}
	}
}
