package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/preview"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProjectContentWritesRequireMembership(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	syncSvc := tracker.NewService()
	h := New(s, engine.New(s, runtime.NewManager(t.TempDir())), syncSvc, "", "")
	session := func(login string) *http.Cookie {
		r := httptest.NewRequest("POST", "http://localhost/api/auth/register", bytes.NewBufferString(`{"login":"`+login+`","password":"secret1"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.RemoteAddr = "192.0.2.10:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || len(w.Result().Cookies()) != 1 {
			t.Fatalf("register %s: %d %s", login, w.Code, w.Body.String())
		}
		return w.Result().Cookies()[0]
	}
	request := func(cookie *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://localhost"+path, bytes.NewBufferString(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	call := func(cookie *http.Cookie, method, path, body string) int {
		return request(cookie, method, path, body).Code
	}
	admin := session("admin")
	owner, member, viewer, other := session("owner"), session("member"), session("viewer"), session("other")
	ownerUser, _ := s.UserByLoginName("owner")
	memberUser, _ := s.UserByLoginName("member")
	viewerUser, _ := s.UserByLoginName("viewer")
	if err := s.PutProject(domain.Project{ID: "p1", Name: "P1", OwnerID: ownerUser.ID, Members: []domain.ProjectMember{
		{UserID: memberUser.ID, Role: "member"}, {UserID: viewerUser.ID, Role: "viewer"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutProject(domain.Project{ID: "shared", Name: "Shared"}); err != nil {
		t.Fatal(err)
	}

	t.Run("imports and skill updates check project write access", func(t *testing.T) {
		for _, skill := range []domain.SkillDefinition{
			{ID: "project-skill", Name: "Project skill", ProjectID: "p1"},
			{ID: "global-skill", Name: "Global skill"},
		} {
			if err := s.PutSkill(skill); err != nil {
				t.Fatal(err)
			}
		}
		// Each request stops at local validation even for a writer, so the
		// permission checks can be tested without an upstream service.
		for _, route := range []struct {
			path, body string
			platform   bool
		}{
			{path: "/api/issues/import-tapd", body: `{"projectId":"p1","url":"https://www.tapd.cn/10000000/prong/stories/view/1010000000100000001"}`},
			{path: "/api/skillhub/install", body: `{"projectId":"p1","slug":"sample","id":"invalid id"}`},
			{path: "/api/skillhub/update", body: `{"skillId":"project-skill"}`},
			{path: "/api/skillhub/update", body: `{"skillId":"global-skill"}`, platform: true},
		} {
			for name, cookie := range map[string]*http.Cookie{
				"owner": owner, "member": member, "viewer": viewer, "other": other, "admin": admin,
			} {
				want := http.StatusForbidden
				if name == "admin" || (!route.platform && (name == "owner" || name == "member")) {
					want = http.StatusBadRequest
				}
				if w := request(cookie, http.MethodPost, route.path, route.body); w.Code != want {
					t.Errorf("%s %s: want %d, got %d %s", name, route.path, want, w.Code, w.Body.String())
				}
			}
		}
	})

	t.Run("create-only rejects a taken ID without editing the existing project", func(t *testing.T) {
		body := `{"id":"p1","name":"A different project","createOnly":true}`
		for _, cookie := range []*http.Cookie{owner, other} {
			w := request(cookie, "POST", "/api/projects", body)
			if w.Code != http.StatusConflict || !bytes.Contains(w.Body.Bytes(), []byte("project_id_conflict")) {
				t.Fatalf("create-only should give a project ID conflict: %d %s", w.Code, w.Body.String())
			}
		}
		if saved, _ := s.Project("p1"); saved.Name != "P1" || saved.OwnerID != ownerUser.ID {
			t.Fatalf("existing project was changed: %+v", saved)
		}
		if code := call(other, "POST", "/api/projects", `{"id":"p2","name":"A different project","createOnly":true}`); code != http.StatusOK {
			t.Fatalf("create-only should create a free ID: %d", code)
		}
	})

	issue := fmt.Sprintf(`{"id":"i1","projectId":"p1","title":"Fix login","assigneeUserId":%d}`, ownerUser.ID)
	if code := call(other, "POST", "/api/issues", issue); code != 403 {
		t.Fatalf("non-member create issue: %d", code)
	}
	if code := call(viewer, "POST", "/api/issues", issue); code != 403 {
		t.Fatalf("viewer create issue: %d", code)
	}
	if code := call(member, "POST", "/api/issues", issue); code != 200 {
		t.Fatalf("member create issue: %d", code)
	}
	t.Run("clarification catalog uses the responsible account", func(t *testing.T) {
		const path = "/api/issues/i1/clarify-models"
		models := []domain.CLIModel{{ID: "owner-model"}}
		const key = "owner-test-key"
		if _, err := s.UpdateUserCredentials(ownerUser.ID, repo.UserCredentialUpdate{CodexAPIKey: key, CodexModels: &models}); err != nil {
			t.Fatal(err)
		}
		for _, cookie := range []*http.Cookie{other, viewer} {
			if code := call(cookie, "GET", path, ""); code != 403 {
				t.Fatalf("clarification catalog requires project write access: %d", code)
			}
		}
		w := request(member, "GET", path, "")
		if w.Code != 200 || bytes.Contains(w.Body.Bytes(), []byte(key)) {
			t.Fatalf("invalid clarification catalog response: %d", w.Code)
		}
		var catalog assistantModelCatalog
		if err := json.Unmarshal(w.Body.Bytes(), &catalog); err != nil {
			t.Fatal(err)
		}
		if len(catalog.Models) != 1 || catalog.Models[0].ID != "codex:owner-model" {
			t.Fatalf("want the project owner's model: %+v", catalog.Models)
		}
	})
	if code := call(other, "PUT", "/api/issues", `{"id":"i1","projectId":"p1","title":"Hijacked"}`); code != 403 {
		t.Fatalf("non-member edit issue: %d", code)
	}
	if code := call(other, "POST", "/api/issues/i1/close", `{}`); code != 403 {
		t.Fatalf("non-member close issue: %d", code)
	}
	if saved, _ := s.Issue("i1"); saved.Title != "Fix login" || saved.Status == "closed" {
		t.Fatalf("issue changed by a non-member: %+v", saved)
	}
	if code := call(other, "POST", "/api/issues", `{"projectId":"shared","title":"Shared idea"}`); code != 403 {
		t.Fatalf("empty project must deny writes: %d", code)
	}
	if err := s.PutProject(domain.Project{ID: "ownerless-team", Name: "Ownerless team", Members: []domain.ProjectMember{
		{UserID: memberUser.ID, Role: "member"},
	}}); err != nil {
		t.Fatal(err)
	}
	if code := call(other, "POST", "/api/issues", `{"projectId":"ownerless-team","title":"Outsider idea"}`); code != 403 {
		t.Fatalf("ownerless projects with members are limited to members: %d", code)
	}
	if code := call(member, "POST", "/api/issues", `{"projectId":"ownerless-team","title":"Member idea"}`); code != 200 {
		t.Fatalf("member writes to ownerless team project: %d", code)
	}

	members := fmt.Sprintf(`[{"userId":%d,"role":" Maintainer "},{"userId":%d}]`, memberUser.ID, viewerUser.ID)
	before, _ := s.Project("p1")
	if code := call(owner, "PUT", "/api/projects", `{"id":"p1","name":"P1","membersVersion":"`+before.MembersVersion+`","members":`+members+`}`); code != 200 {
		t.Fatalf("owner saves member roles: %d", code)
	}
	saved, _ := s.Project("p1")
	roles := map[int64]string{}
	for _, m := range saved.Members {
		roles[m.UserID] = m.Role
	}
	if roles[memberUser.ID] != "maintainer" || roles[viewerUser.ID] != "member" {
		t.Fatalf("member roles not normalized: %+v", saved.Members)
	}
	bad := fmt.Sprintf(`{"id":"p1","name":"P1","members":[{"userId":%d,"role":"admin"}]}`, memberUser.ID)
	if code := call(owner, "PUT", "/api/projects", bad); code != 400 {
		t.Fatalf("unknown member role accepted: %d", code)
	}
	restore := fmt.Sprintf(`{"id":"p1","name":"P1","membersVersion":%q,"members":[{"userId":%d,"role":"member"},{"userId":%d,"role":"viewer"}]}`, saved.MembersVersion, memberUser.ID, viewerUser.ID)
	if code := call(owner, "PUT", "/api/projects", restore); code != 200 {
		t.Fatalf("restore member roles: %d", code)
	}

	agent := `{"id":"a1","projectId":"p1","name":"Dev","instructions":"build"}`
	if code := call(other, "PUT", "/api/agents", agent); code != 403 {
		t.Fatalf("non-member write agent: %d", code)
	}
	if code := call(owner, "PUT", "/api/agents", agent); code != 200 {
		t.Fatalf("owner write agent: %d", code)
	}
	if code := call(other, "DELETE", "/api/agents/a1", ""); code != 403 {
		t.Fatalf("non-member delete agent: %d", code)
	}
	if code := call(other, "POST", "/api/agents/a1/clone", `{"id":"a1","name":"Mine","projectId":"shared"}`); code != 403 {
		t.Fatalf("clone must not overwrite another project's agent: %d", code)
	}
	if saved, _ := s.Agent("a1"); saved.ProjectID != "p1" || saved.Name != "Dev" {
		t.Fatalf("agent changed by a non-member: %+v", saved)
	}

	if err := s.PutRun(domain.Run{ID: "r1", Status: "succeeded", ExecutionContext: domain.TelemetryContext{ProjectID: "p1"}, Nodes: map[string]*domain.NodeRun{}}); err != nil {
		t.Fatal(err)
	}
	if code := call(other, "POST", "/api/runs/r1/cancel", `{}`); code != 403 {
		t.Fatalf("non-member cancel run: %d", code)
	}
	if code := call(other, "POST", "/api/runs/r1/workspace/terminal", `{"command":"id"}`); code != 403 {
		t.Fatalf("non-member terminal: %d", code)
	}
	if code := call(other, "DELETE", "/api/runs/r1", ""); code != 403 {
		t.Fatalf("non-member delete run: %d", code)
	}
	if code := call(member, "DELETE", "/api/runs/r1", ""); code != 200 {
		t.Fatalf("member delete run: %d", code)
	}

	rule := `{"id":"rule1","projectId":"p1","name":"Style","content":"gofmt"}`
	if code := call(other, "PUT", "/api/rules", rule); code != 403 {
		t.Fatalf("non-member write rule: %d", code)
	}
	if code := call(owner, "PUT", "/api/rules", rule); code != 200 {
		t.Fatalf("owner write rule: %d", code)
	}
	if code := call(other, "DELETE", "/api/rules?id=rule1", ""); code != 403 {
		t.Fatalf("non-member delete rule: %d", code)
	}
	t.Run("authenticated PUT /api/skills allows inline SKILL.md up to 10MB while preserving membership and non-skill limits", func(t *testing.T) {
		largeContent := strings.Repeat("a", 3<<20)
		largeSkill, _ := json.Marshal(map[string]any{
			"id":        "large-inline-skill",
			"projectId": "p1",
			"name":      "Large Inline Skill",
			"content":   largeContent,
		})
		if w := request(other, "PUT", "/api/skills", string(largeSkill)); w.Code != http.StatusForbidden {
			t.Fatalf("non-member large skill: want 403, got %d %s", w.Code, w.Body.String())
		}
		if w := request(viewer, "PUT", "/api/skills", string(largeSkill)); w.Code != http.StatusForbidden {
			t.Fatalf("viewer large skill: want 403, got %d %s", w.Code, w.Body.String())
		}
		if w := request(member, "PUT", "/api/skills", string(largeSkill)); w.Code != http.StatusOK {
			t.Fatalf("member 3MB inline SKILL.md: want 200, got %d %s", w.Code, w.Body.String())
		}
		if w := request(member, "GET", "/api/skills/large-inline-skill/files/SKILL.md", ""); w.Code != http.StatusOK || w.Body.Len() != len(largeContent) {
			t.Fatalf("stored SKILL.md: status=%d len=%d, want 200 len=%d", w.Code, w.Body.Len(), len(largeContent))
		}
		tooLargeSkill, _ := json.Marshal(map[string]any{
			"id":        "too-large-inline-skill",
			"projectId": "p1",
			"name":      "Too Large Inline Skill",
			"content":   strings.Repeat("b", int(domain.SkillFileMaxBytes)+1),
		})
		if w := request(member, "PUT", "/api/skills", string(tooLargeSkill)); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "10MB") {
			t.Fatalf("member >10MB inline SKILL.md: want 400 with 10MB error, got %d %s", w.Code, w.Body.String())
		}
		oversizedRule, _ := json.Marshal(map[string]any{
			"id":        "oversized-rule",
			"projectId": "p1",
			"name":      "Oversized Rule",
			"content":   strings.Repeat("r", defaultJSONBodyLimit+1),
		})
		if w := request(member, "PUT", "/api/rules", string(oversizedRule)); w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("member >2MB PUT /api/rules: want 413, got %d %s", w.Code, w.Body.String())
		}
	})
	if err := s.PutSandbox(domain.SandboxProfile{ID: "sb-global", Name: "Base", Driver: domain.SandboxDriverDocker, Dockerfile: &domain.SandboxDockerfile{Content: "FROM alpine"}}); err != nil {
		t.Fatal(err)
	}
	if code := call(owner, "PUT", "/api/sandboxes", `{"id":"sb-global","name":"Base","driver":"docker","dockerfile":{"content":"FROM alpine"},"privileged":true}`); code != 403 {
		t.Fatalf("non-admin edit platform sandbox: %d", code)
	}
	const sandboxBody = `{"id":"sb-project","projectId":"p1","name":"Docker","driver":"docker","dockerfile":{"content":"FROM alpine"},"privileged":%t}`
	enable := fmt.Sprintf(sandboxBody, true)
	if code := call(viewer, "PUT", "/api/sandboxes", enable); code != 403 {
		t.Fatalf("viewer create privileged sandbox: %d", code)
	}
	if code := call(member, "PUT", "/api/sandboxes", enable); code != 200 {
		t.Fatalf("project member create privileged sandbox: %d", code)
	}
	if saved, ok := s.Sandbox("sb-project"); !ok || !saved.Privileged {
		t.Fatalf("privileged mode was not saved: %+v", saved)
	}
	disable := fmt.Sprintf(sandboxBody, false)
	if code := call(other, "PUT", "/api/sandboxes", disable); code != 403 {
		t.Fatalf("non-member edit project sandbox: %d", code)
	}
	if code := call(member, "PUT", "/api/sandboxes", disable); code != 200 {
		t.Fatalf("project member disable privileged mode: %d", code)
	}
	if saved, ok := s.Sandbox("sb-project"); !ok || saved.Privileged {
		t.Fatalf("disabling privileged mode was not saved: %+v", saved)
	}
	if code := call(other, "PUT", "/api/sync/config", `{}`); code != 403 {
		t.Fatalf("non-admin sync config: %d", code)
	}
	t.Run("project auto sync and manual sync follow project scope", func(t *testing.T) {
		if code := call(owner, "PUT", "/api/projects", `{"id":"p1","name":"P1","autoSyncEnabled":true}`); code != 200 {
			t.Fatalf("owner enable project auto-sync: %d", code)
		}
		if saved, _ := s.Project("p1"); !saved.AutoSyncEnabled {
			t.Fatalf("project auto-sync not saved: %+v", saved)
		}
		// Project settings forms that omit the switch must not clear it.
		if code := call(owner, "PUT", "/api/projects", `{"id":"p1","name":"P1"}`); code != 200 {
			t.Fatalf("owner save project without auto-sync field: %d", code)
		}
		if saved, _ := s.Project("p1"); !saved.AutoSyncEnabled {
			t.Fatalf("omitted auto-sync field cleared the setting: %+v", saved)
		}
		for name, cookie := range map[string]*http.Cookie{"other": other, "viewer": viewer} {
			if code := call(cookie, "POST", "/api/sync/now?projectId=p1", `{}`); code != http.StatusForbidden {
				t.Fatalf("%s scoped sync: want 403, got %d", name, code)
			}
		}
		if code := call(member, "POST", "/api/sync/now?projectId=p1", `{}`); code != 200 {
			t.Fatalf("member scoped sync: %d", code)
		}
		for deadline := time.Now().Add(2 * time.Second); syncSvc.IsSyncing() && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		if code := call(member, "POST", "/api/sync/now", `{}`); code != http.StatusForbidden {
			t.Fatalf("project member global sync: want 403, got %d", code)
		}
		if code := call(other, "GET", "/api/sync/logs?projectId=p1", ""); code != http.StatusForbidden {
			t.Fatalf("non-member project sync logs: want 403, got %d", code)
		}
		if code := call(member, "GET", "/api/sync/logs?projectId=p1", ""); code != 200 {
			t.Fatalf("member project sync logs: %d", code)
		}
	})
	if code := call(other, "POST", "/api/mcp-servers/custom", `{"scope":"project","projectId":"p1","server":{"id":"m1","name":"M","transport":"http","url":"https://example.com/mcp"}}`); code != 403 {
		t.Fatalf("non-member install project MCP: %d", code)
	}
}

func TestProjectContentReadsRequireMembership(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	eng := engine.New(s, runtime.NewManager(t.TempDir()))
	eng.SetPreview(preview.NewService(s, nil, preview.Config{SessionTTL: time.Hour}))
	h := New(s, eng, nil, "", "")
	session := func(login string) *http.Cookie {
		r := httptest.NewRequest("POST", "http://localhost/api/auth/register", bytes.NewBufferString(`{"login":"`+login+`","password":"secret1"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.RemoteAddr = "192.0.2.10:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || len(w.Result().Cookies()) != 1 {
			t.Fatalf("register %s: %d %s", login, w.Code, w.Body.String())
		}
		return w.Result().Cookies()[0]
	}
	request := func(cookie *http.Cookie, method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://localhost"+path, nil)
		r.Header.Set("Origin", "http://localhost")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	admin := session("admin")
	owner, viewer, other := session("owner"), session("viewer"), session("other")
	ownerUser, _ := s.UserByLoginName("owner")
	viewerUser, _ := s.UserByLoginName("viewer")

	if err := s.PutProject(domain.Project{ID: "p1", Name: "Private Project", OwnerID: ownerUser.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutWorkflow(domain.WorkflowDefinition{ID: "p1-private", Name: "Private", ProjectID: "p1", Status: "published", AutoSelectSandbox: true, Nodes: []domain.WorkflowNode{{ID: "approval", Type: "approval"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutProject(domain.Project{
		MembersVersion:  func() string { p, _ := s.Project("p1"); return p.MembersVersion }(),
		ID:              "p1",
		Key:             "P1",
		Name:            "Private Project",
		Description:     "Internal work",
		OwnerID:         ownerUser.ID,
		WorkflowID:      "p1-private",
		TAPDWorkspaceID: "998877",
		Members:         []domain.ProjectMember{{UserID: viewerUser.ID, Role: "viewer"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutProject(domain.Project{ID: "shared", Key: "SH", Name: "Shared Project"}); err != nil {
		t.Fatal(err)
	}
	t.Run("MCP catalogs follow project read access", func(t *testing.T) {
		const privateMCP = "private-project-server"
		const sharedMCP = "shared-project-server"
		for _, item := range []struct{ id, project string }{{privateMCP, "p1"}, {sharedMCP, "shared"}} {
			if err := s.PutMCPServer(domain.MCPServerDefinition{
				ID: item.id, Name: item.id, ProjectID: item.project, Scope: "project",
				Transport: "stdio", Command: "example-mcp",
			}); err != nil {
				t.Fatal(err)
			}
		}
		for name, cookie := range map[string]*http.Cookie{"owner": owner, "viewer": viewer, "other": other, "admin": admin} {
			for _, path := range []string{"/api/mcp-servers", "/api/bootstrap"} {
				w := request(cookie, http.MethodGet, path)
				if w.Code != http.StatusOK ||
					bytes.Contains(w.Body.Bytes(), []byte(privateMCP)) != (name != "other") ||
					bytes.Contains(w.Body.Bytes(), []byte(sharedMCP)) != (name == "admin") {
					t.Errorf("%s %s: unexpected catalog visibility (status %d)", name, path, w.Code)
				}
			}
		}
	})
	if err := s.PutRepository(domain.Repository{ID: "repo1", ProjectID: "p1", Name: "secret-repo", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIssue(domain.Issue{ID: "i1", ProjectID: "p1", Title: "Private issue"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIssue(domain.Issue{ID: "i2", ProjectID: "shared", Title: "Shared issue"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRun(domain.Run{ID: "r1", WorkflowID: "wf-priv", Status: "succeeded", ExecutionContext: domain.TelemetryContext{ProjectID: "p1", IssueID: "i1"}, Nodes: map[string]*domain.NodeRun{}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutTask(domain.Task{ID: "t1", IssueID: "i1", RunID: "r1", Status: "completed"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-priv", Name: "Private SOP", ProjectID: "p1", Description: "Secret steps"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-shared", Name: "Shared SOP", ProjectID: "p1", Shared: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRun(domain.Run{ID: "r-orphan", Status: "succeeded", ExecutionContext: domain.TelemetryContext{ResponsibleUserID: ownerUser.ID}, Nodes: map[string]*domain.NodeRun{}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutTask(domain.Task{ID: "t-orphan", RunID: "r-orphan", Status: "completed"}); err != nil {
		t.Fatal(err)
	}

	t.Run("preview membership", func(t *testing.T) {
		for _, stored := range []domain.RunPreview{
			{ID: "preview-current", RunID: "r1", ProjectID: "p1"},
			{ID: "preview-legacy", RunID: "r-legacy-preview", ProjectID: "p1"},
			{ID: "preview-frozen", RunID: "r-frozen-preview"},
		} {
			if stored.RunID != "r1" {
				run := domain.Run{ID: stored.RunID, Status: "succeeded"}
				if stored.ProjectID == "" {
					run.WorkflowSnapshot.ProjectID = "p1"
				}
				if err := s.PutRun(run); err != nil {
					t.Fatal(err)
				}
			}
			stored.Status, stored.StorageKey = domain.PreviewReady, "archive"
			if err := s.PutPreview(stored); err != nil {
				t.Fatal(err)
			}
			base := "/api/runs/" + stored.RunID + "/preview"
			for _, route := range []struct{ method, suffix string }{
				{http.MethodGet, ""}, {http.MethodGet, "/download"},
				{http.MethodPost, "/session"}, {http.MethodDelete, "/session/link"},
				{http.MethodPut, "/backend"}, {http.MethodPut, "/sites/1/backend"},
				{http.MethodDelete, ""},
			} {
				if w := request(other, route.method, base+route.suffix); w.Code != http.StatusForbidden {
					t.Fatalf("non-member %s %s: got %d", route.method, base+route.suffix, w.Code)
				}
			}
			if w := request(viewer, http.MethodPost, base+"/session"); w.Code != http.StatusForbidden {
				t.Fatalf("viewer opened unrelated preview: %d", w.Code)
			}
			if w := request(owner, http.MethodPost, base+"/session"); w.Code != http.StatusOK {
				t.Fatalf("owner session %s: got %d %s", base, w.Code, w.Body.String())
			}
			if w := request(viewer, http.MethodPut, base+"/sites/1/backend"); w.Code != http.StatusForbidden {
				t.Fatalf("viewer site write %s: got %d", base, w.Code)
			}
		}
		if err := s.PutPreviewSession(domain.PreviewSession{ID: "preview-link", PreviewID: "preview-legacy", TokenHash: "fixture-hash"}); err != nil {
			t.Fatal(err)
		}
		if w := request(owner, http.MethodDelete, "/api/runs/r1/preview/session/preview-link"); w.Code != http.StatusNotFound {
			t.Fatalf("mismatched run session: got %d", w.Code)
		}
		if w := request(owner, http.MethodDelete, "/api/runs/r-legacy-preview/preview/session/preview-link"); w.Code != http.StatusOK {
			t.Fatalf("matching run session: got %d", w.Code)
		}
	})

	// Default /api/projects and /api/bootstrap hide unjoined projects from non-members.
	var otherProjects []domain.Project
	if w := request(other, "GET", "/api/projects"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &otherProjects) != nil {
		t.Fatalf("other /api/projects: %d %s", w.Code, w.Body.String())
	}
	for _, p := range otherProjects {
		if p.ID == "p1" {
			t.Fatalf("non-member should not see private project in default /api/projects: %+v", otherProjects)
		}
	}

	for _, path := range []string{"/api/projects?scope=all", "/api/projects?scope=all&q=Private", "/api/bootstrap", "/api/workflows", "/api/agents", "/api/rules", "/api/skills", "/api/sandboxes", "/api/approvals/history", "/api/workflow-metrics", "/api/analytics", "/api/assistant/references?scope=all&q=Private"} {
		w := request(other, "GET", path)
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		for _, secret := range []string{"Private Project", "Shared Project", `"id":"shared"`, "wf-priv", "p1-private", "Secret steps", "secret-repo"} {
			if bytes.Contains(w.Body.Bytes(), []byte(secret)) {
				t.Fatalf("%s leaked %s", path, secret)
			}
		}
	}
	for name, cookie := range map[string]*http.Cookie{"owner": owner, "viewer": viewer, "other": other, "admin": admin} {
		w := request(cookie, "GET", "/api/workflow-metrics")
		var metrics []domain.WorkflowMetrics
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &metrics) != nil {
			t.Fatal("metrics failed")
		}
		total := 0
		for _, metric := range metrics {
			if metric.WorkflowID == "wf-priv" {
				total += int(metric.TotalRuns)
			}
		}
		if (name == "other" && total != 0) || (name != "other" && total != 1) {
			t.Fatalf("%s metrics %d", name, total)
		}
	}
	for _, cookie := range []*http.Cookie{other, owner, viewer} {
		if w := request(cookie, "GET", "/api/projects/shared"); w.Code != 403 {
			t.Fatalf("empty project: %d", w.Code)
		}
	}
	if w := request(admin, "GET", "/api/projects/shared"); w.Code != 200 {
		t.Fatalf("admin empty project: %d", w.Code)
	}
	var boot struct {
		Projects     []domain.Project            `json:"projects"`
		Repositories []domain.Repository         `json:"repositories"`
		Workflows    []domain.WorkflowDefinition `json:"workflows"`
	}
	if w := request(other, "GET", "/api/bootstrap"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &boot) != nil {
		t.Fatalf("other /api/bootstrap: %d %s", w.Code, w.Body.String())
	}
	for _, p := range boot.Projects {
		if p.ID == "p1" {
			t.Fatalf("non-member should not see p1 in /api/bootstrap")
		}
	}
	for _, r := range boot.Repositories {
		if r.ID == "repo1" {
			t.Fatalf("non-member should not see repo1 in /api/bootstrap")
		}
	}
	for _, wf := range boot.Workflows {
		if wf.ID == "wf-priv" {
			t.Fatalf("non-member should not see private workflow in /api/bootstrap")
		}
	}

	// Direct GET on private project, repo, issue, run, task, workflow, analytics, and orphaned run/task is forbidden for non-members.
	for _, path := range []string{
		"/api/projects/p1",
		"/api/repositories/repo1",
		"/api/issues/i1",
		"/api/runs/r1",
		"/api/tasks/t1",
		"/api/workflows/wf-priv",
		"/api/workflows/wf-priv/revisions",
		"/api/workflow-metrics?projectId=p1",
		"/api/analytics?projectId=p1",
	} {
		if w := request(other, "GET", path); w.Code != 403 {
			t.Fatalf("non-member GET %s: want 403, got %d %s", path, w.Code, w.Body.String())
		}
		want := 200
		if path == "/api/runs/r1" || path == "/api/tasks/t1" {
			want = 403
		}
		if w := request(viewer, "GET", path); w.Code != want {
			t.Fatalf("viewer GET %s: want %d, got %d %s", path, want, w.Code, w.Body.String())
		}
		if w := request(admin, "GET", path); w.Code != 200 {
			t.Fatalf("admin GET %s: want 200, got %d %s", path, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/api/workflows/wf-priv/agents", "/api/workflows/wf-priv/executor-requirements"} {
		if w := request(other, "GET", path); w.Code != 403 {
			t.Fatalf("non-member GET %s: want 403, got %d %s", path, w.Code, w.Body.String())
		}
	}
	// Shared originals can be read for explicit copying; orphaned runs/tasks remain private.
	if w := request(other, "GET", "/api/workflows/wf-shared"); w.Code != 200 {
		t.Fatalf("read shared original for copying: want 200, got %d", w.Code)
	}
	for _, path := range []string{"/api/runs/r-orphan", "/api/tasks/t-orphan"} {
		if w := request(other, "GET", path); w.Code != 403 {
			t.Fatalf("non-owner GET %s: want 403, got %d", path, w.Code)
		}
		if w := request(owner, "GET", path); w.Code != 200 {
			t.Fatalf("owner GET %s: want 200, got %d", path, w.Code)
		}
	}
	var otherWorkflows []domain.WorkflowDefinition
	if w := request(other, "GET", "/api/workflows"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &otherWorkflows) != nil {
		t.Fatalf("other /api/workflows: %d %s", w.Code, w.Body.String())
	}
	for _, wf := range otherWorkflows {
		if wf.ID == "wf-priv" {
			t.Fatalf("non-member should not see wf-priv in /api/workflows")
		}
	}
	var otherMetrics []domain.WorkflowMetrics
	if w := request(other, "GET", "/api/workflow-metrics"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &otherMetrics) != nil {
		t.Fatalf("other /api/workflow-metrics: %d %s", w.Code, w.Body.String())
	}
	for _, m := range otherMetrics {
		if m.WorkflowID == "wf-priv" {
			t.Fatalf("non-member should not see wf-priv in /api/workflow-metrics")
		}
	}
	var otherAnalytics domain.AnalyticsSnapshot
	if w := request(other, "GET", "/api/analytics"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &otherAnalytics) != nil {
		t.Fatalf("other /api/analytics: %d %s", w.Code, w.Body.String())
	}
	if otherAnalytics.Activity.Requirements > 1 {
		t.Fatalf("non-member /api/analytics should exclude private project requirements, got %d", otherAnalytics.Activity.Requirements)
	}

	// List endpoints filter out unjoined project data for non-members.
	var otherIssues []domain.Issue
	if w := request(other, "GET", "/api/issues"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &otherIssues) != nil {
		t.Fatalf("other /api/issues: %d %s", w.Code, w.Body.String())
	}
	for _, item := range otherIssues {
		if item.ProjectID == "p1" {
			t.Fatalf("non-member should not see p1 issues: %+v", otherIssues)
		}
	}
	var otherP1Issues []domain.Issue
	if w := request(other, "GET", "/api/issues?projectId=p1"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &otherP1Issues) != nil || len(otherP1Issues) != 0 {
		t.Fatalf("non-member /api/issues?projectId=p1: want empty, got %d %+v", w.Code, otherP1Issues)
	}
	var otherRuns []domain.Run
	if w := request(other, "GET", "/api/runs"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &otherRuns) != nil || len(otherRuns) != 0 {
		t.Fatalf("non-member /api/runs: want empty, got %d %+v", w.Code, otherRuns)
	}
	var otherTasks []domain.Task
	if w := request(other, "GET", "/api/tasks"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &otherTasks) != nil || len(otherTasks) != 0 {
		t.Fatalf("non-member /api/tasks: want empty, got %d %+v", w.Code, otherTasks)
	}
	var otherRepos []domain.Repository
	if w := request(other, "GET", "/api/repositories"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &otherRepos) != nil {
		t.Fatalf("other /api/repositories: %d %s", w.Code, w.Body.String())
	}
	for _, r := range otherRepos {
		if r.ProjectID == "p1" {
			t.Fatalf("non-member should not see p1 repos: %+v", otherRepos)
		}
	}

	// Owner, viewer and platform admin still see p1's issues.
	for name, cookie := range map[string]*http.Cookie{"owner": owner, "viewer": viewer, "admin": admin} {
		var list []domain.Issue
		if w := request(cookie, "GET", "/api/issues?projectId=p1"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list) != 1 {
			t.Fatalf("%s /api/issues?projectId=p1: want 1, got %d %+v", name, w.Code, list)
		}
	}
}

// The issue author, project role and actual run actor can all be different.
func TestRunRecordIsolation(t *testing.T) {
	f := newApproverFixture(t)
	const pid = "approver-project"
	p, _ := f.store.Project(pid)
	p.Members[0].Role = "maintainer"
	p.Members[1].Role = "viewer"
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(f.store.PutProject(p))
	must(f.store.PutProject(domain.Project{ID: "elsewhere", OwnerID: f.designated.ID}))
	must(f.store.PutIssue(domain.Issue{ID: "linked", ProjectID: pid, Title: "example"}))
	must(f.store.PutUser(domain.User{LoginName: "records-admin"}))
	admin, _ := f.store.UserByLoginName("records-admin")
	_, err := f.store.GrantPlatformAdmin(admin.LoginName)
	must(err)
	put := func(id, project, issue, parent, kind string, uid int64) {
		must(f.store.PutRun(domain.Run{ID: id, Kind: kind, Status: "succeeded", ExecutionContext: domain.TelemetryContext{ProjectID: project, IssueID: issue, ParentRunID: parent, ResponsibleUserID: uid}, Artifacts: []domain.Artifact{{ID: "result-" + id, Name: "result", Content: "example", RunID: id}}}))
	}
	put("mine", pid, "linked", "", "", f.designated.ID)
	put("peer", pid, "linked", "", "", f.bystander.ID)
	put("child", pid, "linked", "peer", "", f.bystander.ID)
	put("issue-only", "", "linked", "", "", f.bystander.ID)
	put("orphan", pid, "", "", "", 0)
	put("personal", "", "", "", "", f.bystander.ID)
	put("unowned", "", "", "", "", 0)
	put("private-ws", "", "", "", domain.RunKindWorkspace, f.bystander.ID)
	put("other-project", "elsewhere", "", "", "", f.owner.ID)
	must(f.store.PutTask(domain.Task{ID: "peer-task", IssueID: "linked", RunID: "peer", Status: "completed"}))
	get := func(user domain.User, path string, want int) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		f.api.ServeHTTP(rec, authedRequest(t, httptest.NewRequest("GET", path, nil), user))
		if rec.Code != want {
			t.Fatalf("%s %s got %d want %d", user.LoginName, path, rec.Code, want)
		}
		return rec.Body.Bytes()
	}
	check := func(user domain.User, path string, want ...string) {
		t.Helper()
		var rows []domain.Run
		must(json.Unmarshal(get(user, path, 200), &rows))
		ids := map[string]bool{}
		for _, row := range rows {
			ids[row.ID] = true
		}
		if len(ids) != len(want) {
			t.Fatalf("%s %s got %v want %v", user.LoginName, path, ids, want)
		}
		for _, id := range want {
			if !ids[id] {
				t.Fatalf("missing %s from %v", id, ids)
			}
		}
	}
	check(f.designated, "/api/runs", "mine", "other-project")
	check(f.bystander, "/api/runs", "peer", "child", "issue-only", "personal", "private-ws")
	check(f.bystander, "/api/runs?projectId="+pid, "peer", "child", "issue-only")
	check(f.owner, "/api/runs", "mine", "peer", "child", "issue-only", "orphan")
	check(admin, "/api/runs", "mine", "peer", "child", "issue-only", "orphan", "other-project")
	check(f.designated, "/api/issues/linked/runs", "mine")
	check(f.bystander, "/api/issues/linked/runs", "peer", "child", "issue-only")
	for _, suffix := range []string{"", "/logs", "/logs.txt", "/telemetry", "/stream", "/artifacts/result-peer?download=1", "/preview/download", "/workspace/tree", "/eval/stream"} {
		get(f.designated, "/api/runs/peer"+suffix, 403)
	}
	get(f.designated, "/api/tasks/peer-task", 403)
	if bytes.Contains(get(f.designated, "/api/tasks", 200), []byte("peer-task")) {
		t.Fatal("unrelated task visible")
	}
	get(f.bystander, "/api/tasks/peer-task", 200)
	get(f.bystander, "/api/runs/peer/artifacts/result-peer?download=1", 200)
	get(f.owner, "/api/runs/child", 200)
	get(f.owner, "/api/runs/other-project", 403)
	get(admin, "/api/runs/orphan", 200)
	get(admin, "/api/runs/personal", 403)
	get(admin, "/api/runs/private-ws/artifacts/result-private-ws", 403)
	get(f.bystander, "/api/runs/issue-only", 200)
	p, _ = f.store.Project(pid)
	p.Members = p.Members[:1]
	must(f.store.PutProject(p))
	check(f.bystander, "/api/runs", "personal", "private-ws")
	get(f.bystander, "/api/runs/peer/logs", 403)
	get(f.bystander, "/api/runs/issue-only", 403)
}

func TestRunRecordDesignatedApprovalOnly(t *testing.T) {
	f := newApproverFixture(t)
	run := f.waitingRun(t, "decision")
	run.ExecutionContext.ResponsibleUserID = f.owner.ID
	run.Input = "private input"
	run.Nodes["build"].Output = "private result"
	run.WorkflowSnapshot.Nodes[1].TaskPrompt = "check release"
	if err := f.store.PutRun(run); err != nil {
		t.Fatal(err)
	}
	requestJSONAuthed[map[string]any](t, f.api, f.designated, "GET", "/api/runs/decision", nil, 403)
	rows := requestJSONAuthed[[]domain.Run](t, f.api, f.designated, "GET", "/api/approvals/pending", nil, 200)
	if len(rows) != 1 || rows[0].Input != "" || rows[0].Nodes["build"] != nil || rows[0].Nodes["gate"] == nil || len(rows[0].Artifacts) != 0 || rows[0].WorkflowSnapshot.Nodes[1].TaskPrompt != "check release" {
		t.Fatal("incorrect approval projection")
	}
	if got := requestJSONAuthed[[]domain.Run](t, f.api, f.bystander, "GET", "/api/approvals/pending", nil, 200); len(got) != 0 {
		t.Fatal("approval visible to bystander")
	}
	requestJSONAuthed[map[string]any](t, f.api, f.designated, "POST", "/api/runs/decision/approve", map[string]any{"nodeId": "gate"}, 200)
	if got := requestJSONAuthed[[]domain.Run](t, f.api, f.designated, "GET", "/api/approvals/pending", nil, 200); len(got) != 0 {
		t.Fatal("ended approval remained visible")
	}
}

func TestRunRecordAssignedMaterials(t *testing.T) {
	f := newApproverFixture(t)
	r := f.waitingRun(t, "parallel")
	r.Status = "running"
	r.ExecutionContext.ResponsibleUserID = f.owner.ID
	r.WorkflowSnapshot.Nodes[1].ReviewSource = "build"
	r.WorkflowSnapshot.Nodes = append(r.WorkflowSnapshot.Nodes, domain.WorkflowNode{ID: "cleanup", Type: "script", ReviewCleanup: "build"})
	r.Nodes["cleanup"] = &domain.NodeRun{NodeID: "cleanup", Status: "succeeded", Attempt: 1}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("review")))
	r.Nodes["build"].Output = "private"
	r.Nodes["build"].ReviewBatch = &domain.ReviewBatch{Kind: "cases", Digest: "receipt", Files: []domain.ReviewFile{{ID: "approved", SHA256: digest}}}
	r.Artifacts = []domain.Artifact{
		{ID: "approved", RunID: r.ID, NodeID: "build", Attempt: 1, Path: "delivery/confirmed/cases/test.md", Name: fmt.Sprintf("review-%x", sha256.Sum256([]byte("cases/test.md"))), Content: "review", SHA256: digest},
		{ID: "other", RunID: r.ID, NodeID: "gate", Attempt: 1, Name: "other", Content: "private"},
	}
	if err := f.store.PutRun(r); err != nil {
		t.Fatal(err)
	}
	rows := requestJSONAuthed[[]domain.Run](t, f.api, f.designated, "GET", "/api/approvals/pending", nil, 200)
	if len(rows) != 1 || len(rows[0].Artifacts) != 1 || rows[0].Artifacts[0].Content != "" || rows[0].Nodes["build"] == nil || rows[0].Nodes["build"].Output != "" || rows[0].Nodes["build"].ReviewBatch == nil {
		t.Fatalf("invalid projection: %+v", rows)
	}
	check := func(u domain.User, method, suffix string, want int) {
		w := httptest.NewRecorder()
		f.api.ServeHTTP(w, authedRequest(t, httptest.NewRequest(method, "/api/runs/parallel"+suffix, nil), u))
		if w.Code != want || want == 200 && w.Body.String() != "review" {
			t.Fatalf("%s %s: %d %s", method, suffix, w.Code, w.Body.String())
		}
	}
	check(f.designated, "GET", "/artifacts/approved", 200)
	check(f.designated, "GET", "/artifacts/other", 403)
	check(f.bystander, "GET", "/artifacts/approved", 403)
	check(f.designated, "DELETE", "", 403)
	for _, suffix := range []string{"/cancel", "/pause", "/resume", "/pass"} {
		check(f.designated, "POST", suffix, 403)
	}
	batch := rows[0].Nodes["build"].ReviewBatch
	requestJSONAuthed[map[string]any](t, f.api, f.designated, "POST", "/api/runs/parallel/approve", domain.HumanDecision{NodeID: "gate", Expected: &domain.NodeDecisionExpectation{Status: "waiting_approval", Attempt: 1}, Review: &domain.ReviewChoice{Digest: batch.Digest, Files: batch.Files}}, 200)
	check(f.designated, "GET", "/artifacts/approved", 403)
}
