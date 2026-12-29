package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

func (h *runnersHandlers) runnerMaintenance(c *gin.Context) {
	h.manageRunner(c, false)
}

func (h *runnersHandlers) runnerRescan(c *gin.Context) {
	h.manageRunner(c, true)
}

func (h *runnersHandlers) manageRunner(c *gin.Context, rescan bool) {
	user, authenticated := h.requestUser(c.Request, true)
	if !authenticated {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录后管理执行机器"})
		return
	}
	runner, found := h.repo.Runner(strings.TrimSpace(c.Param("id")))
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "执行机器不存在"})
		return
	}
	if runner.OwnerUserID != user.ID {
		c.JSON(http.StatusForbidden, gin.H{"error": "只能管理自己绑定的执行机器"})
		return
	}
	if runner.Status != domain.RunnerStatusOnline || h.runnerControls == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "执行机器暂未连接，请稍后重试"})
		return
	}
	if rescan && !runner.SupportsCLIRescan() {
		c.JSON(http.StatusConflict, gin.H{"error": "重新检测需要 Runner " + domain.RunnerVersionCLIRescan + " 或以上版本"})
		return
	}
	if !runner.SupportsCLISettings() {
		c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("网页更新需要 Runner %s 或以上版本，请先在执行机器上升级", domain.RunnerVersionCLISettings)})
		return
	}
	input := domain.RunnerMaintenanceRequest{
		Provider: strings.TrimSpace(c.Query("provider")), Apply: c.Request.Method == http.MethodPost,
		StatusOnly: c.Query("status") == "1",
	}
	if input.Provider != "" {
		canUpdate := slices.ContainsFunc(runner.Runtimes, func(rt domain.RunnerRuntime) bool {
			return rt.Provider == input.Provider && (rt.SupportsCLIUpdate() || input.StatusOnly)
		})
		if !canUpdate {
			c.JSON(http.StatusConflict, gin.H{"error": "请在执行机器上使用该 CLI 原来的安装方式更新"})
			return
		}
	}
	timeout := 20 * time.Second
	request := domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationMaintenance, Maintenance: &input}
	if rescan {
		timeout = 80 * time.Second
		request = domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationCLIRescan}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
	defer cancel()
	response, err := h.runnerControls.requestWorkspace(ctx, runner.ID, request)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "暂时无法连接 Runner，请稍后重试"})
		return
	}
	if response.Error != "" {
		status := response.Status
		if status < http.StatusBadRequest || status > 599 {
			status = http.StatusBadGateway
		}
		c.JSON(status, gin.H{"error": response.Error})
		return
	}
	c.Header("Cache-Control", "no-store")
	if rescan {
		var result domain.RunnerMaintenanceResult
		if response.Status != http.StatusOK || json.Unmarshal(response.Payload, &result) != nil || result.Status != "scanned" {
			c.JSON(http.StatusBadGateway, gin.H{"error": "Runner 未确认检测结果"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "scanned"})
		return
	}
	status := http.StatusOK
	if input.Apply {
		status = http.StatusAccepted
	}
	c.Data(status, "application/json", response.Payload)
}
