package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestCodexProbeChecksExecutableWithoutVersionPolicy(t *testing.T) {
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "")
	log := filepath.Join(t.TempDir(), "docker-calls")
	t.Setenv("PROBE_CALLS", log)
	useFakeCommands(t, map[string]string{"docker": `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$PROBE_CALLS"
case "$1" in
 image)
   [ "$PROBE_CASE" != missing-image ] || { echo 'No such image' >&2; exit 1; }
   printf 'sha256:%064d 10001:10001\n' 0 ;;
 run)
   case "$PROBE_CASE" in
     old) echo 'codex-cli 0.171.0' ;;
     unknown) echo 'custom build' ;;
     stderr) echo 'codex-cli 0.180.0' >&2 ;;
     failed) echo 'codex-cli 0.180.0'; exit 1 ;;
     absent) exit 127 ;;
   esac ;;
 rm) ;;
 *) exit 97 ;;
esac
`})
	probe := CodexProbeFor(domain.RunnerSandbox(domain.SandboxProfile{Driver: "docker", Dockerfile: &domain.SandboxDockerfile{Content: "FROM fixture\n"}}))
	for _, tc := range []struct {
		name string
		want domain.CodexSandboxResult
	}{
		{"missing-image", domain.CodexSandboxResult{MissingImage: true}},
		{"old", domain.CodexSandboxResult{Executable: true, Version: "0.171.0"}},
		{"unknown", domain.CodexSandboxResult{Executable: true}},
		{"stderr", domain.CodexSandboxResult{Executable: true}},
		{"failed", domain.CodexSandboxResult{Failure: "sandbox_cli_unavailable"}},
		{"absent", domain.CodexSandboxResult{Failure: "sandbox_cli_missing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PROBE_CASE", tc.name)
			if got := ProbeRunnerCodex(t.Context(), &probe); got != tc.want {
				t.Fatalf("probe = %+v, want %+v", got, tc.want)
			}
		})
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(calls), "\n") {
		if !strings.HasPrefix(line, "run ") {
			continue
		}
		for _, boundary := range []string{"--pull=never", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges"} {
			if !strings.Contains(line, boundary) {
				t.Fatalf("missing probe isolation %q", boundary)
			}
		}
	}
}

func TestCodexToolExecutionStillRequiresAvailableCLI(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"old", "echo codex-cli 0.171.0", true},
		{"custom", "echo custom-build", true},
		{"broken", "exit 1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := filepath.Join(t.TempDir(), "codex-fixture")
			if err := os.WriteFile(cli, []byte("#!/bin/sh\n"+tc.body+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			err := CheckHostCodexTools(t.Context(), CommandSpec{Argv: []string{cli}, checkCodexTools: true})
			if (err == nil) != tc.ok {
				t.Fatalf("executable check = %v", err)
			}
		})
	}
}
