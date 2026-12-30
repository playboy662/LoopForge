package domain

import (
	"encoding/json"
	"testing"
)

func TestPrototypeConfiguration(t *testing.T) {
	node := WorkflowNode{ID: "draft-map", Name: "页面提案", Type: "agent", PrototypeArtifact: "mockup", ArtifactOutputs: []ArtifactContract{{Name: "mockup", Path: "outputs/map.htm", MediaType: "text/html"}}}
	wf := WorkflowDefinition{BrowserVerification: true, Nodes: []WorkflowNode{node}}
	if err := ValidateWorkflowPrototype(wf); err != nil {
		t.Fatal(err)
	}
	out, err := PrototypeOutput(node)
	if err != nil || out.Path != "outputs/map.htm" {
		t.Fatal(out, err)
	}
	raw, _ := json.Marshal(wf)
	var frozen WorkflowDefinition
	if err := json.Unmarshal(raw, &frozen); err != nil || frozen.Nodes[0].PrototypeArtifact != "mockup" {
		t.Fatal("lost configuration", err)
	}
	for _, path := range []string{"../map.html", "/map.html", "outputs/a.json", "outputs/*.html", "outputs/a.html\n"} {
		n := node
		n.ArtifactOutputs = []ArtifactContract{{Name: "mockup", Path: path, MediaType: "text/html"}}
		if _, err := PrototypeOutput(n); err == nil {
			t.Fatal("unsafe output", path)
		}
	}
	for _, mutate := range []func(*WorkflowNode){
		func(n *WorkflowNode) { n.Type = "script" },
		func(n *WorkflowNode) { n.PrototypeArtifact = "unknown" },
		func(n *WorkflowNode) { n.ArtifactOutputs = append(n.ArtifactOutputs, n.ArtifactOutputs[0]) },
		func(n *WorkflowNode) {
			n.ArtifactOutputs = []ArtifactContract{{Name: "mockup", Path: "a.html", MediaType: "text/plain"}}
		},
	} {
		n := node
		mutate(&n)
		if _, err := PrototypeOutput(n); err == nil {
			t.Fatal("invalid reference accepted", n)
		}
	}
	wf.BrowserVerification = false
	if err := ValidateWorkflowPrototype(wf); err == nil {
		t.Fatal("browser switch ignored")
	}
	wf.Nodes[0].PrototypeArtifact = ""
	if err := ValidateWorkflowPrototype(wf); err != nil {
		t.Fatal("ordinary workflow changed", err)
	}
}
