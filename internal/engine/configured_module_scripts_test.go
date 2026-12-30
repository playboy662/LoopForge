package engine

import (
	"strings"
	"testing"

	"agentflow/internal/domain"
	lfRuntime "agentflow/internal/runtime"
)

func TestConfiguredModuleKeepsDeclaredCommandsAndArtifactPaths(t *testing.T) {
	for _, language := range []string{"python", "shell"} {
		t.Run(language, func(t *testing.T) {
			fixture, _, wf, ec := configuredInputFixture(t)
			e := New(fixture.repo, lfRuntime.NewManagerWithLimit(t.TempDir(), 1))
			ec.BusinessModule = "测量模块"
			node := domain.WorkflowNode{ID: "export-measurement", Type: "script", ScriptLanguage: language, MaxAttempts: 1,
				ArtifactOutputs: []domain.ArtifactContract{{Name: "measurement", Path: "measurements/result.csv", MediaType: "text/csv", Required: true}},
				Script:          "mkdir -p measurements\nprintf 'x,y\\n1,2\\n' > measurements/result.csv\nprintf DECLARED-COMMAND"}
			if language == "python" {
				node.Script = "import pathlib\np=pathlib.Path('measurements');p.mkdir()\n(p/'result.csv').write_text('x,y\\n1,2\\n')\nprint('DECLARED-COMMAND')"
			}
			wf.Nodes, wf.Inputs, wf.SandboxProfileID = []domain.WorkflowNode{node}, nil, "test-native"
			run := domain.Run{ID: "configured-module-" + language, WorkflowID: wf.ID, WorkflowSnapshot: wf, ExecutionContext: ec,
				Nodes: map[string]*domain.NodeRun{node.ID: {NodeID: node.ID, Status: "pending"}}}
			leaseRunnerDispatch(t, e, run)
			t.Cleanup(func() { _ = e.sandboxes.DestroyRun(run.ID) })
			e.executeNode(t.Context(), run.ID, wf, node)
			stored, _ := e.repo.RunState(run.ID)
			if n := stored.Nodes[node.ID]; n.Status != "succeeded" || !strings.Contains(n.Output, "DECLARED-COMMAND") {
				t.Fatalf("module replaced configured command: %+v", n)
			}
			if len(stored.Artifacts) != 1 || stored.Artifacts[0].Path != node.ArtifactOutputs[0].Path || stored.Artifacts[0].Content != "x,y\n1,2\n" {
				t.Fatalf("module replaced declared output: %+v", stored.Artifacts)
			}
		})
	}
}
