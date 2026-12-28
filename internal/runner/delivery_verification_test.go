package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

func TestDeliveryLoginIsolation(t *testing.T) {
	sb := &cvRRunnerSandbox{workspace: t.TempDir()}
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if _, _, err := runtime.PrepareRunnerSandboxLogin(sb, "codex", "run", "test"); err == nil {
		t.Fatal("missing native login")
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"fixture":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	env, cleanup, err := runtime.PrepareRunnerSandboxLogin(sb, "codex", "run", "test")
	if err != nil {
		t.Fatal(err)
	}
	if env["CODEX_HOME"] == home || cleanup == nil {
		t.Fatal("expected isolated login")
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(env["CODEX_HOME"], "auth.json")); !os.IsNotExist(err) {
		t.Fatal("login retained")
	}
}

// This is a disposable echo fixture. It never opens a user checkout or model.
func TestDeliveryIsolatedBrowser(t *testing.T) {
	if os.Getenv("LOOPFORGE_TEST_BROWSER") != "1" {
		t.Skip("isolated Docker fixture not requested")
	}
	for _, mode := range []string{domain.RuntimeAuthLocal, domain.RuntimeAuthPersonal} {
		t.Run(mode, func(t *testing.T) { testDeliveryBrowser(t, mode) })
	}
}

func testDeliveryBrowser(t *testing.T, mode string) {
	ctx := context.Background()
	root, pathErr := filepath.EvalSymlinks(t.TempDir())
	if pathErr != nil {
		t.Fatal(pathErr)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		cmd.Dir = root
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v %s", err, b)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-q")
	must(os.WriteFile(filepath.Join(root, "loopforge.json"), []byte(`{"build":["node","--check","echo.cjs"],"serve":["node","echo.cjs"],"port":13982}`), 0600))
	must(os.WriteFile(filepath.Join(root, "echo.cjs"), []byte(`
 if(process.env.CODEX_API_KEY||process.env.OPENAI_API_KEY||process.env.CODEX_HOME)process.exit(7)
 const fs=require('fs'),f='/data/value'
 require('http').createServer((req,res)=>{
 const read=()=>fs.existsSync(f)?fs.readFileSync(f,'utf8'):''
 if(req.method==='POST'){req.on('data',data=>fs.writeFileSync(f,data));req.on('end',()=>res.end('ok'));return}
 if(req.url==='/data'){res.end(JSON.stringify([read()]));return}
 res.setHeader('Content-Type','text/html')
 res.end('<input><button id="send">echo</button><button id="open" onclick="document.querySelector(\x27dialog\x27).showModal()">open</button><dialog><form method="dialog"><button id="cancel">cancel</button></form></dialog><p>'+read()+'</p><script>document.querySelector("button").onclick=async()=>{const v=document.querySelector("input").value;await fetch("/data",{method:"POST",body:v});document.querySelector("p").innerText=v}</script>')
 }).listen(13982,'127.0.0.1')`), 0600))
	git("add", "loopforge.json", "echo.cjs")
	git("commit", "-qm", "建立独立回声服务测试夹具，核对浏览器断言和重启回读")
	sha := git("rev-parse", "HEAD")
	must(os.Mkdir(filepath.Join(root, "delivery"), 0700))
	file := filepath.Join(root, "delivery", "results.json")
	const plan = `{"cases":[{"id":"echo","actions":[{"op":"fill","selector":"input","value":"nonce"},{"op":"click","selector":"#send"},{"op":"text","selector":"p","value":"nonce"},{"op":"response","method":"POST","path":"/data","status":200}],"restart":{"read":"/data","expected":"nonce","after":[{"op":"text","selector":"p","value":"nonce"}]}},{"id":"keep","read":"/data","actions":[{"op":"text","selector":"p","value":"nonce"},{"op":"click","selector":"#open"},{"op":"click","selector":"#cancel"},{"op":"text","selector":"p","value":"nonce"}]}]}`
	v := domain.DeliveryVerification{Project: "fixture", Issue: "fixture", Run: "sample", Workspace: "parent", Runner: "machine", Repository: "echo", Commit: sha, Inputs: strings.Repeat("a", 64), Cases: []string{"echo", "keep"}, Attempt: 1, Criteria: map[string]domain.DeliveryCriterion{
		"echo": {Mode: "restart", Inputs: []string{"nonce"}, Control: "echo", Expected: "nonce", Response: "POST /data 200"},
		"keep": {Mode: "unchanged", Inputs: []string{}, Control: "cancel", Expected: "nonce"},
	}}
	d := &Daemon{}
	d.state.RunnerID = v.Runner
	t.Setenv("LOOPFORGE_DELIVERY_PROJECT", v.Project)
	t.Setenv("AGENTFLOW_BROWSER", "always")
	defer d.closeTestedServices("")
	task := domain.RunnerTask{ID: "sample-task", Provider: "codex", RunnerID: v.Runner, RunID: v.Run, NodeID: "test", Attempt: 1, MaxAttempts: 1, Workspace: root, Sandbox: &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{Driver: "docker"}}, Invocation: &domain.RunnerInvocation{RunID: v.Run, NodeID: "test", ArtifactTransfer: true, LoopProjectID: v.Project, CredentialSource: "local", CodexMCPPolicy: &domain.CodexMCPPolicy{ProjectID: v.Project, BrowserVerification: true}, DeliveryVerification: &v, Repositories: []domain.RunnerRepository{{RepositoryID: v.Repository}}}}
	const canary = "fixture-private-canary"
	t.Setenv("CODEX_API_KEY", canary)
	t.Setenv("OPENAI_API_KEY", canary)
	out := &domain.RunnerTaskOutputs{}
	inv := task.Invocation
	inv.CredentialSource = mode
	if mode == domain.RuntimeAuthPersonal {
		if d.checkDeliveryTask(task) == nil {
			t.Fatal("missing key")
		}
		inv.CodexAPIKey = canary
		must(os.WriteFile(file, []byte(strings.ReplaceAll(plan, "nonce", `fixture-private-\u0063anary`)), 0600))
		if err := d.verifyDelivery(ctx, task, out); err == nil || !strings.Contains(err.Error(), "含凭据") {
			t.Fatal("leaking plan not rejected")
		}
	} else {
		inv.CodexAPIKey = canary
		if d.checkDeliveryTask(task) == nil {
			t.Fatal("local received key")
		}
		inv.CodexAPIKey = ""
	}
	inv.LoopProjectID = "other"
	if d.checkDeliveryTask(task) == nil {
		t.Fatal("cross project")
	}
	inv.LoopProjectID = v.Project
	must(d.checkDeliveryTask(task))
	_, env, err := bindInvocationCredentials(inv, []runtime.CredentialBinding{runtime.BindCodex}, []string{"codex", "exec", "fixture"}, root, true)
	must(err)
	if env["CODEX_API_KEY"] != inv.CodexAPIKey {
		t.Fatal("wrong credential binding")
	}
	for _, bad := range []string{`{"total":1,"executed":1}`, `{"cases":[]}`, strings.Replace(plan, `"op":"click"`, `"op":"script"`, 1)} {
		must(os.WriteFile(file, []byte(bad), 0600))
		if d.verifyDelivery(ctx, task, out) == nil || out.VerifiedDeliverySHA != "" {
			t.Fatal("accepted false report")
		}
	}
	must(os.WriteFile(file, []byte(plan), 0600))
	task.Sandbox.Profile.Privileged = true
	if d.verifyDelivery(ctx, task, out) == nil {
		t.Fatal("privileged")
	}
	task.Sandbox.Profile.Privileged = false
	must(d.verifyDelivery(ctx, task, out))
	b, err := os.ReadFile(file)
	must(err)
	if strings.Contains(string(b), canary) {
		t.Fatal("credential in report")
	}
	if mode == domain.RuntimeAuthPersonal {
		item, _ := d.tested.Load(task.ID)
		service := item.(*testedService)
		config, err := verificationCommand(ctx, nil, 16384, "inspect", "--format", "{{json .Config.Env}}", service.id)
		must(err)
		if strings.Contains(string(config), canary) {
			t.Fatal("credential in app")
		}
	}
	var r domain.DeliveryEvidence
	must(json.Unmarshal(b, &r))
	must(r.Validate(v))
	if len(r.Cases) != 2 || r.Cases[1].ReadBefore != r.After || r.Cases[1].ReadAfter != r.After || len(r.Cases[1].Intermediate) == 0 {
		t.Fatal("missing cancel state")
	}
	t.Logf("cancel before=%s after=%s intermediate=%d", r.Cases[1].ReadBefore, r.Cases[1].ReadAfter, len(r.Cases[1].Intermediate))
	if mode == domain.RuntimeAuthPersonal {
		item, _ := d.tested.Load(task.ID)
		service := item.(*testedService)
		static := domain.DeliveryCriterion{Mode: "change", Control: "open", Expected: "echo", Inputs: []string{}}
		for _, sel := range []string{"body", "#open"} {
			acts := json.RawMessage(fmt.Sprintf(`[{"op":"click","selector":%q},{"op":"text","selector":"#send","value":"echo"}]`, sel))
			if _, _, err := service.browserCase(ctx, acts, static, "", static.Expected, false); err == nil {
				t.Fatal("passive or static result counted")
			}
		}
		var duplicate deliveryPlan
		must(json.Unmarshal([]byte(plan), &duplicate))
		duplicate.Cases[1].Actions = duplicate.Cases[0].Actions
		if _, err := service.runCases(ctx, application{Port: r.Port}, task.ID, duplicate); err == nil || !strings.Contains(err.Error(), "重复") {
			t.Fatal("duplicate actions accepted")
		}
		t.Log("rejected body click, static assertion and duplicate plan")
	}
	if out.VerifiedDeliverySHA != runtime.WorkspaceContentSHA(string(b)) {
		t.Fatal("bad digest")
	}
	t.Logf("commit %s restarted %s requests %v screenshots %d/%d", sha, r.After, r.Cases[0].Requests, len(r.BeforeScreenshot), len(r.Cases[0].Screenshot))
	if p := os.Getenv("LOOPFORGE_TEST_EVIDENCE"); p != "" && mode == domain.RuntimeAuthPersonal {
		must(os.WriteFile(filepath.Join(p, "echo-before.jpg"), r.BeforeScreenshot, 0600))
		must(os.WriteFile(filepath.Join(p, "echo-after.jpg"), r.Cases[0].Screenshot, 0600))
		must(os.WriteFile(filepath.Join(p, "echo.json"), b, 0600))
		must(os.WriteFile(filepath.Join(p, "cancel-open.jpg"), r.Cases[1].Intermediate, 0600))
		must(os.WriteFile(filepath.Join(p, "cancel-after.jpg"), r.Cases[1].Screenshot, 0600))
		must(os.WriteFile(filepath.Join(p, "plan.json"), []byte(plan), 0600))
	}
	inv.CodexAPIKey = ""
	inv.CredentialSource = ""
	v.TestTask = task.ID
	task.ID = "environment-task"
	task.RunID = "accept"
	task.NodeID = "environment"
	task.Invocation.RunID = task.RunID
	task.Invocation.NodeID = task.NodeID
	task.Provider = "terminal"
	if d.verifyDelivery(ctx, task, out) == nil {
		t.Fatal("missing digest accepted")
	}
	v.Receipt = out.VerifiedDeliverySHA
	must(d.verifyDelivery(ctx, task, out))
	req := &domain.BrowserHTTPRequest{Port: r.Port, Path: "/data"}
	resp, stream, err := runtime.OpenDevServerHTTP(ctx, task.RunID, req)
	must(err)
	if stream == nil {
		t.Fatal(resp.Reason)
	}
	resp = runtime.ReadDevServerResponse(resp, stream)
	stream.Close()
	if resp.HTTP == nil || string(resp.HTTP.Body) != `["nonce"]` {
		t.Fatal(fmt.Sprint(resp))
	}
	req.Port++
	if _, _, err := runtime.OpenDevServerHTTP(ctx, task.RunID, req); err == nil {
		t.Fatal("wrong port")
	}
	d.closeTestedServices(v.Workspace)
	if d.verifyDelivery(ctx, task, out) == nil {
		t.Fatal("missing environment accepted")
	}
}
