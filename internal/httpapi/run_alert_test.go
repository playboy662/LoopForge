package httpapi

import (
	"agentflow/internal/domain"
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/gin-gonic/gin"
	"strings"
	"testing"
)

func TestRunAlertProjection(t *testing.T) {
	const raw = "private technical trace"
	original := domain.Run{Nodes: map[string]*domain.NodeRun{"ui": {NodeID: "ui", Status: "failed", Attempt: 2, ReworkCount: 1, Error: raw, Output: raw, Activity: raw, Feedback: raw, GateResult: &domain.GateResult{Decision: "fail", Reason: raw, Summary: raw}}}, Events: []domain.RunEvent{{Type: "node.failed", Message: raw}}}
	for _, summary := range []bool{true, false} {
		run := runForViewer(publicRun(original, summary), false)
		b, _ := json.Marshal(run)
		if strings.Contains(string(b), raw) || !strings.Contains(run.Nodes["ui"].Error, "未通过验收") || run.Nodes["ui"].Attempt != 2 {
			t.Fatal("failed to sanitize node")
		}
	}
	if runForViewer(publicRun(original, false), true).Nodes["ui"].Error != raw || original.Events[0].Message != raw {
		t.Fatal("changed original")
	}
}
func TestRunAlertPersistence(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, u := workbenchFixture(t)
	for _, id := range []string{"chat-test", "chat-other"} {
		if err := h.repo.PutAssistantSession(u.ID, domain.AssistantSession{ID: id, ProjectID: "workbench"}); err != nil {
			t.Fatal(err)
		}
	}
	r := domain.Run{ID: "run-demo", Status: "failed", ExecutionContext: domain.TelemetryContext{ProjectID: "workbench"}, Nodes: map[string]*domain.NodeRun{"ui": {NodeID: "ui", Status: "failed", Attempt: 2, ReworkCount: 1}}}
	if err := h.repo.PutRun(r); err != nil {
		t.Fatal(err)
	}
	call := func(actor domain.User, method, id, key string, reader int64) (int, string) {
		c, w := workbenchContext(actor, method, "/run-alerts", bytes.NewBufferString(fmt.Sprintf(`{"userId":%d,"runId":"run-demo","nodeId":"ui","key":"%s"}`, reader, key)))
		c.Params = gin.Params{{Key: "id", Value: id}}
		h.runAlerts(c)
		c.Writer.WriteHeaderNow()
		return w.Code, w.Body.String()
	}
	const key = "run-demo:ui:2:1:failed"
	for range 2 {
		if code, _ := call(u, "POST", "chat-test", key, u.ID); code != 204 {
			t.Fatal(code)
		}
	}
	if code, b := call(u, "GET", "chat-test", "", u.ID); code != 200 || strings.Count(b, key) != 1 {
		t.Fatal(code, b)
	}
	if code, b := call(u, "GET", "chat-other", "", u.ID); code != 200 || strings.Contains(b, key) {
		t.Fatal(code)
	}
	if code, _ := call(u, "POST", "chat-test", key, u.ID+1); code != 400 {
		t.Fatal(code)
	}
	if code, _ := call(u, "POST", "chat-test", "run-demo:ui:3:1:failed", u.ID); code != 409 {
		t.Fatal(code)
	}
	if err := h.repo.PutUser(domain.User{LoginName: "outside"}); err != nil {
		t.Fatal(err)
	}
	other, _ := h.repo.UserByLoginName("outside")
	if code, _ := call(other, "GET", "chat-test", "", other.ID); code != 403 {
		t.Fatalf("outside %d", code)
	}
	p, _ := h.repo.Project("workbench")
	p.Members = append(p.Members, domain.ProjectMember{UserID: other.ID, Role: "viewer"})
	if err := h.repo.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if code, b := call(other, "GET", "chat-test", "", other.ID); code != 200 || strings.Contains(b, key) {
		t.Fatal(code, b)
	}
	if code, _ := call(other, "POST", "chat-test", key, other.ID); code != 204 {
		t.Fatal(code)
	}
	if err := h.repo.DeleteAssistantSession(u.ID, "chat-test"); err != nil {
		t.Fatal(err)
	}
	if keys, err := h.repo.DismissedRunAlerts(other.ID, "chat-test"); err != nil || len(keys) > 0 {
		t.Fatal("orphaned alert")
	}
}
