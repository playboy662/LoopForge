package httpapi

import (
	"net/http"
	"testing"

	"agentflow/internal/domain"
)

func TestConfiguredDispatchCaller(t *testing.T) {
	f := newApproverFixture(t)
	issue := domain.Issue{ID: "sample", ProjectID: "approver-project", Title: "sample", AssigneeUserID: f.owner.ID}
	if err := f.store.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	r := f.waitingRun(t, "caller-source")
	r.ExecutionContext.IssueID = issue.ID
	r.ExecutionContext.ResponsibleUserID = f.owner.ID
	if err := f.store.PutRun(r); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"dispatch-preflight", "dispatch"} {
		for _, name := range []string{"draft", "checks", "custom-package"} {
			resp := requestJSONAuthed[map[string]any](t, f.api, f.bystander, http.MethodPost, "/api/issues/sample/"+route, map[string]any{"inputRunIds": map[string]string{name: r.ID}}, 403)
			if resp["error"] != "无权引用该需求的来源运行" {
				t.Fatal(resp)
			}
		}
	}
}
