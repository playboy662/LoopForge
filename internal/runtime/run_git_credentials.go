package runtime

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

// prepareRunGitBinding lends LOOP commands an authenticated, command-lifetime
// credential relay. Tokens remain in memory, rather than environment variables
// or the files that a workspace snapshot carries to the next node.
func prepareRunGitBinding(ctx context.Context, sandbox Sandbox, command CommandSpec, credentials RunCredentials) (CommandSpec, func(), error) {
	noop := func() {}
	bind := false
	for _, binding := range command.CredentialBindings {
		if binding == BindGit {
			bind = true
		}
	}
	if !bind {
		return command, noop, nil
	}
	if !command.PrivateHome && command.environment["HOME"] == "" {
		command.PrivateHome = true
	}
	hosts := runGitHosts(credentials)
	secrets := map[string]domain.GitHTTPExecutionCredential{}
	for host := range hosts {
		secrets[host] = credentials.GitHTTPCredentials[host]
	}
	// Keep BindGit distinct from conversation BindGitWorkspace: LOOP SSH
	// credentials are keyed by the frozen remote, rather than by host.
	// The host list is deliberately separate from the secret snapshot.
	credentials.GitHTTPHosts = hosts
	command = WithCommandEnvironment(command, map[string]string{GitHostsEnv: workspaceGitHosts(hosts), loopGitPreflightEnv: "1"})
	if len(secrets) == 0 {
		return command, noop, nil
	}
	var random [24]byte
	if _, err := rand.Read(random[:]); err != nil {
		return CommandSpec{}, noop, err
	}
	token := hex.EncodeToString(random[:])
	base, closeRelay, err := startConversationRelay(ctx, token, func(ctx context.Context, _ string, raw json.RawMessage) (json.RawMessage, error) {
		var request struct {
			Method string                          `json:"method"`
			Params struct{ Protocol, Host string } `json:"params"`
		}
		result := gitCredentialReply{}
		if len(raw) <= 4096 && json.Unmarshal(raw, &request) == nil && request.Method == gitCredentialMethod {
			if host, ok := gitwork.GitCredentialScope(request.Params.Protocol, request.Params.Host); ok && ctx.Err() == nil {
				if credential, ok := secrets[host]; ok {
					result = gitCredentialReply{Username: credential.GitUsername(), Password: credential.Token, Platform: credential.Platform}
					if !credential.ExpiresAt.IsZero() {
						result.PasswordExpiryUTC = credential.ExpiresAt.Unix()
					}
				}
			}
		}
		encoded, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
		return encoded, err
	}, sandboxDriver(sandbox) == "docker")
	if err != nil {
		return CommandSpec{}, noop, err
	}
	command = WithCommandEnvironment(command, map[string]string{SessionGatewayEnv: base + "/internal/agent-tools/" + token + "/mcp"})
	return command, closeRelay, nil
}

// RunGitEnvironment is the same short-lived binding for runner processes
// whose provider credentials have already been prepared by the daemon.
func RunGitEnvironment(ctx context.Context, sandbox Sandbox, workspace string, credentials RunCredentials, repositories ...domain.RunnerRepository) (map[string]string, func(), error) {
	target, err := dockerDeliveryGit(ctx, sandbox, workspace, &credentials, repositories)
	if err != nil {
		return nil, func() {}, err
	}
	command, closeRelay, err := prepareRunGitBinding(ctx, sandbox, CommandSpec{CredentialBindings: []CredentialBinding{BindGit}}, credentials)
	if err != nil {
		return nil, closeRelay, err
	}
	credentials.GitHTTPHosts = runGitHosts(credentials)
	env := CommandEnvironment(command)
	for _, key := range workspaceGitSecretEnvironment {
		env[key] = ""
	}
	if err := bindWorkspaceGitEnvironment(ctx, sandbox, workspace, env, credentials); err != nil {
		closeRelay()
		return nil, func() {}, err
	}
	if target != "" {
		applyDockerDeliveryGit(env, target)
	}
	return env, closeRelay, nil
}

var workspaceGitSecretEnvironment = []string{"AGENTFLOW_GIT_TOKEN", "AGENTFLOW_GIT_HTTP_USER", "AGENTFLOW_GIT_HTTP_PASSWORD", "AGENTFLOW_GIT_HTTP_HOST", "AGENTFLOW_GIT_HTTP_URL_HOST", "AGENTFLOW_GIT_HTTP_SCHEME", "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GITLAB_TOKEN", "GLAB_TOKEN", "TEA_TOKEN", "CNB_TOKEN", "GIT_ASKPASS", "SSH_ASKPASS", "GIT_CONFIG_PARAMETERS"}

func scrubRunGitCredentials(ctx context.Context, sandbox Sandbox, workspace string, command CommandSpec, credentials RunCredentials) {
	home := command.environment["HOME"]
	if sandboxDriver(sandbox) == "docker" && strings.HasPrefix(home, "/workspace/") {
		home = filepath.Join(workspace, filepath.FromSlash(strings.TrimPrefix(home, "/workspace/")))
	}
	var homes []string
	if rel, err := filepath.Rel(workspace, home); home != "" && err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		homes = append(homes, home)
	}
	ScrubWorkspaceGitSecrets(context.WithoutCancel(ctx), homes, workspace)
}

func runGitHosts(credentials RunCredentials) map[string]string {
	hosts := map[string]string{}
	for host, credential := range credentials.GitHTTPCredentials {
		if credential.Token != "" {
			hosts[host] = credential.Platform
		}
	}
	return hosts
}

func redactRunGitSecrets(text string, credentials RunCredentials) string {
	for _, credential := range credentials.GitHTTPCredentials {
		if credential.Token == "" {
			continue
		}
		for _, secret := range []string{credential.Token, url.QueryEscape(credential.Token), url.PathEscape(credential.Token), strings.TrimRight(base64.StdEncoding.EncodeToString([]byte(credential.GitUsername()+":"+credential.Token)), "=")} {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text
}

func runGitEventSink(sink EventSink, credentials RunCredentials) EventSink {
	if sink == nil {
		return nil
	}
	return func(event domain.TelemetryEvent) {
		event.Message = redactRunGitSecrets(event.Message, credentials)
		sink(event)
	}
}

// Pin the dedicated delivery runner to its single frozen HTTPS origin. The
// public CA is published under the existing read-only Git tools mount. Never
// install it in a trust store or write it to an archived checkout.
func dockerDeliveryGit(ctx context.Context, sandbox Sandbox, workspace string, credentials *RunCredentials, repositories []domain.RunnerRepository) (string, error) {
	raw, enabled := os.LookupEnv("LOOPFORGE_DELIVERY_DOCKER_IP")
	if !enabled || sandboxDriver(sandbox) != "docker" || len(credentials.GitHTTPCredentials) == 0 {
		return "", nil
	}
	project, _ := ctx.Value(loopProjectKey{}).(string)
	remote := os.Getenv("LOOPFORGE_DELIVERY_REMOTE")
	ca := os.Getenv("LOOPFORGE_DELIVERY_CA")
	ip, err := netip.ParseAddr(raw)
	bad := errors.New("专用 Docker Git 中继需要匹配当前项目、唯一 HTTPS 仓、私有网关及有效 CA")
	if project == "" || project != os.Getenv("LOOPFORGE_DELIVERY_PROJECT") || len(repositories) != 1 || remote == "" || repositories[0].CloneURL != remote || !filepath.IsAbs(ca) || err != nil || !ip.Is4() || !ip.IsPrivate() {
		return "", bad
	}
	if _, err := conversationRelayAddress(true); err != nil {
		return "", err
	}
	u, err := url.Parse(remote)
	host, ok := gitwork.HTTPSRemoteHost(remote)
	if err != nil || !ok || u.User != nil || u.Port() == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || !strings.HasSuffix(u.Path, ".git") || strings.ContainsAny(remote, "*?#\\\r\n") || filepath.Clean(u.Path) != u.Path || credentials.GitHTTPCredentials[host].Token == "" {
		return "", bad
	}
	d, ok := unwrapSandbox(sandbox).(*dockerSandbox)
	if !ok {
		return "", bad
	}
	if d.workspace != "" {
		workspace = d.workspace
	}
	dir, err := dockerGitToolsDirectory(workspace, d.name)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(ca)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return "", bad
	}
	data, err := os.ReadFile(ca)
	if err != nil {
		return "", bad
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" || len(strings.TrimSpace(string(rest))) != 0 {
		return "", bad
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !cert.IsCA {
		return "", bad
	}
	if err := ensureDockerGitToolsDirectory(dir); err != nil {
		return "", err
	}
	public := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	if err := writeManagedFile(dir, filepath.Join(dir, "delivery-ca.pem"), public, 0444); err != nil {
		return "", err
	}
	credentials.GitHTTPCredentials = map[string]domain.GitHTTPExecutionCredential{host: credentials.GitHTTPCredentials[host]}
	return remote, nil
}

func applyDockerDeliveryGit(env map[string]string, remote string) {
	u, _ := url.Parse(remote)
	prefix := "http." + remote + "."
	env["GIT_CONFIG_KEY_1"] = "credential." + remote + ".helper"

	i := 2
	for _, option := range [][2]string{
		{"curloptResolve", u.Host + ":" + os.Getenv("LOOPFORGE_DELIVERY_DOCKER_IP")},
		{"sslCAInfo", dockerGitToolsMount + "/delivery-ca.pem"},
		{"sslVerify", "true"}, {"followRedirects", "false"}, {"proxy", ""},
	} {
		env["GIT_CONFIG_KEY_"+strconv.Itoa(i)] = prefix + option[0]
		env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] = option[1]
		i++
	}
	env["GIT_CONFIG_COUNT"] = strconv.Itoa(i)
}

// Only the generated Docker HTTPS binding may extend Codex's two helper
// entries. Rebuild the expected keys, never trust a count or enumerate the
// caller's environment. Empty helper/proxy values must still be present.
func deliveryGitShellNames(ctx context.Context, env map[string]string) ([]string, error) {
	ip, enabled := os.LookupEnv("LOOPFORGE_DELIVERY_DOCKER_IP")
	bound := env[loopGitPreflightEnv] == "1" && env[workspaceGitBinsEnv] == dockerGitToolsMount+"/bin"
	if !enabled || (!bound && !strings.HasPrefix(env["GIT_CONFIG_KEY_1"], "credential.https://")) {
		return nil, nil
	}
	remote := os.Getenv("LOOPFORGE_DELIVERY_REMOTE")
	host, ok := gitwork.HTTPSRemoteHost(remote)
	address, err := netip.ParseAddr(ip)
	project, _ := ctx.Value(loopProjectKey{}).(string)
	invalid := errors.New("专用 Docker Git 配置缺失或与本轮绑定不符，已停止执行")
	if !bound || !ok || err != nil || !address.Is4() || !address.IsPrivate() || project == "" || project != os.Getenv("LOOPFORGE_DELIVERY_PROJECT") || env[SessionGatewayEnv] == "" || !strings.HasPrefix(env[GitHostsEnv], host+"=") || strings.Contains(env[GitHostsEnv], ",") {
		return nil, invalid
	}
	expected := map[string]string{
		"GIT_CONFIG_KEY_0":   "credential.helper",
		"GIT_CONFIG_VALUE_0": "",
		"GIT_CONFIG_VALUE_1": "!" + shellSingleQuote(dockerGitToolsMount+"/bin/agentflow-helper") + " git-credential",
	}
	applyDockerDeliveryGit(expected, remote)
	names := make([]string, 0, len(expected))
	for name, value := range expected {
		if got, present := env[name]; !present || got != value {
			return nil, invalid
		}
		names = append(names, name)
	}
	return names, nil
}
