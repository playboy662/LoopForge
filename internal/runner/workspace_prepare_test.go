package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

func TestCodexPreparationRejectsUnboundOrMismatchedRequest(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "docker-calls")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PREP_RUNNER_LOG", log)
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\necho called >>\"$PREP_RUNNER_LOG\"\nexit 9\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	spec := domain.RunnerSandbox(domain.SandboxProfile{ID: "configured", Driver: domain.SandboxDriverDocker, Dockerfile: &domain.SandboxDockerfile{Content: "FROM fixture", Files: map[string]string{"ca.crt": "new-ca"}}})
	for _, kind := range []string{"missing", "wrong-key", "uncleared-owner"} {
		probe := runtime.CodexProbeFor(spec)
		request := domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationCodexPrepare, Sandbox: spec, CodexProbe: &probe}
		switch kind {
		case "missing":
			request.CodexProbe = nil
		case "wrong-key":
			probe.Digest = "0011223344556677"
		case "uncleared-owner":
			probe.OwnerID = 7
		}
		if response := (&Daemon{}).readRunnerWorkspace(t.Context(), request); response.Status != 400 {
			t.Fatalf("accepted %s: %+v", kind, response)
		}
	}
	if calls, _ := os.ReadFile(log); strings.TrimSpace(string(calls)) != "" {
		t.Fatal("unbound preparation reached Docker")
	}
}
