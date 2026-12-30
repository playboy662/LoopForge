package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestSortAssistantReferencesOrdersByNameTypeID(t *testing.T) {
	refs := []domain.AssistantReference{
		{Type: "skill", ID: "b", Name: "deploy"},
		{Type: "agent", ID: "z", Name: "deploy"},
		{Type: "skill", ID: "a", Name: "deploy"},
		{Type: "agent", ID: "x", Name: "build"},
	}
	sortAssistantReferences(refs)
	got := []string{}
	for _, ref := range refs {
		got = append(got, ref.Name+"/"+ref.Type+"/"+ref.ID)
	}
	want := []string{"build/agent/x", "deploy/agent/z", "deploy/skill/a", "deploy/skill/b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestWorkbenchLOOPPickerAvailabilityAndOrigin(t *testing.T) {
	h, u := workbenchFixture(t)
	for _, wf := range []domain.WorkflowDefinition{
		{ID: "sop-my2l4bkv-wct1", Name: "同名交付", ProjectID: "workbench", Status: "archived"},
		{ID: "sop-my2l54be-p84e", Name: "旧交付", ProjectID: "workbench", Status: "archived"},
		{ID: "disabled-project", Name: "禁用交付", ProjectID: "workbench", Disabled: true},
		{ID: "active-project", Name: "同名交付", ProjectID: "workbench"},
		{ID: "shared-project", Name: "真实共享", ProjectID: "workbench", Shared: true},
		{ID: "foreign-private", Name: "其他私有", ProjectID: "other"},
	} {
		if err := h.repo.PutWorkflow(wf); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"generic-backend-delivery", "generic-product-design", "generic-frontend-delivery", "issue-fix-production"} {
		wf := domain.WorkflowDefinition{ID: id, Name: id, Status: "published", Disabled: id == "generic-frontend-delivery" || id == "issue-fix-production", Nodes: []domain.WorkflowNode{{ID: "review", Type: "approval"}}}
		if err := h.repo.PutGenericTemplate(repo.GenericTemplate{Workflow: wf}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.repo.InstallDualRepoTemplates(); err != nil {
		t.Fatal(err)
	}
	type option struct {
		domain.AssistantReference
		Generic  bool   `json:"generic"`
		Shared   bool   `json:"shared"`
		Status   string `json:"status"`
		Disabled bool   `json:"disabled"`
	}
	lookup := func(query string, global bool) []option {
		t.Helper()
		path := "/api/assistant/references?projectId=workbench&type=sop&q=" + url.QueryEscape(query)
		if global {
			path += "&scope=all"
		}
		c, rec := workbenchContext(u, "GET", path, bytes.NewBuffer(nil))
		h.workbenchReferences(c)
		if rec.Code != 200 {
			t.Fatal(rec.Code, rec.Body.String())
		}
		var out []option
		if global {
			var page struct{ Items []option }
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			out = page.Items
		} else if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, global := range []bool{false, true} {
		for _, query := range []string{"", "LOOP", "同名交付", "sop-my2l4bkv-wct1", "sop-my2l54be-p84e", "disabled-project", "generic-dualrepo", "generic-frontend-delivery", "issue-fix-production", "not-found"} {
			for _, item := range lookup(query, global) {
				if item.ID != "active-project" {
					t.Errorf("global=%v q=%q returned unavailable/private LOOP %s", global, query, item.ID)
				}
				if item.Disabled || item.Status == "archived" {
					t.Errorf("unavailable candidate: %+v", item)
				}
			}
		}
	}
	items := lookup("", false)
	if len(items) != 1 {
		t.Fatalf("only the active private project copy: %+v", items)
	}
	for _, item := range items {
		switch item.ID {
		case "active-project":
			if item.Generic || item.Shared || item.ProjectName != "Workbench" {
				t.Fatal("wrong project origin", item)
			}
		case "shared-project":
			if item.Generic || !item.Shared || item.ProjectName != "Workbench" {
				t.Fatal("wrong shared origin", item)
			}
		default:
			if !item.Generic || item.Shared || item.ProjectName != "" {
				t.Fatal("wrong built-in origin", item)
			}
		}
	}
	// Existing message context remains readable; candidate filtering does not
	// delete historical references or change the execution/admission paths.
	if _, data, err := h.workbenchReference(domain.AssistantReference{Type: "sop", ID: "sop-my2l4bkv-wct1"}, "workbench"); err != nil || !bytes.Contains([]byte(data), []byte(`"status":"archived"`)) {
		t.Fatal("archived historical context lost", data, err)
	}
}

func TestPageAssistantReferencesClampsOffsetAndReportsNext(t *testing.T) {
	refs := make([]domain.AssistantReference, 5)
	for i := range refs {
		refs[i].ID = string(rune('a' + i))
	}
	cases := []struct {
		offset, size int
		ids          string
		next         int
	}{
		{offset: 0, size: 2, ids: "ab", next: 2},
		{offset: 2, size: 2, ids: "cd", next: 4},
		{offset: 4, size: 2, ids: "e", next: 0},
		{offset: -3, size: 2, ids: "ab", next: 2},
		{offset: 9, size: 2, ids: "", next: 0},
		{offset: 0, size: 5, ids: "abcde", next: 0},
	}
	for _, tc := range cases {
		page, next := pageAssistantReferences(refs, tc.offset, tc.size)
		ids := ""
		for _, ref := range page {
			ids += ref.ID
		}
		if page == nil || ids != tc.ids || next != tc.next {
			t.Fatalf("offset=%d size=%d: ids=%q next=%d nil=%v, want ids=%q next=%d", tc.offset, tc.size, ids, next, page == nil, tc.ids, tc.next)
		}
	}
}

// The global picker must return sorted pages of workbenchReferencePageSize
// items and hand out the next offset until the last page.
func TestWorkbenchReferencesGlobalScopeReturnsSortedPages(t *testing.T) {
	h, u := workbenchFixture(t)
	const total = workbenchReferencePageSize + 5
	if err := h.repo.PutProject(domain.Project{ID: "page-other", Name: "Other", OwnerID: u.ID}); err != nil {
		t.Fatal(err)
	}
	for i := total - 1; i >= 0; i-- {
		name := fmt.Sprintf("pagecase-%02d", i)
		project := "workbench"
		if i%2 != 0 {
			project = "page-other"
		}
		var err error
		if i%2 == 0 {
			err = h.repo.PutRepository(domain.Repository{ID: name, Name: name, ProjectID: project})
		} else {
			err = h.repo.PutRun(domain.Run{ID: name, WorkflowID: "page-workflow", WorkflowSnapshot: domain.WorkflowDefinition{Name: name}, ExecutionContext: domain.TelemetryContext{ProjectID: project}, Status: "succeeded"})
		}
		if err != nil {
			t.Fatal(err)
		}
		asset := fmt.Sprintf("assetcase-%02d", i)
		if i%2 == 0 {
			err = h.repo.PutAgent(domain.AgentDefinition{ID: asset, Name: asset, ProjectID: "workbench"})
		} else {
			err = h.repo.PutSkill(domain.SkillDefinition{ID: asset, Name: asset, ProjectID: "workbench"})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	page := func(query string, offset int) ([]domain.AssistantReference, int) {
		t.Helper()
		c, rec := workbenchContext(u, "GET", fmt.Sprintf("/api/assistant/references?scope=all&%s&offset=%d", query, offset), bytes.NewBuffer(nil))
		h.workbenchReferences(c)
		var result struct {
			Items      []domain.AssistantReference `json:"items"`
			NextOffset int                         `json:"nextOffset"`
		}
		if rec.Code != 200 {
			t.Fatalf("offset=%d status=%d %s", offset, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.Items, result.NextOffset
	}
	checkPages := func(query, prefix string) {
		t.Helper()
		for _, offset := range []int{0, workbenchReferencePageSize} {
			items, next := page(query, offset)
			end := min(offset+workbenchReferencePageSize, total)
			var got, want []string
			for _, ref := range items {
				got = append(got, ref.ID)
			}
			for i := offset; i < end; i++ {
				want = append(want, fmt.Sprintf("%s-%02d", prefix, i))
			}
			expectedNext := 0
			if end < total {
				expectedNext = end
			}
			if !reflect.DeepEqual(got, want) || next != expectedNext {
				t.Fatalf("%s offset=%d got=%v next=%d want=%v next=%d", query, offset, got, next, want, expectedNext)
			}
		}
	}
	// The global command palette paginates authorized repositories and runs
	// across projects, without exposing private executable catalog entries.
	checkPages("q=pagecase", "pagecase")
	if items, next := page("q=assetcase", 0); len(items) != 0 || next != 0 {
		t.Fatalf("unscoped private assets leaked: %+v next=%d", items, next)
	}
	// scope=all still paginates catalog entries when a current project is set.
	checkPages("projectId=workbench&q=assetcase", "assetcase")
}

// Searching the picker for "SOP" (the LOOPs' former name), "LOOP" or "流程"
// must list the visible LOOPs even though their names contain none of those
// words, without leaking another project's private LOOP or unrelated objects.
func TestWorkbenchReferencesKindQueryListsWorkflows(t *testing.T) {
	h, u := workbenchFixture(t)
	if err := h.repo.PutProject(domain.Project{ID: "other", Name: "Other", OwnerID: u.ID}); err != nil {
		t.Fatal(err)
	}
	for _, wf := range []domain.WorkflowDefinition{
		{ID: "kind-backend", Name: "后端交付", ProjectID: "workbench"},
		{ID: "kind-review", Name: "需求评审", ProjectID: "workbench"},
		{ID: "kind-other", Name: "别的项目交付", ProjectID: "other"},
	} {
		if err := h.repo.PutWorkflow(wf); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.repo.PutAgent(domain.AgentDefinition{ID: "kind-agent", ProjectID: "workbench", Name: "评审角色"}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"SOP", "sop", "loops", "%E6%B5%81%E7%A8%8B", "%20Sop%20"} {
		c, rec := workbenchContext(u, "GET", "/api/assistant/references?projectId=workbench&q="+q, bytes.NewBuffer(nil))
		h.workbenchReferences(c)
		if rec.Code != 200 {
			t.Fatalf("q=%s: status=%d %s", q, rec.Code, rec.Body.String())
		}
		var out []domain.AssistantReference
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, ref := range out {
			if ref.Type != "sop" {
				t.Fatalf("q=%s returned a non-LOOP reference: %+v", q, ref)
			}
			got[ref.ID] = true
		}
		if !got["kind-backend"] || !got["kind-review"] || got["kind-other"] {
			t.Fatalf("q=%s LOOPs = %v", q, got)
		}
	}
	c, rec := workbenchContext(u, "GET", "/api/assistant/references?projectId=workbench&type=agent&q=sop", bytes.NewBuffer(nil))
	h.workbenchReferences(c)
	if rec.Code != 200 || rec.Body.String() != "[]" {
		t.Fatalf("typed agent lookup for sop = %d %s", rec.Code, rec.Body.String())
	}
}

// The chat confirmation card names one ID at a time with type+q. The lookup
// must find that object in the project (and built-in/shared LOOPs) and not
// leak other kinds or other projects' private objects.
func TestWorkbenchReferencesTypedLookupNamesOneObject(t *testing.T) {
	h, u := workbenchFixture(t)
	if err := h.repo.PutProject(domain.Project{ID: "other", Name: "Other", OwnerID: u.ID}); err != nil {
		t.Fatal(err)
	}
	for _, wf := range []domain.WorkflowDefinition{
		{ID: "sop-lookup-1", Name: "后端交付 LOOP", ProjectID: "workbench"},
		{ID: "sop-lookup-2", Name: "别的项目 LOOP", ProjectID: "other"},
	} {
		if err := h.repo.PutWorkflow(wf); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.repo.PutAgent(domain.AgentDefinition{ID: "sop-lookup-1-agent", ProjectID: "workbench", Name: "同名前缀角色"}); err != nil {
		t.Fatal(err)
	}
	lookup := func(typ, q string) []domain.AssistantReference {
		t.Helper()
		c, rec := workbenchContext(u, "GET", "/api/assistant/references?projectId=workbench&type="+typ+"&q="+q, bytes.NewBuffer(nil))
		h.workbenchReferences(c)
		if rec.Code != 200 {
			t.Fatalf("%s %s: status=%d %s", typ, q, rec.Code, rec.Body.String())
		}
		var out []domain.AssistantReference
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := lookup("sop", "sop-lookup-1")
	if len(got) != 1 || got[0].Type != "sop" || got[0].ID != "sop-lookup-1" || got[0].Name != "后端交付 LOOP" {
		t.Fatalf("sop lookup = %+v", got)
	}
	if got := lookup("sop", "sop-lookup-2"); len(got) != 0 {
		t.Fatalf("another project's private LOOP leaked: %+v", got)
	}
	if got := lookup("agent", "sop-lookup-1"); len(got) != 1 || got[0].Type != "agent" {
		t.Fatalf("agent lookup = %+v", got)
	}
}
