package repo

import (
	"bytes"
	"encoding/json"
	"sync"
	"testing"

	"agentflow/internal/domain"
)

func TestCatalogCopyOriginCannotBeWrittenByOrdinarySaves(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	forged := &domain.CatalogCopyOrigin{RequestID: "forged-origin", Kind: "skills", SourceID: "source"}
	must(s.PutRule(domain.RuleDefinition{ID: "fake-rule", Name: "Rule", CopyOrigin: forged}))
	must(s.PutSkill(domain.SkillDefinition{ID: "fake-skill", Name: "Skill", CopyOrigin: forged}))
	must(s.CreateSkill(domain.SkillDefinition{ID: "fake-create", Name: "Created skill", CopyOrigin: forged}))
	must(s.PutSkillSnapshot(domain.SkillDefinition{ID: "fake-snapshot", Name: "Snapshot", CopyOrigin: forged}, []SkillFileInput{{Path: "SKILL.md", Content: []byte("# Test")}}, true))
	must(s.PutAgent(domain.AgentDefinition{ID: "fake-role", Name: "Role", CopyOrigin: forged}))
	must(s.PutSandbox(domain.SandboxProfile{ID: "fake-sandbox", Name: "Sandbox", Driver: "native", CopyOrigin: forged}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "fake-workflow", Name: "LOOP", AutoSelectSandbox: true, CopyOrigin: forged}))
	rule, _ := s.Rule("fake-rule")
	role, _ := s.Agent("fake-role")
	box, _ := s.Sandbox("fake-sandbox")
	flow, _ := s.Workflow("fake-workflow")
	if rule.CopyOrigin != nil || role.CopyOrigin != nil || box.CopyOrigin != nil || flow.CopyOrigin != nil {
		t.Fatal("ordinary save accepted forged provenance")
	}
	for _, id := range []string{"fake-skill", "fake-create", "fake-snapshot"} {
		v, _ := s.Skill(id)
		if v.CopyOrigin != nil {
			t.Fatalf("%s accepted forged provenance", id)
		}
	}
	must(s.PutSkillSnapshot(domain.SkillDefinition{ID: "trusted-source", Name: "Source", Shared: true, Files: map[string]string{"legacy/run.sh": "echo legacy", "bin/data": "stale text"}}, []SkillFileInput{{Path: "bin/data", Content: []byte{0, 255, 4}, Mode: 0755}}, true))
	_, err = s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "trusted-copy-request", Items: []CatalogCopyItem{{Kind: "skills", ID: "trusted-source", TargetID: "trusted-copy"}}}, func(string, bool) bool { return true })
	must(err)
	v, _ := s.Skill("trusted-copy")
	if v.CopyOrigin == nil || v.CopyOrigin.SourceID != "trusted-source" {
		t.Fatal("real copy lost its provenance")
	}
	if data, ok := s.SkillFileContent(v.ID, "legacy/run.sh"); !ok || string(data) != "echo legacy" {
		t.Fatal("mixed legacy file was dropped")
	}
	if data, ok := s.SkillFileContent(v.ID, "bin/data"); !ok || !bytes.Equal(data, []byte{0, 255, 4}) {
		t.Fatal("legacy text replaced the authoritative binary snapshot")
	}
	origin := *v.CopyOrigin
	v.CopyOrigin = forged
	must(s.PutSkill(v))
	v, _ = s.Skill(v.ID)
	if v.CopyOrigin == nil || *v.CopyOrigin != origin {
		t.Fatal("ordinary update replaced provenance")
	}
	v.CopyOrigin = nil
	must(s.PutSkillSnapshot(v, []SkillFileInput{{Path: "bin/data", Content: []byte{0, 255, 4}, Mode: 0755}}, false))
	v, _ = s.Skill(v.ID)
	if v.CopyOrigin == nil || *v.CopyOrigin != origin {
		t.Fatal("snapshot update erased provenance")
	}
	files := s.SkillFileRefs(v.ID)
	content, _ := s.SkillFileContent(v.ID, "bin/data")
	if len(files) != 1 || !bytes.Equal(content, []byte{0, 255, 4}) || files[0].Mode != 0755 {
		t.Fatalf("binary snapshot changed: %+v", files)
	}
}

func TestSharedScheduleCopiesRequireExactPrivateIdentity(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutProject(domain.Project{ID: "target-copy", Name: "Target"}))
	must(s.PutProject(domain.Project{ID: "other-copy", Name: "Other"}))
	must(s.PutSkill(domain.SkillDefinition{ID: "schedule-source", Name: "Same name", Shared: true, Content: "# Source"}))
	v := domain.SharedScheduleVersion{References: []domain.AssistantReference{{Type: "skill", ID: "schedule-source"}}, Assets: []domain.SharedScheduleAsset{{Type: "skill", ID: "schedule-source"}}}
	before, _ := json.Marshal(v)
	must(s.PutSkill(domain.SkillDefinition{ID: "same-name", Name: "Same name", ProjectID: "target-copy"}))
	if _, err := s.ResolveSharedScheduleCopies(v, "target-copy", nil); err == nil {
		t.Fatal("matched by name without a copy origin")
	}
	copyTo := func(project, request, id string) {
		t.Helper()
		_, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: project, RequestID: request, Items: []CatalogCopyItem{{Kind: "skills", ID: "schedule-source", TargetID: id}}}, func(string, bool) bool { return true })
		must(err)
	}
	copyTo("target-copy", "schedule-copy-1", "first-copy")
	if _, err := s.ResolveSharedScheduleCopies(v, "target-copy", nil); err == nil {
		t.Fatal("disabled copy was admitted")
	}
	must(s.SetAssetDisabled("skills", "first-copy", "target-copy", "", 0, false))
	refs, err := s.ResolveSharedScheduleCopies(v, "target-copy", nil)
	must(err)
	if len(refs) != 1 || refs[0].ID != "first-copy" {
		t.Fatalf("wrong copy: %+v", refs)
	}
	copyTo("other-copy", "schedule-copy-other", "foreign-copy")
	if _, err := s.ResolveSharedScheduleCopies(v, "target-copy", []domain.AssistantReference{{Type: "skill", ID: "foreign-copy"}}); err == nil {
		t.Fatal("cross-project copy was admitted")
	}
	// Reproduce pre-deduplication history without asking the copier to create
	// a second same-source asset, which is now intentionally prevented.
	historical, _ := s.Skill("first-copy")
	historical.ID = "second-copy"
	must(upsert(s.DB, "skills", map[string]any{"id": historical.ID, "name": historical.Name, "payload": mustJSON(historical)}))
	must(s.SetAssetDisabled("skills", "second-copy", "target-copy", "", 0, false))
	if _, err := s.ResolveSharedScheduleCopies(v, "target-copy", nil); err == nil {
		t.Fatal("ambiguous copies were guessed")
	}
	if _, err := s.ResolveSharedScheduleCopies(v, "target-copy", refs); err != nil {
		t.Fatal("saved copy was not pinned", err)
	}
	if _, err := s.ResolveSharedScheduleCopies(v, "target-copy", []domain.AssistantReference{}); err == nil {
		t.Fatal("missing saved binding silently selected another copy")
	}
	must(s.SetAssetDisabled("skills", "schedule-source", "", "", 0, true))
	if _, err := s.ResolveSharedScheduleCopies(v, "target-copy", refs); err != nil {
		t.Fatal("saved private copy still depends on source enabled state", err)
	}
	must(s.SetAssetDisabled("skills", "first-copy", "target-copy", "", 0, true))
	if _, err := s.ResolveSharedScheduleCopies(v, "target-copy", refs); err == nil {
		t.Fatal("disabled pinned copy silently switched")
	}
	after, _ := json.Marshal(v)
	if !bytes.Equal(before, after) {
		t.Fatal("resolution modified shared version")
	}
	if refs, err := s.ResolveSharedScheduleCopies(domain.SharedScheduleVersion{}, "target-copy", nil); err != nil || len(refs) != 0 {
		t.Fatalf("empty version: %+v %v", refs, err)
	}
}

func TestCatalogBatchValidatesAgentContractsAtomically(t *testing.T) {
	for _, tc := range []struct {
		name string
		role domain.AgentDefinition
	}{
		{"artifact escapes workspace", domain.AgentDefinition{ArtifactOutputs: []domain.ArtifactContract{{Name: "escape", Path: "../secret"}}}},
		{"invalid loop", domain.AgentDefinition{Loop: domain.AgentLoopPolicy{Enabled: true, MaxIterations: 13}}},
		{"invalid hook", domain.AgentDefinition{Hooks: []domain.AgentHook{{ID: "hook", Name: "Hook", Event: "Unknown", Language: "shell", Script: "true"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			role := tc.role
			role.ID, role.Name, role.Shared = "invalid-copy-role", "Invalid", true
			if err := upsert(s.DB, "agents", map[string]any{"id": role.ID, "name": role.Name, "payload": mustJSON(role)}); err != nil {
				t.Fatal(err)
			}
			if err := s.PutRule(domain.RuleDefinition{ID: "valid-copy-rule", Name: "Valid", Shared: true}); err != nil {
				t.Fatal(err)
			}
			_, err = s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "invalid-role-batch", Items: []CatalogCopyItem{
				{Kind: "rules", ID: "valid-copy-rule", TargetID: "atomic-copy-rule"},
				{Kind: "agents", ID: role.ID, TargetID: "atomic-copy-role"},
			}}, func(_ string, shared bool) bool { return shared })
			if err == nil {
				t.Fatal("invalid executable role was copied")
			}
			if _, ok := s.Agent("atomic-copy-role"); ok {
				t.Fatal("invalid role committed")
			}
			if _, ok := s.Rule("atomic-copy-rule"); ok {
				t.Fatal("batch was not atomic")
			}
		})
	}
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	role := domain.AgentDefinition{ID: "valid-hook-role", Name: "Hook", Shared: true, Hooks: []domain.AgentHook{{ID: "audit", Name: "Audit", Event: "Stop", Language: "shell", Script: "true"}}}
	if err := upsert(s.DB, "agents", map[string]any{"id": role.ID, "name": role.Name, "payload": mustJSON(role)}); err != nil {
		t.Fatal(err)
	}
	result, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "valid-hook-copy", Items: []CatalogCopyItem{{Kind: "agents", ID: role.ID}}}, func(_ string, shared bool) bool { return shared })
	if err != nil {
		t.Fatal(err)
	}
	copied, _ := s.Agent(result.Items[0].TargetID)
	if len(copied.Hooks) != 1 || copied.Hooks[0].TimeoutSec != 10 {
		t.Fatalf("normal hook defaults lost: %+v", copied.Hooks)
	}
}

func TestSharedWorkflowEditPreservesExistingCopyAndItsDependencies(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	for _, suffix := range []string{"one", "two"} {
		rule := domain.RuleDefinition{ID: "shared-rule-" + suffix, Name: suffix, Shared: true}
		if err := s.PutRule(rule); err != nil {
			t.Fatal(err)
		}
		role := domain.AgentDefinition{ID: "shared-role-" + suffix, Name: suffix, Shared: true, Rules: []string{rule.ID}}
		if err := s.PutAgent(role); err != nil {
			t.Fatal(err)
		}
		child := domain.WorkflowDefinition{ID: "shared-child-" + suffix, Name: suffix, Shared: true, AutoSelectSandbox: true,
			Nodes: []domain.WorkflowNode{{ID: "work", Type: "agent", AgentID: role.ID}}}
		if err := s.PutWorkflow(child); err != nil {
			t.Fatal(err)
		}
	}
	original := domain.WorkflowDefinition{ID: "shared-parent", Name: "Original", Shared: true, AutoSelectSandbox: true,
		Nodes: []domain.WorkflowNode{{ID: "child", Type: "sop", SOPWorkflowID: "shared-child-one"}}}
	if err := s.PutWorkflow(original); err != nil {
		t.Fatal(err)
	}
	copy := func(request string) domain.WorkflowDefinition {
		t.Helper()
		result, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: request,
			Items: []CatalogCopyItem{{Kind: "workflows", ID: original.ID}}}, func(_ string, shared bool) bool { return shared })
		if err != nil {
			t.Fatal(err)
		}
		value, _ := s.Workflow(result.Items[0].TargetID)
		return value
	}
	first := copy("before-original-edit")
	before, _ := json.Marshal(first)
	original, _ = s.Workflow(original.ID)
	original.Nodes[0].SOPWorkflowID = "shared-child-two"
	if err := s.PutWorkflow(original); err != nil {
		t.Fatal(err)
	}
	saved, _ := s.Workflow(original.ID)
	if saved.Nodes[0].SOPWorkflowID != "shared-child-two" {
		t.Fatal("original edit was not saved")
	}
	second := copy("after-original-edit")
	child, _ := s.Workflow(second.Nodes[0].SOPWorkflowID)
	role, _ := s.Agent(child.Nodes[0].AgentID)
	rule, _ := s.Rule(role.Rules[0])
	if second.ID != first.ID || child.CopyOrigin.SourceID != "shared-child-one" || role.CopyOrigin.SourceID != "shared-role-one" || rule.CopyOrigin.SourceID != "shared-rule-one" {
		t.Fatal("repeated copy replaced the existing dependency closure")
	}
	for _, shared := range []bool{second.Shared, child.Shared, role.Shared, rule.Shared} {
		if shared {
			t.Fatal("copy retained shared identity")
		}
	}
	stillFirst, _ := s.Workflow(first.ID)
	after, _ := json.Marshal(stillFirst)
	if !bytes.Equal(before, after) {
		t.Fatal("editing and recopying the original changed the earlier copy")
	}
}

func TestCatalogBatchCopiesClosureAndRetriesWithoutOverwrite(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	put := func(table, id string, v any) {
		t.Helper()
		if err := upsert(s.DB, table, map[string]any{"id": id, "name": id, "payload": mustJSON(v)}); err != nil {
			t.Fatal(err)
		}
	}
	put("rules", "copy-rule", domain.RuleDefinition{ID: "copy-rule", Name: "边界", Shared: true, Global: true, WorkflowIDs: []string{"copy-flow"}})
	if err = s.PutSkillSnapshot(domain.SkillDefinition{ID: "copy-skill", Name: "技能", Shared: true}, []SkillFileInput{{Path: "SKILL.md", Content: []byte("# skill"), Mode: 0644}, {Path: "bin/test.bin", Content: []byte{0, 255, 10}, Mode: 0755}}, true); err != nil {
		t.Fatal(err)
	}
	put("agents", "copy-role", domain.AgentDefinition{ID: "copy-role", Name: "角色", Shared: true, Rules: []string{"copy-rule"}, Skills: []string{"copy-skill"}})
	put("workflows", "copy-flow", domain.WorkflowDefinition{ID: "copy-flow", Name: "流程", Shared: true, AutoSelectSandbox: true, Nodes: []domain.WorkflowNode{{ID: "work", Type: "agent", AgentID: "copy-role"}}})
	req := CatalogCopyRequest{ProjectID: "platform", RequestID: "batch-request-1", Items: []CatalogCopyItem{{Kind: "agents", ID: "copy-role"}, {Kind: "workflows", ID: "copy-flow"}}}
	result, err := s.CopyCatalog(req, func(_ string, shared bool) bool { return shared })
	if err != nil {
		t.Fatal(err)
	}
	if result.Count != 2 || result.Dependencies != 2 {
		t.Fatalf("receipt %+v", result)
	}
	var role domain.AgentDefinition
	var flow domain.WorkflowDefinition
	for _, i := range result.Items {
		if i.Kind == "agents" {
			role, _ = s.Agent(i.TargetID)
		} else {
			flow, _ = s.Workflow(i.TargetID)
		}
	}
	if !role.Disabled || role.Shared || role.ProjectID != "platform" || !flow.Disabled || flow.Nodes[0].AgentID != role.ID {
		t.Fatal("copy identity or mapping")
	}
	rule, _ := s.Rule(role.Rules[0])
	if !rule.Disabled || !rule.Global || len(rule.WorkflowIDs) != 1 || rule.WorkflowIDs[0] != flow.ID {
		t.Fatalf("rule %+v", rule)
	}
	files := s.SkillFileContents(role.Skills[0])
	if !bytes.Equal(files["bin/test.bin"], []byte{0, 255, 10}) {
		t.Fatal("binary changed")
	}
	skill, _ := s.Skill(role.Skills[0])
	for _, f := range skill.FileRefs {
		if f.Path == "bin/test.bin" && f.Mode != 0755 {
			t.Fatal("mode changed")
		}
	}
	role.Name = "项目编辑"
	put("agents", role.ID, role)
	if _, err = s.CopyCatalog(req, func(_ string, shared bool) bool { return shared }); err != nil {
		t.Fatal(err)
	}
	role, _ = s.Agent(role.ID)
	if role.Name != "项目编辑" {
		t.Fatal("retry overwrote edit")
	}
}

func TestCatalogBatchRejectsCollisionsAndUnreadableDependencyAtomically(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"one", "two"} {
		if err = upsert(s.DB, "rules", map[string]any{"id": id, "name": id, "payload": mustJSON(domain.RuleDefinition{ID: id, Name: id, Shared: true})}); err != nil {
			t.Fatal(err)
		}
	}
	req := CatalogCopyRequest{ProjectID: "platform", RequestID: "collision-test", Items: []CatalogCopyItem{{Kind: "rules", ID: "one", TargetID: "same"}, {Kind: "rules", ID: "two", TargetID: "same"}}}
	if _, err = s.CopyCatalog(req, func(string, bool) bool { return true }); err == nil {
		t.Fatal("duplicate destination accepted")
	}
	if _, ok := s.Rule("same"); ok {
		t.Fatal("partial copy")
	}
	req.Items = []CatalogCopyItem{{Kind: "rules", ID: "one", TargetID: "must-not-exist"}, {Kind: "rules", ID: "two"}}
	if _, err = s.CopyCatalog(req, func(string, bool) bool { return false }); err == nil {
		t.Fatal("unreadable source accepted")
	}
	if _, ok := s.Rule("must-not-exist"); ok {
		t.Fatal("partial copy")
	}
}

func TestCatalogBatchUsesRealSevenGraphCopierWithRule(t *testing.T) {
	s := dualStore(t)
	result, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "seven-graphs", Items: []CatalogCopyItem{{Kind: "workflows", ID: DualRepoFull}}}, func(string, bool) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 {
		t.Fatal(result)
	}
	if result.Dependencies != 49 {
		t.Fatalf("seven-graph dependency receipt: %+v", result)
	}
	root, _ := s.Workflow(result.Items[0].TargetID)
	if root.BuiltinOrigin == nil {
		t.Fatal("no origin")
	}
	rules := map[string]bool{}
	roles := map[string]bool{}
	workflows := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if workflows[id] {
			return
		}
		workflows[id] = true
		w, ok := s.Workflow(id)
		if !ok || w.ProjectID != root.ProjectID || w.Shared || w.Generic || w.CopyOrigin == nil || !w.Disabled {
			t.Fatalf("workflow reference escaped the private copy: %s", id)
		}
		for _, n := range w.Nodes {
			if n.Type == "sop" {
				visit(n.SOPWorkflowID)
			}
			if n.Type == "agent" {
				a, ok := s.Agent(n.AgentID)
				if !ok || a.ProjectID != root.ProjectID || a.Shared || a.CopyOrigin == nil || !a.Disabled {
					t.Fatalf("agent reference escaped the private copy: %s", n.AgentID)
				}
				roles[a.ID] = true
				for _, r := range a.Rules {
					rules[r] = true
					rule, ok := s.Rule(r)
					if !ok || rule.Name != "正式交付边界" || rule.Shared || rule.ProjectID != root.ProjectID || rule.CopyOrigin == nil || !rule.Disabled {
						t.Fatalf("rule not copied: %+v", rule)
					}
				}
			}
		}
		for _, input := range w.Inputs {
			visit(input.WorkflowID)
		}
	}
	visit(root.ID)
	if len(workflows) != 7 || len(roles) != 7 || len(rules) != 1 {
		t.Fatalf("workflows=%d roles=%d rules=%d", len(workflows), len(roles), len(rules))
	}
}

func TestCatalogBatchConcurrentRetryAndProjectIsolation(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.PutProject(domain.Project{ID: "copy-other", Name: "Other"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRule(domain.RuleDefinition{ID: "shared-source", Name: "Source", Shared: true}); err != nil {
		t.Fatal(err)
	}
	req := CatalogCopyRequest{ProjectID: "platform", RequestID: "concurrent-copy", Items: []CatalogCopyItem{{Kind: "rules", ID: "shared-source"}}}
	var wg sync.WaitGroup
	results := make(chan CatalogCopyResult, 4)
	errors := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := s.CopyCatalog(req, func(string, bool) bool { return true })
			results <- result
			errors <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	first := ""
	for result := range results {
		if len(result.Items) != 1 {
			t.Fatal(result)
		}
		if first == "" {
			first = result.Items[0].TargetID
		}
		if result.Items[0].TargetID != first {
			t.Fatal("retry created a different copy")
		}
	}
	req.ProjectID = "copy-other"
	other, err := s.CopyCatalog(req, func(string, bool) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if other.Items[0].TargetID == first {
		t.Fatal("projects share mutable copy")
	}
	a, _ := s.Rule(first)
	b, _ := s.Rule(other.Items[0].TargetID)
	if !a.Disabled || !b.Disabled || a.ProjectID == b.ProjectID || a.Shared || b.Shared {
		t.Fatal("copies not disabled and private")
	}
}

func TestCatalogBatchBadDependencyRollsBackAllKinds(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	bad := domain.SandboxProfile{ID: "bad-box", Name: "Bad", Shared: true, Driver: "docker"}
	if err := upsert(s.DB, "sandboxes", map[string]any{"id": bad.ID, "name": bad.Name, "payload": mustJSON(bad)}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRule(domain.RuleDefinition{ID: "valid-copy-rule", Name: "Valid", Shared: true}); err != nil {
		t.Fatal(err)
	}
	request := CatalogCopyRequest{ProjectID: "platform", RequestID: "bad-dependency-batch", Items: []CatalogCopyItem{{Kind: "rules", ID: "valid-copy-rule", TargetID: "rolled-back-rule"}, {Kind: "sandboxes", ID: "bad-box", TargetID: "rolled-back-box"}}}
	if _, err := s.CopyCatalog(request, func(string, bool) bool { return true }); err == nil {
		t.Fatal("invalid Docker recipe copied")
	}
	if _, ok := s.Rule("rolled-back-rule"); ok {
		t.Fatal("partial rule survived")
	}
	if _, ok := s.Sandbox("rolled-back-box"); ok {
		t.Fatal("partial sandbox survived")
	}
}
