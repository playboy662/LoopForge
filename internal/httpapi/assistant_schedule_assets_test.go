package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

func TestSharedSchedulePinsDirectReferencesAndKeepsNestedBindingsScoped(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, _ := workbenchFixture(t)
	st := h.repo
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(st.PutUser(domain.User{LoginName: "target-owner", CodeBuddyAPIKey: "target-key"}))
	owner, _ := st.UserByLoginName("target-owner")
	check(st.PutProject(domain.Project{ID: "target", Name: "Target", OwnerID: owner.ID}))
	check(st.PutRule(domain.RuleDefinition{ID: "source-rule", Name: "Rule", ProjectID: "workbench", Shared: true, Content: "bound rule"}))
	check(st.PutSkill(domain.SkillDefinition{ID: "source-skill", Name: "Skill", ProjectID: "workbench", Shared: true, Content: "# bound skill"}))
	role := domain.AgentDefinition{ID: "source-role", Name: "Role", ProjectID: "workbench", Shared: true, Prompt: "shared through copy", Rules: []string{"source-rule"}, Skills: []string{"source-skill"}}
	check(st.PutAgent(role))
	check(st.PutAgent(domain.AgentDefinition{ID: "unrelated-role", Name: "Unrelated", ProjectID: "workbench"}))
	check(st.PutSandbox(domain.SandboxProfile{ID: "source-box", Name: "Box", ProjectID: "workbench", Shared: true, Driver: domain.SandboxDriverNative}))
	wf := domain.WorkflowDefinition{ID: "source-sop", Name: "LOOP", ProjectID: "workbench", Shared: true, SandboxProfileID: "source-box", Nodes: []domain.WorkflowNode{{ID: "approve", Type: "approval", Name: "Approve"}}}
	check(st.PutWorkflow(wf))
	source := domain.ScheduleJob{ID: "shared-source", Name: "Shared", ProjectID: "workbench", SkipDispatch: true, AssistantPrompt: "inspect", References: []domain.AssistantReference{{Type: "agent", ID: role.ID}, {Type: "sop", ID: wf.ID}}}
	check(putHistoricalHTTPPayload(st, "schedule_jobs", source.ID, source.Name, source))
	v, err := st.PublishSharedSchedule(source.ID, source.ProjectID, domain.SharedScheduleVersion{Name: "Shared", Prompt: "inspect"}, 0)
	check(err)
	_, err = st.CopyCatalog(repo.CatalogCopyRequest{ProjectID: "target", RequestID: "schedule-copy-fixture", Items: []repo.CatalogCopyItem{{Kind: "agents", ID: role.ID, TargetID: "target-role"}, {Kind: "workflows", ID: wf.ID, TargetID: "target-sop"}}}, func(string, bool) bool { return true })
	check(err)
	enableHTTPTestCopies(t, st, "schedule-copy-fixture", "target")
	refs, err := st.ResolveSharedScheduleCopies(v, "target", nil)
	check(err)
	job := domain.ScheduleJob{ID: "target-subscription", Name: "Subscription", ProjectID: "target", SkipDispatch: true, SharedTaskID: v.ID, SharedTaskVersion: v.Version, References: refs, RunAsUserID: owner.ID}
	check(st.PutScheduleJob(job))
	h.engine = engine.New(st, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces")))
	h.api = New(st, h.engine, tracker.NewService(), "", "")
	newRequest := func(refs []domain.AssistantReference) assistantRequest {
		return assistantRequest{ProjectID: "target", Messages: []assistantMessage{{Role: "user", Content: "inspect", References: refs}}}
	}
	c, _ := workbenchContext(owner, http.MethodPost, "/api/assistant/chat", bytes.NewBuffer(nil))
	original := newRequest(v.References)
	if err := h.prepareWorkbenchContext(c, &original, owner); err == nil {
		t.Fatal("ordinary chat admitted shared originals")
	}
	private := newRequest(refs)
	check(h.prepareWorkbenchContext(c, &private, owner))
	if len(private.roles) != 1 || len(private.roles[0].Rules) != 1 || len(private.roles[0].Skills) != 1 {
		t.Fatalf("copied dependencies lost: %+v", private.roles)
	}
	scope := scheduledAssets{ProjectID: "target", Version: v, JobID: job.ID, References: refs}
	ctx := context.WithValue(c.Request.Context(), scheduledAssetsKey{}, scope)
	c.Request = c.Request.WithContext(ctx)
	scheduled := newRequest(refs)
	check(h.prepareWorkbenchContext(c, &scheduled, owner))
	if len(scheduled.roles) != 1 || !strings.Contains(scheduled.contextText, role.Prompt) {
		t.Fatal("saved private mapping missing from schedule")
	}
	forged := newRequest([]domain.AssistantReference{{Type: "agent", ID: "unrelated-role", ProjectID: "target"}})
	if err := h.prepareWorkbenchContext(c, &forged, owner); err == nil {
		t.Fatal("subscription opened source project")
	}
	wrongProject := newRequest(refs)
	wrongProject.ProjectID = "workbench"
	if err := h.prepareWorkbenchContext(c, &wrongProject, owner); err == nil {
		t.Fatal("subscription bypassed target membership")
	}
	if scheduledAssetRead(ctx, "target", "agents_save", "target-role") || scheduledAssetRead(ctx, "target", "agents_get", role.ID) {
		t.Fatal("subscription allowed writes or source reads")
	}
	if _, err := h.callAssistantPlatform(ctx, owner, "target", assistantMCPCall{Tool: "agents_get", Path: map[string]any{"id": role.ID}}); err == nil {
		t.Fatal("subscription fell back to original")
	}
	if _, err := h.callAssistantPlatform(ctx, owner, "target", assistantMCPCall{Tool: "agents_get", Path: map[string]any{"id": "target-role"}}); err != nil {
		t.Fatal(err)
	}
	ctx = withAssistantExecMode(ctx, assistantExecModeForApproval(AssistantApprovalAuto))
	result, err := h.callAssistantPlatform(ctx, owner, "target", assistantMCPCall{Tool: "runs_start", Body: map[string]any{"workflowId": "target-sop", "projectId": "target", "input": "inspect"}})
	check(err)
	var run domain.Run
	check(json.Unmarshal([]byte(result), &run))
	t.Cleanup(func() { _ = h.engine.Cancel(run.ID) })
	deadline := time.Now().Add(2 * time.Second)
	var stored domain.Run
	for time.Now().Before(deadline) {
		stored, _ = st.RunState(run.ID)
		if stored.Status == "waiting" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if stored.Status != "waiting" || stored.ExecutionContext.ProjectID != "target" || stored.ExecutionContext.ResponsibleUserID != owner.ID || stored.ExecutionContext.SharedScheduleID != v.ID {
		t.Fatalf("wrong subscription run: %+v", stored)
	}
	before := len(st.Runs())
	requestJSONAuthed[map[string]any](t, h.api, owner, http.MethodPost, "/api/runs", map[string]any{"workflowId": wf.ID, "projectId": "target", "sharedScheduleId": v.ID, "sharedScheduleVersion": 1}, 403)
	if len(st.Runs()) != before {
		t.Fatal("forged browser scope created a run")
	}
	check(st.PutSkill(domain.SkillDefinition{ID: "new-shared-binding", Name: "Later", ProjectID: "workbench", Shared: true, Content: "# Later"}))
	role.Skills = append(role.Skills, "new-shared-binding")
	check(st.PutAgent(role))
	if err := h.validateScheduledAssets(ctx, "target"); err != nil {
		t.Fatalf("source change invalidated private mapping: %v", err)
	}
	copied, _ := st.Agent("target-role")
	if len(copied.Skills) != 1 {
		t.Fatal("source edit propagated to copy")
	}
}
