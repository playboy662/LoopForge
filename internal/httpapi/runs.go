package httpapi

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/gitwork"
	"agentflow/internal/locale"
	"agentflow/internal/observability"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"

	"github.com/gin-gonic/gin"
)

type runsHandlers struct {
	*deps
	runnerControls     *runnerControlHub
	evalJobs           *runEvalHub
	terminals          runtime.TerminalPool
	assistant          *assistantHandlers
	workspaceFiles     runtime.WorkspaceRequestSlots
	workspacePreparing sync.Map // run ID -> current stage only, never an authorization or result
}

func (h *runsHandlers) analytics(c *gin.Context) {
	filter := domain.AnalyticsFilter{
		Origin:           c.Query("origin"),
		ProjectID:        c.Query("projectId"),
		WorkflowID:       c.Query("workflowId"),
		Scope:            strings.TrimSpace(c.Query("scope")),
		IncludeDashboard: c.Query("dashboard") == "1",
		UserID:           strings.TrimSpace(c.Query("userId")),
		IssueSource:      strings.TrimSpace(c.Query("issueSource")),
		RequirementsOnly: c.Query("requirementsOnly") == "1",
		Grain:            strings.TrimSpace(c.Query("grain")),
		TimeZone:         strings.TrimSpace(c.Query("tz")),
	}
	if raw := c.Query("from"); raw != "" {
		value, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			c.JSON(400, map[string]string{"error": "invalid from timestamp"})
			return
		}
		filter.From = value
	}
	if raw := c.Query("to"); raw != "" {
		value, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			c.JSON(400, map[string]string{"error": "invalid to timestamp"})
			return
		}
		filter.To = value
	}
	if filter.Origin != "" && filter.Origin != "all" && filter.Origin != "internal" && filter.Origin != "external" {
		c.JSON(400, gin.H{"error": "origin 必须为 all、internal 或 external"})
		return
	}
	if projectID := strings.TrimSpace(filter.ProjectID); projectID != "" {
		if !h.requireProjectReader(c, projectID) {
			return
		}
	} else {
		if allowedProjects, restricted := h.visibleProjectIDSet(c.Request); restricted {
			ids := make([]string, 0, len(allowedProjects))
			for id := range allowedProjects {
				ids = append(ids, id)
			}
			filter.ProjectIDs = ids
		}
		// Personal analytics without a projectId include the caller's own
		// project-less personal conversations and workspaces, while never
		// exposing another user's private project-less conversations.
		if filter.UserID != "" {
			if user, ok := h.requestUser(c.Request, true); ok && user.ID > 0 && filter.UserID == strconv.FormatInt(user.ID, 10) {
				filter.PersonalOwnerID = user.ID
			} else {
				filter.PersonalOwnerID = -1
			}
		}
	}
	if wfID := strings.TrimSpace(filter.WorkflowID); wfID != "" {
		if wf, ok := h.repo.Workflow(wfID); ok && !h.requireProjectReader(c, wf.ProjectID) {
			return
		}
	}
	snap := h.repo.Analytics(filter)
	if len(snap.DataErrors) > 0 {
		c.JSON(503, gin.H{"error": snap.DataErrors[0]})
		return
	}
	c.JSON(200, snap)
}

func (h *runsHandlers) workflowMetrics(c *gin.Context) {
	projectID := strings.TrimSpace(c.Query("projectId"))
	if projectID != "" && !h.requireProjectReader(c, projectID) {
		return
	}
	allowedProjects, restricted := h.visibleProjectIDSet(c.Request)
	filter := domain.AnalyticsFilter{ProjectID: projectID}
	if restricted && projectID == "" {
		filter.ProjectIDs = []string{}
		for id := range allowedProjects {
			filter.ProjectIDs = append(filter.ProjectIDs, id)
		}
	}
	metrics := h.repo.WorkflowMetricsFiltered(filter)
	if restricted {
		visible := make([]domain.WorkflowMetrics, 0, len(metrics))
		for _, m := range metrics {
			if wf, ok := h.repo.Workflow(m.WorkflowID); ok && !h.workflowVisible(wf, allowedProjects, true) {
				continue
			}
			visible = append(visible, m)
		}
		metrics = visible
	}
	c.JSON(200, metrics)
}

const (
	runListMaxLimit     = 200
	runListDefaultLimit = 50
)

type runListPage struct {
	Items   []domain.Run `json:"items"`
	Total   int          `json:"total"`
	Offset  int          `json:"offset"`
	Limit   int          `json:"limit"`
	HasMore bool         `json:"hasMore"`
}

func (h *runsHandlers) runs(c *gin.Context) {
	r := c.Request
	if r.Method == http.MethodGet {
		filter := domain.AnalyticsFilter{
			ProjectID:  strings.TrimSpace(c.Query("projectId")),
			WorkflowID: strings.TrimSpace(c.Query("workflowId")),
		}
		if c.Query("responsible") == "me" {
			user, ok := h.requestUser(r, true)
			if !ok {
				c.JSON(401, gin.H{"error": "请先登录"})
				return
			}
			filter.UserID = fmt.Sprint(user.ID)
		}
		if raw := strings.TrimSpace(c.Query("from")); raw != "" {
			value, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				c.JSON(400, gin.H{"error": "from 必须是 RFC3339 时间"})
				return
			}
			filter.From = value
		}
		if raw := strings.TrimSpace(c.Query("to")); raw != "" {
			value, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				c.JSON(400, gin.H{"error": "to 必须是 RFC3339 时间"})
				return
			}
			filter.To = value
		}
		statuses := map[string]bool{}
		for _, part := range strings.Split(c.Query("status"), ",") {
			if status := strings.ToLower(strings.TrimSpace(part)); status != "" {
				statuses[status] = true
			}
		}
		ids := map[string]bool{}
		for _, id := range assistantResultFields(c.Query("ids")) {
			ids[id] = true
		}
		_, paged := c.GetQuery("limit")
		limit, offset := 0, 0
		if paged {
			var err error
			limit, err = parseIssueListInt(c.Query("limit"), runListDefaultLimit)
			if err != nil {
				c.JSON(400, gin.H{"error": "limit 必须是整数"})
				return
			}
			if limit < 1 {
				limit = runListDefaultLimit
			}
			if limit > runListMaxLimit {
				limit = runListMaxLimit
			}
			if raw, exists := c.GetQuery("offset"); exists && strings.TrimSpace(raw) != "" {
				offset, err = parseIssueListInt(raw, 0)
				if err != nil || offset < 0 {
					c.JSON(400, gin.H{"error": "offset 必须是非负整数"})
					return
				}
			}
		}
		runs, err := h.repo.RunSummaryHeadersFor(filter, "")
		if err != nil {
			respond(c, err)
			return
		}
		readable := h.readableRuns(r, runs)
		visible := readable[:0]
		for _, run := range readable {
			if len(ids) > 0 && !ids[run.ID] {
				continue
			}
			if len(statuses) > 0 && !statuses[strings.ToLower(strings.TrimSpace(run.Status))] {
				continue
			}
			visible = append(visible, run)
		}
		total := len(visible)
		end := total
		if paged {
			offset = min(offset, total)
			end = min(offset+limit, total)
			visible = visible[offset:end]
		}
		visible, _, err = h.repo.HydrateRunSummaries(visible)
		if err != nil {
			respond(c, err)
			return
		}
		summaries := summariesForViewer(visible, h.isPlatformAdmin(c.Request), locale.Request(c.Request))
		summaries = h.sourceTargets(c, summaries)
		if summaries == nil {
			summaries = []domain.Run{}
		}
		if !paged {
			c.JSON(http.StatusOK, summaries)
			return
		}
		c.JSON(http.StatusOK, runListPage{Items: summaries, Total: total, Offset: offset, Limit: limit, HasMore: end < total})
		return
	}
	if r.Method == http.MethodPost {
		var req struct {
			WorkflowID    string                     `json:"workflowId"`
			Input         string                     `json:"input"`
			ProjectID     string                     `json:"projectId"`
			RepositoryID  *string                    `json:"repositoryId,omitempty"`
			KnowledgeRefs *[]domain.KnowledgeRef     `json:"knowledgeRefs,omitempty"`
			Draft         *domain.WorkflowDefinition `json:"draft,omitempty"`
		}
		if !decode(c, &req) {
			return
		}
		preflight := c.FullPath() == "/api/runs/preflight"
		if req.Draft != nil && !preflight {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请先保存草稿再发起运行"})
			return
		}
		req.ProjectID = strings.TrimSpace(req.ProjectID)
		req.WorkflowID = strings.TrimSpace(req.WorkflowID)
		var project domain.Project
		if req.ProjectID != "" {
			var ok bool
			project, ok = h.repo.Project(req.ProjectID)
			if !ok {
				respond(c, fmt.Errorf("project %q not found", req.ProjectID))
				return
			}
		}
		workflow, workflowFound := h.repo.Workflow(req.WorkflowID)
		workflowProject := ""
		if workflowFound && !workflow.Shared && !workflow.Generic {
			workflowProject = workflow.ProjectID
		}
		scope := scheduledAssetsFrom(r.Context())
		scopedWorkflow := scope.Version.ID != "" && scope.ProjectID == req.ProjectID && scope.hasReference("sop", req.WorkflowID)
		if scopedWorkflow {
			if _, err := h.repo.ResolveSharedScheduleCopies(scope.Version, scope.ProjectID, append([]domain.AssistantReference{}, scope.References...)); err != nil {
				respond(c, err)
				return
			}
			workflowProject = ""
		}
		if !h.requireProjectWriter(c, req.ProjectID, workflowProject) {
			return
		}
		executionContext := domain.TelemetryContext{ProjectID: req.ProjectID, ResponsibleUserID: project.OwnerID}
		if current, ok := h.requestUser(r, true); ok {
			executionContext.ResponsibleUserID = current.ID
			executionContext.WorkspaceRunID = dispatchConversationWorkspace(h.deps, r, current.ID, req.ProjectID)
		}
		if executionContext.ResponsibleUserID == 0 {
			c.JSON(http.StatusConflict, map[string]string{"error": "手动运行需要登录用户或已配置 Owner 的项目"})
			return
		}
		var runKnowledgeRefs *[]domain.KnowledgeRef
		if req.KnowledgeRefs != nil {
			if err := h.validateUserKnowledgeRefs(executionContext.ResponsibleUserID, *req.KnowledgeRefs); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			copied := make([]domain.KnowledgeRef, len(*req.KnowledgeRefs))
			copy(copied, *req.KnowledgeRefs)
			runKnowledgeRefs = &copied
		}
		var repositories []domain.RepositoryContext
		var repositoryID string
		if req.RepositoryID != nil {
			repositoryID = strings.TrimSpace(*req.RepositoryID)
		} else if workflow.Generic {
			repositoryID = strings.TrimSpace(project.DefaultRepositoryID)
		}
		if repositoryID != "" {
			repoDef, found := h.repo.Repository(repositoryID)
			if !found || req.ProjectID == "" || repoDef.ProjectID != req.ProjectID {
				c.JSON(http.StatusConflict, map[string]string{"error": "所选代码仓库在当前项目不可用，请重新选择", "code": "repository_required"})
				return
			}
			repositories = []domain.RepositoryContext{repositoryRunContext(repoDef)}
		}
		executionContext.KnowledgeRefs = runKnowledgeRefs
		if scopedWorkflow {
			executionContext.SharedScheduleID, executionContext.SharedScheduleVersion = scope.Version.ID, scope.Version.Version
			executionContext.ScheduleJobID = scope.JobID
		}
		if preflight {
			var check engine.SOPRunPreflight
			var err error
			if draft := req.Draft; draft != nil {
				if !h.authorizePreflightDraft(c, draft, req.WorkflowID, req.ProjectID, workflow, workflowFound) {
					return
				}
				check, err = h.engine.PreflightSOPDefinition(r.Context(), *draft, repositories, executionContext)
			} else {
				check, err = h.engine.PreflightSOPRun(r.Context(), req.WorkflowID, repositories, executionContext)
			}
			if err != nil {
				check.Blocker = err.Error()
			}
			c.Header("Cache-Control", "private, no-store")
			c.JSON(http.StatusOK, check)
			return
		}
		var originUserID int64
		if user, ok := h.requestUser(r, true); ok && user != nil {
			originUserID = user.ID
		}
		executionContext.RunOrigin = h.requestRunOrigin(r, originUserID, req.ProjectID, "direct", "")
		v, err := h.engine.StartWithRepositories(r.Context(), req.WorkflowID, req.Input, repositories, executionContext)
		if err != nil {
			if errors.Is(err, repo.ErrWorkspaceInUse) {
				respond(c, HTTPError{http.StatusConflict, err.Error()})
				return
			}
			respond(c, err)
			return
		}
		c.JSON(201, h.sourceTargets(c, []domain.Run{runForViewer(publicRun(v, false, locale.Request(c.Request)), h.isPlatformAdmin(c.Request))})[0])
		return
	}
}

func (h *runsHandlers) authorizePreflightDraft(c *gin.Context, draft *domain.WorkflowDefinition, workflowID, projectID string, stored domain.WorkflowDefinition, exists bool) bool {
	if workflowID == "" || draft.ID != workflowID || projectID == "" ||
		(!stored.Generic && (draft.ProjectID != projectID || (exists && stored.ProjectID != projectID))) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请选择草稿所属项目后检查运行条件"})
		return false
	}
	if stored.Generic && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "只有平台管理员可以检查内置模板的未保存草稿"})
		return false
	}
	draft.Generic, draft.Shared = stored.Generic, stored.Shared
	if draft.Generic {
		draft.ProjectID = stored.ProjectID
	}
	draft.Status = "draft"
	if exists {
		draft.Status = stored.Status
		draft.Disabled = stored.Disabled
	}
	if !draft.Generic {
		if err := h.repo.ValidateWorkflowAgentScopes(*draft); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return false
		}
	}
	if !draft.AutoSelectSandbox {
		profile, found := h.repo.Sandbox(draft.SandboxProfileID)
		if !found || !domain.CatalogVisible(profile.ProjectID, profile.Shared, projectID) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "所选运行沙箱在当前项目不可用，请重新选择"})
			return false
		}
	}
	if err := h.repo.ValidateWorkflowSharing(*draft); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return false
	}
	return true
}

func (h *runsHandlers) run(c *gin.Context) {
	id := c.Param("id")
	switch c.FullPath() {
	case "/api/runs/:id/approve", "/api/runs/:id/reject", "/api/runs/:id/retry", "/api/runs/:id/decline-retry", "/api/runs/:id/pause", "/api/runs/:id/resume", "/api/runs/:id/refresh-sop", "/api/runs/:id/pass":
		if h.rejectNonSOPControl(c, id) {
			return
		}
	}
	switch c.FullPath() {
	case "/api/runs/:id":
		if c.Request.Method == http.MethodGet {
			v, ok := h.repo.RunView(id)
			if !ok {
				c.JSON(404, map[string]string{"error": "run not found"})
				return
			}
			c.JSON(200, h.sourceTargets(c, []domain.Run{runForViewer(publicRun(v, false, locale.Request(c.Request)), h.isPlatformAdmin(c.Request))})[0])
			return
		}
		if err := h.engine.DeleteRun(id); err != nil {
			respond(c, err)
			return
		}
		c.JSON(200, map[string]string{"status": "deleted"})
	case "/api/runs/:id/telemetry":
		if !h.repo.RunExists(id) {
			c.JSON(404, map[string]string{"error": "run not found"})
			return
		}
		nodeID := strings.TrimSpace(c.Query("nodeId"))
		adapter := strings.TrimSpace(c.Query("adapter"))
		page, err := h.repo.QueryRunTelemetry(id, nodeID, adapter, parseQueryInt64(c.Request, "after"), parseQueryInt64(c.Request, "before"), c.Request.URL.Query().Has("after"), c.Request.URL.Query().Has("before"), parsePageLimit(c.Request))
		if err != nil {
			respond(c, err)
			return
		}
		events := make([]domain.TelemetryEvent, 0, len(page.Events))
		for _, event := range page.Events {
			safe := slimTelemetryEvent(event)
			if c.Query("expanded") == "true" {
				safe = expandedTelemetryEvent(event)
			}
			events = append(events, safe)
		}
		c.JSON(200, map[string]any{"runId": id, "sequence": page.Sequence, "events": events, "nextAfter": page.NextAfter, "nextBefore": page.NextBefore, "hasMore": page.HasMore})
	case "/api/runs/:id/logs":
		if !h.repo.RunExists(id) {
			c.JSON(404, map[string]string{"error": "run not found"})
			return
		}
		nodeID := strings.TrimSpace(c.Query("nodeId"))
		page, err := h.repo.QueryRunLogs(id, nodeID, parseQueryInt64(c.Request, "after"), parseQueryInt64(c.Request, "before"), c.Request.URL.Query().Has("after"), c.Request.URL.Query().Has("before"), parsePageLimit(c.Request))
		if err != nil {
			respond(c, err)
			return
		}
		logs := make([]domain.LogRecord, 0, len(page.Logs))
		for _, rec := range page.Logs {
			logs = append(logs, slimLogRecord(rec))
		}
		c.JSON(200, map[string]any{"runId": id, "sequence": page.Sequence, "logs": logs, "nextAfter": page.NextAfter, "nextBefore": page.NextBefore, "hasMore": page.HasMore})
	case "/api/runs/:id/logs.txt":
		if !h.repo.RunExists(id) {
			c.JSON(404, map[string]string{"error": "run not found"})
			return
		}
		nodeID := strings.TrimSpace(c.Query("nodeId"))
		recs, err := h.repo.DumpRunLogs(id, nodeID)
		if err != nil {
			respond(c, err)
			return
		}
		c.Header("Content-Type", "text/plain; charset=utf-8")
		c.Header("Content-Disposition", `attachment; filename="`+id+`-worker-logs.txt"`)
		c.Status(http.StatusOK)
		fmt.Fprintf(c.Writer, "# LoopForge worker logs\n# run=%s\n# nodes=%s\n# count=%d\n\n", id, logDumpNodeLabel(nodeID), len(recs))
		for _, rec := range recs {
			stamp := rec.Timestamp.Local().Format("15:04:05")
			node := rec.Context.NodeID
			if node == "" {
				node = "run"
			}
			fmt.Fprintf(c.Writer, "%s\t%s\t%s\n%s\n\n", stamp, node, rec.Stream, rec.Body)
		}
	case "/api/runs/:id/signals":
		var envelope domain.WorkerEnvelope
		if !decode(c, &envelope) {
			return
		}
		if err := h.engine.IngestWorkerEnvelope(id, envelope); err != nil {
			respond(c, err)
			return
		}
		c.JSON(202, map[string]bool{"accepted": true})
	case "/api/runs/:id/artifacts/:name":
		// Interactive result links remain bound to the current attempt and,
		// when selected by a result card, the still-valid review receipt.
		if c.Query("current") == "1" || c.Query("resultNode") != "" {
			run, found := h.repo.RunView(id)
			allowed := false
			if found {
				for _, file := range run.Artifacts {
					node := run.Nodes[file.NodeID]
					if file.ID == c.Param("name") && file.RunID == id && !file.Stale && node != nil && node.Status == "succeeded" && file.Attempt == node.Attempt {
						allowed = true
					}
				}
				if resultNode := c.Query("resultNode"); resultNode != "" {
					allowed = false
					run = h.sourceTargets(c, []domain.Run{run})[0]
					for _, result := range run.ConversationResults {
						if result.NodeID == resultNode {
							for _, file := range result.Artifacts {
								if file.ID == c.Param("name") {
									allowed = true
								}
							}
						}
					}
				}
			}
			if !allowed {
				c.JSON(http.StatusGone, gin.H{"error": "此结果已失效，请返回会话查看当前原件"})
				return
			}
		}
		artifact, body, err := h.repo.OpenArtifactContent(c.Request.Context(), id, c.Param("name"))
		if errors.Is(err, repo.ErrFileStorage) {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": repo.ErrFileStorage.Error()})
			return
		}
		if err != nil {
			c.JSON(404, map[string]string{"error": "artifact not found"})
			return
		}
		defer body.Close()
		if expected, restricted := c.Get("reviewArtifact"); restricted {
			a := expected.(domain.Artifact)
			if artifact.ID != a.ID || artifact.SHA256 != a.SHA256 || artifact.Attempt != a.Attempt || artifact.NodeID != a.NodeID || artifact.Path != a.Path {
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
		}
		fileName := artifactFileName(artifact)
		isHTML := isHTMLRunArtifact(artifact)
		c.Header("ETag", `"`+artifact.SHA256+`"`)
		if c.Query("download") == "1" {
			c.Header("Content-Security-Policy", "default-src 'none'")
			if cd := mime.FormatMediaType("attachment", map[string]string{"filename": fileName}); cd != "" {
				c.Header("Content-Disposition", cd)
			} else {
				c.Header("Content-Disposition", "attachment")
			}
			mediaType := artifact.MediaType
			if mediaType == "" || isHTML || strings.EqualFold(baseMediaType(mediaType), "image/svg+xml") {
				mediaType = "application/octet-stream"
			}
			c.DataFromReader(http.StatusOK, artifact.Size, mediaType, body, nil)
			return
		}
		mediaType := artifact.MediaType
		if isHTML {
			// HTML prototype deliverables execute in an opaque sandbox origin so scripts
			// can drive the interactive prototype without reaching platform cookies,
			// storage, or APIs.
			c.Header("Content-Security-Policy", "sandbox allow-scripts allow-forms; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: https:; font-src data: https:; connect-src 'none'; object-src 'none'; base-uri 'none'; frame-ancestors 'self'; form-action 'none'")
			c.Header("X-Frame-Options", "SAMEORIGIN")
			c.Header("Referrer-Policy", "no-referrer")
			c.Header("Cache-Control", "private, no-store")
			mediaType = "text/html; charset=utf-8"
		} else if strings.HasPrefix(mediaType, "text/") && !strings.Contains(mediaType, ";") {
			mediaType += "; charset=utf-8"
		}
		c.Header("Content-Disposition", fmt.Sprintf("inline; filename=%q", fileName))
		c.DataFromReader(http.StatusOK, artifact.Size, mediaType, body, nil)
	case "/api/runs/:id/approve":
		var req domain.HumanDecision
		if decode(c, &req) {
			if rejectBlockedIssueRun(h.deps, c, id) || !h.requireRunNodeApprover(c, id, req.NodeID) {
				return
			}
			expected := decisionExpectation(req.NodeID, req.Expected)
			if len(expected) > 0 {
				expected[0].Review = req.Review
			}
			respond(c, h.engine.ApproveBy(h.approvalActor(c), id, req.NodeID, req.Context, expected...))
		}
	case "/api/runs/:id/reject":
		var req domain.RejectRequest
		if decode(c, &req) {
			if rejectBlockedIssueRun(h.deps, c, id) || !h.requireRunNodeApprover(c, id, req.NodeID) {
				return
			}
			respond(c, h.engine.RejectBy(h.approvalActor(c), id, req, decisionExpectation(req.NodeID, req.Expected)...))
		}
	case "/api/runs/:id/retry":
		var req domain.HumanDecision
		if decode(c, &req) {
			if rejectBlockedIssueRun(h.deps, c, id) || !h.requireRunNodeApprover(c, id, req.NodeID) {
				return
			}
			expected := h.retryExpectation(c, req)
			run, err := h.repo.RunWithNodes(id)
			if err != nil || run.ID == "" {
				respond(c, repo.ErrRunDecisionStale)
				return
			}
			if err := engine.CheckRetryTarget(run, req.NodeID, expected); err != nil {
				respond(c, err)
				return
			}
			if run.Nodes[req.NodeID].AwaitingRetryDecision() {
				expected[0].RetryDecision = true
			} else if h.prepareRunActivationWorkspace(c, id) {
				return
			}
			respond(c, h.engine.RetryContext(c.Request.Context(), id, req.NodeID, req.Reason, req.Context, expected...))
		}
	case "/api/runs/:id/decline-retry":
		var req domain.HumanDecision
		if decode(c, &req) {
			if !h.requireRunNodeApprover(c, id, req.NodeID) {
				return
			}
			respond(c, h.engine.DeclineRetry(id, req.NodeID, h.retryExpectation(c, req)...))
		}
	case "/api/runs/:id/cancel":
		respond(c, h.engine.Cancel(id))
	case "/api/runs/:id/pause":
		respond(c, h.engine.Pause(id))
	case "/api/runs/:id/resume":
		var req domain.HumanDecision
		if decode(c, &req) {
			if rejectBlockedIssueRun(h.deps, c, id) {
				return
			}
			if h.prepareRunActivationWorkspace(c, id) {
				return
			}
			respond(c, h.engine.ResumePausedContext(c.Request.Context(), id, req.Context))
		}
	case "/api/runs/:id/refresh-sop":
		respond(c, h.engine.RefreshRunSOP(id))
	case "/api/runs/:id/pass":
		var req domain.HumanDecision
		if decode(c, &req) {
			if rejectBlockedIssueRun(h.deps, c, id) {
				return
			}
			respond(c, h.engine.Pass(id, req.NodeID, req.Context, decisionExpectation(req.NodeID, req.Expected)...))
		}
	default:
		c.Status(http.StatusNotFound)
	}
}

// artifactFileName names a downloaded deliverable after the file it came from,
// so a binary artifact keeps its extension instead of becoming a .txt file.
func artifactFileName(artifact domain.Artifact) string {
	if base := path.Base(artifact.Path); path.Ext(base) != "" && base != "." && base != "/" {
		return base
	}
	return artifact.Name + artifactExtension(artifact.MediaType)
}

func baseMediaType(mediaType string) string {
	return strings.ToLower(strings.TrimSpace(strings.Split(mediaType, ";")[0]))
}

func isHTMLRunArtifact(artifact domain.Artifact) bool {
	if baseMediaType(artifact.MediaType) == "text/html" {
		return true
	}
	ext := strings.ToLower(path.Ext(strings.TrimSpace(artifact.Path)))
	if ext == ".html" || ext == ".htm" {
		return true
	}
	nameExt := strings.ToLower(path.Ext(strings.TrimSpace(artifact.Name)))
	return nameExt == ".html" || nameExt == ".htm"
}

func artifactExtension(mediaType string) string {
	switch baseMediaType(mediaType) {
	case "text/markdown":
		return ".md"
	case "application/json":
		return ".json"
	case "text/html":
		return ".html"
	case "image/svg+xml":
		return ".svg"
	default:
		return ".txt"
	}
}

func runSummaries(runs []domain.Run, languages ...locale.Language) []domain.Run {
	for i := range runs {
		runs[i] = publicRun(runs[i], true, languages...)
	}
	return runs
}

func publicRun(run domain.Run, summary bool, languages ...locale.Language) domain.Run {
	lang := locale.Language(run.ExecutionContext.Language)
	if len(languages) > 0 {
		lang = languages[0]
	}
	run.WorkflowSnapshot = run.WorkflowSnapshot.LocalizedTemplate(lang)
	run.MarkStaleArtifacts()
	if run.ArtifactCount == 0 {
		run.ArtifactCount = len(run.Artifacts)
	}
	if run.Timing == nil {
		timing := domain.ComputeRunTiming(run, run.Events, time.Now().UTC())
		run.Timing = &timing
	}
	if summary {
		run.Artifacts = nil
	}
	run.Artifacts = append([]domain.Artifact(nil), run.Artifacts...)
	for i := range run.Artifacts {
		run.Artifacts[i].Content = ""
	}
	// Runs keep the stored clone URL so a repository saved with credentials
	// before they were rejected still clones; readers never see them.
	run.Repository = domain.PublicRepositoryContext(run.Repository)
	run.Repositories = append([]domain.RepositoryContext(nil), run.Repositories...)
	for i := range run.Repositories {
		run.Repositories[i] = domain.PublicRepositoryContext(run.Repositories[i])
	}
	run.Input = gitwork.Redact(run.Input)
	newNodes := make(map[string]*domain.NodeRun, len(run.Nodes))
	for k, n := range run.Nodes {
		if n == nil {
			newNodes[k] = nil
			continue
		}
		cp := *n
		cp.FailureKind = n.RecoveryKind()
		cp.RecoveryState = n.EffectiveRecoveryState()
		cp.Error = gitwork.Redact(cp.Error)
		if summary {
			cp.Output = ""
			cp.OutputTail = ""
			cp.Error = clipRunText(cp.Error, 160)
			cp.Feedback = ""
			cp.Activity = ""
			if n.AwaitingRetryDecision() {
				cp.Activity, _ = n.RecoverySummary()
			}
		} else {
			cp.Output = clipRunText(n.Output, domain.RunOutputPreviewChars)
			if cp.Status != "failed" {
				cp.OutputTail = ""
			} else if cp.OutputTail == "" && cp.Output != n.Output {
				// SSE can supply the whole output instead of the SQL projection.
				start := len(n.Output)
				for i := 0; i < domain.RunFailureTailChars && start > 0; i++ {
					_, size := utf8.DecodeLastRuneInString(n.Output[:start])
					start -= size
				}
				cp.OutputTail = n.Output[start:]
			}
			cp.Error = clipRunText(cp.Error, 1200)
			cp.Feedback = clipRunText(cp.Feedback, 800)
			cp.Activity = clipRunText(cp.Activity, 300)
		}
		newNodes[k] = &cp
	}
	domain.AttachWaitingApprovers(newNodes, run.WorkflowSnapshot)
	run.Nodes = newNodes
	if summary {
		run.Telemetry = nil
		run.Events = nil
		run.Logs = nil
		run.WorkflowSnapshot = domain.WorkflowDefinition{ID: run.WorkflowSnapshot.ID, Name: run.WorkflowSnapshot.Name, CollaborationMode: run.WorkflowSnapshot.CollaborationMode}
		run.Input = clipRunText(run.Input, 500)
		return run
	}
	run.WorkflowSnapshot = slimWorkflowSnapshot(run.WorkflowSnapshot)
	run.Telemetry = nil
	run.Logs = nil
	if len(run.Events) > 80 {
		run.Events = append([]domain.RunEvent(nil), run.Events[len(run.Events)-80:]...)
	}
	return run
}

// publicLiveRun keeps finished-node output, artifact metadata and admission
// decisions in SSE. Logs and telemetry arrive as deltas.
func publicLiveRun(run domain.Run) domain.Run {
	// A published snapshot can include the full event history. Read admission
	// events from it before the detail view's history cap is applied.
	events := run.Events
	run = publicRun(run, false)
	if run.WorkflowSnapshot.CollaborationMode != "group" {
		run.Events = nil
		for _, event := range events {
			if event.Type == domain.RunEventSandboxSelected {
				run.Events = []domain.RunEvent{event}
				break
			}
		}
		if run.FailedBeforeAutoAssignment() {
			for i := len(events) - 1; i >= 0; i-- {
				if events[i].Type == domain.RunEventFailed {
					run.Events = append(run.Events, events[i])
					break
				}
			}
		}
	}
	run.Input = clipRunText(run.Input, 500)
	return run
}

func parseQueryInt64(r *http.Request, key string) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get(key), 10, 64)
	return n
}

func parsePageLimit(r *http.Request) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	return n
}

func slimWorkflowSnapshot(wf domain.WorkflowDefinition) domain.WorkflowDefinition {
	nodes := make([]domain.WorkflowNode, len(wf.Nodes))
	for i, n := range wf.Nodes {
		n.Script = ""
		n.Command = ""
		nodes[i] = n
	}
	wf.Nodes = nodes
	if wf.SOPCheckpoint != nil {
		cp := *wf.SOPCheckpoint
		cp.Workflow = slimWorkflowSnapshot(cp.Workflow)
		cp.Nodes = nil
		wf.SOPCheckpoint = &cp
	}
	for i := range wf.GroupHistory {
		wf.GroupHistory[i].Node.Script = ""
		wf.GroupHistory[i].Node.Command = ""
		wf.GroupHistory[i].State.Output = clipRunText(wf.GroupHistory[i].State.Output, 2500)
	}
	wf.Description = clipRunText(wf.Description, 200)
	return wf
}

func expandedTelemetryEvent(event domain.TelemetryEvent) domain.TelemetryEvent {
	safe := slimTelemetryEvent(event)
	safe.Message = clipRunText(event.Message, 64<<10)
	// The conversation needs the normalized tool identity, not raw provider
	// attributes.
	safe.Tool = event.Tool
	return safe
}

func slimTelemetryEvent(e domain.TelemetryEvent) domain.TelemetryEvent {
	e.Message = clipRunText(e.Message, 800)
	if observability.MatchAdapter(e, "hooks") {
		safe := map[string]any{}
		for _, key := range []string{"hook", "hookId", "hookName", "tool", "executionPhase", "matcher", "language", "durationMs", "exitCode", "stdout", "stderr"} {
			if value, ok := e.Attributes[key]; ok {
				safe[key] = value
			}
		}
		e.Attributes = safe
		e.Source = domain.TelemetrySource{Layer: e.Source.Layer, Adapter: e.Source.Adapter, Provider: e.Source.Provider, Protocol: e.Source.Protocol}
	} else if e.Name == "knowledge.call" {
		safe := map[string]any{}
		for _, key := range []string{"knowledgeReadId", "attempt", "query", "targets", "hits", "origin"} {
			if value, ok := e.Attributes[key]; ok {
				safe[key] = value
			}
		}
		e.Attributes = safe
		e.Source = domain.TelemetrySource{Adapter: e.Source.Adapter, Protocol: e.Source.Protocol}
	} else if e.Category == "artifact" && e.Name == "artifact.published" {
		safe := map[string]any{}
		for _, key := range []string{"artifactId", "path", "mediaType", "size"} {
			if value, ok := e.Attributes[key]; ok {
				safe[key] = value
			}
		}
		e.Attributes = safe
		e.Source = domain.TelemetrySource{Adapter: e.Source.Adapter, Protocol: e.Source.Protocol}
	} else {
		e.Attributes = nil
		e.Source = domain.TelemetrySource{Adapter: e.Source.Adapter, Protocol: e.Source.Protocol}
	}
	e.Metrics = nil
	e.Tool = nil
	e.ModelOperation = nil
	e.SpecVersion = ""
	e.Context = domain.TelemetryContext{NodeID: e.Context.NodeID, RunID: e.Context.RunID, Attempt: e.Context.Attempt}
	return e
}

func slimLogRecord(l domain.LogRecord) domain.LogRecord {
	l.Body = clipRunText(l.Body, 2000)
	l.SpecVersion = ""
	return l
}

func logDumpNodeLabel(nodeID string) string {
	if strings.TrimSpace(nodeID) == "" {
		return "all"
	}
	return nodeID
}

func clipRunText(value string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= n {
		return value
	}
	clipped := string(runes[:n])
	if openIdx := strings.LastIndex(clipped, "[[knowledge:"); openIdx >= 0 {
		if !strings.Contains(clipped[openIdx:], "]]") {
			clipped = strings.TrimRight(clipped[:openIdx], " \t")
		}
	}
	return clipped + "…"
}

func (h *runsHandlers) retryExpectation(c *gin.Context, req domain.HumanDecision) []engine.NodeExpectation {
	expected := decisionExpectation(req.NodeID, req.Expected)
	if len(expected) > 0 {
		expected[0].RetryDecision = req.Expected.RetryDecision
	}
	if len(expected) == 0 || !authRequired() {
		return expected
	}
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		return expected
	} // Existing authenticated service-token policy.
	expected[0].VerifyRetry = func(tx *repo.Store, run domain.Run) bool {
		d := deps{repo: tx}
		actor, found := tx.User(user.ID)
		if !found || actor.Disabled() || (run.IsPersonalWorkspace() && actor.ID != run.ExecutionContext.ResponsibleUserID) {
			return false
		}
		issue, _ := tx.Issue(run.ExecutionContext.IssueID)
		projectID := domain.RunProjectID(run, issue.ProjectID)
		if projectID == "" && !d.canReadRun(c.Request, run) {
			return false
		}
		return d.speakerProjectWriter(projectID, actor, actor.ID) && d.nodeApproverAllowed(run, req.NodeID, actor.ID, actor.LoginName)
	}
	return expected
}

func (h *runsHandlers) gateActorID(c *gin.Context) int64 {
	if user, ok := h.requestUser(c.Request, true); ok && user != nil {
		return user.ID
	}
	return 0
}

func decisionExpectation(nodeID string, expected *domain.NodeDecisionExpectation) []engine.NodeExpectation {
	if expected == nil {
		return nil
	}
	return []engine.NodeExpectation{{NodeID: nodeID, Status: expected.Status, Attempt: expected.Attempt, ReworkCount: expected.ReworkCount}}
}

func (h *runsHandlers) approvalActor(c *gin.Context) int64 {
	if user, ok := h.requestUser(c.Request, true); ok {
		return user.ID
	}
	return 0
}

// Expose only the current receipt and its matching file metadata.
func reviewMaterials(run domain.Run, gate domain.WorkflowNode, project domain.Project, uid int64) (*domain.NodeRun, []domain.Artifact) {
	n, source := run.Nodes[gate.ID], run.Nodes[gate.ReviewSource]
	if gate.ReviewSource == "" || run.IsWorkspace() || run.ExecutionContext.IsEvolutionReplay() || !run.AcceptsApproval() || n == nil || n.Status != "waiting_approval" ||
		project.ArchivedAt != nil || !project.HasWritableMember(uid) || !run.WorkflowSnapshot.ApprovalNodeApprovers(gate.ID).Allows(uid, project, run.ExecutionContext.ResponsibleUserID) ||
		source == nil || source.Status != "succeeded" || source.ReviewBatch == nil || source.ReviewBatch.Accepted {
		return nil, nil
	}
	batch := source.ReviewBatch
	if batch.Kind == "workflow-originals" {
		files := engine.ConfiguredReviewFiles(run, gate.ID)
		if len(files) == 0 {
			return nil, nil
		}
		return &domain.NodeRun{NodeID: gate.ReviewSource, Status: source.Status, Attempt: source.Attempt, ReviewBatch: batch}, files
	}
	return nil, nil
}

func (d deps) allowReviewFile(c *gin.Context, id string) bool {
	user, ok := d.requestUser(c.Request, true)
	if !ok {
		return false
	}
	run, ok := d.repo.RunView(id)
	if !ok {
		return false
	}
	project := d.runProject(run)
	for _, gate := range run.WorkflowSnapshot.Nodes {
		_, files := reviewMaterials(run, gate, project, user.ID)
		for _, a := range files {
			if a.ID == c.Param("name") {
				c.Set("reviewArtifact", a)
				return true
			}
		}
	}
	return false
}

// Keep the display contract usable without exposing the producer's executable
// definition. Call only after reviewMaterials authorizes the frozen receipt.
func addReviewDisplayContract(public *domain.WorkflowDefinition, frozen domain.WorkflowDefinition, gateID string) bool {
	var gate domain.WorkflowNode
	for _, node := range frozen.Nodes {
		if node.ID == gateID {
			gate = node
			break
		}
	}
	outputs, err := domain.ReviewDocumentOutputs(frozen, gate)
	if err != nil {
		return false
	}
	if len(outputs) == 0 {
		return true
	}
	// A shortest dependency path is sufficient to prove each selected producer
	// is upstream. Conditions, scripts and unrelated branches remain private.
	next := map[string]string{gateID: ""}
	queue := []string{gateID}
	for i := 0; i < len(queue); i++ {
		for _, edge := range frozen.Edges {
			if _, seen := next[edge.Source]; edge.Target == queue[i] && !seen {
				next[edge.Source] = edge.Target
				queue = append(queue, edge.Source)
			}
		}
	}
	selected := map[string][]domain.ArtifactContract{}
	wanted := []string{gate.ReviewSource}
	for i, ref := range gate.ReviewDocuments {
		selected[ref.NodeID] = append(selected[ref.NodeID], outputs[i])
		wanted = append(wanted, ref.NodeID)
	}
	seen := map[string]bool{}
	for _, producer := range wanted {
		for id := producer; id != gateID; id = next[id] {
			target, ok := next[id]
			if !ok || target == "" {
				return false
			}
			if !seen[id] {
				public.Edges = append(public.Edges, domain.WorkflowEdge{Source: id, Target: target})
				seen[id] = true
			}
		}
	}
	for i := range public.Nodes {
		node := &public.Nodes[i]
		if node.ID == gateID {
			node.ReviewDocuments = append([]domain.WorkflowArtifactRef(nil), gate.ReviewDocuments...)
		}
		node.ArtifactOutputs = selected[node.ID]
	}
	return true
}

// A designated reviewer receives only the gate and its current review materials.
func (h *runsHandlers) pendingApprovals(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok || user.ID <= 0 {
		c.AbortWithStatus(401)
		return
	}
	out := []domain.Run{}
	projects := map[string]domain.Project{}
	for _, p := range h.repo.Projects() {
		if p.ArchivedAt == nil && p.HasWritableMember(user.ID) {
			projects[p.ID] = p
		}
	}
	if len(projects) == 0 || h.isPlatformAdmin(c.Request) {
		c.JSON(200, out)
		return
	}
	runs, err := h.repo.WaitingApprovalRuns()
	if err != nil {
		respond(c, err)
		return
	}
	for _, run := range runs {
		ec := run.ExecutionContext
		pid := ec.ProjectID
		if pid == "" && ec.IssueID != "" {
			issue, _ := h.repo.Issue(ec.IssueID)
			pid = issue.ProjectID
		}
		project, ok := projects[pid]
		if !ok || run.IsWorkspace() || !run.AcceptsApproval() || project.OwnerID == user.ID || ec.ResponsibleUserID == user.ID || ec.IsEvolutionReplay() {
			continue
		}
		for id, n := range run.Nodes {
			approvers := run.WorkflowSnapshot.ApprovalNodeApprovers(id)
			if n == nil || n.Status != "waiting_approval" || !approvers.Allows(user.ID, project, ec.ResponsibleUserID) {
				continue
			}
			wf := domain.WorkflowDefinition{ID: run.WorkflowID, Name: run.WorkflowSnapshot.Name}
			for _, step := range run.WorkflowSnapshot.Nodes {
				def := domain.WorkflowNode{ID: step.ID, Name: step.Name, Type: step.Type}
				if step.ID == id {
					def.ReviewSource = step.ReviewSource
					def.TaskPrompt = step.TaskPrompt
					def.RejectTo = step.RejectTo
					def.Approvers = approvers
				}
				wf.Nodes = append(wf.Nodes, def)
			}
			item := domain.Run{ID: run.ID, WorkflowID: run.WorkflowID, Status: run.Status, CreatedAt: run.CreatedAt, UpdatedAt: run.UpdatedAt,
				ExecutionContext: domain.TelemetryContext{ProjectID: pid, IssueID: ec.IssueID, ResponsibleUserID: ec.ResponsibleUserID},
				WorkflowSnapshot: wf, Nodes: map[string]*domain.NodeRun{id: {NodeID: id, Status: n.Status, Attempt: n.Attempt, ReworkCount: n.ReworkCount, StartedAt: n.StartedAt, Approvers: approvers}}}
			for _, gate := range wf.Nodes {
				if gate.ID != id || gate.ReviewSource == "" {
					continue
				}
				if full, ok := h.repo.RunView(run.ID); ok && full.UpdatedAt.Equal(run.UpdatedAt) {
					if source, files := reviewMaterials(full, gate, project, user.ID); source != nil {
						if !addReviewDisplayContract(&item.WorkflowSnapshot, full.WorkflowSnapshot, gate.ID) {
							continue
						}
						item.Nodes[gate.ReviewSource] = source
						item.Artifacts = files
						if source.ReviewBatch.Kind == "workflow-originals" {
							for _, a := range files {
								if item.Nodes[a.NodeID] == nil {
									item.Nodes[a.NodeID] = &domain.NodeRun{NodeID: a.NodeID, Status: "succeeded", Attempt: a.Attempt}
								}
							}
							for _, definition := range full.WorkflowSnapshot.Nodes {
								if definition.ID != gate.ID {
									continue
								}
								for _, ref := range definition.ReviewDocuments {
									if nr := full.Nodes[ref.NodeID]; nr != nil && item.Nodes[ref.NodeID] == nil {
										item.Nodes[ref.NodeID] = &domain.NodeRun{NodeID: ref.NodeID, Status: nr.Status, Attempt: nr.Attempt}
									}
								}
							}
						}
						item.ExecutionContext.ParentRunID = ec.ParentRunID
					}
				}
			}
			out = append(out, item)
			break
		}
	}
	c.JSON(200, out)
}

func (h *runsHandlers) approvalHistory(c *gin.Context) {
	actor := h.approvalActor(c)
	if actor <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录"})
		return
	}
	allowed, restricted := h.visibleProjectIDSet(c.Request)
	entries, err := h.repo.ApprovalHistory(actor, allowed, restricted)
	if err != nil {
		respond(c, err)
		return
	}
	c.JSON(http.StatusOK, entries)
}

// Apply only to the detached public representation. Keep the stored node and
// its decision intact so retries and administrator diagnostics are unchanged.
func runForViewer(run domain.Run, admin bool) domain.Run {
	if admin {
		return run
	}
	for _, n := range run.Nodes {
		if n == nil || n.Status != "failed" && !(n.Status == "waiting_approval" && n.EffectiveRecoveryState() != domain.RunRecoveryNone) {
			continue
		}
		reason := "此步骤未能完成，请检查输入或联系项目负责人。"
		if n.GateResult != nil && n.GateResult.Decision == "fail" {
			reason = "交付内容未通过验收，请补齐后再重试。"
		} else if strings.Contains(strings.ToLower(n.Error), "timeout") || strings.Contains(n.Error, "超时") {
			reason = "执行超时，请稍后重试。"
		}
		if n.AwaitingRetryDecision() {
			reason, _ = n.RecoverySummary()
		}
		n.Error = reason
		n.SandboxID, n.Provider, n.Model, n.SkipReason, n.RouteDecision, n.KnowledgeReads = "", "", "", "", nil, nil
		n.Output, n.OutputTail, n.Feedback, n.Activity, n.SessionID, n.ResumeSessionID, n.UsageSessionID = "", "", "", "", "", "", ""
		if n.AwaitingRetryDecision() {
			n.Activity = reason
		}
		if n.GateResult != nil {
			n.GateResult = &domain.GateResult{Decision: n.GateResult.Decision, Reason: reason}
		}
	}
	run.Events = append([]domain.RunEvent(nil), run.Events...)
	for i, e := range run.Events {
		if node := run.Nodes[e.NodeID]; e.Type == "node.failed" || e.Type == "run.failed" || (node != nil && node.Status == "failed") {
			run.Events[i].Message = "执行未完成，请查看步骤状态。"
		}
	}
	return run
}

func summariesForViewer(runs []domain.Run, admin bool, lang locale.Language) []domain.Run {
	runs = runSummaries(runs, lang)
	for i := range runs {
		runs[i] = runForViewer(runs[i], admin)
	}
	return runs
}
