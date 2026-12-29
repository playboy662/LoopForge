package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/knowledge"
)

func TestWorkbenchIssueReferencesRequireCurrentProject(t *testing.T) {
	h, user := workbenchFixture(t)
	if err := h.repo.PutProject(domain.Project{ID: "other-project", Name: "Other", OwnerID: user.ID}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"workbench", "other-project"} {
		if err := h.repo.PutIssue(domain.Issue{ID: p + "-issue", Title: "Requirement", ProjectID: p, SOPMode: domain.IssueSOPNone}); err != nil {
			t.Fatal(err)
		}
	}
	for _, project := range []string{"", "workbench", "other-project"} {
		for _, kind := range []string{"", "issue"} {
			c, rec := workbenchContext(user, "GET", "/api/assistant/references?scope=all&projectId="+project+"&type="+kind, bytes.NewBuffer(nil))
			h.workbenchReferences(c)
			if rec.Code != 200 {
				t.Fatal(rec.Code, rec.Body)
			}
			var page struct{ Items []domain.AssistantReference }
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			for _, ref := range page.Items {
				if ref.Type == "issue" && (project == "" || ref.ProjectID != project) {
					t.Fatal("foreign issue leaked", ref)
				}
			}
		}
	}
	for _, project := range []string{"", "other-project"} {
		c, _ := workbenchContext(user, "POST", "/api/assistant/generations", bytes.NewBuffer(nil))
		if _, _, err := h.accessibleWorkbenchReference(c, user.ID, domain.AssistantReference{Type: "issue", ID: "workbench-issue"}, project); err == nil {
			t.Fatal("direct foreign ID accepted")
		}
	}
	c, _ := workbenchContext(user, "POST", "/api/assistant/generations", bytes.NewBuffer(nil))
	if _, _, err := h.accessibleWorkbenchReference(c, user.ID, domain.AssistantReference{Type: "issue", ID: "workbench-issue"}, "workbench"); err != nil {
		t.Fatal(err)
	}
}

func TestIssueMentionKeepsHistoryWithoutActivatingUnavailableWorkflow(t *testing.T) {
	for _, state := range []string{"enabled", "disabled", "archived", "shared", "shared-dependency"} {
		t.Run(state, func(t *testing.T) {
			h, user := workbenchFixture(t)
			svc := knowledge.NewService(h.repo, randomID)
			h.deps.knowledgeSvc = svc
			conn, err := svc.CreateConnector(context.Background(), user.ID, knowledge.ConnectorInput{Type: domain.ConnectorTypeWeKnora, Name: "KB", Enabled: new(true), Endpoint: "https://fixture.invalid", Secret: domain.KnowledgeConnectorSecret{Token: "fixture-token"}})
			if err != nil {
				t.Fatal(err)
			}
			if err := h.repo.PutAgent(domain.AgentDefinition{ID: "kb-role", Name: "Role", ProjectID: "workbench"}); err != nil {
				t.Fatal(err)
			}
			wf := domain.WorkflowDefinition{ID: "bound-loop", Name: "Historical LOOP", ProjectID: "workbench", SandboxProfileID: privateHTTPNativeSandbox(t, h.repo, "workbench"), Nodes: []domain.WorkflowNode{{ID: "node", Type: "agent", AgentID: "kb-role", KnowledgeRefs: []domain.KnowledgeRef{{ConnectorID: conn.ID, Mode: "all"}}}}}
			switch state {
			case "disabled":
				wf.Disabled = true
			case "archived":
				wf.Status = "archived"
			case "shared":
				wf.Shared = true
			case "shared-dependency":
				wf.SandboxProfileID = "test-native"
			}
			if err := putHistoricalHTTPPayload(h.repo, "workflows", wf.ID, wf.Name, wf); err != nil {
				t.Fatal(err)
			}
			issue := domain.Issue{ID: "linked-issue", Title: "Existing requirement", ProjectID: "workbench", WorkflowID: wf.ID}
			if err := putHistoricalHTTPPayload(h.repo, "issues", issue.ID, issue.Title, issue); err != nil {
				t.Fatal(err)
			}
			messages := []assistantMessage{{Role: "user", Content: "Inspect requirement", References: []domain.AssistantReference{{Type: "issue", ID: issue.ID}}}}
			refs, changed := h.resolveMentionedKnowledgeRefs(user.ID, "workbench", assistantConversation{ProjectID: "workbench"}, messages)
			available := state == "enabled"
			if changed != available || (len(refs) > 0) != available {
				t.Fatalf("state %s auto-mounted references: %+v changed=%v", state, refs, changed)
			}
			c, _ := workbenchContext(user, "POST", "/", bytes.NewBuffer(nil))
			req := assistantRequest{ProjectID: "workbench", Messages: messages}
			if err := h.prepareWorkbenchContext(c, &req, user); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(req.contextText, "用户本轮 @ 的需求已绑定 SOP") != available {
				t.Fatalf("state %s execution guidance: %s", state, req.contextText)
			}
			if !strings.Contains(req.contextText, issue.Title) || !strings.Contains(req.contextText, wf.ID) {
				t.Fatal("historical requirement or binding was hidden")
			}
		})
	}
}
