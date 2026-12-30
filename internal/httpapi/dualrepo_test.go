package httpapi

import (
	"agentflow/internal/domain"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDualRepoAdminInstallAndProjectCopy(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "example-admin")
	h, st := newGenericTemplateServer(t)
	if err := st.PutUser(domain.User{LoginName: "example-admin"}); err != nil {
		t.Fatal(err)
	}
	admin, _ := st.UserByLoginName("example-admin")
	requestJSONAuthed[map[string]any](t, h, admin, http.MethodPost, "/api/builtin-dualrepo/install", nil, http.StatusOK)
	wf, ok := st.Workflow("generic-dualrepo-full")
	if !ok || !wf.Generic {
		t.Fatal("seven real built-ins must be installed")
	}
	requestJSONAuthed[domain.WorkflowDefinition](t, h, admin, http.MethodPost, "/api/workflows/generic-dualrepo-full/clone", map[string]string{"id": "dual-copy", "name": "双仓", "projectId": "platform"}, http.StatusCreated)
}

func TestDualRepoInstallAndCloneAuthorization(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "example-admin")
	h, s := newGenericTemplateServer(t)
	for _, login := range []string{"example-admin", "outsider"} {
		if err := s.PutUser(domain.User{LoginName: login}); err != nil {
			t.Fatal(err)
		}
	}
	admin, _ := s.UserByLoginName("example-admin")
	outsider, _ := s.UserByLoginName("outsider")
	owner, _ := s.UserByLoginName("demo-owner")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/builtin-dualrepo/install", nil))
	if rec.Code != 401 && rec.Code != 403 {
		t.Fatalf("anonymous install: %d", rec.Code)
	}
	requestJSONAuthed[map[string]any](t, h, owner, http.MethodPost, "/api/builtin-dualrepo/install", nil, 403)
	if _, ok := s.Workflow("generic-dualrepo-full"); ok {
		t.Fatal("unauthorized install had effects")
	}
	requestJSONAuthed[map[string]any](t, h, admin, http.MethodPost, "/api/builtin-dualrepo/install", nil, 200)
	requestJSONAuthed[map[string]any](t, h, admin, http.MethodPost, "/api/builtin-dualrepo/install", nil, 200)
	body := map[string]string{"id": "owner-copy", "name": "交付", "projectId": "platform"}
	requestJSONAuthed[map[string]any](t, h, outsider, http.MethodPost, "/api/workflows/generic-dualrepo-full/clone", body, 403)
	copy := requestJSONAuthed[domain.WorkflowDefinition](t, h, owner, http.MethodPost, "/api/workflows/generic-dualrepo-full/clone", body, 201)
	if !copy.Disabled {
		t.Fatal("copy enabled before configuration")
	}
	requestJSONAuthed[map[string]any](t, h, owner, http.MethodPost, "/api/workflows/owner-copy/enabled", map[string]bool{"enabled": true}, 400)
	stored, _ := s.Workflow(copy.ID)
	if !stored.Disabled {
		t.Fatal("copy enabled before required reviewers were configured")
	}
	qa := requestJSONAuthed[domain.WorkflowDefinition](t, h, owner, http.MethodPost, "/api/workflows/generic-dualrepo-testing/clone", map[string]string{"id": "independent-qa", "name": "qa", "projectId": "platform"}, 201)
	if qa.ID == "" || !qa.Disabled || qa.Shared || qa.CopyOrigin == nil || qa.CopyOrigin.SourceID != "generic-dualrepo-testing" {
		t.Fatal("independent stage must reuse its private disabled graph copy")
	}
}
