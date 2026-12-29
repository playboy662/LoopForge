package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

// workflowRowExists reports whether the physical workflows table holds the
// row (independent of the generic-template fallback in CatalogRepo.Workflow).
func workflowRowExists(t *testing.T, s *repo.Store, id string) bool {
	t.Helper()
	var n int64
	if err := s.DB.Table("workflows").Where("id = ?", id).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func newGenericTemplateServer(t *testing.T) (http.Handler, *repo.Store) {
	t.Helper()
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := repo.SeedTestGenericTemplates(s); err != nil {
		t.Fatal(err)
	}
	for _, project := range []domain.Project{{ID: "alpha", Key: "ALPHA", Name: "Alpha", OwnerID: 1}, {ID: "beta", Key: "BETA", Name: "Beta", OwnerID: 1}} {
		if err := s.PutProject(project); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutSandbox(domain.SandboxProfile{ID: repo.TestNativeSandboxID, Name: "Alpha test sandbox", ProjectID: "alpha", Driver: domain.SandboxDriverNative}); err != nil {
		t.Fatal(err)
	}
	installTestTrackerMCPs(t, s, "alpha")
	installTestTrackerMCPs(t, s, "beta")
	e := engine.New(s, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces")))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := e.Drain(ctx); err != nil {
			t.Errorf("drain engine: %v", err)
		}
	})
	h := New(s, e, tracker.NewService(), "", "")
	return h, s
}

func doStatus(h http.Handler, method, path string) int {
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestGenericTemplateIsListedAndReadOnly(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	listed := requestEmptyJSON[[]domain.WorkflowDefinition](t, h, http.MethodGet, "/api/workflows", http.StatusOK)
	var generic *domain.WorkflowDefinition
	for index := range listed {
		if listed[index].ID == repo.GenericBackendDeliveryWorkflowID {
			generic = &listed[index]
		}
	}
	if generic == nil {
		t.Fatalf("generic template missing from workflow list: %+v", listed)
	}
	seenIDs := map[string]bool{}
	for _, workflow := range listed {
		if workflow.Generic {
			seenIDs[workflow.ID] = true
		}
	}
	for _, id := range []string{repo.GenericBackendDeliveryWorkflowID, repo.GenericProductDeliveryWorkflowID, repo.GenericFrontendDeliveryWorkflowID} {
		if !seenIDs[id] {
			t.Fatalf("generic catalog missing %q: %#v", id, seenIDs)
		}
	}
	if !generic.Generic || generic.ProjectID != "" {
		t.Fatalf("generic template must be project independent: %+v", generic)
	}
	if len(generic.Requirements) == 0 {
		t.Fatal("generic template must declare its runtime requirements")
	}
	mrNode := (*domain.WorkflowNode)(nil)
	for index := range generic.Nodes {
		if generic.Nodes[index].ID == "mr" {
			mrNode = &generic.Nodes[index]
		}
	}
	if mrNode == nil || mrNode.Type != "agent" {
		t.Fatalf("generic template must ship an agent MR node: %+v", generic.Nodes)
	}
	// The template is not a database row, so it can never be shadowed by one.
	if workflowRowExists(t, s, repo.GenericBackendDeliveryWorkflowID) {
		t.Fatal("generic template must not be seeded into the workflows table")
	}

	detail := requestEmptyJSON[domain.WorkflowDefinition](t, h, http.MethodGet,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID, http.StatusOK)
	if detail.ID != repo.GenericBackendDeliveryWorkflowID || !detail.Generic {
		t.Fatalf("generic template detail = %+v", detail)
	}
	if code := doStatus(h, http.MethodDelete, "/api/workflows/"+repo.GenericBackendDeliveryWorkflowID); code != http.StatusConflict {
		t.Fatalf("generic template delete status = %d, want 409", code)
	}
	requestJSON[map[string]string](t, h, http.MethodPut, "/api/workflows", domain.WorkflowDefinition{
		ID: repo.GenericBackendDeliveryWorkflowID, Name: "hijack", SandboxProfileID: "test-native",
	}, http.StatusConflict)
	if workflowRowExists(t, s, repo.GenericBackendDeliveryWorkflowID) {
		t.Fatal("generic template was written into the workflows table")
	}
	revisions := requestEmptyJSON[[]domain.DefinitionRevision](t, h, http.MethodGet,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/revisions", http.StatusOK)
	if len(revisions) != 0 {
		t.Fatalf("generic template revisions = %+v", revisions)
	}
}

func TestAdoptedTemplateRolesAreDeletableOnceTheCopyIsGone(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	copied := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
		map[string]any{"id": "alpha-backend-delivery", "name": "后端交付（复制）", "projectId": "alpha"}, http.StatusCreated)
	var mr string
	for _, n := range copied.Nodes {
		if n.ID == "mr" {
			mr = n.AgentID
		}
	}
	agent, ok := s.Agent(mr)
	if !ok || mr == repo.GenericAgentMR || agent.ProjectID != "alpha" || agent.CopyOrigin == nil {
		t.Fatalf("project role was not independently copied: %+v", agent)
	}
	if code := doStatus(h, http.MethodDelete, "/api/agents/"+mr); code != http.StatusConflict {
		t.Fatalf("referenced role delete status = %d", code)
	}
	if code := doStatus(h, http.MethodDelete, "/api/workflows/"+copied.ID); code != http.StatusNoContent && code != http.StatusOK {
		t.Fatalf("delete copied workflow status = %d", code)
	}
	if code := doStatus(h, http.MethodDelete, "/api/agents/"+mr); code != http.StatusNoContent {
		t.Fatalf("orphan role delete status = %d", code)
	}
	if _, ok := s.GenericAgentByID(repo.GenericAgentMR); !ok {
		t.Fatal("deleting a project role removed the built-in original")
	}
}

func TestGenericTemplateCloneUsesSelectedSandbox(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	selected := privateHTTPNativeSandbox(t, s, "alpha")
	copied := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
		map[string]any{"id": "sandbox-copy", "name": "Copy", "projectId": "alpha", "sandboxProfileId": selected}, http.StatusCreated)
	box, ok := s.Sandbox(copied.SandboxProfileID)
	if !ok || box.ProjectID != "alpha" || box.Shared || !box.Disabled || !copied.Disabled || box.CopyOrigin == nil || box.CopyOrigin.SourceID != repo.GenericDockerSandboxID {
		t.Fatalf("copy must preserve a disabled private sandbox dependency: %+v / %+v", copied, box)
	}
	// Copying does not silently adopt a caller's resource binding. Explicit
	// editing selects a reviewed private resource without changing the source.
	copied.SandboxProfileID = selected
	saved := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPut, "/api/workflows", copied, http.StatusOK)
	if saved.SandboxProfileID != selected || !saved.Disabled {
		t.Fatal("explicit private binding not preserved")
	}
	original, _ := s.GenericWorkflowByID(repo.GenericBackendDeliveryWorkflowID)
	if original.SandboxProfileID != repo.GenericDockerSandboxID {
		t.Fatal("source sandbox was changed")
	}
}

func TestGenericTemplateCloneCreatesProjectRolesAndRemapsNodes(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	clone := func(id, project string) domain.WorkflowDefinition {
		return requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost,
			"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
			map[string]any{"id": id, "name": "后端交付（复制）", "projectId": project}, http.StatusCreated)
	}
	copied := clone("alpha-backend-delivery", "alpha")
	if copied.ProjectID != "alpha" || copied.Generic || copied.Shared || !copied.Disabled || copied.Status != "draft" || copied.Version != 1 || len(copied.Requirements) == 0 {
		t.Fatalf("wrong copied workflow: %+v", copied)
	}
	check := func(w domain.WorkflowDefinition) map[string]bool {
		t.Helper()
		ids := map[string]bool{}
		for _, n := range w.Nodes {
			if n.Type != "agent" {
				continue
			}
			a, ok := s.Agent(n.AgentID)
			if !ok || a.ProjectID != w.ProjectID || a.Shared || !a.Disabled || a.CopyOrigin == nil {
				t.Fatalf("node %s has invalid private role: %+v", n.ID, a)
			}
			ids[a.ID] = true
			if len(a.MCPServers) != 0 || a.ExecutionRunnerID != "" {
				t.Fatal("copied role carried an authorization")
			}
			for _, id := range a.Rules {
				r, ok := s.Rule(id)
				if !ok || r.ProjectID != w.ProjectID || r.Shared || !r.Disabled || r.CopyOrigin == nil || r.Content == "" {
					t.Fatalf("invalid copied rule: %+v", r)
				}
				ids[id] = true
			}
			for _, id := range a.Skills {
				skill, ok := s.Skill(id)
				body, exists := s.SkillFileContent(id, "SKILL.md")
				if !ok || skill.ProjectID != w.ProjectID || skill.Shared || !skill.Disabled || skill.CopyOrigin == nil || !exists || len(body) == 0 {
					t.Fatalf("invalid copied skill: %+v", skill)
				}
				ids[id] = true
			}
		}
		if len(ids) == 0 {
			t.Fatal("copy lost roles and dependencies")
		}
		return ids
	}
	first := check(copied)
	before := len(s.Agents()) + len(s.Rules()) + len(s.Skills())
	again := clone(copied.ID, "alpha")
	if again.ID != copied.ID || before != len(s.Agents())+len(s.Rules())+len(s.Skills()) {
		t.Fatal("same request was not idempotent")
	}
	for _, w := range []domain.WorkflowDefinition{clone("alpha-second", "alpha"), clone("beta-copy", "beta")} {
		for id := range check(w) {
			if first[id] {
				t.Fatal("independent copies share mutable dependencies", id)
			}
		}
	}
	requestJSON[map[string]any](t, h, http.MethodPost, "/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone", map[string]string{"id": "orphan", "name": "Orphan"}, http.StatusBadRequest)
	requestJSON[map[string]any](t, h, http.MethodPost, "/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone", map[string]string{"id": "ghost-copy", "name": "Ghost", "projectId": "ghost"}, http.StatusConflict)
}

func TestGenericTemplateIDCannotBeTakenByAnyClone(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	requestJSON[domain.WorkflowDefinition](t, h, http.MethodPut, "/api/workflows", domain.WorkflowDefinition{
		ID: "regular-sop", Name: "普通 LOOP", SandboxProfileID: privateHTTPNativeSandbox(t, s, "alpha"), ProjectID: "alpha", Nodes: []domain.WorkflowNode{}, Edges: []domain.WorkflowEdge{},
	}, http.StatusOK)
	requestJSON[map[string]string](t, h, http.MethodPost,
		"/api/workflows/regular-sop/clone",
		map[string]any{"id": repo.GenericBackendDeliveryWorkflowID, "name": "hijack", "projectId": "alpha"},
		http.StatusConflict)
	// Cloning the template onto its own id is rejected as well.
	requestJSON[map[string]string](t, h, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
		map[string]any{"id": repo.GenericBackendDeliveryWorkflowID, "name": "self", "projectId": "alpha"},
		http.StatusConflict)
	// The catalog template still resolves and keeps its generic identity.
	detail := requestEmptyJSON[domain.WorkflowDefinition](t, h, http.MethodGet,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID, http.StatusOK)
	if !detail.Generic {
		t.Fatalf("generic template shadowed: %+v", detail)
	}
	if workflowRowExists(t, s, repo.GenericBackendDeliveryWorkflowID) {
		t.Fatal("a workflows-table row was created for a generic template id")
	}
}

// Rows written before the reserved-id rule existed must not shadow the
// template: the catalog wins in the detail endpoint and the duplicate is
// filtered out of the list.
func TestGenericTemplateSurvivesLegacyCollidingRow(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	legacy := domain.WorkflowDefinition{
		ID: repo.GenericBackendDeliveryWorkflowID, Name: "历史同 ID LOOP", SandboxProfileID: "test-native",
		ProjectID: "alpha", Status: "draft", Version: 1, Nodes: []domain.WorkflowNode{}, Edges: []domain.WorkflowEdge{},
	}
	if err := putHistoricalHTTPPayload(s, "workflows", legacy.ID, legacy.Name, legacy); err != nil {
		t.Fatal(err)
	}
	expected, _ := s.GenericWorkflowByID(repo.GenericBackendDeliveryWorkflowID)
	detail := requestEmptyJSON[domain.WorkflowDefinition](t, h, http.MethodGet,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID, http.StatusOK)
	if !detail.Generic || detail.Name != expected.Name {
		t.Fatalf("legacy row shadowed the template: %+v", detail)
	}
	listed := requestEmptyJSON[[]domain.WorkflowDefinition](t, h, http.MethodGet, "/api/workflows", http.StatusOK)
	seen := 0
	for _, workflow := range listed {
		if workflow.ID != repo.GenericBackendDeliveryWorkflowID {
			continue
		}
		seen++
		if !workflow.Generic {
			t.Fatalf("list returned the legacy row instead of the template: %+v", workflow)
		}
	}
	if seen != 1 {
		t.Fatalf("list returned %d entries for the reserved id, want 1", seen)
	}
	// Bootstrap (the Studio first paint) must apply the same rule.
	bootstrap := requestEmptyJSON[struct {
		Workflows []domain.WorkflowDefinition `json:"workflows"`
	}](t, h, http.MethodGet, "/api/bootstrap", http.StatusOK)
	bootstrapSeen := 0
	for _, workflow := range bootstrap.Workflows {
		if workflow.ID != repo.GenericBackendDeliveryWorkflowID {
			continue
		}
		bootstrapSeen++
		if !workflow.Generic {
			t.Fatalf("bootstrap returned the legacy row instead of the template: %+v", workflow)
		}
	}
	if bootstrapSeen != 1 {
		t.Fatalf("bootstrap returned %d entries for the reserved id, want 1", bootstrapSeen)
	}
	// The legacy row is untouched in the store (no silent data deletion) and
	// the template stays read-only for writes.
	if !workflowRowExists(t, s, repo.GenericBackendDeliveryWorkflowID) {
		t.Fatal("legacy row must not be deleted by the read path")
	}
	if code := doStatus(h, http.MethodDelete, "/api/workflows/"+repo.GenericBackendDeliveryWorkflowID); code != http.StatusConflict {
		t.Fatalf("delete on a reserved id = %d, want 409", code)
	}
}

// Generic templates run by reference: the run must carry a project (sandbox,
// repositories and MCP bindings hang off it), and a legacy colliding row
// occupying the reserved id must never be executed — the catalog definition
// is what runs, matching what Studio displays.
func TestGenericTemplateRunsDirectlyByReference(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	// A legacy physical collision must not turn a reserved template ID into an
	// executable project copy.
	legacy := domain.WorkflowDefinition{ID: repo.GenericBackendDeliveryWorkflowID, Name: "Legacy", ProjectID: "alpha", SandboxProfileID: privateHTTPNativeSandbox(t, s, "alpha")}
	if err := putHistoricalHTTPPayload(s, "workflows", legacy.ID, legacy.Name, legacy); err != nil {
		t.Fatal(err)
	}
	detail := requestEmptyJSON[domain.WorkflowDefinition](t, h, http.MethodGet, "/api/workflows/"+legacy.ID, http.StatusOK)
	if !detail.Generic || detail.Name == legacy.Name {
		t.Fatal("reserved template was shadowed")
	}
	for _, project := range []string{"alpha", "beta"} {
		requestJSON[map[string]any](t, h, http.MethodPost, "/api/runs",
			map[string]any{"workflowId": legacy.ID, "projectId": project, "input": "inspect"}, http.StatusForbidden)
	}
	if len(s.Runs()) != 0 {
		t.Fatal("direct template use created a run")
	}
}

func TestGenericTemplatesAndCopiesRunWithoutRepository(t *testing.T) {
	for _, id := range []string{repo.GenericProductDeliveryWorkflowID, repo.GenericBackendDeliveryWorkflowID, repo.GenericFrontendDeliveryWorkflowID} {
		for _, clone := range []bool{false, true} {
			name := id
			if clone {
				name += "/copy"
			}
			t.Run(name, func(t *testing.T) {
				h, s := newGenericTemplateServer(t)
				project, _ := s.Project("alpha")
				project.OwnerID = 1
				if err := s.PutProject(project); err != nil {
					t.Fatal(err)
				}
				template, _ := s.GenericTemplateByWorkflow(id)
				// A real script verifies workspace execution and artifact delivery
				// without a model key, Git credentials, or a Docker daemon.
				template.Workflow.SandboxProfileID = "test-native"
				template.Workflow.Nodes = []domain.WorkflowNode{{ID: "deliver", Type: "script", Name: "Deliver", ScriptLanguage: "shell", Script: "printf '# Delivered\\n' > delivery.md", MaxAttempts: 1, ArtifactOutputs: []domain.ArtifactContract{{Name: "delivery", Path: "delivery.md", Required: true}}}}
				template.Workflow.Edges = nil
				if err := s.PutGenericTemplate(template); err != nil {
					t.Fatal(err)
				}
				workflowID := id
				if clone {
					copied := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost, "/api/workflows/"+id+"/clone", map[string]any{"id": "alpha-copy", "name": "Copy", "projectId": "alpha"}, http.StatusCreated)
					workflowID = copied.ID
					enableHTTPTestCopies(t, s, "single-"+copied.ID, "alpha")
				} else {
					requestJSON[map[string]any](t, h, http.MethodPost, "/api/runs", map[string]any{"workflowId": id, "input": "Inspect", "projectId": "alpha"}, http.StatusForbidden)
					if len(s.Runs()) != 0 {
						t.Fatal("direct template use created a run")
					}
					return
				}
				run := requestJSON[domain.Run](t, h, http.MethodPost, "/api/runs", map[string]any{"workflowId": workflowID, "input": "Run without a repository", "projectId": "alpha"}, http.StatusCreated)
				if len(run.Repositories) != 0 || run.Repository.RepositoryID != "" {
					t.Fatalf("unexpected Git context: %+v", run)
				}
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					current, _ := s.Run(run.ID)
					if current.Status == "succeeded" {
						if len(current.Artifacts) == 0 {
							t.Fatal("workspace delivery was not archived")
						}
						return
					}
					if current.Status == "failed" {
						t.Fatalf("repository-free script failed: %+v", current)
					}
					time.Sleep(20 * time.Millisecond)
				}
				t.Fatal("repository-free delivery did not finish")
			})
		}
	}
}

// First adoption binds the platform default Gongfeng MCP. Re-adopting must
// not overwrite a role that already has a binding — that may be a local edit.
func TestGenericTemplateReadoptKeepsLocalMCPBinding(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	clone := func(id string) domain.WorkflowDefinition {
		return requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost, "/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
			map[string]any{"id": id, "name": id, "projectId": "alpha"}, http.StatusCreated)
	}
	copied := clone("alpha-backend-delivery")
	var mrID string
	for _, n := range copied.Nodes {
		if n.ID == "mr" {
			mrID = n.AgentID
		}
	}
	mr, ok := s.Agent(mrID)
	if !ok || len(mr.MCPServers) != 0 {
		t.Fatal("copy imported source authorization")
	}
	if err := s.PutMCPServer(domain.MCPServerDefinition{ID: "custom-mcp", Name: "Custom", Scope: "project", ProjectID: "alpha", Transport: "http", URL: "https://fixture.invalid/mcp"}); err != nil {
		t.Fatal(err)
	}
	mr.MCPServers = []string{"custom-mcp"}
	if err := s.PutAgent(mr); err != nil {
		t.Fatal(err)
	}
	clone(copied.ID)
	after, _ := s.Agent(mrID)
	if len(after.MCPServers) != 1 || after.MCPServers[0] != "custom-mcp" {
		t.Fatal("retry overwrote a local binding")
	}
	second := clone("alpha-second")
	for _, n := range second.Nodes {
		if n.ID == "mr" {
			role, _ := s.Agent(n.AgentID)
			if n.AgentID == mrID || len(role.MCPServers) != 0 {
				t.Fatal("new copy borrowed another copy's authorization")
			}
		}
	}
}

func TestGenericTemplateAdoptFailureKeepsAssetsForRetry(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	original := domain.WorkflowDefinition{ID: "conflicting-id", Name: "已有 LOOP", ProjectID: "alpha", SandboxProfileID: privateHTTPNativeSandbox(t, s, "alpha")}
	if err := s.PutWorkflow(original); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		return len(s.Agents()) + len(s.Rules()) + len(s.Skills()) + len(s.Sandboxes()) + len(s.Workflows())
	}
	before := count()
	body := map[string]string{"id": original.ID, "name": "Copy", "projectId": "alpha"}
	path := "/api/workflows/" + repo.GenericBackendDeliveryWorkflowID + "/clone"
	requestJSON[map[string]any](t, h, http.MethodPost, path, body, http.StatusConflict)
	if count() != before {
		t.Fatal("failed transaction left orphaned copy assets")
	}
	saved, _ := s.Workflow(original.ID)
	if saved.Name != original.Name {
		t.Fatal("collision overwrote the existing workflow")
	}
	if err := s.DeleteWorkflow(original.ID); err != nil {
		t.Fatal(err)
	}
	copied := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost, path, body, http.StatusCreated)
	after := count()
	retried := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost, path, body, http.StatusCreated)
	if copied.ID != retried.ID || count() != after {
		t.Fatal("successful retry duplicated assets")
	}
}

func TestGenericTemplateCloneThenEditIsAllowed(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	copied := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
		map[string]any{"id": "alpha-backend-delivery", "name": "后端交付", "projectId": "alpha"},
		http.StatusCreated)
	copied.Description = "本地调整"
	saved := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPut, "/api/workflows", copied, http.StatusOK)
	if saved.Description != "本地调整" {
		t.Fatalf("adopted workflow is not editable: %+v", saved)
	}
	if _, ok := s.Workflow(copied.ID); !ok {
		t.Fatal("adopted workflow was not persisted")
	}
}

func TestPlatformAdminCanEditGenericTemplate(t *testing.T) {
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "example-admin")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "generic-admin-session-secret")
	h, s := newGenericTemplateServer(t)
	if err := s.PutUser(domain.User{LoginName: "example-admin", ChineseName: "Robert"}); err != nil {
		t.Fatal(err)
	}
	admin, _ := s.UserByLoginName("example-admin")
	if !s.IsPlatformAdmin(admin.LoginName) {
		t.Fatal("example-admin must be a platform admin")
	}
	detail := requestJSONAuthed[domain.WorkflowDefinition](t, h, admin, http.MethodGet,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID, nil, http.StatusOK)
	detail.Description = "admin patched the platform template"
	saved := requestJSONAuthed[domain.WorkflowDefinition](t, h, admin, http.MethodPut, "/api/workflows", detail, http.StatusOK)
	if saved.Description != "admin patched the platform template" || !saved.Generic {
		t.Fatalf("admin save = %+v", saved)
	}
	if workflowRowExists(t, s, repo.GenericBackendDeliveryWorkflowID) {
		t.Fatal("admin edit must stay in generic_templates, not workflows")
	}
	got, ok := s.GenericTemplateByWorkflow(repo.GenericBackendDeliveryWorkflowID)
	if !ok || got.Workflow.Description != "admin patched the platform template" {
		t.Fatalf("stored template was not updated: %+v", got.Workflow)
	}
	if err := s.PutUser(domain.User{LoginName: "alice", ChineseName: "爱丽丝"}); err != nil {
		t.Fatal(err)
	}
	alice, _ := s.UserByLoginName("alice")
	requestJSONAuthed[map[string]string](t, h, alice, http.MethodPut, "/api/workflows", domain.WorkflowDefinition{
		ID: repo.GenericBackendDeliveryWorkflowID, Name: "hijack", SandboxProfileID: "test-native",
	}, http.StatusConflict)
	published := requestJSONAuthed[domain.WorkflowDefinition](t, h, admin, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/publish", map[string]any{}, http.StatusOK)
	if published.Version < 2 {
		t.Fatalf("admin publish version = %d", published.Version)
	}

	first := published.Nodes[0].ID
	published.Status = "draft"
	published.Edges = append(published.Edges, domain.WorkflowEdge{Source: first, Target: first})
	draft := requestJSONAuthed[domain.WorkflowDefinition](t, h, admin, http.MethodPut, "/api/workflows", published, http.StatusOK)
	body := requestJSONAuthed[map[string]string](t, h, admin, http.MethodPost,
		"/api/workflows/"+draft.ID+"/publish", nil, http.StatusBadRequest)
	if !strings.Contains(body["error"], "workflow must be a DAG") {
		t.Fatalf("invalid generic publish returned %q", body["error"])
	}
	stored, _ := s.Workflow(draft.ID)
	if stored.Status != "draft" || stored.Revision != draft.Revision || stored.PublishedRevision != draft.PublishedRevision {
		t.Fatalf("rejected publication changed generic draft metadata: %+v", stored)
	}
}

func TestPutGenericTemplateAgentRequiresExplicitModel(t *testing.T) {
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "example-admin")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "generic-admin-session-secret")
	h, s := newGenericTemplateServer(t)
	if err := s.PutUser(domain.User{LoginName: "example-admin", ChineseName: "Admin"}); err != nil {
		t.Fatal(err)
	}
	admin, ok := s.UserByLoginName("example-admin")
	if !ok {
		t.Fatal("platform administrator was not saved")
	}
	path := "/api/workflows/" + repo.GenericBackendDeliveryWorkflowID + "/agents"
	role := domain.AgentDefinition{ID: repo.GenericAgentReview, Name: "Review", ExecutorID: "opencode", Model: "example-model"}
	saved := requestJSONAuthed[domain.AgentDefinition](t, h, admin, http.MethodPut, path, role, http.StatusOK)
	if saved.Model != role.Model {
		t.Fatalf("saved model = %q, want %q", saved.Model, role.Model)
	}

	invalid := saved
	invalid.Model = ""
	errBody := requestJSONAuthed[map[string]string](t, h, admin, http.MethodPut, path, invalid, http.StatusBadRequest)
	if !strings.Contains(errBody["error"], "需要指定模型") {
		t.Fatalf("missing model error = %q", errBody["error"])
	}
	// The invalid update must not advance the version or otherwise change the role.
	requestJSONAuthed[domain.AgentDefinition](t, h, admin, http.MethodPut, path, saved, http.StatusOK)
}

func TestGenericTemplateAgentsAreNotTheCurrentProjectCatalog(t *testing.T) {
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "example-admin")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "generic-admin-session-secret")
	h, s := newGenericTemplateServer(t)
	if err := s.PutUser(domain.User{LoginName: "example-admin", ChineseName: "Robert"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAgent(domain.AgentDefinition{
		ID: repo.GenericAgentReview, Name: "SkillHub 独立评审", ProjectID: "alpha",
		Prompt: "this is the project copy", Version: 3,
	}); err != nil {
		t.Fatal(err)
	}
	listed := requestEmptyJSON[[]domain.AgentDefinition](t, h, http.MethodGet,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/agents", http.StatusOK)
	var review *domain.AgentDefinition
	for index := range listed {
		if listed[index].ID == repo.GenericAgentReview {
			review = &listed[index]
		}
	}
	if review == nil || review.ProjectID != "" || review.Name == "SkillHub 独立评审" || review.Prompt == "this is the project copy" {
		t.Fatalf("editor must load the bundled template role, not the project catalog: %+v", listed)
	}
	admin, _ := s.UserByLoginName("example-admin")
	review.Prompt = "platform-only review brief"
	saved := requestJSONAuthed[domain.AgentDefinition](t, h, admin, http.MethodPut,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/agents", *review, http.StatusOK)
	if saved.Prompt != "platform-only review brief" || saved.ProjectID != "" {
		t.Fatalf("admin role save = %+v", saved)
	}
	projectCopy, _ := s.Agent(repo.GenericAgentReview)
	if projectCopy.Prompt != "this is the project copy" {
		t.Fatalf("saving the template role overwrote the project catalog: %+v", projectCopy)
	}
	if err := s.PutUser(domain.User{LoginName: "alice", ChineseName: "爱丽丝"}); err != nil {
		t.Fatal(err)
	}
	alice, _ := s.UserByLoginName("alice")
	requestJSONAuthed[map[string]string](t, h, alice, http.MethodPut,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/agents", *review, http.StatusConflict)
}

func TestPlatformAdminsAPIIsConfigurable(t *testing.T) {
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "example-admin")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "generic-admin-session-secret")
	h, s := newGenericTemplateServer(t)
	if err := s.PutUser(domain.User{LoginName: "example-admin", ChineseName: "Robert"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutUser(domain.User{LoginName: "alice", ChineseName: "爱丽丝"}); err != nil {
		t.Fatal(err)
	}
	admin, _ := s.UserByLoginName("example-admin")
	alice, _ := s.UserByLoginName("alice")
	requestJSONAuthed[map[string]string](t, h, alice, http.MethodGet, "/api/platform/admins", nil, http.StatusForbidden)
	listed := requestJSONAuthed[[]repo.PlatformAdminRecord](t, h, admin, http.MethodGet, "/api/platform/admins", nil, http.StatusOK)
	if len(listed) == 0 {
		t.Fatal("admin list must include builtin owners")
	}
	afterGrant := requestJSONAuthed[[]repo.PlatformAdminRecord](t, h, admin, http.MethodPut, "/api/platform/admins",
		map[string]any{"loginName": "alice", "role": "admin"}, http.StatusOK)
	found := false
	for _, rec := range afterGrant {
		if rec.LoginName == "alice" && rec.Revocable {
			found = true
		}
	}
	if !found {
		t.Fatalf("granted alice missing: %+v", afterGrant)
	}
	if !s.IsPlatformAdmin("alice") {
		t.Fatal("alice should be platform admin after grant")
	}
}

func TestPutDeletedWorkflowIsRejected(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	created := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPut, "/api/workflows", domain.WorkflowDefinition{
		ID: "deleted-sop", Name: "Issue修复·沙箱", ProjectID: "alpha", SandboxProfileID: privateHTTPNativeSandbox(t, s, "alpha"),
	}, http.StatusOK)
	if err := s.DeleteWorkflow(created.ID); err != nil {
		t.Fatal(err)
	}
	// A stale editor tab resubmits the payload it loaded, which still carries a
	// revision. That must not recreate the deleted row.
	requestJSON[map[string]string](t, h, http.MethodPut, "/api/workflows", domain.WorkflowDefinition{
		ID: created.ID, Name: created.Name, Status: "published", Version: 6, Revision: created.Revision, SandboxProfileID: "test-native",
	}, http.StatusConflict)
	if workflowRowExists(t, s, created.ID) {
		t.Fatal("deleted workflow was resurrected by a stale save")
	}
	recreated := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPut, "/api/workflows", domain.WorkflowDefinition{
		ID: created.ID, Name: "Recreated", ProjectID: "alpha", SandboxProfileID: privateHTTPNativeSandbox(t, s, "alpha"),
	}, http.StatusOK)
	if recreated.Revision != 1 || recreated.ProjectID != "alpha" {
		t.Fatalf("recreate = %+v", recreated)
	}
}

func TestProductAndFrontendGenericTemplatesAreListed(t *testing.T) {
	h, _ := newGenericTemplateServer(t)
	for _, id := range []string{repo.GenericProductDeliveryWorkflowID, repo.GenericFrontendDeliveryWorkflowID} {
		detail := requestEmptyJSON[domain.WorkflowDefinition](t, h, http.MethodGet, "/api/workflows/"+id, http.StatusOK)
		if !detail.Generic || detail.ID != id || len(detail.Nodes) == 0 {
			t.Fatalf("template %q = %+v", id, detail)
		}
	}
}

// Execute the installation rows in an isolated SQLite catalog, translating only
// the MySQL insert, timestamp and string escaping conventions.
func installDeliveryCatalog(t *testing.T, s *repo.Store) {
	t.Helper()
	raw, err := os.ReadFile("../../migrations/seed/001_public_catalog.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "INSERT IGNORE INTO generic_templates ") {
			continue
		}
		query := strings.NewReplacer("INSERT IGNORE", "INSERT OR IGNORE", "UTC_TIMESTAMP()", "CURRENT_TIMESTAMP", "\\\\", "\\").Replace(line)
		if err := s.DB.Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func TestFullDeliveryInstallUseAndCopy(t *testing.T) {
	s, err := openPrivateHTTPTestStore()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	e := engine.New(s, nil)
	e.ConfigureExecution("isolated", "isolated", time.Minute, false)
	h := New(s, e, tracker.NewService(), "", "")
	installDeliveryCatalog(t, s)
	installDeliveryCatalog(t, s)
	if len(s.GenericTemplates()) != 6 {
		t.Fatal("legacy catalog installation is not idempotent")
	}
	root := requestEmptyJSON[domain.WorkflowDefinition](t, h, "GET", "/api/workflows/"+repo.GenericFullDeliveryWorkflowID, 200)
	for _, node := range root.Nodes {
		if node.Type == "sop" {
			child := requestEmptyJSON[domain.WorkflowDefinition](t, h, "GET", "/api/workflows/"+node.SOPWorkflowID, 200)
			if !child.Generic || child.ID != node.SOPWorkflowID {
				t.Fatal("legacy catalog changed")
			}
		}
	}
	p := requestJSON[domain.Project](t, h, "POST", "/api/projects", domain.Project{ID: "demo", Name: "Demo", OwnerID: 1}, 200)
	if p.WorkflowID != "" {
		t.Fatal("new project selected a legacy default")
	}
	for _, id := range []string{repo.GenericFullDeliveryWorkflowID, repo.DeliveryProductID, repo.DeliveryArchitectureID, repo.DeliveryDevelopmentID, repo.DeliveryTestingTemplateID, repo.DeliveryAcceptanceID} {
		requestJSON[map[string]any](t, h, "POST", "/api/workflows/"+id+"/clone", map[string]string{"id": "no-legacy-copy", "name": "No", "projectId": p.ID}, 409)
		if _, err := e.StartWithRepositoriesContext(id, "new use", nil, domain.TelemetryContext{ProjectID: p.ID}); err == nil {
			t.Fatalf("legacy start accepted %s", id)
		}
	}
	if _, exists := s.Workflow(repo.DeliveryTestingID(p.ID)); exists || len(s.Runs()) != 0 {
		t.Fatal("rejected use created QA or a run")
	}
	if _, exists := s.Workflow("no-legacy-copy"); exists {
		t.Fatal("rejected copy wrote a workflow")
	}
}

func TestFullDeliveryLegacyBindingsAndDefects(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	const main = repo.GenericFullDeliveryWorkflowID
	old, _ := s.Project("alpha")
	old.WorkflowID = repo.GenericProductDeliveryWorkflowID
	if err := s.DB.Table("projects").Where("id = ?", old.ID).Update("payload", mustJSONTest(old)).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.PutGenericTemplate(repo.GenericTemplate{Workflow: domain.WorkflowDefinition{ID: "issue-fix-production", Name: "legacy"}}); err != nil {
		t.Fatal(err)
	}
	installDeliveryCatalog(t, s)
	old, _ = s.Project("alpha")
	if old.WorkflowID != repo.GenericProductDeliveryWorkflowID {
		t.Fatal("old project changed")
	}
	for _, id := range []string{repo.GenericProductDeliveryWorkflowID, repo.GenericFrontendDeliveryWorkflowID, repo.GenericBackendDeliveryWorkflowID, "issue-fix-production"} {
		if w, ok := s.Workflow(id); !ok || !w.Generic {
			t.Fatalf("cannot resolve %s", id)
		}
	}
	requestJSON[map[string]any](t, h, "POST", "/api/workflows/"+main+"/clone", map[string]string{"id": "other-copy", "name": "Copy", "projectId": "beta"}, 409)
	if _, ok := s.Workflow("other-copy"); ok {
		t.Fatal("legacy clone persisted")
	}
	list := requestEmptyJSON[[]domain.WorkflowDefinition](t, h, http.MethodGet, "/api/workflows", 200)
	count := 0
	for _, wf := range list {
		if repo.IsProjectTestingStage(wf) {
			t.Fatal("leaked private stage")
		}
		if wf.Generic {
			count++
			if wf.ID != main && !repo.IsDeliveryStage(wf.ID) {
				t.Fatalf("leaked %s", wf.ID)
			}
		}
	}
	if count != 6 {
		t.Fatal("missing or duplicated 00–05")
	}
	for _, source := range []string{"local", "gongfeng"} {
		bug := domain.Issue{ID: "bug-" + source, Source: source, Kind: "issue", ProjectID: "alpha", Title: "Bug"}
		if err := s.PutSyncedIssue(bug); err != nil {
			t.Fatal(err)
		}
		saved, _ := s.Issue(bug.ID)
		if saved.WorkflowID != "" {
			t.Fatalf("defect inherited %s", saved.WorkflowID)
		}
		_, err := planIssueDispatch(&deps{repo: s}, dispatchRequest{}, saved, old.OwnerID)
		if err == nil || !strings.Contains(err.Error(), "请先选择 LOOP") {
			t.Fatalf("no selection prompt: %v", err)
		}
		saved.WorkflowID = "issue-fix-production"
		if err := s.DB.Table("issues").Where("id = ?", saved.ID).Update("payload", mustJSONTest(saved)).Error; err != nil {
			t.Fatal(err)
		}
		if err := s.PutSyncedIssue(bug); err != nil {
			t.Fatal(err)
		}
		if v, _ := s.Issue(bug.ID); v.WorkflowID != saved.WorkflowID {
			t.Fatal("lost explicit choice on sync")
		}
	}
}

func TestFullDeliveryProjectPermissionsAndRollback(t *testing.T) {
	t.Setenv("AGENTFLOW_SESSION_SECRET", "isolated-delivery-test")
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	h, s := newGenericTemplateServer(t)
	installDeliveryCatalog(t, s)
	const main = repo.GenericFullDeliveryWorkflowID
	owner, _ := s.User(1)
	viewer := domain.User{ID: 91, LoginName: "demo-reader"}
	if err := s.PutUser(viewer); err != nil {
		t.Fatal(err)
	}
	project := domain.Project{ID: "only-here", Name: "Here", OwnerID: owner.ID, Members: []domain.ProjectMember{{UserID: viewer.ID, Role: "viewer"}}}
	if err := s.PutProject(project); err != nil {
		t.Fatal(err)
	}
	payload := map[string]string{"projectId": project.ID, "id": "only-copy", "name": "Local"}
	requestJSONAuthed[map[string]any](t, h, viewer, "POST", "/api/workflows/"+main+"/clone", payload, 403)
	if workflowRowExists(t, s, repo.DeliveryTestingID(project.ID)) {
		t.Fatal("unauthorized side effect")
	}
	requestJSONAuthed[map[string]any](t, h, owner, "POST", "/api/workflows/"+main+"/clone", payload, 409)
	if workflowRowExists(t, s, "only-copy") || workflowRowExists(t, s, repo.DeliveryTestingID(project.ID)) {
		t.Fatal("refused legacy copy left assets")
	}
	qa, _ := s.Workflow(repo.DeliveryTestingTemplateID)
	qa.ID, qa.ProjectID, qa.Generic = repo.DeliveryTestingID(project.ID), project.ID, false
	if err := putHistoricalHTTPPayload(s, "workflows", qa.ID, qa.Name, qa); err != nil {
		t.Fatal(err)
	}
	other := domain.User{ID: 92, LoginName: "outsider"}
	if err := s.PutUser(other); err != nil {
		t.Fatal(err)
	}
	requestJSONAuthed[map[string]any](t, h, other, "GET", "/api/workflows/"+repo.DeliveryTestingID(project.ID), nil, 403)
	incomplete := domain.Project{ID: "incomplete", Name: "Incomplete", WorkflowID: main}
	if err := s.DB.Exec("DELETE FROM generic_templates WHERE id=?", main+"-product").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.BindDeliveryProject(incomplete, true, true); err == nil {
		t.Fatal("accepted incomplete template")
	}
	if _, ok := s.Project(incomplete.ID); ok || workflowRowExists(t, s, repo.DeliveryTestingID(incomplete.ID)) {
		t.Fatal("partial project save")
	}
}

// Exercise the real structured reply parser, confirmation drafts and HTTP
// dispatch. No model, network checkout or executor should run in this test.
func TestAssistantDeliverySelectionAndDispatch(t *testing.T) {
	s, err := openPrivateHTTPTestStore()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	installDeliveryCatalog(t, s)
	e := engine.New(s, nil)
	e.ConfigureExecution("isolated", "isolated", time.Minute, false)
	h := New(s, e, tracker.NewService(), "", "")
	e.SelectSOPSandbox = nil // do not invoke the assistant CLI for sandbox selection
	a := assistantHandlers{deps: &deps{repo: s, engine: e}}
	base, _ := s.Project("platform")
	p := requestJSON[domain.Project](t, h, "POST", "/api/projects", domain.Project{ID: "standalone", Key: "STG", Name: "Stage", OwnerID: base.OwnerID}, 200)
	box := repo.GenericDockerSandbox()
	box.ID, box.ProjectID, box.Shared = "stage-sandbox", p.ID, false
	if err := s.PutSandbox(box); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateUserCredentials(p.OwnerID, repo.UserCredentialUpdate{CodexAPIKey: "fixture-only", AssistantDefaults: &domain.AssistantDefaults{Executor: "codex"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRepository(domain.Repository{ID: "stage-code", ProjectID: p.ID, Name: "Code", CloneURL: "https://example.test/stage.git", DefaultBranch: "main", PreferredSandboxID: box.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGitHTTPCredential(p.OwnerID, "", domain.GitHTTPCredentialSecret{GitHTTPCredential: domain.GitHTTPCredential{Host: "example.test", Platform: domain.GitPlatformOther}, Token: "fixture-only"}); err != nil {
		t.Fatal(err)
	}
	deliveryProbeFixture(t, s, e, p)
	draft := func(text string, d assistantDraft) (assistantDraft, error) {
		t.Helper()
		ses := &AgentToolSession{ProjectID: p.ID, ChatOwnerID: p.OwnerID, turnMessages: []assistantMessage{{Role: "user", Content: "列表需要支持按日期筛选并且可以清空条件"}, {Role: "user", Content: text}}}
		reply, err := parseSubmitAssistantReplyArgs([]byte(proposalReply(t, d)), p.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err = a.vetProposalDrafts(ses, &reply); err != nil {
			return assistantDraft{}, err
		}
		return reply.Drafts[0], nil
	}
	create := assistantDraft{Tool: "issues_save", Body: json.RawMessage(`{"projectId":"standalone","title":"筛选","description":"列表支持按日期筛选并清空条件","source":"local","kind":"requirement"}`)}
	for _, text := range []string{"帮我梳理需求", "帮我梳理需求，别建单", "他让我出技术方案", "不要帮我实现这个功能", "能出产品方案吗？", "帮我出产品方案还是技术方案", "产品方案已完成，先不开发", "帮我看看原型", "请解释技术方案", "我需要了解产品方案", "帮我出技术方案和测试用例"} {
		if _, err := draft(text, create); err == nil {
			t.Fatalf("%s: write allowed", text)
		}
	}
	if len(s.ProjectIssues(p.ID)) != 0 || len(s.Runs()) != 0 {
		t.Fatal("discussion caused side effects")
	}
	saveOnly, err := draft("只保存需求，不派发", create)
	if err != nil {
		t.Fatal(err)
	}
	var saved domain.Issue
	if err = json.Unmarshal(saveOnly.Body, &saved); err != nil || !saved.WithoutSOP() || saved.AutoDispatch {
		t.Fatalf("save only: %s", saveOnly.Body)
	}
	if _, err := draft("帮我出技术方案", assistantDraft{Tool: "issues_save", Body: json.RawMessage(`{"projectId":"standalone","title":"x","description":"y","workflowId":"generic-full-delivery"}`)}); err == nil {
		t.Fatal("upgraded to full")
	}
	for _, tc := range []struct{ text, id string }{
		{"帮我出产品方案和原型", repo.DeliveryProductID},
		{"帮我出技术方案", repo.DeliveryArchitectureID},
		{"帮我实现这个功能", repo.GenericFullDeliveryWorkflowID},
		{"只开发", repo.DeliveryDevelopmentID},
		{"只测试", repo.DeliveryTestingTemplateID},
		{"只验收", repo.DeliveryAcceptanceID},
	} {
		t.Run(tc.text, func(t *testing.T) {
			proposed := create
			var payload map[string]any
			if err := json.Unmarshal(proposed.Body, &payload); err != nil {
				t.Fatal(err)
			}
			payload["workflowId"] = tc.id
			proposed.Body, _ = json.Marshal(payload)
			bare := &AgentToolSession{ProjectID: p.ID, turnMessages: []assistantMessage{{Role: "user", Content: tc.text}}}
			if err := a.vetProposalDrafts(bare, &assistantReply{Drafts: []assistantDraft{proposed}}); err == nil {
				t.Fatal("created an issue without context")
			}
			card, err := draft(tc.text, proposed)
			if err != nil {
				t.Fatal(err)
			}
			var issue domain.Issue
			if json.Unmarshal(card.Body, &issue) != nil || issue.WorkflowID != tc.id || card.Auto || card.Proposal != nil {
				t.Fatalf("intent changed: %s", card.Body)
			}
			requestJSON[map[string]any](t, h, "PUT", "/api/issues", issue, 400)
			if len(s.ProjectIssues(p.ID)) != 0 || len(s.Runs()) != 0 {
				t.Fatal("refused draft caused side effects")
			}
		})
	}
}

func TestAssistantDeliveryPreservesSelections(t *testing.T) {
	s, err := openPrivateHTTPTestStore()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	installDeliveryCatalog(t, s)
	h := assistantHandlers{deps: &deps{repo: s}}
	p, _ := s.Project("platform")
	p.WorkflowID = repo.DeliveryArchitectureID
	p.SOPBindings, p.SOPPlaybooks = nil, nil
	if err := s.DB.Table("projects").Where("id = ?", p.ID).Update("payload", mustJSONTest(p)).Error; err != nil {
		t.Fatal(err)
	}
	check := func(issue domain.Issue, selected string) error {
		issue.ProjectID, issue.Title, issue.Description, issue.WorkflowID = p.ID, "筛选", "日期筛选", repo.DeliveryProductID
		body, _ := json.Marshal(issue)
		reply := assistantReply{Drafts: []assistantDraft{{Tool: "issues_save", Body: body}}}
		m := assistantMessage{Role: "user", Content: "帮我出产品方案和原型"}
		if selected != "" {
			m.References = []domain.AssistantReference{{Type: "sop", ID: selected}}
		}
		return h.vetProposalDrafts(&AgentToolSession{ProjectID: p.ID, turnMessages: []assistantMessage{{Role: "user", Content: "日期筛选"}, m}}, &reply)
	}
	if err := check(domain.Issue{}, ""); err == nil {
		t.Fatal("ignored project default")
	}
	if err := check(domain.Issue{}, repo.DeliveryProductID); err != nil {
		t.Fatal(err)
	}
	if err := check(domain.Issue{}, repo.DeliveryArchitectureID); err == nil {
		t.Fatal("ignored manual selection")
	}
	for _, issue := range []domain.Issue{{SOPMode: domain.IssueSOPNone}, {Kind: "issue"}, {SOPBindings: []domain.IssueSOPBinding{{WorkflowID: repo.DeliveryProductID}, {WorkflowID: repo.DeliveryArchitectureID}}}} {
		if err := check(issue, repo.DeliveryProductID); err == nil {
			t.Fatal("overrode opted-out, defect or combo selection")
		}
	}
	p, _ = s.Project(p.ID)
	p.BusinessModules = []domain.BusinessModule{{Name: "日期筛选", WorkflowID: repo.DeliveryArchitectureID, RepositoryIDs: []string{"fixture"}, ProductRepositoryID: "fixture", ProductDir: "docs"}}
	if err := s.DB.Table("projects").Where("id = ?", p.ID).Update("payload", mustJSONTest(p)).Error; err != nil {
		t.Fatal(err)
	}
	if err := check(domain.Issue{}, repo.DeliveryProductID); err == nil || !strings.Contains(err.Error(), "业务模块") {
		t.Fatalf("ignored module: %v", err)
	}
	if len(s.ProjectIssues(p.ID)) > 0 || len(s.Runs()) > 0 {
		t.Fatal("draft changed project data")
	}
}

func assistantProposalWorkflowForTest(d assistantDraft) string {
	var v struct{ WorkflowID string }
	_ = json.Unmarshal(d.Body, &v)
	return v.WorkflowID
}

// Synthetic transient Runner transport, no task claims or model calls.
func deliveryProbeFixture(t *testing.T, s *repo.Store, e *engine.Engine, p domain.Project) *string {
	t.Helper()
	r := domain.Runner{ID: "codex-target", Name: "fixture", OwnerUserID: p.OwnerID, OS: "linux", Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionCodexProbe, Runtimes: []domain.RunnerRuntime{{Provider: "codex", Status: domain.RuntimeStatusOnline, AuthMode: domain.RuntimeAuthPersonal, Version: "0.180.0"}, {Provider: "terminal", Status: domain.RuntimeStatusOnline}}}
	if err := s.PutRunner(r); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunnerSharedProjects(r.ID, p.OwnerID, []string{p.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectDefaultRunner(p.OwnerID, p.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	version := "0.180.0"
	e.WorkspaceCheckpointTransport = func(ctx context.Context, run domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		if run.ExecutionContext.ExecutionRunnerID != r.ID || req.Operation != domain.RunnerWorkspaceOperationCodexProbe || req.CodexProbe == nil || req.CodexProbe.OwnerID != p.OwnerID || req.Sandbox != nil || req.RunID != "" {
			t.Errorf("wrong dispatch probe target or payload")
		}
		raw, _ := json.Marshal(domain.CodexSandboxResult{Version: version})
		return domain.RunnerWorkspaceResponse{Status: 200, Payload: raw}, nil
	}
	return &version
}

func mustJSONTest(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
