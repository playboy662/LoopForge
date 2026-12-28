package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

func (h *platformSettingsHandlers) fileStorage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ctx := c.Request.Context()
	var view repo.FileStorageView
	var err error
	if c.Request.Method == http.MethodGet {
		if !h.isPlatformAdmin(c.Request) {
			c.JSON(http.StatusForbidden, gin.H{"error": "仅平台管理员可查看文件存储"})
			return
		}
		view, err = h.repo.FileStorage(ctx)
	} else {
		if !h.platformAdminWrite(c) {
			return
		}
		if c.Request.Method == http.MethodDelete {
			err = h.repo.DisableFileStorage(ctx)
		} else {
			var in repo.FileStorageInput
			d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 8192))
			d.DisallowUnknownFields()
			if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF {
				c.JSON(http.StatusBadRequest, gin.H{"error": "文件存储参数无效"})
				return
			}
			test := c.Request.Method == http.MethodPost
			view, err = h.repo.ConfigureFileStorage(ctx, in, test)
			if err == nil && test {
				c.JSON(http.StatusOK, gin.H{"ok": true})
				return
			}
		}
	}
	if errors.Is(err, repo.ErrFileSettings) {
		c.JSON(http.StatusBadRequest, gin.H{"error": repo.ErrFileSettings.Error()})
		return
	}
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": repo.ErrFileStorage.Error()})
		return
	}
	c.JSON(http.StatusOK, view)
}
