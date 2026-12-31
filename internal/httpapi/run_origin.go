package httpapi

import (
	"fmt"
	"net/http"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

// Only an authorized request context can choose the persisted origin. Body
// fields, the requirement's creator and model session IDs are not provenance.
func (d deps) requestRunOrigin(r *http.Request, userID int64, projectID, kind, id string) *domain.RunOrigin {
	if session, ok := requestConversation(&d, r, userID, projectID); ok {
		return &domain.RunOrigin{Kind: "conversation", ID: session.ID}
	}
	return &domain.RunOrigin{Kind: kind, ID: id}
}

// sourceTargets resolves a response as one batch. The persisted source is
// deliberately hidden from every ordinary JSON encoding of a Run.
func (d deps) sourceTargets(c *gin.Context, runs []domain.Run) []domain.Run {
	c.Header("Cache-Control", "private, no-store, no-transform")
	all := map[string]domain.Run{}
	for _, run := range runs {
		all[run.ID] = run
	}
	// Fetch ancestors together and require reciprocal links. A missing or
	// cyclic history remains unrecorded, never guessed from an issue/chat.
	for depth := 0; depth < 32; depth++ {
		missing := map[string]bool{}
		for _, run := range all {
			if id := run.ExecutionContext.ParentRunID; id != "" {
				if _, found := all[id]; !found {
					missing[id] = true
				}
			}
		}
		if len(missing) == 0 {
			break
		}
		ids := make([]string, 0, len(missing))
		for id := range missing {
			ids = append(ids, id)
		}
		parents, err := d.repo.RunOriginRecords(ids)
		if err != nil || len(parents) == 0 {
			break
		}
		for id, parent := range parents {
			all[id] = parent
		}
	}
	projects := map[string]domain.Project{}
	for _, p := range d.repo.Projects() {
		projects[p.ID] = p
	}
	user, hasUser := d.requestUser(c.Request, true)
	var userID int64
	if user != nil {
		userID = user.ID
	}
	admin := d.isPlatformAdmin(c.Request)
	// Same rules as projectReadAllowed, using this request's resolved identity
	// and the project memberships already loaded above instead of SQL per row.
	unrestrictedProjectRead := !authRequired() || admin || !hasUser
	projectReadable := func(project domain.Project) bool {
		return unrestrictedProjectRead || project.HasMember(userID)
	}
	readable := func(run domain.Run) bool {
		pid := run.ExecutionContext.ProjectID
		return runRecordReadable(run, projects[pid], pid, userID, admin)
	}
	roots := map[string]domain.Run{}
	chats, issues := map[string]bool{}, map[string]bool{}
	for _, run := range runs {
		if id := run.ExecutionContext.IssueID; id != "" {
			issues[id] = true
		}
		seen := map[string]bool{}
		current, valid := run, true
		for current.ExecutionContext.ParentRunID != "" {
			if seen[current.ID] {
				valid = false
				break
			}
			seen[current.ID] = true
			parent, ok := all[current.ExecutionContext.ParentRunID]
			node := parent.Nodes[current.ExecutionContext.ParentNodeID]
			if !ok || !readable(parent) || parent.ExecutionContext.ProjectID != run.ExecutionContext.ProjectID || node == nil || node.ChildRunID != current.ID {
				valid = false
				break
			}
			current = parent
		}
		if !valid || current.ExecutionContext.ParentNodeID != "" || current.ExecutionContext.RunOrigin == nil {
			continue
		}
		roots[run.ID] = current
		origin := current.ExecutionContext.RunOrigin
		if origin.Kind == "conversation" {
			chats[origin.ID] = true
		} else if origin.Kind == "issue" {
			issues[origin.ID] = true
		}
	}
	keys := func(set map[string]bool) []string {
		out := make([]string, 0, len(set))
		for id := range set {
			out = append(out, id)
		}
		return out
	}
	sessions, _ := d.repo.AssistantSessionTargets(keys(chats))
	issueTargets, _ := d.repo.IssueTargets(keys(issues))
	for index := range runs {
		runs[index].ConversationResults = nil
		// This is a viewer-specific projection, not stored identity or a title
		// inferred from the initiating conversation. Never reuse an older view.
		runs[index].IssueTarget = &domain.RunSourceTarget{Status: "unavailable"}
		target := &domain.RunSourceTarget{Status: "unrecorded"}
		root, ok := roots[runs[index].ID]
		if !ok {
			runs[index].SourceTarget = target
			continue
		}
		origin := root.ExecutionContext.RunOrigin
		pid := root.ExecutionContext.ProjectID
		target.Status = "unavailable"
		switch origin.Kind {
		case "conversation":
			session, found := sessions[origin.ID]
			project, exists := projects[pid]
			allowed := userID > 0 && (session.UserID == userID || repo.ProjectSharedAssistantSession(session))
			projectAllowed := pid == "" || exists && project.ArchivedAt == nil && workbenchProjectAllowsUser(project, userID, admin)
			if found && allowed && projectAllowed && session.ProjectID == pid && session.RunID == "" && !session.Shared {
				target = &domain.RunSourceTarget{Status: "available", Kind: origin.Kind, ID: session.ID, Title: session.Title, ProjectID: pid}
			}
		case "issue":
			issue, found := issueTargets[origin.ID]
			project, exists := projects[pid]
			if found && exists && project.ArchivedAt == nil && issue.ProjectID == pid && projectReadable(project) {
				key := fmt.Sprintf("%s-%d", project.Key, issue.Number)
				if issue.Source == "gongfeng" || issue.Source == "github" {
					key = fmt.Sprintf("#%d", issue.Number)
				} else if issue.Source == "tapd" && issue.ExternalRef != nil && strings.TrimSpace(issue.ExternalRef.ExternalID) != "" {
					key = issue.ExternalRef.ExternalID
				}
				target = &domain.RunSourceTarget{Status: "available", Kind: origin.Kind, ID: issue.ID, Title: issue.Title, ProjectID: pid, IssueKey: key}
			}
		case "direct":
			target = &domain.RunSourceTarget{Status: "available", Kind: "direct"}
		}
		runs[index].SourceTarget = target
		ctx := runs[index].ExecutionContext
		issue, found := issueTargets[ctx.IssueID]
		project, exists := projects[ctx.ProjectID]
		if target.Status == "available" && found && exists && project.ArchivedAt == nil &&
			issue.ProjectID == ctx.ProjectID && projectReadable(project) &&
			(target.Kind != "issue" || target.ID == issue.ID) {
			runs[index].IssueTarget = &domain.RunSourceTarget{Status: "available", Kind: "issue", ID: issue.ID, Title: issue.Title, ProjectID: issue.ProjectID}
		}
		runs[index].ConversationResults = conversationResults(runs[index])
	}
	return runs
}
