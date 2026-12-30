package engine

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"encoding/json"
	"testing"
)

// Compatibility fixtures bypass new-binding validation only to model records
// saved before the project-private policy. New success cases use normal saves.
func putHistoricalEnginePayload(t *testing.T, s *repo.Store, table, id, name string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Table(table).Create(map[string]any{"id": id, "name": name, "payload": raw}).Error; err != nil {
		t.Fatal(err)
	}
}

func privateNativeTestSandbox(t *testing.T, s *repo.Store, projectID string) string {
	t.Helper()
	id := projectID + "-test-native"
	if err := s.PutSandbox(domain.SandboxProfile{ID: id, Name: "Project test sandbox", ProjectID: projectID, Driver: domain.SandboxDriverNative}); err != nil {
		t.Fatal(err)
	}
	return id
}

// Execution tests opt into a project-owned fixture. OpenTest keeps its shared
// catalog unchanged for tests of copying, authorization and historical data.
func openPrivateExecutionTestStore() (*repo.Store, error) {
	s, err := repo.OpenTest()
	if err != nil {
		return nil, err
	}
	if err := s.PutSandbox(domain.SandboxProfile{ID: repo.TestNativeSandboxID, Name: "Project execution sandbox", ProjectID: "platform", Driver: domain.SandboxDriverNative}); err != nil {
		s.Close()
		return nil, err
	}
	for _, rule := range s.Rules() {
		if rule.ProjectID == "platform" {
			rule.Shared = false
			if err := s.PutRule(rule); err != nil {
				s.Close()
				return nil, err
			}
		}
	}
	for _, skill := range s.Skills() {
		if skill.ProjectID == "platform" {
			skill.Shared = false
			if err := s.PutSkill(skill); err != nil {
				s.Close()
				return nil, err
			}
		}
	}
	for _, id := range []string{"developer", "reviewer"} {
		role, _ := s.Agent(id)
		role.Shared = false
		if err := s.PutAgent(role); err != nil {
			s.Close()
			return nil, err
		}
	}
	return s, nil
}
