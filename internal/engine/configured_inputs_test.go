package engine

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestConfiguredArtifactMetadataUsesOnlyMountedCurrentInputs(t *testing.T) {
	e, r := configuredReviewFixture(t, false)
	r.WorkflowSnapshot.Nodes = append(r.WorkflowSnapshot.Nodes, domain.WorkflowNode{ID: "unrelated", Type: "script"})
	r.Nodes["unrelated"] = &domain.NodeRun{NodeID: "unrelated", Status: "succeeded", Attempt: 1}
	r.Artifacts = append(r.Artifacts, newArtifact(r.ID, "unrelated", 1, "private", "internal/other.bin", "application/octet-stream", []byte("unrelated")))
	command := e.bindScriptContext(r, "check-by-script", "true")
	marker := "export AGENTFLOW_ARTIFACTS_JSON='"
	start := strings.Index(command, marker)
	if start < 0 {
		t.Fatal("missing mounted artifact manifest")
	}
	encoded := strings.SplitN(command[start+len(marker):], "'\n", 2)[0]
	var files []struct {
		ID, NodeID, Name, Path, SHA256 string
		Size                           int64
		Attempt                        int
	}
	if err := json.Unmarshal([]byte(encoded), &files); err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].NodeID != "draw-map" || files[0].ID != r.Artifacts[0].ID || files[0].SHA256 != r.Artifacts[0].SHA256 || files[0].Path != artifactInputRelPath(r, r.Artifacts[0]) {
		t.Fatal("manifest escaped mounted selection", files)
	}
}

func configuredInputFixture(t *testing.T) (*Engine, domain.Run, domain.WorkflowDefinition, domain.TelemetryContext) {
	t.Helper()
	e, _ := cvEEngine(t)
	e.executeRuns = false
	ec := domain.TelemetryContext{ProjectID: "platform", IssueID: "custom-input-issue", ResponsibleUserID: 1}
	if err := e.repo.PutIssue(domain.Issue{ID: ec.IssueID, ProjectID: ec.ProjectID, Title: "输入测试"}); err != nil {
		t.Fatal(err)
	}
	w := domain.WorkflowDefinition{ID: "producer-pipeline", Name: "任意来源", ProjectID: ec.ProjectID, Nodes: []domain.WorkflowNode{{ID: "make-binary", Type: "script", ArtifactOutputs: []domain.ArtifactContract{{Name: "opaque", Path: "results/data.bin", MediaType: "application/octet-stream", Required: true}}}}}
	r := domain.Run{ID: "source-input-run", Status: "succeeded", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: ec, Nodes: map[string]*domain.NodeRun{"make-binary": {NodeID: "make-binary", Status: "succeeded", Attempt: 1}}, Artifacts: []domain.Artifact{newArtifact("source-input-run", "make-binary", 1, "opaque", "results/data.bin", "application/octet-stream", bytes.Repeat([]byte{0, 255, 42}, 50000))}}
	if err := e.repo.PutRun(r); err != nil {
		t.Fatal(err)
	}
	r, _ = e.repo.RunProgress(r.ID)
	consumer := domain.WorkflowDefinition{ID: "consumer-pipeline", Name: "任意消费", ProjectID: ec.ProjectID, Inputs: []domain.WorkflowInput{{Name: "build", WorkflowID: w.ID, Artifacts: []domain.WorkflowInputArtifact{{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "make-binary", Name: "opaque"}, As: "package"}}}}}
	return e, r, consumer, ec
}

func TestConfiguredInputCopiesBinaryAtomicallyAndSurvivesSourceRemoval(t *testing.T) {
	e, source, w, ec := configuredInputFixture(t)
	bindings, err := e.resolveWorkflowInputs(t.Context(), w, ec)
	if err != nil {
		t.Fatal(err)
	}
	r := domain.Run{ID: "consumer-input-run", WorkflowID: w.ID, WorkflowSnapshot: w, Status: "succeeded", ExecutionContext: ec, Nodes: map[string]*domain.NodeRun{}}
	r.ExecutionContext.WorkflowInputs = bindings
	seedWorkflowInputs(&r)
	if err = e.repo.PutRun(r); err != nil {
		t.Fatal(err)
	}
	got, _ := e.repo.RunProgress(r.ID)
	if len(got.Artifacts) != 1 || got.Artifacts[0].Content != "" || got.Artifacts[0].BlobID == "" {
		t.Fatal("binary was hydrated or not copied", got.Artifacts)
	}
	if err = e.repo.DeleteRun(source.ID); err != nil {
		t.Fatal(err)
	}
	_, body, err := e.repo.OpenArtifactContent(t.Context(), r.ID, got.Artifacts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil || !bytes.Equal(data, bytes.Repeat([]byte{0, 255, 42}, 50000)) {
		t.Fatal("copied bytes changed", err)
	}
	_, selected, _ := selectArtifactInputs(w, domain.WorkflowNode{ID: "arbitrary-consumer"}, got)
	if len(selected) != 1 {
		t.Fatal("declared input not selected")
	}
}

func TestConfiguredInputRejectsAmbiguousChildAndModifiedSources(t *testing.T) {
	for _, scenario := range []string{"orphan-parent", "orphan-step", "duplicate", "missing", "changed-before-save", "body"} {
		t.Run(scenario, func(t *testing.T) {
			e, source, w, ec := configuredInputFixture(t)
			if scenario == "changed-before-save" {
				bindings, err := e.resolveWorkflowInputs(t.Context(), w, ec)
				if err != nil {
					t.Fatal(err)
				}
				source.Status = "failed"
				if err = e.repo.PutRun(source); err != nil {
					t.Fatal(err)
				}
				r := domain.Run{ID: "must-not-commit", Status: "running", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: ec}
				r.ExecutionContext.WorkflowInputs = bindings
				seedWorkflowInputs(&r)
				if err = e.repo.PutRun(r); err == nil {
					t.Fatal("changed source imported")
				}
				if e.repo.RunExists(r.ID) {
					t.Fatal("failed import left run")
				}
				var count int64
				e.repo.DB.Table("run_artifacts").Where("run_id = ?", r.ID).Count(&count)
				if count != 0 {
					t.Fatal("failed import left files")
				}
				return
			}
			switch scenario {
			case "orphan-parent":
				source.ExecutionContext.ParentRunID = "missing-parent"
				source.ExecutionContext.ParentNodeID = "call"
			case "orphan-step":
				source.ExecutionContext.ParentNodeID = "call"
			case "duplicate":
				duplicate, _ := e.repo.RunProgress(source.ID)
				duplicate.ID = "second-source"
				duplicate.Artifacts = nil
				if err := e.repo.PutRun(duplicate); err != nil {
					t.Fatal(err)
				}
			case "missing":
				source.Artifacts = nil
				if err := e.repo.DB.Table("run_artifacts").Where("run_id = ?", source.ID).Delete(map[string]any{}).Error; err != nil {
					t.Fatal(err)
				}
			case "body":
				if err := e.repo.DB.Table("run_artifacts").Where("run_id = ?", source.ID).Update("sha256", "incorrect").Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := e.repo.PutRun(source); err != nil {
				t.Fatal(err)
			}
			if _, err := e.resolveWorkflowInputs(t.Context(), w, ec); err == nil {
				t.Fatal("invalid source accepted")
			}
		})
	}
}

func TestConfiguredInputMatchesFrozenBuildNotLatestName(t *testing.T) {
	e, _, w, ec := configuredInputFixture(t)
	bindings, err := e.resolveWorkflowInputs(t.Context(), w, ec)
	if err != nil {
		t.Fatal(err)
	}
	matching := append([]domain.WorkflowInputBinding(nil), bindings...)
	if !matchingWorkflowInputs([]string{"build"}, bindings, matching) {
		t.Fatal("same immutable input rejected")
	}
	cleanup := append([]domain.WorkflowInputBinding(nil), bindings...)
	cleanup[0].Revision++
	if !matchingWorkflowInputs([]string{"build"}, bindings, cleanup) {
		t.Fatal("workspace cleanup changed the identity of immutable inputs")
	}
	for _, field := range []string{"attempt", "path", "sourceID", "digest", "review"} {
		changed := append([]domain.WorkflowInputBinding(nil), bindings...)
		changed[0].Files = append([]domain.WorkflowInputFile(nil), changed[0].Files...)
		switch field {
		case "attempt":
			changed[0].Files[0].Attempt++
		case "path":
			changed[0].Files[0].Path = "other.bin"
		case "sourceID":
			changed[0].Files[0].SourceID = "new-original"
		case "digest":
			changed[0].Files[0].SHA256 = strings.Repeat("0", 64)
		case "review":
			changed[0].ReviewDigest = "another-review"
		}
		if matchingWorkflowInputs([]string{"build"}, bindings, changed) {
			t.Fatalf("changed %s matched old input", field)
		}
	}
	matching[0].RunID = "other-build"
	if matchingWorkflowInputs([]string{"build"}, bindings, matching) {
		t.Fatal("different source matched by group name")
	}
	r := domain.Run{ID: "path-test", WorkflowSnapshot: w}
	a := domain.Artifact{NodeID: domain.WorkflowInputNode("build"), Name: "原件甲", MediaType: "text/plain"}
	b := a
	b.Name = "原件乙"
	if artifactInputRelPath(r, a) == artifactInputRelPath(r, b) {
		t.Fatal("Unicode aliases collapsed to the same file")
	}
}

func TestConfiguredInputsFollowExactParentAndRollbackEveryFile(t *testing.T) {
	e, source, w, ec := configuredInputFixture(t)
	source, _ = e.repo.RunState(source.ID)
	source.ID = "nested-source-run"
	parent := domain.Run{ID: "input-parent", Status: "running", WorkflowID: "parent", WorkflowSnapshot: domain.WorkflowDefinition{ID: "parent", Nodes: []domain.WorkflowNode{{ID: "source-step", Type: "sop", SOPWorkflowID: source.WorkflowID}, {ID: "consumer-step", Type: "sop", SOPWorkflowID: w.ID}}, Edges: []domain.WorkflowEdge{{Source: "source-step", Target: "consumer-step"}}}, ExecutionContext: ec, Nodes: map[string]*domain.NodeRun{"source-step": {NodeID: "source-step", Status: "succeeded", Attempt: 1, ChildRunID: source.ID}, "consumer-step": {NodeID: "consumer-step", Status: "running", Attempt: 1}}}
	if err := e.repo.PutRun(parent); err != nil {
		t.Fatal(err)
	}
	source.ExecutionContext.ParentRunID, source.ExecutionContext.ParentNodeID, source.ExecutionContext.WorkspaceRunID = parent.ID, "source-step", parent.ID
	if err := e.repo.PutRun(source); err != nil {
		t.Fatal(err)
	}
	ec.ParentRunID, ec.ParentNodeID, ec.WorkspaceRunID = parent.ID, "consumer-step", parent.ID
	bindings, err := e.resolveWorkflowInputs(t.Context(), w, ec)
	if err != nil {
		t.Fatal(err)
	}
	// The second file fails after the first binary's chunk copy was staged.
	missing := bindings[0].Files[0]
	missing.As = "missing"
	missing.SourceID = "removed-original"
	bindings[0].Files = append(bindings[0].Files, missing)
	r := domain.Run{ID: "atomic-input-target", Status: "failed", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: ec}
	r.ExecutionContext.WorkflowInputs = bindings
	seedWorkflowInputs(&r)
	if err = e.repo.PutRun(r); err == nil {
		t.Fatal("partial inputs committed")
	}
	for _, table := range []string{"runs", "run_artifacts", "run_artifact_blobs", "run_artifact_blob_chunks"} {
		var count int64
		column := "run_id"
		if table == "runs" {
			column = "id"
		}
		if err = e.repo.DB.Table(table).Where(column+" = ?", r.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("failed import residue", table, count, err)
		}
	}
	source.ExecutionContext.ParentNodeID = ""
	if err = e.repo.PutRun(source); err != nil {
		t.Fatal(err)
	}
	if _, err = e.resolveWorkflowInputs(t.Context(), w, ec); err == nil {
		t.Fatal("missing reciprocal source node accepted")
	}
}

func TestConfiguredInputsSelectUniqueQAMatchingExactBuild(t *testing.T) {
	e, _, w, ec := configuredInputFixture(t)
	build, err := e.resolveWorkflowInputs(t.Context(), w, ec)
	if err != nil {
		t.Fatal(err)
	}
	qa := domain.WorkflowDefinition{ID: "arbitrary-verification", Nodes: []domain.WorkflowNode{{ID: "check-anything", ArtifactOutputs: []domain.ArtifactContract{{Name: "verdict", Path: "check.json", MediaType: "application/json", Required: true}}}}}
	selected := domain.Run{ID: "matching-qa", Status: "succeeded", WorkflowID: qa.ID, WorkflowSnapshot: qa, ExecutionContext: ec, Nodes: map[string]*domain.NodeRun{"check-anything": {NodeID: "check-anything", Status: "succeeded", Attempt: 1}}, Artifacts: []domain.Artifact{newArtifact("matching-qa", "check-anything", 1, "verdict", "check.json", "application/json", []byte(`{"pass":true}`))}}
	selected.ExecutionContext.WorkflowInputs = build
	if err = e.repo.PutRun(selected); err != nil {
		t.Fatal(err)
	}
	other := selected
	other.ID = "different-build-qa"
	other.Artifacts = []domain.Artifact{newArtifact(other.ID, "check-anything", 1, "verdict", "check.json", "application/json", []byte(`{"pass":true}`))}
	other.ExecutionContext.WorkflowInputs = append([]domain.WorkflowInputBinding(nil), build...)
	other.ExecutionContext.WorkflowInputs[0].RunID = "another-build"
	if err = e.repo.PutRun(other); err != nil {
		t.Fatal(err)
	}
	w.Inputs = append(w.Inputs, domain.WorkflowInput{Name: "verification", WorkflowID: qa.ID, MatchInputs: []string{"build"}, Artifacts: []domain.WorkflowInputArtifact{{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "check-anything", Name: "verdict"}, As: "result"}}})
	bindings, err := e.resolveWorkflowInputs(t.Context(), w, ec)
	if err != nil || len(bindings) != 2 || bindings[1].RunID != selected.ID {
		t.Fatal("QA did not match exact selected build", bindings, err)
	}
	other.ExecutionContext.WorkflowInputs = build
	if err = e.repo.PutRun(other); err != nil {
		t.Fatal(err)
	}
	if _, err = e.resolveWorkflowInputs(t.Context(), w, ec); err == nil {
		t.Fatal("two matching successful QAs were silently selected")
	}
}

func TestConfiguredQAInputsPreserveOriginalPackageIdentity(t *testing.T) {
	e, source, w, ec := configuredInputFixture(t)
	origin := &domain.BuiltinOrigin{Bundle: "8ba523eb86a11542a65976077e0e7dac850d15ea753af5ae5614b199e92af35c", Source: "original-project-template"}
	source.WorkflowSnapshot.BuiltinOrigin = origin
	if err := e.repo.PutRun(source); err != nil {
		t.Fatal(err)
	}
	build, err := e.resolveWorkflowInputs(t.Context(), w, ec)
	if err != nil {
		t.Fatal(err)
	}
	qa := domain.WorkflowDefinition{ID: "project-verification", ProjectID: ec.ProjectID, BuiltinOrigin: origin, Nodes: []domain.WorkflowNode{{ID: "measure-release", Type: "script"}}}
	verified := domain.Run{ID: "original-source-qa", Status: "succeeded", WorkflowID: qa.ID, ExecutionContext: ec, Nodes: map[string]*domain.NodeRun{"measure-release": {NodeID: "measure-release", Status: "succeeded", Attempt: 1}}}
	verified.ExecutionContext.WorkflowInputs = build
	selection := domain.WorkflowInput{Name: "verified", WorkflowID: qa.ID, MatchInputs: []string{"build"}}
	for _, name := range []string{"build-reference", "measurements", "verdict", "package-reference"} {
		path := "handoff/" + name + ".json"
		qa.Nodes[0].ArtifactOutputs = append(qa.Nodes[0].ArtifactOutputs, domain.ArtifactContract{Name: name, Path: path, MediaType: "application/json", Required: true})
		selection.Artifacts = append(selection.Artifacts, domain.WorkflowInputArtifact{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: qa.Nodes[0].ID, Name: name}, As: name})
		verified.Artifacts = append(verified.Artifacts, newArtifact(verified.ID, qa.Nodes[0].ID, 1, name, path, "application/json", []byte(`{"source":"`+name+`"}`)))
	}
	verified.WorkflowSnapshot = qa
	if err := e.repo.PutRun(verified); err != nil {
		t.Fatal(err)
	}
	w.BuiltinOrigin = origin
	w.Inputs = append(w.Inputs, selection)
	bindings, err := e.resolveWorkflowInputs(t.Context(), w, ec)
	if err != nil || len(bindings) != 2 || len(bindings[1].Files) != 4 || bindings[1].RunID != verified.ID {
		t.Fatal("original provenance blocked configured handoff", bindings, err)
	}
	consumer := domain.Run{ID: "original-source-acceptance", WorkflowID: w.ID, WorkflowSnapshot: w, ExecutionContext: ec, Status: "succeeded", Nodes: map[string]*domain.NodeRun{}}
	consumer.ExecutionContext.WorkflowInputs = bindings
	seedWorkflowInputs(&consumer)
	if err := e.repo.PutRun(consumer); err != nil {
		t.Fatal(err)
	}
	stored, _ := e.repo.RunProgress(consumer.ID)
	if stored.WorkflowID != w.ID || stored.WorkflowSnapshot.BuiltinOrigin == nil || *stored.WorkflowSnapshot.BuiltinOrigin != *origin {
		t.Fatal("configuration rewrote project identity or provenance")
	}
	for _, file := range bindings[1].Files {
		_, reader, err := e.repo.OpenArtifactContent(t.Context(), consumer.ID, file.TargetID)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil || string(data) != `{"source":"`+file.Name+`"}` {
			t.Fatal("handoff bytes changed", err)
		}
	}
}

func TestConfiguredInputExplicitSelectionDoesNotBypassMatching(t *testing.T) {
	e, source, w, ec := configuredInputFixture(t)
	duplicate, _ := e.repo.RunState(source.ID)
	duplicate.ID = "alternate-original"
	duplicate.Artifacts = []domain.Artifact{newArtifact(duplicate.ID, "make-binary", 1, "opaque", "results/data.bin", "application/octet-stream", []byte{0, 1, 2})}
	if err := e.repo.PutRun(duplicate); err != nil {
		t.Fatal(err)
	}
	if _, err := e.resolveWorkflowInputs(t.Context(), w, ec); err == nil {
		t.Fatal("ambiguous originals automatically selected")
	}
	ec.InputRunIDs = map[string]string{"build": duplicate.ID}
	got, err := e.resolveWorkflowInputs(t.Context(), w, ec)
	if err != nil || len(got) != 1 || got[0].RunID != duplicate.ID {
		t.Fatal("explicit eligible original not selected", got, err)
	}
	for _, bad := range []map[string]string{{"unknown": duplicate.ID}, {"build": "absent-run"}} {
		ec.InputRunIDs = bad
		if _, err = e.resolveWorkflowInputs(t.Context(), w, ec); err == nil {
			t.Fatal("invalid selection accepted", bad)
		}
	}
	ec.InputRunIDs = map[string]string{"build": duplicate.ID}
	duplicate.ExecutionContext.IssueID = "another-issue"
	if err = e.repo.PutRun(duplicate); err != nil {
		t.Fatal(err)
	}
	if _, err = e.resolveWorkflowInputs(t.Context(), w, ec); err == nil {
		t.Fatal("explicit selection bypassed issue identity")
	}
	ec.ParentNodeID = "orphan"
	if _, err = e.resolveWorkflowInputs(t.Context(), w, ec); err == nil {
		t.Fatal("orphan consumer accepted")
	}
}
