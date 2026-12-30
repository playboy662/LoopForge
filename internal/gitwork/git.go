package gitwork

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"agentflow/internal/procwatch"
)

// Run executes git with the context's host-scoped credential helper or SSH
// key. Output is trimmed and redacted; on failure it is part of the error.
func Run(ctx context.Context, workspace string, args ...string) (string, error) {
	if isPush(args) {
		return runPush(ctx, workspace, workspace, procwatch.Options{}, args, 1)
	}
	if run := workspaceExecutor(ctx); run != nil {
		out, err := run(ctx, workspace, WorkspaceCommand{Args: args})
		return strings.TrimSpace(out), err
	}
	token := TokenFrom(ctx)
	sshEnv, cleanup, err := sshCommandEnvironment(ctx, args)
	if err != nil {
		return "", err
	}
	defer cleanup()
	home, closeHome, err := privateHTTPHome(ctx)
	if err != nil {
		return "", err
	}
	defer closeHome()
	cmd := command(ctx, workspace, sshEnv, args)
	if home != "" {
		cmd.Env = WithEnvValue(cmd.Env, "HOME", home)
	}
	out, err := cmd.CombinedOutput()
	text := redactContextGitSecrets(ctx, Redact(strings.TrimSpace(string(out)), token))
	if err != nil {
		if text != "" {
			return text, fmt.Errorf("%w: %s", err, text)
		}
		return text, err
	}
	return text, nil
}

// Settings that bound a clone, read on whichever host runs it (the platform or
// an execution machine). See docs/deployment.md.
const (
	CloneStallEnv   = "AGENTFLOW_GIT_CLONE_STALL_TIMEOUT"
	CloneTimeoutEnv = "AGENTFLOW_GIT_CLONE_TIMEOUT"
)

// Watch runs a long git command (clone) like Run, but through procwatch:
// output is streamed to the context's observer, a command that stops printing
// is killed, and the error carries only the last lines of output.
func Watch(ctx context.Context, workspace string, opts procwatch.Options, args ...string) (string, error) {
	if isPush(args) {
		return runPush(ctx, workspace, workspace, opts, args, 1)
	}
	return watchGit(ctx, workspace, opts, args...)
}

func watchGit(ctx context.Context, workspace string, opts procwatch.Options, args ...string) (string, error) {
	token := TokenFrom(ctx)
	opts.Redact = func(line string) string { return redactContextGitSecrets(ctx, Redact(line, token)) }
	if run := workspaceExecutor(ctx); run != nil {
		text, err := run(ctx, workspace, WorkspaceCommand{Args: args, Watch: &opts})
		// Sandbox executors return the watched output separately from the
		// exit status. Preserve the redacted reason just like host Watch.
		if err != nil && text != "" && !strings.Contains(err.Error(), text) {
			err = fmt.Errorf("%w: %s", err, opts.Redact(text))
		}
		return text, err
	}
	sshEnv, cleanup, err := sshCommandEnvironment(ctx, args)
	if err != nil {
		return "", err
	}
	defer cleanup()
	home, closeHome, err := privateHTTPHome(ctx)
	if err != nil {
		return "", err
	}
	defer closeHome()
	text, err := procwatch.Run(ctx, func(ctx context.Context) *exec.Cmd {
		cmd := command(ctx, workspace, sshEnv, args)
		if home != "" {
			cmd.Env = WithEnvValue(cmd.Env, "HOME", home)
		}
		return cmd
	}, opts)
	if err != nil && text != "" {
		return text, fmt.Errorf("%w: %s", err, text)
	}
	return text, err
}

func command(ctx context.Context, workspace string, sshEnv map[string]string, args []string) *exec.Cmd {
	dir := CommandDir(workspace)
	credential, endpoint, remote := httpCredentialForCommand(ctx, args)
	authArgs := scopedHTTPAuthArgs(credential)
	commandArgs := append([]string{"-c", "core.fsmonitor="}, authArgs...)
	// A dedicated runner may reach a single local TLS mirror via a loopback
	// relay. Restrict both resolution and CA to the configured repository.
	if remote != nil && remote.Scheme == "https" && remote.Port() != "" && remote.User == nil && credential.Token != "" && remote.String() == os.Getenv("LOOPFORGE_DELIVERY_REMOTE") {
		if ca := os.Getenv("LOOPFORGE_DELIVERY_CA"); filepath.IsAbs(ca) && !strings.ContainsAny(ca, "\r\n") {
			prefix := "http." + remote.String() + "."
			commandArgs = append(commandArgs, "-c", prefix+"curloptResolve="+remote.Host+":127.0.0.1", "-c", prefix+"sslCAInfo="+ca, "-c", prefix+"sslVerify=true", "-c", "http.followRedirects=false", "-c", prefix+"proxy=")
		}
	}
	cmd := exec.CommandContext(ctx, "git", append(commandArgs, TransportArgs(args)...)...)
	cmd.Dir = dir
	cmd.Env = WithEnvValue(Env(""), "PWD", dir)
	if len(sshEnv) == 0 {
		cmd.Env = WithEnvValue(cmd.Env, "GIT_CONFIG_GLOBAL", os.DevNull)
		cmd.Env = WithEnvValue(cmd.Env, "GIT_CONFIG_NOSYSTEM", "1")
		cmd.Env = WithEnvValue(cmd.Env, "GIT_CONFIG_PARAMETERS", "")
		urlHost := ""
		if remote != nil {
			// The Git transport can send the original IPv6 authority to the helper.
			urlHost = strings.ToLower(remote.Host)
		}
		if endpoint.Scheme == "http" && credential.Token != "" {
			cmd.Env = WithPlainHTTPRedirectsDisabled(cmd.Env, remote)
		}
		cmd.Env = WithEnvValue(cmd.Env, gitHTTPHostEnv, endpoint.Authority)
		cmd.Env = WithEnvValue(cmd.Env, gitHTTPURLHostEnv, urlHost)
		cmd.Env = WithEnvValue(cmd.Env, gitHTTPSchemeEnv, endpoint.Scheme)
		cmd.Env = WithEnvValue(cmd.Env, gitHTTPUserEnv, credential.Username)
		cmd.Env = WithEnvValue(cmd.Env, gitHTTPPassEnv, credential.Token)
	}
	if len(sshEnv) > 0 {
		// Do not let URL rewrites switch a managed SSH operation to another
		// transport. SSH itself only connects to the requested pinned host.
		cmd.Env = WithEnvValue(cmd.Env, "GIT_ALLOW_PROTOCOL", "ssh")
		cmd.Env = WithEnvValue(cmd.Env, "GIT_CONFIG_GLOBAL", os.DevNull)
		cmd.Env = WithEnvValue(cmd.Env, "GIT_CONFIG_NOSYSTEM", "1")
		cmd.Env = WithEnvValue(cmd.Env, "GIT_CONFIG_PARAMETERS", "")
		for k, v := range sshEnv {
			cmd.Env = WithEnvValue(cmd.Env, k, v)
		}
	}
	// A run without a checkout must not discover the platform's own .git
	// when the operator keeps workspaces below a source checkout.
	if absolute, err := filepath.Abs(dir); err == nil {
		cmd.Env = WithEnvValue(cmd.Env, "GIT_CEILING_DIRECTORIES", filepath.Dir(absolute))
	}
	return cmd
}

// C runs `git -C workspace args...`.
func C(ctx context.Context, workspace string, args ...string) (string, error) {
	if HasWorkspaceExecutor(ctx) {
		return Run(ctx, workspace, args...)
	}
	return Run(ctx, workspace, append([]string{"-C", workspace}, args...)...)
}

// RevParse resolves ref to a commit SHA.
func RevParse(ctx context.Context, workspace, ref string) (string, bool) {
	out, err := C(ctx, workspace, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(out), true
}

// FetchBranch updates the exact origin tracking ref, regardless of the clone's
// fetch refspec.
func FetchBranch(ctx context.Context, workspace, branch string, options ...string) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return nil
	}
	if _, err := C(ctx, workspace, "check-ref-format", "refs/heads/"+branch); err != nil {
		return fmt.Errorf("invalid branch %q: %w", branch, err)
	}
	shallow, err := IsShallowRepository(ctx, workspace)
	if err != nil {
		return err
	}
	args := append([]string{"fetch", "--no-tags", "--no-recurse-submodules"}, options...)
	// Never turn a user's full checkout into a shallow repository: doing so
	// would hide already-present local parents from merge and push checks.
	if shallow {
		args = append(args, "--depth=1")
	}
	refspec := "+refs/heads/" + branch + ":refs/remotes/origin/" + branch
	_, err = C(ctx, workspace, append(args, "origin", refspec)...)
	return err
}

func IsShallowRepository(ctx context.Context, workspace string) (bool, error) {
	shallow, err := C(ctx, workspace, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return false, fmt.Errorf("check Git history depth: %w", err)
	}
	return shallow == "true", nil
}

// RequireMergeBase refuses to guess ancestry across a shallow boundary.
func RequireMergeBase(ctx context.Context, workspace, left, right string) error {
	shallow, err := IsShallowRepository(ctx, workspace)
	if err != nil || !shallow {
		return err
	}
	if _, err := C(ctx, workspace, "merge-base", left, right); err != nil {
		return fmt.Errorf("深度 1 的提交历史不足，无法确认 %s 与 %s 的共同祖先，已停止合并，请在有完整历史的工作区核对", left, right)
	}
	return nil
}

// TrackRemoteBranch adds only the requested push target to a narrow clone.
func TrackRemoteBranch(ctx context.Context, workspace, branch string) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return nil
	}
	if _, err := C(ctx, workspace, "check-ref-format", "refs/heads/"+branch); err != nil {
		return err
	}
	refs, _ := C(ctx, workspace, "config", "--get-all", "remote.origin.fetch")
	for _, ref := range strings.Split(refs, "\n") {
		if ref == "+refs/heads/*:refs/remotes/origin/*" || ref == "+refs/heads/"+branch+":refs/remotes/origin/"+branch {
			return nil
		}
	}
	if _, err := C(ctx, workspace, "remote", "set-branches", "--add", "origin", branch); err != nil {
		return fmt.Errorf("track remote branch: %w", err)
	}
	return nil
}
