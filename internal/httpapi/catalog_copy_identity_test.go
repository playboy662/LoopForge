package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

func TestCatalogCopyHTTPReusesSingleBatchAndOverlappingDependencies(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, owner := workbenchFixture(t)
	s := h.repo
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutRule(domain.RuleDefinition{ID: "http-rule", Name: "Same", Shared: true}))
	must(s.PutSkillSnapshot(domain.SkillDefinition{ID: "http-skill", Name: "Same", Shared: true}, []repo.SkillFileInput{{Path: "SKILL.md", Content: []byte("# Same")}, {Path: "bin/test", Content: []byte{0, 255, 4}, Mode: 0755}}, true))
	must(s.PutSandbox(domain.SandboxProfile{ID: "http-box", Name: "Same", Shared: true, Driver: "native"}))
	must(s.PutAgent(domain.AgentDefinition{ID: "http-agent", Name: "Same", Shared: true, Skills: []string{"http-skill"}, Rules: []string{"http-rule"}}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "http-workflow", Name: "Same", Shared: true, SandboxProfileID: "http-box", Nodes: []domain.WorkflowNode{{ID: "work", Type: "agent", AgentID: "http-agent"}}}))
	ch := &catalogHandlers{deps: h.deps}
	g := gin.New()
	g.Use(ch.assetWriteGuard())
	g.POST("/api/catalog/copy", ch.copyCatalog)
	g.POST("/api/agents/:id/clone", ch.agent)
	g.POST("/api/workflows/:id/clone", ch.workflow)
	call := func(user domain.User, path string, body any, want int) []byte {
		t.Helper()
		raw, _ := json.Marshal(body)
		c, _ := workbenchContext(user, "POST", path, bytes.NewBuffer(raw))
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, c.Request)
		if rec.Code != want {
			t.Fatalf("%s got %d want %d: %s", path, rec.Code, want, rec.Body)
		}
		return rec.Body.Bytes()
	}
	var first domain.AgentDefinition
	must(json.Unmarshal(call(owner, "/api/agents/http-agent/clone", map[string]any{"id": "http-first", "name": "First", "projectId": "workbench"}, 201), &first))
	first.Prompt = "Local edit"
	must(s.PutAgent(first))
	_, err := s.SetAgentDisabled(first.ID, false)
	must(err)
	items := []repo.CatalogCopyItem{}
	for kind, id := range map[string]string{"agents": "http-agent", "rules": "http-rule", "skills": "http-skill", "sandboxes": "http-box", "workflows": "http-workflow"} {
		items = append(items, repo.CatalogCopyItem{Kind: kind, ID: id})
	}
	var result repo.CatalogCopyResult
	must(json.Unmarshal(call(owner, "/api/catalog/copy", repo.CatalogCopyRequest{ProjectID: "workbench", RequestID: "http-new-request", Items: items}, 201), &result))
	for _, item := range result.Items {
		if item.Kind == "agents" && item.TargetID != first.ID {
			t.Fatal("batch failed to reuse single clone")
		}
	}
	var again domain.AgentDefinition
	must(json.Unmarshal(call(owner, "/api/agents/http-agent/clone", map[string]any{"id": "http-unused", "name": "Must not rename", "projectId": "workbench"}, 201), &again))
	if again.ID != first.ID || again.Name != first.Name || again.Prompt != "Local edit" || again.Disabled {
		t.Fatal("single clone changed existing copy")
	}
	call(owner, "/api/agents/"+again.ID+"/clone", map[string]any{"id": "http-self", "name": "Self", "projectId": "workbench"}, 201)
	if _, ok := s.Agent("http-self"); ok {
		t.Fatal("same project copied into itself")
	}
	if !bytes.Equal(s.SkillFileContents(first.Skills[0])["bin/test"], []byte{0, 255, 4}) {
		t.Fatal("binary snapshot changed")
	}
	must(s.PutUser(domain.User{LoginName: "copy-no-rights"}))
	stranger, _ := s.UserByLoginName("copy-no-rights")
	call(stranger, "/api/catalog/copy", repo.CatalogCopyRequest{ProjectID: "workbench", RequestID: "denied-copy-request", Items: items}, 403)
	if _, ok := s.Agent("http-unused"); ok {
		t.Fatal("new target was created instead of reuse")
	}
}
