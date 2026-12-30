package engine

import (
	"agentflow/internal/domain"
	"testing"
)

func TestRepositoryPolicyIgnoresSourceDigestAndPreservesBindingFailures(t *testing.T) {
	f := newAutoAssignFixture(t)
	w := f.wf
	w.RepositoryPolicy = "optional"
	w.BuiltinOrigin = &domain.BuiltinOrigin{Bundle: "older-release", Source: "renamed-template"}
	ec := f.ec
	if err := f.e.BindWorkflowRepositoryMode(w, nil, &ec); err != nil || ec.DeliveryMode != workspaceDeliveryMode {
		t.Fatal(ec, err)
	}
	// Empty preserves official admission semantics, regardless of provenance.
	w.RepositoryPolicy = ""
	ec = f.ec
	if err := f.e.BindWorkflowRepositoryMode(w, nil, &ec); err != nil || ec.DeliveryMode != "" {
		t.Fatal(ec, err)
	}
	w.RepositoryPolicy = "required"
	if err := f.e.BindWorkflowRepositoryMode(w, nil, &ec); err == nil {
		t.Fatal("missing required repository accepted")
	}
	w.RepositoryPolicy = "none"
	if err := f.e.BindWorkflowRepositoryMode(w, []domain.RepositoryContext{{RepositoryID: "bad", CloneURL: "invalid"}}, &ec); err == nil {
		t.Fatal("existing binding ignored")
	}
	p, _ := f.s.Project(f.ec.ProjectID)
	p.DefaultRepositoryID = "removed-repository"
	if err := f.s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	w.RepositoryPolicy = "optional"
	if err := f.e.BindWorkflowRepositoryMode(w, nil, &ec); err == nil {
		t.Fatal("invalid project binding downgraded")
	}
	p.DefaultRepositoryID = ""
	_ = f.s.PutProject(p)
	parent := domain.Run{ID: "parent-policy", ExecutionContext: f.ec}
	parent.ExecutionContext.DeliveryMode = gitDeliveryMode
	if err := f.s.PutRun(parent); err != nil {
		t.Fatal(err)
	}
	ec = f.ec
	ec.ParentRunID = parent.ID
	if err := f.e.BindWorkflowRepositoryMode(w, nil, &ec); err == nil {
		t.Fatal("parent mode mismatch accepted")
	}
}

func TestConfiguredRepositoryModeWithCustomNodes(t *testing.T) {
	w := domain.WorkflowDefinition{RepositoryPolicy: "optional", Nodes: []domain.WorkflowNode{{ID: "build-anything", Name: "new name", Type: "script", Script: "base", WorkspaceExecution: &domain.WorkspaceExecution{ScriptLanguage: "python", Script: "print(42)"}}}}
	got, err := adaptWorkspaceDelivery(w, domain.TelemetryContext{DeliveryMode: workspaceDeliveryMode})
	if err != nil || got.Nodes[0].Script != "print(42)" {
		t.Fatal(got, err)
	}
	got, err = adaptWorkspaceDelivery(w, domain.TelemetryContext{DeliveryMode: gitDeliveryMode})
	if err != nil || got.Nodes[0].Script != "base" {
		t.Fatal(got, err)
	}
}
