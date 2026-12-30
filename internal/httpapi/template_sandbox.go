package httpapi

import (
	"net/http"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

// templateSandbox manages only a stored template's own disabled recipe. It is
// separate from the physical project/shared sandbox catalog and its execution.
func (h *catalogHandlers) templateSandbox(c *gin.Context) {
	if !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "只有平台管理员可以编辑模板沙箱配方"})
		return
	}
	if !h.requirePlatformAdmin(c) {
		return
	}
	id := c.Param("id")
	if c.Request.Method == http.MethodGet {
		template, ok := h.repo.GenericTemplateByWorkflow(id)
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "generic template not found"})
			return
		}
		var profile *domain.SandboxProfile
		for _, p := range template.Sandboxes {
			if p.ID == template.Workflow.SandboxProfileID {
				profile = &p
				break
			}
		}
		c.JSON(http.StatusOK, gin.H{"revision": template.Workflow.Revision, "sandbox": profile})
		return
	}
	var request struct {
		Revision int                   `json:"revision"`
		Sandbox  domain.SandboxProfile `json:"sandbox"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	workflow, err := h.repo.SaveGenericTemplateSandbox(id, request.Revision, request.Sandbox)
	if err != nil {
		respondWorkflowSaveError(c, err)
		return
	}
	c.JSON(http.StatusOK, workflow)
}
