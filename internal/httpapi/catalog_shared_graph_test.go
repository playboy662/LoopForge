package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"bytes"
	"encoding/json"
	"github.com/gin-gonic/gin"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSharedOriginalGraphEditAndIndependentCopies(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, owner := workbenchFixture(t)
	s := h.repo
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	must(s.PutUser(domain.User{LoginName: "regadmin"}))
	admin, _ := s.UserByLoginName("regadmin")
	_, e := s.GrantPlatformAdmin(admin.LoginName)
	must(e)
	must(s.PutProject(domain.Project{ID: "retired", Name: "Retired", OwnerID: admin.ID}))
	now := time.Now()
	must(s.SetProjectArchived("retired", &now, admin.ID))
	ch := &catalogHandlers{deps: h.deps}
	g := gin.New()
	g.Use(ch.assetWriteGuard())
	g.PUT("/api/agents", ch.agents)
	g.PUT("/api/rules", ch.rules)
	g.PUT("/api/workflows", ch.workflows)
	g.POST("/api/workflows/:id/clone", ch.workflow)
	g.POST("/api/agents/:id/clone", ch.agent)
	g.POST("/api/catalog/copy", ch.copyCatalog)
	call := func(u domain.User, method, path string, obj any, want int) []byte {
		t.Helper()
		b, _ := json.Marshal(obj)
		c, _ := workbenchContext(u, method, "/api/"+path, bytes.NewBuffer(b))
		r := httptest.NewRecorder()
		g.ServeHTTP(r, c.Request)
		if want == 0 && r.Code >= 400 {
			return nil
		}
		if r.Code != want {
			var err struct{ Error string }
			json.Unmarshal(r.Body.Bytes(), &err)
			t.Fatalf("%s %s got=%d want=%d %s", method, path, r.Code, want, err.Error)
		}
		return r.Body.Bytes()
	}
	for _, n := range []string{"one", "two"} {
		must(s.PutRule(domain.RuleDefinition{ID: n, Name: n, Content: n, Shared: true, ProjectID: "retired"}))
		must(s.PutSkillSnapshot(domain.SkillDefinition{ID: n, Name: n, Shared: true}, []repo.SkillFileInput{{Path: "SKILL.md", Content: []byte("# skill")}, {Path: "tools/file", Content: []byte{0, 250, 255}, Mode: 0755}}, true))
		must(s.PutSandbox(domain.SandboxProfile{ID: n, Name: n, ProjectID: "retired", Shared: true, Driver: "native"}))
		must(s.PutAgent(domain.AgentDefinition{ID: n, Name: n, Shared: true, ProjectID: "retired", Rules: []string{n}, Skills: []string{n}, Prompt: "v1"}))
		must(s.PutWorkflow(domain.WorkflowDefinition{ID: n, Name: n, Shared: true, ProjectID: "retired", SandboxProfileID: n, Nodes: []domain.WorkflowNode{{ID: "step", Name: "Step", Type: "agent", AgentID: n}}}))
	}
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "group", Name: "Group", Shared: true, ProjectID: "retired", SandboxProfileID: "one", Nodes: []domain.WorkflowNode{{ID: "child", Name: "Child", Type: "sop", SOPWorkflowID: "one"}}}))
	verify := func(id, tag, rev string) {
		t.Helper()
		root, ok := s.Workflow(id)
		if !ok {
			t.Fatal("no root", id)
		}
		child, ok := s.Workflow(root.Nodes[0].SOPWorkflowID)
		if !ok {
			t.Fatal("no child")
		}
		agent, ok := s.Agent(child.Nodes[0].AgentID)
		if !ok || agent.Prompt != rev {
			t.Fatal("role", agent.Prompt)
		}
		rule, _ := s.Rule(agent.Rules[0])
		skill, _ := s.Skill(agent.Skills[0])
		box, _ := s.Sandbox(child.SandboxProfileID)
		if rule.Content != tag || skill.Name != tag || box.Name != tag || root.SandboxProfileID != box.ID || child.Name != tag || !bytes.Equal(s.SkillFileContents(skill.ID)["tools/file"], []byte{0, 250, 255}) {
			t.Fatal("bad binding")
		}
		if root.Shared || child.Shared || agent.Shared || rule.Shared || skill.Shared || box.Shared {
			t.Fatal("shared dependency")
		}
		for _, pid := range []string{root.ProjectID, child.ProjectID, agent.ProjectID, rule.ProjectID, skill.ProjectID, box.ProjectID} {
			if pid != "workbench" {
				t.Fatal("project", pid)
			}
		}
	}
	clone := func(id string) {
		call(owner, "POST", "workflows/group/clone", map[string]string{"id": id, "projectId": "workbench", "name": "copy"}, 201)
	}
	clone("single-copy")
	verify("single-copy", "one", "v1")
	role, _ := s.Agent("two")
	role.Prompt = "v2"
	role.Version++
	call(owner, "PUT", "agents", role, 403)
	call(admin, "PUT", "agents", role, 200)
	root, _ := s.Workflow("group")
	root.Nodes[0].SOPWorkflowID = "two"
	root.SandboxProfileID = "two"
	call(owner, "PUT", "workflows", root, 403)
	before, _ := s.Workflow("group")
	if before.Nodes[0].SOPWorkflowID != "one" {
		t.Fatal("non-admin changed root")
	}
	call(admin, "PUT", "workflows", root, 200)
	updated, _ := s.Workflow("group")
	if updated.Nodes[0].SOPWorkflowID != "two" || updated.SandboxProfileID != "two" || updated.ProjectID != "retired" || !updated.Shared {
		t.Fatal("lost saved graph")
	}
	verify("single-copy", "one", "v1")
	clone("next-copy")
	if _, ok := s.Workflow("next-copy"); ok {
		t.Fatal("repeat clone created another source copy")
	}
	verify("single-copy", "one", "v1")
	var result repo.CatalogCopyResult
	b := call(owner, "POST", "catalog/copy", repo.CatalogCopyRequest{RequestID: "batch-after", ProjectID: "workbench", Items: []repo.CatalogCopyItem{{Kind: "workflows", ID: "group"}}}, 201)
	must(json.Unmarshal(b, &result))
	verify(result.Items[0].TargetID, "one", "v1")
	must(s.PutRule(domain.RuleDefinition{ID: "priv", Name: "Private", ProjectID: "workbench"}))
	role, _ = s.Agent("two")
	role.Rules = []string{"priv"}
	call(admin, "PUT", "agents", role, 400)
	role, _ = s.Agent("two")
	if role.Rules[0] != "two" {
		t.Fatal("private dependence")
	}
	must(s.PutSandbox(domain.SandboxProfile{ID: "priv", Name: "Private", ProjectID: "workbench", Driver: "native"}))
	updated.SandboxProfileID = "priv"
	call(admin, "PUT", "workflows", updated, 400)
}

func TestSharedGlobalRuleBindingsPreserveScope(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, owner := workbenchFixture(t)
	s := h.repo
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutUser(domain.User{LoginName: "global-rule-admin"}))
	admin, _ := s.UserByLoginName("global-rule-admin")
	_, err := s.GrantPlatformAdmin(admin.LoginName)
	must(err)
	ch := &catalogHandlers{deps: h.deps}
	router := gin.New()
	router.Use(ch.assetWriteGuard())
	router.PUT("/api/rules", ch.rules)
	put := func(user domain.User, rule domain.RuleDefinition, want int) {
		t.Helper()
		raw, _ := json.Marshal(rule)
		c, rec := workbenchContext(user, "PUT", "/api/rules", bytes.NewBuffer(raw))
		router.HandleContext(c)
		if rec.Code != want {
			t.Fatalf("rule save: got %d want %d: %s", rec.Code, want, rec.Body)
		}
	}
	for _, w := range []domain.WorkflowDefinition{
		{ID: "global-valid", Name: "Valid", Shared: true, AutoSelectSandbox: true},
		{ID: "global-other", Name: "Other", Shared: true, AutoSelectSandbox: true},
		{ID: "global-archived", Name: "Archived", Shared: true, Status: "archived", AutoSelectSandbox: true},
		{ID: "global-disabled", Name: "Disabled", Shared: true, Disabled: true, AutoSelectSandbox: true},
		{ID: "global-private", Name: "Private", ProjectID: "workbench", AutoSelectSandbox: true},
	} {
		must(s.PutWorkflow(w))
	}
	rule := domain.RuleDefinition{ID: "global-shared", Name: "Scoped", Shared: true, Global: true, WorkflowIDs: []string{"global-valid"}}
	put(admin, rule, 200)
	for _, id := range []string{"global-archived", "global-disabled", "global-private", "missing", "generic-backend-delivery"} {
		t.Run(id, func(t *testing.T) {
			candidate := rule
			candidate.WorkflowIDs = []string{id}
			put(admin, candidate, 400)
			saved, _ := s.Rule(rule.ID)
			if !saved.Global || len(saved.WorkflowIDs) != 1 || saved.WorkflowIDs[0] != "global-valid" {
				t.Fatalf("rejected save changed scope: %+v", saved)
			}
		})
	}
	put(owner, rule, 403)
	// The rule is discovered through the selected workflow and maps only that
	// workflow into the project; no unrelated workflow may become a target.
	result, err := s.CopyCatalog(repo.CatalogCopyRequest{ProjectID: "workbench", RequestID: "global-copy", Items: []repo.CatalogCopyItem{{Kind: "workflows", ID: "global-valid"}}}, func(_ string, shared bool) bool { return shared })
	must(err)
	copy, _ := s.Workflow(result.Items[0].TargetID)
	var copiedRule domain.RuleDefinition
	for _, r := range s.Rules() {
		if r.CopyOrigin != nil && r.CopyOrigin.SourceID == rule.ID {
			copiedRule = r
		}
	}
	if !copiedRule.Global || copiedRule.Shared || copiedRule.ProjectID != "workbench" || len(copiedRule.WorkflowIDs) != 1 || copiedRule.WorkflowIDs[0] != copy.ID {
		t.Fatalf("copy lost scope: %+v", copiedRule)
	}
	// Editing a retained historical archived binding remains possible.
	rule.WorkflowIDs = []string{"global-archived"}
	raw, _ := json.Marshal(rule)
	must(s.DB.Table("rules").Where("id = ?", rule.ID).Update("payload", string(raw)).Error)
	rule.Content = "repair existing definition"
	put(admin, rule, 200)
}
