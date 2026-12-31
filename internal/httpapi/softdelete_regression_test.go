package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"bytes"
	"encoding/json"
	"github.com/gin-gonic/gin"
	"testing"
)

func TestSoftDeleteIdentityRejectsSpecialAndSharedSessions(t *testing.T) {
	for _, kind := range []string{"sop-prefix", "designer", "project-shared"} {
		t.Run(kind, func(t *testing.T) {
			h, owner := workbenchFixture(t)
			issue := domain.Issue{ID: "synthetic-private-target", ProjectID: "workbench", Title: "protected identity", Number: 3}
			if err := h.repo.PutIssue(issue); err != nil {
				t.Fatal(err)
			}
			s := domain.AssistantSession{ID: "synthetic-special", ProjectID: issue.ProjectID, IssueID: issue.ID}
			if kind == "sop-prefix" {
				s.ID = "sop-synthetic-special"
			}
			if kind == "designer" {
				s.Source = domain.AssistantSourceSOPDesigner
			}
			if kind == "project-shared" {
				s.ProjectShared = true
			}
			if err := h.repo.PutAssistantSession(owner.ID, s); err != nil {
				t.Fatal(err)
			}
			if err := h.repo.DeleteIssueAfterRunCleanup(issue.ID, repo.IssueDeleteNormal); err != nil {
				t.Fatal(err)
			}
			c, w := workbenchContext(owner, "GET", "/?view=recent", bytes.NewBuffer(nil))
			c.Params = gin.Params{{Key: "id", Value: s.ID}}
			h.session(c)
			var view runSessionView
			if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
			if w.Code != 200 || view.DeletedIssue != nil {
				t.Fatalf("special identity disclosed: %d %s", w.Code, w.Body.String())
			}
			p, _ := h.repo.Project("workbench")
			p.OwnerID = owner.ID + 10000
			p.Members = nil
			if err := h.repo.PutProject(p); err != nil {
				t.Fatal(err)
			}
			c, w = workbenchContext(owner, "GET", "/?view=recent", bytes.NewBuffer(nil))
			c.Params = gin.Params{{Key: "id", Value: s.ID}}
			h.session(c)
			var lost runSessionView
			_ = json.Unmarshal(w.Body.Bytes(), &lost)
			if lost.DeletedIssue != nil {
				t.Fatalf("revoked identity disclosed: %s", w.Body.String())
			}
			c, w = workbenchContext(owner, "GET", "/", bytes.NewBuffer(nil))
			h.listSessions(c)
			if bytes.Contains(w.Body.Bytes(), []byte("protected identity")) {
				t.Fatalf("list disclosed identity: %s", w.Body.String())
			}
		})
	}
}

func TestSoftDeletedOrdinaryConversationCanForkWithoutOldTarget(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "deleted"}[deleted], func(t *testing.T) {
			h, owner := workbenchFixture(t)
			issue := domain.Issue{ID: "synthetic-fork-target", ProjectID: "workbench", Title: "Original"}
			if err := h.repo.PutIssue(issue); err != nil {
				t.Fatal(err)
			}
			s := domain.AssistantSession{ID: "synthetic-fork-source", ProjectID: issue.ProjectID, IssueID: issue.ID, Messages: []domain.AssistantMessage{{Role: "user", Content: "keep source", AuthorID: owner.ID}}}
			if err := h.repo.PutAssistantSession(owner.ID, s); err != nil {
				t.Fatal(err)
			}
			s, _ = h.repo.AssistantSession(owner.ID, s.ID)
			if deleted {
				if err := h.repo.DeleteIssueAfterRunCleanup(issue.ID, repo.IssueDeleteNormal); err != nil {
					t.Fatal(err)
				}
			}
			body, _ := json.Marshal(gin.H{"messageIndex": 0, "content": "fork text", "updatedAt": s.UpdatedAt})
			c, w := workbenchContext(owner, "POST", "/", bytes.NewBuffer(body))
			c.Params = gin.Params{{Key: "id", Value: s.ID}}
			h.forkSession(c)
			var fork domain.AssistantSession
			_ = json.Unmarshal(w.Body.Bytes(), &fork)
			if w.Code != 201 {
				t.Fatalf("fork failed: %d %s", w.Code, w.Body.String())
			}
			want := issue.ID
			if deleted {
				want = ""
			}
			if fork.IssueID != want {
				t.Fatalf("fork target=%q want=%q", fork.IssueID, want)
			}
			original, _ := h.repo.AssistantSession(owner.ID, s.ID)
			if original.IssueID != issue.ID || original.Messages[0].Content != "keep source" {
				t.Fatal("original changed")
			}
		})
	}
}

func TestSoftDeleteUnknownAndTrackerReasonDoesNotExposeIdentity(t *testing.T) {
	for _, reason := range []string{"", "tracker"} {
		t.Run("reason-"+reason, func(t *testing.T) {
			h, owner := workbenchFixture(t)
			issue := domain.Issue{ID: "synthetic-reason-target", ProjectID: "workbench", Title: "Hidden original", Number: 3}
			if err := h.repo.PutIssue(issue); err != nil {
				t.Fatal(err)
			}
			chat := domain.AssistantSession{ID: "synthetic-reason-chat", ProjectID: issue.ProjectID, IssueID: issue.ID}
			if err := h.repo.PutAssistantSession(owner.ID, chat); err != nil {
				t.Fatal(err)
			}
			if reason == "tracker" {
				if err := h.repo.RemoveIssueFromTracker(issue.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := h.repo.DB.Exec("UPDATE issues SET deleted = 1, deleted_reason = '' WHERE id = ?", issue.ID).Error; err != nil {
					t.Fatal(err)
				}
			}
			c, w := workbenchContext(owner, "GET", "/?view=recent", bytes.NewBuffer(nil))
			c.Params = gin.Params{{Key: "id", Value: chat.ID}}
			h.session(c)
			var view runSessionView
			_ = json.Unmarshal(w.Body.Bytes(), &view)
			state := "deleted"
			if reason == "tracker" {
				state = "unavailable"
			}
			if w.Code != 200 || view.DeletedIssue != nil || view.IssueState != state {
				t.Fatalf("reason projection: %d %s", w.Code, w.Body.String())
			}
		})
	}
}
