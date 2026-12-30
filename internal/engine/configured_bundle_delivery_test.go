package engine

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func configuredBundleDefinition(t *testing.T, stage string, sources map[string]domain.Run) domain.WorkflowDefinition {
	t.Helper()
	w, err := repo.ReleasedDualRepoWorkflow("generic-dualrepo-" + stage)
	if err != nil {
		t.Fatal(err)
	}
	w = domain.WorkspaceWorkflow(w)
	w.ID, w.ProjectID, w.Generic, w.Shared, w.BuiltinOrigin = "configured-"+stage, "platform", false, false, nil
	w.Disabled, w.Status, w.SandboxProfileID, w.AutoSelectSandbox = false, "published", "test-native", false
	// This fixture explicitly exercises standalone workspace execution.
	w.RepositoryPolicy = "none"
	for i := range w.Inputs {
		source, ok := sources[w.Inputs[i].Name]
		if !ok {
			t.Fatal("fixture source missing", w.Inputs[i].Name)
		}
		w.Inputs[i].WorkflowID = source.WorkflowID
	}
	for i := range w.Nodes {
		n := &w.Nodes[i]
		n.WorkspaceExecution = nil
		if n.Type == "approval" {
			n.Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}
		}
	}
	return w
}

func startConfiguredBundle(t *testing.T, e *Engine, w domain.WorkflowDefinition, ec domain.TelemetryContext) domain.Run {
	t.Helper()
	if err := e.repo.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.PublishWorkflow(w.ID); err != nil {
		t.Fatal(err)
	}
	r, err := e.StartWithExecutionContext(w.ID, "配置的独立交付", domain.RepositoryContext{}, ec)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func waitConfiguredBundle(t *testing.T, e *Engine, run domain.Run, gate string) domain.Run {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		run, _ = e.repo.RunProgress(run.ID)
		if domain.TerminalRunStatus(run.Status) || gate != "" && run.Nodes[gate].Status == "waiting_approval" {
			break
		}
	}
	if gate == "" && run.Status == "succeeded" || gate != "" && run.Nodes[gate].Status == "waiting_approval" {
		return run
	}
	for id, node := range run.Nodes {
		t.Log(id, node.Status, node.Error, node.Output)
	}
	t.Fatal("configured bundle did not reach expected state", run.Status, gate)
	return run
}

// Only model-produced documents are deterministic fixtures. The actual
// template scripts, source selection, approvals and package execution run.
func configuredBundleSources(t *testing.T) (*Engine, map[string]domain.Run) {
	t.Helper()
	e, product := configuredBundleProduct(t, false)
	product = runBundleNode(t, e, product, "product-validate", "succeeded")
	product = approveBundle(t, e, product, "product-approval")
	product = runBundleNode(t, e, product, "stage-handoff", "succeeded")
	product.Status = "succeeded"
	if err := e.repo.PutRun(product); err != nil {
		t.Fatal(err)
	}
	product, _ = e.repo.RunProgress(product.ID)
	sources := map[string]domain.Run{"product": product}
	cases := configuredBundleDefinition(t, "cases", sources)
	sources["cases"] = runConfiguredBundleCases(t, e, cases, product.ExecutionContext)
	w := configuredBundleDefinition(t, "architecture", sources)
	technicalJSON, _ := json.Marshal(workspaceTechnicalFixture())
	for i := range w.Nodes {
		n := &w.Nodes[i]
		if n.Type != "agent" {
			continue
		}
		n.Type, n.AgentID, n.ScriptLanguage = "script", "", "python"
		switch n.ID {
		case "database":
			n.Script = `import pathlib,json,hashlib,os
r=pathlib.Path('.loopforge-delivery')
p=r/'draft/dba';p.mkdir(parents=True,exist_ok=True)
inputs={x['name']:pathlib.Path(x['path']) for x in json.loads(os.environ['AGENTFLOW_INPUTS_JSON'])['product']}
flow=json.loads(inputs['flow.json'].read_bytes())
db={'flowId':flow['flowId'],'status':'ready','productDigest':hashlib.sha256(inputs['product.md'].read_bytes()).hexdigest(),'changesRequired':False,'reason':'无数据库','design':'不适用'}
(p/'表设计.md').write_text('# 表设计\n本需求没有数据库。\n')
(p/'evidence.json').write_text(json.dumps(db,ensure_ascii=False))`
		case "technical":
			n.Script = `import pathlib,json,hashlib
r=pathlib.Path('.loopforge-delivery');p=r/'draft/tech';p.mkdir(parents=True,exist_ok=True)
db=json.loads((r/'draft/dba/evidence.json').read_bytes())
t=json.loads(` + shellSingleQuote(string(technicalJSON)) + `)
t.update(flowId=db['flowId'],status='ready',productDigest=db['productDigest'],acceptanceServices={'A1':['web']})
original={'evidence':db,'documents':{'database-design':(r/'draft/dba/表设计.md').read_text()}}
t['databaseDigest']=hashlib.sha256(json.dumps(original,ensure_ascii=False,sort_keys=True,separators=(',',':')).encode()).hexdigest()
(p/'技术方案.md').write_text('# 技术方案\n工作区真实构建、测试和归档。\n')
(p/'evidence.json').write_text(json.dumps(t,ensure_ascii=False))`
		}
	}
	tech := waitConfiguredBundle(t, e, startConfiguredBundle(t, e, w, product.ExecutionContext), "technical-approval")
	batch := tech.Nodes["technical-validate"].ReviewBatch
	if err := e.ApproveBy(1, tech.ID, "technical-approval", "", NodeExpectation{NodeID: "technical-approval", Status: "waiting_approval", Attempt: 1, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}}); err != nil {
		t.Fatal(err)
	}
	sources["technical"] = waitConfiguredBundle(t, e, tech, "")
	return e, sources
}

func buildConfiguredBundle(t *testing.T) (*Engine, map[string]domain.Run) {
	t.Helper()
	e, sources := configuredBundleSources(t)
	w := configuredBundleDefinition(t, "development", sources)
	for i := range w.Nodes {
		n := &w.Nodes[i]
		if n.ID != "development-stage" {
			continue
		}
		n.Type, n.AgentID, n.ScriptLanguage = "script", "", "python"
		n.Script = `import pathlib,json,os
r=pathlib.Path('.loopforge-delivery');(r/'draft').mkdir(parents=True,exist_ok=True);p=pathlib.Path('app');(p/'src').mkdir(parents=True,exist_ok=True);(p/'assets').mkdir(exist_ok=True)
(p/'src/index.html').write_text('<!doctype html><h1>BUILD-CHECK</h1>')
(p/'assets/data.bin').write_bytes(bytes([0,255,13,42])*10000)
(p/'build.py').write_text("from pathlib import Path\nimport shutil\nPath('dist').mkdir(exist_ok=True)\nshutil.copyfile('src/index.html','dist/index.html')\nprint('REAL-BUILD')\n")
(p/'test.py').write_text("from pathlib import Path\nassert 'BUILD-CHECK' in Path('dist/index.html').read_text()\nprint('REAL-TEST')\n")
(p/'run.sh').write_text('#!/bin/sh\necho workspace\n');(p/'run.sh').chmod(0o751)
d=json.loads((r/'current.json').read_bytes());d.update(scopeChangeRequired=False,status='passed',summary='配置化真实构建',nacosConfig={'files':[],'notes':'无需Nacos'})
(r/'draft/development.json').write_text(json.dumps(d,ensure_ascii=False))`
	}
	run := waitConfiguredBundle(t, e, startConfiguredBundle(t, e, w, sources["product"].ExecutionContext), "")
	if len(run.ExecutionContext.WorkflowInputs) != 2 {
		t.Fatal("declared inputs not frozen", run.ExecutionContext.WorkflowInputs)
	}
	var manifest map[string]any
	for _, a := range run.Artifacts {
		if a.NodeID != "package-test" {
			continue
		}
		_, stream, err := e.repo.OpenArtifactContent(t.Context(), run.ID, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(stream)
		stream.Close()
		if err != nil || int64(len(body)) != a.Size || sha256Hex(body) != a.SHA256 {
			t.Fatal("persisted package mismatch", a.Name, err)
		}
		if a.Name == "test-packages" {
			if !bytes.Contains(body, []byte("REAL-BUILD")) || !bytes.Contains(body, []byte("REAL-TEST")) {
				t.Fatal("real build or test did not run", string(body))
			}
		}
		if a.Name == "release-manifest" {
			if err := json.Unmarshal(body, &manifest); err != nil {
				t.Fatal(err)
			}
		}
	}
	if manifest == nil {
		t.Fatal("missing formal release manifest")
	}
	foundBinary, foundExecutable := false, false
	for _, value := range manifest["files"].([]any) {
		row := value.(map[string]any)
		if row["path"] == "app/assets/data.bin" {
			foundBinary = row["sha256"] == sha256Hex(bytes.Repeat([]byte{0, 255, 13, 42}, 10000))
		}
		if row["path"] == "app/run.sh" {
			foundExecutable = row["mode"] == float64(0751)
		}
	}
	if !foundBinary || !foundExecutable {
		t.Fatal("binary bytes or executable mode missing", manifest)
	}
	sources["build"] = run
	return e, sources
}

func TestConfiguredBundleBuildUsesFrozenOriginalsAndRealPackage(t *testing.T) {
	buildConfiguredBundle(t)
}

func TestConfiguredBundleDeliveryDocumentsHaveDistinctMounts(t *testing.T) {
	w, err := repo.ReleasedDualRepoWorkflow("generic-dualrepo-delivery")
	if err != nil {
		t.Fatal(err)
	}
	for _, flow := range []domain.WorkflowDefinition{w, domain.WorkspaceWorkflow(w)} {
		run := domain.Run{ID: "transport-documents", WorkflowSnapshot: flow}
		paths := map[string]string{}
		for _, node := range flow.Nodes {
			for _, output := range node.ArtifactOutputs {
				artifact := newArtifact(run.ID, node.ID, 1, output.Name, output.Path, output.MediaType, []byte(output.Name))
				path := artifactInputRelPath(run, artifact)
				if previous, exists := paths[path]; exists {
					t.Fatalf("documents %s and %s share transport path %s", previous, output.Name, path)
				}
				paths[path] = output.Name
			}
		}
		if len(paths) < 7 {
			t.Fatal("delivery fixture omitted document outputs")
		}
	}
}

// Use a Linux test process for the unchanged template's /proc-based live
// process identity checks; this is a template requirement, not an engine one.
func TestConfiguredBundleFinalDeliveryPersistsAndRestores(t *testing.T) {
	if runtime.GOOS != "linux" && os.Getenv("LOOPFORGE_TEST_CONFIGURED_IMAGE") == "" {
		t.Skip("select a Linux Docker sandbox with LOOPFORGE_TEST_CONFIGURED_IMAGE")
	}
	e, sources := buildConfiguredBundle(t)
	runtimeScript, err := os.ReadFile("testdata/workspace_runtime_fixture.py")
	if err != nil {
		t.Fatal(err)
	}
	qa := configuredBundleDefinition(t, "testing", sources)
	for i := range qa.Nodes {
		n := &qa.Nodes[i]
		if n.ID != "qa-execute" {
			continue
		}
		n.Type, n.AgentID, n.ScriptLanguage = "script", "", "python"
		n.Script = `import pathlib,json,runpy
r=pathlib.Path('.loopforge-delivery')
restore=r/'restore-runtime.py';restore.write_text(` + strconv.Quote(string(runtimeScript)) + `)
runpy.run_path(str(restore))
c=json.loads((r/'qa-checkout.json').read_bytes());v=json.loads((r/'acceptance-runtime.json').read_bytes())
report={k:c[k] for k in ('qaId','flowId','baseId','planDigest','roundId','commits','deliveryMode','sourceDigest')}
report.update(status='passed',defects=[],packageHashes=v['packageHashes'],cases=[{'caseId':'C1','status':'passed','evidence':'真实制品HTTP返回BUILD-CHECK'}],checks=[{'serviceId':'web','exitCode':0,'command':'真实HTTP读取已测包'}])
(r/'qa-evidence.json').write_text(json.dumps(report,ensure_ascii=False))`
	}
	qaRun := waitConfiguredBundle(t, e, startConfiguredBundle(t, e, qa, sources["product"].ExecutionContext), "")
	sources["qa"] = qaRun
	delivery := configuredBundleDefinition(t, "delivery", sources)
	completed := startConfiguredBundle(t, e, delivery, sources["product"].ExecutionContext)
	completed = waitConfiguredBundle(t, e, completed, "product-acceptance")
	workspace := e.RunWorkspace(completed.ID)
	for _, run := range []domain.Run{qaRun, completed} {
		for _, artifact := range run.Artifacts {
			if artifact.Name != "acceptance-runtime" {
				continue
			}
			_, reader, err := e.repo.OpenArtifactContent(t.Context(), run.ID, artifact.ID)
			if err != nil {
				t.Fatal(err)
			}
			var state struct{ Processes []struct{ PID int } }
			err = json.NewDecoder(reader).Decode(&state)
			reader.Close()
			if err != nil {
				t.Fatal(err)
			}
			for _, process := range state.Processes {
				pid := process.PID
				if runtime.GOOS != "linux" {
					// Linux PIDs belong to the Docker sandbox. Its normal cleanup
					// removes them; never signal a same-numbered host process.
					continue
				}
				t.Cleanup(func() {
					if p, err := os.FindProcess(pid); err == nil {
						_ = p.Kill()
					}
				})
			}
		}
	}
	if _, err := os.Stat(filepath.Join(workspace, "app/src/index.html")); err != nil {
		t.Fatal("acceptance did not restore actual source", err)
	}
	batch := completed.Nodes["acceptance-ready"].ReviewBatch
	if err := e.ApproveBy(1, completed.ID, "product-acceptance", "", NodeExpectation{NodeID: "product-acceptance", Status: "waiting_approval", Attempt: 1, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}}); err != nil {
		t.Fatal(err)
	}
	completed = waitConfiguredBundle(t, e, completed, "")
	if len(completed.ExecutionContext.WorkflowInputs) != 5 || completed.ExecutionContext.WorkflowInputs[4].RunID != qaRun.ID {
		t.Fatal("delivery did not use its frozen independent QA")
	}
	download := t.TempDir()
	count := 0
	for _, artifact := range completed.Artifacts {
		if artifact.NodeID != "delivery" {
			continue
		}
		_, reader, err := e.repo.OpenArtifactContent(t.Context(), completed.ID, artifact.ID)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(reader)
		reader.Close()
		if err != nil || int64(len(body)) != artifact.Size || sha256Hex(body) != artifact.SHA256 {
			t.Fatal("download bytes changed", artifact.Name, err)
		}
		if artifact.Name == "release-manifest" || artifact.Name == "restore-workspace" || len(artifact.Name) >= len("release-part-") && artifact.Name[:len("release-part-")] == "release-part-" {
			if err := os.WriteFile(filepath.Join(download, filepath.Base(artifact.Path)), body, 0600); err != nil {
				t.Fatal(err)
			}
			count++
		}
	}
	if count < 3 {
		t.Fatal("final release omitted durable download files", count)
	}
	target := filepath.Join(t.TempDir(), "restored")
	cmd := exec.Command("python3", filepath.Join(download, "restore.py"), target)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal("downloaded release cannot restore", err, string(out))
	}
	if body, err := os.ReadFile(filepath.Join(target, "app/assets/data.bin")); err != nil || !bytes.Equal(body, bytes.Repeat([]byte{0, 255, 13, 42}, 10000)) {
		t.Fatal("restored binary mismatch", err)
	}
	if stat, err := os.Stat(filepath.Join(target, "app/run.sh")); err != nil || stat.Mode().Perm() != 0751 {
		t.Fatal("restored mode mismatch", err)
	}
	for _, invalid := range []string{"missing-output", "wrong-digest", "orphan-parent", "orphan-step"} {
		t.Run(invalid, func(t *testing.T) {
			w := configuredBundleDefinition(t, "delivery", sources)
			ec := sources["product"].ExecutionContext
			switch invalid {
			case "missing-output":
				w.Inputs[3].Artifacts[0].Name = "missing-output"
			case "wrong-digest":
				var artifact domain.Artifact
				for _, a := range sources["build"].Artifacts {
					if a.Name == "test-packages" {
						artifact = a
					}
				}
				if artifact.ID == "" {
					t.Fatal("test package missing before corruption")
				}
				if err := e.repo.DB.Table("run_artifacts").Where("id = ?", artifact.ID).Update("sha256", strings.Repeat("0", 64)).Error; err != nil {
					t.Fatal(err)
				}
				defer e.repo.DB.Table("run_artifacts").Where("id = ?", artifact.ID).Update("sha256", artifact.SHA256)
			default:
				orphan := qaRun
				orphan.ID, orphan.Artifacts = "orphan-qa-"+invalid, nil
				orphan.ExecutionContext.ParentNodeID = "old-step"
				if invalid == "orphan-parent" {
					orphan.ExecutionContext.ParentRunID = "deleted-parent"
				}
				if err := e.repo.PutRun(orphan); err != nil {
					t.Fatal(err)
				}
				ec.InputRunIDs = map[string]string{"qa": orphan.ID}
			}
			before := len(e.repo.Runs())
			if _, err := e.resolveWorkflowInputs(t.Context(), w, ec); err == nil {
				t.Fatal("invalid source was admitted")
			}
			if len(e.repo.Runs()) != before {
				t.Fatal("rejected input created a run")
			}
			retained, ok := e.repo.RunProgress(qaRun.ID)
			if !ok || retained.Revision != qaRun.Revision || retained.Status != "succeeded" || len(retained.Artifacts) != len(qaRun.Artifacts) {
				t.Fatal("rejection changed the real QA source")
			}
		})
	}
}
