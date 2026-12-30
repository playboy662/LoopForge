package repo

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestCatalogCopyReusesSourceAcrossRequestsAndDependencies(t *testing.T) {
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
	must(s.PutRule(domain.RuleDefinition{ID: "identity-rule", Name: "Same name", Shared: true}))
	must(s.PutSkill(domain.SkillDefinition{ID: "identity-skill", Name: "Same name", Shared: true, Content: "# Source"}))
	must(s.PutSandbox(domain.SandboxProfile{ID: "identity-box", Name: "Same name", Shared: true, Driver: "native"}))
	must(s.PutAgent(domain.AgentDefinition{ID: "identity-agent", Name: "Same name", Shared: true, Rules: []string{"identity-rule"}, Skills: []string{"identity-skill"}}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "identity-workflow", Name: "Same name", Shared: true, SandboxProfileID: "identity-box", Nodes: []domain.WorkflowNode{{ID: "work", Type: "agent", AgentID: "identity-agent"}}}))
	copy := func(request string, items ...CatalogCopyItem) CatalogCopyResult {
		t.Helper()
		v, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: request, Items: items}, func(string, bool) bool { return true })
		must(err)
		return v
	}
	first := copy("identity-first", CatalogCopyItem{Kind: "skills", ID: "identity-skill"})
	skill, _ := s.Skill(first.Items[0].TargetID)
	skill.Name = "Edited locally"
	must(s.PutSkill(skill))
	must(s.SetAssetDisabled("skills", skill.ID, "platform", "", 0, false))
	flowResult := copy("identity-second", CatalogCopyItem{Kind: "workflows", ID: "identity-workflow"})
	flow, _ := s.Workflow(flowResult.Items[0].TargetID)
	agent, _ := s.Agent(flow.Nodes[0].AgentID)
	if agent.Skills[0] != skill.ID {
		t.Fatal("overlapping dependency created another skill")
	}
	for _, item := range []CatalogCopyItem{{Kind: "skills", ID: "identity-skill"}, {Kind: "rules", ID: "identity-rule"}, {Kind: "sandboxes", ID: "identity-box"}, {Kind: "agents", ID: "identity-agent"}, {Kind: "workflows", ID: "identity-workflow"}} {
		a := copy("identity-third-"+item.Kind, item)
		b := copy("identity-fourth-"+item.Kind, item)
		if a.Items[0].TargetID != b.Items[0].TargetID {
			t.Fatalf("%s duplicated across requests", item.Kind)
		}
	}
	skill, _ = s.Skill(skill.ID)
	if skill.Name != "Edited locally" || skill.Disabled {
		t.Fatal("reuse changed local content or status")
	}
	self := copy("identity-self-copy", CatalogCopyItem{Kind: "skills", ID: skill.ID})
	if self.Items[0].TargetID != skill.ID {
		t.Fatal("same-project copy duplicated itself")
	}
}

func TestCatalogCopyRecreationAndAuthorizationDoNotOverwriteOrGuess(t *testing.T) {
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
	must(s.PutSkill(domain.SkillDefinition{ID: "source-recreate", Name: "Same", Shared: true, Content: "# Original"}))
	request := CatalogCopyRequest{ProjectID: "platform", RequestID: "recreate-first", Items: []CatalogCopyItem{{Kind: "skills", ID: "source-recreate"}}}
	a, err := s.CopyCatalog(request, func(string, bool) bool { return true })
	must(err)
	request.RequestID = "recreate-denied"
	if _, err = s.CopyCatalog(request, func(string, bool) bool { return false }); err == nil {
		t.Fatal("reuse bypassed source permission")
	}
	must(s.DeleteSkill(a.Items[0].TargetID))
	request.RequestID = "recreate-second"
	b, err := s.CopyCatalog(request, func(string, bool) bool { return true })
	must(err)
	if b.Items[0].TargetID == a.Items[0].TargetID {
		t.Fatal("new request used deleted destination")
	}
	must(s.PutSkill(domain.SkillDefinition{ID: "unrelated-same-name", Name: "Same", Shared: true, Content: "# Different"}))
	request.Items[0].ID = "unrelated-same-name"
	c, err := s.CopyCatalog(request, func(string, bool) bool { return true })
	must(err)
	if c.Items[0].TargetID == b.Items[0].TargetID {
		t.Fatal("matched a name instead of source identity")
	}
	if _, err = s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "atomic-with-reused", Items: []CatalogCopyItem{{Kind: "skills", ID: "source-recreate"}, {Kind: "skills", ID: "missing-source"}}}, func(string, bool) bool { return true }); err == nil {
		t.Fatal("missing source admitted")
	}
	if _, ok := s.Skill(b.Items[0].TargetID); !ok {
		t.Fatal("failure deleted earlier copy")
	}
}

func TestMySQLCatalogCopyDifferentRequestsUseProjectLock(t *testing.T) {
	stores := []*Store{openBotMySQL(t), openBotMySQL(t)}
	prefix := fmt.Sprintf("copy-identity-%d", time.Now().UnixNano())
	if err := stores[0].PutProject(domain.Project{ID: prefix, Name: prefix}); err != nil {
		t.Fatal(err)
	}
	if err := stores[0].PutRule(domain.RuleDefinition{ID: prefix, Name: "Source", Shared: true}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	errs := make(chan error, 8)
	gate := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-gate
			r, err := stores[i%2].CopyCatalog(CatalogCopyRequest{ProjectID: prefix, RequestID: fmt.Sprintf("mysql-copy-%d", i), Items: []CatalogCopyItem{{Kind: "rules", ID: prefix}}}, func(string, bool) bool { return true })
			errs <- err
			if err == nil {
				ids <- r.Items[0].TargetID
			}
		}(i)
	}
	close(gate)
	wg.Wait()
	close(errs)
	close(ids)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	first := ""
	for id := range ids {
		if first == "" {
			first = id
		}
		if id != first {
			t.Fatal("cross-connection concurrent requests duplicated source")
		}
	}
}

func TestCatalogCopyDifferentRequestsConcurrentAndAmbiguousHistory(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err = s.PutRule(domain.RuleDefinition{ID: "identity-concurrent", Name: "Source", Shared: true}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan CatalogCopyResult, 4)
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: fmt.Sprintf("different-request-%d", i), Items: []CatalogCopyItem{{Kind: "rules", ID: "identity-concurrent"}}}, func(string, bool) bool { return true })
			results <- v
			errs <- err
		}(i)
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	id := ""
	for v := range results {
		if id == "" {
			id = v.Items[0].TargetID
		}
		if v.Items[0].TargetID != id {
			t.Fatal("concurrent requests created different copies")
		}
	}
	old, _ := s.Rule(id)
	old.ID = "historical-duplicate"
	if err = upsert(s.DB, "rules", map[string]any{"id": old.ID, "name": old.Name, "payload": mustJSON(old)}); err != nil {
		t.Fatal(err)
	}
	_, err = s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "identity-ambiguous", Items: []CatalogCopyItem{{Kind: "rules", ID: "identity-concurrent"}}}, func(string, bool) bool { return true })
	if err == nil {
		t.Fatal("ambiguous historical copies were guessed or duplicated")
	}
}

func TestCatalogCopySevenGraphReceiptsMatchActualNewAndReusedAssets(t *testing.T) {
	s := dualStore(t)
	count := func() int64 {
		var total int64
		for _, table := range []string{"agents", "rules", "skills", "sandboxes", "workflows"} {
			var n int64
			if err := s.DB.Table(table).Count(&n).Error; err != nil {
				t.Fatal(err)
			}
			total += n
		}
		return total
	}
	before := count()
	var wg sync.WaitGroup
	results := make(chan CatalogCopyResult, 4)
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: fmt.Sprintf("bundle-concurrent-%d", i), Items: []CatalogCopyItem{{Kind: "workflows", ID: DualRepoFull}}}, func(string, bool) bool { return true })
			results <- v
			errs <- err
		}(i)
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	newDependencies, reused, first, existing := 0, 0, 0, ""
	for result := range results {
		if result.Count != 1 {
			t.Fatal(result)
		}
		if existing == "" {
			existing = result.Items[0].TargetID
		}
		if result.Items[0].TargetID != existing {
			t.Fatal("different bundle roots")
		}
		newDependencies += result.Dependencies
		reused += result.Reused
		if result.Dependencies == 49 && result.Reused == 0 {
			first++
		} else if result.Dependencies != 0 || result.Reused != 1 {
			t.Fatalf("repeat receipt: %+v", result)
		}
	}
	// Reusing the root preserves its existing graph without revisiting or
	// recounting descendants, exactly like every other ordinary catalog copy.
	if count()-before != 50 || newDependencies != 49 || reused != 3 || first != 1 {
		t.Fatalf("inserted=%d deps=%d reused=%d first=%d", count()-before, newDependencies, reused, first)
	}
	if err := s.PutRule(domain.RuleDefinition{ID: "mixed-bundle-rule", Name: "Independent", Shared: true}); err != nil {
		t.Fatal(err)
	}
	before = count()
	result, err := s.CopyCatalog(CatalogCopyRequest{ProjectID: "platform", RequestID: "bundle-mixed-new-and-reused", Items: []CatalogCopyItem{{Kind: "workflows", ID: DualRepoFull}, {Kind: "rules", ID: "mixed-bundle-rule"}}}, func(string, bool) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if result.Count != 2 || result.Dependencies != 0 || result.Reused != 1 || count()-before != 1 {
		t.Fatalf("mixed receipt: %+v inserted=%d", result, count()-before)
	}
}
