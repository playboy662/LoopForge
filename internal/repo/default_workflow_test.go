package repo

import (
	"agentflow/internal/domain"
	"testing"
)

func TestAvailableIssueDefaultsNeverInventOrCrossProjects(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.PutProject(domain.Project{ID: "defaults", Key: "DEFAULTS", Name: "defaults"}); err != nil {
		t.Fatal(err)
	}
	// A retained default can outlive its deleted workflow; public writes may not create it.
	historical, _ := s.Project("defaults")
	historical.WorkflowID = "deleted-default"
	if err := s.DB.Table("projects").Where("id = ?", historical.ID).Update("payload", mustJSON(historical)).Error; err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"requirement", "issue"} {
		if got := s.DefaultIssueWorkflow("defaults", "local", kind); got != "" {
			t.Fatalf("missing %s default became %q", kind, got)
		}
	}
	for _, state := range []string{"foreign", "disabled", "archived", "draft", "ready"} {
		w := domain.WorkflowDefinition{ID: "configured-" + state, ProjectID: "defaults", Name: "configured", AutoSelectSandbox: true, Status: "published", Nodes: []domain.WorkflowNode{{ID: "review", Type: "approval"}}}
		switch state {
		case "foreign":
			w.ProjectID = "other"
		case "disabled":
			w.Disabled = true
		case "archived":
			w.Status = "archived"
		case "draft":
			w.Status = "draft"
		}
		if err := s.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
		p, _ := s.Project("defaults")
		p.WorkflowID = w.ID
		// Model a retained project reference after an administrator removed or
		// disabled its definition; public writes correctly reject new bad bindings.
		if err := s.DB.Table("projects").Where("id = ?", p.ID).Update("payload", mustJSON(p)).Error; err != nil {
			t.Fatal(err)
		}
		want := ""
		if state == "ready" {
			want = w.ID
		}
		if got := s.DefaultIssueWorkflow(p.ID, "local", "requirement"); got != want {
			t.Fatalf("%s: got %q want %q", state, got, want)
		}
		if got := s.DefaultIssueWorkflow(p.ID, "local", "issue"); got != "" {
			t.Fatalf("defect inherited requirement: %q", got)
		}
	}
	for _, id := range []string{requirementWorkflowID, issueFixWorkflowID} {
		if err := s.PutWorkflow(domain.WorkflowDefinition{ID: id, Name: id, ProjectID: "defaults", AutoSelectSandbox: true, Status: "published", Nodes: []domain.WorkflowNode{{ID: "review", Type: "approval"}}}); err != nil {
			t.Fatal(err)
		}
	}
	p, _ := s.Project("defaults")
	p.WorkflowID = "deleted-default"
	if err := s.DB.Table("projects").Where("id = ?", p.ID).Update("payload", mustJSON(p)).Error; err != nil {
		t.Fatal(err)
	}
	if got := s.DefaultIssueWorkflow(p.ID, "local", "requirement"); got != requirementWorkflowID {
		t.Fatal(got)
	}
	if got := s.DefaultIssueWorkflow(p.ID, "local", "issue"); got != "" {
		t.Fatal(got)
	}
	if err := s.PutIssue(domain.Issue{ID: "explicit-defect", ProjectID: p.ID, Kind: "issue", Title: "explicit repair", WorkflowID: issueFixWorkflowID}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Issue("explicit-defect"); got.WorkflowID != issueFixWorkflowID {
		t.Fatal("explicit legacy defect selection overwritten")
	}
	if err := s.PutIssue(domain.Issue{ID: "explicit-default", ProjectID: p.ID, Title: "kept", WorkflowID: "configured-ready"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Issue("explicit-default"); got.WorkflowID != "configured-ready" {
		t.Fatal("explicit selection overwritten")
	}
}
