package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// Only the owner can expose an ordinary conversation to current project
// members. Project membership and LOOP-run permissions are unchanged.
func (h *assistantHandlers) sessionSharing(c *gin.Context) {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	session, ok := h.repo.AssistantSessionMetadata(c.Param("id"))
	if !ok || user.ID <= 0 || session.UserID != user.ID {
		c.JSON(http.StatusForbidden, gin.H{"error": "只有会话所有者可以设置共享"})
		return
	}
	var body struct {
		ProjectShared *bool `json:"projectShared"`
	}
	if !decode(c, &body) {
		return
	}
	if body.ProjectShared == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请指定共享状态"})
		return
	}
	if *body.ProjectShared && !h.workbenchProjectAllowed(c, session.ProjectID, user.ID) {
		c.JSON(http.StatusForbidden, gin.H{"error": "无权共享到此项目"})
		return
	}
	saved, err := h.repo.SetAssistantSessionSharing(user.ID, session.ID, session.ProjectID, *body.ProjectShared)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	if !saved.ProjectShared {
		if generation, found := h.currentGeneration(user.ID, session.ID); found {
			if generation.Status == "running" && generation.ActorID != user.ID {
				_ = h.repo.CancelAssistantGeneration(user.ID, session.ID, generation.ID)
			}
			if value, live := assistantLiveGenerations.Load(generation.ID); live {
				active := value.(*assistantLiveGeneration)
				if generation.ActorID != user.ID && active.cancel != nil {
					active.cancel()
				}
				active.publish()
			}
		}
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"id": saved.ID, "projectShared": saved.ProjectShared})
}
