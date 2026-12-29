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
	preloaded := isolatedRuntimeImage(df)
	if preloaded != "" {
		tags = []string{preloaded}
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
		// Match acquire: a configured preloaded image is never built, while an
		// uncached ordinary recipe is built during normal sandbox startup.
		if ctx.Err() != nil {
			return unknown
		}
		if preloaded != "" {
			return domain.CodexSandboxResult{MissingImage: true}
		}
		return domain.CodexSandboxResult{BuildNeeded: true}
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
	argv := dockerWorkspaceExecArgv([]string{"sh", "-c", dockerCodexLookup, "codex-version", "codex"})
	args = append(args, id)
	args = append(args, argv[1:]...)
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := codexProbeStdout(cmd)
	if err != nil {
		// An unmarked 127 can come from Docker, the entrypoint, a broken
		// executable, or one of the shell helpers; none proves a missing CLI.
		if isDockerCLIMissing(err) && out == codexNotFound+"\n" && ctx.Err() == nil {
			return domain.CodexSandboxResult{InstallNeeded: true}
		}
		// Killing the Docker client alone does not stop the container.
		clean, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_ = exec.CommandContext(clean, "docker", "rm", "-fv", name).Run()
		return unknown
	}
	if ctx.Err() != nil {
		return unknown
	}
	return domain.CodexSandboxResult{Version: codexVersionFromStdout(out)}
}

const codexNotFound = "loopforge:codex:not-found"
const dockerCodexLookup = `if ! command -v "$1" >/dev/null 2>&1; then
  printf '%s\n' '` + codexNotFound + `'
  exit 127
fi
` + dockerCodexVersion

// Admission and the post-install gate must use the same evidence: a bounded
// stdout from a successful version invocation, never a diagnostic on stderr.
const dockerCodexVersion = dockerVersionProbe + ` 2>/dev/null
cat "$probe_home/output"
`

func codexProbeStdout(cmd *exec.Cmd) (string, error) {
	var out cliVersionOutput
	cmd.Stdout = &out
	cmd.WaitDelay = 200 * time.Millisecond
	err := cmd.Run()
	return out.buffer.String(), err
}

func codexVersionFromStdout(out string) string {
	line := strings.TrimSpace(out)
	if strings.ContainsAny(line, "\r\n") {
		return ""
	}
	v := cliVersionFromOutput("codex", line)
	if strings.ContainsAny(v, "+-") {
		return ""
	}
	return v
}

// Preserve a non-root image user. Root images follow the daemon process UID.
func dockerExecutionUser(configured string) string {
	user, _, _ := strings.Cut(configured, ":")
	if os.Geteuid() != 0 && (user == "" || user == "root" || user == "0") {
		return fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid())
	}
	return ""
}
