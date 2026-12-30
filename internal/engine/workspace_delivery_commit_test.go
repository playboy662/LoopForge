package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	lfRuntime "agentflow/internal/runtime"
)

// Exercise the final 05 commit, rather than a script-only export or a run
// already stamped successful. Admission and live acceptance are tested
// separately; this fixture retains the production formal output contracts.
func TestWorkspaceDeliveryCommitsFromPersistedMetadata(t *testing.T) {
	for _, target := range []string{"platform", "runner"} {
		for _, scenario := range []string{"valid", "missing-original", "wrong-digest", "missing-part"} {
			t.Run(target+"/"+scenario, func(t *testing.T) {
				f := newWorkspaceScriptFixture(t, scenario == "valid")
				for _, id := range []string{"development-submit", "package-test"} {
					if out, err := f.exec(id); err != nil {
						t.Fatal(err, string(out))
					}
				}
				build, err := os.ReadFile(filepath.Join(f.root, ".loopforge-delivery/test-packages.json"))
				if err != nil {
					t.Fatal(err)
				}
				w, err := repo.ReleasedDualRepoWorkflow("generic-dualrepo-delivery")
				if err != nil {
					t.Fatal(err)
				}
				w.ID, w.ProjectID, w.BuiltinOrigin.Group = "workspace-delivery", "platform", "workspace-root"
				w, err = adaptWorkspaceDelivery(w, f.run.ExecutionContext)
				if err != nil {
					t.Fatal(err)
				}
				node := reviewNode(w, "delivery")
				node.ArtifactOutputs = workspaceReleaseContracts()
				f.write(".agentflow/inputs/lab--delivery-input/test-packages.json", build)
				f.write(".loopforge-delivery/delivery-receipt.json", []byte("{}"))
				f.write(".loopforge-delivery/final/交付.md", []byte("# 隔离归档测试\n"))
				// Return the real, built release files. The final contract must
				// still reject omissions/corruption even after script success.
				node.Script = workspaceDeliveryPython + "\n_ws_export_release()\nprint('REAL-FILES-RETURNED')\n"
				node.RejectTo, node.OnFailure, node.MaxAttempts = "", "fail", 1
				if scenario == "missing-part" {
					node.Script += "_ws_Path('.loopforge-delivery/release/release-part-00.bin').unlink()\n"
				}
				w.Tags, w.SandboxProfileID, w.AutoSelectSandbox = nil, "test-native", false
				w.Nodes = []domain.WorkflowNode{{ID: deliveryInputNode, Type: "script"}, node}
				w.Edges = []domain.WorkflowEdge{{Source: deliveryInputNode, Target: node.ID}}
				r := domain.Run{ID: "lab", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: f.run.ExecutionContext,
					Nodes: map[string]*domain.NodeRun{deliveryInputNode: {NodeID: deliveryInputNode, Status: "succeeded"}, node.ID: {NodeID: node.ID, Status: "pending"}}}
				r.ExecutionContext.WorkspaceRunID = "delivery-workspace-owner"
				input := newArtifact(r.ID, deliveryInputNode, 0, "test-packages", "delivery/inputs/test-packages.json", "application/json", build)
				if scenario != "missing-original" {
					r.Artifacts = []domain.Artifact{input}
				}
				manager := lfRuntime.NewManagerWithLimit(t.TempDir(), 1)
				workspace := manager.RunWorkspace(r.ExecutionContext.WorkspaceRunID)
				if err := os.Rename(f.root, workspace); err != nil {
					t.Fatal(err)
				}
				e := New(f.e.repo, manager)
				e.ConfigureExecution("workspace-delivery-isolated", "isolated", time.Minute, true)
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					if err := e.Drain(ctx); err != nil {
						t.Error(err)
					}
				})
				owner := r
				owner.ID, owner.Status, owner.Artifacts = r.ExecutionContext.WorkspaceRunID, "waiting", nil
				owner.ExecutionContext.WorkspaceRunID = ""
				if err := e.repo.PutRun(owner); err != nil {
					t.Fatal(err)
				}
				if target == "runner" {
					runner := cvERunner(t, e, "delivery-transfer", domain.RunnerStatusOnline, "terminal")
					runner.RunnerVersion = "99.0.0"
					if err := e.repo.PutRunner(runner); err != nil {
						t.Fatal(err)
					}
					r.ExecutionContext.ExecutionMode, r.ExecutionContext.ExecutionRunnerID = domain.ExecutionModeRunner, "delivery-transfer"
					r.ExecutionContext.RunnerWorkspaceLayout = domain.RunnerWorkspaceLayoutShared
					e.SetRunnerDispatchNotify(func(string) {
						for _, task := range e.repo.RunnerTasks() {
							if task.Status != domain.RunnerTaskQueued {
								continue
							}
							if task.Invocation == nil || !task.Invocation.ArtifactTransfer || !task.Invocation.ReportOutputs {
								t.Fatal("fixture bypassed supported runner artifact transfer")
							}
							command := exec.Command("sh", "-c", task.Command)
							command.Dir = workspace
							result, err := command.CombinedOutput()
							if err != nil {
								t.Fatal("isolated runner fixture script:", err, string(result))
							}
							out := &domain.RunnerTaskOutputs{FileBlobs: map[string]domain.ArtifactBlob{}}
							for _, contract := range workspaceReleaseContracts() {
								file, err := os.Open(filepath.Join(workspace, contract.Path))
								if errors.Is(err, os.ErrNotExist) && !contract.Required {
									continue
								}
								if err != nil {
									t.Fatal(err)
								}
								if scenario == "missing-part" && contract.Name == "release-part-00" {
									file.Close()
									continue
								}
								blob, err := e.repo.SaveArtifactBlob(t.Context(), r.ID, domain.RunnerOutputBlobID(task.ID, contract.Path), file)
								file.Close()
								if err != nil {
									t.Fatal(err)
								}
								out.FileBlobs[contract.Path] = blob
							}
							task.Status, task.Result, task.Outputs = domain.RunnerTaskSuccess, string(result), out
							payload, _ := json.Marshal(task)
							if err := e.repo.DB.Table("runner_tasks").Where("id = ?", task.ID).Updates(map[string]any{"status": task.Status, "payload": payload}).Error; err != nil {
								t.Fatal(err)
							}
						}
					})
				}
				leaseRunnerDispatch(t, e, r)
				if scenario == "wrong-digest" {
					if err := e.repo.DB.Table("run_artifacts").Where("run_id = ? AND id = ?", r.ID, input.ID).Update("sha256", strings.Repeat("0", 64)).Error; err != nil {
						t.Fatal(err)
					}
				}
				metadata, _ := e.repo.RunProgress(r.ID)
				for _, a := range metadata.Artifacts {
					if a.Content != "" {
						t.Fatal("fixture bypassed metadata-only persistence")
					}
				}
				e.executeNode(t.Context(), r.ID, w, node)
				got, _ := e.repo.RunProgress(r.ID)
				if scenario == "valid" {
					if got.Nodes[node.ID].Status != "succeeded" {
						t.Fatalf("valid final delivery rejected after real file return: %+v; events=%+v", got.Nodes[node.ID], got.Events)
					}
					formal := 0
					for _, a := range got.Artifacts {
						if a.NodeID == node.ID {
							formal++
							if a.Size == 0 || strings.HasPrefix(a.Name, "release-part-") && a.BlobID == "" {
								t.Fatal("final output not durably stored:", a.Name)
							}
							_, body, err := e.repo.OpenArtifactContent(t.Context(), got.ID, a.ID)
							if err != nil {
								t.Fatal(err)
							}
							hash := sha256.New()
							n, readErr := io.Copy(hash, body)
							body.Close()
							if readErr != nil || n != a.Size || hex.EncodeToString(hash.Sum(nil)) != a.SHA256 {
								t.Fatal("committed final artifact bytes differ", a.Name, readErr)
							}
						}
					}
					if formal < 6 {
						t.Fatal("large final release omitted formal outputs", formal)
					}
					if output := os.Getenv("LOOPFORGE_TEST_WORKSPACE_COMMIT_OUTPUT"); output != "" {
						if err := os.MkdirAll(output, 0700); err != nil {
							t.Fatal(err)
						}
						// Export the actual committed rows unchanged. The HTTP test
						// reopens these rows; it must not manufacture success.
						if err := e.repo.DB.Exec("VACUUM INTO ?", filepath.Join(output, target+".sqlite")).Error; err != nil {
							t.Fatal(err)
						}
					}
					t.Logf("%s: metadata test-packages=%d bytes without body; final formal artifacts=%d", target, len(build), formal)
				} else {
					if got.Nodes[node.ID].Status != "failed" {
						t.Fatalf("untrusted final delivery accepted: %+v", got.Nodes[node.ID])
					}
					for _, a := range got.Artifacts {
						if a.NodeID == node.ID {
							t.Fatal("failed final delivery committed a partial release")
						}
					}
				}
				if _, err := os.Stat(filepath.Join(workspace, "app/src/index.html")); err != nil {
					t.Fatal("final commit deleted the only source:", err)
				}
			})
		}
	}
}

func TestWorkspaceDeliveryValidationUsesExactFrozenBuild(t *testing.T) {
	f := newWorkspaceScriptFixture(t, false)
	for _, id := range []string{"development-submit", "package-test"} {
		if out, err := f.exec(id); err != nil {
			t.Fatal(err, string(out))
		}
	}
	r := f.run
	r.WorkflowSnapshot.BuiltinOrigin.Source = "generic-dualrepo-delivery"
	build, err := os.ReadFile(filepath.Join(f.root, ".loopforge-delivery/test-packages.json"))
	if err != nil {
		t.Fatal(err)
	}
	r.Artifacts = []domain.Artifact{newArtifact(r.ID, deliveryInputNode, 0, "test-packages", "delivery/inputs/test-packages.json", "application/json", build)}
	if err := f.e.repo.PutRun(r); err != nil {
		t.Fatal(err)
	}
	metadata, _ := f.e.repo.RunProgress(r.ID)
	var outputs []domain.Artifact
	for _, c := range workspaceReleaseContracts() {
		body, err := os.ReadFile(filepath.Join(f.root, c.Path))
		if errors.Is(err, os.ErrNotExist) && !c.Required {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, newArtifact(r.ID, "delivery", 1, c.Name, c.Path, c.MediaType, body))
	}
	for _, scenario := range []string{"valid-no-unrelated-body-read", "missing-row", "changed-row-identity", "changed-frozen-size", "changed-row-sha", "changed-bytes", "duplicate-ref", "stale-ref", "missing-ref"} {
		t.Run(scenario, func(t *testing.T) {
			// Existing artifact IDs are immutable to PutRun. Reset this test's
			// row so each case tests exactly one corruption independently.
			if err := f.e.repo.DB.Table("run_artifacts").Where("run_id = ?", r.ID).Delete(nil).Error; err != nil {
				t.Fatal(err)
			}
			if err := f.e.repo.PutRun(r); err != nil {
				t.Fatal(err)
			}
			current := metadata
			current.Artifacts = append([]domain.Artifact(nil), metadata.Artifacts...)
			frozen := current.Artifacts[0]
			switch scenario {
			case "valid-no-unrelated-body-read":
				// This large frozen part has no backing blob. Reading all run
				// bodies, or resolving by name outside the frozen ID, must fail.
				current.Artifacts = append(current.Artifacts, domain.Artifact{ID: "unrelated", RunID: r.ID, NodeID: deliveryInputNode, Name: "release-part-00", BlobID: "not-readable", Size: 8 << 20})
			case "missing-row":
				if err := f.e.repo.DB.Table("run_artifacts").Where("run_id = ? AND id = ?", r.ID, frozen.ID).Delete(nil).Error; err != nil {
					t.Fatal(err)
				}
			case "changed-row-identity", "changed-row-sha", "changed-bytes":
				column, value := "name", any("different-original")
				if scenario == "changed-row-sha" {
					column, value = "sha256", strings.Repeat("0", 64)
				}
				if scenario == "changed-bytes" {
					column, value = "content", strings.Repeat("x", len(build))
				}
				if err := f.e.repo.DB.Table("run_artifacts").Where("run_id = ? AND id = ?", r.ID, frozen.ID).Update(column, value).Error; err != nil {
					t.Fatal(err)
				}
			case "changed-frozen-size":
				current.Artifacts[0].Size++
			case "duplicate-ref":
				current.Artifacts = append(current.Artifacts, frozen)
			case "stale-ref":
				current.Artifacts[0].Stale = true
			case "missing-ref":
				current.Artifacts = nil
			}
			err := f.e.validateWorkspaceRelease(t.Context(), current, domain.WorkflowNode{ID: "delivery"}, outputs)
			if scenario == "valid-no-unrelated-body-read" && err != nil {
				t.Fatal("loaded an unrelated body or lost the frozen build:", err)
			}
			if scenario != "valid-no-unrelated-body-read" && err == nil {
				t.Fatal("changed or missing frozen build was accepted")
			}
			if metadata.Artifacts[0].Content != "" {
				t.Fatal("validation mutated shared metadata")
			}
		})
	}
}
