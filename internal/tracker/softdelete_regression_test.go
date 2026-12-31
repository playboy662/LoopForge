package tracker

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"testing"
)

func TestTAPDReimportAfterRemovalUsesFreshIdentity(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(map[bool]string{false: "automatic", true: "manual"}[manual], func(t *testing.T) {
			store, err := repo.OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if err := store.PutProject(domain.Project{ID: "synthetic-p", Name: "Synthetic"}); err != nil {
				t.Fatal(err)
			}
			svc := NewService()
			st := tapdStory{ID: "30001", Name: "Synthetic TAPD", Status: "open"}
			first, err := svc.upsertTAPDStory(store, "synthetic-p", "70001", st, 0, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.PutAssistantSession(100, domain.AssistantSession{ID: "synthetic-old-chat", ProjectID: first.ProjectID, IssueID: first.ID}); err != nil {
				t.Fatal(err)
			}
			if manual {
				err = store.DeleteIssueAfterRunCleanup(first.ID, repo.IssueDeleteNormal)
			} else {
				removed := reconcileTAPDIssues(store, map[string]bool{}, map[string]bool{"synthetic-p": true})
				if removed["synthetic-p"] != 1 {
					t.Fatal(removed)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			next, err := svc.upsertTAPDStory(store, "synthetic-p", "70001", st, 0, manual)
			if err != nil {
				t.Fatal("reimport", err)
			}
			if next.ID == first.ID {
				t.Fatal("reimport reused old identity")
			}
			if old, ok := store.Issue(first.ID); ok {
				t.Fatal("old row revived", old.ID)
			}
			chat, _ := store.AssistantSession(100, "synthetic-old-chat")
			if chat.IssueID != first.ID {
				t.Fatal("old chat moved")
			}
			same, err := svc.upsertTAPDStory(store, "synthetic-p", "70001", st, 0, false)
			if err != nil || same.ID != next.ID {
				t.Fatal("live resync did not retain identity", same, err)
			}
		})
	}
}

func TestTAPDImportOtherScopeAfterDeletedCanonicalID(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewService()
	st := tapdStory{ID: "30002", Name: "Same external number", Status: "open"}
	old, err := svc.upsertTAPDStory(store, "platform", "70001", st, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteIssueAfterRunCleanup(old.ID, repo.IssueDeleteNormal); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{old.ID: true}
	for _, scope := range [][2]string{{"platform", "70002"}, {"synthetic-other", "70001"}, {"synthetic-other", "70002"}} {
		next, err := svc.upsertTAPDStory(store, scope[0], scope[1], st, 0, true)
		if err != nil {
			t.Fatal(scope, err)
		}
		if ids[next.ID] {
			t.Fatal("scope collision", next.ID)
		}
		ids[next.ID] = true
	}
}

func TestTAPDManualReimportUsesMockGatewayAndFreshIdentity(t *testing.T) {
	gateway := mockTAPDStoriesGateway(t, `{"data":[{"id":"30003","name":"Synthetic manual import","status":"open"}]}`)
	defer gateway.Close()
	svc := NewService()
	svc.Configure(domain.SyncConfig{TAPDMCPURL: gateway.URL})
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	link := "https://tapd.example.com/tapd_fe/70001/story/detail/30003"
	old, err := svc.ImportTAPDStory(store, "platform", link, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteIssueAfterRunCleanup(old.ID, repo.IssueDeleteNormal); err != nil {
		t.Fatal(err)
	}
	next, err := svc.ImportTAPDStory(store, "platform", link, 0)
	if err != nil {
		t.Fatal(err)
	}
	if next.ID == old.ID || next.ExternalRef == nil || !next.ExternalRef.Imported {
		t.Fatalf("manual import identity: %+v", next)
	}
}
