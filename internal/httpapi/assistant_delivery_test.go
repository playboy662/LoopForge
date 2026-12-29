package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestAssistantDeliveryCreatePrompt(t *testing.T) {
	h, user := workbenchFixture(t)
	installDeliveryCatalog(t, h.repo)
	_, calls := nativeCLIRecorder(t)
	const project = "workbench"
	const request = "请做完整交付，标题为日期筛选，说明为列表支持按日期筛选并清空条件"
	prompt := func(id, text string) string {
		t.Helper()
		raw, err := json.Marshal(assistantRequest{
			ProjectID: project, SessionID: id, ApprovalMode: AssistantApprovalAuto,
			Messages: []assistantMessage{{Role: "user", Content: text}},
		})
		if err != nil {
			t.Fatal(err)
		}
		c, w := workbenchContext(user, "POST", "/api/assistant/generations", bytes.NewBuffer(raw))
		n := len(calls())
		h.startGeneration(c)
		if w.Code != 202 {
			t.Fatalf("%s: start generation status %d", id, w.Code)
		}
		waitForCompletedGeneration(t, h, user.ID, id)
		got := calls()
		if len(got) != n+1 {
			t.Fatalf("%s: CLI calls %d", id, len(got)-n)
		}
		return got[n].prompt()
	}

	// 从实际 CLI 参数取出示例，避免另写一份能过校验但助手看不到的草稿。
	text := prompt("delivery-new", request)
	for _, required := range []string{"请求批准", "workflows_list", "body.workflowId", "body.id", "path.id", "保存确认不授权派发", "issues_dispatch"} {
		if !strings.Contains(text, required) {
			t.Fatalf("missing guidance: %s", required)
		}
	}
	const prefix = `{"message":`
	var example string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) && strings.Contains(line, `"tool":"issues_save"`) {
			if example != "" {
				t.Fatal("duplicate creation example")
			}
			example = line
		}
	}
	if example == "" {
		t.Fatal("no issues_save example in CLI prompt")
	}
	arguments := strings.NewReplacer("<当前项目ID>", project, "<已确认标题>", "日期筛选",
		"<已确认说明>", "列表支持按日期筛选并清空条件", "<已核对流程ID>", repo.GenericFullDeliveryWorkflowID).Replace(example)
	if !strings.Contains(arguments, `"autoDispatch":false`) || strings.Contains(arguments, `"id":`) {
		t.Fatal("new issue must explicitly disable auto-dispatch and omit IDs")
	}
	g := agentToolGateway{deps: h.deps}
	session := &AgentToolSession{Mode: AgentToolAssistant, ProjectID: project, User: user, UserID: user.ID,
		Final: make(chan AgentTerminalResult, 1), turnMessages: []assistantMessage{{Role: "user", Content: request}}}
	call := json.RawMessage(`{"name":"mcp__agentflow_session__submit_assistant_reply","arguments":` + arguments + `}`)
	if r, err := g.callTool(t.Context(), session, call); err != nil || r["isError"] == true {
		t.Fatalf("prompt example rejected: %v %v", r, err)
	}
	result, ok := session.takeFinal()
	if !ok || result.Assistant == nil || len(result.Assistant.Drafts) != 1 {
		t.Fatal("expected a single confirmation card")
	}
	d := result.Assistant.Drafts[0]
	var issue domain.Issue
	if d.Tool != "issues_save" || d.Auto || d.Saved || d.Proposal != nil || json.Unmarshal(d.Body, &issue) != nil ||
		issue.ProjectID != project || issue.Title != "日期筛选" || issue.Description != "列表支持按日期筛选并清空条件" ||
		issue.WorkflowID != repo.GenericFullDeliveryWorkflowID || issue.AutoDispatch || issue.ID != "" {
		t.Fatal("example did not preserve the confirmed requirement")
	}
	if _, err := g.callTool(t.Context(), session, call); !errors.Is(err, errAgentToolTerminalCommitted) {
		t.Fatalf("duplicate submission: %v", err)
	}
	save := prompt("delivery-save", "只保存需求，不派发")
	if !strings.Contains(save, "body.sopMode=none") || strings.Contains(save, example) || strings.Contains(prompt("delivery-ask", "请做完整交付，别建单"), example) {
		t.Fatal("save-only or negative intent offered the delivery creation example")
	}
	if len(h.repo.ProjectIssues(project)) != 0 || len(h.repo.Runs()) != 0 {
		t.Fatal("draft wrote an issue or started a run")
	}
	if err := h.repo.PutIssue(domain.Issue{ID: "existing", ProjectID: project, Title: "旧需求"}); err != nil {
		t.Fatal(err)
	}
	if err := h.repo.PutAssistantSession(user.ID, domain.AssistantSession{ID: "delivery-bound", ProjectID: project, IssueID: "existing"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(prompt("delivery-bound", request), example) {
		t.Fatal("offered a new issue for a linked conversation")
	}
}

func TestAssistantDeliverySeparateQueries(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"请做完整交付，修改和删除后分别重新查询", repo.GenericFullDeliveryWorkflowID},
		{"请做技术方案，分别查询两个列表", repo.DeliveryArchitectureID},
		{"请做完整交付，分别重新查询，别建单", "ask"},
		{"请做完整交付，别派发", "ask"},
		{"请做完整交付，评分 别修改", "ask"},
		{"请做完整交付，这部分别提交", "ask"},
		{"请做完整交付，这部分别重新查询", "ask"},
		{"请做完整交付，别分别查询", "ask"},
		{"请做完整交付，暂缓建单", "ask"},
		{"暂缓建单", "ask"},
		{"别建单", "ask"},
		{"请做完整交付，先讨论分别重新查询的范围", "ask"},
		{"请做完整交付，还是只测试？", "ask"},
		{"只保存需求，别派发", "save"},
	} {
		if got := deliveryRequestLimit([]assistantMessage{{Role: "user", Content: tc.text}}); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestAssistantDeliverySaveCorrections(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	installDeliveryCatalog(t, s)
	p := domain.Project{ID: "query-test", Key: "QRY", Name: "查询"}
	if err := s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	g := &agentToolGateway{deps: &deps{repo: s}}
	session := &AgentToolSession{Mode: AgentToolAssistant, ProjectID: p.ID, Final: make(chan AgentTerminalResult, 1),
		ExecMode: assistantExecMode{AutoWrite: true}, turnMessages: []assistantMessage{{Role: "user", Content: "请做完整交付，修改后重新查询"}}}
	save := func(key string, value any) json.RawMessage {
		body := map[string]any{"projectId": p.ID, "workflowId": repo.GenericFullDeliveryWorkflowID, "title": "查询", "description": "修改后重新查询"}
		if key != "" {
			body[key] = value
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return json.RawMessage(proposalReply(t, assistantDraft{Tool: "issues_save", Body: raw, Auto: true, Saved: true}))
	}
	for _, tc := range []struct {
		key   string
		value any
		want  string
	}{
		{"workflowId", "", "body.workflowId"},
		{"id", "private-marker", "body.id"},
		{"title", " ", "body.title"},
		{"description", " ", "body.description"},
		{"autoDispatch", true, "body.autoDispatch"},
		{"clarification", "private-marker", "body.clarification"},
		{"createdAt", "private-marker", "workbench_tool_schema"},
	} {
		result, err := g.callTerminal(session, submitAssistantReplyTool, save(tc.key, tc.value))
		out, _ := json.Marshal(result)
		if err != nil || result["isError"] != true || session.finished() || !strings.Contains(string(out), tc.want) || strings.Contains(string(out), "private-marker") {
			t.Errorf("%s: %s, err=%v", tc.key, out, err)
		}
	}
	raw := save("", nil)
	session.IssueID = "bound"
	if r, err := g.callTerminal(session, submitAssistantReplyTool, raw); err != nil || r["isError"] != true || session.finished() {
		t.Fatal("created a new card for an already bound issue")
	}
	// A path ID would otherwise be merged into an update of the linked issue.
	var linked assistantReply
	if err := json.Unmarshal(raw, &linked); err != nil {
		t.Fatal(err)
	}
	linked.Drafts[0].Path = map[string]any{"id": session.IssueID}
	if handled, err := g.assistant().vetDeliveryDraft(session, &linked); !handled || err == nil || !strings.Contains(err.Error(), "path.id") {
		t.Fatalf("accepted an update as a new issue: %v", err)
	}
	session.IssueID = ""
	session.turnMessages[0].Content = "请做完整交付，修改和删除后分别重新查询"
	if r, err := g.callTerminal(session, submitAssistantReplyTool, raw); err != nil || r["isError"] == true {
		t.Fatalf("corrected draft: %v %v", r, err)
	}
	if _, err := g.callTerminal(session, submitAssistantReplyTool, raw); !errors.Is(err, errAgentToolTerminalCommitted) {
		t.Fatalf("repeat: %v", err)
	}
	result, ok := session.takeFinal()
	if !ok || result.Assistant == nil || len(result.Assistant.Drafts) != 1 {
		t.Fatal("expected a single pending draft")
	}
	d := result.Assistant.Drafts[0]
	var issue domain.Issue
	if d.Tool != "issues_save" || d.Auto || d.Saved || d.Proposal != nil || json.Unmarshal(d.Body, &issue) != nil || issue.AutoDispatch || issue.ID != "" || issue.WorkflowID != repo.GenericFullDeliveryWorkflowID {
		t.Fatal("unexpected confirmation card")
	}
	if _, ok := session.takeFinal(); ok || len(s.ProjectIssues(p.ID)) != 0 || len(s.Runs()) != 0 {
		t.Fatal("duplicate receipt, saved issue or automatic dispatch")
	}
}

func TestAssistantDeliveryInheritedSave(t *testing.T) {
	h, _ := workbenchFixture(t)
	installDeliveryCatalog(t, h.repo)
	issue := domain.Issue{ID: "bound", ProjectID: "workbench", Title: "existing", WorkflowID: repo.GenericFullDeliveryWorkflowID}
	if err := putHistoricalHTTPPayload(h.repo, "issues", issue.ID, issue.Title, issue); err != nil {
		t.Fatal(err)
	}
	for _, body := range []map[string]any{{"autoDispatch": true}, {"id": issue.ID, "workflowId": " "}, {"sopBindings": []any{map[string]any{"workflowId": repo.DeliveryProductID}}}} {
		if !deliveryWorkflow(h.deliveryTarget("issues_save", issue.ID, body)) {
			t.Errorf("missed binding: %v", body)
		}
	}
}
