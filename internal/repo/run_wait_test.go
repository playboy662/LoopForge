package repo

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm/logger"
)

type runWaitQueryRecorder struct {
	logger.Interface
	queries []string
}

// Reattaching a parked child uses its real lease generation and admission
// revision, while ordinary polling must not read snapshots or artifact bodies.
func TestReadChildRunBindingPreservesLeaseAndParentIdentity(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	want := domain.Run{
		ID: "binding-child", WorkflowID: "binding-flow", Status: "waiting", Revision: 7, Generation: 3,
		AdmissionState: AwaitingParentAdmission, PauseRequested: true, CancelRequested: true,
		ExecutionContext: domain.TelemetryContext{ProjectID: "project", ParentRunID: "parent", ParentNodeID: "nested", WorkspaceRunID: "parent"},
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "binding-flow", Nodes: []domain.WorkflowNode{{ID: "work", Type: "command"}}},
		Nodes:            map[string]*domain.NodeRun{"work": {NodeID: "work", Status: "pending", Attempt: 2}},
	}
	if err := s.PutRun(want); err != nil {
		t.Fatal(err)
	}
	want, _ = s.RunState(want.ID)
	rec := &runWaitQueryRecorder{Interface: s.DB.Logger}
	s.DB.Logger = rec
	got, err := s.ReadChildRunBinding(context.Background(), want.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != want.ID || got.WorkflowID != want.WorkflowID || got.Status != want.Status || got.Revision != want.Revision || got.Generation != want.Generation || got.AdmissionState != want.AdmissionState || got.PauseRequested != want.PauseRequested || got.CancelRequested != want.CancelRequested || !reflect.DeepEqual(got.ExecutionContext, want.ExecutionContext) {
		t.Fatalf("incomplete child binding: %+v", got)
	}
	if len(rec.queries) != 1 || strings.Contains(rec.queries[0], "snapshot") || len(got.Nodes) != 0 || len(got.Artifacts) != 0 || got.WorkflowSnapshot.ID != "" {
		t.Fatalf("binding loaded more than child metadata: queries=%v run=%+v", rec.queries, got)
	}
}

// Successful handoff retains producer attempts and review receipts in addition
// to the exact artifact body. Those checks cannot use a header-only child.
func TestReadChildRunHandoffPreservesProducerState(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	want := domain.Run{
		ID: "handoff-child", WorkflowID: "handoff-flow", Status: "succeeded",
		ExecutionContext: domain.TelemetryContext{ProjectID: "project", ParentRunID: "parent", ParentNodeID: "nested", WorkspaceRunID: "parent"},
		WorkflowSnapshot: domain.WorkflowDefinition{ID: "handoff-flow", Nodes: []domain.WorkflowNode{{ID: "producer", Type: "command"}}},
		Nodes:            map[string]*domain.NodeRun{"producer": {NodeID: "producer", Status: "succeeded", Attempt: 4, ReviewBatch: &domain.ReviewBatch{Kind: "receipt", Digest: "frozen", Accepted: true}}},
		Artifacts:        []domain.Artifact{{ID: "handoff-file", RunID: "handoff-child", NodeID: "producer", Attempt: 4, Name: "report", Path: "report.txt", MediaType: "text/plain", Content: "original body"}},
	}
	if err := s.PutRun(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadChildRunHandoff(context.Background(), want.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := got.Nodes["producer"]
	if got.WorkflowID != want.WorkflowID || got.WorkflowSnapshot.ID != want.WorkflowSnapshot.ID || !reflect.DeepEqual(got.ExecutionContext, want.ExecutionContext) || n == nil || n.Attempt != 4 || n.ReviewBatch == nil || !n.ReviewBatch.Accepted || n.ReviewBatch.Digest != "frozen" || len(got.Artifacts) != 1 || got.Artifacts[0].Content != "original body" || got.Artifacts[0].Attempt != 4 {
		t.Fatalf("incomplete child handoff: %+v", got)
	}
}

func (r *runWaitQueryRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	r.queries = append(r.queries, sql)
}

func TestReadChildRunWaitProjectsRowsInOneSelect(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	rec := &runWaitQueryRecorder{Interface: s.DB.Logger}
	s.DB.Logger = rec

	cases := []struct {
		name          string
		parentStatus  string
		parentCancel  bool
		hasChild      bool
		childStatus   string
		wantCancelled bool
		wantStatus    string
		wantFound     bool
	}{
		{name: "active", parentStatus: "running", hasChild: true, childStatus: "waiting", wantStatus: "waiting", wantFound: true},
		{name: "parent-status-cancelled", parentStatus: "cancelled", hasChild: true, childStatus: "running", wantCancelled: true, wantStatus: "running", wantFound: true},
		{name: "parent-cancel-requested", parentStatus: "waiting", parentCancel: true, hasChild: true, childStatus: "succeeded", wantCancelled: true, wantStatus: "succeeded", wantFound: true},
		{name: "child-missing", parentStatus: "running"},
		{name: "parent-missing", hasChild: true, childStatus: "running", wantStatus: "running", wantFound: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parentID := "wait-parent-" + tc.name
			childID := "wait-child-" + tc.name
			if tc.parentStatus != "" {
				if err := s.DB.Create(&runRow{ID: parentID, Status: tc.parentStatus, CancelRequested: tc.parentCancel}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if tc.hasChild {
				if err := s.DB.Create(&runRow{ID: childID, Status: tc.childStatus}).Error; err != nil {
					t.Fatal(err)
				}
			}
			before := len(rec.queries)
			cancelled, status, found, err := s.ReadChildRunWait(context.Background(), parentID, childID)
			if err != nil {
				t.Fatalf("ReadChildRunWait(%s, %s): %v", parentID, childID, err)
			}
			if cancelled != tc.wantCancelled || status != tc.wantStatus || found != tc.wantFound {
				t.Fatalf("ReadChildRunWait = (%t, %q, %t), want (%t, %q, %t)", cancelled, status, found, tc.wantCancelled, tc.wantStatus, tc.wantFound)
			}
			queries := rec.queries[before:]
			if len(queries) != 1 {
				t.Fatalf("queries = %d, want 1: %v", len(queries), queries)
			}
			sql := strings.NewReplacer("`", "", `"`, "", " ", "").Replace(queries[0])
			if !strings.HasPrefix(sql, "SELECTid,status,cancel_requestedFROMrunsWHEREidIN(") {
				t.Fatalf("unexpected polling query: %s", queries[0])
			}
		})
	}
}

func TestReadChildRunWaitDoesNotHideContextErrors(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	parentID, childID := "wait-ctx-parent", "wait-ctx-child"
	if err := s.DB.Create(&runRow{ID: parentID, Status: "running"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Create(&runRow{ID: childID, Status: "waiting"}).Error; err != nil {
		t.Fatal(err)
	}

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	expiredCtx, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want error
	}{
		{name: "canceled", ctx: cancelledCtx, want: context.Canceled},
		{name: "deadline-exceeded", ctx: expiredCtx, want: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cancelled, status, found, err := s.ReadChildRunWait(tc.ctx, parentID, childID)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if cancelled || status != "" || found {
				t.Fatalf("partial result on ctx error: (%t, %q, %t)", cancelled, status, found)
			}
		})
	}
}
