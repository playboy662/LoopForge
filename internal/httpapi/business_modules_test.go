package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestBusinessModuleRouting(t *testing.T) {
	st, client, admin, member := platformSettingsFixture(t)
	user, _ := st.UserByLoginName("member")
	viewer, err := st.CreateLocalAccount("observer", "test-observer", false)
	if err != nil {
		t.Fatal(err)
	}
	read := client.signIn("observer", "test-observer")
	p := domain.Project{ID: "scope", Key: "SC", Name: "Scope", OwnerID: user.ID, Description: "仓储", Members: []domain.ProjectMember{{UserID: viewer.ID, Role: "viewer"}}}
	if err := st.PutProject(p); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"api", "web", "other"} {
		pid := p.ID
		if id == "other" {
			pid = "platform"
		}
		if err := st.PutRepository(domain.Repository{ID: id, ProjectID: pid, Name: id, LocalPath: t.TempDir(), DefaultBranch: "main"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"product", "unsafe", "draft", "explicit"} {
		n := domain.WorkflowNode{ID: "approve", Name: "审核", Type: "approval"}
		status := "published"
		if id == "unsafe" {
			n = domain.WorkflowNode{ID: "first", Name: "Git 产品交付", Type: "script", Script: "echo rows[0]", ScriptLanguage: "shell"}
		}
		if id == "draft" {
			status = "draft"
		}
		if err := st.PutWorkflow(domain.WorkflowDefinition{ID: id, Name: id, Status: status, ProjectID: p.ID, SandboxProfileID: privateHTTPNativeSandbox(t, st, p.ID), Nodes: []domain.WorkflowNode{n}}); err != nil {
			t.Fatal(err)
		}
	}
	a := domain.BusinessModule{Name: "WMS", Keywords: []string{"入库"}, RepositoryIDs: []string{"api", "web"}, WorkflowID: "product", ProductRepositoryID: "web", ProductDir: "docs/wms"}
	b := a
	b.Name = "TMS"
	b.Keywords = []string{"运输"}
	p.BusinessModules = []domain.BusinessModule{a, b}
	p.Members = nil
	raw, _ := json.Marshal(p)
	if r := client.call(read, "PUT", "/api/projects", "http://localhost", string(raw)); r.Code != 403 {
		t.Fatalf("viewer write %d", r.Code)
	}
	if r := client.call(member, "PUT", "/api/projects", "http://localhost", string(raw)); r.Code != 200 {
		t.Fatalf("owner %d %s", r.Code, r.Body.String())
	}
	if r := client.call(admin, "PUT", "/api/projects", "http://localhost", string(raw)); r.Code != 200 {
		t.Fatalf("admin %d %s", r.Code, r.Body.String())
	}
	if r := client.call(read, "POST", "/api/projects/scope/module-preview", "http://localhost", `{"text":"WMS 入库后运输","demo":true}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"needsConfirmation":true`) {
		t.Fatalf("demo %d %s", r.Code, r.Body.String())
	}
	saved, _ := st.Project(p.ID)
	if len(saved.BusinessModules) != 2 || saved.BusinessModules[0].Name != "WMS" || saved.Description != "仓储" {
		t.Fatal("preview changed project")
	}
	d := &deps{repo: st}
	issue := domain.Issue{ID: "sample", ProjectID: p.ID, Title: "wms入库"}
	for _, text := range []string{"wms入库", "WMS 运输", "awms2", "无匹配"} {
		unselected := issue
		unselected.Title = text
		unselected.WorkflowID = "explicit"
		unselected.RepositoryIDs = []string{"api"}
		plan, err := planIssueDispatch(d, dispatchRequest{}, unselected, user.ID)
		if err != nil || plan.execution.BusinessModule != "" || len(plan.repositories) != 1 || plan.workflowID != "explicit" {
			t.Fatalf("optional module changed explicit scope for %q: %v %+v", text, err, plan)
		}
	}
	issue.BusinessModule = "WMS"
	plan, err := planIssueDispatch(d, dispatchRequest{}, issue, user.ID)
	if err != nil || plan.workflowID != "product" || len(plan.repositories) != 2 || plan.execution.BusinessModule != "WMS" {
		t.Fatalf("plan %v %+v", err, plan)
	}
	issue.BusinessModule = "WMS"
	issue.RepositoryIDs = []string{"web"}
	plan, err = planIssueDispatch(d, dispatchRequest{WorkflowID: "explicit"}, issue, user.ID)
	if err != nil || plan.workflowID != "explicit" || len(plan.repositories) != 1 {
		t.Fatalf("explicit %v", err)
	}
	// A module cannot rewrite or prohibit an ordinary configured script.
	if plan, err := planIssueDispatch(d, dispatchRequest{WorkflowID: "unsafe"}, issue, user.ID); err != nil || plan.workflowID != "unsafe" {
		t.Fatalf("configured script rejected: %v", err)
	}
	for _, id := range []string{"draft"} {
		if _, err := planIssueDispatch(d, dispatchRequest{WorkflowID: id}, issue, user.ID); err == nil {
			t.Fatal(id)
		}
	}
	issue.RepositoryIDs = []string{"api"}
	if _, err := planIssueDispatch(d, dispatchRequest{}, issue, user.ID); err == nil {
		t.Fatal("must not expand scope")
	}
	for _, path := range []string{"", ".", "..", "/tmp", "docs//x", "docs/../root", "a\\b", ".git/hooks", "x\nfoo", "C:/test"} {
		if domain.ValidProductDir(path) {
			t.Fatal(path)
		}
	}
	a.RepositoryIDs = []string{"other", "web"}
	p.BusinessModules = []domain.BusinessModule{a}
	if validateModuleBindings(st, p) == nil {
		t.Fatal("foreign repository")
	}
	if !strings.Contains(saved.BusinessContext("wms入库", ""), `"matches":["WMS"]`) {
		t.Fatal("context")
	}
}

func TestBusinessModuleChatAndBot(t *testing.T) {
	set := func(st *repo.Store, id string) {
		p, ok := st.Project(id)
		if !ok {
			t.Fatal(id)
		}
		p.Description = "供应链示例"
		p.BusinessModules = []domain.BusinessModule{{Name: "WMS", Keywords: []string{"入库"}, RepositoryIDs: []string{"web"}, ProductRepositoryID: "web", ProductDir: "docs/wms"}}
		if err := st.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	check := func(text string) {
		for _, want := range []string{"供应链示例", `"matches":["WMS"]`, "docs/wms"} {
			if !strings.Contains(text, want) {
				t.Fatalf("missing %q", want)
			}
		}
	}
	h, u := workbenchFixture(t)
	set(h.repo, "workbench")
	c, _ := workbenchContext(u, "POST", "/", bytes.NewBuffer(nil))
	req := assistantRequest{ProjectID: "workbench", Messages: []assistantMessage{{Role: "user", Content: "入库"}}}
	if err := h.prepareWorkbenchContext(c, &req, u); err != nil {
		t.Fatal(err)
	}
	check(req.contextText)
	st, b, bot := botFixture(t)
	set(st, bot.ProjectID)
	called := false
	b.generate = func(_ context.Context, prompt string, _ domain.User) (string, error) {
		called = true
		check(prompt)
		return "ok", nil
	}
	_, err := b.generateBotReply(context.Background(), bot, domain.BotConversation{SessionID: "demo", ChatType: "single"}, nil, domain.BotInteraction{SenderID: "new-wecom-user", Content: "入库"})
	if err != nil || !called {
		t.Fatal(err)
	}
}

func TestBusinessModuleDispatchSnapshot(t *testing.T) {
	f := cvBNewPrivateHTTPFixture(t)
	f.e.ConfigureExecution("", "", 0, false)
	setTestDispatchRepository(t, f.s, "platform")
	p, _ := f.s.Project("platform")
	wf := domain.WorkflowDefinition{ID: "module-check", Name: "审批", ProjectID: p.ID, Status: "published", SandboxProfileID: repo.TestNativeSandboxID, Nodes: []domain.WorkflowNode{{ID: "review", Name: "人工确认", Type: "approval"}}}
	if err := f.s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	p.BusinessModules = []domain.BusinessModule{{Name: "WMS", Keywords: []string{"入库"}, RepositoryIDs: []string{p.DefaultRepositoryID}, ProductRepositoryID: p.DefaultRepositoryID, WorkflowID: wf.ID, ProductDir: "docs/wms"}}
	p.DefaultRepositoryID = ""
	if err := f.s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	i := domain.Issue{ID: "module-demo", ProjectID: p.ID, Title: "入库", BusinessModule: "WMS", AssigneeUserID: f.user.ID, WorkflowID: wf.ID, Status: "todo"}
	if err := f.s.PutIssue(i); err != nil {
		t.Fatal(err)
	}
	task, err := dispatchIssue(&deps{repo: f.s, engine: f.e}, dispatchRequest{IssueID: i.ID})
	if err != nil {
		t.Fatal(err)
	}
	run, ok := f.s.RunState(task.RunID)
	if !ok || run.ExecutionContext.BusinessModule != "WMS" || len(run.RepositoryContexts()) != 1 || !strings.Contains(run.Input, `"selectedModule":"WMS"`) || run.WorkflowSnapshot.Nodes[0].Type != "approval" {
		t.Fatal("dispatch lost scope, approval or prompt context")
	}
}

func TestBusinessModuleOptionalDeliveryFields(t *testing.T) {
	module := domain.BusinessModule{Name: "Review", WorkflowID: "review"}
	if err := domain.ValidateBusinessModules([]domain.BusinessModule{module}); err != nil {
		t.Fatal(err)
	}
	issue := domain.Issue{RepositoryIDs: []string{"selected-repository"}, BusinessModule: module.Name}
	if err := applyBusinessModule(&issue, &module); err != nil || issue.RepositoryIDs[0] != "selected-repository" {
		t.Fatal("empty module scope changed selected repositories", err)
	}
	if err := applyBusinessModule(&domain.Issue{}, &module); err != nil {
		t.Fatal("workspace-only module rejected", err)
	}
	module.ProductDir = "../outside"
	if domain.ValidateBusinessModules([]domain.BusinessModule{module}) == nil {
		t.Fatal("unsafe configured path accepted")
	}
	module.ProductDir = "docs/review"
	module.ProductRepositoryID = "foreign"
	if domain.ValidateBusinessModules([]domain.BusinessModule{module}) == nil {
		t.Fatal("unbound configured product repository accepted")
	}
}
