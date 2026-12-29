//go:build darwin || linux

package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestCLIRescanIsolatedHomeAndReport(t *testing.T) {
	home, other, shared := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	path := filepath.Join(shared, "dsh")
	foreign := filepath.Join(other, ".local", "bin", "dsh")
	if err := os.MkdirAll(filepath.Dir(foreign), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(foreign, []byte("#!/bin/sh\necho foreign\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTFLOW_DSH_BIN", "relative/bin")
	if _, err := HostCLIOverrides(); err == nil {
		t.Fatal("accepted relative executable")
	}
	t.Setenv("AGENTFLOW_DSH_BIN", path)
	overrides, err := HostCLIOverrides()
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range defaultProviders {
		if spec.Kind != "dsh" {
			overrides[spec.Kind] = filepath.Join(home, "absent", spec.Binary)
		}
	}
	reports := make(chan HeartbeatRequest, 5)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/runners/heartbeat" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		var req HeartbeatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		reports <- req
		w.Write([]byte("{}"))
	}))
	defer server.Close()
	d := &Daemon{cfg: Config{ExtraBinaries: overrides}, client: NewClient(server.URL)}
	scan := func(want string) string {
		t.Helper()
		res := d.rescanCLI(t.Context())
		if res.Status != 200 {
			t.Fatalf("rescan: %+v", res)
		}
		req := <-reports
		if len(req.Runtimes) < 2 {
			t.Fatal("missing builtins")
		}
		at := req.Runtimes[0].DetectedAt
		if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
			t.Fatal(err)
		}
		got, _ := providerBinaryPath(req.Runtimes, "dsh")
		if got != want {
			t.Fatalf("got path %q, want %q", got, want)
		}
		for _, rt := range req.Runtimes {
			if rt.Provider == "dsh" && (rt.Version != "isolated" || rt.DetectedAt != at) {
				t.Fatalf("unexpected probe: %+v", rt)
			}
		}
		return at
	}
	first := scan("")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n[ \"$HOME\" = '"+home+"' ] && echo isolated\n"), 0700); err != nil {
		t.Fatal(err)
	}
	second := scan(path)
	if first == second {
		t.Fatal("rescan did not advance scan time")
	}
	task := domain.RunnerTask{Provider: "dsh", Invocation: &domain.RunnerInvocation{Executor: domain.ExecutorDefinition{Binary: "dsh"}}}
	if d.invocationExecutor(task).Binary != path || d.conversationBinary("dsh", nil) != path {
		t.Fatal("native command differs from discovery")
	}
	if err := d.heartbeat(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := (<-reports).Runtimes[0].DetectedAt; got != second {
		t.Fatal("heartbeat changed scan time")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if d.rescanCLI(ctx).Status == 200 || d.currentRuntimes()[0].DetectedAt != second {
		t.Fatal("cancelled scan replaced inventory")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	scan("")
	server.Close()
	if d.rescanCLI(t.Context()).Status != http.StatusBadGateway {
		t.Fatal("reported success without heartbeat")
	}
}
