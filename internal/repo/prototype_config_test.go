package repo

import (
	"testing"

	"agentflow/internal/domain"
)

func TestPrototypeConfigurationCopyPublish(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	w := domain.WorkflowDefinition{ID: "custom-storyboard", Name: "可配置流程", Shared: true, RepositoryPolicy: "optional", BrowserVerification: true, AutoSelectSandbox: true, Nodes: []domain.WorkflowNode{
		{ID: "start", Type: "start", Name: "开始"},
		{ID: "sketch", Type: "agent", Name: "任意页面草案", PrototypeArtifact: "preview", ArtifactOutputs: []domain.ArtifactContract{{Name: "preview", Path: "out/storyboard.htm", MediaType: "text/html", Required: true}}},
		{ID: "end", Type: "end", Name: "结束"},
	}, Edges: []domain.WorkflowEdge{{ID: "a", Source: "start", Target: "sketch", When: "success"}, {ID: "b", Source: "sketch", Target: "end", When: "success"}}}
	w.Nodes[1].WorkspaceExecution = &domain.WorkspaceExecution{NodePrompt: "只生成离线页面", ArtifactOutputs: w.Nodes[1].ArtifactOutputs}
	if err = s.PutWorkflow(w); err != nil {
		t.Fatal(err)
	}
	_, err = s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "copy-config", Items: []CatalogCopyItem{{Kind: "workflows", ID: w.ID, TargetID: "copied-storyboard"}}}, func(string, bool) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	copied, ok := s.Workflow("copied-storyboard")
	if !ok {
		t.Fatal("copy missing")
	}
	if copied.Nodes[1].PrototypeArtifact != "preview" {
		t.Fatal("copy lost prototype selection")
	}
	if copied.RepositoryPolicy != "optional" || copied.Nodes[1].WorkspaceExecution.NodePrompt != "只生成离线页面" {
		t.Fatal("copy lost repository configuration")
	}
	copied.Nodes[1].Name = "换名后仍有效"
	if err = s.PutWorkflow(copied); err != nil {
		t.Fatal(err)
	}
	published, err := s.PublishWorkflow(copied.ID)
	if err != nil || published.Nodes[1].PrototypeArtifact != "preview" || published.Nodes[1].ArtifactOutputs[0].Path != "out/storyboard.htm" {
		t.Fatal("publish lost configured binding", err)
	}
	if published.RepositoryPolicy != "optional" || published.Nodes[1].WorkspaceExecution.NodePrompt != "只生成离线页面" {
		t.Fatal("publish lost repository configuration")
	}
	published.BrowserVerification = false
	if err = s.PutWorkflow(published); err == nil {
		t.Fatal("invalid capability saved")
	}
}
