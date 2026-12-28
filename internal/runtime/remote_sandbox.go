package runtime

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	goruntime "runtime"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/observability"
)

// OpenRemoteSandbox creates a sandbox at an existing runner task workspace.
// Unlike Manager.AcquireRun it does not choose a control-plane workspace:
// the caller owns the exact path and lifecycle on the execution machine.
func OpenRemoteSandbox(ctx context.Context, id, workspace string, profile domain.SandboxProfile, requirements SandboxRequirements, resources SandboxResources) (Sandbox, error) {
	if strings.TrimSpace(workspace) == "" {
		return nil, fmt.Errorf("runner sandbox workspace is required")
	}
	var err error
	if profile.Driver, err = domain.ResolveSandboxDriver(profile.Driver, goruntime.GOOS); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		return nil, err
	}
	return createDriverSandbox(ctx, "runner sandbox", id, workspace, profile, requirements, resources.Dockerfile)
}

// ExecRunnerCommand waits for process cleanup before returning to the daemon.
// A missing Docker acknowledgement is never inferred from a CLI exit code.
func ExecRunnerCommand(ctx context.Context, sandbox Sandbox, command CommandSpec, sink EventSink) (output, dockerExit string, err error) {
	command.OwnProcessGroup = true
	command.runnerDockerExit = &dockerExit
	output, err = sandbox.Exec(ctx, command, sink)
	return
}

// WithCommandEnvironment adds task-scoped environment values to a prepared
// command without exposing CommandSpec's internal execution fields.
func WithCommandEnvironment(command CommandSpec, values map[string]string) CommandSpec {
	bound := command
	bound.environment = mergeEnvironmentMaps(command.environment, values)
	// Runner commands bypass managedSandbox.Exec, which is where bindCommand
	// normally applies telemetry. Bind it here so prepared commands keep the
	// run/node tags in every execution path.
	bindRunnerTelemetryEnvironment(bound.environment, command)
	return bindRunnerLoginLease(bound)
}

// CommandEnvironment returns a copy of the closed task-scoped environment for
// runner daemons that spawn a prepared remote command without a Sandbox.Exec
// binding layer.
func CommandEnvironment(command CommandSpec) map[string]string {
	env := mergeEnvironmentMaps(nil, command.environment)
	bindRunnerTelemetryEnvironment(env, command)
	if command.Telemetry != nil && strings.TrimSpace(env["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"]) == "" {
		env["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"] = resolvedTracesEndpoint()
	}
	return env
}

// CommandEnvironmentForSandbox is CommandEnvironment for a command that will
// run inside a sandbox whose profile environment is applied after the command
// environment. An endpoint explicitly configured on the sandbox wins, so the
// default is only added when neither the command nor the sandbox sets one.
func CommandEnvironmentForSandbox(command CommandSpec, sandboxEnvironment map[string]string) map[string]string {
	env := mergeEnvironmentMaps(nil, command.environment)
	bindRunnerTelemetryEnvironment(env, command)
	if command.Telemetry != nil && strings.TrimSpace(env["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"]) == "" &&
		strings.TrimSpace(sandboxEnvironment["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"]) == "" {
		env["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"] = resolvedTracesEndpoint()
	}
	return env
}

// bindRunnerTelemetryEnvironment binds telemetry fields for Runner commands
// while preserving any endpoint already present in env. Endpoint resolution is
// deferred until the sandbox and host environment layers are known.
func bindRunnerTelemetryEnvironment(env map[string]string, command CommandSpec) {
	if command.Telemetry == nil {
		return
	}
	endpoint := strings.TrimSpace(env["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"])
	bindTelemetryFields(env, command.Telemetry, command.Provider)
	if endpoint != "" {
		env["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"] = endpoint
	}
}

func resolvedTracesEndpoint() string {
	if endpoint := runnerExplicitTracesEndpoint(); endpoint != "" {
		return endpoint
	}
	return observability.CollectorTracesURL()
}

// runnerExplicitTracesEndpoint returns the traces endpoint configured on the
// Runner, if any. Precedence: AgentFlow-specific endpoint, explicit standard
// OTLP endpoint inherited by the Runner process, then AGENTFLOW_OTEL_ENDPOINT.
func runnerExplicitTracesEndpoint() string {
	if v := strings.TrimSpace(os.Getenv("AGENTFLOW_OTEL_TRACES_ENDPOINT")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")); v != "" {
		return v
	}
	if base := strings.TrimSpace(os.Getenv("AGENTFLOW_OTEL_ENDPOINT")); base != "" {
		return strings.TrimRight(base, "/") + "/v1/traces"
	}
	return ""
}

// WithSandboxCredentials binds only explicitly requested command credentials to
// an already-open execution environment. The caller retains sandbox ownership;
// preparation helpers must not Close this wrapper independently of that owner.
func WithSandboxCredentials(sandbox Sandbox, credentials RunCredentials) Sandbox {
	if sandbox == nil {
		return nil
	}
	if managed, ok := sandbox.(*managedSandbox); ok {
		managed.SetCredentials(credentials)
		return managed
	}
	return &managedSandbox{Sandbox: sandbox, workspace: sandbox.Workspace(), credentials: credentials, slots: make(chan struct{}, 1)}
}

// BindDockerCodexRelay scopes the personal Responses connection to this
// already-started command. Static sandbox proxy settings would affect every
// script, so the relay and its random proxy password live only for this exec.
func BindDockerCodexRelay(ctx context.Context, command CommandSpec, task domain.RunnerTask) (CommandSpec, func(), error) {
	origin, pin := os.LookupEnv("LOOPFORGE_DELIVERY_CODEX_ORIGIN")
	upstream, via := os.LookupEnv("LOOPFORGE_DELIVERY_CODEX_PROXY")
	inv := task.Invocation
	if (!pin && !via) || inv == nil || command.Provider != "codex" || inv.CredentialSource != domain.RuntimeAuthPersonal || task.Sandbox == nil || task.Sandbox.Profile.Driver != domain.SandboxDriverDocker || command.NetworkIsolated || task.Sandbox.Profile.NetworkDisabled {
		return command, func() {}, nil
	}
	invalid := fmt.Errorf("invalid dedicated Codex Docker route")
	project, _ := ctx.Value(loopProjectKey{}).(string)
	target, err := netip.ParseAddrPort(strings.TrimPrefix(origin, "http://"))
	if err != nil || !target.Addr().Is4() || !target.Addr().IsPrivate() || target.Port() == 0 || origin != "http://"+target.String() || strings.TrimSuffix(strings.TrimSpace(inv.CodexBaseURL), "/") != origin ||
		project == "" || project != os.Getenv("LOOPFORGE_DELIVERY_PROJECT") || inv.LoopProjectID != project || task.Sandbox.Profile.Privileged || task.Provider != "codex" || command.environment["CODEX_API_KEY"] == "" || os.Getenv("AGENTFLOW_CONVERSATION_RELAY_HOST") != "host.docker.internal" || os.Getenv("AGENTFLOW_CONVERSATION_RELAY_BIND") != "127.0.0.1" {
		return CommandSpec{}, nil, invalid
	}
	proxy, err := netip.ParseAddrPort(strings.TrimPrefix(upstream, "http://"))
	if err != nil || proxy.Addr().String() != "127.0.0.1" || proxy.Port() == 0 || upstream != "http://"+proxy.String() {
		return CommandSpec{}, nil, invalid
	}
	for _, env := range []map[string]string{task.Sandbox.Profile.Environment, command.environment} {
		for k, v := range env {
			switch strings.ToUpper(k) {
			case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
				if v != "" {
					return CommandSpec{}, nil, invalid
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return CommandSpec{}, nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return CommandSpec{}, nil, err
	}
	nonce := rand.Text()
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("runner:"+nonce))
	transport := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: proxy.String()}), DisableKeepAlives: true}
	forward := &httputil.ReverseProxy{
		Transport: transport, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL = &url.URL{Scheme: "http", Host: target.String(), Path: "/responses"}
			p.Out.Host = target.String()
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				return invalid
			}
			return nil
		},
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ctx.Err() != nil || r.Method != http.MethodPost || r.RequestURI != origin+"/responses" || r.Host != target.String() || r.Header.Get("Upgrade") != "" || r.Header.Get("Proxy-Authorization") != auth {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		forward.ServeHTTP(w, r)
	})}
	go server.Serve(listener)
	stop := func() { _ = server.Close() }
	cancel := context.AfterFunc(ctx, stop)
	addr := fmt.Sprintf("http://runner:%s@host.docker.internal:%d", nonce, listener.Addr().(*net.TCPAddr).Port)
	local := "localhost,127.0.0.1,::1,host.docker.internal"
	command.environment = mergeEnvironmentMaps(command.environment, map[string]string{"HTTP_PROXY": addr, "http_proxy": addr, "NO_PROXY": local, "no_proxy": local})
	command.credentialEnvKeys = append(command.credentialEnvKeys, "HTTP_PROXY", "http_proxy", "CODEX_API_KEY")
	return command, func() { cancel(); stop() }, nil
}
