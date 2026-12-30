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

func TestQuickSetupDefaultPayloadWithHistoricalChains(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
	for _, kind := range []string{"legacy", "playbook"} {
		for _, clear := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: "-change", true: "-clear"}[clear], func(t *testing.T) {
				f := cvBNewPrivateHTTPFixture(t)
				p := domain.Project{ID: "quick-default", Name: "Quick default"}
				if err := f.s.PutProject(p); err != nil {
					t.Fatal(err)
				}
				for _, id := range []string{"quick-live", "other-live"} {
					wf := domain.WorkflowDefinition{ID: id, Name: id, ProjectID: p.ID, Status: "published",
						SandboxProfileID: privateHTTPNativeSandbox(t, f.s, p.ID), Nodes: []domain.WorkflowNode{{ID: "approve", Type: "approval", Name: "Approve"}}}
					if err := f.s.PutWorkflow(wf); err != nil {
						t.Fatal(err)
					}
				}
				p.WorkflowID = "generic-full-delivery"
				first := domain.IssueSOPBinding{ID: "first", WorkflowID: p.WorkflowID, Order: 1}
				other := domain.SOPPlaybook{ID: "other", Name: "Other", Bindings: []domain.IssueSOPBinding{{ID: "other-first", WorkflowID: "other-live", Order: 1}}}
				if kind == "legacy" {
					p.SOPBindings = []domain.IssueSOPBinding{first}
				} else {
					p.SOPPlaybooks = []domain.SOPPlaybook{{ID: "default", Name: "Default", Default: true, Bindings: []domain.IssueSOPBinding{first}}, other}
				}
				raw, _ := json.Marshal(p)
				if err := f.s.DB.Table("projects").Where("id = ?", p.ID).Update("payload", raw).Error; err != nil {
					t.Fatal(err)
				}
				p.WorkflowID = "quick-live"
				if clear {
					p.WorkflowID = ""
				}
				if kind == "legacy" {
					p.SOPBindings[0].WorkflowID = p.WorkflowID
				} else {
					p.SOPPlaybooks[0].Bindings[0].WorkflowID = p.WorkflowID
				}
				saved := requestJSON[domain.Project](t, f.h, http.MethodPut, "/api/projects", p, http.StatusOK)
				if saved.WorkflowID != p.WorkflowID {
					t.Fatalf("saved default = %q; wanted %q", saved.WorkflowID, p.WorkflowID)
				}
				stored, _ := f.s.Project(p.ID)
				if stored.WorkflowID != p.WorkflowID {
					t.Fatal("response disagrees with stored default")
				}
				if kind == "playbook" {
					before, _ := json.Marshal(other)
					after, _ := json.Marshal(saved.SOPPlaybooks[1])
					if string(before) != string(after) {
						t.Fatal("non-default playbook changed")
					}
				}
			})
		}
	}
}

func TestQuickSetupMemberCannotChangeDefault(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	f := cvBNewPrivateHTTPFixture(t)
	if err := f.s.PutUser(domain.User{LoginName: "quick-member"}); err != nil {
		t.Fatal(err)
	}
	member, _ := f.s.UserByLoginName("quick-member")
	p := domain.Project{ID: "quick-member-project", Name: "Quick member", OwnerID: f.user.ID, Members: []domain.ProjectMember{{UserID: member.ID}}}
	if err := f.s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	p.WorkflowID = "some-new-choice"
	requestJSONAuthed[map[string]string](t, f.h, member, http.MethodPut, "/api/projects", p, http.StatusForbidden)
	stored, _ := f.s.Project(p.ID)
	if stored.WorkflowID != "" {
		t.Fatal("member changed default without permission")
	}
}

func TestProjectSelectionDoesNotInferChildWorkflowsFromAnID(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
	f := cvBNewPrivateHTTPFixture(t)
	p := domain.Project{ID: "configured-default", Name: "Configured default"}
	if err := f.s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	// A user-defined graph may have any available ID. Only its explicit node
	// references are dependencies; saving the project must not install stages.
	wf := domain.WorkflowDefinition{ID: "generic-full-delivery", Name: "Customer signoff", ProjectID: p.ID, Status: "published",
		SandboxProfileID: privateHTTPNativeSandbox(t, f.s, p.ID), Nodes: []domain.WorkflowNode{{ID: "signoff", Type: "approval", Name: "Customer signoff"}}}
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	before := len(f.s.Workflows())
	p.WorkflowID = wf.ID
	saved := requestJSON[domain.Project](t, f.h, http.MethodPut, "/api/projects", p, http.StatusOK)
	if saved.WorkflowID != wf.ID || len(f.s.Workflows()) != before {
		t.Fatal("saving the project changed its configured workflow or installed implicit children")
	}
}
