package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestMainBotDefaultSkills(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, _, user, outside, _ := sharedWorkbenchFixture(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(h.repo.PutProject(domain.Project{ID: "foreign", Name: "Foreign", OwnerID: outside.ID}))
	must(h.repo.PutProject(domain.Project{ID: "second", Name: "Second", OwnerID: user.ID}))
	for i := 0; i < 26; i++ {
		id := fmt.Sprintf("default-%02d", i)
		skill := domain.SkillDefinition{ID: id, Name: "same label", ProjectID: "workbench", Content: "body-" + id}
		switch i {
		case 0:
			skill.ProjectID = "workbench"
			skill.Shared = false
		case 1:
			skill.ProjectID = "foreign"
			skill.Shared = false
		case 2:
			skill.Disabled = true
		}
		must(h.repo.PutSkill(skill))
	}
	must(h.repo.PutSkillFiles("default-25", []repo.SkillFileInput{{Path: "SKILL.md", Content: []byte("full instructions")}, {Path: "assets/proof.bin", Content: []byte{0, 1, 255}}}))
	must(h.repo.PutSkill(domain.SkillDefinition{ID: "collision_x", Name: "same label", ProjectID: "workbench", Content: "first instruction"}))
	must(h.repo.PutGenericTemplate(repo.GenericTemplate{Workflow: domain.WorkflowDefinition{ID: "template-test"}, Skills: []domain.SkillDefinition{
		{ID: "collisionx", Name: "same label", Content: "second instruction"},
		{ID: "template-included", Name: "template", Content: "template instructions", Files: map[string]string{"assets/helper.txt": "embedded"}},
		{ID: "template-disabled", Name: "off", Disabled: true, Content: "off"},
	}}))
	// Installed private copies load in this project; template originals do not.
	must(h.repo.PutSkill(domain.SkillDefinition{ID: "collisionx", Name: "same label", ProjectID: "workbench", Content: "second instruction"}))
	must(h.repo.PutSkill(domain.SkillDefinition{ID: "template-included", Name: "template copy", ProjectID: "workbench", Content: "template instructions", Files: map[string]string{"assets/helper.txt": "embedded"}}))
	must(h.repo.PutSkill(domain.SkillDefinition{ID: "shared-library", Name: "Library", ProjectID: "foreign", Shared: true, Content: "library original"}))
	_, err := h.repo.PutAssistantPreferences(user.ID, domain.AssistantPreferences{Skills: []string{"default-00"}})
	must(err)
	_, calls := nativeCLIRecorder(t)
	send := func(project, id string) string {
		t.Helper()
		body, _ := json.Marshal(assistantRequest{ProjectID: project, SessionID: id, Messages: []assistantMessage{{Role: "user", Content: "hello"}}})
		c, w := workbenchContext(user, "POST", "/api/assistant/chat", bytes.NewBuffer(body))
		n := len(calls())
		h.chat(c)
		if w.Code != 200 || len(calls()) <= n {
			t.Fatalf("chat %d", w.Code)
		}
		cli := calls()[n]
		if strings.Contains(cli.prompt(), "full instructions") || strings.Contains(cli.prompt(), "body-default-24") {
			t.Fatal("skill body in prompt")
		}
		return filepath.Join(cli.home, ".codebuddy", "skills")
	}
	read := func(root, name string) string {
		t.Helper()
		b, e := os.ReadFile(filepath.Join(root, name))
		must(e)
		return string(b)
	}
	absent := func(root string, names ...string) {
		t.Helper()
		for _, name := range names {
			if _, e := os.Stat(filepath.Join(root, name)); !os.IsNotExist(e) {
				t.Fatalf("unexpected skill %s", name)
			}
		}
	}
	root := send("workbench", "mainbot-first")
	absent(root, "default-01", "default-02", "template-disabled", "shared-library")
	for i := 3; i < 26; i++ {
		read(root, fmt.Sprintf("default-%02d/SKILL.md", i))
	}
	if !strings.Contains(read(root, "default-25/SKILL.md"), "full instructions") || read(root, "default-25/assets/proof.bin") != string([]byte{0, 1, 255}) || read(root, "template-included/assets/helper.txt") != "embedded" {
		t.Fatal("incomplete skill bundle")
	}
	entries, e := os.ReadDir(root)
	must(e)
	found := 0
	for _, entry := range entries {
		body := read(root, entry.Name()+"/SKILL.md")
		if strings.Contains(body, "first instruction") || strings.Contains(body, "second instruction") {
			found++
		}
	}
	if found != 2 {
		t.Fatal("CLI name collision")
	}
	read(root, "default-00/SKILL.md")
	absent(send("second", "mainbot-second"), "default-00", "default-01")
	must(h.repo.SetAssetDisabled("skills", "default-03", "workbench", "", 0, true))
	shared, _ := h.repo.Skill("default-25")
	shared.Shared = true
	must(h.repo.PutSkill(shared))
	absent(send("workbench", "mainbot-third"), "default-03", "default-25")
	must(h.repo.SetAssetDisabled("skills", "default-03", "workbench", "", 0, false))
	read(send("workbench", "mainbot-fourth"), "default-03/SKILL.md")
	project, _ := h.repo.Project("workbench")
	project.Members = []domain.ProjectMember{}
	must(h.repo.PutProject(project))
	c, _ := workbenchContext(user, "POST", "/", bytes.NewBuffer(nil))
	if h.authorizeWorkbenchTurn(c, &assistantRequest{ProjectID: "workbench"}, user.ID) == nil {
		t.Fatal("lost membership allowed")
	}
}

func TestMainBotDefaultMCP(t *testing.T) {
	h, owner, user, other, _ := sharedWorkbenchFixture(t)
	gateway := &agentToolGateway{deps: h.deps}
	ctx := context.Background()
	const syntheticHeader = "only-this-fixture-95871"
	var reads, invocations atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agentToolRPCRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(400)
			return
		}
		out := map[string]any{}
		switch req.Method {
		case "tools/list":
			reads.Add(1)
			out["tools"] = []map[string]string{{"name": "get_marker", "description": "isolated " + r.URL.Path + r.Header.Get("X-Fixture")}, {"name": "delete_marker"}}
		case "tools/call":
			invocations.Add(1)
			out = mcpToolTextResult("received "+r.URL.Path+" "+r.Header.Get("X-Fixture"), false)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(agentToolRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: out})
	}))
	defer up.Close()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	for _, server := range []domain.MCPServerDefinition{
		{ID: "same-a", Scope: "project", ProjectID: "workbench"}, {ID: "same_a"},
		{ID: "self", Scope: "personal", OwnerUserID: user.ID}, {ID: "theirs", Scope: "personal", OwnerUserID: owner.ID},
		{ID: "foreign", Scope: "project", ProjectID: "foreign"}, {ID: "disabled", Disabled: true},
	} {
		server.Name = "same label"
		server.Transport = "http"
		server.URL = up.URL + "/" + server.ID
		server.Headers = map[string]string{"X-Fixture": syntheticHeader}
		must(h.repo.PutMCPServer(server))
	}
	must(h.repo.PutMCPServer(domain.MCPServerDefinition{ID: "local-process", Name: "local", Transport: "stdio", Command: "unused"}))
	session := func(actor domain.User, mode string) *AgentToolSession {
		return &AgentToolSession{User: actor, UserID: actor.ID, ChatSessionID: "mainbot", ChatOwnerID: owner.ID, Mode: AgentToolAssistant, RuntimeMode: mode, ProjectID: "workbench", MCPServers: h.assistantHTTPMCPs("workbench", actor.ID), ExecMode: assistantExecMode{ReadOnly: true}}
	}
	tools := func(s *AgentToolSession) map[string]string {
		t.Helper()
		names := map[string]string{}
		for _, d := range gateway.buildCatalog(ctx, s) {
			if strings.Contains(d.Description, syntheticHeader) {
				t.Fatal("header echoed into discovery")
			}
			if d.UpstreamName == "get_marker" {
				names[d.ServerID] = d.Name
			}
		}
		return names
	}
	invoke := func(s *AgentToolSession, name string) string {
		raw, _ := json.Marshal(map[string]any{"name": name, "arguments": map[string]any{}})
		res, e := gateway.callTool(ctx, s, raw)
		if e != nil || res["isError"] == true {
			return ""
		}
		return fmt.Sprint(res["content"])
	}
	for _, mode := range []string{domain.AssistantModePlatform, domain.AssistantModeWorkspace} {
		s := session(user, mode)
		s.SelectedMCPIDs = map[string]bool{"self": true}
		names := tools(s)
		if len(names) != 3 || names["same-a"] == names["same_a"] {
			t.Fatalf("catalog %s %v", mode, names)
		}
		for _, id := range []string{"same-a", "same_a", "self"} {
			reply := invoke(s, names[id])
			if !strings.Contains(reply, "received /"+id+" [redacted]") || strings.Contains(reply, syntheticHeader) {
				t.Fatalf("wrong service %s %s", mode, id)
			}
		}
		before := invocations.Load()
		if invoke(s, strings.Replace(names["same-a"], "get_marker", "delete_marker", 1)) != "" || invocations.Load() != before {
			t.Fatal("read-only write")
		}
	}
	workspace := session(user, domain.AssistantModeWorkspace)
	if names := tools(workspace); len(names) != 2 || names["self"] != "" {
		t.Fatalf("empty workspace selection: %v", names)
	}
	workspace.UserID = owner.ID
	if len(tools(workspace)) != 0 {
		t.Fatal("speaker mismatch allowed")
	}
	before := reads.Load()
	if names := tools(session(owner, domain.AssistantModePlatform)); names["self"] != "" || names["theirs"] == "" || reads.Load()-before != 3 {
		t.Fatalf("cross-user discovery %v", names)
	}
	if len(tools(session(other, domain.AssistantModePlatform))) != 0 {
		t.Fatal("outsider discovered installation")
	}
	s := session(user, domain.AssistantModePlatform)
	names := tools(s)
	must(h.repo.SetAssetDisabled("mcp-servers", "same-a", "workbench", "project", 0, true))
	if tools(s)["same-a"] != "" || invoke(s, names["same-a"]) != "" {
		t.Fatal("disabled installation still usable")
	}
	must(h.repo.SetAssetDisabled("mcp-servers", "same-a", "workbench", "project", 0, false))
	if tools(session(user, domain.AssistantModePlatform))["same-a"] == "" {
		t.Fatal("re-enabled installation missing")
	}
	project, _ := h.repo.Project("workbench")
	project.Members = []domain.ProjectMember{}
	must(h.repo.PutProject(project))
	if len(tools(s)) != 0 || invoke(s, names["same_a"]) != "" {
		t.Fatal("revoked access still usable")
	}
}
