package engine

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestDualRepoMergeChecksAllReviewedTargetsBeforeAnyPush(t *testing.T) {
	for _, name := range []string{"zero", "empty-target", "no-binding", "no-decision", "readonly", "wrong-branch", "stale-doc", "stale-target", "stale-source", "package-mismatch", "partial", "extra", "duplicate", "outside", "duplicate-binding", "second-readonly", "no-approval", "revoked-writer", "cross-project", "tampered-input", "single", "dual"} {
		t.Run(name, func(t *testing.T) {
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
			if name == "partial" || name == "dual" || name == "second-readonly" || name == "duplicate" {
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
			for _, name := range []string{"technical-evidence", "test-packages"} {
				raw, err := os.ReadFile(filepath.Join(workspace, ".agentflow/inputs/lab--delivery-input", name+".json"))
				if err != nil {
					t.Fatal(err)
				}
				run.Artifacts = append(run.Artifacts, newArtifact(run.ID, deliveryInputNode, 0, name, "delivery/"+name+".json", "application/json", raw))
			}
			raw, err := os.ReadFile(filepath.Join(workspace, ".agentflow/inputs/lab--acceptance-ready/acceptance-receipt.json"))
			if err != nil {
				t.Fatal(err)
			}
			run.Artifacts = append(run.Artifacts, newArtifact(run.ID, "acceptance-ready", 1, "acceptance-receipt", ".loopforge-delivery/acceptance-receipt.json", "application/json", raw))
			node := reviewNode(w, "acceptance-merge")
			e := New(s, nil)
			command, guardErr := e.guardDualRepoRepositories(run, node.ID, "python3 -c "+shellSingleQuote(node.Script))
			var executeErr error
			if guardErr == nil {
				if name == "tampered-input" {
					if err = os.WriteFile(filepath.Join(workspace, ".agentflow/inputs/lab--delivery-input/test-packages.json"), []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				_, executeErr = executeForTargets(run, node.ExecutionScope, func(target executionTarget) (string, error) {
					cmd := exec.Command("sh", "-c", e.bindScriptContext(run, node.ID, bindExecutionTarget(command, target)))
					cmd.Dir = workspace
					cmd.Env = env
					out, err := cmd.CombinedOutput()
					return string(out), err
				})
			}
			wantSuccess := name == "single" || name == "dual"
			if wantSuccess != (guardErr == nil && executeErr == nil) {
				t.Fatalf("success=%v guard=%v execute=%v", wantSuccess, guardErr, executeErr)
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
