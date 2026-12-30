package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestCatalogRepositoryAgentAndAssetBranches(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	for _, p := range []domain.Project{
		{ID: "cvb-cat", Key: "CVBC", Name: "CVB Catalog", OwnerID: f.user.ID},
		{ID: "cvb-other", Key: "CVBO", Name: "CVB Other", OwnerID: f.user.ID},
	} {
		if err := f.s.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	requests := []struct {
		method, path string
		body         any
		want         int
	}{
		{http.MethodDelete, "/api/repositories", nil, 400},
		{http.MethodPost, "/api/repositories", map[string]any{"projectId": "cvb-cat", "repoUrl": "https://bitbucket.org/nope/x"}, 200},
		{http.MethodPost, "/api/repositories", map[string]any{"projectId": "cvb-cat", "repoUrl": "https://git.example.com/a/one", "url": "https://git.example.com/a/two"}, 400},
		{http.MethodPost, "/api/repositories", map[string]any{"projectId": "missing", "name": "x", "gongfengProjectId": "a/x"}, 400},
		{http.MethodPost, "/api/repositories", map[string]any{"projectId": "cvb-cat", "name": "x", "gongfengProjectId": "a/x", "provider": "gitlab"}, 400},
		{http.MethodPost, "/api/repositories", map[string]any{"id": "cvb-repo", "projectId": "cvb-cat", "repoUrl": "https://git.example.com/a/x"}, 200},
		{http.MethodGet, "/api/repositories/cvb-repo", nil, 200},

		{http.MethodPut, "/api/agents", map[string]any{"id": "cvb-agent"}, 400},
		{http.MethodPut, "/api/agents", map[string]any{"id": "cvb-agent", "projectId": "missing"}, 404},
		{http.MethodPut, "/api/agents", map[string]any{"id": "cvb-agent", "projectId": "cvb-cat", "executorId": "bad"}, 400},
		{http.MethodPut, "/api/agents", map[string]any{"id": "cvb-agent", "name": "Agent", "projectId": "cvb-cat"}, 200},
		{http.MethodPut, "/api/agents", map[string]any{"id": "cvb-agent", "name": "Agent", "projectId": "cvb-other"}, 409},
		{http.MethodGet, "/api/agents?projectId=cvb-cat", nil, 200},
		{http.MethodGet, "/api/agents/cvb-agent/revisions", nil, 200},
		{http.MethodGet, "/api/agents/cvb-agent/revisions/missing", nil, 404},
		{http.MethodPost, "/api/agents/cvb-agent/clone", map[string]any{}, 400},
		{http.MethodPost, "/api/agents/cvb-agent/clone", map[string]any{"id": "clone", "name": "Clone", "projectId": "missing"}, 409},
		{http.MethodPost, "/api/agents/cvb-agent/clone", map[string]any{"id": "cvb-agent-clone", "name": "Clone", "projectId": "cvb-other"}, 201},
		{http.MethodPost, "/api/agents/cvb-agent-clone/enabled", map[string]bool{"enabled": false}, 200},
		{http.MethodDelete, "/api/agents/cvb-agent-clone", nil, 204},

		{http.MethodPut, "/api/rules", map[string]any{"id": "cvb-rule", "name": "Rule", "projectId": "missing"}, 404},
		{http.MethodPut, "/api/rules", map[string]any{"id": "cvb-rule", "name": "Rule", "projectId": "cvb-cat", "global": true, "workflowIds": []string{"missing"}}, 400},
		{http.MethodPut, "/api/rules", map[string]any{"id": "cvb-rule", "name": "Rule", "projectId": "cvb-cat"}, 200},
		{http.MethodGet, "/api/rules?projectId=cvb-cat", nil, 200},
		{http.MethodPut, "/api/skills", map[string]any{"id": "cvb-skill", "name": "Skill", "projectId": "missing"}, 404},
		{http.MethodPut, "/api/skills", map[string]any{"id": "cvb-skill", "name": "Skill", "projectId": "cvb-cat"}, 200},
		{http.MethodGet, "/api/skills?projectId=cvb-cat", nil, 200},

		{http.MethodPut, "/api/sandboxes", map[string]any{"id": "cvb-box-bad", "name": "Box", "projectId": "cvb-cat", "driver": "docker"}, 400},
		{http.MethodPut, "/api/sandboxes", map[string]any{"id": "cvb-box", "name": "Box", "projectId": "cvb-cat", "driver": "docker", "dockerfile": map[string]any{"content": "FROM scratch"}, "install": map[string]any{"script": "true"}}, 200},
		{http.MethodPut, "/api/sandboxes", map[string]any{"id": "cvb-native", "name": "Native", "projectId": "cvb-cat", "driver": "native", "install": map[string]any{"script": "true"}}, 200},
		{http.MethodGet, "/api/sandboxes?projectId=cvb-cat", nil, 200},
		{http.MethodPost, "/api/sandboxes/cvb-native/enabled", map[string]bool{"enabled": false}, 200},
		{http.MethodDelete, "/api/sandboxes?id=cvb-native", nil, 204},
	}
	for i, tc := range requests {
		rec := cvBRequest(t, f, tc.method, tc.path, tc.body, true)
		if rec.Code != tc.want {
			t.Errorf("%d %s %s = %d want %d: %s", i, tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}

	// Referenced/shared assets exercise delete guards and shared-reference checks.
	agent, _ := f.s.Agent("cvb-agent")
	agent.Rules = []string{"cvb-rule"}
	agent.Skills = []string{"cvb-skill"}
	rule, _ := f.s.Rule("cvb-rule")
	rule.Shared = true
	if err := f.s.PutRule(rule); err != nil {
		t.Fatal(err)
	}
	skill, _ := f.s.Skill("cvb-skill")
	skill.Shared = true
	if err := f.s.PutSkill(skill); err != nil {
		t.Fatal(err)
	}
	agent.Shared = true
	if err := f.s.PutAgent(agent); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/rules?id=cvb-rule", "/api/skills?id=cvb-skill"} {
		if rec := cvBRequest(t, f, http.MethodDelete, path, nil, true); rec.Code != 409 {
			t.Errorf("guarded delete %s = %d: %s", path, rec.Code, rec.Body.String())
		}
	}
	if rec := cvBRequest(t, f, http.MethodPut, "/api/rules", map[string]any{"id": "cvb-rule", "name": "Rule", "projectId": "cvb-cat", "shared": true}, true); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	if rec := cvBRequest(t, f, http.MethodPut, "/api/rules", map[string]any{"id": "cvb-rule", "name": "Rule", "projectId": "cvb-cat", "shared": false}, true); rec.Code != 409 {
		t.Errorf("unshare referenced rule = %d: %s", rec.Code, rec.Body.String())
	}
	if err := putHistoricalHTTPPayload(f.s, "schedule_jobs", "cvb-shared-agent-job", "Shared agent job", domain.ScheduleJob{ID: "cvb-shared-agent-job", Name: "Shared agent job", ProjectID: "cvb-cat", SkipDispatch: true, AssistantPrompt: "inspect", References: []domain.AssistantReference{{Type: "agent", ID: agent.ID}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PublishSharedSchedule("cvb-shared-agent-job", "cvb-cat", domain.SharedScheduleVersion{Name: "Shared agent", Prompt: "inspect"}, 0); err != nil {
		t.Fatal(err)
	}
	if rec := cvBRequest(t, f, http.MethodPut, "/api/agents", map[string]any{"id": agent.ID, "name": agent.Name, "projectId": agent.ProjectID, "shared": false}, true); rec.Code != 409 {
		t.Errorf("unshare referenced agent = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCatalogWorkflowBranches(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	for _, p := range []domain.Project{{ID: "cvb-wfp", Key: "WFP", Name: "Workflow", OwnerID: f.user.ID}, {ID: "cvb-wfo", Key: "WFO", Name: "Other", OwnerID: f.user.ID}} {
		if err := f.s.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.s.PutSandbox(domain.SandboxProfile{ID: "cvb-private-box", Name: "Private", ProjectID: "cvb-wfo", Driver: "bwrap"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutSandbox(domain.SandboxProfile{ID: "cvb-box", Name: "Box", ProjectID: "cvb-wfp", Driver: "bwrap"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutAgent(domain.AgentDefinition{ID: "cvb-private-agent", Name: "Private", ProjectID: "cvb-wfo", Version: 1}); err != nil {
		t.Fatal(err)
	}
	base := map[string]any{"id": "cvb-flow", "name": "Flow", "projectId": "cvb-wfp", "sandboxProfileId": "cvb-box"}
	cases := []struct {
		method, path string
		body         any
		want         int
	}{
		{http.MethodPut, "/api/workflows", map[string]any{"id": "wf-no-box", "name": "No box", "projectId": "cvb-wfp"}, 400},
		{http.MethodPut, "/api/workflows", map[string]any{"id": "wf-missing-box", "name": "Missing", "projectId": "cvb-wfp", "sandboxProfileId": "missing"}, 400},
		{http.MethodPut, "/api/workflows", map[string]any{"id": "wf-foreign-box", "name": "Foreign", "projectId": "cvb-wfp", "sandboxProfileId": "cvb-private-box"}, 400},
		{http.MethodPut, "/api/workflows", map[string]any{"id": "wf-agent", "name": "Agent", "projectId": "cvb-wfp", "sandboxProfileId": "cvb-box", "nodes": []any{map[string]any{"id": "n", "type": "agent", "agentId": "missing"}}}, 400},
		{http.MethodPut, "/api/workflows", map[string]any{"id": "wf-agent2", "name": "Agent", "projectId": "cvb-wfp", "sandboxProfileId": "cvb-box", "nodes": []any{map[string]any{"id": "n", "type": "agent", "agentId": "cvb-private-agent"}}}, 400},
		{http.MethodPut, "/api/workflows", base, 200},
		{http.MethodGet, "/api/workflows?q=flow&projectId=cvb-wfp", nil, 200},
		{http.MethodGet, "/api/workflows/cvb-flow", nil, 200},
		{http.MethodGet, "/api/workflows/cvb-flow/revisions", nil, 200},
		{http.MethodGet, "/api/workflows/cvb-flow/revisions/missing", nil, 404},
		{http.MethodPost, "/api/workflows/cvb-flow/clone", map[string]any{}, 400},
		{http.MethodPost, "/api/workflows/cvb-flow/clone", map[string]any{"id": "cvb-flow-clone", "name": "Clone", "projectId": "cvb-wfp"}, 201},
		// Copying to the source's own project returns the existing private
		// definition. A requested alternate ID is never created.
		{http.MethodPost, "/api/workflows/cvb-flow-clone/publish", nil, 404},
		{http.MethodPost, "/api/workflows/cvb-flow-clone/enabled", map[string]bool{"enabled": false}, 404},
		{http.MethodDelete, "/api/workflows/cvb-flow-clone", nil, 404},
		{http.MethodPut, "/api/workflows", map[string]any{"id": "deleted-stale", "name": "Stale", "projectId": "cvb-wfp", "sandboxProfileId": "cvb-box", "revision": 2}, 409},
	}
	for i, tc := range cases {
		rec := cvBRequest(t, f, tc.method, tc.path, tc.body, true)
		if rec.Code != tc.want {
			t.Errorf("%d %s %s = %d want %d: %s", i, tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}

	draft := requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, http.MethodGet, "/api/workflows/cvb-flow", nil, http.StatusOK)
	if draft.Status != "draft" || draft.PublishedRevision != 0 {
		t.Fatalf("saved workflow = %+v", draft)
	}
	const publishPath = "/api/workflows/cvb-flow/publish"
	first := requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, http.MethodPost, publishPath, nil, http.StatusOK)
	if first.Status != "published" || first.Version != 1 || first.PublishedRevision != first.Revision {
		t.Fatalf("first publication = %+v", first)
	}
	first.Description = "Updated after the first publication"
	saved := requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, http.MethodPut, "/api/workflows", first, http.StatusOK)
	if saved.Version != 1 || saved.PublishedRevision != first.Revision || saved.Revision <= first.Revision {
		t.Fatalf("saved edit = %+v", saved)
	}
	second := requestJSONAuthed[domain.WorkflowDefinition](t, f.h, f.user, http.MethodPost, publishPath, nil, http.StatusOK)
	if second.Version != 2 || second.PublishedRevision != second.Revision {
		t.Fatalf("second publication = %+v", second)
	}

	// An active run blocks deletion. Once settled, an issue alone does not.
	if err := f.s.PutRun(domain.Run{ID: "cvb-active", WorkflowID: "cvb-flow", Status: "running", Nodes: map[string]*domain.NodeRun{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetWorkflowDisabled("cvb-flow", true); err != nil {
		t.Fatal(err)
	}
	if rec := cvBRequest(t, f, http.MethodDelete, "/api/workflows/cvb-flow", nil, true); rec.Code != 409 || !strings.Contains(rec.Body.String(), "进行中") {
		t.Errorf("active workflow delete = %d: %s", rec.Code, rec.Body.String())
	}
	run, _ := f.s.Run("cvb-active")
	run.Status = "succeeded"
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetWorkflowDisabled("cvb-flow", false); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutIssue(domain.Issue{ID: "cvb-bound", ProjectID: "cvb-wfp", Title: "Bound", WorkflowID: "cvb-flow", Status: "todo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetWorkflowDisabled("cvb-flow", true); err != nil {
		t.Fatal(err)
	}
	if rec := cvBRequest(t, f, http.MethodDelete, "/api/workflows/cvb-flow", nil, true); rec.Code != http.StatusNoContent {
		t.Errorf("bound workflow delete = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCatalogDirectSharingAndCloneHelpers(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	for _, project := range []domain.Project{
		{ID: "cvb-direct-a", Key: "CDA", Name: "Direct A"},
		{ID: "cvb-direct-b", Key: "CDB", Name: "Direct B"},
	} {
		if err := f.s.PutProject(project); err != nil {
			t.Fatal(err)
		}
	}
	h := &catalogHandlers{deps: &deps{repo: f.s}}

	for _, rule := range []domain.RuleDefinition{
		{ID: "cvb-share-rule", Name: "Share", ProjectID: "cvb-direct-a"},
		{ID: "cvb-foreign-rule", Name: "Foreign", ProjectID: "cvb-direct-b"},
		{ID: "cvb-already-rule", Name: "Already", ProjectID: "cvb-direct-a", Shared: true},
	} {
		if err := f.s.PutRule(rule); err != nil {
			t.Fatal(err)
		}
	}
	for _, skill := range []domain.SkillDefinition{
		{ID: "cvb-share-skill", Name: "Share", ProjectID: "cvb-direct-a"},
		{ID: "cvb-foreign-skill", Name: "Foreign", ProjectID: "cvb-direct-b"},
		{ID: "cvb-already-skill", Name: "Already", ProjectID: "cvb-direct-a", Shared: true},
	} {
		if err := f.s.PutSkill(skill); err != nil {
			t.Fatal(err)
		}
	}
	agent := domain.AgentDefinition{
		ID: "cvb-share-agent", Name: "Share agent", ProjectID: "cvb-direct-a",
		Rules:  []string{"missing", "cvb-foreign-rule", "cvb-already-rule", "cvb-share-rule"},
		Skills: []string{"missing", "cvb-foreign-skill", "cvb-already-skill", "cvb-share-skill"},
	}
	if err := h.shareAgentAssets(agent); err != nil {
		t.Fatal(err)
	}
	if item, _ := f.s.Rule("cvb-share-rule"); !item.Shared {
		t.Fatal("same-project rule was not shared")
	}
	if item, _ := f.s.Skill("cvb-share-skill"); !item.Shared {
		t.Fatal("same-project skill was not shared")
	}
	if item, _ := f.s.Rule("cvb-foreign-rule"); item.Shared {
		t.Fatal("foreign rule was shared")
	}

	servers := []domain.MCPServerDefinition{
		{ID: "cvb-empty", Name: "Legacy", Command: "true"},
		{ID: "cvb-project-same", Name: "Same", Command: "true", Scope: "project", ProjectID: "cvb-direct-b"},
		{ID: "cvb-project-market", Name: "Market source", Command: "true", Scope: "project", ProjectID: "cvb-direct-a", MarketID: "market-x"},
		{ID: "cvb-project-installed", Name: "Installed", Command: "true", Scope: "project", ProjectID: "cvb-direct-b", MarketID: "market-x"},
		{ID: "cvb-project-copy", Name: "Copy", Command: "true", Scope: "project", ProjectID: "cvb-direct-a"},
		{ID: "cvb-project-private", Name: "Private project", Command: "true", Scope: "project", ProjectID: "private-project"},
		{ID: "cvb-personal-own", Name: "Own", Command: "true", Scope: "personal", OwnerUserID: f.user.ID},
		{ID: "cvb-personal-other", Name: "Other", Command: "true", Scope: "personal", OwnerUserID: f.user.ID + 100},
	}
	for _, server := range servers {
		if err := f.s.PutMCPServer(server); err != nil {
			t.Fatal(err)
		}
	}
	allowed := func(projectID string) bool { return projectID == "cvb-direct-a" }
	got, err := h.cloneAgentMCPServers([]string{
		"missing", "cvb-empty", "cvb-project-same", "cvb-project-market",
		"cvb-project-copy", "cvb-personal-own", "cvb-personal-other", "cvb-project-private",
	}, "cvb-direct-b", f.user.ID, allowed)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("cloned MCP ids = %#v", got)
	}
	if got[0] != "cvb-project-same" || got[1] != "cvb-project-installed" || got[3] != "cvb-personal-own" {
		t.Fatalf("unexpected reused MCP ids: %#v", got)
	}
	if _, ok := f.s.MCPServer(got[2]); !ok {
		t.Fatalf("cloned MCP %q was not stored", got[2])
	}
	again, err := h.cloneAgentMCPServers([]string{"cvb-project-copy"}, "cvb-direct-b", f.user.ID, allowed)
	if err != nil || len(again) != 1 || again[0] != got[2] {
		t.Fatalf("idempotent clone = %#v, %v", again, err)
	}
}

func TestCatalogDirectEnvironmentBranches(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	for _, project := range []domain.Project{
		{ID: "cvb-env-a", Key: "CEA", Name: "Environment A"},
		{ID: "cvb-env-b", Key: "CEB", Name: "Environment B"},
	} {
		if err := f.s.PutProject(project); err != nil {
			t.Fatal(err)
		}
	}
	h := &catalogHandlers{deps: &deps{repo: f.s}}
	if err := h.validateEnvironmentAsset("", "name", "cvb-env-a", "asset"); err == nil {
		t.Fatal("missing id accepted")
	}
	if err := h.validateEnvironmentAsset("id", "name", "missing", "asset"); err == nil {
		t.Fatal("missing project accepted")
	}
	if err := h.validateEnvironmentAsset("id", "name", "cvb-env-a", "asset"); err != nil {
		t.Fatal(err)
	}

	box := domain.SandboxProfile{
		ID: "cvb-shared-box", Name: "Shared box", ProjectID: "cvb-env-a", Shared: true,
		Driver: "docker", Dockerfile: &domain.SandboxDockerfile{Content: "FROM scratch"},
	}
	if err := f.s.PutSandbox(box); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutWorkflow(domain.WorkflowDefinition{ID: "cvb-shared-wf", Name: "Shared workflow", Shared: true, SandboxProfileID: box.ID}); err != nil {
		t.Fatal(err)
	}
	if !h.sharedWorkflowUsesSandbox(box.ID) || h.sharedWorkflowUsesSandbox("missing") {
		t.Fatal("shared workflow sandbox reference lookup is wrong")
	}
}

func TestCatalogMoreHTTPBranches(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	for _, project := range []domain.Project{
		{ID: "cvb-http-a", Key: "CHA", Name: "HTTP A", DefaultRepositoryID: "cvb-delete-repo"},
		{ID: "cvb-http-b", Key: "CHB", Name: "HTTP B"},
	} {
		if err := f.s.PutProject(project); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.s.PutRepository(domain.Repository{ID: "cvb-delete-repo", ProjectID: "cvb-http-a", Name: "Delete", Provider: "gongfeng", GongfengProjectID: "a/delete"}); err != nil {
		t.Fatal(err)
	}
	if rec := cvBRequest(t, f, http.MethodDelete, "/api/repositories?id=cvb-delete-repo", nil, true); rec.Code != http.StatusOK {
		t.Fatalf("delete repository = %d: %s", rec.Code, rec.Body.String())
	}
	if project, _ := f.s.Project("cvb-http-a"); project.DefaultRepositoryID != "" {
		t.Fatalf("default repository was not cleared: %+v", project)
	}
	if rec := cvBRequest(t, f, http.MethodGet, "/api/repositories/cvb-delete-repo", nil, true); rec.Code != http.StatusNotFound {
		t.Fatalf("deleted repository lookup = %d", rec.Code)
	}

	if err := f.s.PutRule(domain.RuleDefinition{ID: "cvb-http-rule", Name: "Rule", ProjectID: "cvb-http-a", Shared: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutSkill(domain.SkillDefinition{ID: "cvb-http-skill", Name: "Skill", ProjectID: "cvb-http-a", Shared: true}); err != nil {
		t.Fatal(err)
	}
	agent := domain.AgentDefinition{
		ID: "cvb-http-agent", Name: "Agent", ProjectID: "cvb-http-a", Shared: true,
		Rules: []string{"cvb-http-rule"}, Skills: []string{"cvb-http-skill"}, Version: 1,
	}
	if err := f.s.PutAgent(agent); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/agents/cvb-http-agent", "/api/rules?id=cvb-http-rule", "/api/skills?id=cvb-http-skill"} {
		rec := cvBRequest(t, f, http.MethodDelete, path, nil, true)
		if rec.Code != http.StatusConflict {
			t.Errorf("shared delete %s = %d: %s", path, rec.Code, rec.Body.String())
		}
	}
	for _, kind := range []string{"rules", "skills"} {
		if kind == "rules" {
			v, _ := f.s.Rule("cvb-http-rule")
			v.Shared = false
			if err := f.s.PutRule(v); err != nil {
				t.Fatal(err)
			}
		} else {
			v, _ := f.s.Skill("cvb-http-skill")
			v.Shared = false
			if err := f.s.PutSkill(v); err != nil {
				t.Fatal(err)
			}
		}
	}
	agent.Shared = false
	if err := f.s.PutAgent(agent); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutSandbox(domain.SandboxProfile{ID: "cvb-http-box", Name: "Box", ProjectID: "cvb-http-a", Driver: "bwrap"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutWorkflow(domain.WorkflowDefinition{
		ID: "cvb-agent-ref-flow", Name: "Agent ref", ProjectID: "cvb-http-a", SandboxProfileID: "cvb-http-box",
		Nodes: []domain.WorkflowNode{{ID: "work", Name: "Work", Type: "agent", AgentID: agent.ID}},
	}); err != nil {
		t.Fatal(err)
	}
	if rec := cvBRequest(t, f, http.MethodDelete, "/api/agents/cvb-http-agent", nil, true); rec.Code != http.StatusConflict {
		t.Fatalf("referenced agent delete = %d: %s", rec.Code, rec.Body.String())
	}

	cases := []struct {
		method string
		path   string
		body   any
		want   int
	}{
		{http.MethodPut, "/api/rules", map[string]any{"id": "x"}, http.StatusBadRequest},
		{http.MethodPut, "/api/skills", map[string]any{"id": "x"}, http.StatusBadRequest},
		{http.MethodDelete, "/api/rules?id=missing", nil, http.StatusNotFound},
		{http.MethodDelete, "/api/skills", nil, http.StatusBadRequest},
		{http.MethodPut, "/api/rules", map[string]any{"id": "cvb-http-rule", "name": "Moved", "projectId": "cvb-http-b"}, http.StatusConflict},
		{http.MethodPut, "/api/skills", map[string]any{"id": "cvb-http-skill", "name": "Moved", "projectId": "cvb-http-b"}, http.StatusConflict},
		{http.MethodPut, "/api/sandboxes", map[string]any{"id": "bad", "name": "Bad", "projectId": "missing"}, http.StatusBadRequest},
		{http.MethodDelete, "/api/sandboxes?id=" + repo.GenericDockerSandboxID, nil, http.StatusConflict},
		{http.MethodGet, "/api/executors", nil, http.StatusOK},
	}
	for _, tc := range cases {
		rec := cvBRequest(t, f, tc.method, tc.path, tc.body, true)
		if rec.Code != tc.want {
			t.Errorf("%s %s = %d want %d: %s", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}
}

func TestCatalogWorkflowMoreBranches(t *testing.T) {
	f := cvBNewPrivateHTTPFixture(t)
	if err := f.s.PutProject(domain.Project{ID: "cvb-wf-more", Key: "CWM", Name: "Workflow More"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutSandbox(domain.SandboxProfile{ID: "cvb-wf-more-box", Name: "Box", ProjectID: "cvb-wf-more", Driver: "bwrap"}); err != nil {
		t.Fatal(err)
	}
	for _, workflow := range []domain.WorkflowDefinition{
		{ID: "cvb-search-hit", Name: "Needle Alpha", Description: "plain", ProjectID: "cvb-wf-more", SandboxProfileID: "cvb-wf-more-box"},
		{ID: "cvb-search-miss", Name: "Other", Description: "plain", ProjectID: "cvb-wf-more", SandboxProfileID: "cvb-wf-more-box"},
		{ID: "cvb-other-project", Name: "Needle Other", ProjectID: "elsewhere", SandboxProfileID: privateHTTPNativeSandbox(t, f.s, "elsewhere")},
	} {
		if err := f.s.PutWorkflow(workflow); err != nil {
			t.Fatal(err)
		}
	}
	rec := cvBRequest(t, f, http.MethodGet, "/api/workflows?projectId=cvb-wf-more&q=needle", nil, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "cvb-search-hit") ||
		strings.Contains(rec.Body.String(), "cvb-search-miss") || strings.Contains(rec.Body.String(), "cvb-other-project") {
		t.Fatalf("filtered workflows = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := cvBRequest(t, f, http.MethodPut, "/api/workflows", map[string]any{
		"id": "cvb-bad-stage", "name": "Bad stage", "projectId": "cvb-wf-more", "sandboxProfileId": "cvb-wf-more-box",
		"nodes": []any{map[string]any{"id": "n", "name": "N", "type": "script", "metricStage": "typo"}},
	}, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad metric stage = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := cvBRequest(t, f, http.MethodGet, "/api/workflows/missing", nil, true); rec.Code != http.StatusNotFound {
		t.Fatalf("missing workflow = %d", rec.Code)
	}
	if rec := cvBRequest(t, f, http.MethodGet, "/api/workflows/cvb-search-hit/agents", nil, true); rec.Code != http.StatusNotFound {
		t.Fatalf("nongeneric agents = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := cvBRequest(t, f, http.MethodPost, "/api/workflows/cvb-search-hit/clone", map[string]any{
		"id": "cvb-search-clone", "name": "Clone", "owner": "owner", "projectId": "cvb-wf-more",
	}, true); rec.Code != http.StatusCreated {
		t.Fatalf("workflow clone default project = %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := f.s.Workflow("cvb-search-clone"); ok {
		t.Fatal("same-project copy created an alternate ID")
	}
	cloned, ok := f.s.Workflow("cvb-search-hit")
	if !ok || cloned.ProjectID != "cvb-wf-more" || cloned.Status != "draft" || cloned.Version != 1 {
		t.Fatalf("cloned workflow = %+v, %v", cloned, ok)
	}
}

func TestCatalogSmallDirectHelpers(t *testing.T) {
	f := cvBNewPrivateHTTPFixture(t)
	if err := f.s.PutProject(domain.Project{ID: "cvb-helper", Key: "CVH", Name: "Helpers"}); err != nil {
		t.Fatal(err)
	}
	h := &catalogHandlers{deps: &deps{repo: f.s}}
	if err := normalizeGlobalRule(f.s, nil, domain.RuleDefinition{}); err != nil {
		t.Fatal(err)
	}
	rule := domain.RuleDefinition{Global: false, WorkflowIDs: []string{"discard"}}
	if err := normalizeGlobalRule(f.s, &rule, domain.RuleDefinition{}); err != nil || rule.WorkflowIDs != nil {
		t.Fatalf("disabled global rule = %+v, %v", rule, err)
	}
	if err := h.validateWorkflowAgentScopes(domain.WorkflowDefinition{}); err != nil {
		t.Fatal(err)
	}
	if err := h.validateWorkflowAgentScopes(domain.WorkflowDefinition{
		ProjectID: "cvb-helper",
		Nodes: []domain.WorkflowNode{
			{ID: "script", Type: "script"},
			{ID: "empty", Type: "agent"},
			{ID: "preview", Type: "agent", AgentID: domain.PreviewBuildAgentID},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if workflowHasNotifications(domain.WorkflowDefinition{}) {
		t.Fatal("empty workflow reported notifications")
	}
	if !workflowHasNotifications(domain.WorkflowDefinition{Notifications: []domain.NotificationBinding{{}}}) {
		t.Fatal("workflow notification was missed")
	}
	if !workflowHasNotifications(domain.WorkflowDefinition{Nodes: []domain.WorkflowNode{{Notifications: []domain.NodeNotification{{}}}}}) {
		t.Fatal("node notification was missed")
	}

	if err := f.s.PutRule(domain.RuleDefinition{ID: "r", Name: "Rule", ProjectID: "cvb-helper"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutSkill(domain.SkillDefinition{ID: "s", Name: "Skill", ProjectID: "cvb-helper"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutAgent(domain.AgentDefinition{
		ID: "cvb-helper-agent", Name: "Helper agent", ProjectID: "cvb-helper",
		Rules: []string{"r", "r"}, Skills: []string{"s"},
	}); err != nil {
		t.Fatal(err)
	}
	if names := h.agentNamesReferencing("rule", "r"); len(names) != 1 || names[0] != "Helper agent" {
		t.Fatalf("rule references = %#v", names)
	}
	if names := h.agentNamesReferencing("skill", "s"); len(names) != 1 {
		t.Fatalf("skill references = %#v", names)
	}
	if len(h.workflowNamesReferencingSandbox("missing")) != 0 {
		t.Fatal("missing sandbox unexpectedly referenced")
	}
}

func TestCatalogRevisionRestoreAndValidation(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	project := domain.Project{ID: "cvb-r2-catalog", Key: "R2C", Name: "Catalog", OwnerID: f.user.ID}
	other := domain.Project{ID: "cvb-r2-catalog-other", Key: "R2O", Name: "Other", OwnerID: f.user.ID}
	if err := f.s.PutProject(project); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutProject(other); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutSandbox(domain.SandboxProfile{ID: "cvb-r2-box", Name: "Box", ProjectID: project.ID, Driver: "bwrap"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutSandbox(domain.SandboxProfile{ID: "cvb-r2-private-box", Name: "Private", ProjectID: other.ID, Driver: "bwrap"}); err != nil {
		t.Fatal(err)
	}
	agent := domain.AgentDefinition{ID: "cvb-r2-agent", Name: "Agent", ProjectID: project.ID, ExecutorID: "codebuddy", Version: 1}
	if err := f.s.PutAgent(agent); err != nil {
		t.Fatal(err)
	}
	agent.Name = "Agent v2"
	if err := f.s.PutAgent(agent); err != nil {
		t.Fatal(err)
	}
	workflow := domain.WorkflowDefinition{ID: "cvb-r2-workflow", Name: "Workflow", ProjectID: project.ID,
		SandboxProfileID: "cvb-r2-box", Version: 1, Nodes: []domain.WorkflowNode{{ID: "n", Type: "agent", AgentID: agent.ID}}}
	if err := f.s.PutWorkflow(workflow); err != nil {
		t.Fatal(err)
	}
	workflow, _ = f.s.Workflow(workflow.ID)
	workflow.Name = "Workflow v2"
	if err := f.s.PutWorkflow(workflow); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		body         any
		want         int
	}{
		{http.MethodPut, "/api/workflows", map[string]any{"id": "cvb-r2-bad-stage", "name": "Bad", "projectId": project.ID, "sandboxProfileId": "cvb-r2-box",
			"nodes": []any{map[string]any{"id": "n", "type": "script", "metricStage": "invalid"}}}, 400},
		{http.MethodPut, "/api/workflows", map[string]any{"id": "cvb-r2-shared-private", "name": "Bad", "projectId": other.ID,
			"sandboxProfileId": "cvb-r2-private-box", "shared": true}, 400},
		{http.MethodPut, "/api/workflows", map[string]any{"id": "cvb-r2-foreign-box", "name": "Bad", "projectId": project.ID,
			"sandboxProfileId": "cvb-r2-private-box"}, 400},
		{http.MethodGet, "/api/workflows?q=workflow&projectId=" + project.ID, nil, 200},
		{http.MethodGet, "/api/workflows/" + workflow.ID + "/revisions", nil, 200},
		{http.MethodGet, "/api/agents/" + agent.ID + "/revisions", nil, 200},
		{http.MethodPost, "/api/workflows/" + workflow.ID + "/revisions/missing/restore", nil, 404},
		{http.MethodPost, "/api/agents/" + agent.ID + "/revisions/missing/restore", nil, 400},
	} {
		rec := cvBRequest(t, f, tc.method, tc.path, tc.body, true)
		if rec.Code != tc.want {
			t.Errorf("%s %s = %d want %d: %s", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}

	restoreFirstRevision := func(kind, id string) {
		rec := cvBRequest(t, f, http.MethodGet, "/api/"+kind+"/"+id+"/revisions", nil, true)
		var revisions []domain.DefinitionRevision
		if err := json.Unmarshal(rec.Body.Bytes(), &revisions); err != nil || len(revisions) == 0 {
			t.Fatalf("%s revisions: %v %s", kind, err, rec.Body.String())
		}
		path := "/api/" + kind + "/" + id + "/revisions/" + revisions[0].ID + "/restore"
		if restored := cvBRequest(t, f, http.MethodPost, path, nil, true); restored.Code != http.StatusOK {
			t.Errorf("restore %s = %d: %s", kind, restored.Code, restored.Body.String())
		}
	}
	restoreFirstRevision("workflows", workflow.ID)
	restoreFirstRevision("agents", agent.ID)
}

func TestCatalogCrossProjectAssetConflicts(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	for _, project := range []domain.Project{
		{ID: "cvb-r2-assets-a", Key: "R2A", Name: "A", OwnerID: f.user.ID},
		{ID: "cvb-r2-assets-b", Key: "R2B", Name: "B", OwnerID: f.user.ID},
	} {
		if err := f.s.PutProject(project); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.s.PutRule(domain.RuleDefinition{ID: "cvb-r2-cross-rule", Name: "Rule", ProjectID: "cvb-r2-assets-a"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutSkill(domain.SkillDefinition{ID: "cvb-r2-cross-skill", Name: "Skill", ProjectID: "cvb-r2-assets-a"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		body any
	}{
		{"/api/rules", map[string]any{"id": "cvb-r2-cross-rule", "name": "Rule", "projectId": "cvb-r2-assets-b"}},
		{"/api/skills", map[string]any{"id": "cvb-r2-cross-skill", "name": "Skill", "projectId": "cvb-r2-assets-b"}},
	} {
		rec := cvBRequest(t, f, http.MethodPut, tc.path, tc.body, true)
		if rec.Code != http.StatusConflict {
			t.Errorf("%s conflict = %d: %s", tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestWorkflowIssueReferencesSurviveDelete(t *testing.T) {
	f := cvBNewPrivateHTTPFixture(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, path string, body any, code int, message string) {
		t.Helper()
		rec := cvBRequest(t, f, method, "/api/"+path, body, true)
		if rec.Code != code || !strings.Contains(rec.Body.String(), message) {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
	}
	const pid = "retire-project"
	const target = "retiring"
	for _, id := range []string{target, "other", "replacement"} {
		must(f.s.PutWorkflow(domain.WorkflowDefinition{ID: id, ProjectID: pid, Name: id, AutoSelectSandbox: true}))
	}
	project := domain.Project{ID: pid, Name: pid, OwnerID: f.user.ID, WorkflowID: target}
	must(f.s.PutProject(project))
	call("POST", "workflows/retiring/enabled", map[string]bool{"enabled": false}, 409, "默认")
	project.WorkflowID = "other"
	must(f.s.PutProject(project))
	call("POST", "issues", map[string]any{"id": "direct", "projectId": pid, "title": "Open", "workflowId": target}, 200, target)
	call("POST", "issues", map[string]any{"id": "multi", "projectId": pid, "title": "Chain", "workflowId": "other"}, 200, "other")
	chain := func(id string) map[string]any {
		return map[string]any{"bindings": []domain.IssueSOPBinding{{ID: "first", WorkflowID: "other"}, {ID: "second", WorkflowID: id, DependsOn: []string{"first"}}}}
	}
	call("PUT", "issues/multi/sops", chain(target), 200, target)
	space := domain.RequirementSpace{ID: "space", ProjectID: pid}
	must(f.s.PutSpace(space))
	art, err := f.s.PutSpaceArtifact(domain.SpaceArtifact{ID: "copy", SpaceID: space.ID, Kind: "sop", WorkflowID: target}, 0)
	must(err)
	call("POST", "workflows/retiring/enabled", map[string]bool{"enabled": false}, 409, "需求空间")
	space.IssueID = "direct"
	must(f.s.PutSpace(space))
	wf, _ := f.s.Workflow(target)
	run := domain.Run{ID: "prior", WorkflowID: target, WorkflowSnapshot: wf, ExecutionContext: domain.TelemetryContext{IssueID: "direct", ProjectID: pid}, Status: "waiting"}
	must(f.s.PutRun(run))
	before := map[string]string{}
	issuePayload := func(id string) string {
		t.Helper()
		var row struct{ Payload []byte }
		must(f.s.DB.Table("issues").Select("payload").Where("id = ?", id).Take(&row).Error)
		return string(row.Payload)
	}
	for _, id := range []string{"direct", "multi"} {
		before[id] = issuePayload(id)
	}
	call("DELETE", "workflows/retiring", nil, 409, "请先停用，再删除")
	call("POST", "workflows/retiring/enabled", map[string]bool{"enabled": false}, 200, "")
	call("DELETE", "workflows/retiring", nil, 409, "进行中")
	call("POST", "issues/direct/dispatch", nil, 409, "禁用")
	rejectNew := func(message string) {
		t.Helper()
		call("POST", "issues", map[string]any{"id": "invalid", "projectId": pid, "title": "New", "workflowId": target}, 400, message)
		call("PUT", "issues/direct/sops", chain(target), 400, message)
		if err := f.s.PutIssue(domain.Issue{ID: "invalid", ProjectID: pid, Title: "New", WorkflowID: target}); err == nil || !strings.Contains(err.Error(), message) && !strings.Contains(err.Error(), "只有本项目私有副本") {
			t.Fatalf("repository accepted an invalid workflow: %v", err)
		}
		if _, ok := f.s.Issue("invalid"); ok {
			t.Fatal("invalid binding saved")
		}
	}
	rejectNew("禁用")
	run.Status = "succeeded"
	must(f.s.PutRun(run))
	h := assistantHandlers{deps: &deps{repo: f.s}, api: f.h}
	if warnings := h.workflowDeleteWarnings(target); len(warnings) != 0 {
		t.Fatalf("issue-only warnings: %v", warnings)
	}
	ctx := withAssistantExecMode(t.Context(), assistantExecModeForApproval(AssistantApprovalAuto))
	_, err = h.callAssistantPlatform(ctx, f.user, pid, assistantMCPCall{Tool: "workflows_delete", Path: map[string]any{"id": target}})
	must(err)
	if _, ok := f.s.Workflow(target); ok {
		t.Fatal("workflow still exists")
	}
	rejectNew("不存在")
	for _, id := range []string{"direct", "multi"} {
		call("GET", "issues/"+id, nil, 200, target)
		if before[id] != issuePayload(id) {
			t.Fatalf("issue %s changed", id)
		}
	}
	if saved, ok := f.s.SpaceArtifactRevision(space.ID, art.ID, art.Version); !ok || saved.WorkflowID != target {
		t.Fatal("lost space artifact")
	}
	if saved, ok := f.s.Run(run.ID); !ok || saved.WorkflowSnapshot.Name != target || saved.Status != "succeeded" {
		t.Fatal("lost run snapshot")
	}
	call("POST", "issues/direct/dispatch-preflight", nil, 409, "重新选择")
	call("POST", "issues/direct/dispatch", nil, 409, "重新选择")
	call("POST", "issues/direct/dispatch", map[string]bool{"rerun": true}, 409, "重新选择")
	call("POST", "issues/multi/dispatch", map[string]string{"workflowId": target}, 409, "重新选择")
	schedule := scheduleHandlers{deps: h.deps}
	stale, _ := f.s.Issue("direct")
	if err := schedule.dispatchScheduled(domain.ScheduleJob{ID: "timer", WorkflowID: "other", UseIssueWorkflow: true}, stale, "schedule"); err == nil || !strings.Contains(err.Error(), "重新选择") {
		t.Fatalf("scheduled stale selection: %v", err)
	}
	if len(f.s.Tasks()) != 0 || len(f.s.Runs()) != 1 || before["direct"] != issuePayload("direct") || before["multi"] != issuePayload("multi") {
		t.Fatal("stale dispatch created work or silently rebound an issue")
	}
	call("PUT", "issues", map[string]string{"id": "multi", "title": "Edited chain"}, 200, target)
	call("PUT", "issues", map[string]string{"id": "direct", "title": "Edited"}, 200, target)
	call("PUT", "issues", map[string]string{"id": "direct", "workflowId": "replacement"}, 200, "replacement")
	call("PUT", "issues/multi/sops", chain("replacement"), 200, "replacement")
	direct, _ := f.s.Issue("direct")
	multi, _ := f.s.Issue("multi")
	if direct.WorkflowID != "replacement" || multi.WorkflowID != "other" || len(multi.SOPBindings) != 2 || multi.SOPBindings[1].WorkflowID != "replacement" {
		t.Fatal("explicit replacement was not saved")
	}

}

func TestAgentPythonGateRoundTrip(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	project := domain.Project{ID: "gate-project", Key: "GATE", Name: "Gate", OwnerID: f.user.ID}
	if err := f.s.PutProject(project); err != nil {
		t.Fatal(err)
	}
	const script = "if True:\n    print('ok')\n\n    assert 1\n"
	gate := map[string]any{"id": "check", "mode": "command", "executionScope": "run", "scriptLanguage": "python", "commands": []string{script}}
	body := map[string]any{"id": "gate-agent", "projectId": project.ID, "name": "Agent", "verification": []any{gate}}
	if rec := cvBRequest(t, f, http.MethodPut, "/api/agents", body, true); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	agent, ok := f.s.Agent("gate-agent")
	if !ok || len(agent.Verification) != 1 {
		t.Fatal("missing saved gate")
	}
	saved := agent.Verification[0]
	if saved.ScriptLanguage != "python" || len(saved.Commands) != 1 || saved.Commands[0] != script {
		t.Fatalf("saved gate = %+v", saved)
	}
	gate["scriptLanguage"] = "unknown"
	if rec := cvBRequest(t, f, http.MethodPut, "/api/agents", body, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown language: HTTP %d", rec.Code)
	}
}
