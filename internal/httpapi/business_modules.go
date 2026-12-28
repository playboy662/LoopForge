package httpapi

import (
	"fmt"
	"slices"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

func moduleWorkflow(st *repo.Store, pid, id string) (domain.WorkflowDefinition, error) {
	wf, ok := st.Workflow(id)
	if !ok || wf.Status != "published" || (wf.ProjectID != "" && wf.ProjectID != pid && !wf.Shared && !wf.Generic) {
		return domain.WorkflowDefinition{}, fmt.Errorf("请选择当前项目可用且已发布的 LOOP")
	}
	return wf, nil
}

func validateModuleBindings(st *repo.Store, p domain.Project) error {
	if err := domain.ValidateBusinessModules(p.BusinessModules); err != nil {
		return err
	}
	for _, m := range p.BusinessModules {
		if m.WorkflowID != "" {
			if _, err := moduleWorkflow(st, p.ID, m.WorkflowID); err != nil {
				return err
			}
		}
		for _, id := range m.RepositoryIDs {
			r, ok := st.Repository(id)
			if !ok || r.ProjectID != p.ID {
				return fmt.Errorf("模块 %s 的仓库不属于当前项目或已移除", m.Name)
			}
			if id == m.ProductRepositoryID && (repositoryRunContext(r).ReadOnly || strings.TrimSpace(r.CloneURL) == "" && strings.TrimSpace(r.LocalPath) == "") {
				return fmt.Errorf("%s 的产品仓没有可用的 Git 检出地址或为只读", m.Name)
			}
		}
	}
	return nil
}

// Check the actual graph, including nested LOOPs. The engine repeats the
// check on its snapshot so a changed script cannot inherit an earlier pass.
func checkModuleWorkflow(st *repo.Store, pid, id string, seen map[string]bool) error {
	if seen[id] {
		return nil
	}
	seen[id] = true
	wf, err := moduleWorkflow(st, pid, id)
	if err != nil {
		return err
	}
	// Enabled validation already descends into every child LOOP.
	if len(seen) == 1 {
		if err := engine.ValidateWorkflowEnabledForProject(st, wf, pid, locale.Chinese); err != nil {
			return err
		}
	}
	for _, n := range wf.Nodes {
		if err := n.CheckModuleScript(); err != nil {
			return err
		}
		if n.Type == "sop" {
			if err := checkModuleWorkflow(st, pid, n.SOPWorkflowID, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

func (h *projectsHandlers) previewBusinessModules(c *gin.Context) {
	pid := c.Param("id")
	if !h.requireProjectReader(c, pid) {
		return
	}
	p, ok := h.repo.Project(pid)
	if !ok || p.ArchivedAt != nil {
		c.JSON(404, gin.H{"error": "项目不可用"})
		return
	}
	var in struct {
		Text    string                  `json:"text"`
		Demo    bool                    `json:"demo"`
		Modules []domain.BusinessModule `json:"modules"`
	}
	if !decode(c, &in) {
		return
	}
	c.Header("Cache-Control", "private, no-store")
	if len(in.Text) > 65536 {
		c.JSON(400, gin.H{"error": "预览需求过长"})
		return
	}
	if in.Demo {
		// Fixtures exist only in this response, never in the project payload.
		p.BusinessModules = []domain.BusinessModule{
			{Name: "WMS · 仓储系统", Keywords: []string{"WMS", "仓储", "入库", "出库"}, WorkflowID: "仓储产品流程", RepositoryIDs: []string{"wms-api", "wms-web"}, ProductRepositoryID: "wms-web", ProductDir: "docs/product/wms"},
			{Name: "TMS · 物流系统", Keywords: []string{"TMS", "物流", "运输", "运单"}, WorkflowID: "物流产品流程", RepositoryIDs: []string{"tms-api", "tms-web"}, ProductRepositoryID: "tms-web", ProductDir: "docs/product/tms"},
		}
	} else if in.Modules != nil {
		p.BusinessModules = in.Modules
	}
	matches := domain.MatchBusinessModules(p.BusinessModules, in.Text)
	warnings := []string{}
	if !in.Demo {
		if err := validateModuleBindings(h.repo, p); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		for _, hit := range matches {
			id := hit.Module.WorkflowID
			if id == "" {
				id = p.WorkflowID
			}
			if err := checkModuleWorkflow(h.repo, pid, id, map[string]bool{}); err != nil {
				warnings = append(warnings, err.Error())
			}
		}
	}
	c.JSON(200, gin.H{"matches": matches, "demo": in.Demo, "warnings": warnings, "needsConfirmation": len(matches) != 1 || len(warnings) > 0})
}

func resolveBusinessModule(p domain.Project, i domain.Issue, clarification string) (*domain.BusinessModule, error) {
	if len(p.BusinessModules) == 0 {
		return nil, nil
	}
	if i.BusinessModule != "" {
		for _, m := range p.BusinessModules {
			if m.Name == i.BusinessModule {
				return &m, nil
			}
		}
		return nil, fmt.Errorf("原业务模块已失效，请在需求中重新选择")
	}
	matches := domain.MatchBusinessModules(p.BusinessModules, strings.Join([]string{i.Title, i.Description, i.Clarification.Summary, clarification}, "\n"))
	if len(matches) == 0 {
		return nil, fmt.Errorf("未匹配业务模块，请编辑需求并明确选择模块、LOOP 和仓库")
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("命中多个业务模块，请编辑需求选择主模块或拆分后再派发")
	}
	return &matches[0].Module, nil
}

// Apply defaults only to missing fields. Existing scopes must not silently
// grow or move to another repository, even when a module is changed.
func applyBusinessModule(i *domain.Issue, m *domain.BusinessModule) error {
	if m == nil {
		return nil
	}
	ids := i.EffectiveRepositoryIDs()
	if len(ids) == 0 {
		i.RepositoryIDs = slices.Clone(m.RepositoryIDs)
		i.RepositoryID = m.RepositoryIDs[0]
	} else {
		if !slices.Contains(ids, m.ProductRepositoryID) {
			return fmt.Errorf("需求未选中模块产品交付仓，请确认仓库后再派发")
		}
		for _, id := range ids {
			if !slices.Contains(m.RepositoryIDs, id) {
				return fmt.Errorf("需求含模块外仓库，请确认业务模块及关联仓库")
			}
		}
	}
	if domain.IsRequirementWorkItem(*i) && i.WorkflowID == "" && !i.WithoutSOP() && i.PlaybookID == "" && i.SOPBindings == nil {
		i.WorkflowID = m.WorkflowID
	}
	return nil
}
