package engine

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestDefectIssueNode(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	project := domain.Project{ID: "defect-project", Key: "QA", Name: "QA"}
	source := domain.Issue{ID: "source", ProjectID: project.ID, Title: "Source", AssigneeUserID: 3, RepositoryIDs: []string{"repo"}}
	if err := store.PutProject(project); err != nil {
		t.Fatal(err)
	}
	if err := store.PutIssue(source); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{ID: "file-defect", Name: "File defect", ProjectID: project.ID, SandboxProfileID: privateNativeTestSandbox(t, store, project.ID),
		Nodes: []domain.WorkflowNode{
			{ID: "qa", Type: "script",
				Script: `printf '%s' '{"submitDefectIssue":true,"ticketId":"test-defect","defects":[{"priority":"P2"},{"priority":"P1"}]}' > routing.json
printf '%s' '# QA evidence' > defects.md`,
				ArtifactOutputs: []domain.ArtifactContract{{Name: "routing", Path: "routing.json"}, {Name: "defects", Path: "defects.md"}}},
			{ID: "file", Type: domain.WorkflowNodeDefectIssue, DefectIssue: &domain.DefectIssueConfig{
				Routing: domain.WorkflowArtifactRef{NodeID: "qa", Name: "routing"},
				Defects: domain.WorkflowArtifactRef{NodeID: "qa", Name: "defects"},
			}},
		},
		Edges: []domain.WorkflowEdge{{ID: "qa-to-file", Source: "qa", Target: "file"}},
	}
	if err := store.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	e := New(store, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces")))
	run, err := e.StartWithExecutionContext(wf.ID, "", domain.RepositoryContext{}, domain.TelemetryContext{
		ProjectID: project.ID, IssueID: source.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, store, run.ID, "succeeded")
	issue, ok := store.Issue("test-defect")
	if !ok || issue.Priority != "high" || issue.Status != "todo" || !issue.WithoutSOP() ||
		issue.AssigneeUserID != source.AssigneeUserID || len(issue.RepositoryIDs) != 1 ||
		!strings.Contains(issue.Description, "# QA evidence") || issue.DefectOrigin == nil ||
		issue.DefectOrigin.RunID != run.ID {
		t.Fatalf("created issue: %+v", issue)
	}
	origin := *issue.DefectOrigin
	issue.Title = "Manual edit"
	issue.DefectOrigin = nil
	if err := store.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	issue.Title = "Would overwrite"
	reused, err := store.CreateDefectIssue(context.Background(), issue, origin)
	if err != nil || reused.Title != "Manual edit" || reused.Number != issue.Number {
		t.Fatalf("retry: %+v, %v", reused, err)
	}
	issue.ProjectID = "other"
	if _, err := store.CreateDefectIssue(context.Background(), issue, origin); err == nil {
		t.Fatal("cross-project ticket collision was accepted")
	}
	state, _ := store.RunProgress(run.ID)
	state.Nodes["qa"].Attempt++
	if _, err := e.readDefectIssueArtifact(context.Background(), state, wf.Nodes[1].DefectIssue.Defects, 1<<20); err == nil {
		t.Fatal("stale artifact was accepted")
	}
	wf.Shared = true
	if err := ValidateWorkflowRouting(wf); err == nil {
		t.Fatal("shared workflow was permitted to file a defect")
	}
	wf.Shared, wf.Generic, wf.ProjectID = false, true, ""
	if err := ValidateWorkflowRouting(wf); err != nil {
		t.Fatalf("template contract cannot be edited: %v", err)
	}
	state.WorkflowSnapshot = wf
	if err := store.PutRun(state); err != nil {
		t.Fatal(err)
	}
	if err := e.executeDefectIssueNode(context.Background(), state.ID, wf.Nodes[1], 1, state.Generation); err == nil || !strings.Contains(err.Error(), "真实需求运行") {
		t.Fatalf("template directly executed a project write: %v", err)
	}
}
