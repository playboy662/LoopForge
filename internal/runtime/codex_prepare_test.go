package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// Exercise the actual image acquire, context writer, build lock and version
// command against a deterministic Docker CLI, without touching a real daemon.
func codexPrepareDocker(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := `#!/usr/bin/env python3
import os,sys,pathlib,time
a=sys.argv[1:]; root=pathlib.Path(os.environ['PREP_TEST_STATE'])
if a[:2]==['image','inspect']:
    if (root/a[-1]).exists():
        print('sha256:'+'a'*64+' 65534:65534'); sys.exit(0)
    print('No such image',file=sys.stderr); sys.exit(1)
if a[0]=='build':
    tag=a[a.index('-t')+1]
    with (root/'builds').open('a') as f: f.write(tag+'\n')
    mode=os.environ.get('PREP_TEST_MODE','')
    if mode=='slow': time.sleep(5)
    if mode=='fail': print('TOKEN=never-expose-build-secret',file=sys.stderr); sys.exit(9)
    context=pathlib.Path(a[-1])
    if not (context/'ca.crt').exists(): sys.exit(8)
    (root/tag).write_text((context/'ca.crt').read_text())
    sys.exit(0)
if a[0]=='run':
    if '--network=none' not in a or '--read-only' not in a or '--pull=never' not in a: sys.exit(7)
    if os.environ.get('PREP_TEST_CLI_MISSING'): sys.exit(127)
    print('codex-cli '+os.environ.get('PREP_TEST_VERSION','0.180.0')); sys.exit(0)
if a[0]=='rm': sys.exit(0)
sys.exit(6)
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PREP_TEST_STATE", dir)
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "")
	return dir
}

func TestCodexImageProbeSeparatesVersionLabelsFromExecutableFailure(t *testing.T) {
	state := codexPrepareDocker(t)
	spec := domain.RunnerSandbox(domain.SandboxProfile{ID: "probe-labels", Driver: domain.SandboxDriverDocker, Dockerfile: &domain.SandboxDockerfile{Content: "FROM fixture", Files: map[string]string{"ca.crt": "ca"}}})
	p := CodexProbeFor(spec)
	if err := os.WriteFile(filepath.Join(state, runnerDockerImagePrefix+p.Digest), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"0.100.1", "0.177.3", "0.180.0", "custom nightly", "", "0.177.4-beta"} {
		t.Setenv("PREP_TEST_VERSION", label)
		got := ProbeRunnerCodex(t.Context(), &p)
		if !got.Executable || got.Failure != "" {
			t.Fatalf("successful %q rejected: %+v", label, got)
		}
	}
	t.Setenv("PREP_TEST_CLI_MISSING", "yes")
	if got := ProbeRunnerCodex(t.Context(), &p); got.Executable || got.Failure != "sandbox_cli_missing" {
		t.Fatalf("missing executable accepted: %+v", got)
	}
}

func TestCodexImagePreparationColdCacheAndChangedFiles(t *testing.T) {
	state := codexPrepareDocker(t)
	spec := domain.RunnerSandbox(domain.SandboxProfile{ID: "cold-prepare", Driver: domain.SandboxDriverDocker,
		Dockerfile: &domain.SandboxDockerfile{Content: "FROM fixture\nCOPY ca.crt /ca.crt\n", Files: map[string]string{"ca.crt": "old-ca"}}})
	p := CodexProbeFor(spec)
	if result := ProbeRunnerCodex(t.Context(), &p); !result.MissingImage {
		t.Fatalf("read probe: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(state, "builds")); !os.IsNotExist(err) {
		t.Fatal("read probe built an image")
	}
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			if result := PrepareRunnerCodex(t.Context(), spec); result.Version != "0.180.0" || result.Failure != "" {
				t.Errorf("cold prepare: %+v", result)
			}
		})
	}
	group.Wait()
	builds, _ := os.ReadFile(filepath.Join(state, "builds"))
	if strings.Count(string(builds), "\n") != 1 {
		t.Fatalf("concurrent builds: %s", builds)
	}
	old := p.Digest
	spec.Dockerfile.Files["ca.crt"] = "new-ca"
	p = CodexProbeFor(spec)
	if p.Digest == old {
		t.Fatal("certificate replacement reused the old key")
	}
	if result := ProbeRunnerCodex(t.Context(), &p); !result.MissingImage {
		t.Fatal("old certificate image masked a cold cache")
	}
	if result := PrepareRunnerCodex(t.Context(), spec); result.Version != "0.180.0" {
		t.Fatalf("changed preparation: %+v", result)
	}
	data, err := os.ReadFile(filepath.Join(state, runnerDockerImagePrefix+p.Digest))
	if err != nil || string(data) != "new-ca" {
		t.Fatal("build context did not contain the new certificate")
	}
	_ = PrepareRunnerCodex(t.Context(), spec)
	builds, _ = os.ReadFile(filepath.Join(state, "builds"))
	if strings.Count(string(builds), "\n") != 2 {
		t.Fatalf("warm preparation rebuilt: %s", builds)
	}
}

func TestCodexImagePreparationFailuresAreBoundedAndRedacted(t *testing.T) {
	for _, mode := range []string{"fail", "slow", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			codexPrepareDocker(t)
			t.Setenv("PREP_TEST_MODE", mode)
			spec := domain.RunnerSandbox(domain.SandboxProfile{ID: "cold-prepare", Driver: domain.SandboxDriverDocker,
				Dockerfile: &domain.SandboxDockerfile{Content: "FROM fixture", Files: map[string]string{"ca.crt": "new-ca"}}})
			ctx := t.Context()
			if mode == "slow" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 300*time.Millisecond)
				defer cancel()
			}
			if mode == "invalid" {
				spec.Dockerfile.Files["../escape"] = "forbidden"
			}
			result := PrepareRunnerCodex(ctx, spec)
			want := "sandbox_prepare_failed"
			if mode == "slow" {
				want = "sandbox_prepare_timeout"
			}
			if result.Failure != want || result.Version != "" || strings.Contains(result.Failure, "secret") {
				t.Fatalf("failure leaked or succeeded: %+v", result)
			}
		})
	}
}
