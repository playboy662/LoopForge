package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/schedule"
	"agentflow/internal/tracker"
)

func TestSharedScheduleSubscriptionUsesPinnedVersionAndTargetOwner(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "shared-schedules-test-secret")
	oldDiscover := discoverCLIModels
	discoverCLIModels = func(context.Context, string, string) []string { return []string{"glm-5.3-flash-ioa"} }
	t.Cleanup(func() {
		discoverCLIModels = oldDiscover
		cliModelMu.Lock()
		cliModelCache = map[string]cliModelEntry{}
		cliModelMu.Unlock()
	})
	h, sourceOwner := workbenchFixture(t)
	st := h.repo
	for _, login := range []string{"subscriber", "outsider", "viewer"} {
		if err := st.PutUser(domain.User{LoginName: login, CodeBuddyAPIKey: "key-" + login}); err != nil {
			t.Fatal(err)
		}
	}
	owner, _ := st.UserByLoginName("subscriber")
	outsider, _ := st.UserByLoginName("outsider")
	viewer, _ := st.UserByLoginName("viewer")
	if err := st.PutProject(domain.Project{ID: "subscriber", Name: "Target", OwnerID: owner.ID, Members: []domain.ProjectMember{{UserID: viewer.ID, Role: "viewer"}}}); err != nil {
		t.Fatal(err)
	}
	source := domain.ScheduleJob{ID: "publish-source", ProjectID: "workbench", Name: "巡检", SkipDispatch: true, AssistantPrompt: "Source prompt", IntervalSec: 3600, TimeoutMinutes: 90, AssistantModel: "glm-5.3-flash-ioa", OwnerUserID: sourceOwner.ID}
	privateSkill := domain.SkillDefinition{ID: "private-source-skill", Name: "Private source skill", ProjectID: source.ProjectID, Content: "# Source skill"}
	if err := st.PutSkill(privateSkill); err != nil {
		t.Fatal(err)
	}
	if err := st.PutIssue(domain.Issue{ID: "source-private-issue", ProjectID: source.ProjectID, Title: "Private source issue"}); err != nil {
		t.Fatal(err)
	}
	source.References = []domain.AssistantReference{{Type: "skill", ID: privateSkill.ID}}
	if err := st.PutScheduleJob(source); err != nil {
		t.Fatal(err)
	}
	server := New(st, engine.New(st, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces"))), tracker.NewService(), "", "")
	publish := map[string]any{"baseVersion": 0, "name": "共享巡检", "prompt": "old: {{params.days}} days", "parameters": []domain.ScheduleParameter{{Name: "days", Label: "天数", Type: "integer", Required: true, Default: "3"}}}
	requestJSONAuthed[map[string]any](t, server, owner, http.MethodPost, "/api/schedule-jobs/publish-source/publish", publish, 403)
	requestJSONAuthed[map[string]any](t, server, sourceOwner, http.MethodPost, "/api/schedule-jobs/publish-source/publish", map[string]any{"baseVersion": -1}, 400)
	requestJSONAuthed[map[string]any](t, server, sourceOwner, http.MethodPost, "/api/schedule-jobs/publish-source/publish", map[string]any{}, 400)
	source.References = []domain.AssistantReference{{Type: "issue", ID: "source-private-issue"}}
	if err := st.PutScheduleJob(source); err != nil {
		t.Fatal(err)
	}
	requestJSONAuthed[map[string]any](t, server, sourceOwner, http.MethodPost, "/api/schedule-jobs/publish-source/publish", publish, 400)
	source.References = []domain.AssistantReference{{Type: "skill", ID: privateSkill.ID}}
	if err := st.PutScheduleJob(source); err != nil {
		t.Fatal(err)
	}
	v1 := requestJSONAuthed[domain.SharedScheduleVersion](t, server, sourceOwner, http.MethodPost, "/api/schedule-jobs/publish-source/publish", publish, 201)
	if v1.Version != 1 || v1.SourceProjectID != "workbench" || v1.TimeoutMinutes != 90 || !sameScheduleReferenceIDs(v1.References, source.References) || !v1.HasAsset("skill", privateSkill.ID) {
		t.Fatalf("invalid first publication %+v", v1)
	}
	raw, _ := json.Marshal(v1)
	if strings.Contains(string(raw), "key-") || strings.Contains(string(raw), "test-only") || strings.Contains(string(raw), "ownerUserId") {
		t.Fatalf("publication leaked execution identity: %s", raw)
	}
	requestJSONAuthed[map[string]any](t, server, sourceOwner, http.MethodPost, "/api/schedule-jobs/publish-source/publish", publish, 409)
	binding := map[string]any{"projectId": "subscriber", "skipDispatch": true, "sharedTaskId": v1.ID, "sharedTaskVersion": 1, "parameterValues": map[string]string{"days": "5"}, "assistantPrompt": "untrusted copy", "enabled": true}
	binding["references"] = []domain.AssistantReference{{Type: "issue", ID: "source-private-issue"}}
	requestJSONAuthed[map[string]any](t, server, owner, http.MethodPost, "/api/schedule-jobs", binding, 400)
	delete(binding, "references")
	requestJSONAuthed[map[string]any](t, server, sourceOwner, http.MethodPost, "/api/schedule-jobs", binding, 403)
	requestJSONAuthed[map[string]any](t, server, viewer, http.MethodPost, "/api/schedule-jobs", binding, 403)
	requestJSONAuthed[map[string]any](t, server, owner, http.MethodPost, "/api/schedule-jobs", binding, 400)
	copyPrivateScheduleAsset(t, st, "skills", privateSkill.ID, "subscriber", "subscription-skill")
	privateRefs := []domain.AssistantReference{{Type: "skill", ID: "subscription-skill"}}
	subscribed := requestJSONAuthed[domain.ScheduleJob](t, server, owner, http.MethodPost, "/api/schedule-jobs", binding, 200)
	if subscribed.AssistantPrompt != "" || subscribed.OwnerUserID != owner.ID || subscribed.IntervalSec != 3600 || subscribed.TimeoutMinutes != 90 || subscribed.SharedTaskVersion != 1 || subscribed.ParameterValues["days"] != "5" || !sameScheduleReferenceIDs(subscribed.References, privateRefs) {
		t.Fatalf("invalid binding %+v", subscribed)
	}
	clientIDBinding := map[string]any{"id": "client-sub-id", "projectId": "subscriber", "skipDispatch": true, "sharedTaskId": v1.ID, "sharedTaskVersion": 1, "parameterValues": map[string]string{"days": "5"}, "enabled": true}
	clientSubscribed := requestJSONAuthed[domain.ScheduleJob](t, server, owner, http.MethodPost, "/api/schedule-jobs", clientIDBinding, 200)
	if clientSubscribed.ID != "client-sub-id" || clientSubscribed.IntervalSec != 3600 || clientSubscribed.TimeoutMinutes != 90 {
		t.Fatalf("client-id new subscription did not inherit schedule defaults: %+v", clientSubscribed)
	}
	overrideBinding := map[string]any{"id": "client-sub-override", "projectId": "subscriber", "skipDispatch": true, "sharedTaskId": v1.ID, "sharedTaskVersion": 1, "parameterValues": map[string]string{"days": "5"}, "timeoutMinutes": 45, "enabled": true}
	overrideSubscribed := requestJSONAuthed[domain.ScheduleJob](t, server, owner, http.MethodPost, "/api/schedule-jobs", overrideBinding, 200)
	if overrideSubscribed.TimeoutMinutes != 45 {
		t.Fatalf("explicit timeoutMinutes override was lost: %+v", overrideSubscribed)
	}
	requestJSONAuthed[map[string]any](t, server, owner, http.MethodDelete, "/api/schedule-jobs/client-sub-id", nil, 200)
	requestJSONAuthed[map[string]any](t, server, owner, http.MethodDelete, "/api/schedule-jobs/client-sub-override", nil, 200)
	requestJSONAuthed[map[string]any](t, server, owner, http.MethodPost, "/api/schedule-jobs/"+subscribed.ID+"/publish", publish, 400)
	for _, actor := range []domain.User{sourceOwner, outsider, viewer} {
		for _, route := range []struct{ method, path string }{{http.MethodDelete, "/api/schedule-jobs/" + subscribed.ID}, {http.MethodPost, "/api/schedule-jobs/" + subscribed.ID + "/run"}} {
			requestJSONAuthed[map[string]any](t, server, actor, route.method, route.path, nil, 403)
		}
	}
	for _, actor := range []domain.User{sourceOwner, outsider} {
		jobs := requestJSONAuthed[[]domain.ScheduleJob](t, server, actor, http.MethodGet, "/api/schedule-jobs", nil, 200)
		for _, job := range jobs {
			if job.ID == subscribed.ID {
				t.Fatal("private subscription leaked through list")
			}
		}
		bootstrap := requestJSONAuthed[map[string]json.RawMessage](t, server, actor, http.MethodGet, "/api/bootstrap", nil, 200)
		if strings.Contains(string(bootstrap["scheduleJobs"]), subscribed.ID) {
			t.Fatal("private subscription leaked through bootstrap")
		}
	}
	jobs := requestJSONAuthed[[]domain.ScheduleJob](t, server, viewer, http.MethodGet, "/api/schedule-jobs", nil, 200)
	visible := false
	for _, job := range jobs {
		if job.ID == subscribed.ID {
			visible = true
			if !sameScheduleReferenceIDs(job.References, privateRefs) || job.References[0].ProjectID != "subscriber" {
				t.Fatalf("subscription list returned source references: %+v", job.References)
			}
		}
	}
	if !visible {
		t.Fatal("project viewer cannot read subscription")
	}
	// Publishing does not mutate any subscription. New required inputs are checked on explicit upgrade.
	publish["baseVersion"] = 1
	publish["prompt"] = "new: {{params.team}} / {{params.days}}"
	publish["parameters"] = []domain.ScheduleParameter{{Name: "days", Label: "天数", Type: "integer", Required: true, Default: "3"}, {Name: "team", Label: "业务", Type: "string", Required: true}}
	v2 := requestJSONAuthed[domain.SharedScheduleVersion](t, server, sourceOwner, http.MethodPost, "/api/schedule-jobs/publish-source/publish", publish, 201)
	versions := requestJSONAuthed[[]domain.SharedScheduleVersion](t, server, owner, http.MethodGet, "/api/shared-schedule-tasks/"+v1.ID+"/versions", nil, 200)
	if len(versions) != 2 || versions[0].Version != 2 || versions[1].Prompt != v1.Prompt {
		t.Fatalf("invalid history %+v", versions)
	}
	catalog := requestJSONAuthed[[]domain.SharedScheduleVersion](t, server, outsider, http.MethodGet, "/api/shared-schedule-tasks", nil, 200)
	if len(catalog) != 1 || catalog[0].Version != v2.Version {
		t.Fatalf("invalid catalog %+v", catalog)
	}
	stored, _ := st.ScheduleJob(subscribed.ID)
	if stored.SharedTaskVersion != 1 {
		t.Fatal("publication silently upgraded subscription")
	}
	var generated string
	var actorID int64
	h.generate = func(_ context.Context, prompt string, actor domain.User) (string, error) {
		generated = prompt
		actorID = actor.ID
		return "OK", nil
	}
	svc := schedule.New(st, tracker.NewService(), func(domain.ScheduleJob, domain.Issue, string) error {
		t.Fatal("shared AI task unexpectedly dispatched LOOP scan")
		return nil
	})
	svc.SetAssistantPrep(h.prepareScheduleJob)
	if result, err := svc.RunJob(stored.ID); err != nil || result.LastAssistantMessage != "OK" || result.LastStatus != "success" {
		t.Fatalf("subscription scheduler failed: %+v %v", result, err)
	}
	if actorID != owner.ID || !strings.Contains(generated, "old: 5 days") || strings.Contains(generated, "new:") {
		t.Fatalf("wrong version or identity: actor=%d prompt=%s", actorID, generated)
	}
	binding["id"] = subscribed.ID
	binding["sharedTaskVersion"] = 2
	requestJSONAuthed[map[string]any](t, server, owner, http.MethodPut, "/api/schedule-jobs", binding, 400)
	binding["parameterValues"] = map[string]string{"days": "8", "team": "pay"}
	binding["intervalSec"] = 900
	upgraded := requestJSONAuthed[domain.ScheduleJob](t, server, owner, http.MethodPut, "/api/schedule-jobs", binding, 200)
	if upgraded.IntervalSec != 900 || upgraded.SharedTaskVersion != 2 {
		t.Fatalf("upgrade didn't preserve local timing %+v", upgraded)
	}
	if _, err := svc.RunNow(upgraded.ID); err != nil {
		t.Fatal(err)
	}
	if actorID != owner.ID || !strings.Contains(generated, "new: pay / 8") {
		t.Fatalf("wrong upgraded execution %d %s", actorID, generated)
	}
	// A permitted editor runs with their own identity, never the request's
	// forged identity or the project's stored Owner identity.
	if err := st.PutUser(domain.User{LoginName: "subscription-editor", CodeBuddyAPIKey: "editor-key"}); err != nil {
		t.Fatal(err)
	}
	editor, _ := st.UserByLoginName("subscription-editor")
	project, _ := st.Project("subscriber")
	project.Members = append(project.Members, domain.ProjectMember{UserID: editor.ID, Role: "member"})
	if err := st.PutProject(project); err != nil {
		t.Fatal(err)
	}
	binding["runAsUserId"] = sourceOwner.ID
	edited := requestJSONAuthed[domain.ScheduleJob](t, server, editor, http.MethodPut, "/api/schedule-jobs", binding, 200)
	if edited.OwnerUserID != owner.ID || edited.RunAsUserID != editor.ID {
		t.Fatalf("saved identity mismatch: %+v", edited)
	}
	if _, err := svc.RunNow(edited.ID); err != nil {
		t.Fatal(err)
	}
	if actorID != editor.ID {
		t.Fatalf("expected saving editor %d, got %d", editor.ID, actorID)
	}
	// A subscription must never fall back to a publisher's or a previous owner's key.
	owner.CodeBuddyAPIKey = ""
	if _, err := st.UpdateUserCredentials(owner.ID, repo.UserCredentialUpdate{CodeBuddyAPIKeyClear: true}); err != nil {
		t.Fatal(err)
	}
	forged := upgraded
	forged.OwnerUserID = sourceOwner.ID
	if _, err := h.prepareScheduleJob(forged); err == nil {
		t.Fatal("subscription fell back to another execution identity")
	}
	// Clearing the binding or moving it cannot bypass target-project permissions.
	binding["sharedTaskId"] = ""
	binding["assistantPrompt"] = "standalone"
	requestJSONAuthed[map[string]any](t, server, outsider, http.MethodPut, "/api/schedule-jobs", binding, 403)
	requestJSONAuthed[map[string]any](t, server, owner, http.MethodPut, "/api/schedule-jobs", binding, 400)
	binding["sharedTaskId"] = v1.ID
	binding["projectId"] = "workbench"
	requestJSONAuthed[map[string]any](t, server, owner, http.MethodPut, "/api/schedule-jobs", binding, 403)
	requestJSONAuthed[map[string]bool](t, server, owner, http.MethodDelete, "/api/schedule-jobs/"+subscribed.ID, nil, 200)
	if _, ok := st.ScheduleJob(subscribed.ID); ok {
		t.Fatal("subscription wasn't deleted")
	}
	if _, err := st.SharedScheduleVersion(v1.ID, 1); err != nil {
		t.Fatal("deleting subscription deleted shared version")
	}
}

func TestSharedScheduleSubscriptionsKeepExactPrivateCopies(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SESSION_SECRET", "shared-copy-subscriptions")
	for _, tc := range []struct{ kind, typ string }{{"skills", "skill"}, {"agents", "agent"}, {"workflows", "sop"}} {
		t.Run(tc.kind, func(t *testing.T) {
			h, owner := workbenchFixture(t)
			s := h.repo
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(s.PutProject(domain.Project{ID: "copy-target", Name: "Target", OwnerID: owner.ID}))
			sourceID := "source-" + tc.typ
			var share func() error
			switch tc.kind {
			case "skills":
				v := domain.SkillDefinition{ID: sourceID, Name: "Skill", ProjectID: "workbench", Content: "# Skill"}
				must(s.PutSkill(v))
				share = func() error { v.Shared = true; return s.PutSkill(v) }
			case "agents":
				v := domain.AgentDefinition{ID: sourceID, Name: "Role", ProjectID: "workbench"}
				must(s.PutAgent(v))
				share = func() error { v.Shared = true; return s.PutAgent(v) }
			case "workflows":
				v := domain.WorkflowDefinition{ID: sourceID, Name: "LOOP", ProjectID: "workbench", AutoSelectSandbox: true, Nodes: []domain.WorkflowNode{{ID: "review", Type: "approval"}}}
				must(s.PutWorkflow(v))
				share = func() error { v, _ = s.Workflow(v.ID); v.Shared = true; return s.PutWorkflow(v) }
			}
			job := domain.ScheduleJob{ID: "source-job", Name: "Inspect", ProjectID: "workbench", SkipDispatch: true, AssistantPrompt: "Inspect", References: []domain.AssistantReference{{Type: tc.typ, ID: sourceID}}}
			must(s.PutScheduleJob(job))
			must(share())
			v, err := s.PublishSharedSchedule(job.ID, job.ProjectID, domain.SharedScheduleVersion{Name: "Inspect", Prompt: "Inspect"}, 0)
			must(err)
			before, _ := json.Marshal(v)
			server := New(s, engine.New(s, runtime.NewManager(t.TempDir())), tracker.NewService(), "", "")
			binding := map[string]any{"id": "target-job", "projectId": "copy-target", "skipDispatch": true, "sharedTaskId": v.ID, "sharedTaskVersion": v.Version, "enabled": true}
			requestJSONAuthed[map[string]any](t, server, owner, http.MethodPost, "/api/schedule-jobs", binding, 400)
			if _, exists := s.ScheduleJob("target-job"); exists {
				t.Fatal("failed binding created a partial subscription")
			}
			copyPrivateScheduleAsset(t, s, tc.kind, sourceID, "copy-target", "first-copy")
			// Disabled copies cannot make the one usable copy ambiguous.
			// Explicit history: current copying reuses first-copy across requests.
			var prior struct{ Payload []byte }
			must(s.DB.Table(tc.kind).Select("payload").Where("id = ?", "first-copy").Take(&prior).Error)
			var duplicate map[string]any
			must(json.Unmarshal(prior.Payload, &duplicate))
			duplicate["id"], duplicate["disabled"] = "second-copy", true
			rawDuplicate, err := json.Marshal(duplicate)
			must(err)
			must(s.DB.Table(tc.kind).Create(map[string]any{"id": "second-copy", "name": duplicate["name"], "payload": rawDuplicate}).Error)
			saved := requestJSONAuthed[domain.ScheduleJob](t, server, owner, http.MethodPost, "/api/schedule-jobs", binding, 200)
			want := []domain.AssistantReference{{Type: tc.typ, ID: "first-copy"}}
			assertRefs := func(refs []domain.AssistantReference) {
				t.Helper()
				if !sameScheduleReferenceIDs(refs, want) || refs[0].ProjectID != "copy-target" {
					t.Fatalf("source or foreign references: %+v", refs)
				}
			}
			assertRefs(saved.References)
			jobs := requestJSONAuthed[[]domain.ScheduleJob](t, server, owner, http.MethodGet, "/api/schedule-jobs", nil, 200)
			found := false
			for _, got := range jobs {
				if got.ID == saved.ID {
					found = true
					assertRefs(got.References)
				}
			}
			if !found {
				t.Fatal("saved subscription missing from list")
			}
			switch tc.kind {
			case "agents":
				_, err = s.SetAgentDisabled("second-copy", false)
			case "workflows":
				_, err = s.SetWorkflowDisabled("second-copy", false)
			default:
				err = s.SetAssetDisabled(tc.kind, "second-copy", "copy-target", "", 0, false)
			}
			must(err)
			binding["id"] = "ambiguous-job"
			requestJSONAuthed[map[string]any](t, server, owner, http.MethodPost, "/api/schedule-jobs", binding, 400)
			if _, exists := s.ScheduleJob("ambiguous-job"); exists {
				t.Fatal("ambiguous binding was persisted")
			}
			binding["id"] = saved.ID
			saved = requestJSONAuthed[domain.ScheduleJob](t, server, owner, http.MethodPut, "/api/schedule-jobs", binding, 200)
			assertRefs(saved.References)
			// Normal disabling is protected by the subscription reference. A
			// malformed historical row must still fail closed at run time.
			var row struct{ Payload []byte }
			must(s.DB.Table(tc.kind).Select("payload").Where("id = ?", "first-copy").Take(&row).Error)
			var fields map[string]json.RawMessage
			must(json.Unmarshal(row.Payload, &fields))
			fields["disabled"] = json.RawMessage("true")
			raw, err := json.Marshal(fields)
			must(err)
			must(s.DB.Table(tc.kind).Where("id = ?", "first-copy").Update("payload", raw).Error)
			requestJSONAuthed[map[string]any](t, server, owner, http.MethodPut, "/api/schedule-jobs", binding, 400)
			pinned, _ := s.ScheduleJob(saved.ID)
			if !sameScheduleReferenceIDs(pinned.References, want) {
				t.Fatal("disabled pin silently switched to another copy")
			}
			if _, err := h.prepareScheduleJob(pinned); err == nil {
				t.Fatal("disabled pin was executed")
			}
			after, err := s.SharedScheduleVersion(v.ID, v.Version)
			must(err)
			afterJSON, _ := json.Marshal(after)
			if string(before) != string(afterJSON) {
				t.Fatal("binding changed the shared version")
			}
		})
	}
}
