package httpapi

import (
	"context"
	"errors"
	"log"
	"reflect"
	"sync/atomic"
	"time"

	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"github.com/gin-gonic/gin"
)

// withPreparedWorkspace prepares before any run-row editor transaction. Shell
// progress events update the run and must never nest inside that row lock.
func (h *runsHandlers) withPreparedWorkspace(c *gin.Context, runID string, fn func(runtime.WorkspacePreparationStatus) error) error {
	ctx := c.Request.Context()
	// Only low-cardinality phase names and durations may enter the log.
	phase, _ := c.Get("workspacePreparationPhase")
	mark := func(stage string) func() {
		if ptr, ok := phase.(*atomic.Value); ok {
			ptr.Store(stage)
		}
		started := time.Now()
		return func() {
			log.Printf("workspace_preparation stage=%s elapsed_ms=%d", stage, time.Since(started).Milliseconds())
		}
	}
	token := engine.ConversationWorkspaceToken(ctx, runID)
	if token == "" {
		var err error
		done := mark("lease")
		token, err = h.engine.BeginConversationWorkspaceUse(runID)
		done()
		if err != nil {
			return err
		}
		defer func() {
			saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			defer mark("checkpoint")()
			_ = h.engine.EndConversationWorkspaceUse(saveCtx, runID, token)
		}()
	}
	originalRequest := c.Request
	defer func() { c.Request = originalRequest }()
	ctx = engine.WithConversationWorkspaceToken(ctx, token, runID)
	c.Request = c.Request.WithContext(ctx)
	done := mark("restore")
	_, err := h.engine.PrepareConversationWorkspace(ctx, runID, token)
	done()
	if err != nil {
		return err
	}
	done = mark("environment")
	state, err := h.engine.EnsureWorkspaceReady(ctx, runID)
	done()
	if err != nil {
		return err
	}
	return fn(state)
}

func (h *runsHandlers) workspacePreparation(c *gin.Context) {
	run, exists := h.repo.RunState(c.Param("id"))
	if !exists {
		c.JSON(404, gin.H{"error": "运行不存在"})
		return
	}
	if c.Request.Method == "GET" {
		if _, ok := h.projectRunUser(c, run.ExecutionContext.ProjectID); !ok {
			return
		}
		if phase, ok := h.workspacePreparing.Load(run.ID); ok {
			c.JSON(200, gin.H{"status": "preparing", "phase": phase.(*atomic.Value).Load(), "steps": []any{}})
			return
		}
		state, err := h.engine.WorkspacePreparationStatus(c.Request.Context(), run.ID)
		if err != nil {
			c.JSON(409, gin.H{"status": "unprepared", "error": err.Error(), "steps": []any{}})
			return
		}
		c.JSON(200, runtime.PublicWorkspacePreparationStatus(state))
		return
	}
	run, actor, ok := h.workspaceEditActor(c)
	if !ok {
		return
	}
	// A competing editor must re-read status under its own authorization.
	// The engine lease still fences other processes and terminal operations.
	phase := new(atomic.Value)
	phase.Store("lease")
	if _, busy := h.workspacePreparing.LoadOrStore(run.ID, phase); busy {
		c.Header("Retry-After", "2")
		c.JSON(409, gin.H{"status": "busy", "code": "workspace_busy", "retryAfterMs": 2000, "steps": []any{}})
		return
	}
	defer h.workspacePreparing.Delete(run.ID)
	c.Set("workspacePreparationPhase", phase)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Minute)
	defer cancel()
	c.Request = c.Request.WithContext(ctx)
	var state runtime.WorkspacePreparationStatus
	err := h.withPreparedWorkspace(c, run.ID, func(prepared runtime.WorkspacePreparationStatus) error { state = prepared; return nil })
	// Revalidate after a potentially long restore. A prior editor's successful
	// response cannot stand in for this caller's current permissions or revision.
	current, currentActor, ok := h.workspaceEditActor(c)
	if !ok {
		return
	}
	if actor != currentActor || current.ExecutionContext.ProjectID != run.ExecutionContext.ProjectID ||
		!reflect.DeepEqual(run.RepositoryContexts(), current.RepositoryContexts()) ||
		!reflect.DeepEqual(run.WorkflowSnapshot, current.WorkflowSnapshot) {
		c.JSON(409, gin.H{"status": "unprepared", "error": "工作区配置已更新，请重新检查", "steps": []any{}})
		return
	}
	if err != nil {
		if errors.Is(err, repo.ErrWorkspaceInUse) {
			c.Header("Retry-After", "2")
			c.JSON(409, gin.H{"status": "busy", "code": "workspace_busy", "retryAfterMs": 2000, "error": "工作区正在使用或保存，稍后自动重试", "steps": []any{}})
			return
		}
		state, _ = h.engine.WorkspacePreparationStatus(c.Request.Context(), run.ID)
		state.Status = "failed"
		state.Error = err.Error()
		c.JSON(409, runtime.PublicWorkspacePreparationStatus(state))
		return
	}
	c.JSON(200, runtime.PublicWorkspacePreparationStatus(state))
}
