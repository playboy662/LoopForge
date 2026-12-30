package runtime

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"agentflow/internal/domain"
	"golang.org/x/sys/unix"
)

const prototypeServer = "loopforge-prototype"

var prototypeTools = []string{"prototype_open", "prototype_reload", "prototype_snapshot", "prototype_click", "prototype_fill", "prototype_key", "prototype_viewport", "prototype_screenshot"}

//go:embed prototype_browser.cjs
var prototypeBrowser string

// A capability is granted by the frozen workflow, bound to this exact task.
// Neither prompts, repository metadata nor caller-supplied MCP names grant access.
func prototypeAllowed(ctx context.Context, invocationID string, ex domain.ExecutorDefinition, agent domain.AgentDefinition, opts InvocationOptions) bool {
	b := opts.Prototype
	if b == nil || opts.DisableBrowser || b.ProjectID == "" || b.ProjectID != ctx.Value(loopProjectKey{}) ||
		b.RunID != opts.RunID || b.NodeID != opts.NodeID || b.InvocationID != invocationID || b.AgentID != agent.ID ||
		(agent.ProjectID != "" && agent.ProjectID != b.ProjectID) || domain.ValidatePrototypePath(b.Path) != nil {
		return false
	}
	for _, id := range []string{b.ProjectID, b.AgentID} {
		if domain.ValidateResourceID(id) != nil {
			return false
		}
	}
	// These identify exact frozen tasks, not filesystem names. Child run and
	// invocation IDs include parent/step suffixes and may exceed catalog IDs.
	for _, id := range []string{b.RunID, b.NodeID, b.InvocationID} {
		if !prototypeTaskID(id) {
			return false
		}
	}
	if p := opts.CodexMCPPolicy; p != nil && (!p.BrowserVerification || p.ProjectID != b.ProjectID) {
		return false
	}
	switch ex.Kind {
	case "codex", "claude-code", "codebuddy":
		return true
	default:
		return IsAgentCLI(ex.Kind)
	}
}

func prototypeTaskID(id string) bool {
	if id == "" || len(id) > 4096 || !utf8.ValidString(id) || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '/' || r == '\\' {
			return false
		}
	}
	return true
}

func prototypeAgentID(agentID, invocationID string) string {
	digest := sha256.Sum256([]byte(agentID + "\x00" + invocationID))
	return fmt.Sprintf("prototype-%x", digest[:16])
}

var prototypeDigest = regexp.MustCompile("^sha256:[a-f0-9]{64}$")
var prototypeDenied = errors.New("无法安全隔离本次原型验证，请检查本机绑定、工作区和固定的浏览器镜像")

// Pin the workspace before the CLI starts. Descend one component at a time
// without following links, including intermediate directories. Never mount the
// workspace in the browser or accept a file name or HTML from an MCP argument.
func prototypeFile(path string, pinnedRoot os.FileInfo, relative string) (*os.File, error) {
	if pinnedRoot != nil && domain.ValidatePrototypePath(relative) != nil {
		return nil, prototypeDenied
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, prototypeDenied
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	rootIndex := len(parts) - 1
	if pinnedRoot != nil {
		parts = append(parts, strings.Split(relative, "/")...)
	}
	for i, name := range parts {
		flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
		if pinnedRoot == nil || i < len(parts)-1 {
			flags |= unix.O_DIRECTORY
		}
		next, err := unix.Openat(fd, name, flags, 0)
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
		if i == rootIndex && pinnedRoot != nil {
			f := os.NewFile(uintptr(fd), path)
			cur, err := f.Stat()
			if err != nil || !os.SameFile(cur, pinnedRoot) {
				f.Close()
				return nil, prototypeDenied
			}
			fd, err = unix.Openat(fd, ".", unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
			f.Close()
			if err != nil {
				return nil, err
			}
		}
	}
	return os.NewFile(uintptr(fd), path), nil
}

type prototypeSource struct {
	relative string
	root     *os.File
	pinned   os.FileInfo
	digest   string
}

// The optional receiver is given the observed size, but must not expose bytes
// until the caller commits the verified digest. Reads and writes stay bounded
// even if the editor produces a very large (or sparse) HTML file.
const prototypeChunkSize = 32 << 10

type prototypeReader struct {
	ctx context.Context
	io.Reader
}

func (r prototypeReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(b)
}

func (s *prototypeSource) read(ctx context.Context, begin func(int64) (io.Writer, error)) error {
	root, err := s.root.Stat()
	if err != nil {
		return prototypeDenied
	}
	f, err := prototypeFile(s.root.Name(), root, s.relative)
	if err != nil {
		return prototypeDenied
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 ||
		info.Sys().(*syscall.Stat_t).Nlink != 1 || s.pinned != nil &&
		(!os.SameFile(s.pinned, info) || !info.ModTime().Equal(s.pinned.ModTime()) || info.Size() != s.pinned.Size()) {
		return prototypeDenied
	}
	// Read only the size observed at open, even if the editor keeps appending.
	// The post-read stat rejects size changes; hash-only checks do not retain HTML.
	hash := sha256.New()
	if err := ctx.Err(); err != nil {
		return err
	}
	var dst io.Writer = hash
	if begin != nil {
		w, err := begin(info.Size())
		if err != nil {
			return err
		}
		dst = io.MultiWriter(hash, w)
	}
	n, err := io.CopyBuffer(dst, prototypeReader{ctx, io.LimitReader(f, info.Size())}, make([]byte, prototypeChunkSize))
	if err != nil {
		return err
	}
	if n != info.Size() {
		return prototypeDenied
	}
	after, err := f.Stat()
	if err != nil || !info.ModTime().Equal(after.ModTime()) || info.Size() != after.Size() || after.Sys().(*syscall.Stat_t).Nlink != 1 {
		return prototypeDenied
	}
	digest := fmt.Sprintf("%x", hash.Sum(nil))
	if s.digest != "" && digest != s.digest {
		return prototypeDenied
	}
	s.digest, s.pinned = digest, info
	return nil
}

// These frames run over the actual browser container's stdin, not a host
// bind mount. Only the final RPC commits the page; an abort drops any partial
// transfer. No HTML, partial file or whole-document JSON is staged on the host.
type prototypeTransfer struct {
	enc   *json.Encoder
	err   error
	frame struct {
		Chunk []byte `json:"pageChunk"`
	}
}

func (t *prototypeTransfer) begin(n int64) (io.Writer, error) {
	t.err = t.enc.Encode(struct {
		Size int64 `json:"pageBytes"`
	}{n})
	return t, t.err
}

func (t *prototypeTransfer) Write(chunk []byte) (int, error) {
	t.frame.Chunk = chunk
	t.err = t.enc.Encode(&t.frame)
	t.frame.Chunk = nil
	if t.err != nil {
		return 0, t.err
	}
	return len(chunk), nil
}

// The only connection across the network namespaces is this invocation's
// bounded JSON-RPC pipe. The abstract socket is private to the Docker sandbox;
// nothing listens on a TCP port. EOF on the Docker pipe ends the relay.
const prototypePipe = `import os,select,socket,sys
s=socket.socket(socket.AF_UNIX)
name='\0'+sys.argv[1][1:] if sys.argv[1].startswith('@') else sys.argv[1]
if sys.argv[2]=='listen':
 token=sys.stdin.buffer.readline(128).strip()
 s.bind(name)
 if not name.startswith(chr(0)): os.chmod(name,0o600)
 s.listen(1)
 sys.stdout.write('ready\n');sys.stdout.flush()
 if s not in select.select([0,s],[],[],300)[0]: sys.exit()
 s,_=s.accept()
 s.settimeout(5)
 if not token or s.recv(len(token),socket.MSG_WAITALL)!=token: sys.exit(1)
 s.settimeout(None)
else:
 import time
 for i in range(100):
  try:
   s.connect(name)
   break
  except (ConnectionRefusedError,FileNotFoundError): time.sleep(.05)
 else: sys.exit(1)
 s.sendall((os.environ['LOOPFORGE_PROTOTYPE_TOKEN'] if sys.argv[2]=='client' else sys.argv[2]).encode())
while True:
 ready=select.select([0,s],[],[],1800)[0]
 if not ready: break
 for f in ready:
  data=os.read(0,65536) if f==0 else s.recv(65536)
  if not data: sys.exit()
  if f==0: s.sendall(data)
  else:
   while data: data=data[os.write(1,data):]
`

// AttachPrototypeBrowser is shared by the platform and authenticated Runner.
// The browser never mounts the workspace; only the selected HTML crosses stdin.
func AttachPrototypeBrowser(ctx context.Context, sb Sandbox, invocationID string, ex domain.ExecutorDefinition, agent domain.AgentDefinition, opts *InvocationOptions) (func(), error) {
	if opts.Prototype == nil {
		return nil, nil
	}
	image := os.Getenv("AGENTFLOW_BROWSER_IMAGE")
	if !prototypeAllowed(ctx, invocationID, ex, agent, *opts) || !BrowserEnabled() || !prototypeDigest.MatchString(image) ||
		opts.BrowserMCP == nil || opts.BrowserMCP.ID != BrowserMCPServerID {
		return nil, prototypeDenied
	}
	workspace := sb.Workspace()
	root, err := prototypeFile(workspace, nil, "")
	if err != nil {
		return nil, prototypeDenied
	}
	source := &prototypeSource{root: root, relative: opts.Prototype.Path}
	name := "loopforge-prototype-" + strings.ToLower(rand.Text())
	token := rand.Text()
	ctx, cancel := context.WithCancel(ctx)
	socket := "@" + name
	args := []string{"-IBS", "-c", prototypePipe, socket}
	var relay *exec.Cmd
	switch box := unwrapSandbox(sb).(type) {
	case *dockerSandbox:
		if box.profile.Privileged {
			cancel()
			root.Close()
			return nil, prototypeDenied
		}
		relay = exec.CommandContext(ctx, "docker", append([]string{"exec", "-i", box.name, "python3"}, append(args, "listen")...)...)
	case *processSandbox:
		// A relative Unix socket fits macOS sun_path limits and is visible to both
		// processes inside the same native sandbox. No TCP listener is created.
		socket = ".agentflow/" + name
		args[len(args)-1] = socket
		if _, err = EnsureControlDirectory(workspace); err == nil {
			relay, err = box.command(ctx, CommandSpec{Argv: append([]string{"python3"}, append(args, "listen")...)}, os.Environ())
		}
	default:
		err = prototypeDenied
	}
	if err != nil || relay == nil {
		cancel()
		root.Close()
		return nil, prototypeDenied
	}
	browser := prototypeBrowserCommand(ctx, name, image)
	cleanupPrototype := func() {
		cancel()
		root.Close()
		if !strings.HasPrefix(socket, "@") {
			_ = os.Remove(filepath.Join(workspace, socket))
		}
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = exec.CommandContext(cleanup, "docker", "rm", "-fv", name).Run()
	}
	if err := startPrototype(ctx, relay, browser, source, token); err != nil {
		cleanupPrototype()
		return nil, prototypeDenied
	}
	opts.prototype = &domain.MCPServerDefinition{ID: prototypeServer, Name: "Offline prototype", Transport: "stdio", Command: "python3", Args: append(args, "client")}
	opts.prototypeToken = token
	return cleanupPrototype, nil
}

func prototypeBrowserCommand(ctx context.Context, name, image string) *exec.Cmd {
	return exec.CommandContext(ctx, "docker", "run", "--name", name, "--init", "--rm", "-i", "--pull=never",
		"--network=none", "--read-only", "--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=256m", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--user=1001:1001", "--no-healthcheck", "--pids-limit=256",
		"--memory=1g", "--cpus=2", "--entrypoint=/usr/bin/env", image, "-i", "HOME=/tmp",
		"PATH=/usr/local/bin:/usr/bin:/bin", "node", "-e", prototypeBrowser)
}

// A stale or unreadable file invalidates just this view, never the transport.
// Reply with the original request ID so Codex can explicitly reopen and retest.
func prototypeRetry(w io.Writer, id json.RawMessage, message string) error {
	return json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"result": map[string]any{"isError": true, "content": []map[string]string{{
			"type": "text", "text": message + " 请确认原型已安全保存，再调用 prototype_open，重新获取控件并实测。旧结果仅供历史参考，本次无有效回执。",
		}}},
	})
}

// Send one frame at a time. Only the Runner adds page bytes and their digest.
// A replaced or edited original invalidates the result before it reaches Codex.
func startPrototype(ctx context.Context, relay, browser *exec.Cmd, source *prototypeSource, token string) error {
	input, err := relay.StdoutPipe()
	if err != nil {
		return err
	}
	reply, err := relay.StdinPipe()
	if err != nil {
		return err
	}
	request, err := browser.StdinPipe()
	if err != nil {
		return err
	}
	output, err := browser.StdoutPipe()
	if err != nil {
		return err
	}
	if err = relay.Start(); err != nil {
		return err
	}
	if err = browser.Start(); err != nil {
		reply.Close()
		go relay.Wait()
		return err
	}
	started := false
	defer func() {
		if !started {
			_ = input.Close()
			_ = reply.Close()
			_ = request.Close()
			_ = output.Close()
			go relay.Wait()
			go browser.Wait()
		}
	}()
	// Verify both transports and Chromium before starting the model. Missing
	// Python, an unusable pinned image, or sandbox restrictions fail closed.
	if _, err = fmt.Fprintln(reply, token); err != nil {
		return err
	}
	if err = json.NewEncoder(request).Encode(map[string]bool{"prepare": true}); err != nil {
		return err
	}
	relayReader, browserReader := bufio.NewReader(input), bufio.NewReader(output)
	ready := make(chan error, 2)
	go func() {
		line, err := relayReader.ReadString('\n')
		if err == nil && line != "ready\n" {
			err = prototypeDenied
		}
		ready <- err
	}()
	go func() {
		line, err := browserReader.ReadString('\n')
		if err == nil && strings.TrimSpace(line) != `{"ready":true}` {
			err = prototypeDenied
		}
		ready <- err
	}()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for range 2 {
		select {
		case err := <-ready:
			if err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return prototypeDenied
		}
	}
	started = true
	go func() {
		// Unblock a stalled pipe on cancellation even if the Docker daemon
		// is remote or the peer never consumes its next frame.
		stopIO := context.AfterFunc(ctx, func() {
			_ = input.Close()
			_ = request.Close()
			_ = output.Close()
			_ = reply.Close()
		})
		defer stopIO()
		defer relay.Wait()
		defer browser.Wait()
		defer reply.Close()
		defer request.Close()
		servePrototype(ctx, relayReader, reply, request, browserReader, source, "")
	}()
	return nil
}

// servePrototype couples the two stdio streams, regardless of where Docker
// runs. Client-supplied frames can never write the private transfer protocol.
func servePrototype(ctx context.Context, input io.Reader, reply, request io.Writer, output io.Reader, source *prototypeSource, token string) {
	if token != "" {
		if _, err := fmt.Fprintln(reply, token); err != nil {
			return
		}
	}
	scanner := bufio.NewScanner(input)
	results := bufio.NewScanner(output)
	results.Buffer(nil, 8<<20)
	enc := json.NewEncoder(request)
	transfer := &prototypeTransfer{enc: enc}
	for ctx.Err() == nil && scanner.Scan() {
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name            string          `json:"name"`
				Arguments       json.RawMessage `json:"arguments,omitempty"`
				ProtocolVersion string          `json:"protocolVersion,omitempty"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &call) != nil {
			return
		}
		if len(call.ID) == 0 {
			continue
		}
		action := call.Method == "tools/call"
		opening := action && call.Params.Name == "prototype_open"
		var begin func(int64) (io.Writer, error)
		if action {
			if opening {
				// Retain the trusted workspace descriptor. Only an explicit
				// open may bind the current file (including an atomic save).
				source.pinned, source.digest = nil, ""
				begin = transfer.begin
			} else if source.pinned == nil {
				if prototypeRetry(reply, call.ID, "当前没有有效原型页面。") != nil {
					return
				}
				continue
			}
			if err := source.read(ctx, begin); err != nil {
				source.pinned = nil
				// A broken pipe is not recoverable. For a stale source
				// discard any bytes in the renderer and keep the RPC alive.
				if ctx.Err() != nil || transfer.err != nil || opening && enc.Encode(map[string]bool{"pageAbort": true}) != nil {
					return
				}
				if prototypeRetry(reply, call.ID, "操作前原型已变化或无法安全读取，未执行该动作。") != nil {
					return
				}
				continue
			}
		}
		if ctx.Err() != nil || enc.Encode(map[string]any{"rpc": call, "digest": source.digest}) != nil || !results.Scan() {
			return
		}
		if action {
			if err := source.read(ctx, nil); err != nil {
				source.pinned = nil
				if prototypeRetry(reply, call.ID, "操作期间原型已变化或无法安全读取，结果已丢弃。") != nil {
					return
				}
				continue
			}
		}
		if opening {
			var response struct {
				Result struct {
					IsError bool
					Content []json.RawMessage
				}
			}
			if json.Unmarshal(results.Bytes(), &response) != nil || response.Result.IsError || len(response.Result.Content) == 0 {
				source.pinned = nil
			}
		}
		if _, err := fmt.Fprintln(reply, results.Text()); err != nil {
			return
		}
	}
}
