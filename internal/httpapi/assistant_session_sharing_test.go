package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
	"github.com/gin-gonic/gin"
)

func TestOrdinarySessionExplicitSharingAndRevocation(t *testing.T) {
	h, owner, peer, outsider, loop := sharedWorkbenchFixture(t)
	if err := h.repo.PutUser(domain.User{LoginName: "sharing-admin"}); err != nil {
		t.Fatal(err)
	}
	admin, _ := h.repo.UserByLoginName("sharing-admin")
	if _, err := h.repo.GrantPlatformAdmin(admin.LoginName); err != nil {
		t.Fatal(err)
	}
	attachment, err := saveWorkbenchImage(owner.ID, "private.txt", "text/plain", []byte("owner-only-file"), "workbench")
	if err != nil {
		t.Fatal(err)
	}
	legacy := domain.AssistantSession{ID: "legacy-private-by-default", ProjectID: "workbench", Title: "私有", Messages: []domain.AssistantMessage{{Role: "user", Content: "private-search-needle", Attachments: []domain.AssistantAttachment{attachment}}}}
	if err = h.repo.PutAssistantSession(owner.ID, legacy); err != nil {
		t.Fatal(err)
	}
	call := func(user domain.User, handler gin.HandlerFunc, method, path, id, body string) *httptest.ResponseRecorder {
		t.Helper()
		c, out := workbenchContext(user, method, path, bytes.NewBufferString(body))
		c.Params = gin.Params{{Key: "id", Value: id}}
		handler(c)
		return out
	}
	for _, enabled := range []bool{false, true, false} {
		response := call(owner, h.sessionSharing, "PUT", "/", legacy.ID, fmt.Sprintf(`{"projectShared":%t}`, enabled))
		if response.Code != 200 {
			t.Fatal(response.Code, response.Body.String())
		}
		for _, user := range []domain.User{owner, peer, outsider, admin} {
			want := 403
			if user.ID == owner.ID || enabled && (user.ID == peer.ID || user.ID == admin.ID) {
				want = 200
			}
			for _, suffix := range []string{"", "?view=recent", "?view=title", "?view=activity"} {
				res := call(user, h.session, "GET", "/"+suffix, legacy.ID, "")
				viewWant := want
				if suffix == "?view=activity" && want == 200 {
					viewWant = 404 // The authorized conversation has no execution record.
				}
				if res.Code != viewWant {
					t.Fatalf("sharing=%v user=%s view=%s got=%d want=%d %s", enabled, user.LoginName, suffix, res.Code, viewWant, res.Body.String())
				}
			}
			res := call(user, h.downloadAttachment, "GET", "/?sessionId="+legacy.ID, attachment.ID, "")
			if res.Code != want {
				t.Fatalf("attachment sharing=%v user=%s got=%d want=%d", enabled, user.LoginName, res.Code, want)
			}
			res = call(user, h.listSessions, "GET", "/?messageQuery=private-search-needle", "", "")
			var rows []domain.AssistantSession
			if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &rows) != nil {
				t.Fatal(res.Code, res.Body.String())
			}
			found := false
			for _, row := range rows {
				if row.ID == legacy.ID {
					found = true
				}
			}
			if found != (want == 200) {
				t.Fatalf("search sharing=%v user=%s found=%v", enabled, user.LoginName, found)
			}
			if user.ID != owner.ID && call(user, h.sessionSharing, "PUT", "/", legacy.ID, `{"projectShared":true}`).Code != 403 {
				t.Fatal("non-owner changed sharing", user.LoginName)
			}
		}
	}
	if res := call(peer, h.session, "GET", "/", loop.ID, ""); res.Code != 200 {
		t.Fatal("official LOOP sharing changed", res.Code)
	}
	// Omitting or forging sharing in a transcript update never changes it.
	stored, _ := h.repo.AssistantSession(owner.ID, legacy.ID)
	stored.ProjectShared = true
	if err := h.repo.PutAssistantSession(owner.ID, stored); err != nil {
		t.Fatal(err)
	}
	stored, _ = h.repo.AssistantSession(owner.ID, legacy.ID)
	if stored.ProjectShared {
		t.Fatal("ordinary save restored sharing")
	}
	if err := h.repo.BeginAssistantGeneration(domain.AssistantGeneration{ID: "stale-member", SessionID: legacy.ID, UserID: owner.ID, ActorID: peer.ID, ProjectID: "workbench", Status: "running"}); err == nil {
		t.Fatal("stale member admitted after revocation")
	}
	if len(stored.Messages) != 1 {
		t.Fatal("revocation deleted history")
	}
}

func TestOrdinarySessionOwnerStillNeedsProjectMembership(t *testing.T) {
	h, owner, peer, _, _ := sharedWorkbenchFixture(t)
	project, _ := h.repo.Project("workbench")
	project.OwnerID = peer.ID
	project.Members = nil
	if err := h.repo.PutProject(project); err != nil {
		t.Fatal(err)
	}
	file, err := saveWorkbenchImage(owner.ID, "membership.txt", "text/plain", []byte("membership-only-file"), project.ID)
	if err != nil {
		t.Fatal(err)
	}
	session := domain.AssistantSession{ID: "removed-private-owner", ProjectID: project.ID, Messages: []domain.AssistantMessage{{Role: "user", Content: "membership-search", Attachments: []domain.AssistantAttachment{file}}}}
	if err := h.repo.PutAssistantSession(owner.ID, session); err != nil {
		t.Fatal(err)
	}
	for _, handler := range []gin.HandlerFunc{h.session, h.generation, h.forkSession} {
		c, out := workbenchContext(owner, "GET", "/", bytes.NewBuffer(nil))
		c.Params = gin.Params{{Key: "id", Value: session.ID}}
		handler(c)
		if out.Code != 403 {
			t.Fatal("removed owner retained session access", out.Code, out.Body.String())
		}
	}
	c, out := workbenchContext(owner, "GET", "/?sessionId="+session.ID, bytes.NewBuffer(nil))
	c.Params = gin.Params{{Key: "id", Value: file.ID}}
	h.downloadAttachment(c)
	if out.Code != 403 {
		t.Fatal("removed owner retained attachment access", out.Code)
	}
	h.generate = func(context.Context, string, domain.User) (string, error) {
		t.Fatal("removed owner reached model generation")
		return "", nil
	}
	body, _ := json.Marshal(assistantRequest{ProjectID: project.ID, SessionID: session.ID, Messages: session.Messages})
	c, out = workbenchContext(owner, "POST", "/api/assistant/chat", bytes.NewBuffer(body))
	h.chat(c)
	if out.Code != 403 {
		t.Fatal("removed owner sent a turn", out.Code, out.Body.String())
	}
}

func TestSessionSharingRevokesTemporaryWorkspaceHTTPAndTools(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	h, owner, peer, _, _ := sharedWorkbenchFixture(t)
	manager := runtime.NewManager(t.TempDir())
	en := engine.New(h.repo, manager)
	h.deps.engine = en
	api := New(h.repo, en, tracker.NewService(), "", "")
	// A participant may create the workspace, but closing sharing must still
	// leave the conversation owner in control and revoke that participant.
	run := domain.Run{ID: "private-temporary-files", Kind: domain.RunKindWorkspace, Status: "waiting", Nodes: map[string]*domain.NodeRun{}, ExecutionContext: domain.TelemetryContext{ProjectID: "workbench", ResponsibleUserID: peer.ID, ExecutionMode: "cloud"}}
	if err := h.repo.PutRun(run); err != nil {
		t.Fatal(err)
	}
	root := manager.RunWorkspace(run.ID)
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte("temporary-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	session := domain.AssistantSession{ID: "temporary-chat", ProjectID: "workbench", WorkspaceRunID: run.ID, OwnWorkspaceRunIDs: []string{run.ID}}
	if err := h.repo.PutAssistantSession(owner.ID, session); err != nil {
		t.Fatal(err)
	}
	gateway := &agentToolGateway{deps: h.deps}
	actor := &AgentToolSession{UserID: peer.ID, User: peer, ChatOwnerID: owner.ID, ChatSessionID: session.ID, ProjectID: "workbench"}
	for _, shared := range []bool{false, true, false} {
		if _, err := h.repo.SetAssistantSessionSharing(owner.ID, session.ID, "workbench", shared); err != nil {
			t.Fatal(err)
		}
		for _, user := range []domain.User{owner, peer} {
			c, out := workbenchContext(user, "GET", "/api/runs/"+run.ID+"/workspace/file?path=secret.txt", bytes.NewBuffer(nil))
			api.ServeHTTP(out, c.Request)
			want := 403
			if shared || user.ID == owner.ID {
				want = 200
			}
			if out.Code != want {
				t.Fatalf("shared=%v user=%d got=%d want=%d: %s", shared, user.ID, out.Code, want, out.Body.String())
			}
			if want == 200 && !strings.Contains(out.Body.String(), "temporary-secret") {
				t.Fatal("missing real file content", out.Body.String())
			}
		}
		if gateway.mayUseWorkspace(actor, run) != shared {
			t.Fatalf("stale tool scope survived shared=%v", shared)
		}
		if !shared {
			if _, err := gateway.bindConversationWorkspace(context.Background(), actor, workspaceOpenChoice{}); err != errAgentToolForbidden {
				t.Fatalf("revoked tool attempted to create or reopen a workspace: %v", err)
			}
		}
		c, out := workbenchContext(peer, "GET", "/api/runs/"+run.ID+"/conversation", bytes.NewBuffer(nil))
		api.ServeHTTP(out, c.Request)
		if out.Code != 403 {
			t.Fatal("temporary workspace promoted into a shared LOOP conversation", out.Code)
		}
	}
}

func TestSessionSharingRevokesOpenGenerationStreams(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprintf("live=%v", live), func(t *testing.T) {
			h, owner, peer, _, _ := sharedWorkbenchFixture(t)
			const id = "stream-shared-chat"
			if err := h.repo.PutAssistantSession(owner.ID, domain.AssistantSession{ID: id, ProjectID: "workbench", ProjectShared: true}); err != nil {
				t.Fatal(err)
			}
			g := domain.AssistantGeneration{ID: "shared-stream-generation", SessionID: id, UserID: owner.ID, ActorID: peer.ID, ProjectID: "workbench", Status: "running", StartedAt: time.Now().UTC()}
			if err := h.repo.BeginAssistantGeneration(g); err != nil {
				t.Fatal(err)
			}
			cancelled := false
			if live {
				active := &assistantLiveGeneration{changed: make(chan struct{}), read: func() domain.AssistantGeneration { return g }, cancel: func() { cancelled = true }}
				assistantLiveGenerations.Store(g.ID, active)
				defer assistantLiveGenerations.Delete(g.ID)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, _ := gin.CreateTestContext(w)
				c.Request = r.WithContext(context.WithValue(r.Context(), requestUserContextKey{}, domainUserToAuth(peer)))
				c.Params = gin.Params{{Key: "id", Value: id}}
				h.generation(c)
			}))
			defer server.Close()
			response, err := (&http.Client{Timeout: 3 * time.Second}).Get(server.URL + "?stream=1")
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			reader := bufio.NewReader(response.Body)
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					t.Fatal("missing initial stream", err)
				}
				if line == "\n" {
					break
				}
			}
			c, out := workbenchContext(owner, "PUT", "/", bytes.NewBufferString(`{"projectShared":false}`))
			c.Params = gin.Params{{Key: "id", Value: id}}
			h.sessionSharing(c)
			if out.Code != 200 {
				t.Fatal(out.Code, out.Body.String())
			}
			remaining, err := io.ReadAll(reader)
			if err != nil || len(remaining) != 0 {
				t.Fatalf("revoked stream still yielded data: %q %v", remaining, err)
			}
			if live && !cancelled {
				t.Fatal("member generation was not cancelled")
			}
			stored, _ := h.repo.AssistantGeneration(owner.ID, id)
			if !stored.CancelRequested {
				t.Fatal("persisted member cancellation missing")
			}
		})
	}
}

func TestSessionSharingRejectsPersonalAndRunSessions(t *testing.T) {
	h, owner, _, _, loop := sharedWorkbenchFixture(t)
	if err := h.repo.PutAssistantSession(owner.ID, domain.AssistantSession{ID: "personal-private"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"personal-private", loop.ID} {
		c, out := workbenchContext(owner, "PUT", "/", bytes.NewBufferString(`{"projectShared":true}`))
		c.Params = gin.Params{{Key: "id", Value: id}}
		h.sessionSharing(c)
		if out.Code != http.StatusConflict {
			t.Fatal(id, out.Code, out.Body.String())
		}
	}
}

func TestNewSessionCannotChooseSharingInTranscript(t *testing.T) {
	h, owner, peer, _, _ := sharedWorkbenchFixture(t)
	c, out := workbenchContext(owner, "PUT", "/", bytes.NewBufferString(`{"projectId":"workbench","projectShared":true,"title":"new private","messages":[]}`))
	c.Params = gin.Params{{Key: "id", Value: "new-private-session"}}
	h.session(c)
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body.String())
	}
	saved, ok := h.repo.AssistantSession(owner.ID, "new-private-session")
	if !ok || saved.ProjectShared {
		t.Fatalf("new conversation did not default to private: %+v", saved)
	}
	if _, _, err := h.conversationScope(c, saved.ID, "", "", peer.ID); err == nil {
		t.Fatal("peer read the newly created private conversation")
	}
	// Sharing cannot be moved to another project by an ordinary stale update.
	if _, err := h.repo.SetAssistantSessionSharing(owner.ID, saved.ID, "workbench", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.conversationScope(c, saved.ID, "", "another-project", peer.ID); err == nil {
		t.Fatal("shared conversation accepted a foreign project")
	}
}

func TestSessionSharingDoesNotChangeNativeHistory(t *testing.T) {
	h, owner, _, _, _ := sharedWorkbenchFixture(t)
	session := domain.AssistantSession{ID: "sharing-history-stable", ProjectID: "workbench", HistoryRevision: 4}
	if err := h.repo.PutAssistantSession(owner.ID, session); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, true, false, false, true} {
		saved, err := h.repo.SetAssistantSessionSharing(owner.ID, session.ID, session.ProjectID, enabled)
		if err != nil || saved.HistoryRevision != 4 {
			t.Fatal("visibility changed native history", saved.HistoryRevision, err)
		}
	}
}

func TestProjectSharingKeepsCanonicalNativeContinuation(t *testing.T) {
	h, owner, peer, _, _ := sharedWorkbenchFixture(t)
	callsFile, calls := nativeCLIRecorder(t)
	_ = callsFile
	session := domain.AssistantSession{ID: "canonical-project-continuation", ProjectID: "workbench", TitleEdited: true,
		Messages: []domain.AssistantMessage{{Role: "user", Content: "public initial"}, {Role: "assistant", Content: "public response"}}}
	if err := h.repo.PutAssistantSession(owner.ID, session); err != nil {
		t.Fatal(err)
	}
	for i, actor := range []domain.User{owner, owner, owner, peer, owner, owner, peer} {
		if i == 2 || i == 4 || i == 6 {
			if _, err := h.repo.SetAssistantSessionSharing(owner.ID, session.ID, session.ProjectID, i != 4); err != nil {
				t.Fatal(err)
			}
		}
		session, _ = h.repo.AssistantSession(owner.ID, session.ID)
		body, _ := json.Marshal(assistantRequest{ProjectID: session.ProjectID, SessionID: session.ID,
			Messages: append(session.Messages, assistantMessage{Role: "user", Content: fmt.Sprintf("public-%d", i)})})
		c, out := workbenchContext(actor, "POST", "/api/assistant/chat", bytes.NewBuffer(body))
		h.chat(c)
		if out.Code != 200 {
			t.Fatal(i, out.Code, out.Body.String())
		}
		all := calls()
		last := all[len(all)-1]
		if (last.flag("--resume") != "") != (i > 0) {
			t.Fatal("project visibility changed official continuation", i, last.args)
		}
	}
}

func TestOrdinaryForksStayPrivateThroughRecursiveSharing(t *testing.T) {
	h, owner, peer, outsider, _ := sharedWorkbenchFixture(t)
	h.api = New(h.repo, engine.New(h.repo, runtime.NewManager(t.TempDir())), tracker.NewService(), "", "")
	file, err := saveWorkbenchImage(owner.ID, "fork.txt", "text/plain", []byte("fork-file-body"), "workbench")
	if err != nil {
		t.Fatal(err)
	}
	source := domain.AssistantSession{ID: "ordinary-fork-source", ProjectID: "workbench", ProjectShared: true, Messages: []domain.AssistantMessage{
		{Role: "user", AuthorID: owner.ID, Content: "prefix-search-marker", Attachments: []domain.AssistantAttachment{file}},
		{Role: "assistant", Content: `{"message":"prefix answer","drafts":[]}`},
		{Role: "user", AuthorID: owner.ID, Content: "branch-here"},
		{Role: "assistant", Content: `{"message":"must not inherit this answer","drafts":[]}`},
	}}
	if err := h.repo.PutAssistantSession(owner.ID, source); err != nil {
		t.Fatal(err)
	}
	fork := func(actor domain.User, parent domain.AssistantSession, index int) domain.AssistantSession {
		t.Helper()
		parent, _ = h.repo.AssistantSession(parent.UserID, parent.ID)
		body, _ := json.Marshal(map[string]any{"messageIndex": index, "content": "fork-search-marker", "updatedAt": parent.UpdatedAt})
		c, out := workbenchContext(actor, "POST", "/", bytes.NewBuffer(body))
		c.Params = gin.Params{{Key: "id", Value: parent.ID}}
		h.forkSession(c)
		if out.Code != 201 {
			t.Fatal(out.Code, out.Body.String())
		}
		var child domain.AssistantSession
		if err := json.Unmarshal(out.Body.Bytes(), &child); err != nil {
			t.Fatal(err)
		}
		if child.UserID != actor.ID || child.Shared || child.ProjectShared || child.ParentSessionID != parent.ID {
			t.Fatal("fork inherited visibility or wrong owner", child.ID)
		}
		return child
	}
	visibility := func(session domain.AssistantSession, viewer domain.User, visible bool) {
		t.Helper()
		want := 403
		if visible {
			want = 200
		}
		c, out := workbenchContext(viewer, "GET", "/", bytes.NewBuffer(nil))
		c.Params = gin.Params{{Key: "id", Value: session.ID}}
		h.session(c)
		if out.Code != want {
			t.Fatal("fork read visibility", session.ID, viewer.ID, out.Code, want)
		}
		_, err := h.callAssistantPlatform(context.Background(), viewer, session.ProjectID, assistantMCPCall{Tool: "assistant_sessions_get", Path: map[string]any{"id": session.ID}})
		if (err == nil) != visible {
			t.Fatal("model history visibility differs", session.ID, viewer.ID, err)
		}
		c, out = workbenchContext(viewer, "GET", "/?messageQuery=fork-search-marker", bytes.NewBuffer(nil))
		h.listSessions(c)
		var rows []domain.AssistantSession
		if err := json.Unmarshal(out.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range rows {
			found = found || row.ID == session.ID
		}
		if found != visible {
			t.Fatal("fork search visibility differs", session.ID, viewer.ID)
		}
		for _, message := range session.Messages {
			for _, attachment := range message.Attachments {
				c, out = workbenchContext(viewer, "GET", "/?sessionId="+session.ID, bytes.NewBuffer(nil))
				c.Params = gin.Params{{Key: "id", Value: attachment.ID}}
				h.downloadAttachment(c)
				if out.Code != want || visible && !strings.Contains(out.Body.String(), "fork-file-body") {
					t.Fatal("fork attachment visibility differs", session.ID, viewer.ID, out.Code, want)
				}
			}
		}
	}
	source, _ = h.repo.AssistantSession(owner.ID, source.ID)
	branch := fork(peer, source, 2)
	if len(branch.Messages) != 3 || branch.Messages[0].Content != "prefix-search-marker" || branch.Messages[2].Content != "fork-search-marker" {
		t.Fatal("fork did not preserve the exact prefix")
	}
	visibility(branch, peer, true)
	visibility(branch, owner, false)
	visibility(branch, outsider, false)
	if _, err := h.repo.SetAssistantSessionSharing(owner.ID, source.ID, source.ProjectID, false); err != nil {
		t.Fatal(err)
	}
	visibility(branch, peer, true)
	// A normal save and reload cannot inherit the source sharing setting.
	if err := h.repo.PutAssistantSession(peer.ID, branch); err != nil {
		t.Fatal(err)
	}
	branch, _ = h.repo.AssistantSession(peer.ID, branch.ID)
	if branch.ProjectShared {
		t.Fatal("saved branch became shared")
	}
	if _, err := h.repo.SetAssistantSessionSharing(peer.ID, branch.ID, branch.ProjectID, true); err != nil {
		t.Fatal(err)
	}
	visibility(branch, owner, true)
	grandchild := fork(owner, branch, 2)
	visibility(grandchild, owner, true)
	visibility(grandchild, peer, false)
	if _, err := h.repo.SetAssistantSessionSharing(peer.ID, branch.ID, branch.ProjectID, false); err != nil {
		t.Fatal(err)
	}
	visibility(branch, owner, false)
	visibility(grandchild, owner, true)
	privateChild := fork(owner, grandchild, 2)
	visibility(privateChild, owner, true)
	visibility(privateChild, peer, false)
	still, _ := h.repo.AssistantSession(owner.ID, source.ID)
	if len(still.Messages) != 4 || still.ProjectShared {
		t.Fatal("fork modified its original conversation")
	}
}

func TestProjectSharingRunnerKeepsOfficialNativeHome(t *testing.T) {
	h, owner, peer, _, _ := sharedWorkbenchFixture(t)
	const runnerID = "shared-native-home"
	if err := h.repo.PutRunner(domain.Runner{ID: runnerID, OwnerUserID: owner.ID, Status: domain.RunnerStatusOnline, RunnerVersion: domain.RunnerVersionConversationCLI}); err != nil {
		t.Fatal(err)
	}
	if err := h.repo.SetRunnerSharedProjects(runnerID, owner.ID, []string{"workbench"}); err != nil {
		t.Fatal(err)
	}
	hub := quietRunnerHub()
	h.runnerControls = hub
	conn := testRunnerConn(runnerID)
	registerTestConn(hub, conn)
	expected := sha256.Sum256([]byte(fmt.Sprintf("%d/shared-native", owner.ID)))
	for _, actor := range []domain.User{owner, owner, peer, peer, owner} {
		session := &AgentToolSession{ChatOwnerID: owner.ID, ChatSessionID: "shared-native", UserID: actor.ID, ProjectID: "workbench", ExecutionRunnerID: runnerID}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		done := make(chan error, 1)
		go func() {
			_, err := h.conversationExecutor(session, t.TempDir())(ctx, "", runtime.CommandSpec{Argv: []string{"codebuddy"}, Provider: "codebuddy"}, runtime.RunCredentials{}, nil)
			done <- err
		}()
	loop:
		for {
			select {
			case message := <-conn.send:
				var req runtime.ConversationProcessRequest
				if err := json.Unmarshal(message.WorkspaceRequest.Conversation, &req); err != nil {
					t.Fatal(err)
				}
				if req.SessionKey != hex.EncodeToString(expected[:]) {
					t.Fatal("official Runner session key changed", req.SessionKey)
				}
				payload, _ := json.Marshal(runtime.ConversationProcessResult{ID: req.ID, Root: filepath.Join("runner", ".conversations", req.SessionKey), Done: req.Operation == "poll"})
				hub.resolveWorkspace(conn, message.RequestID, domain.RunnerWorkspaceResponse{Status: 200, Payload: payload})
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
				break loop
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		cancel()
	}
}
