package httpapi

import (
	"fmt"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

func (h *assistantHandlers) workbenchIssue(projectID, issueID string) (domain.Issue, bool) {
	if projectID == "" {
		return domain.Issue{}, false
	}
	issue, ok := h.repo.Issue(issueID)
	return issue, ok && issue.ProjectID == projectID
}

// linkedIssueStates only receives conversations already authorized for this
// viewer. A successful primary-store lookup can distinguish a removed target
// from a failed read or a target in another project. Never recover identities
// from historical messages: their labels are not a deletion snapshot.
func (h *assistantHandlers) linkedIssueStates(views []runSessionView, allowedProjects map[string]bool) []runSessionView {
	ids := make([]string, 0, len(views))
	seen := map[string]bool{}
	for i := range views {
		v := &views[i]
		v.DeletedIssue = nil
		v.IssueState = ""
		v.IssueUnavailable = false
		if !repo.OrdinaryProjectConversation(v.assistantConversation) || v.ProjectShared || !allowedProjects[v.ProjectID] {
			continue
		}
		v.IssueState = "unlinked"
		if v.IssueID == "" {
			continue
		}
		v.IssueState, v.IssueUnavailable = "unavailable", true
		if v.ProjectID != "" && !seen[v.IssueID] {
			seen[v.IssueID] = true
			ids = append(ids, v.IssueID)
		}
	}
	issues, err := h.repo.LinkedIssueTargets(ids)
	if err != nil {
		return views
	}
	projectKeys := map[string]string{}
	for i := range views {
		v := &views[i]
		if v.IssueState != "unavailable" || v.ProjectID == "" {
			continue
		}
		issue, found := issues[v.IssueID]
		if !found {
			v.IssueState = "deleted"
		} else if issue.ProjectID == v.ProjectID {
			if issue.Deleted {
				if issue.DeletedReason == "tracker" {
					continue
				}
				v.IssueState = "deleted"
				if issue.DeletedReason != "manual" {
					continue
				}
				key, seen := projectKeys[v.ProjectID]
				if !seen {
					project, ok := h.repo.Project(v.ProjectID)
					if !ok {
						continue
					}
					key = project.Key
					projectKeys[v.ProjectID] = key
				}
				v.DeletedIssue = &deletedIssueIdentity{ID: issue.ID, ProjectID: issue.ProjectID, Title: issue.Title}
				if issue.Number > 0 {
					v.DeletedIssue.Label = issueLabel(issue.Issue, key)
				}
			} else {
				v.IssueState, v.IssueUnavailable = "available", false
			}
		}
	}
	return views
}

func (h *assistantHandlers) validateSessionIssue(c *gin.Context, projectID, issueID string, userID int64) error {
	if issueID == "" {
		return nil
	}
	if projectID == "" || !h.workbenchProjectAllowed(c, projectID, userID) {
		return fmt.Errorf("请先选择有权限的项目，再关联需求")
	}
	if _, ok := h.workbenchIssue(projectID, issueID); !ok {
		return fmt.Errorf("需求不存在或不属于当前项目")
	}
	return nil
}
func (h *assistantHandlers) sessionIssue(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(401, gin.H{"error": "请先登录"})
		return
	}
	owner, _, err := h.conversationScope(c, c.Param("id"), "", "", user.ID)
	if err != nil {
		c.JSON(403, gin.H{"error": err.Error()})
		return
	}
	s, ok := h.repo.AssistantSession(owner, c.Param("id"))
	if !ok {
		c.JSON(404, gin.H{"error": "会话不存在"})
		return
	}
	var body struct {
		IssueID   string    `json:"issueId"`
		UpdatedAt time.Time `json:"updatedAt"`
	}
	if !decode(c, &body) {
		return
	}
	body.IssueID = strings.TrimSpace(body.IssueID)
	if err := h.validateSessionIssue(c, s.ProjectID, body.IssueID, user.ID); err != nil {
		c.JSON(403, gin.H{"error": err.Error()})
		return
	}
	saved, err := h.repo.SetAssistantSessionIssue(owner, s.ID, body.IssueID, body.UpdatedAt)
	if err != nil {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	c.JSON(200, h.sanitizeAssistantSessionForViewer(c, saved, user.ID))
}
func (h *assistantHandlers) issueConversations(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.JSON(401, gin.H{"error": "请先登录"})
		return
	}
	issue, ok := h.repo.Issue(c.Param("id"))
	if !ok {
		c.JSON(404, gin.H{"error": "需求不存在"})
		return
	}
	if !h.workbenchProjectAllowed(c, issue.ProjectID, user.ID) {
		c.JSON(403, gin.H{"error": "无权访问项目"})
		return
	}
	c.Set("assistantIssueID", issue.ID)
	h.listSessions(c)
}
