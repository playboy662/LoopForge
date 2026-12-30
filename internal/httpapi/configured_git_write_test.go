package httpapi

import (
	"testing"

	"agentflow/internal/domain"
)

func TestConfiguredGitWriteSavedPublishedAndCopiedHTTP(t *testing.T) {
	f := cvBNewPrivateHTTPFixture(t)
	ref := domain.WorkflowArtifactRef{NodeID: "describe", Name: "scope"}
	w := domain.WorkflowDefinition{ID: "custom-git-config", Name: "自定义Git配置", ProjectID: "platform", SandboxProfileID: privateHTTPNativeSandbox(t, f.s, "platform"), Nodes: []domain.WorkflowNode{
		{ID: "describe", Type: "script", Script: "true", ArtifactOutputs: []domain.ArtifactContract{{Name: "scope", Path: "scope.json", MediaType: "application/json", Required: true}}},
		{ID: "check", Type: "script", Script: "true"},
		{ID: "confirm", Type: "approval", ReviewSource: "check", ReviewDocuments: []domain.WorkflowArtifactRef{ref}, RequireApprovers: true, Approvers: &domain.NodeApprovers{UserIDs: []int64{f.user.ID}}},
		{ID: "write", Type: "script", Script: "true", GitWrite: &domain.WorkflowGitWrite{Target: "work", Scope: ref}},
	}, Edges: []domain.WorkflowEdge{{Source: "describe", Target: "check"}, {Source: "check", Target: "confirm"}, {Source: "confirm", Target: "write"}}}
	requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "PUT", "/api/workflows", w, 200)
	requestJSONAuthed[map[string]any](t, f.h, f.user, "POST", "/api/workflows/"+w.ID+"/publish", nil, 200)
	saved := requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "GET", "/api/workflows/"+w.ID, nil, 200)
	if saved.Nodes[3].GitWrite == nil || *saved.Nodes[3].GitWrite != *w.Nodes[3].GitWrite {
		t.Fatal("Git configuration lost on save or publish")
	}
	other := domain.Project{ID: "git-config-copy", Name: "另一项目", OwnerID: f.user.ID}
	if err := f.s.PutProject(other); err != nil {
		t.Fatal(err)
	}
	copy := requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "POST", "/api/workflows/"+w.ID+"/clone", map[string]string{"id": "custom-git-copy", "name": "复制配置", "projectId": other.ID}, 201)
	if copy.Nodes[3].GitWrite == nil || *copy.Nodes[3].GitWrite != *w.Nodes[3].GitWrite || !copy.Disabled || copy.Nodes[2].Approvers != nil {
		t.Fatal("copy lost configuration or retained approval authorization")
	}
	copy.Nodes[3].GitWrite.Target = "base"
	requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, "PUT", "/api/workflows", copy, 200)
	source, _ := f.s.Workflow(w.ID)
	if source.Nodes[3].GitWrite.Target != "work" {
		t.Fatal("copy mutation changed source")
	}
}
