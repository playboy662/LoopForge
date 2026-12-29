package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"agentflow/internal/domain"
)

// A workflow may narrow an asset's read grants. Neither arbitrary command
// execution nor browser interactions that submit a form are unattended reads.
func codexReadTool(name string) bool {
	switch name {
	case "get_issue", "list_issues", "search_issues", "get_project", "list_projects", "get_status", "get_document", "read_document", "search_documents", "get_test_case", "list_test_cases", "get_ticket", "list_tickets", "read_resource", "list_resources", "get_page", "search", "lookup":
		return true
	}
	return false
}

// ResolveCodexLoopPolicy freezes the final grants before the local/Runner split.
// Existing 0.13.9 runners require an explicit per-server list on the wire.
// An omitted node filter inherits only grants made in this project's catalog.
func ResolveCodexLoopPolicy(project string, wf domain.WorkflowDefinition, node domain.WorkflowNode, agent domain.AgentDefinition, servers []domain.MCPServerDefinition) (*domain.CodexMCPPolicy, error) {
	p := &domain.CodexMCPPolicy{}
	if project != "" && project == wf.ProjectID && !wf.Generic {
		p.ProjectID = project
		p.BrowserVerification = wf.BrowserVerification
	}
	p.Tools = make(map[string][]string)
	for _, m := range servers {
		if IsPlatformMCP(m.ID) {
			continue
		}
		if node.AgentID == "" || node.AgentID != agent.ID {
			return nil, fmt.Errorf("流程节点与 MCP %s 的角色绑定不一致", m.ID)
		}
		requested := m.CodexReadOnlyTools
		if node.CodexReadOnlyTools != nil {
			requested = node.CodexReadOnlyTools[m.ID]
		}
		if err := checkCodexReadGrant(p.ProjectID, agent, m, requested); err != nil {
			return nil, err
		}
		p.Tools[m.ID] = slices.Compact(slices.Sorted(slices.Values(requested)))
	}
	for id := range node.CodexReadOnlyTools {
		if _, ok := p.Tools[id]; !ok {
			return nil, fmt.Errorf("流程引用了未绑定或内置的 MCP %s，请检查当前角色配置", id)
		}
	}
	return p, nil
}

// Recheck the frozen list against the exact asset on the executing machine.
// Tool names are a ceiling on what can be granted, never evidence of approval.
func checkCodexReadGrant(project string, agent domain.AgentDefinition, m domain.MCPServerDefinition, tools []string) error {
	if project == "" || m.Scope != "project" || m.ProjectID != project || agent.ProjectID != project || !slices.Contains(agent.MCPServers, m.ID) {
		return fmt.Errorf("MCP %s 未绑定当前项目、流程和角色，不能无人值守使用", m.ID)
	}
	if len(m.CodexReadOnlyTools) == 0 {
		return fmt.Errorf("MCP %s 尚无已审阅的只读工具，请在项目 MCP 定义中配置 codexReadOnlyTools", m.ID)
	}
	if len(tools) == 0 {
		return fmt.Errorf("当前流程节点未允许 MCP %s 的只读工具，请检查节点限制", m.ID)
	}
	for _, tool := range tools {
		if !codexReadTool(tool) || !slices.Contains(m.CodexReadOnlyTools, tool) {
			return fmt.Errorf("MCP %s 未授权该只读工具或操作需人工确认", m.ID)
		}
	}
	return nil
}

// PrepareLoopMCPAssets runs on the executing host, before provisioning or
// writing mcp.json. Bindings below contain names only. Never expand a project
// reference from the API/runner process environment.
func PrepareLoopMCPAssets(ctx context.Context, assets domain.AgentAssetBundle, agent domain.AgentDefinition, options *InvocationOptions) (domain.AgentAssetBundle, error) {
	p := options.CodexMCPPolicy
	project, scoped := ctx.Value(loopProjectKey{}).(string)
	if p == nil && !scoped {
		return assets, nil
	}
	if p != nil {
		if scoped && p.ProjectID != "" && p.ProjectID != project {
			return assets, fmt.Errorf("MCP 授权项目与当前运行不匹配")
		}
		project = p.ProjectID
	}
	env, _ := ctx.Value(projectCredentialEnvKey{}).(map[string]string)
	out := assets
	out.MCPServers = nil
	bindings := map[string]map[string]string{}
	seen := map[string]bool{}
	for _, m := range assets.MCPServers {
		bound := project != "" && m.ProjectID == project && agent.ProjectID == project && slices.Contains(agent.MCPServers, m.ID) && m.Scope != "personal"
		if p != nil {
			id := safeID(m.ID)
			if id == "" || seen[id] || id == BrowserMCPServerID || id == prototypeServer || id == safeID(gateMCPServerID) {
				return assets, fmt.Errorf("Codex MCP 标识重复或与内置工具冲突，请检查角色绑定")
			}
			seen[id] = true
			if IsPlatformMCP(m.ID) {
				if m.Transport != "http" {
					return assets, fmt.Errorf("内置 MCP 只能通过平台网关访问")
				}
			} else {
				if err := checkCodexReadGrant(project, agent, m, p.Tools[m.ID]); err != nil {
					return assets, err
				}
				if m.Transport == "http" && strings.TrimSpace(m.URL) == "" || m.Transport != "http" && strings.TrimSpace(m.Command) == "" {
					return assets, fmt.Errorf("MCP %s 没有可用的服务地址或启动命令", m.ID)
				}
			}
		}
		if m.Transport != "http" {
			var err error
			m.Environment, bindings[m.ID], err = stdioProjectBindings(m, project, env)
			if err != nil {
				return assets, err
			}
			if len(bindings[m.ID]) > 0 && !bound {
				return assets, fmt.Errorf("MCP %s 未绑定当前项目角色", m.ID)
			}
		}
		out.MCPServers = append(out.MCPServers, m)
	}
	if p != nil {
		for id := range p.Tools {
			if !slices.ContainsFunc(out.MCPServers, func(m domain.MCPServerDefinition) bool { return m.ID == id }) || IsPlatformMCP(id) {
				return assets, fmt.Errorf("流程引用了未绑定或内置的 MCP %s，请检查当前角色配置", id)
			}
		}
	} else {
		options.projectEnvNames = slices.Sorted(maps.Keys(env))
	}
	options.stdioBindings = bindings
	return out, nil
}

// Codex imports only named env_vars into each stdio process. Map aliases in
// that child, after managed launchers have been resolved. A single export
// expands all RHSs together, including swaps. Only validated names enter sh.
func scopedStdioLaunchers(servers []domain.MCPServerDefinition, bindings map[string]map[string]string, projectNames []string) []domain.MCPServerDefinition {
	out := slices.Clone(servers)
	for i, m := range out {
		names := bindings[m.ID]
		if m.Transport == "http" || len(names) == 0 && len(projectNames) == 0 {
			continue
		}
		script := "set -eu\n"
		if len(names) > 0 {
			script += "export"
		}
		for _, alias := range slices.Sorted(maps.Keys(names)) {
			script += " " + alias + "=\"${" + names[alias] + ":?missing MCP binding}\""
		}
		script += "\n"
		sources := slices.AppendSeq(slices.Clone(projectNames), maps.Values(names))
		slices.Sort(sources)
		for _, src := range slices.Compact(sources) {
			if _, keep := names[src]; !keep && domain.ValidateProjectCredentialVariable(src) == nil {
				script += "unset " + src + "\n"
			}
		}
		script += "exec \"$@\""
		out[i].Command = "/bin/sh"
		out[i].Args = append([]string{"-c", script, "loopforge-mcp", m.Command}, m.Args...)
	}
	return out
}

func appendCodexPolicy(compiled *compiledConfig, options InvocationOptions) error {
	p := options.CodexMCPPolicy
	if options.stdioBindings == nil && len(p.Tools) > 0 {
		return fmt.Errorf("Codex MCP 缺少本次运行的授权检查")
	}
	tools := maps.Clone(p.Tools)
	if p.BrowserVerification {
		if p.ProjectID == "" {
			return fmt.Errorf("请在当前项目流程中启用浏览器验证")
		}
		if tools == nil {
			tools = map[string][]string{}
		}
		tools[BrowserMCPServerID] = []string{"browser_navigate", "browser_snapshot", "browser_take_screenshot", "browser_wait_for"}
		if options.prototype != nil {
			tools[prototypeServer] = prototypeTools
		}
	}
	for _, id := range slices.Sorted(maps.Keys(tools)) {
		prefix := "mcp_servers." + safeID(id) + "."
		setting := func(key, val string) { compiled.Args = append(compiled.Args, "-c", prefix+key+"="+val) }
		allowed := slices.Clone(tools[id])
		slices.Sort(allowed)
		allowed = slices.Compact(allowed)
		list, _ := json.Marshal(allowed)
		setting("enabled_tools", string(list))
		setting("required", "true")
		for _, name := range allowed {
			setting("tools."+name+".approval_mode", `"approve"`)
		}
		if names := options.stdioBindings[id]; len(names) > 0 {
			vars, _ := json.Marshal(slices.Compact(slices.Sorted(maps.Values(names))))
			setting("env_vars", string(vars))
		}
		compiled.checkCodexTools = true
	}
	return nil
}

const CodexToolMinimum = "0.177.4"

// 0.177.4 is the oldest CLI validated here. Check the actual host/container
// binary after path resolution. Fail closed when its capabilities are unknown.
func checkCodexToolVersion(version string) error {
	if SupportsCodexToolVersion(version) {
		return nil
	}
	return fmt.Errorf("Codex CLI 版本未知或过低，无法确认工具级审批支持，请将执行机器升级至 %s 或更新版本", CodexToolMinimum)
}

func SupportsCodexToolVersion(version string) bool {
	parts := strings.Split(NormalizeCLIVersion(version), ".")
	if len(parts) == 3 && parts[0] == "0" {
		minor, e1 := strconv.Atoi(parts[1])
		patch, e2 := strconv.Atoi(parts[2])
		if e1 == nil && e2 == nil && (minor > 177 || minor == 177 && patch >= 4) {
			return true
		}
	}
	return false
}

func CheckHostCodexTools(ctx context.Context, command CommandSpec) error {
	return checkNativeCodexTools(ctx, nil, command)
}
func checkNativeCodexTools(ctx context.Context, sandbox *processSandbox, command CommandSpec) error {
	if !command.checkCodexTools {
		return nil
	}
	if len(command.Argv) == 0 {
		return fmt.Errorf("缺少 Codex CLI 启动命令")
	}
	probe := CommandSpec{Provider: "codex", Argv: []string{command.Argv[0]}, managedCLIInstall: command.managedCLIInstall}
	if path, ok := command.environment["PATH"]; ok {
		probe.environment = map[string]string{"PATH": path}
	}
	return checkCodexToolVersion(probeHostCLIVersion(ctx, sandbox, probe))
}
