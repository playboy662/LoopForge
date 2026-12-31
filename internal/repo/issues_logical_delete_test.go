package repo

import (
	"agentflow/internal/domain"
	"errors"
	"gorm.io/gorm"
	"testing"
	"time"
)

func TestIssueLogicalDeleteFencesConcurrentBinding(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.PutIssue(domain.Issue{ID: "concurrent-target", ProjectID: "platform"}); err != nil {
		t.Fatal(err)
	}
	if err = s.PutAssistantSession(100, domain.AssistantSession{ID: "concurrent-chat", ProjectID: "platform"}); err != nil {
		t.Fatal(err)
	}
	chat, _ := s.AssistantSession(100, "concurrent-chat")
	locked, release := make(chan struct{}), make(chan struct{})
	if err = s.DB.Callback().Update().Before("gorm:update").Register("hold-delete", func(tx *gorm.DB) {
		if tx.Statement.Table == "issues" {
			close(locked)
			<-release
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer s.DB.Callback().Update().Remove("hold-delete")
	deleted, bound := make(chan error, 1), make(chan error, 1)
	go func() { deleted <- s.DeleteIssue("concurrent-target") }()
	select {
	case <-locked:
	case <-time.After(5 * time.Second):
		t.Fatal("delete did not lock")
	}
	go func() {
		_, e := s.SetAssistantSessionIssue(100, chat.ID, "concurrent-target", chat.UpdatedAt)
		bound <- e
	}()
	close(release)
	if err = <-deleted; err != nil {
		t.Fatal(err)
	}
	if err = <-bound; err == nil {
		t.Fatal("binding passed after committed deletion")
	}
	stored, _ := s.AssistantSession(100, chat.ID)
	if stored.IssueID != "" {
		t.Fatal("concurrent orphan binding")
	}
}

func TestIssueLogicalDeleteKeepsIdentityAndBlocksAllWrites(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	issue := domain.Issue{ID: "soft-synthetic", ProjectID: "platform", Title: "Original <name>", Number: 300}
	if err := s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAssistantSession(101, domain.AssistantSession{ID: "soft-chat", ProjectID: issue.ProjectID, IssueID: issue.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutComment(domain.IssueComment{ID: "soft-comment", IssueID: issue.ID, Body: "removed"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteIssueAfterRunCleanup(issue.ID, IssueDeleteNormal); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Issue(issue.ID); ok {
		t.Fatal("deleted issue returned")
	}
	for _, items := range [][]domain.Issue{s.Issues(), s.ProjectIssues(issue.ProjectID), s.IssueAnalyticsViews()} {
		for _, i := range items {
			if i.ID == issue.ID {
				t.Fatal("deleted issue listed")
			}
		}
	}
	links, err := s.LinkedIssueTargets([]string{issue.ID})
	if err != nil || !links[issue.ID].Deleted || links[issue.ID].Title != issue.Title || links[issue.ID].Number != 300 {
		t.Fatal(links, err)
	}
	live, err := s.IssueTargets([]string{issue.ID})
	if err != nil || len(live) != 0 {
		t.Fatal(live, err)
	}
	if len(s.Comments(issue.ID)) != 0 {
		t.Fatal("comment cleanup changed")
	}
	if err := s.PutComment(domain.IssueComment{ID: "late-comment", IssueID: issue.ID}); !errors.Is(err, ErrIssueNotFound) {
		t.Fatal("late comment accepted after deletion", err)
	}
	if err := s.DeleteIssue(issue.ID); !errors.Is(err, ErrIssueNotFound) {
		t.Fatal("repeat delete", err)
	}
	for _, write := range []func() error{
		func() error { return s.PutIssue(issue) }, func() error { return s.PutSyncedIssue(issue) },
		func() error {
			_, e := s.PatchIssue(issue.ID, func(i *domain.Issue) error { i.Title = "changed"; return nil })
			return e
		},
		func() error { return s.PutIssueWithCopiedImages(issue, "") },
		func() error {
			return s.PutIssueWithRelations(issue, nil, nil, func(*domain.Issue, []domain.Issue) error { return nil })
		},
	} {
		if e := write(); !errors.Is(e, ErrIssueNotFound) {
			t.Fatal("tombstone accepted write", e)
		}
	}
	if _, _, err := s.ReserveIssueDispatch(domain.Task{ID: "soft-task", IssueID: issue.ID, Status: "queued"}); !errors.Is(err, ErrIssueNotFound) {
		t.Fatal(err)
	}
	if err := s.PutIssue(domain.Issue{ID: "reserved-number", ProjectID: issue.ProjectID, Number: 300}); err == nil {
		t.Fatal("number reused")
	}
	if err := s.PutIssue(domain.Issue{ID: "next-number", ProjectID: issue.ProjectID}); err != nil {
		t.Fatal(err)
	}
	next, _ := s.Issue("next-number")
	if next.Number <= 300 {
		t.Fatal("auto number reused", next.Number)
	}
	next.Number = 300
	if err := s.PutIssue(next); err == nil {
		t.Fatal("update reused deleted number")
	}
	chat, _ := s.AssistantSession(101, "soft-chat")
	if chat.IssueID != issue.ID {
		t.Fatal("deletion unlinked conversation")
	}
	if _, err := s.SetAssistantSessionIssue(101, chat.ID, issue.ID, chat.UpdatedAt); err == nil {
		t.Fatal("rebound deleted target")
	}
	if err := s.PutAssistantSession(101, domain.AssistantSession{ID: "new-link", ProjectID: issue.ProjectID, IssueID: issue.ID}); err == nil {
		t.Fatal("new chat linked deleted target")
	}
	if _, err := s.SetAssistantSessionIssue(101, chat.ID, "", chat.UpdatedAt); err != nil {
		t.Fatal("manual unlink", err)
	}
}

func TestIssueLogicalDeleteRollsBackCleanupOnFailure(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	issue := domain.Issue{ID: "failed-soft-delete", ProjectID: "platform", Title: "keep"}
	if err = s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	if err = s.PutComment(domain.IssueComment{ID: "keep-comment", IssueID: issue.ID}); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.Callback().Update().Before("gorm:update").Register("fail-soft-delete", func(tx *gorm.DB) {
		if tx.Statement.Table == "issues" {
			tx.AddError(errors.New("synthetic failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer s.DB.Callback().Update().Remove("fail-soft-delete")
	if err = s.DeleteIssue(issue.ID); err == nil {
		t.Fatal("expected failure")
	}
	if _, ok := s.Issue(issue.ID); !ok || len(s.Comments(issue.ID)) != 1 {
		t.Fatal("cleanup did not roll back")
	}
}

func TestIssueLogicalDeleteMigrationPreservesOldRows(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.DB.Migrator().DropColumn(&issueRow{}, "deleted"); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.Exec("INSERT INTO issues(id,project_id,number,title,payload) VALUES(?,?,?,?,?)", "legacy-soft", "platform", 9, "legacy", `{"id":"legacy-soft","projectId":"platform","title":"legacy"}`).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = s.DB.AutoMigrate(&issueRow{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := s.Issue("legacy-soft"); !ok {
		t.Fatal("migration hid old live row")
	}
	rows, err := s.LinkedIssueTargets([]string{"legacy-soft", "hard-deleted"})
	if err != nil || rows["legacy-soft"].Deleted || len(rows) != 1 {
		t.Fatal(rows, err)
	}
}
