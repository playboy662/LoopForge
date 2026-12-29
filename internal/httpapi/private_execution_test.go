package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
	"encoding/json"
	"path/filepath"
	"testing"
)

// Only compatibility tests use this to construct pre-policy records. Normal
// success fixtures go through repository validation and real catalog copies.
func putHistoricalHTTPPayload(s *repo.Store, table, id, name string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	values := map[string]any{"id": id, "payload": raw}
	if table == "issues" {
		values["title"] = name
	} else {
		values["name"] = name
	}
	return s.DB.Table(table).Create(values).Error
}

func cvBNewPrivateHTTPFixture(t *testing.T) cvBHTTPFixture {
	t.Helper()
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "cvb-coverage-session-secret")
	s, err := openPrivateHTTPTestStore()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	user, _ := s.User(1)
	e := engine.New(s, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces")))
	return cvBHTTPFixture{h: New(s, e, tracker.NewService(), "", ""), s: s, e: e, user: user}
}

// Execution fixtures explicitly opt into project-owned assets. OpenTest keeps
// its shared originals for authorization, copying and historical tests.
func openPrivateHTTPTestStore() (*repo.Store, error) {
	s, err := repo.OpenTest()
	if err != nil {
		return nil, err
	}
	if err = s.PutSandbox(domain.SandboxProfile{ID: repo.TestNativeSandboxID, Name: "Project execution sandbox", ProjectID: "platform", Driver: domain.SandboxDriverNative}); err != nil {
		s.Close()
		return nil, err
	}
	for _, r := range s.Rules() {
		if r.ProjectID == "platform" {
			r.Shared = false
			if err = s.PutRule(r); err != nil {
				s.Close()
				return nil, err
			}
		}
	}
	for _, skill := range s.Skills() {
		if skill.ProjectID == "platform" {
			skill.Shared = false
			if err = s.PutSkill(skill); err != nil {
				s.Close()
				return nil, err
			}
		}
	}
	for _, id := range []string{"developer", "reviewer"} {
		r, _ := s.Agent(id)
		r.Shared = false
		if err = s.PutAgent(r); err != nil {
			s.Close()
			return nil, err
		}
	}
	return s, nil
}

func privateHTTPNativeSandbox(t *testing.T, s *repo.Store, projectID string) string {
	t.Helper()
	id := projectID + "-test-native"
	if err := s.PutSandbox(domain.SandboxProfile{ID: id, Name: "Project execution sandbox", ProjectID: projectID, Driver: domain.SandboxDriverNative}); err != nil {
		t.Fatal(err)
	}
	return id
}

// Copy and explicitly enable the test graph just as a project administrator
// does after reviewing its copied resources. Only this request's copies change.
func copyPrivateScheduleAsset(t *testing.T, s *repo.Store, kind, sourceID, projectID, targetID string) string {
	t.Helper()
	requestID := "test-copy-" + targetID
	_, err := s.CopyCatalog(repo.CatalogCopyRequest{ProjectID: projectID, RequestID: requestID, Items: []repo.CatalogCopyItem{{Kind: kind, ID: sourceID, TargetID: targetID}}}, func(string, bool) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	enableHTTPTestCopies(t, s, requestID, projectID)
	return targetID
}

func enableHTTPTestCopies(t *testing.T, s *repo.Store, requestID, projectID string) {
	t.Helper()
	enable := func(kind, id string, origin *domain.CatalogCopyOrigin, project string) {
		if origin != nil && origin.RequestID == requestID && project == projectID {
			var err error
			switch kind {
			case "agents":
				_, err = s.SetAgentDisabled(id, false)
			case "workflows":
				_, err = s.SetWorkflowDisabled(id, false)
			default:
				err = s.SetAssetDisabled(kind, id, projectID, "", 0, false)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, x := range s.Sandboxes() {
		enable("sandboxes", x.ID, x.CopyOrigin, x.ProjectID)
	}
	for _, x := range s.Rules() {
		enable("rules", x.ID, x.CopyOrigin, x.ProjectID)
	}
	for _, x := range s.Skills() {
		enable("skills", x.ID, x.CopyOrigin, x.ProjectID)
	}
	for _, x := range s.Agents() {
		enable("agents", x.ID, x.CopyOrigin, x.ProjectID)
	}
	for _, x := range s.Workflows() {
		enable("workflows", x.ID, x.CopyOrigin, x.ProjectID)
	}
}
