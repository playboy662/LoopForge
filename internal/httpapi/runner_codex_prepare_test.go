package httpapi

import (
	"context"
	"testing"

	"agentflow/internal/domain"
)

func TestCodexPreparationControlBindsOwnerAndCapability(t *testing.T) {
	for _, scenario := range []string{"owner-changed", "old-connection", "valid"} {
		t.Run(scenario, func(t *testing.T) {
			hub := quietRunnerHub()
			conn := testRunnerConn("selected")
			conn.ownerUserID = 7
			conn.supportsCodexPrepare = scenario != "old-connection"
			registerTestConn(hub, conn)
			probe := &domain.CodexSandboxProbe{OwnerID: 7, Digest: "0011223344556677"}
			if scenario == "owner-changed" {
				probe.OwnerID = 8
			}
			request := domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationCodexPrepare, CodexProbe: probe, Sandbox: &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{Driver: domain.SandboxDriverDocker}}}
			if scenario != "valid" {
				response, sent, err := hub.send(context.Background(), conn, request)
				if err != nil || sent || response.Status != 409 || len(conn.send) != 0 {
					t.Fatalf("unbound build sent: %+v %v %v", response, sent, err)
				}
				return
			}
			done := requestAsync(hub, "selected", request)
			forwarded := answerOnce(t, hub, conn, domain.RunnerWorkspaceResponse{Status: 200})
			if forwarded.CodexProbe.OwnerID != 0 || forwarded.Sandbox == nil || !forwarded.CancelWithCaller() {
				t.Fatal("bad preparation envelope")
			}
			if result := <-done; result.err != nil || result.response.Status != 200 {
				t.Fatal(result.err)
			}
		})
	}
}
