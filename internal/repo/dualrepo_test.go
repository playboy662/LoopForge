package repo

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"agentflow/internal/domain"
)

const DualRepoFull = "generic-dualrepo-full"
const GenericFullDeliveryWorkflowID = "generic-full-delivery"

func IsDualRepo(w domain.WorkflowDefinition) bool {
	return w.BuiltinOrigin != nil && w.BuiltinOrigin.Bundle == DualRepoBundle
}

func TestTemplatePackageCopiesDeclaredGraphWithoutSevenStageShape(t *testing.T) {
	files := fstest.MapFS{}
	assets := []map[string]any{}
	add := func(kind, id, path string, value any) {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		files[path] = &fstest.MapFile{Data: raw}
		assets = append(assets, map[string]any{"kind": kind, "id": id, "path": path, "sha256": fmt.Sprintf("%x", sha256.Sum256(raw))})
	}
	add("sandboxes", "recipe-a", "a.json", domain.SandboxProfile{ID: "recipe-a", Name: "Native A", Driver: "native"})
	add("sandboxes", "recipe-b", "b.json", domain.SandboxProfile{ID: "recipe-b", Name: "Native B", Driver: "native"})
	add("workflows", "renamed-child", "child.json", GenericTemplate{Workflow: domain.WorkflowDefinition{ID: "renamed-child", Name: "任意子流程", SandboxProfileID: "recipe-b", Nodes: []domain.WorkflowNode{{ID: "custom-script", Type: "script", ScriptLanguage: "shell", Script: "printf custom"}}}})
	add("workflows", "custom-entry", "root.json", GenericTemplate{Workflow: domain.WorkflowDefinition{ID: "custom-entry", Name: "非七图入口", SandboxProfileID: "recipe-a", Nodes: []domain.WorkflowNode{{ID: "anything", Type: "sop", SOPWorkflowID: "renamed-child"}}}})
	raw, _ := json.Marshal(map[string]any{"assets": assets, "order": []string{"renamed-child", "custom-entry"}})
	files["manifest.json"] = &fstest.MapFile{Data: raw}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	p, err := loadTemplatePackage(files, digest)
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err = s.installDualRepoTemplates(p); err != nil {
		t.Fatal(err)
	}
	if err = s.installDualRepoTemplates(p); err != nil {
		t.Fatal("repeat installation changed the trusted package", err)
	}
	editable, _ := s.Workflow("custom-entry")
	editable.Description = "配置编辑保留真实来源"
	edited, err := s.UpdateGenericWorkflow(editable)
	if err != nil || edited.BuiltinOrigin == nil || edited.BuiltinOrigin.Bundle != digest {
		t.Fatal("editing a custom package lost its source identity", err)
	}
	beforeReinstall, _ := s.GenericTemplateByWorkflow("custom-entry")
	if err = s.installDualRepoTemplates(p); err != nil {
		t.Fatal("reinstall after administrator edit", err)
	}
	afterReinstall, _ := s.GenericTemplateByWorkflow("custom-entry")
	if !bytes.Equal(mustJSON(beforeReinstall), mustJSON(afterReinstall)) {
		t.Fatal("reinstall overwrote the administrator's definition or revision")
	}
	request := CatalogCopyRequest{ProjectID: "platform", RequestID: "custom-package-first", Items: []CatalogCopyItem{{Kind: "workflows", ID: "custom-entry", TargetID: "local-custom", Name: "新入口"}}}
	copy, err := s.CopyCatalog(request, func(string, bool) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	root, _ := s.Workflow(copy.Items[0].TargetID)
	child, ok := s.Workflow(root.Nodes[0].SOPWorkflowID)
	if !ok || root.Nodes[0].ID != "anything" || child.Nodes[0].ID != "custom-script" || child.Nodes[0].Script != "printf custom" || root.CopyOrigin.SourceID != "custom-entry" {
		t.Fatal("custom graph, identifiers or script changed")
	}
	for _, workflow := range []domain.WorkflowDefinition{root, child} {
		box, found := s.Sandbox(workflow.SandboxProfileID)
		if !found || box.ProjectID != "platform" || box.Shared || !box.Disabled {
			t.Fatal("declared sandbox was not copied privately")
		}
	}
	root.Description = "保留后续编辑"
	if err = s.PutWorkflow(root); err != nil {
		t.Fatal(err)
	}
	request.RequestID = "custom-package-second"
	again, err := s.CopyCatalog(request, func(string, bool) bool { return true })
	if err != nil || again.Items[0].TargetID != root.ID || again.Reused != 1 {
		t.Fatal("repeated copy did not preserve existing graph", err)
	}
	root, _ = s.Workflow(root.ID)
	if root.Description != "保留后续编辑" {
		t.Fatal("copy overwrote local edits")
	}
	files["child.json"].Data = append(files["child.json"].Data, ' ')
	if _, err = loadTemplatePackage(files, digest); err == nil {
		t.Fatal("changed original passed the manifest digest")
	}
}

func dualStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if _, err = s.InstallDualRepoTemplates(); err != nil {
		t.Fatal(err)
	}
	return s
}

func dualCopy(t *testing.T, s *Store, project, id string) domain.WorkflowDefinition {
	t.Helper()
	p, _ := s.Project("platform")
	if project != "platform" {
		p.ID = project
		p.Key = project
		p.Name = project
		if err := s.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	w, err := copyDualFixture(s, id, "双仓交付", project)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// Explicit test-selected IDs keep these fixture assertions readable. The
// production copier allocates IDs from the ordinary copy request.
func copyDualFixture(s *Store, id, name, project string) (domain.WorkflowDefinition, error) {
	request := CatalogCopyRequest{ProjectID: project, RequestID: "fixture-" + id}
	for _, source := range s.GenericTemplates() {
		if !IsDualRepo(source.Workflow) {
			continue
		}
		target := id + "-" + strings.TrimPrefix(source.Workflow.ID, "generic-dualrepo-")
		if source.Workflow.ID == DualRepoFull {
			target = id
		}
		request.Items = append(request.Items, CatalogCopyItem{Kind: "workflows", ID: source.Workflow.ID, TargetID: target, Name: name})
	}
	result, err := s.CopyCatalog(request, func(string, bool) bool { return true })
	if err != nil {
		return domain.WorkflowDefinition{}, err
	}
	for _, item := range result.Items {
		if item.ID == DualRepoFull {
			w, _ := s.Workflow(item.TargetID)
			return w, nil
		}
	}
	return domain.WorkflowDefinition{}, fmt.Errorf("missing fixture root")
}

func TestDualRepoRealPackageCopiesIndependentClosureAndFiles(t *testing.T) {
	s := dualStore(t)
	a := dualCopy(t, s, "alpha", "copy-alpha")
	b := dualCopy(t, s, "beta", "copy-beta")
	p, err := releasedDualRepoPackage()
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []domain.WorkflowDefinition{a, b} {
		if !root.Disabled || root.Generic || root.Shared {
			t.Fatal("copies must start disabled and private")
		}
		count, gates := 0, 0
		roleIDs := map[string]bool{}
		skills := map[string]bool{}
		for _, w := range s.Workflows() {
			if w.ProjectID != root.ProjectID || !IsDualRepo(w) {
				continue
			}
			count++
			if w.CopyOrigin == nil || w.CopyOrigin.Kind != "workflows" || !w.Disabled || w.ProjectID != root.ProjectID {
				t.Fatalf("wrong group: %s", w.ID)
			}
			if w.SandboxProfileID == p.Sandboxes[0].ID {
				t.Fatal("sandbox must be a project copy")
			}
			for _, n := range w.Nodes {
				if n.Type == "approval" {
					gates++
					if !n.Approvers.Empty() {
						t.Fatal("must not inherit approval identities")
					}
				}
				if n.Type == "sop" {
					child, ok := s.Workflow(n.SOPWorkflowID)
					if !ok || child.ProjectID != root.ProjectID || child.Generic || child.Shared || child.CopyOrigin == nil {
						t.Fatal("SOP reference escaped the project")
					}
				}
				if n.Type == "agent" {
					roleIDs[n.AgentID] = true
					role, ok := s.Agent(n.AgentID)
					if !ok || role.ProjectID != root.ProjectID || role.ExecutorID != "" || role.ExecutionRunnerID != "" || len(role.MCPServers) > 0 {
						t.Fatal("role inherited resources")
					}
					for _, id := range role.Skills {
						skills[id] = true
					}
				}
			}
		}
		if count != 7 || gates != 4 || len(roleIDs) != 7 || len(skills) != 34 {
			t.Fatalf("closure: workflows=%d gates=%d roles=%d skills=%d", count, gates, len(roleIDs), len(skills))
		}
		files := 0
		visitedSkills := map[string]bool{}
		for _, tplt := range p.Templates {
			for source, expected := range tplt.SkillFiles {
				if visitedSkills[source] {
					continue
				}
				visitedSkills[source] = true
				// Locate the clone through the mounted skill suffix, independently
				// of the copier's ID allocator.
				matches := []string{}
				for id := range skills {
					actual, _ := s.Skill(id)
					if actual.CopyOrigin != nil && actual.CopyOrigin.SourceID == source {
						matches = append(matches, id)
					}
				}
				if len(matches) != 1 {
					t.Fatalf("skill %s: %v", source, matches)
				}
				id := matches[0]
				if !skills[id] {
					continue
				}
				delete(skills, id)
				refs := s.SkillFileRefs(id)
				actual := s.SkillFileContents(id)
				if len(refs) != len(expected) {
					t.Fatalf("%s missing binary files", id)
				}
				for _, f := range expected {
					files++
					if !bytes.Equal(actual[f.Path], f.Content) {
						t.Fatalf("%s/%s bytes changed", id, f.Path)
					}
					found := false
					for _, ref := range refs {
						if ref.Path == f.Path {
							found = true
							if ref.Mode != f.Mode {
								t.Fatalf("%s/%s mode changed", id, f.Path)
							}
						}
					}
					if !found {
						t.Fatal("file missing")
					}
				}
			}
		}
		if files != 240 {
			t.Fatalf("file count %d", files)
		}
		if err := s.ValidatePrivateWorkflowDefinition(root, root.ProjectID); err == nil {
			t.Fatal("ordinary admission must reject disabled private dependencies")
		}
	}
}

func TestDualRepoRepeatedConcurrentCopyPreservesEdits(t *testing.T) {
	s := dualStore(t)
	root := dualCopy(t, s, "platform", "local-copy")
	root.Description = "保留本地修改"
	if err := s.PutWorkflow(root); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v, err := copyDualFixture(s, fmt.Sprint("concurrent-", i), "不得覆盖", "platform")
			if err == nil && (v.ID != root.ID || v.Description != "保留本地修改") {
				err = fmt.Errorf("copy overwritten: %s", v.ID)
			}
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	for _, w := range s.Workflows() {
		if IsDualRepo(w) && !w.Generic {
			count++
		}
	}
	if count != 7 {
		t.Fatalf("duplicate group: %d", count)
	}
}

func TestDualRepoInstallAndCopyRollback(t *testing.T) {
	t.Run("bad approved package", func(t *testing.T) {
		files, _ := fs.Sub(dualRepoFiles, "dualrepo_bundle")
		m := fstest.MapFS{}
		_ = fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				b, _ := fs.ReadFile(files, name)
				m[name] = &fstest.MapFile{Data: b}
			}
			return nil
		})
		for name, f := range m {
			if strings.HasPrefix(name, "objects/") {
				f.Data = []byte("corrupt")
				break
			}
		}
		if _, err := loadDualRepoPackage(m); err == nil {
			t.Fatal("bad file accepted")
		}
		m["manifest.json"].Data = append(m["manifest.json"].Data, ' ')
		if _, err := loadDualRepoPackage(m); err == nil {
			t.Fatal("non-approved manifest accepted")
		}
	})
	t.Run("late install failure", func(t *testing.T) {
		s, err := OpenTest()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		if err := s.DB.Exec("CREATE TRIGGER reject_dual BEFORE INSERT ON generic_templates WHEN NEW.id = 'generic-dualrepo-full' BEGIN SELECT RAISE(ABORT, 'injected install failure'); END").Error; err != nil {
			t.Fatal(err)
		}
		if _, err := s.InstallDualRepoTemplates(); err == nil {
			t.Fatal("injected failure expected")
		}
		for _, g := range s.GenericTemplates() {
			if strings.HasPrefix(g.Workflow.ID, "generic-dualrepo-") {
				t.Fatal("partial installation remained")
			}
		}
	})
	t.Run("late copy failure", func(t *testing.T) {
		s := dualStore(t)
		before := map[string]int64{}
		for _, table := range []string{"agents", "skills", "skill_files", "rules", "sandboxes", "workflows"} {
			s.DB.Table(table).Count(new(int64))
			var n int64
			s.DB.Table(table).Count(&n)
			before[table] = n
		}
		if err := s.DB.Exec("CREATE TRIGGER reject_dual_copy BEFORE INSERT ON workflows WHEN NEW.id = 'broken-architecture' BEGIN SELECT RAISE(ABORT, 'injected copy failure'); END").Error; err != nil {
			t.Fatal(err)
		}
		if _, err := copyDualFixture(s, "broken", "broken", "platform"); err == nil {
			t.Fatal("copy should fail")
		}
		for table, want := range before {
			var got int64
			s.DB.Table(table).Count(&got)
			if got != want {
				t.Fatalf("%s has partial copy: %d != %d", table, got, want)
			}
		}
	})
}

func bindDualRepoTestResources(t *testing.T, s *Store, root domain.WorkflowDefinition) {
	t.Helper()
	project, _ := s.Project(root.ProjectID)
	for _, suffix := range []string{"api", "web"} {
		if err := s.PutRepository(domain.Repository{ID: root.ProjectID + "-" + suffix, Name: suffix, ProjectID: root.ProjectID, CloneURL: "https://example.invalid/" + suffix + ".git", DefaultBranch: "main"}); err != nil {
			t.Fatal(err)
		}
	}
	runnerID := root.ProjectID + "-runner"
	if err := s.PutRunner(domain.Runner{ID: runnerID, Name: "test", OwnerUserID: project.OwnerID, SharedProjectIDs: []string{project.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunnerSharedProjects(runnerID, project.OwnerID, []string{project.ID}); err != nil {
		t.Fatal(err)
	}
	for _, a := range s.Agents() {
		if a.ProjectID == project.ID && !a.Shared {
			a.ExecutorID = "codex"
			a.Model = "gpt-test"
			if err := s.PutAgent(a); err != nil {
				t.Fatal(err)
			}
			if _, err := s.SetAgentDisabled(a.ID, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, rule := range s.Rules() {
		if rule.ProjectID == project.ID && !rule.Shared {
			if err := s.SetAssetDisabled("rules", rule.ID, project.ID, "", 0, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, skill := range s.Skills() {
		if skill.ProjectID == project.ID && !skill.Shared {
			if err := s.SetAssetDisabled("skills", skill.ID, project.ID, "", 0, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, sandbox := range s.Sandboxes() {
		if sandbox.ProjectID == project.ID && !sandbox.Shared {
			if err := s.SetAssetDisabled("sandboxes", sandbox.ID, project.ID, "", 0, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, w := range s.Workflows() {
		if w.ProjectID != project.ID || !IsDualRepo(w) {
			continue
		}
		for i, n := range w.Nodes {
			if n.Type == "approval" {
				w.Nodes[i].Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleOwner}}
			}
			if w.ID == root.ID && n.ID == "start" {
				w.Nodes[i].ExecutionRunnerID = runnerID
			}
		}
		if err := s.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDualRepoBindingAndGateSafety(t *testing.T) {
	s := dualStore(t)
	root := dualCopy(t, s, "platform", "safe")
	bindDualRepoTestResources(t, s, root)
	enableDualRepoTestDependencies(t, s, root.ID)
	root, _ = s.Workflow(root.ID)
	if err := s.ValidateConfiguredWorkflowReady(root); err != nil {
		t.Fatal(err)
	}
	t.Run("missing explicit approver", func(t *testing.T) {
		w, _ := s.Workflow("safe-product")
		for i := range w.Nodes {
			if w.Nodes[i].ID == "product-approval" {
				w.Nodes[i].Approvers = nil
			}
		}
		if err := s.ValidateConfiguredWorkflowReady(w); err == nil {
			t.Fatal("required explicit approval binding was skipped")
		}
	})
	t.Run("foreign approver", func(t *testing.T) {
		w, _ := s.Workflow("safe-product")
		for i := range w.Nodes {
			if w.Nodes[i].Type == "approval" {
				w.Nodes[i].Approvers = &domain.NodeApprovers{UserIDs: []int64{99999}}
			}
		}
		if err := s.ValidateConfiguredWorkflowReady(w); err == nil {
			t.Fatal("foreign approval accepted")
		}
	})
	t.Run("routing is workflow configuration", func(t *testing.T) {
		w, _ := s.Workflow("safe-product")
		w.Edges = append(w.Edges, domain.WorkflowEdge{ID: "bypass", Source: "product-check", Target: "bypass"})
		w.Nodes = append(w.Nodes, domain.WorkflowNode{ID: "bypass", Type: "script"})
		if err := s.ValidateConfiguredWorkflowReady(w); err != nil {
			t.Fatal("binding readiness rewrote routing policy", err)
		}
	})
	t.Run("wrong project QA", func(t *testing.T) {
		other := dualCopy(t, s, "other", "other")
		w := root
		w.Nodes = append([]domain.WorkflowNode(nil), root.Nodes...)
		for i := range w.Nodes {
			if w.Nodes[i].ID == "testing" {
				w.Nodes[i].SOPWorkflowID = other.ID + "-testing"
			}
		}
		if err := s.ValidateConfiguredWorkflowReady(w); err == nil {
			t.Fatal("foreign QA accepted")
		}
	})
	t.Run("provenance immutable", func(t *testing.T) {
		w, _ := s.Workflow(root.ID)
		w.BuiltinOrigin = nil
		if err := s.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
		stored, _ := s.Workflow(w.ID)
		if !IsDualRepo(stored) {
			t.Fatal("provenance stripped")
		}
	})
	t.Run("template status follows ordinary catalog controls", func(t *testing.T) {
		if _, err := s.SetWorkflowDisabled(DualRepoFull, false); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := s.SetWorkflowDisabled(root.ID, false); err != nil {
		t.Fatal(err)
	}
	w, _ := s.Workflow(root.ID)
	w.BuiltinOrigin = nil
	w.Nodes = append([]domain.WorkflowNode(nil), w.Nodes...)
	for i := range w.Nodes {
		if w.Nodes[i].ID == "start" {
			w.Nodes[i].ExecutionRunnerID = ""
		}
	}
	if err := s.PutWorkflow(w); err != nil {
		t.Fatal("enabled copy should follow project execution settings:", err)
	}
}

func TestDualRepoInstallPreservesLegacyTemplates(t *testing.T) {
	s := testStoreWithGenericTemplates(t)
	if err := s.PutGenericTemplate(GenericTemplate{Workflow: domain.WorkflowDefinition{ID: issueFixWorkflowID, Name: "原缺陷流程", Status: "published", Nodes: []domain.WorkflowNode{{ID: "review", Type: "approval"}}}}); err != nil {
		t.Fatal(err)
	}
	before := map[string]string{}
	for _, v := range s.GenericTemplates() {
		before[v.Workflow.ID] = string(mustJSON(v))
	}
	if _, err := s.InstallDualRepoTemplates(); err != nil {
		t.Fatal(err)
	}
	if len(s.GenericTemplates()) != 11 {
		t.Fatal("four originals plus seven additions must coexist")
	}
	if _, err := s.InstallDualRepoTemplates(); err != nil {
		t.Fatal(err)
	}
	for id, want := range before {
		v, ok := s.GenericTemplateByWorkflow(id)
		if !ok || string(mustJSON(v)) != want {
			t.Fatalf("legacy template %s changed", id)
		}
	}
}

func TestDualRepoReadyChecksResourcesWithoutCountingProjectRepositories(t *testing.T) {
	s := dualStore(t)
	root := dualCopy(t, s, "platform", "variable-repositories")
	bindDualRepoTestResources(t, s, root)
	enableDualRepoTestDependencies(t, s, root.ID)
	for _, repository := range s.Repositories() {
		if err := s.DeleteRepository(repository.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, count := range []int{0, 1, 3} {
		for index := 0; index < count; index++ {
			if err := s.PutRepository(domain.Repository{ID: fmt.Sprintf("optional-%d", index), Name: "Optional", ProjectID: root.ProjectID, CloneURL: "https://example.invalid/code.git", DefaultBranch: "main"}); err != nil {
				t.Fatal(err)
			}
		}
		for _, w := range s.Workflows() {
			if IsDualRepo(w) && w.ProjectID == root.ProjectID {
				if err := s.ValidateConfiguredWorkflowReady(w); err != nil {
					t.Fatalf("%d repositories, stage %s: %v", count, w.ID, err)
				}
			}
		}
	}
}

func TestDualRepoProductOnlyDoesNotRequireOrSelectFullDelivery(t *testing.T) {
	s := dualStore(t)
	root := dualCopy(t, s, "platform", "product-only")
	bindDualRepoTestResources(t, s, root)
	product, _ := s.Workflow(root.ID + "-product")
	used := map[string]bool{}
	for _, n := range product.Nodes {
		if n.Type == "sop" {
			t.Fatal("standalone product must not launch any child")
		}
		if n.Type == "agent" {
			used[n.AgentID] = true
		}
	}
	// Leave every unrelated stage unconfigured and disabled, as on a fresh
	// copy. Only product retains its two role bindings and one approval.
	for _, a := range s.Agents() {
		if a.ProjectID == root.ProjectID && !used[a.ID] {
			a.Model = ""
			a.ExecutorID = ""
			if err := s.PutAgent(a); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, w := range s.Workflows() {
		if !IsDualRepo(w) || w.Generic || w.ProjectID != root.ProjectID || w.ID == product.ID {
			continue
		}
		for i := range w.Nodes {
			if w.Nodes[i].Type == "approval" {
				w.Nodes[i].Approvers = nil
			}
		}
		if err := s.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SetWorkflowDisabled(product.ID, false); err != nil {
		t.Fatal("01 independent enable:", err)
	}
	if _, err := s.PublishWorkflow(product.ID); err != nil {
		t.Fatal("01 independent publish:", err)
	}
	product, _ = s.Workflow(product.ID)
	if err := s.ValidateConfiguredWorkflowReady(product); err != nil {
		t.Fatal("01 independent admission:", err)
	}
	if err := s.ValidatePrivateWorkflowDefinition(root, root.ProjectID); err == nil {
		t.Fatal("ordinary 00 admission accepted disabled referenced stages")
	}
	project, _ := s.Project(root.ProjectID)
	project.WorkflowID = product.ID
	if err := s.PutProject(project); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIssue(domain.Issue{ID: "only-product-issue", ProjectID: project.ID, Title: "仅产品方案", Kind: "requirement", Status: "todo"}); err != nil {
		t.Fatal(err)
	}
	issue, _ := s.Issue("only-product-issue")
	if issue.WorkflowID != product.ID {
		t.Fatalf("default chose %q, expected only01", issue.WorkflowID)
	}
	for _, w := range s.Workflows() {
		if IsDualRepo(w) && !w.Generic && w.ID != product.ID && !w.Disabled {
			t.Fatal("unrelated stage was enabled")
		}
	}
	var runs int64
	s.DB.Table("runs").Count(&runs)
	if runs != 0 {
		t.Fatal("saving a default must not dispatch 00 or any work")
	}
	for i := range product.Nodes {
		if product.Nodes[i].ID == "product-approval" {
			product.Nodes[i].Approvers = nil
		}
	}
	if err := s.ValidateConfiguredWorkflowReady(product); err == nil {
		t.Fatal("01 required approver was not bound")
	}
}

// The bundled workflows now declare their inputs explicitly. Sources must be
// enabled before their consumers, just as they are through the public API.
func dualRepoTestDependencyOrder(rootID string) []string {
	return []string{rootID + "-product", rootID + "-architecture", rootID + "-cases", rootID + "-development", rootID + "-testing", rootID + "-delivery", rootID}
}

func enableDualRepoTestDependencies(t *testing.T, s *Store, rootID string) {
	t.Helper()
	for _, id := range dualRepoTestDependencyOrder(rootID) {
		if _, err := s.PublishWorkflow(id); err != nil {
			t.Fatalf("publish configured dependency %s: %v", id, err)
		}
		if _, err := s.SetWorkflowDisabled(id, false); err != nil {
			t.Fatalf("enable configured dependency %s: %v", id, err)
		}
	}
}
