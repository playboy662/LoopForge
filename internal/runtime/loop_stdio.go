package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"agentflow/internal/domain"
)

type loopProjectKey struct{}

// WithLoopProjectCredentials is set only after resolving the run's bindings.
// Even an empty snapshot shadows any previous invocation on this context.
func WithLoopProjectCredentials(ctx context.Context, project string, env map[string]string) context.Context {
	ctx = context.WithValue(ctx, loopProjectKey{}, project)
	return context.WithValue(ctx, projectCredentialEnvKey{}, maps.Clone(env))
}

// Split public settings and names before any provider, provisioner or helper
// gets a chance to resolve a placeholder from the host's environment.
func stdioProjectBindings(m domain.MCPServerDefinition, project string, env map[string]string) (map[string]string, map[string]string, error) {
	static := map[string]string{}
	names := map[string]string{}
	for alias, value := range m.Environment {
		if !strings.Contains(value, "${secret:") {
			static[alias] = value
			continue
		}
		match := secretPlaceholder.FindStringSubmatch(value)
		if len(match) != 2 || match[0] != value || domain.ValidateProjectCredentialVariable(alias) != nil || domain.ValidateProjectCredentialVariable(match[1]) != nil {
			return nil, nil, fmt.Errorf("MCP %s 的凭据映射无效，请为每个环境变量单独绑定一个项目凭据", m.ID)
		}
		if project == "" || m.ProjectID != project || m.Scope == "personal" || strings.TrimSpace(env[match[1]]) == "" {
			return nil, nil, fmt.Errorf("MCP %s 缺少本次运行授权的项目凭据 %s，请检查项目、流程绑定和责任人权限", m.ID, match[1])
		}
		names[alias] = match[1]
	}
	for _, src := range names {
		if _, shadow := static[src]; shadow {
			return nil, nil, fmt.Errorf("MCP %s 的静态环境与项目凭据冲突", m.ID)
		}
	}
	return static, names, nil
}

// A script may enumerate optional MCPs. Defer a missing grant until that
// server is selected. Only variable names travel in this per-command marker.
const scriptStdioGrantsEnv = "AGENTFLOW_MCP_STDIO_GRANTS"

func scriptMCPConfig(ctx context.Context, servers []domain.MCPServerDefinition) (mcpCallConfigFile, string) {
	project, scoped := ctx.Value(loopProjectKey{}).(string)
	if !scoped {
		return mcpCallConfigFile{Servers: mcpCallConfigServers(servers)}, ""
	}
	env, _ := ctx.Value(projectCredentialEnvKey{}).(map[string]string)
	grants := map[string]map[string]string{}
	clean := slices.Clone(servers)
	for i, m := range clean {
		if strings.EqualFold(strings.TrimSpace(m.Transport), "http") {
			continue
		}
		settings, names, err := stdioProjectBindings(m, project, env)
		clean[i].Environment = settings
		if err == nil {
			grants[m.ID] = names
		}
	}
	list := mcpCallConfigServers(clean)
	for i := range list {
		list[i].ScopedStdio = list[i].Transport == "stdio"
	}
	data, _ := json.Marshal(grants)
	return mcpCallConfigFile{Servers: list}, string(data)
}

func scriptStdioEnvironment(server mcpCallServer, raw string, lookup func(string) (string, bool)) ([]string, error) {
	var grants map[string]map[string]string
	missing := fmt.Errorf("MCP %s 缺少本次运行授权的项目凭据，请检查变量映射和流程绑定", server.ID)
	if json.Unmarshal([]byte(raw), &grants) != nil || grants[server.ID] == nil {
		return nil, missing
	}
	env := map[string]string{}
	for _, key := range []string{"HOME", "PATH", "TMPDIR", "SHELL"} {
		if value, ok := lookup(key); ok {
			env[key] = value
		}
	}
	maps.Copy(env, server.Environment)
	for alias, source := range grants[server.ID] {
		if domain.ValidateProjectCredentialVariable(alias) != nil || domain.ValidateProjectCredentialVariable(source) != nil {
			return nil, missing
		}
		value, ok := lookup(source)
		if !ok || strings.TrimSpace(value) == "" {
			return nil, missing
		}
		env[alias] = value
	}
	return appendEnvironment(nil, env), nil
}
