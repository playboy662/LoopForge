package runtime

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestCodexColdSandboxChecksVersionAfterBuild(t *testing.T) {
	// Exercise the actual image acquisition and gate-bearing invocation paths
	// with a local fake docker CLI. No real image build or agent call occurs.
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "")
	t.Setenv("AGENTFLOW_RUNTIME_CLI_DIR", "")
	dir := t.TempDir()
	marker := filepath.Join(dir, "built")
	log := filepath.Join(dir, "steps")
	t.Setenv("COLD_MARKER", marker)
	t.Setenv("COLD_LOG", log)
	useFakeCommands(t, map[string]string{"docker": `#!/bin/sh
set -eu
case "$1" in
 image)
  if [ ! -f "$COLD_MARKER" ]; then echo 'Error: No such image' >&2; exit 1; fi
  case "$*" in
    *'{{.Config.User}}'*) printf '5012:5012\n' ;;
    *'{{json .Config.Entrypoint}}'*) printf 'null\n' ;;
    *) printf 'sha256:%064d\n' 0 ;;
  esac ;;
 inspect) echo 'Error: No such container' >&2; exit 1 ;;
 build) printf 'build\n' >> "$COLD_LOG"; touch "$COLD_MARKER" ;;
 create|start) test -f "$COLD_MARKER" ;;
 exec)
  case "$*" in
    *loopforge-cli-probe*) test -f "$COLD_MARKER"; printf 'cli\n' >> "$COLD_LOG" ;;
    *loopforge-codex-version*) test -f "$COLD_MARKER"; printf 'version\n' >> "$COLD_LOG"; printf '%s\n' "$COLD_VERSION" ;;
    *cold-cache-agent-fixture*) printf 'agent\n' >> "$COLD_LOG"; echo completed ;;
    *'cd /workspace && pwd'*) echo /workspace ;;
    *) echo /workspace ;;
  esac ;;
 *) exit 1 ;;
esac
`})
	// Gate materialization may build its small Linux helper with the Go toolchain.
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+filepath.Join(goruntime.GOROOT(), "bin"))
	profile := domain.SandboxProfile{Driver: domain.SandboxDriverDocker, Dockerfile: &domain.SandboxDockerfile{Content: "FROM fixture\n"}}
	probe := CodexProbeFor(domain.RunnerSandbox(profile))
	if got := ProbeRunnerCodex(t.Context(), &probe); got != (domain.CodexSandboxResult{BuildNeeded: true}) {
		t.Fatalf("cold-cache probe: %+v", got)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("read-only preflight built the image: %v", err)
	}
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	prepared, err := NewExecutorRunner().PrepareRemote(workspace, RemoteInvocation{
		InvocationID: "cold-cache", Driver: "docker",
		Executor: domain.ExecutorDefinition{Kind: "codex", Binary: "codex", Args: []string{"exec"}},
		Agent:    domain.AgentDefinition{ID: "worker", Name: "Worker"}, Prompt: "cold-cache-agent-fixture",
		Options: InvocationOptions{GateResultPath: ".agentflow/gate-results/worker/attempt-1.json"},
	})
	if err != nil || !prepared.Command.checkCodexTools {
		t.Fatalf("gate invocation must require version check: %v", err)
	}
	box := &dockerSandbox{id: "cold-cache", name: "cold-cache", workspace: workspace, profile: profile,
		dockerfile: domain.DockerfileDefinition{Content: profile.Dockerfile.Content}}
	for _, tc := range []struct {
		version string
		allow   bool
	}{
		{"codex-cli 0.171.0", false}, {"unknown", false}, {"codex-cli 0.177.4", true},
	} {
		t.Setenv("COLD_VERSION", tc.version)
		out, err := box.Exec(t.Context(), prepared.Command, nil)
		if tc.allow {
			if err != nil || !strings.Contains(out, "completed") {
				t.Fatalf("supported CLI did not run: %q %v", out, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "0.177.4") {
			t.Fatalf("unsupported CLI should fail gate version check: %q %v", out, err)
		}
	}
	steps, err := os.ReadFile(log)
	if err != nil || string(steps) != "build\ncli\nversion\ncli\nversion\ncli\nversion\nagent\n" {
		t.Fatalf("unexpected build/check/launch order: %q, %v", steps, err)
	}
}

func TestCodexCachedSandboxChecksVersionAfterInstall(t *testing.T) {
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "")
	t.Setenv("AGENTFLOW_RUNTIME_CLI_DIR", "")
	dir := t.TempDir()
	log := filepath.Join(dir, "steps")
	fake := filepath.Join(dir, "fixture-cli")
	t.Setenv("PROBE_STEP_LOG", log)
	t.Setenv("PROBE_VERSION_FIXTURE", fake)
	useFakeCommands(t, map[string]string{"docker": `#!/bin/sh
set -eu
# Execute the actual probe shell with isolated fixture executables, not a
# machine-wide Codex. An exec client/daemon failure is not "CLI missing".
probe_script() {
  while [ "$#" -gt 1 ]; do
    if [ "$2" = "$label" ]; then script=$1; return; fi
    shift
  done
  exit 97
}
case "$1" in
 image) printf 'sha256:%064d 5012:5012\n' 0 ;;
 run)
   case "${PROBE_MODE:-absent}" in
     absent)
       label=codex-version; probe_script "$@"
       PATH=/nonexistent exec /bin/sh -c "$script" "$label" codex ;;
     broken)
       label=codex-version; probe_script "$@"
       PATH=/usr/bin:/bin exec /bin/sh -c "$script" "$label" "$PROBE_VERSION_FIXTURE" ;;
     client-failure) exit 127 ;;
   esac ;;
 rm) ;;
 exec)
   case "$*" in
     *loopforge-cli-probe*) exit 127 ;;
     *'id -u; id -g'*) printf '5012\n5012\n' ;;
     *loopforge-cli-available*) exit 127 ;;
     *loopforge-cli-setup*) case "$*" in *'@openai/codex'*' install') ;; *) exit 96;; esac; echo install >> "$PROBE_STEP_LOG";;
     *loopforge-cli-verify*) echo /opt/loopforge/conversation-cli/bin/codex ;;
     *loopforge-codex-version*)
       for last do :; done
       test "$last" = /opt/loopforge/conversation-cli/bin/codex
       echo version >> "$PROBE_STEP_LOG"
       label=loopforge-codex-version; probe_script "$@"
       # A Docker diagnostic must not be parsed as version evidence.
       echo 'codex-cli 0.190.0' >&2
       PATH=/usr/bin:/bin exec /bin/sh -c "$script" "$label" "$PROBE_VERSION_FIXTURE" ;;
     *warm-cache-agent-fixture*) echo agent >> "$PROBE_STEP_LOG"; echo completed ;;
     *) exit 98 ;;
   esac ;;
 *) exit 99 ;;
esac
`})
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+filepath.Join(goruntime.GOROOT(), "bin"))
	profile := domain.SandboxProfile{Driver: "docker", Dockerfile: &domain.SandboxDockerfile{Content: "FROM warm-fixture"}}
	probe := CodexProbeFor(domain.RunnerSandbox(profile))

	// Even a version command which exits with 127 is unknown, not installable.
	writeVersion := func(body string) {
		t.Helper()
		if err := os.WriteFile(fake, []byte("#!/bin/sh\n[ \"$1\" = --version ] || exit 99\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeVersion("exit 127")
	for _, tc := range []struct {
		mode string
		want domain.CodexSandboxResult
	}{
		{"absent", domain.CodexSandboxResult{InstallNeeded: true}},
		{"broken", domain.CodexSandboxResult{}},
		{"client-failure", domain.CodexSandboxResult{}},
	} {
		t.Setenv("PROBE_MODE", tc.mode)
		if got := ProbeRunnerCodex(t.Context(), &probe); got != tc.want {
			t.Fatalf("%s probe = %+v, want %+v", tc.mode, got, tc.want)
		}
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("admission prepared the CLI: %v", err)
	}

	prepared, err := NewExecutorRunner().PrepareRemote(dir, RemoteInvocation{
		InvocationID: "warm-cache", Driver: "docker",
		Executor: domain.ExecutorDefinition{Kind: "codex", Binary: "codex", Args: []string{"exec"}},
		Agent:    domain.AgentDefinition{ID: "worker", Name: "Worker"}, Prompt: "warm-cache-agent-fixture",
		Options: InvocationOptions{GateResultPath: ".agentflow/gate-results/worker/attempt-1.json"},
	})
	if err != nil || !prepared.Command.checkCodexTools {
		t.Fatalf("gate-bearing command: %v", err)
	}
	// Warm fixture: container startup is complete; exercise real Exec,
	// prepareSOPCLI, installer selection, and the final version gate.
	box := &dockerSandbox{id: "warm", name: "warm", workspace: dir, profile: profile, started: true}
	for _, tc := range []struct {
		name, body string
		allow      bool
	}{
		{"old", "echo 'codex-cli 0.171.0'", false},
		{"unknown", "echo unrecognized", false},
		{"stderr-only", "echo 'codex-cli 0.180.0' >&2", false},
		{"conflict", "echo 'codex-cli 0.180.0'; echo 'codex-cli 0.171.0'", false},
		{"failed", "echo 'codex-cli 0.180.0'; exit 1", false},
		{"supported", "echo warning >&2; echo 'codex-cli 0.177.4'", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeVersion(tc.body)
			if err := os.WriteFile(log, nil, 0600); err != nil {
				t.Fatal(err)
			}
			out, err := box.Exec(t.Context(), prepared.Command, nil)
			want := "install\nversion\n"
			if tc.allow {
				want += "agent\n"
				if err != nil || !strings.Contains(out, "completed") {
					t.Fatalf("did not execute fixture: %q %v", out, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), CodexToolMinimum) {
				t.Fatalf("missing version gate: %q %v", out, err)
			}
			if steps, err := os.ReadFile(log); err != nil || string(steps) != want {
				t.Fatalf("steps %q, want %q: %v", steps, want, err)
			}
		})
	}
}
