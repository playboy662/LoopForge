package httpapi

import (
	"agentflow/internal/domain"
	"encoding/json"
	"net/http"
	"testing"
)

func TestMissingDefaultsAreNotReintroducedByProjectOrPlaybook(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	if err := s.DB.Exec("DELETE FROM generic_templates").Error; err != nil {
		t.Fatal(err)
	}
	owner, _ := s.UserByLoginName("demo-owner")
	p := requestJSONAuthed[domain.Project](t, h, owner, http.MethodPost, "/api/projects", map[string]any{"id": "no-templates", "name": "No templates", "key": "NOTEMPLATES", "ownerId": owner.ID}, http.StatusOK)
	if p.WorkflowID != "" {
		t.Fatalf("invented new-project default %q", p.WorkflowID)
	}
	p.WorkflowID = "requirement-development-production"
	raw, _ := json.Marshal(p)
	if err := s.DB.Table("projects").Where("id = ?", p.ID).Update("payload", raw).Error; err != nil {
		t.Fatal(err)
	}
	issue := requestJSONAuthed[domain.Issue](t, h, owner, http.MethodPost, "/api/issues", map[string]any{"projectId": p.ID, "title": "No implicit missing LOOP", "kind": "requirement"}, http.StatusOK)
	if issue.WorkflowID != "" {
		t.Fatalf("playbook resurrected missing default %q", issue.WorkflowID)
	}
}

func TestProjectDefaultNewSelectionRequiresPublishedPrivateWorkflow(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
	f := cvBNewPrivateHTTPFixture(t)
	p := domain.Project{ID: "default-selection", Name: "Default selection"}
	if err := f.s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{ID: "default-draft", Name: "Draft", ProjectID: p.ID, Status: "draft",
		SandboxProfileID: privateHTTPNativeSandbox(t, f.s, p.ID), Nodes: []domain.WorkflowNode{{ID: "approve", Type: "approval", Name: "Approve"}}}
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	p.WorkflowID = wf.ID
	requestJSON[map[string]string](t, f.h, http.MethodPut, "/api/projects", p, http.StatusBadRequest)
	if stored, _ := f.s.Project(p.ID); stored.WorkflowID != "" {
		t.Fatal("rejected draft changed the default")
	}
	// An old draft binding can still be retained and cleared without making
	// that draft newly selectable.
	if err := f.s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	p = requestJSON[domain.Project](t, f.h, http.MethodPut, "/api/projects", p, http.StatusOK)
	p.WorkflowID = ""
	p = requestJSON[domain.Project](t, f.h, http.MethodPut, "/api/projects", p, http.StatusOK)
	p.WorkflowID = wf.ID
	requestJSON[map[string]string](t, f.h, http.MethodPut, "/api/projects", p, http.StatusBadRequest)
	if _, err := f.s.PublishWorkflow(wf.ID); err != nil {
		t.Fatal(err)
	}
	p = requestJSON[domain.Project](t, f.h, http.MethodPut, "/api/projects", p, http.StatusOK)
	if p.WorkflowID != wf.ID || f.s.DefaultIssueWorkflow(p.ID, "local", "requirement") != wf.ID {
		t.Fatal("published default did not take effect")
	}
}
