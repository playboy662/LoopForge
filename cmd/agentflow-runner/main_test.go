package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"agentflow/internal/runner"
)

func TestDotEnvDoesNotBecomeHostCLIOverridesOnRestart(t *testing.T) {
	t.Chdir(t.TempDir())
	// Isolate the service environment from the machine running the test.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "AGENTFLOW_") && strings.HasSuffix(key, "_BIN") {
			t.Setenv(key, "")
		}
	}
	t.Setenv("AGENTFLOW_CODEX_BIN", "")
	t.Setenv("AGENTFLOW_DSH_BIN", "")
	trusted := filepath.Join(t.TempDir(), "cursor-agent")
	t.Setenv("AGENTFLOW_CURSOR_BIN", trusted)
	t.Setenv("AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN", "")
	t.Setenv("AGENTFLOW_RUNNER_NAME", "service-name")
	data := "export AGENTFLOW_CODEX_BIN = \"" + filepath.Join(t.TempDir(), "codex") + "\"\n" +
		"AGENTFLOW_DSH_BIN=relative/dsh\n" +
		"AGENTFLOW_CURSOR_BIN=other/cursor\n" +
		"AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN=local-token\n" +
		"AGENTFLOW_RUNNER_NAME=local-name\n"
	if err := os.WriteFile(".env", []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	// main reads host overrides before .env and passes os.Environ() to exec
	// after an update. Reading the same environment again must be identical.
	first, err := runner.HostCLIOverrides()
	if err != nil {
		t.Fatal(err)
	}
	loadDotEnv()
	restarted, err := runner.HostCLIOverrides()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"cursor": trusted}
	if !reflect.DeepEqual(first, want) || !reflect.DeepEqual(restarted, want) {
		t.Fatalf("host overrides changed: first=%v, restarted=%v, want=%v", first, restarted, want)
	}
	if os.Getenv("AGENTFLOW_CODEX_BIN") != "" || os.Getenv("AGENTFLOW_DSH_BIN") != "" {
		t.Fatal(".env exported an executable override")
	}
	if os.Getenv("AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN") != "local-token" || os.Getenv("AGENTFLOW_RUNNER_NAME") != "service-name" {
		t.Fatal("ordinary .env settings or service environment precedence were lost")
	}
}

func TestConcurrencyFromEnv(t *testing.T) {
	cases := []struct {
		env  string
		want int
	}{
		{"", 3},
		{"   ", 3},
		{"5", 5},
		{" 7 ", 7},
		{"0", 3},
		{"-2", 3},
		{"abc", 3},
	}
	for _, tc := range cases {
		t.Setenv("AGENTFLOW_RUNNER_CONCURRENCY", tc.env)
		if got := concurrencyFromEnv(3); got != tc.want {
			t.Errorf("concurrencyFromEnv(3) with env %q = %d, want %d", tc.env, got, tc.want)
		}
	}
}

func TestParseLabels(t *testing.T) {
	cases := []struct {
		raw  string
		want []string
	}{
		{"", nil},
		{" , ,", nil},
		{"gpu", []string{"gpu"}},
		{" gpu , linux,,arm64 ", []string{"gpu", "linux", "arm64"}},
	}
	for _, tc := range cases {
		if got := parseLabels(tc.raw); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseLabels(%q) = %#v, want %#v", tc.raw, got, tc.want)
		}
	}
}
