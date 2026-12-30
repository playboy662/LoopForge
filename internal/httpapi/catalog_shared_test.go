package httpapi

import (
	"bytes"
	"encoding/json"
	"testing"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

func TestSharedOriginalManagementUsesStoredIdentity(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, user := workbenchFixture(t)
	admin := domain.User{LoginName: "shared-original-admin"}
	if err := h.repo.PutUser(admin); err != nil {
		t.Fatal(err)
	}
	admin, _ = h.repo.UserByLoginName(admin.LoginName)
	if _, err := h.repo.GrantPlatformAdmin(admin.LoginName); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"", "archived-source"} {
		id := "shared-rule"
		if source != "" {
			id += "-archived"
		}
		original := domain.RuleDefinition{ID: id, Name: "原件", ProjectID: source, Shared: true, Content: "old"}
		if err := h.repo.PutRule(original); err != nil {
			t.Fatal(err)
		}
		updated := original
		updated.Content = "new"
		raw, _ := json.Marshal(updated)
		c, rec := workbenchContext(user, "PUT", "/api/rules", bytes.NewBuffer(raw))
		ch := &catalogHandlers{deps: h.deps}
		ch.rules(c)
		if rec.Code != 403 {
			t.Fatalf("member edited shared original: %d %s", rec.Code, rec.Body)
		}
		c, rec = workbenchContext(admin, "PUT", "/api/rules", bytes.NewBuffer(raw))
		ch.rules(c)
		if rec.Code != 200 {
			t.Fatalf("admin save: %d %s", rec.Code, rec.Body)
		}
		stored, _ := h.repo.Rule(id)
		if stored.Content != "new" || stored.ProjectID != source || !stored.Shared {
			t.Fatal("lost content or provenance", stored)
		}
	}
	private := domain.RuleDefinition{ID: "private-rule", Name: "私有", ProjectID: "other", Content: "private"}
	if err := h.repo.PutRule(private); err != nil {
		t.Fatal(err)
	}
	forged := private
	forged.Shared = true
	forged.ProjectID = "workbench"
	raw, _ := json.Marshal(forged)
	c, rec := workbenchContext(user, "PUT", "/api/rules", bytes.NewBuffer(raw))
	ch := &catalogHandlers{deps: h.deps}
	ch.rules(c)
	if rec.Code != 409 && rec.Code != 403 {
		t.Fatalf("forged ownership accepted: %d", rec.Code)
	}
	stored, _ := h.repo.Rule(private.ID)
	if stored.Shared || stored.Content != "private" || stored.ProjectID != "other" {
		t.Fatal("private record mutated")
	}
	newShared := domain.RuleDefinition{ID: "new-shared", Name: "平台规则", ProjectID: "workbench", Shared: true}
	raw, _ = json.Marshal(newShared)
	c, rec = workbenchContext(admin, "PUT", "/api/rules", bytes.NewBuffer(raw))
	ch.rules(c)
	if rec.Code != 200 {
		t.Fatalf("create shared: %d %s", rec.Code, rec.Body)
	}
	stored, _ = h.repo.Rule(newShared.ID)
	if stored.ProjectID != "" || !stored.Shared {
		t.Fatal("new shared original inherited current project")
	}
}

func TestUnshareOriginalPreservesMissingSourceAndRequiresAdmin(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, member := workbenchFixture(t)
	admin := domain.User{LoginName: "unshare-admin"}
	if err := h.repo.PutUser(admin); err != nil {
		t.Fatal(err)
	}
	admin, _ = h.repo.UserByLoginName(admin.LoginName)
	if _, err := h.repo.GrantPlatformAdmin(admin.LoginName); err != nil {
		t.Fatal(err)
	}
	ch := &catalogHandlers{deps: h.deps}
	for _, source := range []string{"", "removed-source"} {
		for _, kind := range []string{"agents", "rules", "skills"} {
			t.Run(kind+"/"+source, func(t *testing.T) {
				id := "unshare-" + kind + source
				var value any
				var saveErr error
				switch kind {
				case "agents":
					v := domain.AgentDefinition{ID: id, Name: id, ProjectID: source, Shared: true, Disabled: true, ExecutorID: "codebuddy"}
					saveErr = h.repo.PutAgent(v)
					v.Shared = false
					value = v
				case "rules":
					v := domain.RuleDefinition{ID: id, Name: id, ProjectID: source, Shared: true, Disabled: true}
					saveErr = h.repo.PutRule(v)
					v.Shared = false
					value = v
				case "skills":
					v := domain.SkillDefinition{ID: id, Name: id, ProjectID: source, Shared: true, Disabled: true}
					saveErr = h.repo.PutSkill(v)
					v.Shared = false
					value = v
				}
				if saveErr != nil {
					t.Fatal(saveErr)
				}
				body, _ := json.Marshal(value)
				handler := map[string]func(*gin.Context){"agents": ch.agents, "rules": ch.rules, "skills": ch.skills}[kind]
				c, rec := workbenchContext(member, "PUT", "/api/"+kind, bytes.NewBuffer(body))
				handler(c)
				if rec.Code != 403 {
					t.Fatalf("member unshared original: %d %s", rec.Code, rec.Body)
				}
				c, rec = workbenchContext(admin, "PUT", "/api/"+kind, bytes.NewBuffer(body))
				handler(c)
				if rec.Code != 200 {
					t.Fatalf("admin unshare: %d %s", rec.Code, rec.Body)
				}
				owner, shared, exists := ch.catalogStoredIdentity(kind, id)
				if !exists || shared || owner != source {
					t.Fatalf("unshare changed source: %q shared=%v exists=%v", owner, shared, exists)
				}
			})
		}
	}
}

func TestSharingTransitionNeverPublishesPrivateDependencies(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, owner := workbenchFixture(t)
	s := h.repo
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutUser(domain.User{LoginName: "sharing-admin"}))
	admin, _ := s.UserByLoginName("sharing-admin")
	_, err := s.GrantPlatformAdmin(admin.LoginName)
	must(err)
	ch := &catalogHandlers{deps: h.deps}
	router := gin.New()
	router.Use(ch.assetWriteGuard())
	router.PUT("/api/agents", ch.agents)
	router.PUT("/api/workflows", ch.workflows)
	schedules := &scheduleHandlers{deps: h.deps}
	router.GET("/api/schedule-jobs/:id/publish-preview", schedules.previewPublishSharedSchedule)
	router.POST("/api/schedule-jobs/:id/publish", schedules.publishSharedSchedule)
	scheduleRequest := func(method, path string, payload any, want int) []byte {
		t.Helper()
		raw, _ := json.Marshal(payload)
		c, rec := workbenchContext(owner, method, path, bytes.NewBuffer(raw))
		router.HandleContext(c)
		if rec.Code != want {
			t.Fatalf("%s %s got=%d want=%d %s", method, path, rec.Code, want, rec.Body)
		}
		return rec.Body.Bytes()
	}
	call := func(user domain.User, path string, v any, want int) {
		t.Helper()
		raw, _ := json.Marshal(v)
		c, rec := workbenchContext(user, "PUT", path, bytes.NewBuffer(raw))
		router.HandleContext(c)
		if rec.Code != want {
			t.Fatalf("%s got=%d want=%d %s", path, rec.Code, want, rec.Body)
		}
	}
	rule := domain.RuleDefinition{ID: "transition-rule", Name: "Private rule", ProjectID: "workbench"}
	skill := domain.SkillDefinition{ID: "transition-skill", Name: "Private skill", ProjectID: "workbench", Content: "# private"}
	must(s.PutRule(rule))
	must(s.PutSkill(skill))
	role := domain.AgentDefinition{ID: "transition-role", Name: "Private role", ProjectID: "workbench", Rules: []string{rule.ID}, Skills: []string{skill.ID}}
	must(s.PutAgent(role))
	flow := domain.WorkflowDefinition{ID: "transition-flow", Name: "Private flow", ProjectID: "workbench", AutoSelectSandbox: true, Nodes: []domain.WorkflowNode{{ID: "work", Type: "agent", AgentID: role.ID}}}
	must(s.PutWorkflow(flow))
	flow, _ = s.Workflow(flow.ID)
	snapshot := func() string {
		r, _ := s.Agent(role.ID)
		w, _ := s.Workflow(flow.ID)
		a, _ := s.Rule(rule.ID)
		b, _ := s.Skill(skill.ID)
		raw, _ := json.Marshal([]any{r, w, a, b})
		return string(raw)
	}
	before := snapshot()
	sharedRole := role
	sharedRole.Shared = true
	sharedFlow := flow
	sharedFlow.Shared = true
	for _, user := range []domain.User{owner, admin} {
		call(user, "/api/agents", sharedRole, 400)
		call(user, "/api/workflows", sharedFlow, 400)
		if snapshot() != before {
			t.Fatal("rejected sharing changed an original or its revision")
		}
	}
	job := domain.ScheduleJob{ID: "transition-job", Name: "Job", ProjectID: "workbench", SkipDispatch: true, AssistantPrompt: "inspect", References: []domain.AssistantReference{{Type: "agent", ID: role.ID}}}
	must(s.PutScheduleJob(job))
	var preview domain.SharedSchedulePublishPreview
	must(json.Unmarshal(scheduleRequest("GET", "/api/schedule-jobs/transition-job/publish-preview", nil, 200), &preview))
	if preview.CanPublish || len(preview.Blockers) != 2 {
		t.Fatalf("preview omitted private dependency blockers: %+v", preview)
	}
	scheduleRequest("POST", "/api/schedule-jobs/transition-job/publish", map[string]any{"baseVersion": 0}, 400)
	if snapshot() != before {
		t.Fatal("schedule sharing failure changed catalog")
	}
	// Explicitly sharing the dependencies permits the ordinary transition.
	rule.Shared = true
	skill.Shared = true
	must(s.PutRule(rule))
	must(s.PutSkill(skill))
	call(owner, "/api/agents", sharedRole, 200)
	call(owner, "/api/workflows", sharedFlow, 200)
	saved, _ := s.Workflow(flow.ID)
	if !saved.Shared || saved.Nodes[0].AgentID != role.ID {
		t.Fatal("explicitly shared graph lost its binding")
	}
	must(json.Unmarshal(scheduleRequest("GET", "/api/schedule-jobs/transition-job/publish-preview", nil, 200), &preview))
	if !preview.CanPublish {
		t.Fatalf("explicit sharing remains blocked: %+v", preview)
	}
	scheduleRequest("POST", "/api/schedule-jobs/transition-job/publish", map[string]any{"baseVersion": 0}, 201)
	scheduleRequest("POST", "/api/schedule-jobs/transition-job/publish", map[string]any{"baseVersion": 1}, 201)
	// A historical shared original may retain old private dependencies, but
	// editing its description must never publish those dependencies.
	rule.Shared = false
	skill.Shared = false
	must(s.PutRule(rule))
	must(s.PutSkill(skill))
	sharedRole.Prompt = "repair existing description"
	call(admin, "/api/agents", sharedRole, 200)
	retainedRule, _ := s.Rule(rule.ID)
	retainedSkill, _ := s.Skill(skill.ID)
	if retainedRule.Shared || retainedSkill.Shared {
		t.Fatal("historical shared edit published retained dependencies")
	}
}

func TestSharedOriginalStatusAndRestoreRequireAdmin(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, owner := workbenchFixture(t)
	admin := domain.User{LoginName: "catalog-status-admin"}
	if err := h.repo.PutUser(admin); err != nil {
		t.Fatal(err)
	}
	admin, _ = h.repo.UserByLoginName(admin.LoginName)
	if _, err := h.repo.GrantPlatformAdmin(admin.LoginName); err != nil {
		t.Fatal(err)
	}
	ch := &catalogHandlers{deps: h.deps}
	router := gin.New()
	router.Use(h.assetWriteGuard())
	router.POST("/api/agents/:id/enabled", ch.agent)
	router.POST("/api/agents/:id/revisions/:rev/restore", ch.agent)
	router.POST("/api/workflows/:id/enabled", ch.workflow)
	router.POST("/api/workflows/:id/revisions/:rev/restore", ch.workflow)
	for _, kind := range []string{"rules", "skills", "sandboxes"} {
		router.POST("/api/"+kind+"/:id/enabled", ch.assetEnabled(kind))
	}
	for _, source := range []string{"workbench", ""} {
		for _, kind := range []string{"agents", "workflows", "rules", "skills", "sandboxes"} {
			id := "shared-status-" + kind + source
			var err error
			switch kind {
			case "agents":
				err = h.repo.PutAgent(domain.AgentDefinition{ID: id, Name: id, ProjectID: source, Shared: true, Version: 1})
			case "workflows":
				err = h.repo.PutWorkflow(domain.WorkflowDefinition{ID: id, Name: id, ProjectID: source, Shared: true, AutoSelectSandbox: true})
			case "rules":
				err = h.repo.PutRule(domain.RuleDefinition{ID: id, Name: id, ProjectID: source, Shared: true})
			case "skills":
				err = h.repo.PutSkill(domain.SkillDefinition{ID: id, Name: id, ProjectID: source, Shared: true})
			case "sandboxes":
				err = h.repo.PutSandbox(domain.SandboxProfile{ID: id, Name: id, ProjectID: source, Shared: true, Driver: "native"})
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, enabled := range []string{"false", "true"} {
				c, rec := workbenchContext(owner, "POST", "/api/"+kind+"/"+id+"/enabled", bytes.NewBufferString(`{"enabled":`+enabled+`}`))
				router.HandleContext(c)
				if rec.Code != 403 {
					t.Fatalf("owner toggled shared %s source=%q: %d %s", kind, source, rec.Code, rec.Body)
				}
			}
			for _, enabled := range []string{"false", "true"} {
				c, rec := workbenchContext(admin, "POST", "/api/"+kind+"/"+id+"/enabled", bytes.NewBufferString(`{"enabled":`+enabled+`}`))
				router.HandleContext(c)
				if rec.Code != 200 {
					t.Fatalf("admin toggle %s: %d %s", kind, rec.Code, rec.Body)
				}
			}
			if kind == "agents" || kind == "workflows" {
				var before []byte
				if kind == "agents" {
					v, _ := h.repo.Agent(id)
					v.Version++
					v.Prompt = "new"
					err = h.repo.PutAgent(v)
					v, _ = h.repo.Agent(id)
					before, _ = json.Marshal(v)
				} else {
					v, _ := h.repo.Workflow(id)
					v.Description = "new"
					err = h.repo.PutWorkflow(v)
					v, _ = h.repo.Workflow(id)
					before, _ = json.Marshal(v)
				}
				if err != nil {
					t.Fatal(err)
				}
				revisionKind := "agent"
				if kind == "workflows" {
					revisionKind = "workflow"
				}
				revisions := h.repo.Revisions(revisionKind, id)
				if len(revisions) == 0 {
					t.Fatal("missing revision fixture")
				}
				c, rec := workbenchContext(owner, "POST", "/api/"+kind+"/"+id+"/revisions/"+revisions[0].ID+"/restore", bytes.NewBufferString(`{}`))
				router.HandleContext(c)
				if rec.Code != 403 {
					t.Fatalf("owner restored shared %s: %d %s", kind, rec.Code, rec.Body)
				}
				var after []byte
				if kind == "agents" {
					v, _ := h.repo.Agent(id)
					after, _ = json.Marshal(v)
				} else {
					v, _ := h.repo.Workflow(id)
					after, _ = json.Marshal(v)
				}
				// Read back before the denied request to include store-generated timestamps.
				if !bytes.Equal(before, after) {
					t.Fatal("denied restore changed workflow")
				}
			}
		}
	}
}

func TestSharedCopyReadableWithoutSourceProjectMembership(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, user := workbenchFixture(t)
	if err := h.repo.PutRule(domain.RuleDefinition{ID: "archived-library-rule", Name: "来源规则", ProjectID: "archived-source", Shared: true}); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"projectId":"workbench","requestId":"test-archived-library","items":[{"kind":"rules","id":"archived-library-rule"}]}`)
	c, rec := workbenchContext(user, "POST", "/api/catalog/copy", bytes.NewBuffer(body))
	ch := &catalogHandlers{deps: h.deps}
	ch.copyCatalog(c)
	if rec.Code != 201 {
		t.Fatalf("copy shared from archived source: %d %s", rec.Code, rec.Body)
	}
}
