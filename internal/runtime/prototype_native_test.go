package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// Two renamed tasks deliberately share a role, node and workspace. Each gets
// its own source and one-use transport; no operator scope or parent is needed.
func TestPrototypeNative(t *testing.T) {
	image := os.Getenv("LOOPFORGE_TEST_PROTOTYPE_IMAGE")
	if runtime.GOOS != "darwin" || !prototypeDigest.MatchString(image) {
		t.Skip("requires macOS and a pinned browser image")
	}
	t.Setenv("AGENTFLOW_BROWSER_IMAGE", image)
	t.Setenv("AGENTFLOW_BROWSER", "always")
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	box := &processSandbox{workspace: workspace, driver: "seatbelt", binary: "/usr/bin/sandbox-exec"}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	ctx = WithLoopProjectCredentials(ctx, "demo", nil)
	opts := make([]InvocationOptions, 2)
	for i := range opts {
		path := fmt.Sprintf("outputs/source-%d.html", i)
		if err = os.MkdirAll(filepath.Join(workspace, "outputs"), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(workspace, path), []byte(fmt.Sprintf("<button>task-%d-only</button>", i)), 0600); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("task-%d", i)
		opts[i] = InvocationOptions{RunID: "custom-run", NodeID: "same-step", Prototype: &domain.PrototypeBinding{ProjectID: "demo", RunID: "custom-run", NodeID: "same-step", InvocationID: id, AgentID: "same-role", Path: path}, BrowserMCP: &domain.MCPServerDefinition{ID: BrowserMCPServerID}}
		stop, err := AttachPrototypeBrowser(ctx, box, id, domain.ExecutorDefinition{Kind: "claude-code"}, domain.AgentDefinition{ID: "same-role", ProjectID: "demo"}, &opts[i])
		if err != nil {
			t.Fatal("native capability not available", err)
		}
		defer stop()
	}
	if opts[0].prototypeToken == opts[1].prototypeToken {
		t.Fatal("tasks shared a token")
	}
	for i := range opts {
		m := opts[i].prototype
		cmd, err := box.command(ctx, WithCommandEnvironment(CommandSpec{Argv: append([]string{m.Command}, m.Args...)}, map[string]string{"LOOPFORGE_PROTOTYPE_TOKEN": opts[i].prototypeToken}), os.Environ())
		if err != nil {
			t.Fatal(err)
		}
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		enc, dec := json.NewEncoder(in), json.NewDecoder(bufio.NewReader(out))
		if err = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "prototype_open", "arguments": map[string]any{}}}); err != nil {
			t.Fatal(err)
		}
		var response json.RawMessage
		if err = dec.Decode(&response); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(response), fmt.Sprintf("task-%d-only", i)) || strings.Contains(string(response), fmt.Sprintf("task-%d-only", 1-i)) {
			t.Fatal("source leaked across tasks", string(response))
		}
		in.Close()
		if err = cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
}
