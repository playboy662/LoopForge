package httpapi

import (
	"encoding/json"
	"testing"

	"agentflow/internal/domain"
)

func TestExistingSharedWorkspaceResumesWithoutAdmittingNewSharedUse(t *testing.T) {
	h, owner, session := chatSandboxFixture(t)
	if _, err := h.repo.ResolveConversationSandbox(session.ProjectID, "shared"); err == nil {
		t.Fatal("shared original admitted for a new workspace")
	}
	profile, _ := h.repo.Sandbox("shared")
	frozen := domain.RunnerSandbox(profile)
	run := domain.Run{ID: "legacy-shared-workspace", Kind: domain.RunKindWorkspace, Status: "waiting",
		ExecutionContext: domain.TelemetryContext{ProjectID: session.ProjectID, ResponsibleUserID: owner.ID, ExecutionMode: "cloud"},
		WorkflowSnapshot: domain.WorkflowDefinition{SandboxProfileID: profile.ID, SandboxSnapshot: frozen}, Nodes: map[string]*domain.NodeRun{},
	}
	if err := h.repo.PutRun(run); err != nil {
		t.Fatal(err)
	}
	conversation, _ := h.repo.AssistantSession(owner.ID, session.ChatSessionID)
	conversation.WorkspaceRunID = run.ID
	if err := h.repo.PutAssistantSession(owner.ID, conversation); err != nil {
		t.Fatal(err)
	}
	session.workspaceRunID = run.ID
	persisted, ok := h.repo.RunState(run.ID)
	if !ok || persisted.WorkflowSnapshot.SandboxSnapshot == nil || persisted.WorkflowSnapshot.SandboxProfileID != profile.ID {
		t.Fatal("legacy fixture lost its frozen sandbox")
	}
	before, _ := json.Marshal(persisted.WorkflowSnapshot)
	gateway := agentToolGateway{deps: h.deps}
	for _, choice := range []workspaceOpenChoice{{}, {WorkspaceRunID: run.ID}} {
		bound, err := gateway.bindConversationWorkspace(t.Context(), session, choice)
		if err != nil || !bound.Reused || bound.Created || bound.Run.ID != run.ID {
			t.Fatalf("legacy resume: %+v %v", bound, err)
		}
		after, _ := json.Marshal(bound.Run.WorkflowSnapshot)
		if string(before) != string(after) {
			t.Fatal("resume changed frozen environment")
		}
	}
	if _, err := gateway.bindConversationWorkspace(t.Context(), session, workspaceOpenChoice{WorkspaceRunID: run.ID, SandboxID: "business"}); err == nil {
		t.Fatal("frozen environment replaced")
	}
	stored, _ := h.repo.RunState(run.ID)
	if stored.Status != "waiting" {
		t.Fatal("resume changed run state")
	}
}
