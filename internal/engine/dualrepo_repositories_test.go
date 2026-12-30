package engine

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestDualRepoMergeChecksAllReviewedTargetsBeforeAnyPush(t *testing.T) {
	for _, name := range []string{"zero", "empty-target", "no-binding", "no-decision", "readonly", "wrong-branch", "stale-doc", "stale-target", "stale-source", "package-mismatch", "partial", "extra", "duplicate", "outside", "duplicate-binding", "second-readonly", "no-approval", "revoked-writer", "cross-project", "tampered-input", "wrong-design-id", "swapped-design-id", "ambiguous-design-path", "ambiguous-design-id", "noncanonical-design", "noncanonical-receipt", "single", "dual", "real-single", "real-dual"} {
		t.Run(name, func(t *testing.T) {
			if strings.HasPrefix(name, "real-") && runtime.GOOS != "linux" && os.Getenv("LOOPFORGE_TEST_LINUX_IMAGE") == "" {
				t.Skip("原验收脚本读取 Linux /proc；在 Linux 或显式隔离 Linux 测试镜像中执行")
			}
			s, err := repo.OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			if err = s.InstallDualRepoTemplates(); err != nil {
				t.Fatal(err)
			}
			if _, err = s.CopyDualRepoTemplates("merge-root", "隔离合并测试", "", "platform"); err != nil {
				t.Fatal(err)
			}
			var w domain.WorkflowDefinition
			for _, item := range s.Workflows() {
				if repo.IsDualRepo(item) && item.ProjectID == "platform" && item.BuiltinOrigin.Source == "generic-dualrepo-delivery" {
					w = item
				}
			}
			if w.ID == "" {
				t.Fatal("installed delivery copy missing")
			}
			root := t.TempDir()
			env := append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=file", "GIT_AUTHOR_NAME=QA", "GIT_COMMITTER_NAME=QA", "GIT_AUTHOR_EMAIL=qa@example.invalid", "GIT_COMMITTER_EMAIL=qa@example.invalid", "AGENTFLOW_REQUIREMENT_KEY=Q-1")
			count := "1"
			if name == "zero" {
				count = "0"
			}
			if name == "partial" || name == "dual" || name == "second-readonly" || name == "duplicate" || name == "real-dual" || name == "swapped-design-id" {
				count = "2"
			}
			setup := exec.Command("python3", "testdata/dualrepo_merge_fixture.py", root, name, count)
			setup.Env = env
			out, err := setup.CombinedOutput()
			if err != nil {
				t.Fatalf("fixture: %v %s", err, out)
			}
			var fixture struct {
				Bindings []domain.RepositoryContext      `json:"bindings"`
				Remotes  []struct{ Path, Before string } `json:"remotes"`
			}
			if err = json.Unmarshal(out, &fixture); err != nil {
				t.Fatalf("fixture JSON: %v %s", err, out)
			}
			project, _ := s.Project("platform")
			run := domain.Run{ID: "lab", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: domain.TelemetryContext{ProjectID: project.ID, ResponsibleUserID: project.OwnerID}, Repositories: fixture.Bindings, Nodes: map[string]*domain.NodeRun{
				"acceptance-ready": {Status: "succeeded", Attempt: 1}, "product-acceptance": {Status: "succeeded", Attempt: 1},
			}}
			if name == "no-approval" {
				run.Nodes["product-acceptance"].Status = "waiting_approval"
			}
			if name == "revoked-writer" {
				run.ExecutionContext.ResponsibleUserID = 987654
			}
			for _, rc := range fixture.Bindings {
				pid := project.ID
				if name == "cross-project" {
					pid = "another-project"
					if err = s.PutProject(domain.Project{ID: pid, Name: pid, OwnerID: project.OwnerID}); err != nil {
						t.Fatal(err)
					}
				}
				if err = s.PutRepository(domain.Repository{ID: rc.RepositoryID, ProjectID: pid, Name: rc.RepositoryID, CloneURL: rc.CloneURL, DefaultBranch: rc.DefaultBranch}); err != nil {
					t.Fatal(err)
				}
			}
			workspace := filepath.Join(root, "lab")
			e := New(s, nil)
			for _, name := range []string{"technical-evidence", "test-packages"} {
				raw, err := os.ReadFile(filepath.Join(workspace, ".agentflow/inputs/lab--delivery-input", name+".json"))
				if err != nil {
					t.Fatal(err)
				}
				run.Artifacts = append(run.Artifacts, newArtifact(run.ID, deliveryInputNode, 0, name, "delivery/"+name+".json", "application/json", raw))
			}
			if strings.HasPrefix(name, "real-") {
				runOriginalAcceptanceReady(t, e, run, root, env)
			}
			raw, err := os.ReadFile(filepath.Join(workspace, ".agentflow/inputs/lab--acceptance-ready/acceptance-receipt.json"))
			if err != nil {
				t.Fatal(err)
			}
			run.Artifacts = append(run.Artifacts, newArtifact(run.ID, "acceptance-ready", 1, "acceptance-receipt", ".loopforge-delivery/acceptance-receipt.json", "application/json", raw))
			node := reviewNode(w, "acceptance-merge")
			command, guardErr := e.guardDualRepoRepositories(run, node.ID, "python3 -c "+shellSingleQuote(node.Script))
			var executeErr error
			var executeOutput string
			if guardErr == nil {
				if name == "tampered-input" {
					if err = os.WriteFile(filepath.Join(workspace, ".agentflow/inputs/lab--delivery-input/test-packages.json"), []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				executeOutput, executeErr = executeForTargets(run, node.ExecutionScope, func(target executionTarget) (string, error) {
					cmd := exec.Command("sh", "-c", e.bindScriptContext(run, node.ID, bindExecutionTarget(command, target)))
					cmd.Dir = workspace
					cmd.Env = env
					out, err := cmd.CombinedOutput()
					return string(out), err
				})
			}
			wantSuccess := name == "single" || name == "dual" || strings.HasPrefix(name, "real-")
			if wantSuccess != (guardErr == nil && executeErr == nil) {
				t.Fatalf("success=%v guard=%v execute=%v\n%s", wantSuccess, guardErr, executeErr, executeOutput)
			}
			for _, remote := range fixture.Remotes {
				cmd := exec.Command("git", "-C", remote.Path, "rev-parse", "test")
				cmd.Env = env
				out, err := cmd.Output()
				if err != nil {
					t.Fatal(err)
				}
				changed := strings.TrimSpace(string(out)) != remote.Before
				if changed != wantSuccess {
					t.Fatalf("remote changed=%v wanted=%v", changed, wantSuccess)
				}
			}
		})
	}
}

// Execute the installed, unmodified acceptance-ready script against real bare
// remotes, package bytes, a live loopback page and Linux process state. The
// generated receipt is archived verbatim; its design IDs differ from platform
// repository IDs. Docker is an explicit opt-in only on non-Linux test hosts.
func runOriginalAcceptanceReady(t *testing.T, e *Engine, run domain.Run, root string, env []string) {
	t.Helper()
	node := reviewNode(run.WorkflowSnapshot, "acceptance-ready")
	command, err := e.guardDualRepoRepositories(run, node.ID, "python3 -c "+shellSingleQuote(node.Script))
	if err != nil {
		t.Fatal(err)
	}
	targets, err := executionTargets(run, node.ExecutionScope)
	if err != nil || len(targets) != 1 {
		t.Fatal("acceptance-ready must execute once at workspace scope", err)
	}
	command = e.bindScriptContext(run, node.ID, bindExecutionTarget(command, targets[0]))
	script := filepath.Join(root, "ready.sh")
	if err = os.WriteFile(script, []byte(command), 0600); err != nil {
		t.Fatal(err)
	}
	helper, err := os.ReadFile("testdata/dualrepo_acceptance_fixture.py")
	if err != nil {
		t.Fatal(err)
	}
	helperPath := filepath.Join(root, "ready.py")
	if err = os.WriteFile(helperPath, helper, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{helperPath, filepath.Join(root, "lab"), script}
	cmd := exec.Command("python3", args...)
	if runtime.GOOS != "linux" {
		args = append([]string{"run", "--rm", "--init", "--platform", "linux/amd64", "--network", "none", "-v", root + ":" + root, "--entrypoint", "python3", os.Getenv("LOOPFORGE_TEST_LINUX_IMAGE")}, args...)
		cmd = exec.Command("docker", args...)
	}
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("original acceptance-ready: %v %s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(root, "lab/.loopforge-delivery/acceptance-receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		Repositories []struct {
			ID string `json:"repoId"`
		} `json:"repositories"`
	}
	if err = json.Unmarshal(raw, &receipt); err != nil {
		t.Fatal(err)
	}
	if len(receipt.Repositories) != len(run.Repositories) {
		t.Fatal("original receipt lost a target")
	}
	for i, row := range receipt.Repositories {
		if row.ID == run.Repositories[i].RepositoryID || !strings.HasPrefix(row.ID, "design") {
			t.Fatal("fixture did not exercise distinct design and platform identities")
		}
	}
	if err = os.WriteFile(filepath.Join(root, "lab/.agentflow/inputs/lab--acceptance-ready/acceptance-receipt.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}
