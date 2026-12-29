package runtime

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestCodexLoopBrowserGrants(t *testing.T) {
	if (domain.Runner{RunnerVersion: "0.13.8"}).SupportsLoopPreflight() || !(domain.Runner{RunnerVersion: domain.RunnerVersionLoopPreflight}).SupportsLoopPreflight() {
		t.Fatal("wrong runner capability threshold")
	}
	b := domain.MCPServerDefinition{ID: BrowserMCPServerID, Transport: "http", URL: "http://127.0.0.1:8931/mcp"}
	opts := InvocationOptions{CodexMCPPolicy: &domain.CodexMCPPolicy{ProjectID: "fixture", BrowserVerification: true}}
	build := func() (compiledConfig, error) {
		return materializeInvocation(t.TempDir(), "loop", domain.ExecutorDefinition{Kind: "codex"}, domain.AgentDefinition{ID: "reader"}, domain.AgentAssetBundle{}, opts)
	}
	if _, err := build(); err == nil {
		t.Fatal("missing browser accepted")
	}
	opts.BrowserMCP = &b
	c, err := build()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"browser_navigate", "browser_snapshot", "browser_take_screenshot", "browser_wait_for"} {
		if !slices.Contains(c.Args, "mcp_servers."+b.ID+".tools."+tool+".approval_mode=\"approve\"") {
			t.Errorf("missing grant %s", tool)
		}
	}
	if !c.checkCodexTools || strings.Count(strings.Join(c.Args, " "), "approval_mode") != 4 || !slices.Contains(c.Args, "mcp_servers."+b.ID+".required=true") {
		t.Fatal("unexpected approval breadth or optional browser")
	}
	opts.CodexMCPPolicy.BrowserVerification = false
	if c, err = build(); err != nil || strings.Contains(strings.Join(c.Args, " "), BrowserMCPServerID) {
		t.Fatalf("disabled browser: %v", err)
	}
}

func TestCodexExecutableChecksDoNotGateVersionLabels(t *testing.T) {
	for _, version := range []string{"", "0.100.1", "0.177.3", "0.177.4-beta", "1.0.0", "custom nightly build"} {
		t.Run(version, func(t *testing.T) {
			binary := filepath.Join(t.TempDir(), "codex")
			script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' '%s'\n", version)
			if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			if err := CheckHostCodexTools(t.Context(), CommandSpec{Provider: "codex", Argv: []string{binary}, checkCodexTools: true}); err != nil {
				t.Fatalf("working CLI rejected by label: %v", err)
			}
		})
	}
	if err := CheckHostCodexTools(t.Context(), CommandSpec{Argv: []string{filepath.Join(t.TempDir(), "missing-codex")}, checkCodexTools: true}); err == nil || !strings.Contains(err.Error(), "无法执行") {
		t.Fatal("missing executable accepted")
	}
}

func TestCodexRuntimePreservesRealApprovalFailures(t *testing.T) {
	workspace := t.TempDir()
	binary := filepath.Join(workspace, "codex")
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo vendor-build; exit 0; fi\necho 'Codex approval protocol unsupported' >&2\nexit 3\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	sandbox := &localSandbox{workspace: workspace}
	out, err := sandbox.Exec(t.Context(), CommandSpec{Provider: "codex", Argv: []string{binary, "exec"}, checkCodexTools: true}, nil)
	if err == nil || !strings.Contains(out, "approval protocol unsupported") {
		t.Fatalf("real approval failure hidden: %s %v", out, err)
	}
}

func loopDocsFixture(project string) (domain.AgentDefinition, domain.AgentAssetBundle, InvocationOptions) {
	agent := domain.AgentDefinition{ID: "reader", ProjectID: project, MCPServers: []string{"docs"}}
	server := domain.MCPServerDefinition{ID: "docs", Scope: "project", ProjectID: project, Transport: "stdio", Command: "/bin/sh", Args: []string{"-c", `read -r expected && test "$DOC_ALIAS" = "$expected" && test -z "${DOC_SOURCE+x}" && test -z "${UNRELATED+x}"`, "fixture"}, Environment: map[string]string{"DOC_ALIAS": "${secret:DOC_SOURCE}"}, CodexReadOnlyTools: []string{"get_document"}}
	opts := InvocationOptions{CodexMCPPolicy: &domain.CodexMCPPolicy{ProjectID: project, Tools: map[string][]string{"docs": {"get_document"}}}}
	return agent, domain.AgentAssetBundle{MCPServers: []domain.MCPServerDefinition{server}}, opts
}

func TestCodexLoopRejectsUnboundStdio(t *testing.T) {
	t.Setenv("DOC_SOURCE", "host-decoy")
	for _, trial := range []string{"missing", "different project", "different role", "write", "missing frozen grant", "no asset grant", "embedded", "reserved"} {
		agent, assets, opts := loopDocsFixture("fixture")
		ctx := WithProjectCredentialEnv(t.Context(), map[string]string{"DOC_SOURCE": "synthetic-value"})
		switch trial {
		case "missing":
			ctx = t.Context()
		case "different project":
			assets.MCPServers[0].ProjectID = "other"
		case "different role":
			agent.MCPServers = nil
		case "write":
			opts.CodexMCPPolicy.Tools["docs"] = []string{"submit_payment"}
			assets.MCPServers[0].CodexReadOnlyTools = []string{"submit_payment"}
		case "missing frozen grant":
			opts.CodexMCPPolicy.Tools = nil
		case "no asset grant":
			assets.MCPServers[0].CodexReadOnlyTools = nil
		case "embedded":
			assets.MCPServers[0].Environment["DOC_ALIAS"] = "value=${secret:DOC_SOURCE}"
		case "reserved":
			assets.MCPServers[0].Environment["PATH"] = "${secret:DOC_SOURCE}"
		}
		_, err := PrepareLoopMCPAssets(ctx, assets, agent, &opts)
		if err == nil || strings.Contains(err.Error(), "host-decoy") || strings.Contains(err.Error(), "synthetic-value") {
			t.Fatalf("unsafe result for %s", trial)
		}
	}
}

func TestCodexLoopStdioIsolation(t *testing.T) {
	for i := range 8 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			value := fmt.Sprintf("fixture-%d- $ quoted!", i)
			env := map[string]string{"DOC_SOURCE": value, "UNRELATED": "other-decoy"}
			agent, assets, opts := loopDocsFixture(fmt.Sprint(i))
			clean, err := PrepareLoopMCPAssets(WithProjectCredentialEnv(t.Context(), env), assets, agent, &opts)
			if err != nil {
				t.Fatal(err)
			}
			if len(assets.MCPServers[0].Environment) != 1 || len(clean.MCPServers[0].Environment) != 0 {
				t.Fatal("asset mutated or reference retained")
			}
			c, err := materializeInvocation(dir, "loop", domain.ExecutorDefinition{Kind: "codex"}, agent, clean, opts)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(c.Args, `mcp_servers.docs.env_vars=["DOC_SOURCE"]`) || strings.Contains(strings.Join(c.Args, " "), value) || strings.Contains(strings.Join(c.Args, " "), "other-decoy") {
				t.Fatal("unexpected stdio arguments")
			}
			if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || !d.Type().IsRegular() {
					return err
				}
				raw, err := os.ReadFile(path)
				if strings.Contains(string(raw), value) || strings.Contains(string(raw), "other-decoy") {
					t.Fatal("secret persisted")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			launch := scopedStdioLaunchers(clean.MCPServers, opts.stdioBindings, opts.projectEnvNames)[0]
			cmd := exec.Command(launch.Command, launch.Args...)
			cmd.Stdin = strings.NewReader(value + "\n")
			cmd.Env = []string{"DOC_SOURCE=" + value}
			if err := cmd.Run(); err != nil {
				t.Fatal("alias or source filtering failed", err)
			}
			if strings.Contains(projectCredentialRedactor(env)("error "+value), value) {
				t.Fatal("log leak")
			}
		})
	}
}

func TestLoopScriptStdioScoped(t *testing.T) {
	t.Setenv("DOC_SOURCE", "host-decoy")
	a, assets, o := loopDocsFixture("fixture")
	m := assets.MCPServers[0]
	other := m
	other.ID = "other"
	other.ProjectID = "elsewhere"
	empty := domain.MCPServerDefinition{ID: "none", ProjectID: "fixture", Command: "/bin/false"}
	env := map[string]string{"DOC_SOURCE": "synthetic-run", "UNRELATED": "unrelated-value"}
	ctx := WithLoopProjectCredentials(t.Context(), "fixture", env)
	cfg, marker := scriptMCPConfig(ctx, []domain.MCPServerDefinition{m, other, empty})
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"synthetic-run", "host-decoy", "unrelated-value"} {
		if strings.Contains(string(raw)+marker, value) {
			t.Fatal("value persisted in helper config")
		}
	}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }
	selected, err := scriptStdioEnvironment(cfg.Servers[0], marker, lookup)
	if err != nil || !slices.Equal(selected, []string{"DOC_ALIAS=synthetic-run"}) {
		t.Fatalf("wrong bindings: %v", err)
	}
	if _, err := scriptStdioEnvironment(cfg.Servers[1], marker, lookup); err == nil {
		t.Fatal("cross-project binding accepted")
	}
	if values, err := scriptStdioEnvironment(cfg.Servers[2], marker, lookup); err != nil || len(values) != 0 {
		t.Fatalf("unexpected inherited variables: %v", err)
	}
	unbound := WithLoopProjectCredentials(ctx, "fixture", nil)
	_, denied := scriptMCPConfig(unbound, []domain.MCPServerDefinition{m})
	if _, err := scriptStdioEnvironment(cfg.Servers[0], denied, os.LookupEnv); err == nil {
		t.Fatal("fell back to host")
	}
	if _, err := PrepareLoopMCPAssets(WithLoopProjectCredentials(ctx, "elsewhere", env), assets, a, &o); err == nil {
		t.Fatal("wrong run scope")
	}
	clean, err := PrepareLoopMCPAssets(ctx, assets, a, &o)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := NewExecutorRunner().PrepareRemote(t.TempDir(), RemoteInvocation{InvocationID: "demo", Executor: domain.ExecutorDefinition{Kind: "codex", Binary: "codex"}, Agent: a, Assets: clean, Options: o, Prompt: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if !prepared.Command.checkCodexTools || slices.Contains(prepared.Command.CredentialBindings, BindMCP) || !slices.Contains(prepared.Command.Argv, `mcp_servers.docs.env_vars=["DOC_SOURCE"]`) {
		t.Fatal("runner policy dropped or script helper exposed")
	}
}

func TestCodexLoopSingleSource(t *testing.T) {
	for _, tc := range []struct {
		name   string
		grants []string
		filter string
		want   string
	}{
		{"neither", nil, "", ""},
		{"node only", nil, `{"docs":["get_document"]}`, ""},
		{"project only", []string{"get_document", "get_document"}, "", "get_document"},
		{"keep legacy subset", []string{"get_document", "get_issue"}, `{"docs":["get_issue"]}`, "get_issue"},
		{"explicit empty", []string{"get_document"}, `{}`, ""},
		{"explicit null", []string{"get_document"}, `null`, ""},
		{"empty list", []string{"get_document"}, `{"docs":[]}`, ""},
		{"conflict", []string{"get_document"}, `{"docs":["get_issue"]}`, ""},
		{"wrong server", []string{"get_document"}, `{"other":["get_document"]}`, ""},
		{"mixed write", []string{"get_document", "submit_payment"}, "", ""},
		{"unreviewed name", []string{"read_unreviewed"}, "", ""},
		{"wildcard", []string{"*"}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, assets, o := loopDocsFixture("fixture")
			assets.MCPServers[0].CodexReadOnlyTools = tc.grants
			nodeJSON := "{}"
			if tc.filter != "" {
				nodeJSON = `{"codexReadOnlyTools":` + tc.filter + "}"
			}
			var wf domain.WorkflowDefinition
			if err := json.Unmarshal([]byte(`{"projectId":"fixture","nodes":[`+nodeJSON+`]}`), &wf); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(wf)
			if err != nil {
				t.Fatal(err)
			}
			var restored domain.WorkflowDefinition
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			restored.Nodes[0].AgentID = a.ID
			p, err := ResolveCodexLoopPolicy("fixture", restored, restored.Nodes[0], a, assets.MCPServers)
			if tc.want == "" {
				if err == nil || p != nil {
					t.Fatalf("unexpected grant %#v", p)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if p.BrowserVerification || len(p.Tools) != 1 || !slices.Equal(p.Tools["docs"], []string{tc.want}) {
				t.Fatalf("policy %#v", p)
			}
			o.CodexMCPPolicy = p
			clean, err := PrepareLoopMCPAssets(WithLoopProjectCredentials(t.Context(), "fixture", map[string]string{"DOC_SOURCE": "fixture-secret"}), assets, a, &o)
			if err != nil {
				t.Fatal(err)
			}
			c, err := materializeInvocation(t.TempDir(), "loop", domain.ExecutorDefinition{Kind: "codex"}, a, clean, o)
			if err != nil {
				t.Fatal(err)
			}
			if !c.checkCodexTools || !slices.Contains(c.Args, "mcp_servers.docs.tools."+tc.want+`.approval_mode="approve"`) || strings.Count(strings.Join(c.Args, " "), "approval_mode") != 1 || !slices.Contains(c.Args, `mcp_servers.docs.enabled_tools=["`+tc.want+`"]`) {
				t.Fatal("unexpected local approval policy")
			}
		})
	}
}

func TestCodexLoopBoundProject(t *testing.T) {
	for _, name := range []string{"generic", "cross project", "different role", "personal", "no role binding", "different node"} {
		a, assets, _ := loopDocsFixture("fixture")
		wf := domain.WorkflowDefinition{ProjectID: "fixture"}
		node := domain.WorkflowNode{AgentID: a.ID}
		switch name {
		case "generic":
			wf.Generic = true
		case "cross project":
			wf.ProjectID = "other"
		case "different role":
			a.ProjectID = "other"
		case "personal":
			assets.MCPServers[0].Scope = "personal"
		case "different node":
			node.AgentID = "other"
		case "no role binding":
			a.MCPServers = nil
		}
		if p, err := ResolveCodexLoopPolicy("fixture", wf, node, a, assets.MCPServers); err == nil || p != nil {
			t.Errorf("accepted %s", name)
		}
	}
	p, err := ResolveCodexLoopPolicy("fixture", domain.WorkflowDefinition{ProjectID: "fixture", BrowserVerification: true}, domain.WorkflowNode{}, domain.AgentDefinition{}, nil)
	if err != nil || !p.BrowserVerification || len(p.Tools) != 0 {
		t.Fatal("browser grant not independent")
	}
}
