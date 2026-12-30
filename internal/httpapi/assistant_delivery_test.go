package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func configuredAssistantWorkflow(t *testing.T, s *repo.Store, id, project string) domain.WorkflowDefinition {
	t.Helper()
	w := domain.WorkflowDefinition{ID: id, Name: "任意研发阶段", ProjectID: project, RequiresIssue: true, ExecutionSummary: "仅处理所选范围", Status: "published", AutoSelectSandbox: true, Nodes: []domain.WorkflowNode{{ID: "review-custom", Type: "approval"}}}
	if err := s.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	w, _ = s.Workflow(id)
	return w
}

func TestAssistantDeliverySelectionComesFromConfiguration(t *testing.T) {
	for _, text := range []string{"完整交付", "产品方案", "技术方案", "只测试", "只开发"} {
		if got := deliveryRequestLimit([]assistantMessage{{Role: "user", Content: text}}); got != "" {
			t.Fatal("noun mapped to workflow", text, got)
		}
	}
	m := assistantMessage{Role: "user", Content: "请执行所选流程", References: []domain.AssistantReference{{Type: "sop", ID: "own-custom-stage", RequiresIssue: true}}}
	if got := deliveryRequestLimit([]assistantMessage{m}); got != "own-custom-stage" {
		t.Fatal(got)
	}
	m.Content = "不要执行所选流程"
	if got := deliveryRequestLimit([]assistantMessage{m}); got != "ask" {
		t.Fatal("negative intent ignored", got)
	}
	m.Content = "请执行"
	m.References = append(m.References, domain.AssistantReference{Type: "sop", ID: "different", RequiresIssue: true})
	if got := deliveryRequestLimit([]assistantMessage{m}); got != "ask" {
		t.Fatal("ambiguous selection accepted", got)
	}
	if got := deliveryRequestLimit([]assistantMessage{{Role: "user", Content: "只保存需求，不派发"}}); got != "save" {
		t.Fatal(got)
	}
}

func TestAssistantConfiguredWorkflowDraftKeepsConfirmationAndScope(t *testing.T) {
	h, _ := workbenchFixture(t)
	w := configuredAssistantWorkflow(t, h.repo, "custom-stage", "workbench")
	other := configuredAssistantWorkflow(t, h.repo, "custom-other", "workbench")
	makeSession := func(text string) *AgentToolSession {
		return &AgentToolSession{ProjectID: "workbench", turnMessages: []assistantMessage{{Role: "user", Content: "已有需求原文"}, {Role: "user", Content: text, References: []domain.AssistantReference{{Type: "sop", ID: w.ID, RequiresIssue: true, ProjectID: w.ProjectID}}}}}
	}
	reply := func(id string, auto bool) assistantReply {
		b, _ := json.Marshal(map[string]any{"projectId": "workbench", "workflowId": id, "title": "真实标题", "description": "已有需求原文", "autoDispatch": auto})
		return assistantReply{Drafts: []assistantDraft{{Tool: "issues_save", Body: b, Auto: true, Saved: true}}}
	}
	for _, tc := range []struct {
		name, id, text string
		auto           bool
		valid          bool
	}{
		{"selected", w.ID, "请执行所选流程", false, true},
		{"different", other.ID, "请执行所选流程", false, false},
		{"auto", w.ID, "请执行所选流程", true, false},
		{"negative", w.ID, "不要执行", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := reply(tc.id, tc.auto)
			handled, err := h.vetDeliveryDraft(makeSession(tc.text), &r)
			if !handled || (err == nil) != tc.valid {
				t.Fatal(handled, err)
			}
			if tc.valid && (r.Drafts[0].Auto || r.Drafts[0].Saved) {
				t.Fatal("confirmation bypassed")
			}
		})
	}
	session := makeSession("请执行所选流程")
	session.IssueID = "existing"
	r := reply(w.ID, false)
	if _, err := h.vetDeliveryDraft(session, &r); err == nil {
		t.Fatal("created duplicate requirement for linked session")
	}
	w.Shared = true
	if err := h.repo.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	r = reply(w.ID, false)
	if _, err := h.vetDeliveryDraft(makeSession("请执行所选流程"), &r); err == nil {
		t.Fatal("shared workflow directly admitted")
	}
	if len(h.repo.ProjectIssues("workbench")) != 0 || len(h.repo.Runs()) != 0 {
		t.Fatal("draft executed work")
	}
}

func TestAssistantConfiguredExistingRequirementDispatch(t *testing.T) {
	h, user := workbenchFixture(t)
	w := configuredAssistantWorkflow(t, h.repo, "custom-paper", "workbench")
	issue := domain.Issue{ID: "TESTA-1", ProjectID: w.ProjectID, Title: "原需求", WorkflowID: w.ID, Status: "todo"}
	if err := h.repo.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	r := assistantReply{Drafts: []assistantDraft{{Tool: "issues_dispatch", Path: map[string]any{"id": issue.ID}, Body: json.RawMessage(`{"workflowId":"custom-paper"}`), Auto: true}}}
	session := &AgentToolSession{ProjectID: w.ProjectID, IssueID: issue.ID, ChatOwnerID: user.ID, turnMessages: []assistantMessage{{Role: "user", Content: "派发这条已有需求一次", References: []domain.AssistantReference{{Type: "sop", ID: w.ID, ProjectID: w.ProjectID, RequiresIssue: true}}}}}
	if handled, err := h.vetDeliveryDraft(session, &r); !handled || err != nil {
		t.Fatal(handled, err)
	}
	if r.Drafts[0].Auto {
		t.Fatal("dispatch confirmation bypassed")
	}
	session.turnMessages[0].Content = "请先分析，不要派发"
	if _, err := h.vetDeliveryDraft(session, &r); err == nil {
		t.Fatal("negative existing dispatch accepted")
	}
	if !h.deliveryWorkflow(w.ID) || h.deliveryWorkflow("generic-full-delivery-product") {
		t.Fatal("legacy ID inferred without configured workflow")
	}
	if !strings.Contains(deliveryGuidance, "保存确认不授权派发") {
		t.Fatal("guidance lost confirmation separation")
	}
}
