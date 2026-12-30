package httpapi

import (
	"net/http"
	"reflect"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestConfiguredTemplateDraftKeepsPrivateRecipe(t *testing.T) {
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "template-admin")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "configured-template-test")
	h, s := newGenericTemplateServer(t)
	if err := s.PutUser(domain.User{LoginName: "template-admin"}); err != nil {
		t.Fatal(err)
	}
	admin, _ := s.UserByLoginName("template-admin")
	box := domain.SandboxProfile{ID: "template-owned-recipe", Name: "Recipe", Driver: domain.SandboxDriverNative, Disabled: true}
	w := domain.WorkflowDefinition{ID: "configured-template", Name: "Custom flow", Disabled: true, Status: "draft", Revision: 2, Version: 1, SandboxProfileID: box.ID, BuiltinOrigin: &domain.BuiltinOrigin{Bundle: "previous-release", Source: "previous-template"}, Nodes: []domain.WorkflowNode{{ID: "step", Type: "script", ScriptLanguage: "shell", Script: "true"}}}
	if err := s.PutGenericTemplate(repo.GenericTemplate{Workflow: w, Sandboxes: []domain.SandboxProfile{box}}); err != nil {
		t.Fatal(err)
	}
	producer := domain.WorkflowDefinition{ID: "another-disabled-template", Name: "Source", Generic: true, Disabled: true, Status: "draft", Nodes: []domain.WorkflowNode{{ID: "emit", Type: "script", Script: "true", ArtifactOutputs: []domain.ArtifactContract{{Name: "record", Path: "record.json"}}}}}
	if err := s.PutGenericTemplate(repo.GenericTemplate{Workflow: producer}); err != nil {
		t.Fatal(err)
	}
	w, _ = s.Workflow(w.ID)
	w.RepositoryPolicy, w.Description = "optional", "edited config"
	w.Inputs = []domain.WorkflowInput{{Name: "approved-data", WorkflowID: producer.ID, Artifacts: []domain.WorkflowInputArtifact{{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "emit", Name: "record"}, As: "record.json"}}}}
	saved := requestJSONAuthed[domain.WorkflowDefinition](t, h, admin, http.MethodPut, "/api/workflows", w, 200)
	if !saved.Disabled || saved.Status != "draft" || saved.Revision != 3 || !reflect.DeepEqual(saved.BuiltinOrigin, w.BuiltinOrigin) || saved.SandboxProfileID != box.ID {
		t.Fatalf("template identity or state changed: %+v", saved)
	}
	if _, exists := s.Sandbox(box.ID); exists {
		t.Fatal("editing installed a shared or physical sandbox")
	}
	if err := s.ValidateConfiguredWorkflowReady(saved); err == nil {
		t.Fatal("draft input declaration made disabled dependencies runnable")
	}
	requestJSONAuthed[map[string]any](t, h, admin, http.MethodPut, "/api/workflows", w, 409)
	w = saved
	w.SandboxProfileID = "another-uninstalled-recipe"
	requestJSONAuthed[map[string]any](t, h, admin, http.MethodPut, "/api/workflows", w, 400)
	w = saved
	w.Status = "published"
	requestJSONAuthed[map[string]any](t, h, admin, http.MethodPut, "/api/workflows", w, 400)
	w = saved
	w.ID, w.Generic, w.ProjectID, w.Revision = "project-spoof", false, "alpha", 0
	requestJSONAuthed[map[string]any](t, h, admin, http.MethodPut, "/api/workflows", w, 400)
	if err := s.PutUser(domain.User{LoginName: "ordinary-template-reader"}); err != nil {
		t.Fatal(err)
	}
	reader, _ := s.UserByLoginName("ordinary-template-reader")
	requestJSONAuthed[map[string]any](t, h, reader, http.MethodPut, "/api/workflows", saved, 409)
}
