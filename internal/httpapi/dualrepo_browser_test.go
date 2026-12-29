package httpapi

import (
	"agentflow/internal/repo"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

// Opt-in acceptance fixture: an isolated OpenTest store, never a business
// database. Orca uses the actual embedded page and API, then closes the fixture.
func TestDualRepoBrowserAcceptance(t *testing.T) {
	urlFile := os.Getenv("LOOPFORGE_DUALREPO_BROWSER_URL_FILE")
	if urlFile == "" {
		t.Skip("opt-in Orca browser acceptance")
	}
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
	t.Setenv("AGENTFLOW_PREVIEW_LOCAL_LOGIN", "1")
	t.Setenv("AGENTFLOW_LOCAL_LOGIN_USER", "demo-owner")
	t.Setenv("AGENTFLOW_PLATFORM_ADMINS", "demo-owner")
	h, s := newGenericTemplateServer(t)
	done := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__acceptance_done" {
			once.Do(func() { close(done) })
			w.WriteHeader(204)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer server.Close()
	if err := os.WriteFile(urlFile, []byte(server.URL), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(4 * time.Minute):
		t.Fatal("Orca browser acceptance timed out")
	}
	count := 0
	for _, w := range s.Workflows() {
		if repo.IsDualRepo(w) && !w.Generic {
			count++
			if !w.Disabled || w.ProjectID != "platform" {
				t.Fatal("unsafe page copy")
			}
		}
	}
	if count != 7 {
		t.Fatalf("page copied %d graphs, want 7", count)
	}
	var runs int64
	s.DB.Table("runs").Count(&runs)
	if runs != 0 {
		t.Fatal("page copy started business work")
	}
}
