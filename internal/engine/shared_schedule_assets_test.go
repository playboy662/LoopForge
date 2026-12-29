package engine

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"encoding/json"
	"testing"
	"time"
)

func sharedScheduleEngineStore(t *testing.T) *repo.Store {
	t.Helper()
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	for _, id := range []string{"source", "target", "other"} {
		if err := s.PutProject(domain.Project{ID: id, Name: id, OwnerID: 42}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutSandbox(domain.SandboxProfile{ID: "source-box", Name: "Source", ProjectID: "source", Shared: true, Driver: domain.SandboxDriverNative}); err != nil {
		t.Fatal(err)
	}
	return s
}

// Historical publication jobs may describe shared originals. Every new run
// still binds a real private copy and a saved subscription.
func publishEngineSchedule(t *testing.T, s *repo.Store, typ, id string) domain.SharedScheduleVersion {
	t.Helper()
	job := domain.ScheduleJob{ID: "publication", Name: "Inspect", ProjectID: "source", SkipDispatch: true, AssistantPrompt: "Inspect", References: []domain.AssistantReference{{Type: typ, ID: id}}}
	raw, _ := json.Marshal(job)
	if err := s.DB.Table("schedule_jobs").Create(map[string]any{"id": job.ID, "name": job.Name, "payload": raw}).Error; err != nil {
		t.Fatal(err)
	}
	v, err := s.PublishSharedSchedule(job.ID, job.ProjectID, domain.SharedScheduleVersion{Name: job.Name, Prompt: job.AssistantPrompt}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func copyEngineSchedule(t *testing.T, s *repo.Store, v domain.SharedScheduleVersion) (domain.ScheduleJob, map[string]string) {
	t.Helper()
	ref := v.References[0]
	kind := map[string]string{"sop": "workflows", "agent": "agents"}[ref.Type]
	_, err := s.CopyCatalog(repo.CatalogCopyRequest{ProjectID: "target", RequestID: "engine-schedule-copy", Items: []repo.CatalogCopyItem{{Kind: kind, ID: ref.ID, TargetID: "private-root"}}}, func(string, bool) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	collect := func(kind, id string, origin *domain.CatalogCopyOrigin, project string) {
		if origin == nil || origin.RequestID != "engine-schedule-copy" || project != "target" {
			return
		}
		ids[origin.SourceID] = id
		switch kind {
		case "agents":
			_, err = s.SetAgentDisabled(id, false)
		case "workflows":
			_, err = s.SetWorkflowDisabled(id, false)
		default:
			err = s.SetAssetDisabled(kind, id, "target", "", 0, false)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, x := range s.Sandboxes() {
		collect("sandboxes", x.ID, x.CopyOrigin, x.ProjectID)
	}
	for _, x := range s.Rules() {
		collect("rules", x.ID, x.CopyOrigin, x.ProjectID)
	}
	for _, x := range s.Skills() {
		collect("skills", x.ID, x.CopyOrigin, x.ProjectID)
	}
	for _, x := range s.Agents() {
		collect("agents", x.ID, x.CopyOrigin, x.ProjectID)
	}
	for _, x := range s.Workflows() {
		collect("workflows", x.ID, x.CopyOrigin, x.ProjectID)
	}
	refs, err := s.ResolveSharedScheduleCopies(v, "target", nil)
	if err != nil {
		t.Fatal(err)
	}
	job := domain.ScheduleJob{ID: "subscription", Name: "Inspect", ProjectID: "target", SkipDispatch: true, SharedTaskID: v.ID, SharedTaskVersion: v.Version, References: refs}
	if err := s.PutScheduleJob(job); err != nil {
		t.Fatal(err)
	}
	return job, ids
}

func TestSharedScheduleUsesNormalProjectAssetResolution(t *testing.T) {
	s := sharedScheduleEngineStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutRule(domain.RuleDefinition{ID: "source-rule", Name: "Rule", ProjectID: "source", Shared: true, Content: "shared source rule"}))
	must(s.PutSkill(domain.SkillDefinition{ID: "source-skill", Name: "Skill", ProjectID: "source", Shared: true, Content: "# shared source skill"}))
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "target-tool", Name: "Target tool", Scope: "project", ProjectID: "target", Transport: "http", URL: "https://example.com/mcp"}))
	role := domain.AgentDefinition{ID: "source-role", Name: "Role", ProjectID: "source", Shared: true, Rules: []string{"source-rule"}, Skills: []string{"source-skill"}}
	must(s.PutAgent(role))
	v := publishEngineSchedule(t, s, "agent", role.ID)
	_, ids := copyEngineSchedule(t, s, v)
	copied, _ := s.Agent(ids[role.ID])
	copied.MCPServers = []string{"target-tool"}
	must(s.PutAgent(copied))
	e := New(s, runtime.NewManager(t.TempDir()))
	if err := s.ValidateProjectPrivateAsset("agents", role.ID, "target"); err == nil {
		t.Fatal("shared original admitted as a new target execution")
	}
	bundle := e.RoleAssets(copied, "target", 42)
	if len(bundle.Rules) != 1 || bundle.Rules[0].ID != ids["source-rule"] || len(bundle.Skills) != 1 || bundle.Skills[0].ID != ids["source-skill"] || len(bundle.MCPServers) != 1 || bundle.MCPServers[0].ID != "target-tool" {
		t.Fatalf("wrong private bundle: %+v", bundle)
	}
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "target-sop", Name: "LOOP", ProjectID: "target", AutoSelectSandbox: true}))
	must(s.PutRule(domain.RuleDefinition{ID: "target-policy", Name: "Policy", ProjectID: "target", Content: "target policy", Global: true, WorkflowIDs: []string{"target-sop"}}))
	e.appendWorkflowGlobalRules(&bundle, "target", "target-sop")
	if len(bundle.Rules) != 2 || bundle.Rules[1].ID != "target-policy" {
		t.Fatalf("missing private policy: %+v", bundle.Rules)
	}
}

func TestSharedScheduleRunsSOPWithNewlySharedRoleInAnotherProject(t *testing.T) {
	s := sharedScheduleEngineStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutRule(domain.RuleDefinition{ID: "review-rule", Name: "Rule", ProjectID: "source", Shared: true, Content: "Check result"}))
	must(s.PutSkill(domain.SkillDefinition{ID: "review-skill", Name: "Skill", ProjectID: "source", Shared: true, Content: "# Review"}))
	role := domain.AgentDefinition{ID: "reviewer", Name: "Reviewer", ProjectID: "source", Shared: true, ExecutorID: "mock", Rules: []string{"review-rule"}, Skills: []string{"review-skill"}}
	must(s.PutAgent(role))
	wf := domain.WorkflowDefinition{ID: "review-sop", Name: "Review", ProjectID: "source", Shared: true, SandboxProfileID: "source-box", Nodes: []domain.WorkflowNode{{ID: "review", Name: "Review", Type: "agent", AgentID: role.ID}}}
	must(s.PutWorkflow(wf))
	v := publishEngineSchedule(t, s, "sop", wf.ID)
	job, ids := copyEngineSchedule(t, s, v)
	if len(v.Assets) != 1 || !v.HasAsset("sop", wf.ID) {
		t.Fatal("nested dependencies changed immutable direct references")
	}
	e := New(s, runtime.NewManager(t.TempDir()))
	exec := domain.TelemetryContext{ProjectID: "target", ResponsibleUserID: 42, ScheduleJobID: job.ID, SharedScheduleID: v.ID, SharedScheduleVersion: v.Version}
	if _, err := e.StartWithRepositoriesContext(wf.ID, "inspect", nil, exec); err == nil || len(s.Runs()) != 0 {
		t.Fatal("shared original started a run")
	}
	run, err := e.StartWithRepositoriesContext(ids[wf.ID], "inspect", nil, exec)
	must(err)
	waitFor(t, s, run.ID, "succeeded")
	copied, _ := s.Agent(ids[role.ID])
	assets := e.RoleAssets(copied, "target", 42)
	if len(assets.Rules) != 1 || assets.Rules[0].ID != ids["review-rule"] || len(assets.Skills) != 1 || assets.Skills[0].ID != ids["review-skill"] {
		t.Fatalf("copy dependencies missing: %+v", assets)
	}
}

func TestSharedScheduleNestedSOPUsesImmediateParentBinding(t *testing.T) {
	s := sharedScheduleEngineStore(t)
	for _, wf := range []domain.WorkflowDefinition{
		{ID: "leaf", Name: "Leaf", ProjectID: "source", Shared: true, SandboxProfileID: "source-box", Nodes: []domain.WorkflowNode{{ID: "approve", Type: "approval"}}},
		{ID: "child", Name: "Child", ProjectID: "source", Shared: true, SandboxProfileID: "source-box", Nodes: []domain.WorkflowNode{{ID: "leaf-node", Type: "sop", SOPWorkflowID: "leaf"}}},
		{ID: "root", Name: "Root", ProjectID: "source", Shared: true, SandboxProfileID: "source-box", Nodes: []domain.WorkflowNode{{ID: "child-node", Type: "sop", SOPWorkflowID: "child"}}},
	} {
		if err := s.PutWorkflow(wf); err != nil {
			t.Fatal(err)
		}
	}
	v := publishEngineSchedule(t, s, "sop", "root")
	job, ids := copyEngineSchedule(t, s, v)
	e := New(s, runtime.NewManager(t.TempDir()))
	e.ConfigureExecution("test", "test", time.Second, false)
	exec := domain.TelemetryContext{ProjectID: "target", ResponsibleUserID: 42, ScheduleJobID: job.ID, SharedScheduleID: v.ID, SharedScheduleVersion: v.Version}
	root, err := e.StartWithRepositoriesContext(ids["root"], "inspect", nil, exec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.StartWithRepositoriesContext(ids["child"], "inspect", nil, exec); err == nil {
		t.Fatal("unbound child admitted")
	}
	exec.ParentRunID, exec.ParentNodeID = root.ID, "child-node"
	for name, forged := range map[string]domain.TelemetryContext{
		"wrong node":    func() domain.TelemetryContext { x := exec; x.ParentNodeID = "missing"; return x }(),
		"wrong project": func() domain.TelemetryContext { x := exec; x.ProjectID = "other"; return x }(),
		"wrong actor":   func() domain.TelemetryContext { x := exec; x.ResponsibleUserID = 43; return x }(),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := e.StartWithRepositoriesContext(ids["child"], "inspect", nil, forged); err == nil {
				t.Fatal("forged parent binding admitted")
			}
		})
	}
	child, err := e.StartWithRepositoriesContext(ids["child"], "inspect", nil, exec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.StartWithRepositoriesContext(ids["leaf"], "inspect", nil, exec); err == nil {
		t.Fatal("root admitted unbound grandchild")
	}
	exec.ParentRunID, exec.ParentNodeID = child.ID, "leaf-node"
	leaf, err := e.StartWithRepositoriesContext(ids["leaf"], "inspect", nil, exec)
	if err != nil {
		t.Fatal(err)
	}
	if leaf.ExecutionContext.ProjectID != "target" || leaf.ExecutionContext.ResponsibleUserID != 42 || len(v.Assets) != 1 || len(s.Runs()) != 3 {
		t.Fatal("nested execution changed scope")
	}
}

func TestSharedScheduleRejectsPrivateNestedDependencies(t *testing.T) {
	for _, kind := range []string{"workflow", "sandbox", "role"} {
		t.Run(kind, func(t *testing.T) {
			s := sharedScheduleEngineStore(t)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(s.PutAgent(domain.AgentDefinition{ID: "source-role", Name: "Role", ProjectID: "source", Shared: true, ExecutorID: "mock"}))
			must(s.PutWorkflow(domain.WorkflowDefinition{ID: "child", Name: "Child", ProjectID: "source", Shared: true, SandboxProfileID: "source-box", Nodes: []domain.WorkflowNode{{ID: "work", Type: "agent", AgentID: "source-role"}}}))
			must(s.PutWorkflow(domain.WorkflowDefinition{ID: "root", Name: "Root", ProjectID: "source", Shared: true, SandboxProfileID: "source-box", Nodes: []domain.WorkflowNode{{ID: "child-node", Type: "sop", SOPWorkflowID: "child"}}}))
			v := publishEngineSchedule(t, s, "sop", "root")
			job, ids := copyEngineSchedule(t, s, v)
			// This raw test fixture exercises admission of malformed historical data,
			// instead of stopping at the already-tested ordinary save guard.
			child, _ := s.Workflow(ids["child"])
			switch kind {
			case "workflow":
				child.ProjectID = "other"
			case "sandbox":
				child.SandboxProfileID = "source-box"
			case "role":
				child.Nodes[0].AgentID = "source-role"
			}
			raw, _ := json.Marshal(child)
			must(s.DB.Table("workflows").Where("id = ?", child.ID).Update("payload", raw).Error)
			e := New(s, runtime.NewManager(t.TempDir()))
			e.ConfigureExecution("test", "test", time.Second, false)
			exec := domain.TelemetryContext{ProjectID: "target", ResponsibleUserID: 42, ScheduleJobID: job.ID, SharedScheduleID: v.ID, SharedScheduleVersion: v.Version}
			if _, err := e.StartWithRepositoriesContext(ids["root"], "inspect", nil, exec); err == nil {
				t.Fatalf("foreign %s admitted", kind)
			}
			if len(s.Runs()) != 0 {
				t.Fatal("rejected graph created a run or leaked its snapshot")
			}
		})
	}
}

// A valid parent may already be admitted when a catalog definition changes.
// Starting its child still checks the exact saved subscription and the child's
// current private closure; the parent record and its snapshot stay untouched.
func TestSharedScheduleRejectsChildDependencyDriftAfterParentStarts(t *testing.T) {
	for _, kind := range []string{"workflow", "sandbox", "role"} {
		t.Run(kind, func(t *testing.T) {
			s := sharedScheduleEngineStore(t)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(s.PutAgent(domain.AgentDefinition{ID: "source-role", Name: "Role", ProjectID: "source", Shared: true, ExecutorID: "mock"}))
			must(s.PutWorkflow(domain.WorkflowDefinition{ID: "child", Name: "Child", ProjectID: "source", Shared: true, SandboxProfileID: "source-box", Nodes: []domain.WorkflowNode{{ID: "work", Type: "agent", AgentID: "source-role"}}}))
			must(s.PutWorkflow(domain.WorkflowDefinition{ID: "root", Name: "Root", ProjectID: "source", Shared: true, SandboxProfileID: "source-box", Nodes: []domain.WorkflowNode{{ID: "child-node", Type: "sop", SOPWorkflowID: "child"}}}))
			v := publishEngineSchedule(t, s, "sop", "root")
			job, ids := copyEngineSchedule(t, s, v)
			e := New(s, runtime.NewManager(t.TempDir()))
			e.ConfigureExecution("test", "test", time.Second, false)
			exec := domain.TelemetryContext{ProjectID: "target", ResponsibleUserID: 42, ScheduleJobID: job.ID, SharedScheduleID: v.ID, SharedScheduleVersion: v.Version}
			parent, err := e.StartWithRepositoriesContext(ids["root"], "inspect", nil, exec)
			must(err)
			snapshot, _ := json.Marshal(parent.WorkflowSnapshot)
			child, _ := s.Workflow(ids["child"])
			switch kind {
			case "workflow":
				child.ProjectID = "other"
			case "sandbox":
				child.SandboxProfileID = "source-box"
			case "role":
				child.Nodes[0].AgentID = "source-role"
			}
			raw, _ := json.Marshal(child)
			must(s.DB.Table("workflows").Where("id = ?", child.ID).Update("payload", raw).Error)
			exec.ParentRunID, exec.ParentNodeID = parent.ID, "child-node"
			if _, err := e.StartWithRepositoriesContext(child.ID, "inspect", nil, exec); err == nil {
				t.Fatal("catalog drift admitted child")
			}
			current, ok := s.RunState(parent.ID)
			after, _ := json.Marshal(current.WorkflowSnapshot)
			if !ok || len(s.Runs()) != 1 || string(after) != string(snapshot) || current.Status != "running" {
				t.Fatal("child rejection changed the admitted parent")
			}
		})
	}
}
