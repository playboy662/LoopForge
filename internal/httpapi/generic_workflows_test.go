package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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
	for _, project := range []domain.Project{{ID: "alpha", Key: "ALPHA", Name: "Alpha"}, {ID: "beta", Key: "BETA", Name: "Beta"}} {
		if err := s.PutProject(project); err != nil {
			t.Fatal(err)
		}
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
	requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
		map[string]any{"id": "alpha-backend-delivery", "name": "后端交付（复制）", "projectId": "alpha"},
		http.StatusCreated)
	if agent, ok := s.Agent(repo.GenericAgentMR); !ok || agent.ProjectID != "alpha" {
		t.Fatalf("expected alpha to own the plain template role id, got %+v ok=%v", agent, ok)
	}
	if code := doStatus(h, http.MethodDelete, "/api/agents/"+repo.GenericAgentMR); code != http.StatusConflict {
		t.Fatalf("role still used by the adopted copy: delete status = %d, want 409", code)
	}
	requestJSON[map[string]any](t, h, http.MethodPost, "/api/workflows/alpha-backend-delivery/enabled", map[string]bool{"enabled": false}, http.StatusOK)
	if code := doStatus(h, http.MethodDelete, "/api/workflows/alpha-backend-delivery"); code != http.StatusNoContent && code != http.StatusOK {
		t.Fatalf("delete adopted copy status = %d", code)
	}
	// The generic template itself runs its built-in role, never alpha's copy,
	// so it must not pin the project role forever.
	requestJSON[map[string]any](t, h, http.MethodPost, "/api/agents/"+repo.GenericAgentMR+"/enabled", map[string]bool{"enabled": false}, http.StatusOK)
	if code := doStatus(h, http.MethodDelete, "/api/agents/"+repo.GenericAgentMR); code != http.StatusNoContent {
		t.Fatalf("delete orphaned adopted role status = %d, want 204", code)
	}
	if _, ok := s.GenericAgentByID(repo.GenericAgentMR); !ok {
		t.Fatal("template role must survive deleting the project copy")
	}
}

func TestGenericTemplateCloneUsesSelectedSandbox(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	for _, profile := range []domain.SandboxProfile{
		{ID: "project-native", Name: "Native", Driver: "native", ProjectID: "alpha"},
		{ID: "shared-native", Name: "Shared native", Driver: "native", ProjectID: "beta", Shared: true},
		{ID: "private-native", Name: "Private native", Driver: "native", ProjectID: "beta"},
	} {
		if err := s.PutSandbox(profile); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/workflows/" + repo.GenericBackendDeliveryWorkflowID + "/clone"
	for _, sandbox := range []string{"missing", "private-native", "local", "project-native", "shared-native"} {
		id := "copy-" + sandbox
		body := map[string]string{"id": id, "name": id, "projectId": "alpha", "sandboxProfileId": sandbox}
		if sandbox == "missing" || sandbox == "private-native" || sandbox == "local" {
			requestJSON[map[string]string](t, h, http.MethodPost, path, body, http.StatusBadRequest)
			if workflowRowExists(t, s, id) {
				t.Fatalf("created a draft for unavailable sandbox %q", sandbox)
			}
			continue
		}
		copy := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost, path, body, http.StatusCreated)
		if copy.SandboxProfileID != sandbox {
			t.Fatalf("cloned with %q, want %q", copy.SandboxProfileID, sandbox)
		}
	}
}

func TestGenericTemplateCloneCreatesProjectRolesAndRemapsNodes(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	gongfeng := domain.MCPServerDefinition{
		ID: "mcp-61-project-alpha", Name: "Gongfeng MCP", Scope: "project", ProjectID: "alpha",
		MarketID: "61", Transport: "http", URL: "https://mcp-gateway.example.com/gongfeng", Headers: map[string]string{"Authorization": "Bearer tapd-token"},
	}
	if err := s.PutMCPServer(gongfeng); err != nil {
		t.Fatal(err)
	}
	clone := func(id string) domain.WorkflowDefinition {
		return requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost,
			"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
			map[string]any{"id": id, "name": "后端交付（复制）", "owner": "alpha-team", "projectId": "alpha"},
			http.StatusCreated)
	}
	copied := clone("alpha-backend-delivery")
	if copied.ProjectID != "alpha" || copied.Generic || copied.Shared {
		t.Fatalf("adopted workflow scope = %+v", copied)
	}
	if copied.Status != "draft" || copied.Version != 1 {
		t.Fatalf("adopted workflow must start as a fresh draft: %+v", copied)
	}
	if copied.SandboxProfileID != repo.GenericDockerSandboxID {
		t.Fatalf("adopted sandbox = %q, want %s", copied.SandboxProfileID, repo.GenericDockerSandboxID)
	}
	if len(copied.Requirements) == 0 {
		t.Fatal("adopted workflow must keep the dependency declaration")
	}
	if len(copied.Nodes) == 0 {
		t.Fatal("adopted workflow lost its nodes")
	}
	remapped := map[string]string{}
	for _, node := range copied.Nodes {
		if node.Type != "agent" || node.AgentID == "" {
			continue
		}
		agent, found := s.Agent(node.AgentID)
		if !found {
			t.Fatalf("node %s references missing agent %q", node.ID, node.AgentID)
		}
		if agent.ProjectID != "alpha" {
			t.Fatalf("node %s bound to agent from project %q", node.ID, agent.ProjectID)
		}
		remapped[node.AgentID] = node.ID
	}
	if len(remapped) == 0 {
		t.Fatal("adopted workflow has no agent nodes")
	}
	// LoopForge rules and skills must be cloned into the project alongside the
	// roles, and the role bindings must point at the cloned assets.
	for _, id := range []string{repo.GenericRuleCore, repo.GenericRuleBackendProfile} {
		rule, found := s.Rule(id)
		if !found {
			t.Fatalf("template rule %q was not cloned into the project", id)
		}
		if rule.ProjectID != "alpha" || rule.Shared || rule.Content == "" {
			t.Fatalf("cloned rule %q = %+v", id, rule)
		}
	}
	for _, id := range []string{repo.GenericSkillClarifyRequirements, repo.GenericSkillBrainstorming, repo.GenericSkillTechDesign, repo.GenericSkillWritingPlans, repo.GenericSkillKnowledgeDistill} {
		skill, found := s.Skill(id)
		if !found {
			t.Fatalf("template skill %q was not cloned into the project", id)
		}
		if skill.ProjectID != "alpha" || skill.Shared || skill.Content != "" {
			t.Fatalf("cloned skill %q = %+v", id, skill)
		}
		if body, found := s.SkillFileContent(id, "SKILL.md"); !found || len(body) == 0 {
			t.Fatalf("cloned skill %q is missing its SKILL.md", id)
		}
	}
	var coreBindings int
	for _, agent := range s.Agents() {
		if agent.ProjectID != "alpha" {
			continue
		}
		for _, id := range agent.Rules {
			if id == repo.GenericRuleCore {
				coreBindings++
			}
		}
	}
	if coreBindings != 7 {
		t.Fatalf("LoopForge core rule bound by %d project roles, want 7", coreBindings)
	}
	var mrAgentID string
	for _, node := range copied.Nodes {
		if node.ID == "mr" {
			mrAgentID = node.AgentID
		}
	}
	if mrAgentID == "" {
		t.Fatal("adopted workflow lost the MR node")
	}
	mrAgent, _ := s.Agent(mrAgentID)
	foundMCP := false
	for _, id := range mrAgent.MCPServers {
		if id == gongfeng.ID {
			foundMCP = true
		}
	}
	if !foundMCP {
		t.Fatalf("MR agent MCP wiring = %#v, want %q", mrAgent.MCPServers, gongfeng.ID)
	}
	// The template role ids stay stable, so re-adopting reuses the project roles
	// instead of stacking duplicates or overwriting local edits.
	agentsBefore := len(s.Agents())
	if _, ok := s.Agent(repo.GenericAgentMR); !ok {
		t.Fatalf("expected template role id %q in the project", repo.GenericAgentMR)
	}
	clone("alpha-backend-delivery-2")
	if got := len(s.Agents()); got != agentsBefore {
		t.Fatalf("re-adopting created duplicate roles: agents %d -> %d", agentsBefore, got)
	}
	// beta did not get the plain template ids (alpha owns them), so its clones
	// use the deterministic <id>-beta suffix. Adopt now installs the default
	// Gongfeng MCP into beta and wires the MR role to that project copy.
	betaCopy := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
		map[string]any{"id": "beta-backend-delivery", "name": "后端交付（beta）", "projectId": "beta"},
		http.StatusCreated)
	if betaCopy.ProjectID != "beta" {
		t.Fatalf("beta copy = %+v", betaCopy)
	}
	betaGongfeng, ok := s.MCPServer(mcpInstallID("61", "project", "beta"))
	if !ok || betaGongfeng.MarketID != "61" || betaGongfeng.ProjectID != "beta" {
		t.Fatalf("beta should receive the default Gongfeng MCP, got %+v ok=%v", betaGongfeng, ok)
	}
	betaMrAgentID := ""
	for _, node := range betaCopy.Nodes {
		if node.ID != "mr" {
			continue
		}
		agent, _ := s.Agent(node.AgentID)
		if len(agent.MCPServers) != 1 || agent.MCPServers[0] != betaGongfeng.ID {
			t.Fatalf("beta MR agent MCP wiring = %#v, want %q", agent.MCPServers, betaGongfeng.ID)
		}
		betaMrAgentID = node.AgentID
	}
	if betaMrAgentID != repo.GenericAgentMR+"-beta" {
		t.Fatalf("beta MR agent id = %q, want deterministic %q", betaMrAgentID, repo.GenericAgentMR+"-beta")
	}
	if _, found := s.Rule(repo.GenericRuleCore + "-beta"); !found {
		t.Fatal("beta core rule must use the deterministic project-suffixed id")
	}
	// Re-adopting in beta must reuse the deterministic clones instead of
	// stacking a fresh random-suffixed asset set on every adoption.
	betaAssetsBefore := len(s.Agents()) + len(s.Rules()) + len(s.Skills())
	requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
		map[string]any{"id": "beta-backend-delivery-2", "name": "后端交付（beta 2）", "projectId": "beta"},
		http.StatusCreated)
	betaCopy2 := requestEmptyJSON[domain.WorkflowDefinition](t, h, http.MethodGet,
		"/api/workflows/beta-backend-delivery-2", http.StatusOK)
	for _, node := range betaCopy2.Nodes {
		if node.ID != "mr" {
			continue
		}
		if node.AgentID != betaMrAgentID {
			t.Fatalf("second beta adoption re-cloned the MR role: %q != %q", node.AgentID, betaMrAgentID)
		}
	}
	if got := len(s.Agents()) + len(s.Rules()) + len(s.Skills()); got != betaAssetsBefore {
		t.Fatalf("second beta adoption created duplicate assets: %d -> %d", betaAssetsBefore, got)
	}
	// Cloning a generic template requires a concrete project.
	requestJSON[map[string]string](t, h, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
		map[string]any{"id": "orphan", "name": "orphan"}, http.StatusBadRequest)
	// ...and the project must actually exist.
	requestJSON[map[string]string](t, h, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
		map[string]any{"id": "ghost", "name": "ghost", "projectId": "ghost"}, http.StatusBadRequest)
}

// No clone may occupy a generic template id: the store row would shadow the
// built-in template in the detail endpoint. This covers both a regular source
// LOOP and the template itself.
func TestGenericTemplateIDCannotBeTakenByAnyClone(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	requestJSON[domain.WorkflowDefinition](t, h, http.MethodPut, "/api/workflows", domain.WorkflowDefinition{
		ID: "regular-sop", Name: "普通 LOOP", SandboxProfileID: "test-native", ProjectID: "alpha", Nodes: []domain.WorkflowNode{}, Edges: []domain.WorkflowEdge{},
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
	if err := s.PutWorkflow(legacy); err != nil {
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
	// The test only checks admission. Emulate a fresh Docker machine without
	// a local image instead of depending on the developer's cache or CLI.
	bin := t.TempDir()
	t.Setenv("AGENTFLOW_ISOLATED_IMAGE", "")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(`#!/bin/sh
if [ "$1" = image ] && [ "$2" = inspect ]; then
  echo 'Error: No such image' >&2
fi
exit 1
`), 0755); err != nil {
		t.Fatal(err)
	}
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := repo.SeedTestGenericTemplates(s); err != nil {
		t.Fatal(err)
	}
	for _, project := range []domain.Project{{ID: "alpha", Key: "ALPHA", Name: "Alpha", OwnerID: 1, DefaultRepositoryID: "alpha-repo"}} {
		if err := s.PutProject(project); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutRepository(domain.Repository{ID: "alpha-repo", ProjectID: "alpha", Name: "Repo", Provider: "gongfeng", CloneURL: "https://example.test/repo.git", DefaultBranch: "master"}); err != nil {
		t.Fatal(err)
	}
	legacy := domain.WorkflowDefinition{
		ID: repo.GenericBackendDeliveryWorkflowID, Name: "历史同 ID LOOP", SandboxProfileID: "test-native",
		ProjectID: "alpha", Status: "draft", Version: 1, Nodes: []domain.WorkflowNode{}, Edges: []domain.WorkflowEdge{},
	}
	if err := s.PutWorkflow(legacy); err != nil {
		t.Fatal(err)
	}
	eng := engine.New(s, runtime.NewManager(filepath.Join(t.TempDir(), "ws")))
	eng.ConfigureExecution("template-admission-test", "", 0, false)
	h := New(s, eng, tracker.NewService(), "", "")
	path := "/api/workflows/" + repo.GenericBackendDeliveryWorkflowID + "/executor-requirements?projectId=alpha"
	requirements := requestEmptyJSON[[]engine.SOPExecutorRequirement](t, h, http.MethodGet, path, http.StatusOK)
	if len(requirements) != 1 || requirements[0].Configured || requirements[0].Kind != "" {
		t.Fatalf("unconfigured account should see a generic executor requirement: %+v", requirements)
	}
	runInput := map[string]any{"workflowId": repo.GenericBackendDeliveryWorkflowID, "input": "x", "projectId": "alpha"}
	if err := s.PutProject(domain.Project{ID: "no-repo", Name: "No repository", OwnerID: 1}); err != nil {
		t.Fatal(err)
	}
	pending := requestJSON[domain.Run](t, h, http.MethodPost, "/api/runs",
		map[string]any{"workflowId": repo.GenericBackendDeliveryWorkflowID, "input": "x", "projectId": "no-repo"}, http.StatusCreated)
	if len(pending.Repositories) != 0 || pending.Repository.RepositoryID != "" {
		t.Fatalf("run should be admitted without a repository: %+v", pending.Repository)
	}
	for _, node := range pending.WorkflowSnapshot.Nodes {
		if node.Type != "agent" {
			continue
		}
		choice, deferred := pending.WorkflowSnapshot.ExecutorDefaults[node.ID]
		if !deferred || choice.Executor != "" {
			t.Fatalf("node %s should defer executor selection: %+v", node.ID, choice)
		}
	}
	defaults := domain.AssistantDefaults{Executor: "codex", Model: "fixture-model", Effort: "low"}
	baseURL := "http://127.0.0.1:1/v1"
	if _, err := s.UpdateUserCredentials(1, repo.UserCredentialUpdate{CodexAPIKey: "fixture-key", CodexBaseURL: &baseURL, AssistantDefaults: &defaults}); err != nil {
		t.Fatal(err)
	}
	requirements = requestEmptyJSON[[]engine.SOPExecutorRequirement](t, h, http.MethodGet, path, http.StatusOK)
	if len(requirements) != 1 || requirements[0] != (engine.SOPExecutorRequirement{Kind: "codex", Name: "Codex", Configured: true}) {
		t.Fatalf("preflight must find the configured executor: %+v", requirements)
	}
	if err := s.SaveGitHTTPCredential(1, "", domain.GitHTTPCredentialSecret{
		GitHTTPCredential: domain.GitHTTPCredential{Host: "example.test", Platform: domain.GitPlatformOther}, Token: "fixture-only",
	}); err != nil {
		t.Fatal(err)
	}
	run := requestJSON[domain.Run](t, h, http.MethodPost, "/api/runs",
		runInput, http.StatusCreated)
	if run.WorkflowSnapshot.ID != repo.GenericBackendDeliveryWorkflowID || !run.WorkflowSnapshot.Generic {
		t.Fatalf("run should snapshot the catalog template, not the legacy row: %+v", run.WorkflowSnapshot)
	}
	if run.WorkflowSnapshot.SandboxProfileID != repo.GenericDockerSandboxID {
		t.Fatalf("direct generic run sandbox = %q, want %s", run.WorkflowSnapshot.SandboxProfileID, repo.GenericDockerSandboxID)
	}
	for _, node := range run.WorkflowSnapshot.Nodes {
		if node.Type == "agent" && run.WorkflowSnapshot.ExecutorDefaults[node.ID] != defaults {
			t.Fatalf("run did not freeze the selected executor and model for %s: %+v", node.ID, run.WorkflowSnapshot.ExecutorDefaults)
		}
	}
	if run.ExecutionContext.ProjectID != "alpha" {
		t.Fatalf("run should belong to the requesting project: %+v", run.ExecutionContext)
	}
	if run.Repository.RepositoryID != "alpha-repo" {
		t.Fatalf("direct generic run should use the project default repository: %+v", run.Repository)
	}
}

// Repository-free admission applies to every generic template and its copies.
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
					if copied.Edges == nil || len(copied.Edges) != 0 {
						t.Fatalf("single-step copy edges = %#v, want an empty array", copied.Edges)
					}
					workflowID = copied.ID
				}
				run := requestJSON[domain.Run](t, h, http.MethodPost, "/api/runs", map[string]any{"workflowId": workflowID, "input": "Run without a repository", "projectId": "alpha"}, http.StatusCreated)
				if len(run.Repositories) != 0 || run.Repository.RepositoryID != "" {
					t.Fatalf("unexpected Git context: %+v", run)
				}
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					current, _ := s.Run(run.ID)
					// Success is persisted before workspace cleanup. Wait for the
					// scheduler to release its lease before t.TempDir removes the root.
					if current.Status == "succeeded" && current.OwnerInstanceID == "" {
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
				t.Fatal("repository-free delivery or scheduler cleanup did not finish")
			})
		}
	}
}

// First adoption binds the platform default Gongfeng MCP. Re-adopting must
// not overwrite a role that already has a binding — that may be a local edit.
func TestGenericTemplateReadoptKeepsLocalMCPBinding(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	clone := func(id string) domain.WorkflowDefinition {
		return requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost,
			"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
			map[string]any{"id": id, "name": id, "projectId": "alpha"}, http.StatusCreated)
	}
	clone("alpha-backend-delivery")
	mrAgent, _ := s.Agent(repo.GenericAgentMR)
	if len(mrAgent.MCPServers) != 1 || mrAgent.MCPServers[0] != mcpInstallID("61", "project", "alpha") {
		t.Fatalf("first adoption should bind the default Gongfeng MCP: %#v", mrAgent.MCPServers)
	}
	mrAgent.MCPServers = []string{"custom-mcp"}
	mrAgent.UpdatedAt = time.Now().UTC()
	if err := s.PutAgent(mrAgent); err != nil {
		t.Fatal(err)
	}
	clone("alpha-backend-delivery-2")
	mrAgent, _ = s.Agent(repo.GenericAgentMR)
	if len(mrAgent.MCPServers) != 1 || mrAgent.MCPServers[0] != "custom-mcp" {
		t.Fatalf("re-adoption overwrote a local binding: %#v", mrAgent.MCPServers)
	}
}

// A failed workflow persist keeps the cloned assets on purpose: a concurrent
// adoption may already reference them, so deleting would break a healthy LOOP.
// They are pre-created assets — the retry reuses them idempotently.
func TestGenericTemplateAdoptFailureKeepsAssetsForRetry(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	// A colliding row with a higher revision makes PutWorkflow fail with a
	// revision conflict after the assets were already cloned.
	if err := s.PutWorkflow(domain.WorkflowDefinition{
		ID: "conflicting-id", Name: "已有 LOOP", SandboxProfileID: "test-native", ProjectID: "alpha", Revision: 5,
	}); err != nil {
		t.Fatal(err)
	}
	requestJSON[map[string]string](t, h, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
		map[string]any{"id": "conflicting-id", "name": "x", "projectId": "alpha"}, http.StatusBadRequest)
	if _, ok := s.Agent(repo.GenericAgentMR); !ok {
		t.Fatal("MR role must survive a failed adoption")
	}
	if _, ok := s.Rule(repo.GenericRuleCore); !ok {
		t.Fatal("core rule must survive a failed adoption")
	}
	if _, ok := s.Skill(repo.GenericSkillTechDesign); !ok {
		t.Fatal("tech-design skill must survive a failed adoption")
	}
	assetsAfterFailure := len(s.Agents()) + len(s.Rules()) + len(s.Skills())
	// After the collision is gone, the retry succeeds and must reuse the
	// pre-created assets instead of stacking duplicates.
	if err := s.DeleteWorkflow("conflicting-id"); err != nil {
		t.Fatal(err)
	}
	copied := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost,
		"/api/workflows/"+repo.GenericBackendDeliveryWorkflowID+"/clone",
		map[string]any{"id": "alpha-backend-delivery", "name": "x", "projectId": "alpha"}, http.StatusCreated)
	if got := len(s.Agents()) + len(s.Rules()) + len(s.Skills()); got != assetsAfterFailure {
		t.Fatalf("retry created duplicate assets: %d -> %d", assetsAfterFailure, got)
	}
	if _, ok := s.Rule(repo.GenericRuleCore); !ok {
		t.Fatal("retry must reuse the pre-created core rule id")
	}
	var mrAgentID string
	for _, node := range copied.Nodes {
		if node.ID == "mr" {
			mrAgentID = node.AgentID
		}
	}
	if mrAgentID != repo.GenericAgentMR {
		t.Fatalf("retry must reuse the pre-created MR role: %q", mrAgentID)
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
		ID: "deleted-sop", Name: "Issue修复·沙箱", ProjectID: "alpha", SandboxProfileID: "test-native",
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
		ID: created.ID, Name: "Recreated", ProjectID: "alpha", SandboxProfileID: "test-native",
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
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	e := engine.New(s, nil)
	e.ConfigureExecution("isolated", "isolated", time.Minute, false)
	h := New(s, e, tracker.NewService(), "", "")
	parent, _ := s.Project("platform")
	const main = repo.GenericFullDeliveryWorkflowID
	installDeliveryCatalog(t, s)
	installDeliveryCatalog(t, s)
	if len(s.GenericTemplates()) != 6 {
		t.Fatal("fresh catalog must install only six templates")
	}
	root := requestEmptyJSON[domain.WorkflowDefinition](t, h, http.MethodGet, "/api/workflows/"+main, 200)
	for _, node := range root.Nodes {
		if node.Type != "sop" {
			continue
		}
		child := requestEmptyJSON[domain.WorkflowDefinition](t, h, http.MethodGet, "/api/workflows/"+node.SOPWorkflowID, 200)
		if !child.Generic || child.ProjectID != "" || child.Shared || child.ID != node.SOPWorkflowID {
			t.Fatalf("stage %s", node.ID)
		}
		if child.ID == repo.DeliveryTestingTemplateID && engine.ValidateWorkflowRoutingWithStore(s, child) == nil {
			t.Fatal("generic QA must not file defects")
		}
	}
	p := requestJSON[domain.Project](t, h, http.MethodPost, "/api/projects", domain.Project{ID: "local-demo", Key: "DEMO", Name: "Demo", OwnerID: parent.OwnerID}, 200)
	if p.WorkflowID != main {
		t.Fatalf("default %s", p.WorkflowID)
	}
	qa, ok := s.Workflow(repo.DeliveryTestingID(p.ID))
	if !ok || !repo.IsProjectTestingStage(qa) || qa.ProjectID != p.ID || qa.Shared || qa.Generic {
		t.Fatal("QA must belong to target project")
	}
	if err := engine.ValidateWorkflowRoutingWithStore(s, qa); err != nil {
		t.Fatal(err)
	}
	clone := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost, "/api/workflows/"+main+"/clone", map[string]string{"id": "demo-copy", "name": "Copy", "projectId": p.ID}, 201)
	if clone.Generic || clone.ProjectID != p.ID || clone.Nodes[5].SOPWorkflowID != qa.ID || clone.Shared {
		t.Fatalf("copy does not reference private QA")
	}
	if _, err := s.PublishWorkflow(clone.ID); err != nil {
		t.Fatal(err)
	}
	sandbox := repo.GenericDockerSandbox()
	sandbox.ID, sandbox.ProjectID, sandbox.Shared = "private-docker", p.ID, false
	if err := s.PutSandbox(sandbox); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRepository(domain.Repository{ID: "local-code", ProjectID: p.ID, Name: "Code", CloneURL: "https://example.test/demo.git", DefaultBranch: "main", PreferredSandboxID: sandbox.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIssue(domain.Issue{ID: "demo-task", ProjectID: p.ID, Title: "Test", Source: "local", RepositoryID: "local-code"}); err != nil {
		t.Fatal(err)
	}
	task, _ := s.Issue("demo-task")
	if task.WorkflowID != main {
		t.Fatalf("unexpected issue default %s", task.WorkflowID)
	}
	if _, err := s.UpdateUserCredentials(p.OwnerID, repo.UserCredentialUpdate{CodexAPIKey: "fixture-only", AssistantDefaults: &domain.AssistantDefaults{Executor: "codex"}}); err != nil {
		t.Fatal(err)
	}
	deliveryProbeFixture(t, s, e, p)
	ec := domain.TelemetryContext{ProjectID: p.ID, IssueID: task.ID, ResponsibleUserID: p.OwnerID}
	repos := []domain.RepositoryContext{{RepositoryID: "local-code", CloneURL: "https://example.test/demo.git", BaseBranch: "main", WorkBranch: "test"}}
	if _, err := e.PreflightSOPRun(t.Context(), main, repos, ec); err == nil || !strings.Contains(err.Error(), "令牌") {
		t.Fatalf("Git check missing: %v", err)
	}
	if err := s.SaveGitHTTPCredential(p.OwnerID, "", domain.GitHTTPCredentialSecret{GitHTTPCredential: domain.GitHTTPCredential{Host: "example.test", Platform: domain.GitPlatformOther}, Token: "fixture-only"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIssue(domain.Issue{ID: "private-stage", ProjectID: p.ID, Title: "no", WorkflowID: qa.ID}); err == nil {
		t.Fatal("bound private stage directly")
	}
	for _, id := range []string{main, clone.ID} {
		for _, bad := range []domain.TelemetryContext{{ProjectID: p.ID}, {ProjectID: parent.ID, IssueID: task.ID}} {
			if _, err := e.PreflightSOPRun(t.Context(), id, repos, bad); err == nil {
				t.Fatal("missing scope rejection")
			}
		}
		if _, err := e.PreflightSOPRun(t.Context(), id, nil, ec); err == nil {
			t.Fatal("missing repository rejection")
		}
		check, err := e.PreflightSOPRun(t.Context(), id, repos, ec)
		if err != nil {
			t.Fatalf("preflight %s: %v", id, err)
		}
		if len(check.Executors) != 1 || check.Executors[0].Kind != "codex" || !check.Executors[0].Configured {
			t.Fatalf("stage executors: %+v", check.Executors)
		}
	}
	plan := requestEmptyJSON[engine.SOPRunPreflight](t, h, http.MethodPost, "/api/issues/demo-task/dispatch-preflight", 200)
	if plan.Blocker != "" || plan.WorkflowID != main || len(plan.Executors) != 1 {
		t.Fatalf("dispatch plan: %+v", plan)
	}
	if len(s.Runs()) != 0 {
		t.Fatal("preflight wrote a run")
	}
	sent := requestEmptyJSON[domain.Task](t, h, http.MethodPost, "/api/issues/demo-task/dispatch", 201)
	if rr, ok := s.Run(sent.RunID); !ok || rr.WorkflowSnapshot.Nodes[5].SOPWorkflowID != qa.ID || rr.ExecutionContext.IssueID != task.ID {
		t.Fatal("dispatch lost issue scope")
	}
	for _, kind := range []string{"issue", "requirement"} {
		bug := domain.Issue{ID: "issue-" + kind, ProjectID: p.ID, Source: "local", Kind: kind, Title: "test", Status: "todo"}
		if kind == "requirement" {
			bug.SOPMode = domain.IssueSOPNone
		}
		if err := s.PutIssue(bug); err != nil {
			t.Fatal(err)
		}
		if saved, _ := s.Issue(bug.ID); saved.WorkflowID != "" {
			t.Fatal("unexpected implicit workflow")
		}
		for _, endpoint := range []string{"dispatch-preflight", "dispatch"} {
			rejected := requestEmptyJSON[map[string]any](t, h, http.MethodPost, "/api/issues/"+bug.ID+"/"+endpoint, 400)
			if !strings.Contains(rejected["error"].(string), "选择") {
				t.Fatalf("missing selection reason: %v", rejected)
			}
		}
		if s.IssueHasTask(bug.ID) {
			t.Fatal("unselected defect or no-LOOP item was dispatched")
		}
	}
	for _, id := range []string{main, clone.ID} {
		run, err := e.StartWithRepositoriesContext(id, "isolated", repos, ec)
		if err != nil {
			t.Fatalf("admit %s: %v", id, err)
		}
		if run.WorkflowSnapshot.Nodes[5].SOPWorkflowID != qa.ID || run.ExecutionContext.ProjectID != p.ID || run.WorkflowSnapshot.SandboxProfileID != sandbox.ID {
			t.Fatal("admission did not pin project QA and sandbox")
		}
	}
	for _, id := range []string{qa.ID, repo.DeliveryTestingTemplateID, main + "-product"} {
		if _, err := e.StartWithRepositoriesContext(id, "isolated", repos, ec); err == nil {
			t.Fatal("stage started without required handoff or description")
		}
	}
	original, _ := s.Workflow(main)
	if original.Nodes[5].SOPWorkflowID != repo.DeliveryTestingTemplateID {
		t.Fatal("generic definition rewritten")
	}
}

func TestFullDeliveryLegacyBindingsAndDefects(t *testing.T) {
	h, s := newGenericTemplateServer(t)
	const main = repo.GenericFullDeliveryWorkflowID
	old, _ := s.Project("alpha")
	old.WorkflowID = repo.GenericProductDeliveryWorkflowID
	if err := s.PutProject(old); err != nil {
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
	requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost, "/api/workflows/"+main+"/clone", map[string]string{"id": "other-copy", "name": "Copy", "projectId": "beta"}, 201)
	repeated := requestJSON[domain.WorkflowDefinition](t, h, http.MethodPost, "/api/workflows/other-copy/clone", map[string]string{"id": "again", "name": "Again", "projectId": "alpha"}, 201)
	if repeated.Nodes[5].SOPWorkflowID != repo.DeliveryTestingID("alpha") {
		t.Fatal("cross-project copy retained original QA dependency")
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
		if err := s.PutIssue(saved); err != nil {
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
	requestJSONAuthed[domain.WorkflowDefinition](t, h, owner, "POST", "/api/workflows/"+main+"/clone", payload, 201)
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
	s, err := repo.OpenTest()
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
	version := deliveryProbeFixture(t, s, e, p)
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
				t.Fatalf("unexpected save card %s", card.Body)
			}
			issue.ProjectID = p.ID
			if tc.id != repo.DeliveryProductID && tc.id != repo.DeliveryArchitectureID {
				issue.RepositoryID = "stage-code"
			}
			if tc.id == repo.DeliveryTestingTemplateID {
				issue.RepositoryBranches = map[string]string{"stage-code": "topic"}
			}
			issue = requestJSON[domain.Issue](t, h, "PUT", "/api/issues", issue, 200)
			if issue.WorkflowID != tc.id || s.IssueHasTask(issue.ID) {
				t.Fatal("save changed scope or started task")
			}
			d := assistantDraft{Tool: "issues_dispatch", Path: map[string]any{"id": issue.ID}, Body: json.RawMessage(`{}`)}
			if _, err := draft("已完成保存", d); err == nil {
				t.Fatal("a receipt cannot authorize implicit dispatch")
			}
			gateway := &agentToolGateway{deps: a.deps}
			auto := &AgentToolSession{Mode: AgentToolAssistant, ExecMode: assistantExecMode{AutoWrite: true}, ProjectID: p.ID}
			if _, err := gateway.dispatch(t.Context(), auto, agentToolDescriptor{Kind: "agentflow", UpstreamName: "issues_dispatch"}, map[string]any{"path": d.Path}); err == nil || !strings.Contains(err.Error(), "确认卡") {
				t.Fatalf("implicit auto dispatch not intercepted: %v", err)
			}
			dispatch, err := draft(tc.text, d)
			if err != nil || assistantProposalWorkflowForTest(dispatch) != tc.id {
				t.Fatalf("dispatch %s: %v", dispatch.Body, err)
			}
			endpoint := "/api/issues/" + issue.ID + "/dispatch"
			preview := func() engine.SOPRunPreflight {
				return requestJSON[engine.SOPRunPreflight](t, h, "POST", endpoint+"-preflight", dispatch.Body, 200)
			}
			if tc.id == repo.DeliveryAcceptanceID || tc.id == repo.DeliveryTestingTemplateID || tc.id == repo.DeliveryDevelopmentID {
				if check := preview(); check.Blocker == "" {
					t.Fatal("missing input not blocked")
				}
				requestJSON[map[string]any](t, h, "POST", endpoint, dispatch.Body, 409)
				if s.IssueHasTask(issue.ID) {
					t.Fatal("task reserved despite missing handoff")
				}
				if tc.id == repo.DeliveryAcceptanceID {
					return
				}
				files := []repo.IssueAttachment{}
				for i, name := range []string{"design.md", "architecture.md", "schema.md", "cases.md", "build.md", "commits.md", "development.json"} {
					data := []byte("reviewed fixture")
					if name == "development.json" {
						data = []byte(`{"ready":true,"versions":{"stage-code":"0123456789012345678901234567890123456789"}}`)
					}
					files = append(files, repo.IssueAttachment{ID: fmt.Sprintf("att-%d-%d", issue.Number, i), Name: name, Data: data, Kind: repo.IssueAttachmentKindFile, Size: int64(len(data))})
				}
				if _, err := s.AddIssueAttachments(issue.ID, files, 10, 1<<20); err != nil {
					t.Fatal(err)
				}
				if check := preview(); check.Blocker == "" {
					t.Fatal("unconfirmed attachments accepted")
				}
				prev := repo.DeliveryArchitectureID
				if tc.id == repo.DeliveryTestingTemplateID {
					prev = repo.DeliveryDevelopmentID
				}
				w, _ := s.Workflow(prev)
				source := domain.Run{ID: "source-" + issue.ID, Status: "succeeded", WorkflowID: prev, WorkflowSnapshot: w, ExecutionContext: domain.TelemetryContext{IssueID: issue.ID, ProjectID: p.ID}, Nodes: map[string]*domain.NodeRun{}, CreatedAt: time.Now()}
				for _, n := range w.Nodes {
					source.Nodes[n.ID] = &domain.NodeRun{NodeID: n.ID, Attempt: 1, Status: "succeeded"}
				}
				add := func(node, name, path, body string) domain.ReviewFile {
					a := domain.Artifact{ID: fmt.Sprintf("f-%s-%d", issue.ID, len(source.Artifacts)), RunID: source.ID, NodeID: node, Name: name, Path: path, Attempt: 1, Content: body, Size: int64(len(body)), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
					source.Artifacts = append(source.Artifacts, a)
					return domain.ReviewFile{ID: a.ID, SHA256: a.SHA256}
				}
				if prev == repo.DeliveryArchitectureID {
					source.Nodes["lock"].ReviewBatch = &domain.ReviewBatch{Accepted: true, NoDatabaseChange: true, Kind: "technical", Files: []domain.ReviewFile{}}
					f := add("review-pack", fmt.Sprintf("review-%x", sha256.Sum256([]byte("cases/main.md"))), "delivery/confirmed/cases/main.md", "取消后保留仓库")
					source.Nodes["review-pack"].ReviewBatch = &domain.ReviewBatch{Accepted: true, Kind: "cases", Files: []domain.ReviewFile{f}}
				} else {
					add("delivery-input", fmt.Sprintf("review-%x", sha256.Sum256([]byte("cases/main.md"))), "delivery/confirmed/cases/main.md", "取消后保留仓库")
					for _, f := range files {
						if f.Name == "development.json" || f.Name == "build.md" || f.Name == "commits.md" {
							add("handoff", f.Name, "delivery/"+f.Name, string(f.Data))
						}
					}
				}
				if err := s.PutRun(source); err != nil {
					t.Fatal(err)
				}
			}
			if tc.id == repo.DeliveryProductID || tc.id == repo.GenericFullDeliveryWorkflowID {
				*version = "0.171.0"
				prior := len(s.Runs())
				if blocked := preview(); !strings.Contains(blocked.Blocker, "实测 0.171.0") {
					t.Fatalf("missing preview blocker: %s", blocked.Blocker)
				}
				rejected := requestJSON[map[string]any](t, h, "POST", endpoint, dispatch.Body, 409)
				if !strings.Contains(fmt.Sprint(rejected["error"]), "0.177.4") || s.IssueHasTask(issue.ID) || len(s.Runs()) != prior {
					t.Fatalf("reserved work with incompatible sandbox or lost reason: %v", rejected)
				}
				*version = "0.177.4"
			}
			check := preview()
			if check.Blocker != "" || check.WorkflowID != tc.id {
				t.Fatalf("preflight %s: %s", check.WorkflowID, check.Blocker)
			}
			task := requestJSON[domain.Task](t, h, "POST", endpoint, dispatch.Body, 201)
			run, ok := s.RunState(task.RunID)
			effective := tc.id
			if effective == repo.DeliveryTestingTemplateID {
				effective = repo.DeliveryTestingID(p.ID)
			}
			if !ok || task.WorkflowID != tc.id || run.WorkflowID != effective || run.WorkflowSnapshot.ID != effective {
				t.Fatalf("unexpected task/run %s/%s", task.WorkflowID, run.WorkflowID)
			}
			if effective == repo.GenericFullDeliveryWorkflowID {
				if run.WorkflowSnapshot.Nodes[5].SOPWorkflowID != repo.DeliveryTestingID(p.ID) {
					t.Fatal("QA mismatch")
				}
			} else {
				for _, n := range run.WorkflowSnapshot.Nodes {
					if n.Type == "sop" {
						t.Fatal("escaped standalone workflow")
					}
				}
				if len(run.Artifacts) == 0 || run.WorkflowSnapshot.Nodes[0].ID != "receive" || run.WorkflowSnapshot.Nodes[len(run.WorkflowSnapshot.Nodes)-1].ID != "handoff" {
					t.Fatal("handoff missing")
				}
				for _, a := range run.Artifacts {
					if a.Name == "approved.json" || a.Name == "prd.md" {
						t.Fatal("fabricated upstream product")
					}
				}
				if _, err := draft("帮我实现这个功能", d); err == nil {
					t.Fatal("existing stage upgraded silently")
				}
			}
		})
	}
}

func TestAssistantDeliveryPreservesSelections(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	installDeliveryCatalog(t, s)
	h := assistantHandlers{deps: &deps{repo: s}}
	p, _ := s.Project("platform")
	p.WorkflowID = repo.DeliveryArchitectureID
	p.SOPBindings, p.SOPPlaybooks = nil, nil
	if err := s.PutProject(p); err != nil {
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
	if err := s.PutProject(p); err != nil {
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

// Exercise the actual script and approval gates, replacing only the model
// nodes with deterministic local fixture producers in an isolated database.
func TestStandalonePlansStopAtHandoff(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	installDeliveryCatalog(t, s)
	p, _ := s.Project("platform")
	for _, id := range []string{repo.DeliveryProductID, repo.DeliveryArchitectureID, repo.DeliveryDevelopmentID, repo.DeliveryTestingTemplateID, repo.DeliveryAcceptanceID, repo.GenericFullDeliveryWorkflowID} {
		row, ok := s.GenericTemplateByWorkflow(id)
		if !ok {
			t.Fatal("missing template")
		}
		row.Workflow.AutoSelectSandbox = false
		row.Workflow.SandboxProfileID = repo.TestNativeSandboxID
		for i, n := range row.Workflow.Nodes {
			if n.Type != "agent" {
				continue
			}
			n.Type, n.AgentID, n.NodePrompt, n.ScriptLanguage = "script", "", "", "python"
			n.Script = "from pathlib import Path\n"
			for _, out := range n.ArtifactOutputs {
				body := "review fixture"
				switch out.Name {
				case "decision":
					body = `{"ready":true,"reason":"reviewed"}`
				case "results":
					body = `{"executed":1,"defects":[],"port":0,"manualSteps":"verify filter"}`
				}
				n.Script += fmt.Sprintf("Path(%q).write_text(%q)\n", out.Path, body)
			}
			row.Workflow.Nodes[i] = n
		}
		if err := s.PutGenericTemplate(row); err != nil {
			t.Fatal(err)
		}
	}
	// A local-only fixture supplies a distinct, already published working
	// branch. No workflow writes a remote repository.
	dir := gitRepo(t)
	for _, args := range [][]string{{"checkout", "-qb", "topic"}, {"commit", "--allow-empty", "-qm", "隔离测试受测版本"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("fixture: %v %s", err, out)
		}
	}
	p.WorkflowID = repo.DeliveryTestingTemplateID
	if err := s.BindDeliveryProject(p, false, false); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRepository(domain.Repository{ID: "fixture", ProjectID: p.ID, Name: "Test", DefaultBranch: "main", LocalPath: dir}); err != nil {
		t.Fatal(err)
	}
	e := engine.New(s, runtime.NewManagerWithLimit(t.TempDir(), 1))
	for _, issueID := range []string{"plans", "technical"} {
		if err := s.PutIssue(domain.Issue{ID: issueID, ProjectID: p.ID, Title: "Filter", Description: "Filter by date", Source: "local", Kind: "requirement"}); err != nil {
			t.Fatal(err)
		}
		ec := domain.TelemetryContext{ProjectID: p.ID, IssueID: issueID, ResponsibleUserID: p.OwnerID}
		for _, id := range []string{repo.DeliveryProductID, repo.DeliveryArchitectureID, repo.DeliveryDevelopmentID, repo.DeliveryTestingTemplateID, repo.DeliveryAcceptanceID} {
			if issueID == "technical" && id != repo.DeliveryArchitectureID {
				continue
			}
			var repos []domain.RepositoryContext
			if id == repo.DeliveryDevelopmentID || id == repo.DeliveryTestingTemplateID || id == repo.DeliveryAcceptanceID {
				repos = []domain.RepositoryContext{{RepositoryID: "fixture", Name: "Test", LocalPath: dir, BaseBranch: "main", DefaultBranch: "main", WorkBranch: "topic", RequireExistingWorkBranch: true}}
			}
			if _, err := e.PreflightSOPRun(t.Context(), id, repos, ec); err != nil {
				t.Fatalf("%s: %v", id, err)
			}
			started, err := e.StartWithRepositoriesContext(id, "Filter by date", repos, ec)
			if err != nil {
				t.Fatal(err)
			}
			approvals := 0
			deadline := time.Now().Add(35 * time.Second)
			for {
				time.Sleep(30 * time.Millisecond)
				run, ok := s.RunState(started.ID)
				if !ok || time.Now().After(deadline) {
					t.Fatalf("%s timeout %s", id, run.Status)
				}
				if run.Status == "failed" || run.Status == "cancelled" {
					for _, node := range run.Nodes {
						if node.Error != "" {
							t.Log(node.NodeID, node.Error)
						}
					}
					t.Fatalf("%s %s", id, run.Status)
				}
				if run.OwnerInstanceID != "" {
					continue
				}
				if run.Status == "waiting" {
					if id == repo.DeliveryAcceptanceID {
						if run.Nodes["accept"].Status != "waiting_approval" || run.Nodes["mr"].Status == "succeeded" {
							t.Fatal("owner approval bypassed")
						}
						if err := e.Cancel(run.ID); err != nil {
							t.Fatal(err)
						}
						break
					}
					for _, n := range run.Nodes {
						if n.Status == "waiting_approval" {
							if n.Error != "" {
								t.Fatal(n.Error)
							}
							if err := e.ApproveBy(p.OwnerID, run.ID, n.NodeID, "fixture review"); err != nil {
								t.Fatal(n.NodeID, err)
							}
							approvals++
							break
						}
					}
				}
				if run.Status == "succeeded" {
					if id == repo.DeliveryAcceptanceID {
						t.Fatal("did not stop for Owner")
					}
					expected := map[string]int{repo.DeliveryProductID: 1, repo.DeliveryArchitectureID: 2}[id]
					if run.Nodes["handoff"].Status != "succeeded" || approvals != expected {
						t.Fatalf("%s handoff/review mismatch %d", id, approvals)
					}
					approved := false
					for _, a := range run.Artifacts {
						if a.Path == "delivery/approved.json" {
							approved = true
						}
					}
					if (issueID == "plans") != approved {
						t.Fatal("wrong or fabricated upstream review")
					}
					break
				}
			}
		}
	}
	if len(s.Runs()) != 6 {
		t.Fatal("unexpected follow-up")
	}
	// 00 must still execute the same five definitions, in order. Keep MR
	// and completion out of this fixture by stopping at the Owner gate.
	if err := s.PutIssue(domain.Issue{ID: "full", ProjectID: p.ID, Title: "Filter", Description: "Filter by date", Source: "local", Kind: "requirement"}); err != nil {
		t.Fatal(err)
	}
	repositories := []domain.RepositoryContext{{RepositoryID: "fixture", Name: "Test", LocalPath: dir, BaseBranch: "main", DefaultBranch: "main", WorkBranch: "topic", RequireExistingWorkBranch: true}}
	root, err := e.StartWithRepositoriesContext(repo.GenericFullDeliveryWorkflowID, "Filter by date", repositories, domain.TelemetryContext{ProjectID: p.ID, IssueID: "full", ResponsibleUserID: p.OwnerID})
	if err != nil {
		t.Fatal(err)
	}
	approvals := 0
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); {
		time.Sleep(60 * time.Millisecond)
		runs := s.Runs()
		for _, r := range runs {
			if r.ExecutionContext.IssueID != "full" {
				continue
			}
			if r.Status == "failed" || r.Status == "cancelled" {
				for _, n := range r.Nodes {
					if n.Error != "" {
						t.Log(n.NodeID, n.Error)
					}
				}
				t.Fatalf("00 / %s: %s", r.WorkflowID, r.Status)
			}
			if r.OwnerInstanceID != "" || r.Status != "waiting" || r.ExecutionContext.ParentRunID != root.ID {
				continue
			}
			for _, n := range r.Nodes {
				if n.Status != "waiting_approval" {
					continue
				}
				if r.WorkflowID == repo.DeliveryAcceptanceID {
					if approvals != 3 || n.NodeID != "accept" || len(runs) != 12 {
						t.Fatalf("wrong 00 approvals %d, %s, runs %d", approvals, n.NodeID, len(runs))
					}
					if err := e.Cancel(root.ID); err != nil {
						t.Fatal(err)
					}
					return
				}
				if err := e.ApproveBy(p.OwnerID, r.ID, n.NodeID, "fixture review"); err != nil {
					t.Fatal(err)
				}
				approvals++
			}
		}
	}
	t.Fatalf("00 timed out after %d approvals", approvals)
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
