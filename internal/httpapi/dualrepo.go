package httpapi

import "github.com/gin-gonic/gin"

// installDualRepo is explicit and administrator-only. The request carries no
// definitions or credentials; the reviewed package ships with this release.
func (h *catalogHandlers) installDualRepo(c *gin.Context) {
	if !h.isPlatformAdmin(c.Request) {
		c.JSON(403, gin.H{"error": "只有平台管理员可以安装内置模板"})
		return
	}
	if !h.requirePlatformAdmin(c) {
		return
	}
	installed, err := h.repo.InstallDualRepoTemplates()
	if err != nil {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	c.JSON(200, gin.H{"installed": installed})
}
