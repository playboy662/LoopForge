package repo

import (
	"encoding/json"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestRunOriginRoundTripIsNotPublicJSON(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	run := domain.Run{ID: "origin-roundtrip", Status: "succeeded", Nodes: map[string]*domain.NodeRun{}, ExecutionContext: domain.TelemetryContext{RunOrigin: &domain.RunOrigin{Kind: "conversation", ID: "private-origin-id"}}}
	if err = s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	for _, read := range []func(string) (domain.Run, bool){s.RunState, s.RunProgress, s.RunView, s.RunStreamView} {
		got, ok := read(run.ID)
		if !ok || got.ExecutionContext.RunOrigin == nil || *got.ExecutionContext.RunOrigin != *run.ExecutionContext.RunOrigin {
			t.Fatal("lost persisted origin")
		}
		for _, value := range []any{got, got.ExecutionContext, domain.TelemetryEvent{Context: got.ExecutionContext}} {
			raw, err := json.Marshal(value)
			if err != nil || strings.Contains(string(raw), "private-origin-id") || strings.Contains(string(raw), "runOrigin") {
				t.Fatalf("raw JSON exposed origin: %s %v", raw, err)
			}
		}
		if err := s.PutRun(got); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.RunSummaries()
	if err != nil || len(rows) != 1 || rows[0].ExecutionContext.RunOrigin == nil {
		t.Fatal("summary lost origin", err)
	}
	for _, origin := range []*domain.RunOrigin{nil, {Kind: "issue", ID: "replacement"}} {
		run.ExecutionContext.RunOrigin = origin
		if err := s.PutRun(run); err != nil {
			t.Fatal(err)
		}
		got, _ := s.RunState(run.ID)
		if got.ExecutionContext.RunOrigin == nil || got.ExecutionContext.RunOrigin.ID != "private-origin-id" {
			t.Fatal("later save changed the original entry point")
		}
	}
}
