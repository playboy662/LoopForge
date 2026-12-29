package httpapi

import (
	"net/http"
	"strings"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

func (h *catalogHandlers) copyCatalog(c *gin.Context) {
	var request repo.CatalogCopyRequest
	if !decode(c, &request) {
		return
	}
	h.copyCatalogRequest(c, request, false)
}

func (h *catalogHandlers) copySingleCatalog(c *gin.Context, kind, source string) {
	var request struct{ ID, Name, ProjectID string }
	if !decode(c, &request) {
		return
	}
	if request.ID == "" || strings.TrimSpace(request.Name) == "" {
		c.JSON(400, gin.H{"error": "id and name are required"})
		return
	}
	if err := domain.ValidateResourceID(request.ID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	h.copyCatalogRequest(c, repo.CatalogCopyRequest{ProjectID: request.ProjectID, RequestID: "single-" + request.ID, Items: []repo.CatalogCopyItem{{Kind: kind, ID: source, TargetID: request.ID, Name: request.Name}}}, true)
}

func (h *catalogHandlers) copyCatalogRequest(c *gin.Context, request repo.CatalogCopyRequest, single bool) {
	request.ProjectID = strings.TrimSpace(request.ProjectID)
	if request.ProjectID == "" {
		c.JSON(400, gin.H{"error": "请选择目标项目"})
		return
	}
	if !h.requireProjectWriter(c, request.ProjectID) {
		return
	}
	allowed, restricted := h.visibleProjectIDSet(c.Request)
	result, err := h.repo.CopyCatalog(request, func(project string, shared bool) bool {
		return !restricted || shared || allowed[project]
	})
	if err != nil {
		if app, ok := apperr.As(err); ok {
			_ = app
			respond(c, err)
		} else {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		}
		return
	}
	if single && len(result.Items) == 1 {
		id := result.Items[0].TargetID
		if result.Items[0].Kind == "agents" {
			v, _ := h.repo.Agent(id)
			c.JSON(http.StatusCreated, v)
		} else {
			v, _ := h.repo.Workflow(id)
			c.JSON(http.StatusCreated, v)
		}
		return
	}
	c.JSON(http.StatusCreated, result)
}
