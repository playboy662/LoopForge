package runner

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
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
	"strconv"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"agentflow/internal/runtime"
)

//go:embed delivery_browser.cjs
var deliveryBrowser string

type deliveryPlan struct {
	Cases []struct {
		ID      string          `json:"id"`
		Read    string          `json:"read,omitempty"`
		Actions json.RawMessage `json:"actions"`
		Restart *struct {
			Read     string                `json:"Read,omitempty"`
			Expected string                `json:"Expected,omitempty"`
			After    json.RawMessage       `json:"After,omitempty"`
			Query    *domain.DeliveryQuery `json:"query,omitempty"`
		} `json:"restart,omitempty"`
	} `json:"cases"`
}

type application struct {
	Build, Serve []string
	Artifacts    string
	Port         int
}

type testedService struct {
	mu                              sync.Mutex
	scope                           domain.DeliveryVerification
	id, dir, image, browser, digest string
	artifactSHA                     string
	port                            int
	unbind                          func()
}

var imageDigest = regexp.MustCompile("^sha256:[a-f0-9]{64}$")
var containerDigest = regexp.MustCompile("^[a-f0-9]{64}$")

type limitedOutput struct {
	buf bytes.Buffer
	max int
}

func (w *limitedOutput) Write(data []byte) (int, error) {
	if len(data) > w.max-w.buf.Len() {
		return 0, errors.New("verification output exceeds limit")
	}
	return w.buf.Write(data)
}

func verificationCommand(ctx context.Context, src io.Reader, limit int, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = src
	out := &limitedOutput{max: limit}
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("isolated verification %s: %w", args[0], err)
	}
	return out.buf.Bytes(), nil
}

func (s *testedService) remove() error {
	if s.id == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := verificationCommand(ctx, nil, 512, "rm", "-f", s.id); err != nil {
		// A failed process may already be disappearing under Docker --rm.
		// Only a confirmed absence of this exact container counts as cleanup.
		for i := 0; ; i++ {
			ids, lookup := verificationCommand(ctx, nil, 512, "ps", "-aq", "--filter", "id="+s.id)
			if lookup != nil {
				return err
			}
			if len(ids) == 0 {
				break
			}
			if i == 5 {
				return err
			}
			select {
			case <-ctx.Done():
				return err
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	s.id = ""
	return nil
}

func (d *Daemon) closeTestedServices(owner string) {
	d.tested.Range(func(key, value any) bool {
		s := value.(*testedService)
		if owner == "" || s.scope.Workspace == owner {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.unbind != nil {
				s.unbind()
				s.unbind = nil
			}
			if s.remove() == nil {
				os.RemoveAll(s.dir)
				d.tested.CompareAndDelete(key, s)
			}
		}
		return true
	})
}

func isolatedArgs(network string) []string {
	return []string{"run", "--init", "--pull=never", "--network", network, "--read-only", "--tmpfs", "/tmp:rw,noexec,nosuid,size=256m", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "256", "--memory", "1g", "--cpus", "2", "-e", "HOME=/tmp"}
}

func (s *testedService) start(ctx context.Context, argv []string, task string) error {
	if err := s.checkArtifacts(ctx, task); err != nil {
		return err
	}
	cid := filepath.Join(s.dir, "serve.cid")
	defer os.Remove(cid)
	args := append(isolatedArgs("none"), "--rm", "-d", "--cidfile", cid, "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "--mount", "type=bind,src="+filepath.Join(s.dir, "app")+",dst=/app,readonly", "--mount", "type=bind,src="+filepath.Join(s.dir, "data")+",dst=/data")
	if s.artifactSHA != "" {
		args = append(args, "--mount", "type=bind,src="+filepath.Join(s.dir, "out")+",dst=/out,readonly")
	}
	args = append(args, "-w", "/app", "--entrypoint", "timeout", s.image, "3600")
	id, err := verificationCommand(ctx, nil, 256, append(args, argv...)...)
	if err != nil {
		return errors.Join(err, removeDeliveryCID(cid))
	}
	s.id = strings.TrimSpace(string(id))
	if !containerDigest.MatchString(s.id) {
		s.id = ""
		return errors.Join(errors.New("invalid service identity"), removeDeliveryCID(cid))
	}
	return s.health(ctx)
}

func (s *testedService) health(ctx context.Context) error {
	// A refused connection can return immediately. Bound elapsed time instead
	// of exhausting a fixed number of probes before a cold JVM has started.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		_, err := verificationCommand(ctx, nil, 512, "exec", s.id, "node", "-e", "fetch('http://127.0.0.1:'+process.argv[1]+'/',{redirect:'error',signal:AbortSignal.timeout(1500)}).then(r=>process.exit(r.ok?0:1)).catch(()=>process.exit(1))", strconv.Itoa(s.port))
		if ctx.Err() != nil {
			return fmt.Errorf("验收应用未就绪: %w", ctx.Err())
		}
		if err == nil {
			return nil
		}
		running, err := verificationCommand(ctx, nil, 512, "inspect", "--format", "{{.State.Running}}", s.id)
		if ctx.Err() != nil {
			return fmt.Errorf("验收应用未就绪: %w", ctx.Err())
		}
		if err != nil || strings.TrimSpace(string(running)) != "true" {
			return errors.New("验收应用已退出或无法确认运行状态")
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("验收应用未就绪: %w", ctx.Err())
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Hold a real write transaction only across the first click, inside the
// isolated application container. Neither the lock path nor SQL is a plan input.
const deliveryWriteLock = `
import sqlite3, sys
from pathlib import Path
files = []
for path in Path('/data').iterdir():
    if not path.is_symlink() and path.is_file():
        with path.open('rb') as f:
            if f.read(16) == b'SQLite format 3\x00':
                files.append(path)
db, = files
con = sqlite3.connect(db.as_uri()+'?mode=rw', uri=True, timeout=0)
try:
    con.execute('BEGIN IMMEDIATE')
    print('locked', flush=True)
    if sys.stdin.readline() != 'release\n':
        sys.exit(1)
finally:
    con.rollback()
    con.close()
`

func (s *testedService) recoveryBrowser(ctx context.Context, spec []byte, args []string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	browser := exec.CommandContext(ctx, "docker", append(args, "sqlite")...)
	input, err := browser.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := browser.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = browser.Start(); err != nil {
		return nil, err
	}
	defer func() {
		cancel()
		if browser.ProcessState == nil {
			browser.Wait()
		}
	}()
	lines := bufio.NewReader(io.LimitReader(output, (500<<10)+1))
	defer input.Close()
	if _, err = input.Write(append(spec, '\n')); err != nil {
		return nil, err
	}
	if line, err := lines.ReadString('\n'); err != nil || line != "lock\n" {
		return nil, errors.New("未能核对失败前的空结果")
	}

	holder := exec.CommandContext(ctx, "docker", "exec", "-i", s.id, "timeout", "60", "python3", "-IB", "-c", deliveryWriteLock)
	release, err := holder.StdinPipe()
	if err != nil {
		return nil, err
	}
	ready, err := holder.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = holder.Start(); err != nil {
		return nil, err
	}
	defer func() {
		release.Close()
		if holder.ProcessState == nil {
			holder.Wait()
		}
	}()
	if line, err := bufio.NewReader(io.LimitReader(ready, 8)).ReadString('\n'); err != nil || line != "locked\n" {
		return nil, errors.New("无法锁定唯一的专用 SQLite 测试库")
	}
	if _, err = io.WriteString(input, "ok\n"); err != nil {
		return nil, err
	}
	if line, err := lines.ReadString('\n'); err != nil || line != "release\n" {
		return nil, errors.New("未观察到预期的写入失败")
	}
	if _, err = io.WriteString(release, "release\n"); err != nil {
		return nil, err
	}
	if err = holder.Wait(); err != nil {
		return nil, errors.New("未确认测试库解锁")
	}
	if _, err = io.WriteString(input, "ok\n"); err != nil {
		return nil, err
	}
	input.Close()
	out, err := io.ReadAll(lines)
	if err != nil || len(out)+len("lock\nrelease\n") > 500<<10 {
		return nil, errors.New("恢复证据读取失败或超限")
	}
	return out, browser.Wait()
}

func (s *testedService) browserCase(ctx context.Context, actions json.RawMessage, criterion domain.DeliveryCriterion, read, expected string, restarted bool) (domain.DeliveryCaseEvidence, string, error) {
	return s.verifyBrowser(ctx, actions, criterion, read, expected, restarted, nil)
}

func (s *testedService) verifyBrowser(ctx context.Context, actions json.RawMessage, criterion domain.DeliveryCriterion, read, expected string, restarted bool, query *domain.DeliveryQuery) (domain.DeliveryCaseEvidence, string, error) {
	var evidence domain.DeliveryCaseEvidence
	var response struct {
		domain.DeliveryCaseEvidence
		Fingerprint string
	}
	var steps []json.RawMessage
	if json.Unmarshal(actions, &steps) != nil || len(steps) == 0 || len(steps) > 100 {
		return evidence, "", errors.New("用例操作数无效")
	}
	var confirmations []string
	if s := criterion.Series; s != nil && !restarted {
		for _, x := range s.Checks {
			confirmations = append(confirmations, x.Confirmation(s.Key))
		}
	}
	spec, err := json.Marshal(map[string]any{"port": s.port, "actions": actions, "read": read, "expected": expected, "query": query, "restarted": restarted, "criterion": criterion, "confirmations": confirmations})
	if err != nil {
		return evidence, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	args := append(isolatedArgs("container:"+s.id), "--rm", "-i", "--user", "1001:1001", "--entrypoint", "timeout", s.browser, "110", "node", "-e", deliveryBrowser)
	var out []byte
	if criterion.RequiresRecovery() {
		out, err = s.recoveryBrowser(ctx, spec, args)
	} else {
		out, err = verificationCommand(ctx, bytes.NewReader(spec), 500<<10, args...)
	}
	if err != nil {
		return evidence, "", err
	}
	if err = json.Unmarshal(out, &response); err != nil {
		return evidence, "", err
	}
	evidence = response.DeliveryCaseEvidence
	if criterion.Series != nil {
		if evidence.Trace == nil || len(evidence.Trace.Phases) != 1 {
			return evidence, "", errors.New("缺少逐项回读证据")
		}
		phase := &evidence.Trace.Phases[0]
		phase.Instance = fmt.Sprintf("%x", sha256.Sum256([]byte(s.id)))
		response.Fingerprint = phase.Fingerprint()
	}
	if criterion.RequiresRecovery() {
		if evidence.Recovery == nil {
			return evidence, "", errors.New("缺少失败恢复证据")
		}
		evidence.Recovery.Locked = true
	}
	evidence.Actions = actions
	return evidence, response.Fingerprint, nil
}

// Export only ordinary, tracked files from the verified commit. Never mount
// the checkout, the agent's HOME, Git credentials or Docker socket.
func exportVerifiedTree(ctx context.Context, dir, commit, target, forbidden string) (application, error) {
	var app application
	if len(commit) != 40 || strings.Trim(commit, "0123456789abcdef") != "" {
		return app, errors.New("invalid commit")
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real != dir {
		return app, errors.New("unexpected checkout path")
	}
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Dir = dir
		cmd.Env = gitwork.Env("")
		buf := &limitedOutput{max: 64 << 20}
		cmd.Stdout = buf
		if err := cmd.Run(); err != nil {
			return nil, err
		}
		return buf.buf.Bytes(), nil
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != commit {
		return app, errors.New("受测提交已变化")
	}
	raw, err := git("archive", "--format=tar", commit)
	if err != nil {
		return app, err
	}
	if forbidden != "" && bytes.Contains(raw, []byte(forbidden)) {
		return app, errors.New("受测内容含凭据，拒绝启动")
	}
	archive := tar.NewReader(bytes.NewReader(raw))
	for {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return app, err
		}
		if h.Typeflag == tar.TypeDir || h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if h.Typeflag != tar.TypeReg || !filepath.IsLocal(h.Name) || filepath.Clean(h.Name) != h.Name || h.Size > 16<<20 {
			return app, errors.New("unsupported application tree")
		}
		file := filepath.Join(target, h.Name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			return app, err
		}
		content, err := io.ReadAll(archive)
		if err != nil {
			return app, err
		}
		if err := os.WriteFile(file, content, 0400|os.FileMode(h.Mode&0100)); err != nil {
			return app, err
		}
		if h.Name == "loopforge.json" {
			if err = json.Unmarshal(content, &app); err != nil {
				return app, err
			}
		}
	}
	if app.Port < 1024 || app.Port > 65535 || len(app.Build) == 0 || strings.HasPrefix(app.Build[0], "-") || len(app.Serve) == 0 || strings.HasPrefix(app.Serve[0], "-") {
		return app, errors.New("缺少有效的 loopforge.json 构建和服务配置")
	}
	return app, nil
}

// Check decoded strings as well as raw JSON before starting a browser.
func deliveryContainsKey(data []byte, key string) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	for {
		v, err := decoder.Token()
		if err != nil {
			return err != io.EOF
		}
		if text, ok := v.(string); ok && strings.Contains(text, key) {
			return true
		}
	}
}

// Reject a mismatched project or credential source before repository access
// or model invocation. Repeat the check before starting the test containers.
func (d *Daemon) checkDeliveryTask(task domain.RunnerTask) error {
	inv := task.Invocation
	v := *inv.DeliveryVerification
	machine := d.runnerID()
	if inv.LoopProjectID != v.Project || !runtime.BrowserEnabled() || machine == "" || task.RunnerID != machine || v.Runner != machine || task.Attempt != 1 || task.MaxAttempts != 1 || task.ID == "" || inv.RunID != task.RunID || inv.NodeID != task.NodeID || !v.Matches(v) || os.Getenv("LOOPFORGE_DELIVERY_PROJECT") != v.Project || task.Sandbox == nil || task.Sandbox.Profile.Driver != "docker" || task.Sandbox.Profile.Privileged || !inv.ArtifactTransfer || os.Getuid() == 0 {
		return errors.New("本项目未授权本机受限验收或执行环境不匹配")
	}
	if (task.NodeID == "environment" || task.NodeID == "mr") && task.Provider == "terminal" {
		if inv.CodexAPIKey != "" || inv.CodexBaseURL != "" {
			return errors.New("验收终端不接收模型凭据")
		}
		return nil
	}
	if task.NodeID != "test" || task.Provider != "codex" || !inv.ValidDeliveryCodexAuth() || inv.CodexMCPPolicy == nil || inv.CodexMCPPolicy.ProjectID != v.Project || !inv.CodexMCPPolicy.BrowserVerification || inv.DisableBrowser || v.Run != task.RunID || v.Receipt != "" || len(v.Cases) > 30 || len(inv.Repositories) != 1 || inv.Repositories[0].RepositoryID != v.Repository {
		return errors.New("非授权测试节点")
	}
	return nil
}

func (d *Daemon) verifyDelivery(ctx context.Context, task domain.RunnerTask, out *domain.RunnerTaskOutputs) error {
	if err := d.checkDeliveryTask(task); err != nil {
		return err
	}
	if out == nil {
		return errors.New("缺少验收输出")
	}
	inv := task.Invocation
	v := *inv.DeliveryVerification
	if (task.NodeID == "environment" || task.NodeID == "mr") && task.Provider == "terminal" {
		item, ok := d.tested.Load(v.TestTask)
		if !ok {
			return errors.New("未找到本轮受测环境")
		}
		s := item.(*testedService)
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.scope.Matches(v) || s.digest == "" || s.digest != v.Receipt || s.id == "" {
			return errors.New("验收环境与实测版本不一致")
		}
		if err := s.checkArtifacts(ctx, v.TestTask); err != nil {
			return err
		}
		if err := s.health(ctx); err != nil {
			return err
		}
		if s.unbind != nil {
			s.unbind()
		}
		s.unbind = runtime.BindTestedPreview(task.RunID, s.id, s.port)
		out.VerifiedDeliverySHA = s.digest
		return nil
	}
	root := d.taskWorkspace(task)
	repoDir := inv.Repositories[0].Dir
	if repoDir != "" && !filepath.IsLocal(repoDir) {
		return errors.New("invalid repository")
	}
	fs, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer fs.Close()
	const report = "delivery/results.json"
	info, err := fs.Lstat("delivery")
	if err != nil || !info.IsDir() {
		return errors.New("交付目录无效")
	}
	info, err = fs.Lstat(report)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 128<<10 || out.FileErrors[report] != "" {
		return errors.New("测试操作清单无效或过期")
	}
	data, err := fs.ReadFile(report)
	if err != nil {
		return err
	}
	// Only the isolated planner receives the selected personal credential.
	// Never relay it in a browser action or preserve it as test evidence.
	key := strings.TrimSpace(inv.CodexAPIKey)
	if key != "" && deliveryContainsKey(data, key) {
		return errors.New("操作清单含凭据，拒绝实测")
	}
	var plan deliveryPlan
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&plan) != nil || decoder.Decode(new(any)) != io.EOF || len(plan.Cases) != len(v.Cases) {
		return errors.New("操作清单必须对应每项已审用例，不得自行填报结果")
	}
	s := &testedService{scope: v, image: os.Getenv("LOOPFORGE_DELIVERY_IMAGE"), browser: os.Getenv("AGENTFLOW_BROWSER_IMAGE")}
	if !imageDigest.MatchString(s.image) || !imageDigest.MatchString(s.browser) {
		return errors.New("必须固定受测应用和浏览器镜像摘要")
	}
	s.dir, err = os.MkdirTemp("", "loopforge-verify-")
	if err != nil {
		return err
	}
	retained := false
	defer func() {
		if !retained && s.remove() == nil {
			os.RemoveAll(s.dir)
		}
	}()
	for _, dir := range []string{"data", "app"} {
		if err = os.Mkdir(filepath.Join(s.dir, dir), 0700); err != nil {
			return err
		}
	}
	app, err := exportVerifiedTree(ctx, filepath.Join(root, repoDir), v.Commit, filepath.Join(s.dir, "app"), key)
	if err != nil {
		return err
	}
	r, err := s.runCases(ctx, app, task.ID, plan)
	if err != nil {
		return err
	}
	result, err := json.Marshal(r)
	if key != "" && bytes.Contains(result, []byte(key)) {
		return errors.New("实测结果含凭据，拒绝归档")
	}
	if err != nil || len(result) > domain.MaxInlineRunnerArtifactBytes {
		return errors.New("实测报告超出归档限制")
	}
	s.digest = fmt.Sprintf("%x", sha256.Sum256(result))
	tmp := "delivery/.evidence-" + s.digest
	file, err := fs.OpenFile(tmp, os.O_WRONLY|os.O_EXCL|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer fs.Remove(tmp)
	_, err = file.Write(result)
	closed := file.Close()
	if err != nil || closed != nil {
		return errors.New("实测证据写入失败")
	}
	if err := fs.Rename(tmp, report); err != nil {
		return err
	}
	out.VerifiedDeliverySHA = s.digest
	if _, exists := d.tested.LoadOrStore(task.ID, s); exists {
		return errors.New("验收任务已执行")
	}
	retained = true
	time.AfterFunc(time.Hour, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.unbind != nil {
			s.unbind()
		}
		if s.remove() == nil {
			os.RemoveAll(s.dir)
			d.tested.CompareAndDelete(task.ID, s)
		}
	})
	return nil
}

func (s *testedService) runCases(ctx context.Context, app application, task string, plan deliveryPlan) (domain.DeliveryEvidence, error) {
	v := s.scope
	s.port = app.Port
	r := domain.DeliveryEvidence{Verification: v, Task: task, Port: s.port, Versions: map[string]string{v.Repository: v.Commit}, Total: len(v.Cases), Defects: []string{}}
	if !v.ValidCriteria() || len(plan.Cases) != len(v.Cases) {
		return r, errors.New("用例数量或条件错误")
	}
	seen := map[string]bool{}
	for i, c := range plan.Cases {
		if c.ID != v.Cases[i] {
			return r, errors.New("用例顺序或编号与审批不一致")
		}
		condition := v.Criteria[c.ID]
		if (condition.Mode == "restart") != (c.Restart != nil) || (condition.Mode == "unchanged" || condition.RequiresRecovery()) != (c.Read != "") {
			return r, errors.New("重启或回读条件与已审用例不符")
		}
		if condition.Series != nil {
			if _, ok := condition.SeriesPlan(c.Actions, c.Restart.Query); !ok || c.Restart.Read != "" || c.Restart.Expected != "" || len(c.Restart.After) != 0 {
				return r, errors.New("逐项操作或查询与已审条件不符")
			}
		} else if c.Restart != nil && (condition.Expected != c.Restart.Expected || c.Restart.Query != nil) {
			return r, errors.New("单项重启条件不符")
		}
		var actions []any
		if json.Unmarshal(c.Actions, &actions) != nil {
			return r, errors.New("用例动作无效")
		}
		canonical, _ := json.Marshal(actions)
		if seen[string(canonical)] {
			return r, errors.New("重复的用例动作")
		}
		seen[string(canonical)] = true
	}
	log, err := s.build(ctx, app, task)
	if err != nil {
		return r, fmt.Errorf("独立构建失败: %w", err)
	}
	fields := []any{app.Build, log, v.Commit, s.image, s.browser}
	if s.artifactSHA != "" {
		fields = append(fields, s.artifactSHA)
	}
	build, _ := json.Marshal(fields)
	r.Build = fmt.Sprintf("%x", sha256.Sum256(build))
	r.BuildCommand = app.Build
	r.AppImage = s.image
	r.BrowserImage = s.browser
	r.BuildOutputSHA = fmt.Sprintf("%x", sha256.Sum256(log))
	if err = s.start(ctx, app.Serve, task); err != nil {
		return r, err
	}
	for _, c := range plan.Cases {
		criterion := v.Criteria[c.ID]
		read, expected := c.Read, criterion.Expected
		var query *domain.DeliveryQuery
		afterActions := c.Actions
		if criterion.Series != nil {
			query = c.Restart.Query
		} else if c.Restart != nil {
			afterActions = c.Restart.After
			read, expected = c.Restart.Read, c.Restart.Expected
			if read == "" || expected == "" {
				return r, errors.New("缺少重启回读")
			}
		}
		evidence, before, err := s.verifyBrowser(ctx, c.Actions, criterion, read, expected, false, query)
		if err != nil {
			return r, fmt.Errorf("用例 %s 未通过浏览器实测: %w", c.ID, err)
		}
		if c.Restart != nil {
			if err = s.remove(); err != nil {
				return r, err
			}
			if err = s.start(ctx, app.Serve, task); err != nil {
				return r, err
			}
			after, digest, err := s.verifyBrowser(ctx, afterActions, criterion, read, expected, true, query)
			if err != nil || before == "" || digest != before {
				return r, errors.New("重启后真实回读与重启前不一致")
			}
			r.Before, r.After, r.BeforeScreenshot, r.RestartCase = before, digest, evidence.Screenshot, c.ID
			if criterion.Series != nil {
				evidence.Trace.Phases = append(evidence.Trace.Phases, after.Trace.Phases[0])
				planActions, _ := json.Marshal(c)
				for i := range evidence.Trace.Phases {
					phase := &evidence.Trace.Phases[i]
					phase.Binding = phase.Bind(v, task, c.ID, planActions, evidence.Trace.Operations, [][]byte{evidence.Screenshot, after.Screenshot}[i])
				}
			}
			evidence.Screenshot = after.Screenshot
			evidence.Requests = append(evidence.Requests, after.Requests...)
			evidence.Assertions = append(evidence.Assertions, after.Assertions...)
		}
		evidence.Actions, _ = json.Marshal(c)
		evidence.ID = c.ID
		r.Cases = append(r.Cases, evidence)
		r.Executed++
	}
	if err = s.checkArtifacts(ctx, task); err != nil {
		return r, err
	}
	return r, r.Validate(v)
}
