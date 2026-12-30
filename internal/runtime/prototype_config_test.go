package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestPrototypeInvocationIsolation(t *testing.T) {
	for _, kind := range append([]string{"codex", "claude-code", "codebuddy"}, AgentCLIKinds...) {
		t.Run(kind, func(t *testing.T) {
			workspace := t.TempDir()
			ex := domain.ExecutorDefinition{Kind: kind}
			agent := domain.AgentDefinition{ID: "same-role", ProjectID: "demo"}
			roots := map[string]bool{}
			for _, id := range []string{strings.Repeat("same-prefix-", 6) + "one", strings.Repeat("same-prefix-", 6) + "two"} {
				binding := &domain.PrototypeBinding{ProjectID: "demo", RunID: "same-run", NodeID: "renamed-step", InvocationID: id, AgentID: agent.ID, Path: "reports/visual.htm"}
				opts := InvocationOptions{Prototype: binding, RunID: binding.RunID, NodeID: binding.NodeID, BrowserMCP: &domain.MCPServerDefinition{ID: BrowserMCPServerID, Transport: "http", URL: "http://127.0.0.1:8931/mcp"}, prototypeToken: "one-use-secret"}
				opts.prototype = &domain.MCPServerDefinition{ID: prototypeServer, Transport: "stdio", Command: "python3", Args: []string{"-c", prototypePipe, "@test-" + id, "client"}}
				if kind == "codex" {
					opts.CodexMCPPolicy = &domain.CodexMCPPolicy{ProjectID: "demo", BrowserVerification: true}
				}
				compiled, err := materializeInvocationForDriver(workspace, id, ex, agent, domain.AgentAssetBundle{}, opts, "docker")
				if err != nil {
					t.Fatal(err)
				}
				if roots[compiled.AgentRoot] {
					t.Fatal("tasks share agent configuration")
				}
				roots[compiled.AgentRoot] = true
				if !compiled.HasMCP {
					t.Fatal("MCP missing")
				}
				if kind == "codex" && !strings.Contains(strings.Join(compiled.Args, " "), `env_vars=["LOOPFORGE_PROTOTYPE_TOKEN"]`) {
					t.Fatal("token environment not scoped to prototype MCP")
				}
				prepared, err := NewExecutorRunner().PrepareRemote(workspace, RemoteInvocation{InvocationID: id, Executor: ex, Agent: agent, Options: opts, Driver: "docker"})
				if err != nil || prepared.Command.environment["LOOPFORGE_PROTOTYPE_TOKEN"] != "one-use-secret" {
					t.Fatal("runner lost ephemeral token", err)
				}
				if err := filepath.Walk(workspace, func(path string, info os.FileInfo, err error) error {
					if err != nil {
						return err
					}
					if info.Mode().IsRegular() {
						b, err := os.ReadFile(path)
						if err != nil {
							return err
						}
						if strings.Contains(string(b), "one-use-secret") {
							t.Fatalf("token persisted at %s", path)
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				file := filepath.Join(workspace, ".agentflow", "config", prototypeAgentID(agent.ID, id), "mcp.json")
				var config struct {
					MCPServers map[string]any `json:"mcpServers"`
				}
				raw, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if err = json.Unmarshal(raw, &config); err != nil || config.MCPServers[prototypeServer] == nil {
					t.Fatal("provider configuration lost selected tool", err)
				}
			}
		})
	}
}

func TestPrototypeOptInFailsClosed(t *testing.T) {
	v := prototypeTaskFixture().Invocation
	ctx := WithLoopProjectCredentials(t.Context(), "demo", nil)
	opts := InvocationOptions{RunID: v.RunID, NodeID: v.NodeID, Prototype: v.Prototype}
	// No sandbox, image or browser can be silently substituted when selected.
	if _, err := AttachPrototypeBrowser(ctx, nil, v.InvocationID, v.Executor, v.Agent, &opts); err == nil {
		t.Fatal("unavailable environment accepted")
	}
	opts.Prototype = nil
	if stop, err := AttachPrototypeBrowser(ctx, nil, v.InvocationID, v.Executor, v.Agent, &opts); err != nil || stop != nil {
		t.Fatal("unselected workflow changed", err)
	}
}
