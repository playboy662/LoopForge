package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestPublishSharedSchedulePreviewListsTransitiveAutoSharesAndBlockers(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h := New(s, engine.New(s, runtime.NewManager(t.TempDir())), nil, "", "")

	if err := s.PutProject(domain.Project{ID: "proj-pub", Name: "Publish Project"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRule(domain.RuleDefinition{ID: "rule-priv", Name: "私有规则", ProjectID: "proj-pub"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSkill(domain.SkillDefinition{ID: "skill-from-role", Name: "角色绑定技能", ProjectID: "proj-pub"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSkill(domain.SkillDefinition{ID: "skill-already", Name: "已共享技能", ProjectID: "proj-pub", Shared: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAgent(domain.AgentDefinition{
		ID: "role-priv", Name: "私有角色", ProjectID: "proj-pub",
		Rules: []string{"rule-priv"}, Skills: []string{"skill-from-role"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSandbox(domain.SandboxProfile{ID: "sb-priv", Name: "私有沙箱", Driver: "native", ProjectID: "proj-pub", Shared: false}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutWorkflow(domain.WorkflowDefinition{
		ID: "wf-auto", Name: "自动沙箱流程", ProjectID: "proj-pub", AutoSelectSandbox: true,
		Nodes: []domain.WorkflowNode{{ID: "n1", Type: "agent", AgentID: "role-priv"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutWorkflow(domain.WorkflowDefinition{
		ID: "wf-priv-sb", Name: "私有沙箱流程", ProjectID: "proj-pub", SandboxProfileID: "sb-priv",
		Nodes: []domain.WorkflowNode{{ID: "n1", Type: "agent", AgentID: "role-priv"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Case 1: Transitive private SOP -> private role -> private rule + private skill; read-only (must NOT mutate Shared).
	jobAuto := domain.ScheduleJob{
		ID: "job-pub-auto", ProjectID: "proj-pub", Name: "自动共享预检", SkipDispatch: true,
		AssistantPrompt: "巡检", IntervalSec: 3600,
		References: []domain.AssistantReference{
			{Type: "sop", ID: "wf-auto"},
			{Type: "skill", ID: "skill-already"},
		},
	}
	if err := putHistoricalHTTPPayload(s, "schedule_jobs", jobAuto.ID, jobAuto.Name, jobAuto); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/schedule-jobs/job-pub-auto/publish-preview", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET publish-preview = %d %s", w.Code, w.Body.String())
	}
	var preview domain.SharedSchedulePublishPreview
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.CanPublish || len(preview.Blockers) == 0 {
		t.Fatalf("private dependency silently shared: %+v", preview)
	}
	if ag, _ := s.Agent("role-priv"); ag.Shared {
		t.Fatal("preview changed private role")
	}
	if rule, _ := s.Rule("rule-priv"); rule.Shared {
		t.Fatal("preview changed private rule")
	}
	rule, _ := s.Rule("rule-priv")
	rule.Shared = true
	if err := s.PutRule(rule); err != nil {
		t.Fatal(err)
	}
	skill, _ := s.Skill("skill-from-role")
	skill.Shared = true
	if err := s.PutSkill(skill); err != nil {
		t.Fatal(err)
	}
	role, _ := s.Agent("role-priv")
	role.Shared = true
	if err := s.PutAgent(role); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/schedule-jobs/job-pub-auto/publish-preview", nil))
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &preview) != nil || !preview.CanPublish || len(preview.Blockers) != 0 {
		t.Fatalf("explicitly shared dependencies not recognized: %s", w.Body.String())
	}

	// Case 2: Unshared sandbox + unsupported issue reference reported upfront as blockers.
	jobBlocked := domain.ScheduleJob{
		ID: "job-pub-blocked", ProjectID: "proj-pub", Name: "阻塞预检", SkipDispatch: true,
		AssistantPrompt: "巡检", IntervalSec: 3600,
		References: []domain.AssistantReference{
			{Type: "sop", ID: "wf-priv-sb"},
			{Type: "issue", ID: "iss-1"},
		},
	}
	if err := putHistoricalHTTPPayload(s, "schedule_jobs", jobBlocked.ID, jobBlocked.Name, jobBlocked); err != nil {
		t.Fatal(err)
	}
	wb := httptest.NewRecorder()
	h.ServeHTTP(wb, httptest.NewRequest(http.MethodGet, "/api/schedule-jobs/job-pub-blocked/publish-preview", nil))
	if wb.Code != http.StatusOK {
		t.Fatalf("GET blocked publish-preview = %d %s", wb.Code, wb.Body.String())
	}
	var blocked domain.SharedSchedulePublishPreview
	if err := json.Unmarshal(wb.Body.Bytes(), &blocked); err != nil {
		t.Fatal(err)
	}
	if blocked.CanPublish || len(blocked.Blockers) != 2 {
		t.Fatalf("expected canPublish=false with 2 blockers, got %+v", blocked)
	}
	var sawSandbox, sawIssue bool
	for _, b := range blocked.Blockers {
		if b.Type == "sandbox" && strings.Contains(b.Message, "私有沙箱") {
			sawSandbox = true
		}
		if b.Type == "issue" && strings.Contains(b.Message, "不支持") {
			sawIssue = true
		}
	}
	if !sawSandbox || !sawIssue {
		t.Fatalf("expected sandbox and unsupported issue blockers, got %+v", blocked.Blockers)
	}
}
