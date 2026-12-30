package domain

import "testing"

func TestWorkflowRepositoryConfiguration(t *testing.T) {
	w := WorkflowDefinition{RepositoryPolicy: "optional", Nodes: []WorkflowNode{{ID: "assemble", Type: "script", Script: "git version", WorkspaceExecution: &WorkspaceExecution{ScriptLanguage: "shell", Script: "printf workspace", ArtifactOutputs: []ArtifactContract{{Name: "result", Path: "output/report.txt"}}}}}}
	if err := ValidateWorkflowRepository(w); err != nil {
		t.Fatal(err)
	}
	alt := WorkspaceWorkflow(w)
	if alt.Nodes[0].Script != "printf workspace" || w.Nodes[0].Script != "git version" {
		t.Fatal("mutated catalog or ignored explicit payload")
	}
	w.Nodes[0].GitWrite = &WorkflowGitWrite{Target: "work"}
	if WorkspaceWorkflow(w).Nodes[0].GitWrite != nil || w.Nodes[0].GitWrite == nil {
		t.Fatal("workspace variant inherited a Git write or mutated its source")
	}
	w.RepositoryPolicy = ""
	if err := ValidateWorkflowRepository(w); err != nil {
		t.Fatal("default-policy child cannot declare an inherited workspace payload", err)
	}
	for _, policy := range []string{"required", "guess"} {
		bad := w
		bad.RepositoryPolicy = policy
		if ValidateWorkflowRepository(bad) == nil {
			t.Fatalf("accepted %q", policy)
		}
	}
	w.Nodes[0].WorkspaceExecution.ArtifactOutputs[0].Path = "../other/result"
	if ValidateWorkflowRepository(w) == nil {
		t.Fatal("unsafe alternate output accepted")
	}
}
