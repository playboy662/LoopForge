package httpapi

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// Shared identity comes from the stored record, never a caller's shared flag.
// Its source project is provenance and may already be archived or absent.
func (d deps) catalogStoredIdentity(kind, id string) (string, bool, bool) {
	switch kind {
	case "agents":
		v, ok := d.repo.Agent(id)
		return v.ProjectID, v.Shared, ok
	case "workflows":
		v, ok := d.repo.Workflow(id)
		return v.ProjectID, v.Shared, ok
	case "rules":
		v, ok := d.repo.Rule(id)
		return v.ProjectID, v.Shared, ok
	case "skills":
		v, ok := d.repo.Skill(id)
		return v.ProjectID, v.Shared, ok
	case "sandboxes":
		v, ok := d.repo.Sandbox(id)
		return v.ProjectID, v.Shared, ok
	}
	return "", false, false
}

func (d deps) catalogWriteIdentity(c *gin.Context, kind, id, project string, shared bool) (string, bool) {
	project = strings.TrimSpace(project)
	owner, storedShared, exists := d.catalogStoredIdentity(kind, id)
	if exists {
		if project != "" && project != owner {
			c.JSON(http.StatusConflict, gin.H{"error": "资产来源不能在编辑时更改"})
			return "", false
		}
		if storedShared {
			if !d.requirePlatformAdmin(c) {
				return "", false
			}
			return owner, true
		}
		if !d.requireAssetWriter(c, owner, owner == "") {
			return "", false
		}
		return owner, true
	}
	if shared {
		if !d.requirePlatformAdmin(c) {
			return "", false
		}
		return "", true
	}
	if !d.requireProjectWriter(c, project) {
		return "", false
	}
	return project, true
}
