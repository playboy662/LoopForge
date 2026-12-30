package engine

import (
	"reflect"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// Restored files and a default or empty retry message must not remove the
// node's fresh-output instructions. This checks actual task-book assembly;
// it does not ask a model to write files or execute a business workflow.
func TestProductRetryPromptKeepsFreshOutputInstructions(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if _, err = s.InstallDualRepoTemplates(); err != nil {
		t.Fatal(err)
	}
	w, _ := s.Workflow("generic-dualrepo-product")
	for _, workspace := range []bool{false, true} {
		selected := w
		if workspace {
			selected = domain.WorkspaceWorkflow(selected)
		}
		var n domain.WorkflowNode
		for _, candidate := range selected.Nodes {
			if candidate.ID == "product-stage" {
				n = candidate
			}
		}
		want := []domain.ArtifactContract{
			{Name: "product", Path: ".loopforge-delivery/draft/product/PRD.md", MediaType: "text/markdown", Required: true},
			{Name: "product-evidence", Path: ".loopforge-delivery/draft/product.json", MediaType: "application/json", Required: true},
		}
		if !reflect.DeepEqual(n.ArtifactOutputs, want) {
			t.Fatalf("artifact contracts changed: %+v", n.ArtifactOutputs)
		}
		for _, feedback := range []string{"", "恢复执行，重试当前节点", "仅修复失败项"} {
			r := domain.Run{ID: "retry-synthetic", Input: "保留原需求", WorkflowSnapshot: selected,
				ExecutionContext: domain.TelemetryContext{Language: "zh"},
				HumanContext:     feedback,
				Nodes:            map[string]*domain.NodeRun{n.ID: {NodeID: n.ID, Status: "running", Attempt: 4, Feedback: feedback, ResumeSessionID: "restored-session", Output: "旧文件已经恢复"}}}
			prompt := renderPromptWithStore(s, selected, n, r)
			for _, text := range []string{"本轮实际重新生成并写出", "保留原需求和 flowId", "内容不变时无需制造差异", "不免除本轮重新写出两件交付物", "核实两件均为本轮实际产出且内容一致", "不能仅复核沿用恢复的旧文件", "仅修复失败项", want[0].Path, want[1].Path} {
				if !strings.Contains(prompt, text) {
					t.Fatalf("workspace=%v feedback=%q missing %q", workspace, feedback, text)
				}
			}
			if !strings.Contains(prompt, r.Input) {
				t.Fatal("original requirement lost")
			}
		}
	}
}
