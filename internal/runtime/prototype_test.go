package runtime

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

const prototypePath = "design/preview/page.html"

const prototypeScopeFixture = "demo/run-2/run-1/designer"

func prototypeTaskFixture() domain.RunnerTask {
	return domain.RunnerTask{ID: "task", RunnerID: "test-machine", RunID: "run-2", NodeID: "ui", Attempt: 1, MaxAttempts: 1, Provider: "codex", Workspace: "runs/run-1/workspace",
		Sandbox: &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{Driver: "docker"}},
		Invocation: &domain.RunnerInvocation{RunID: "run-2", NodeID: "ui", InvocationID: "run-2--ui-1-1", GateResultPath: ".agentflow/gate-results/run-2--ui/attempt-1.json", LoopProjectID: "demo",
			Executor: domain.ExecutorDefinition{Kind: "codex"}, Agent: domain.AgentDefinition{ID: "designer", ProjectID: "demo"},
			Prototype:      &domain.PrototypeBinding{ProjectID: "demo", RunID: "run-2", NodeID: "ui", InvocationID: "run-2--ui-1-1", AgentID: "designer", Path: prototypePath},
			CodexMCPPolicy: &domain.CodexMCPPolicy{ProjectID: "demo", BrowserVerification: true}}}
}

func TestPrototypeScope(t *testing.T) {
	ctx := WithLoopProjectCredentials(t.Context(), "demo", nil)
	check := func(v *domain.RunnerInvocation) bool {
		return prototypeAllowed(ctx, v.InvocationID, v.Executor, v.Agent, InvocationOptions{RunID: v.RunID, NodeID: v.NodeID, Prototype: v.Prototype, CodexMCPPolicy: v.CodexMCPPolicy, DisableBrowser: v.DisableBrowser})
	}
	for _, node := range []string{"ui", "interaction-draft", "standalone", "nested"} {
		v := prototypeTaskFixture().Invocation
		v.NodeID, v.Prototype.NodeID = node, node
		v.InvocationID, v.Prototype.InvocationID = "task-"+node, "task-"+node
		if !check(v) {
			t.Fatal("configured renamed task rejected", node)
		}
	}
	for _, kind := range append([]string{"codex", "claude-code", "codebuddy"}, AgentCLIKinds...) {
		v := prototypeTaskFixture().Invocation
		v.Executor.Kind = kind
		if !check(v) {
			t.Fatal("supported MCP executor rejected", kind)
		}
	}
	for i, mutate := range []func(*domain.RunnerInvocation){
		func(v *domain.RunnerInvocation) { v.Prototype = nil },
		func(v *domain.RunnerInvocation) { v.Prototype.ProjectID = "other" },
		func(v *domain.RunnerInvocation) { v.Prototype.RunID = "other" },
		func(v *domain.RunnerInvocation) { v.Prototype.NodeID = "other" },
		func(v *domain.RunnerInvocation) { v.Prototype.AgentID = "other" },
		func(v *domain.RunnerInvocation) { v.Prototype.InvocationID = "other" },
		func(v *domain.RunnerInvocation) { v.Prototype.Path = "../other.html" },
		func(v *domain.RunnerInvocation) {
			v.InvocationID = "../other"
			v.Prototype.InvocationID = v.InvocationID
		},
		func(v *domain.RunnerInvocation) { v.CodexMCPPolicy.BrowserVerification = false },
		func(v *domain.RunnerInvocation) { v.DisableBrowser = true },
		func(v *domain.RunnerInvocation) { v.Executor.Kind = "shell" },
	} {
		v := prototypeTaskFixture().Invocation
		mutate(v)
		if check(v) {
			t.Fatal("invalid binding accepted", i)
		}
	}
}

func TestPrototypeDomainIdentifiersAndLongChildInvocation(t *testing.T) {
	for _, role := range []string{"Design-Team", "画图师", strings.Repeat("d", 64)} {
		for _, node := range []string{"map_preview", "customer-prototype-draft", strings.Repeat("step-", 20)} {
			v := prototypeTaskFixture().Invocation
			v.LoopProjectID, v.Prototype.ProjectID, v.Agent.ProjectID = "custom_TEST", "custom_TEST", "custom_TEST"
			v.CodexMCPPolicy.ProjectID = "custom_TEST"
			v.Agent.ID, v.Prototype.AgentID = role, role
			v.RunID = "run-1798603204439349479--" + node
			v.NodeID, v.Prototype.NodeID = node, node
			v.InvocationID = v.RunID + "--" + node + "-1-1"
			v.Prototype.RunID, v.Prototype.InvocationID = v.RunID, v.InvocationID
			ctx := WithLoopProjectCredentials(t.Context(), "custom_TEST", nil)
			if !prototypeAllowed(ctx, v.InvocationID, v.Executor, v.Agent, InvocationOptions{RunID: v.RunID, NodeID: v.NodeID, Prototype: v.Prototype, CodexMCPPolicy: v.CodexMCPPolicy}) {
				t.Fatal(role, node, "rejected")
			}
		}
	}
	for _, bad := range []string{"", "../other", "a/b", "a\\b", "line\n", "bad\x00", strings.Repeat("a", 4097)} {
		if prototypeTaskID(bad) {
			t.Fatal("invalid compound id accepted", bad)
		}
	}
}

func TestPrototypeVersion(t *testing.T) {
	for _, mode := range []string{"missing", "empty", "link", "parent", "hardlink", "changed", "replaced", "root"} {
		t.Run(mode, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			workspace := filepath.Join(dir, "workspace")
			file := filepath.Join(workspace, prototypePath)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(os.MkdirAll(filepath.Dir(file), 0700))
			f, err := prototypeFile(workspace, nil, "")
			must(err)
			defer f.Close()
			src := prototypeSource{relative: prototypePath, root: f}
			if mode == "empty" {
				must(os.WriteFile(file, nil, 0600))
			} else if mode != "missing" {
				must(os.WriteFile(file, []byte("original"), 0600))
				if mode == "link" || mode == "parent" || mode == "hardlink" {
					path := file
					if mode == "parent" {
						path = filepath.Dir(path)
					}
					must(os.Rename(path, path+".other"))
					if mode == "hardlink" {
						must(os.Link(path+".other", path))
					} else {
						must(os.Symlink(path+".other", path))
					}
				} else {
					var document bytes.Buffer
					must(src.read(t.Context(), func(int64) (io.Writer, error) { return &document, nil }))
					data := document.Bytes()
					if string(data) != "original" {
						t.Fatal("wrong document")
					}
					switch mode {
					case "changed":
						must(os.WriteFile(file, []byte("modified"), 0600))
					case "replaced":
						must(os.Rename(file, file+".other"))
						must(os.WriteFile(file, data, 0600))
					case "root":
						must(os.Rename(workspace, workspace+".other"))
						must(os.MkdirAll(filepath.Dir(file), 0700))
						must(os.WriteFile(file, data, 0600))
					}
				}
			}
			if err = src.read(t.Context(), nil); err == nil {
				t.Fatal("unsafe file accepted")
			}
		})
	}
}

func largePrototypeHTML() string {
	const head = "<!doctype html><meta charset=utf-8><!--"
	const tail = "--><button onclick=\"this.textContent='saved'\">Save</button>"
	return head + strings.Repeat("x", (16<<20)-len(head)-len(tail)) + tail
}

func TestPrototypeLargeDocument(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, prototypePath)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	page := largePrototypeHTML()
	if err := os.WriteFile(file, []byte(page), 0600); err != nil {
		t.Fatal(err)
	}
	// Use a whole-second timestamp so the test is portable across filesystems.
	stamp := time.Unix(1700000000, 0)
	if err := os.Chtimes(file, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	root, err := prototypeFile(dir, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	src := prototypeSource{relative: prototypePath, root: root}
	received := sha256.New()
	err = src.read(t.Context(), func(size int64) (io.Writer, error) {
		if size != int64(len(page)) {
			t.Fatalf("wrong page size %d", size)
		}
		return received, nil
	})
	if err != nil || fmt.Sprintf("%x", received.Sum(nil)) != src.digest || src.digest != fmt.Sprintf("%x", sha256.Sum256([]byte(page))) {
		t.Fatalf("failed to stream the 16 MiB prototype: digest=%s, error=%v", src.digest, err)
	}
	if err := src.read(t.Context(), nil); err != nil {
		t.Fatalf("unchanged large prototype should verify without retaining HTML: %v", err)
	}
	// Keep both the inode and mtime unchanged; the digest must detect the edit.
	info := src.pinned
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte("y"), 8<<20)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("edit prototype: %v / %v", err, closeErr)
	}
	if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(file)
	if err != nil || !os.SameFile(info, after) || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
		t.Fatalf("cannot test the hash in isolation: %v", err)
	}
	if err := src.read(t.Context(), nil); err == nil {
		t.Fatal("changed large prototype accepted")
	}
}

type prototypeFrameFunc func([]byte) (int, error)

func (fn prototypeFrameFunc) Write(b []byte) (int, error) { return fn(b) }

func sparsePrototype(t testing.TB, size int64) (*prototypeSource, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, prototypePath)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	err = f.Truncate(size)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("create fixture: %v / %v", err, closeErr)
	}
	root, err := prototypeFile(dir, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return &prototypeSource{relative: prototypePath, root: root}, path
}

// A receiver on the end of the wire, without access to the workspace. No
// single JSON frame is allowed to grow with the document. A short read after
// begin must abort the partial transfer before the next open; cancellation
// must stop reading and never commit. No browser or model is needed.
func TestPrototypePageTransport(t *testing.T) {
	const open = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"prototype_open","arguments":{}}}` + "\n"
	const receipt = `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}` + "\n"
	for _, mode := range []string{"large", "interrupted-and-reopened", "cancelled", "broken-writer"} {
		t.Run(mode, func(t *testing.T) {
			size := int64(4 * prototypeChunkSize)
			if mode == "large" {
				size = 64 << 20
			}
			source, path := sparsePrototype(t, size)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			hash := sha256.New()
			var announced, received int64
			var chunks, commits, aborts int
			var pending bool
			sink := prototypeFrameFunc(func(b []byte) (int, error) {
				t.Helper()
				if len(b) > 2*prototypeChunkSize {
					t.Fatalf("whole-page/oversized wire write: %d bytes", len(b))
				}
				var f struct {
					PageBytes int64
					PageChunk []byte
					PageAbort bool
					RPC       json.RawMessage
					Digest    string
				}
				if err := json.Unmarshal(b, &f); err != nil {
					t.Fatal(err)
				}
				switch {
				case f.PageBytes > 0:
					if pending {
						t.Fatal("began without discarding previous partial page")
					}
					pending, announced, received = true, f.PageBytes, 0
					hash.Reset()
				case len(f.PageChunk) > 0:
					if !pending || len(f.PageChunk) > prototypeChunkSize {
						t.Fatal("out-of-frame data")
					}
					hash.Write(f.PageChunk)
					received += int64(len(f.PageChunk))
					chunks++
					if chunks == 1 {
						switch mode {
						case "interrupted-and-reopened":
							if err := os.Truncate(path, int64(prototypeChunkSize)); err != nil {
								t.Fatal(err)
							}
						case "cancelled":
							cancel()
						case "broken-writer":
							return 0, io.ErrClosedPipe
						}
					}
				case f.PageAbort:
					if !pending {
						t.Fatal("expected partial transfer")
					}
					pending = false
					aborts++
				case f.RPC != nil:
					if !pending || received != announced || f.Digest != fmt.Sprintf("%x", hash.Sum(nil)) {
						t.Fatal("unverified or truncated commit")
					}
					pending = false
					commits++
				default:
					t.Fatal("unknown renderer frame")
				}
				return len(b), nil
			})
			calls := open
			if mode == "interrupted-and-reopened" {
				calls += open
			}
			var replies bytes.Buffer
			servePrototype(ctx, strings.NewReader(calls), &replies, sink, strings.NewReader(receipt), source, "test")
			switch mode {
			case "large":
				if commits != 1 || aborts != 0 || received != size || chunks < 2 || !strings.Contains(replies.String(), "ok") {
					t.Fatalf("large page: commits=%d aborts=%d bytes=%d chunks=%d replies=%.200s", commits, aborts, received, chunks, replies.Bytes())
				}
			case "interrupted-and-reopened":
				if commits != 1 || aborts != 1 || received != int64(prototypeChunkSize) || !strings.Contains(replies.String(), "isError") || !strings.Contains(replies.String(), "ok") {
					t.Fatalf("reopen: commits=%d aborts=%d bytes=%d reply=%.200s", commits, aborts, received, replies.Bytes())
				}
			default:
				if commits != 0 || chunks != 1 || replies.String() != "test\n" {
					t.Fatalf("incomplete transfer produced a receipt: commits=%d chunks=%d reply=%.200s", commits, chunks, replies.Bytes())
				}
			}
		})
	}
}

// Measure the Go host independently of the resource-limited browser. This
// includes file hashing AND JSON/base64 framing; the sink retains no bytes.
func BenchmarkPrototypeTransfer(b *testing.B) {
	for _, mib := range []int64{16, 64} {
		b.Run(fmt.Sprintf("%dMiB", mib), func(b *testing.B) {
			source, _ := sparsePrototype(b, mib<<20)
			transfer := &prototypeTransfer{enc: json.NewEncoder(io.Discard)}
			b.ReportAllocs()
			b.SetBytes(mib << 20)
			for b.Loop() {
				if err := source.read(b.Context(), transfer.begin); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestPrototypePolicy(t *testing.T) {
	v := prototypeTaskFixture().Invocation
	opts := InvocationOptions{RunID: v.RunID, NodeID: "ui", Prototype: v.Prototype, CodexMCPPolicy: v.CodexMCPPolicy, BrowserMCP: &domain.MCPServerDefinition{ID: BrowserMCPServerID, Transport: "http", URL: "http://127.0.0.1:8931/mcp"}}
	opts.prototypeToken = "one-use-secret"
	opts.prototype = &domain.MCPServerDefinition{ID: prototypeServer, Transport: "stdio", Command: "python3", Args: []string{"-IBS", "-c", prototypePipe, "test", "client"}}
	compile := func() string {
		root := t.TempDir()
		c, err := materializeInvocationForDriver(root, v.InvocationID, v.Executor, v.Agent, domain.AgentAssetBundle{}, opts, "docker")
		if err != nil {
			t.Fatal(err)
		}
		if err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.Mode().IsRegular() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if strings.Contains(string(data), "one-use-secret") {
					t.Fatal("private arguments persisted", path)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		assertCodexBrowserPolicy(t, c.Args, opts.prototype != nil)
		return strings.Join(c.Args, " ")
	}
	cmd := compile()
	for _, tool := range prototypeTools {
		if strings.Count(cmd, tool) < 3 || !strings.Contains(cmd, "mcp_servers."+prototypeServer+".tools."+tool+".approval_mode=") {
			t.Fatal("missing UI tool or prompt", tool)
		}
	}
	if !strings.Contains(cmd, "可选无参 prototype_reload") || !strings.Contains(cmd, "documentId") || !strings.Contains(cmd, "再次调用 prototype_open") || !strings.Contains(cmd, "最终版本回执") || !strings.Contains(cmd, prototypePath) || !strings.Contains(cmd, "仅在独立断网的 loopforge-prototype 中使用假数据交互") || strings.Contains(cmd, "需点击、填写或提交时请交由人工确认") {
		t.Fatal("wrong UI policy")
	}
	opts.prototype = nil
	opts.Prototype = nil
	cmd = compile()
	if strings.Contains(cmd, prototypeServer) || !strings.Contains(cmd, "点击、填表、截图都用它") || strings.Count(cmd, ".approval_mode=") != len(codexBrowserApprovalTools) {
		t.Fatal("changed shared browser")
	}
	_, err := PrepareLoopMCPAssets(t.Context(), domain.AgentAssetBundle{MCPServers: []domain.MCPServerDefinition{{ID: prototypeServer}}}, v.Agent, &opts)
	if err == nil {
		t.Fatal("user MCP claimed built-in id")
	}
}

// Opt-in: exercise the actual Docker stdio relay, restricted Chromium and MCP
// schema against synthetic files. No host browser, workspace mounts or model.
func TestPrototypeDocker(t *testing.T) {
	image := os.Getenv("LOOPFORGE_TEST_PROTOTYPE_IMAGE")
	if !prototypeDigest.MatchString(image) {
		t.Skip("requires a pinned local browser image")
	}
	// Production runs the Python relay in the workspace sandbox, not
	// the browser image. These roles can use separate local pinned images.
	sandboxImage := os.Getenv("LOOPFORGE_TEST_PROTOTYPE_SANDBOX_IMAGE")
	if sandboxImage == "" {
		sandboxImage = image
	} else if !prototypeDigest.MatchString(sandboxImage) {
		t.Fatal("invalid prototype sandbox image: use a local, pinned image ID")
	}
	t.Setenv("AGENTFLOW_BROWSER_IMAGE", image)
	t.Setenv("AGENTFLOW_BROWSER", "always")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	ctx = WithLoopProjectCredentials(ctx, "demo", map[string]string{"SECRET": "fixture-only"})
	name := "loopforge-bridge-test-" + strings.ToLower(rand.Text())
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "-d", "--name", name, "--network=none", "--pull=never", "--read-only", "--cap-drop=ALL", "--user=1001:1001", "--entrypoint=sleep", sandboxImage, "110")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	defer exec.Command("docker", "rm", "-f", name).Run()
	// Feed the real receiver directly. Previously discarded bytes and a
	// mismatched digest must not open a page or poison the next valid open.
	t.Run("wire-integrity", func(t *testing.T) {
		const body = "<button>verified</button>"
		const other = "<button>rejected</button>"
		var frames bytes.Buffer
		enc := json.NewEncoder(&frames)
		frame := func(f any) {
			t.Helper()
			if err := enc.Encode(f); err != nil {
				t.Fatal(err)
			}
		}
		frame(map[string]int{"pageBytes": len(other)})
		frame(map[string][]byte{"pageChunk": []byte("partial")})
		frame(map[string]bool{"pageAbort": true})
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		for i, doc := range []string{other, body} {
			frame(map[string]int{"pageBytes": len(doc)})
			frame(map[string][]byte{"pageChunk": []byte(doc)})
			frame(map[string]any{"digest": digest, "rpc": map[string]any{"id": i + 1, "method": "tools/call", "params": map[string]string{"name": "prototype_open"}}})
		}
		browserName := "loopforge-receiver-test-" + strings.ToLower(rand.Text())
		browser := prototypeBrowserCommand(ctx, browserName, image)
		defer exec.Command("docker", "rm", "-f", browserName).Run()
		browser.Stdin = &frames
		raw, err := browser.Output()
		if err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		for i := 0; i < 2; i++ {
			var res struct {
				ID     int
				Result struct {
					IsError bool
					Content []struct{ Text string }
				}
			}
			if err := dec.Decode(&res); err != nil || res.ID != i+1 || res.Result.IsError != (i == 0) || len(res.Result.Content) != 1 {
				t.Fatalf("bad receipt %d: %v / %.200s", i, err, raw)
			}
			if i == 1 && (!strings.Contains(res.Result.Content[0].Text, "verified") || !strings.Contains(res.Result.Content[0].Text, digest)) {
				t.Fatal("receiver did not render committed bytes")
			}
		}
	})
	fixture := `<!doctype html><meta charset=utf-8><form><input aria-label="name"><button>Save</button></form><output>new</output><script>
 document.querySelector("form").onsubmit=e=>{e.preventDefault();localStorage.item=document.querySelector('input').value;document.querySelector("output").textContent='saved:'+localStorage.item}
 window.onresize=()=>{document.querySelector("output").textContent="resized:"+(localStorage.item||'empty')}
 </script>`
	type invoke func(string, map[string]any, bool) string
	run := func(t *testing.T, html string, check func(string, invoke)) {
		t.Helper()
		task := prototypeTaskFixture()
		task.RunID, task.Invocation.RunID, task.Invocation.Prototype.RunID = "run-1798603204439349479", "run-1798603204439349479", "run-1798603204439349479"
		task.NodeID, task.Invocation.NodeID, task.Invocation.Prototype.NodeID = "customer-prototype-draft", "customer-prototype-draft", "customer-prototype-draft"
		task.Invocation.InvocationID = task.RunID + "--" + task.NodeID + "-1-1"
		task.Invocation.Prototype.InvocationID = task.Invocation.InvocationID
		task.Invocation.Agent.ID, task.Invocation.Prototype.AgentID = "画图师", "画图师"
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		box := &dockerSandbox{name: name, workspace: filepath.Join(dir, task.Workspace), profile: task.Sandbox.Profile}
		file := filepath.Join(box.workspace, prototypePath)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(html), 0600); err != nil {
			t.Fatal(err)
		}
		opts := InvocationOptions{RunID: task.RunID, NodeID: task.NodeID, Prototype: task.Invocation.Prototype, CodexMCPPolicy: task.Invocation.CodexMCPPolicy, BrowserMCP: &domain.MCPServerDefinition{ID: BrowserMCPServerID}}
		stop, err := AttachPrototypeBrowser(ctx, box, task.Invocation.InvocationID, task.Invocation.Executor, task.Invocation.Agent, &opts)
		if err != nil || stop == nil {
			t.Fatal("bind", err)
		}
		defer stop()
		m := opts.prototype
		c := exec.CommandContext(ctx, "docker", append([]string{"exec", "-i", "-e", "LOOPFORGE_PROTOTYPE_TOKEN=" + opts.prototypeToken, name, m.Command}, m.Args...)...)
		in, err := c.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := c.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = c.Start(); err != nil {
			t.Fatal(err)
		}
		defer c.Wait()
		defer in.Close()
		enc, dec := json.NewEncoder(in), json.NewDecoder(bufio.NewReader(out))
		id := 0
		rpc := func(method string, params any) json.RawMessage {
			t.Helper()
			id++
			if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
				t.Fatal(err)
			}
			var res struct {
				ID     int
				Result json.RawMessage
			}
			if err := dec.Decode(&res); err != nil || res.ID != id {
				t.Fatal(method, id, err)
			}
			return res.Result
		}
		rpc("initialize", map[string]any{"protocolVersion": "2025-06-18"})
		var list struct {
			Tools []struct {
				Name        string
				InputSchema struct {
					Properties           map[string]any
					Required             []string
					AdditionalProperties bool
				}
			}
		}
		if json.Unmarshal(rpc("tools/list", map[string]any{}), &list) != nil || len(list.Tools) != len(prototypeTools) {
			t.Fatal("bad list")
		}
		for i, tool := range list.Tools {
			if tool.Name == "prototype_reload" && (len(tool.InputSchema.Properties) != 0 || len(tool.InputSchema.Required) != 0 || tool.InputSchema.AdditionalProperties) {
				t.Fatal("reload must have no arguments")
			}
			if tool.Name != prototypeTools[i] {
				t.Fatal("wrong tool", tool.Name)
			}
		}
		check(file, func(name string, args map[string]any, ok bool) string {
			t.Helper()
			if args == nil {
				args = map[string]any{}
			}
			var res struct {
				IsError bool
				Content []struct{ Type, Text, Data string }
			}
			raw := rpc("tools/call", map[string]any{"name": name, "arguments": args})
			if json.Unmarshal(raw, &res) != nil || res.IsError == ok || len(res.Content) == 0 {
				t.Fatalf("action %s ok=%t unexpected result %.200s", name, ok, raw)
			}
			text := res.Content[0].Text
			if !ok {
				return text
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text, fmt.Sprintf("%x", sha256.Sum256(data))) || !strings.Contains(text, name) {
				t.Fatal("missing binding")
			}
			if ok && name == "prototype_screenshot" && (len(res.Content) != 2 || !strings.HasPrefix(res.Content[1].Data, "iVBOR")) {
				t.Fatal("missing PNG")
			}
			return text
		})
	}
	t.Run("large-document", func(t *testing.T) {
		run(t, largePrototypeHTML(), func(_ string, call invoke) {
			call("prototype_open", nil, true)
			if got := call("prototype_click", map[string]any{"ref": 1}, true); !strings.Contains(got, "saved") {
				t.Fatal(got)
			}
			call("prototype_snapshot", nil, true)
		})
	})
	t.Run("interaction", func(t *testing.T) {
		run(t, fixture, func(_ string, call invoke) {
			call("prototype_open", map[string]any{"url": "file:///private"}, false)
			call("prototype_open", nil, true)
			call("prototype_fill", map[string]any{"ref": 1, "value": "synthetic"}, true)
			got := call("prototype_click", map[string]any{"ref": 4}, true)
			if !strings.Contains(got, "saved:synthetic") {
				t.Fatal(got)
			}
			call("prototype_click", map[string]any{"ref": 4}, false)
			got = call("prototype_viewport", map[string]any{"width": 1600}, true)
			if !strings.Contains(got, "resized:synthetic") || !strings.Contains(got, "1600") {
				t.Fatal(got)
			}
			call("prototype_fill", map[string]any{"ref": 7, "value": "example"}, true)
			if got = call("prototype_key", map[string]any{"key": "Enter"}, true); !strings.Contains(got, "saved:example") {
				t.Fatal(got)
			}
			call("prototype_viewport", map[string]any{"width": 1280}, true)
			call("prototype_screenshot", nil, true)
			call("prototype_snapshot", nil, true)
			call("prototype_key", map[string]any{"key": "Control+L"}, false)
			call("prototype_viewport", map[string]any{"width": 1920, "height": 1080}, true)
			call("prototype_viewport", map[string]any{"width": 4000}, false)
			call("prototype_click", map[string]any{"selector": "button"}, false)
			call("prototype_screenshot", map[string]any{"filename": "other"}, false)
			call("browser_evaluate", map[string]any{"script": "1"}, false)
		})
	})
	// Each subtest uses one task, one Docker relay, one MCP initialization.
	t.Run("reload", func(t *testing.T) {
		const html = `<!doctype html><button>Add</button><output></output><script>
let rows=0
function show() {
 document.querySelector("output").textContent = [rows,localStorage.item||"empty",sessionStorage.item||"empty",innerWidth,performance.getEntriesByType("navigation")[0].type].join("/")
}
document.querySelector("button").onclick=()=>{rows++;localStorage.item="local";sessionStorage.item="session";show()}
window.onresize=show
show()
</script>`
		run(t, html, func(file string, call invoke) {
			var lastRef int
			verify := func(text, expected string, generation, doc, width int) {
				t.Helper()
				var result struct {
					Generation, DocumentID int
					VisibleText            string
					Viewport               struct{ Width int }
					Controls               []struct{ Ref int }
				}
				if json.Unmarshal([]byte(text), &result) != nil || result.Generation != generation || result.DocumentID != doc || result.Viewport.Width != width || !strings.Contains(result.VisibleText, expected) || len(result.Controls) != 1 || result.Controls[0].Ref <= lastRef {
					t.Fatal(text)
				}
				lastRef = result.Controls[0].Ref
				t.Log(text)
			}
			call("prototype_reload", nil, false)
			verify(call("prototype_open", nil, true), "0/empty/empty/1280/navigate", 1, 1, 1280)
			call("prototype_reload", map[string]any{"url": "https://prototype.invalid/index.html"}, false)
			verify(call("prototype_click", map[string]any{"ref": lastRef}, true), "1/local/session/1280/navigate", 1, 1, 1280)
			stale := lastRef
			verify(call("prototype_reload", nil, true), "0/local/session/1280/reload", 1, 2, 1280)
			call("prototype_click", map[string]any{"ref": stale}, false)
			verify(call("prototype_viewport", map[string]any{"width": 1600}, true), "0/local/session/1600/reload", 1, 2, 1600)
			verify(call("prototype_click", map[string]any{"ref": lastRef}, true), "1/local/session/1600/reload", 1, 2, 1600)
			verify(call("prototype_reload", nil, true), "0/local/session/1600/reload", 1, 3, 1600)
			if err := os.WriteFile(file, []byte(html+"<!--edit-->"), 0600); err != nil {
				t.Fatal(err)
			}
			if got := call("prototype_reload", nil, false); !strings.Contains(got, "prototype_open") {
				t.Fatal(got)
			}
			call("prototype_snapshot", nil, false)
			verify(call("prototype_open", nil, true), "0/empty/empty/1280/navigate", 2, 1, 1280)
			verify(call("prototype_reload", nil, true), "0/empty/empty/1280/reload", 2, 2, 1280)
		})
	})
	t.Run("reload_redirect", func(t *testing.T) {
		run(t, `<body>ok<script>if (sessionStorage.opened) location.reload();sessionStorage.opened="yes"</script>`, func(_ string, call invoke) {
			call("prototype_open", nil, true)
			call("prototype_reload", nil, false)
			call("prototype_snapshot", nil, false)
			call("prototype_open", nil, true)
		})
	})
	t.Run("during_reload", func(t *testing.T) {
		run(t, `<body>discard<script>if (sessionStorage.opened) {const end=performance.now()+1200;while(performance.now()<end){}}sessionStorage.opened="yes"</script>`, func(file string, call invoke) {
			call("prototype_open", nil, true)
			done := make(chan error, 1)
			go func() { time.Sleep(350 * time.Millisecond); done <- os.WriteFile(file, []byte(fixture), 0600) }()
			text := call("prototype_reload", nil, false)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text, "操作期间") || strings.Contains(text, "discard") {
				t.Fatal(text)
			}
			call("prototype_snapshot", nil, false)
			call("prototype_open", nil, true)
			call("prototype_reload", nil, true)
		})
	})
	t.Run("reopen", func(t *testing.T) {
		run(t, fixture, func(file string, call invoke) {
			call("prototype_open", nil, true)
			call("prototype_fill", map[string]any{"ref": 1, "value": "old"}, true)
			old := call("prototype_click", map[string]any{"ref": 4}, true)
			if !strings.Contains(old, "saved:old") {
				t.Fatal(old)
			}
			page := fixture
			for i, mode := range []string{"overwrite", "rename", "same"} {
				if mode != "same" {
					page = strings.Replace(fixture, "<output>new", "<output>"+mode, 1)
					next := file
					if mode == "rename" {
						next += ".tmp"
					}
					if err := os.WriteFile(next, []byte(page), 0600); err != nil {
						t.Fatal(err)
					}
					if next != file {
						if err := os.Rename(next, file); err != nil {
							t.Fatal(err)
						}
					}
				}
				got := call("prototype_open", nil, true)
				digest := fmt.Sprintf("%x", sha256.Sum256([]byte(page)))
				if !strings.Contains(got, digest) || !strings.Contains(got, fmt.Sprintf(`"generation":%d`, i+2)) {
					t.Fatal(got)
				}
				call("prototype_click", map[string]any{"ref": 6}, false)
				if got = call("prototype_viewport", map[string]any{"width": 1600}, true); !strings.Contains(got, "resized:empty") {
					t.Fatal("storage was reused", got)
				}
				var snapshot struct{ Controls []struct{ Ref int } }
				if err := json.Unmarshal([]byte(got), &snapshot); err != nil || len(snapshot.Controls) != 2 {
					t.Fatal(got)
				}
				call("prototype_fill", map[string]any{"ref": snapshot.Controls[0].Ref, "value": mode}, true)
				if got = call("prototype_key", map[string]any{"key": "Enter"}, true); !strings.Contains(got, "saved:"+mode) {
					t.Fatal(got)
				}
				call("prototype_viewport", map[string]any{"width": 1280}, true)
				t.Logf("same connection, %s generation=%d sha256=%s, isolated storage and submit verified", mode, i+2, digest)
			}
		})
	})
	t.Run("unavailable_and_recovery", func(t *testing.T) {
		run(t, fixture, func(file string, call invoke) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			call("prototype_open", nil, true)
			must(os.WriteFile(file, []byte(fixture+"<!-- edited -->"), 0600))
			stale := call("prototype_click", map[string]any{"ref": 2}, false)
			if !strings.Contains(stale, "操作前") || !strings.Contains(stale, "prototype_open") {
				t.Fatal(stale)
			}
			call("prototype_snapshot", nil, false)
			must(os.Rename(file, file+".saved"))
			call("prototype_open", nil, false)
			must(os.Symlink(file+".saved", file))
			call("prototype_open", nil, false)
			must(os.Remove(file))
			must(os.Rename(file+".saved", file))
			call("prototype_open", map[string]any{"url": "https://example.invalid"}, false)
			call("prototype_snapshot", nil, false)
			call("prototype_open", nil, true)
			call("prototype_snapshot", nil, true)
		})
	})
	t.Run("during_click", func(t *testing.T) {
		// Keep the renderer inside the real DOM action while the editor saves.
		// Assert that the post-action check, not the pre-check, rejects the result.
		slow := `<button onclick="const end=performance.now()+1200;while(performance.now()<end){};localStorage.item='old';this.textContent='discard'">click</button>`
		run(t, slow, func(file string, call invoke) {
			call("prototype_open", nil, true)
			done := make(chan error, 1)
			go func() {
				time.Sleep(350 * time.Millisecond)
				done <- os.WriteFile(file, []byte(fixture), 0600)
			}()
			text := call("prototype_click", map[string]any{"ref": 1}, false)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text, "操作期间") || !strings.Contains(text, "prototype_open") || strings.Contains(text, "discard") {
				t.Fatal(text)
			}
			call("prototype_snapshot", nil, false)
			call("prototype_open", nil, true)
			got := call("prototype_viewport", map[string]any{"width": 1600}, true)
			if !strings.Contains(got, "resized:empty") {
				t.Fatal("stale state or automatic replay", got)
			}
			var state struct{ Controls []struct{ Ref int } }
			if err := json.Unmarshal([]byte(got), &state); err != nil || len(state.Controls) != 2 {
				t.Fatal(got)
			}
			call("prototype_fill", map[string]any{"ref": state.Controls[0].Ref, "value": "fresh"}, true)
			if got = call("prototype_key", map[string]any{"key": "Enter"}, true); !strings.Contains(got, "saved:fresh") {
				t.Fatal(got)
			}
			t.Log("interrupted action discarded, re-open and manual re-test successful on the same connection")
		})
	})
	for name, script := range map[string]string{
		"self_reload":       "location.reload()",
		"same_url":          "location.href=location.href",
		"navigation_reload": "navigation.reload()",
		"file":              "location.href='file:///etc/passwd'",
		"post":              "let f=document.createElement('form');f.action='https://example.invalid/';f.method='post';document.body.append(f);f.submit()",
		"loopback":          "fetch('http://127.0.0.1:8931/mcp')",
		"dialog":            "alert(1)",
		"fetch":             "fetch('https://example.invalid/api')", "frame": "document.body.append(document.createElement('iframe'))", "popup": "open('about:blank')", "navigation": "location.href='https://example.invalid/'", "socket": "new WebSocket('wss://example.invalid/socket')", "hash": "location.hash='other'"} {
		t.Run(name, func(t *testing.T) {
			run(t, `<button>try</button><script>document.querySelector('button').onclick=()=>{`+script+`}</script>`, func(_ string, call invoke) {
				call("prototype_open", nil, true)
				call("prototype_click", map[string]any{"ref": 1}, false)
				call("prototype_snapshot", nil, false)
			})
		})
	}
}
