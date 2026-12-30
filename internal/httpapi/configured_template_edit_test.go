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
	if err := s.PutGenericTemplate(repo.GenericTemplate{Workflow: w}); err != nil {
		t.Fatal(err)
	}
	// Reproduce old installed templates: no embedded or physical recipe.
	w, _ = s.Workflow(w.ID)
	requestJSONAuthed[map[string]any](t, h, admin, http.MethodPut, "/api/workflows", w, 400)
	path := "/api/workflows/" + w.ID + "/template-sandbox"
	request := map[string]any{"revision": w.Revision, "sandbox": box}
	attached := requestJSONAuthed[domain.WorkflowDefinition](t, h, admin, http.MethodPut, path, request, 200)
	if attached.Revision != w.Revision+1 || !attached.Disabled || attached.Status != "draft" {
		t.Fatal("recipe edit changed execution state")
	}
	requestJSONAuthed[map[string]any](t, h, admin, http.MethodPut, path, request, 409)
	request["revision"] = attached.Revision
	unchanged := requestJSONAuthed[domain.WorkflowDefinition](t, h, admin, http.MethodPut, path, request, 200)
	if unchanged.Revision != attached.Revision {
		t.Fatal("identical recipe created another revision")
	}
	for _, bad := range []domain.SandboxProfile{{ID: box.ID, Driver: domain.SandboxDriverNative, Disabled: true, Shared: true}, {ID: box.ID, Driver: domain.SandboxDriverNative, Disabled: true, Privileged: true}, {ID: "foreign-recipe", Driver: domain.SandboxDriverNative, Disabled: true}} {
		requestJSONAuthed[map[string]any](t, h, admin, http.MethodPut, path, map[string]any{"revision": attached.Revision, "sandbox": bad}, 400)
	}
	producer := domain.WorkflowDefinition{ID: "another-disabled-template", Name: "Source", Generic: true, Disabled: true, Status: "draft", Nodes: []domain.WorkflowNode{{ID: "emit", Type: "script", Script: "true", ArtifactOutputs: []domain.ArtifactContract{{Name: "record", Path: "record.json"}}}}}
	if err := s.PutGenericTemplate(repo.GenericTemplate{Workflow: producer}); err != nil {
		t.Fatal(err)
	}
	w, _ = s.Workflow(w.ID)
	w.RepositoryPolicy, w.Description = "optional", "edited config"
	w.Inputs = []domain.WorkflowInput{{Name: "approved-data", WorkflowID: producer.ID, Artifacts: []domain.WorkflowInputArtifact{{WorkflowArtifactRef: domain.WorkflowArtifactRef{NodeID: "emit", Name: "record"}, As: "record.json"}}}}
	saved := requestJSONAuthed[domain.WorkflowDefinition](t, h, admin, http.MethodPut, "/api/workflows", w, 200)
	if !saved.Disabled || saved.Status != "draft" || saved.Revision != 4 || !reflect.DeepEqual(saved.BuiltinOrigin, w.BuiltinOrigin) || saved.SandboxProfileID != box.ID {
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
	requestJSONAuthed[map[string]any](t, h, reader, http.MethodGet, path, nil, 403)
	requestJSONAuthed[map[string]any](t, h, reader, http.MethodPut, path, request, 403)
}
