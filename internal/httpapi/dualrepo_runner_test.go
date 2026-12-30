package httpapi

import (
	"net/http"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestSevenGraphsEnableThroughHTTPFollowingProject(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, s := newGenericTemplateServer(t)
	owner, _ := s.UserByLoginName("demo-owner")
	if err := s.InstallDualRepoTemplates(); err != nil {
		t.Fatal(err)
	}
	root := requestJSONAuthed[domain.WorkflowDefinition](t, h, owner, http.MethodPost,
		"/api/workflows/generic-dualrepo-full/clone", map[string]string{"id": "follow-http", "name": "跟随项目", "projectId": "alpha"}, 201)
	if err := s.SetProjectRunnerPreference(owner.ID, root.ProjectID, "", domain.RunnerSelectionModeAuto); err != nil {
		t.Fatal(err)
	}
	// Bind the required private resources and all four human approvals; leave
	// every machine selector empty and the project without repository bindings.
	for _, role := range s.Agents() {
		if role.ProjectID != root.ProjectID {
			continue
		}
		role.ExecutorID, role.Model = "codex", "test-model"
		if err := s.PutAgent(role); err != nil {
			t.Fatal(err)
		}
		requestJSONAuthed[map[string]any](t, h, owner, http.MethodPost, "/api/agents/"+role.ID+"/enabled", map[string]bool{"enabled": true}, 200)
	}
	assets := map[string][]string{}
	for _, rule := range s.Rules() {
		if rule.ProjectID == root.ProjectID {
			assets["rules"] = append(assets["rules"], rule.ID)
		}
	}
	for _, skill := range s.Skills() {
		if skill.ProjectID == root.ProjectID {
			assets["skills"] = append(assets["skills"], skill.ID)
		}
	}
	for _, box := range s.Sandboxes() {
		if box.ProjectID == root.ProjectID {
			assets["sandboxes"] = append(assets["sandboxes"], box.ID)
		}
	}
	for kind, ids := range assets {
		for _, id := range ids {
			requestJSONAuthed[map[string]any](t, h, owner, http.MethodPost, "/api/"+kind+"/"+id+"/enabled", map[string]bool{"enabled": true}, 200)
		}
	}
	var children []string
	for _, w := range s.Workflows() {
		if !repo.IsDualRepo(w) || w.ProjectID != root.ProjectID {
			continue
		}
		for i := range w.Nodes {
			w.Nodes[i].ExecutionRunnerID = ""
			if w.Nodes[i].Type == "approval" {
				w.Nodes[i].Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleOwner}}
			}
		}
		requestJSONAuthed[domain.WorkflowDefinition](t, h, owner, http.MethodPut, "/api/workflows", w, 200)
		requestJSONAuthed[map[string]any](t, h, owner, http.MethodPost, "/api/workflows/"+w.ID+"/publish", nil, 200)
		if w.ID != root.ID {
			children = append(children, w.ID)
		}
	}
	if len(children) != 6 {
		t.Fatalf("expected six child graphs, got %d", len(children))
	}
	for _, id := range append(children, root.ID) {
		requestJSONAuthed[map[string]any](t, h, owner, http.MethodPost, "/api/workflows/"+id+"/enabled", map[string]bool{"enabled": true}, 200)
		stored := requestJSONAuthed[domain.WorkflowDefinition](t, h, owner, http.MethodGet, "/api/workflows/"+id, nil, 200)
		if stored.Disabled {
			t.Fatal("enable was not persisted", id)
		}
	}
	if len(s.Runs()) != 0 {
		t.Fatal("enabling configuration started execution")
	}
}
