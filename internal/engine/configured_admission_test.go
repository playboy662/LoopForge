package engine

import (
	"reflect"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestConfiguredIssueAdmissionRejectsForeignAndMissing(t *testing.T) {
	f := newAutoAssignFixture(t)
	w, _ := f.s.Workflow(f.wf.ID)
	w.RequiresIssue = true
	f.putWorkflow(w)
	for _, issue := range []domain.Issue{{ID: "local", ProjectID: f.ec.ProjectID, Title: "本项目"}, {ID: "foreign", ProjectID: "other", Title: "另一项目"}} {
		if err := f.s.PutIssue(issue); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"", "missing", "foreign"} {
		ec := f.ec
		ec.IssueID = id
		if _, err := f.e.PreflightSOPRun(t.Context(), w.ID, nil, ec); err == nil {
			t.Fatalf("preflight accepted %q", id)
		}
		if _, err := f.e.StartWithRepositories(t.Context(), w.ID, "", nil, ec); err == nil {
			t.Fatalf("start accepted %q", id)
		}
	}
	if len(f.s.Runs()) != 0 {
		t.Fatal("rejected calls created a run")
	}
	ec := f.ec
	ec.IssueID = "local"
	if err := f.e.validateConfiguredAdmission(w, ec); err != nil {
		t.Fatal(err)
	}
	w.RequiresIssue = false
	if err := f.e.validateConfiguredAdmission(w, f.ec); err != nil {
		t.Fatal("ordinary workflow changed", err)
	}
}

func TestConfiguredRefreshRejectsBeforeLeaseWrite(t *testing.T) {
	e, st := newRecoveryEngine(t)
	e.ConfigureExecution("current", "", time.Minute, true)
	w := domain.WorkflowDefinition{ID: "lease-rejection", Name: "Lease rejection", RequiresIssue: true, Version: 2, Nodes: []domain.WorkflowNode{{ID: "gate", Type: "approval"}}}
	if err := st.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	r := domain.Run{ID: "waiting-configured-lease", WorkflowID: w.ID, WorkflowSnapshot: w, Status: "waiting", OwnerInstanceID: "previous", LeaseUntil: time.Now().Add(-time.Hour), Generation: 1, Nodes: map[string]*domain.NodeRun{"gate": {NodeID: "gate", Status: "waiting_approval"}}}
	if err := st.PutRun(r); err != nil {
		t.Fatal(err)
	}
	before, _ := st.RunState(r.ID)
	if err := e.RefreshRunSOP(r.ID); err == nil {
		t.Fatal("missing issue accepted")
	}
	after, _ := st.RunState(r.ID)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("rejected refresh changed lease or state")
	}
}
