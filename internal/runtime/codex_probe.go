package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"agentflow/internal/domain"
)

// Send a cache key, never project Dockerfile content, build files or credentials.
// The platform recipes are constants whose effective image depends on the
// executing machine's configuration, not the API server's.
func CodexProbeFor(spec *domain.RunnerSandboxSpec) domain.CodexSandboxProbe {
	var p domain.CodexSandboxProbe
	if spec == nil || spec.Profile.Driver != domain.SandboxDriverDocker || spec.Dockerfile == nil || strings.TrimSpace(spec.Dockerfile.Content) == "" {
		return p
	}
	if path, ok := spec.Profile.Environment["PATH"]; ok {
		p.Path = &path
	}
	if isBuiltInIsolatedDockerfile(*spec.Dockerfile) {
		p.Builtin = spec.Dockerfile.Content
	} else {
		p.Digest = dockerImageDigest(*spec.Dockerfile)
	}
	return p
}

func ProbeRunnerCodex(ctx context.Context, p *domain.CodexSandboxProbe) domain.CodexSandboxResult {
	return dockerImageCache{}.probeCodex(ctx, p)
}

// PrepareRunnerCodex is a control-plane write, never a read-side probe. Reuse
// the sandbox's content-addressed acquire, build lock and context validation.
// No business checkout, host CLI or credentials are used by this operation.
func PrepareRunnerCodex(ctx context.Context, spec *domain.RunnerSandboxSpec) domain.CodexSandboxResult {
	return dockerImageCache{}.prepareCodex(ctx, spec)
}

func (m *Manager) PrepareDockerCodex(ctx context.Context, spec *domain.RunnerSandboxSpec) domain.CodexSandboxResult {
	return m.imageCache.prepareCodex(ctx, spec)
}

const CodexPreparationTimeout = 10 * time.Minute

func (cache dockerImageCache) prepareCodex(ctx context.Context, spec *domain.RunnerSandboxSpec) domain.CodexSandboxResult {
	if spec == nil || spec.Profile.Driver != domain.SandboxDriverDocker || spec.Dockerfile == nil || strings.TrimSpace(spec.Dockerfile.Content) == "" {
		return domain.CodexSandboxResult{Failure: "sandbox_invalid"}
	}
	ctx, cancel := context.WithTimeout(ctx, CodexPreparationTimeout)
	defer cancel()
	root, err := os.MkdirTemp("", "loopforge-image-prepare-")
	if err != nil {
		return domain.CodexSandboxResult{Failure: "sandbox_prepare_failed"}
	}
	defer os.RemoveAll(root)
	_, release, err := cache.acquire(ctx, root, *spec.Dockerfile)
	if err != nil {
		// Docker output can contain build secrets. Return classifications only.
		failure := "sandbox_prepare_failed"
		if ctx.Err() != nil {
			failure = "sandbox_prepare_timeout"
		}
		return domain.CodexSandboxResult{Failure: failure}
	}
	defer release()
	p := CodexProbeFor(spec)
	return cache.probeCodex(ctx, &p)
}

// ProbeDockerCodex follows dockerImageCache.acquire without pulling, building,
// tagging, installing a CLI or touching a run workspace. The manager uses a database-specific cache, whereas OpenRemoteSandbox
// uses the Runner cache namespace.
func (m *Manager) ProbeDockerCodex(ctx context.Context, p *domain.CodexSandboxProbe) domain.CodexSandboxResult {
	return m.imageCache.probeCodex(ctx, p)
}

func (cache dockerImageCache) probeCodex(ctx context.Context, p *domain.CodexSandboxProbe) domain.CodexSandboxResult {
	var unknown domain.CodexSandboxResult
	if p == nil {
		return unknown
	}
	ctx, cancel := context.WithTimeout(ctx, cliVersionTimeout+3*time.Second)
	defer cancel()
	digest := p.Digest
	var df domain.DockerfileDefinition
	if p.Builtin != "" {
		df.Content = p.Builtin
		if digest != "" || !isBuiltInIsolatedDockerfile(df) {
			return unknown
		}
		digest = dockerImageDigest(effectiveIsolatedDockerfile(df))
	}
	if _, err := hex.DecodeString(digest); err != nil || len(digest) != 16 {
		return unknown
	}
	tags := []string{cache.imagePrefix() + digest, legacyDockerImagePrefix + digest}
	if image := isolatedRuntimeImage(df); image != "" {
		tags = []string{image}
	}
	var id, user string
	for _, tag := range tags {
		out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", `{{.Id}} {{with index .Config "User"}}{{.}}{{end}}`, "--", tag).CombinedOutput()
		if err != nil {
			if !strings.Contains(string(out), "No such image") && !strings.Contains(string(out), "No such object") {
				return unknown
			}
			continue
		}
		id, user, _ = strings.Cut(strings.TrimSpace(string(out)), " ")
		if _, err := hex.DecodeString(strings.TrimPrefix(id, "sha256:")); err != nil || len(id) != 71 || !strings.HasPrefix(id, "sha256:") {
			return unknown
		}
		break
	}
	if id == "" {
		return domain.CodexSandboxResult{MissingImage: true}
	}
	name := "loopforge-codex-probe-" + strings.ToLower(rand.Text())
	args := []string{"run", "--rm", "--name", name, "--pull=never", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=64", "--memory=256m", "--cpus=1", "--tmpfs=/tmp:rw,nosuid,nodev,size=16m", "--tmpfs=/workspace:rw,nosuid,nodev,size=1m", "--no-healthcheck", "--entrypoint=sh"}
	if mapped := dockerExecutionUser(user); mapped != "" {
		args = append(args, "--user", mapped)
		user = mapped
	}
	if user != "" && user == macDockerMappedUser() {
		dir, err := os.MkdirTemp("", "loopforge-codex-probe-")
		if err != nil {
			return unknown
		}
		defer os.RemoveAll(dir)
		passwd, err := prepareDockerMappedPasswd(ctx, id, dir)
		if err != nil {
			return unknown
		}
		if passwd != "" {
			args = append(args, "--mount", "type=bind,src="+passwd+",dst=/etc/passwd,readonly")
		}
	}
	if p.Path != nil {
		args = append(args, "-e", "PATH="+*p.Path)
	}
	// Reuse the login-shell PATH setup and the isolated version-only command
	// of executorCLIVersion. The image ID pins the user and executable together.
	// Codex warns on stderr about PATH aliases in a temporary HOME.
	// Only stdout is authoritative. Never send diagnostics back to the API.
	const codexVersion = dockerVersionProbe + ` 2>/dev/null
cat "$probe_home/output"
`
	argv := dockerWorkspaceExecArgv([]string{"sh", "-c", codexVersion, "codex-version", "codex"})
	args = append(args, id)
	args = append(args, argv[1:]...)
	cmd := exec.CommandContext(ctx, "docker", args...)
	var output cliVersionOutput
	cmd.Stdout = &output
	cmd.WaitDelay = 200 * time.Millisecond
	if err := cmd.Run(); err != nil {
		// Killing the Docker client alone does not stop the container.
		clean, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_ = exec.CommandContext(clean, "docker", "rm", "-fv", name).Run()
		failure := "sandbox_cli_unavailable"
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 127 {
			failure = "sandbox_cli_missing"
		}
		return domain.CodexSandboxResult{Failure: failure}
	}
	// Successful execution is authoritative. Version text remains optional
	// diagnostic metadata, never a compatibility or admission requirement.
	line := strings.TrimSpace(output.buffer.String())
	var version string
	if !strings.ContainsAny(line, "\r\n") {
		version = cliVersionFromOutput("codex", line)
	}
	return domain.CodexSandboxResult{Version: version, Executable: true}
}

// Preserve a non-root image user. Root images follow the daemon process UID.
func dockerExecutionUser(configured string) string {
	user, _, _ := strings.Cut(configured, ":")
	if os.Geteuid() != 0 && (user == "" || user == "root" || user == "0") {
		return fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid())
	}
	return ""
}
