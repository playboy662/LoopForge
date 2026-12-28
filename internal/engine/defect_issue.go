package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"agentflow/internal/domain"
)

var defectTicketID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func validateDefectIssueNodes(wf domain.WorkflowDefinition, nodes map[string]domain.WorkflowNode, resolve func(domain.WorkflowDefinition, domain.WorkflowNode) []domain.ArtifactContract) error {
	for _, node := range wf.Nodes {
		if node.Type != domain.WorkflowNodeDefectIssue {
			continue
		}
		config := node.DefectIssue
		if config == nil || config.Routing == config.Defects || wf.ProjectID == "" || wf.Generic || wf.Shared {
			return fmt.Errorf("节点 %s 需要项目私有 LOOP 及两份不同的上游产物", node.ID)
		}
		upstream := ancestors(wf, node.ID)
		delete(upstream, node.ID)
		for _, ref := range []domain.WorkflowArtifactRef{config.Routing, config.Defects} {
			producer, exists := nodes[ref.NodeID]
			if !exists || !upstream[ref.NodeID] || ref.Name == "" || producer.ExecutionScope == domain.ExecutionScopeRepositories {
				return fmt.Errorf("节点 %s 的产物 %s/%s 须来自上游 Run 工作区", node.ID, ref.NodeID, ref.Name)
			}
			contracts := producer.ArtifactOutputs
			if resolve != nil {
				contracts = resolve(wf, producer)
			}
			declared := false
			for _, contract := range contracts {
				declared = declared || contract.Name == ref.Name
			}
			if !declared {
				return fmt.Errorf("节点 %s 引用了未声明的上游产物 %s/%s", node.ID, ref.NodeID, ref.Name)
			}
		}
	}
	return nil
}

func (e *Engine) executeDefectIssueNode(ctx context.Context, runID string, node domain.WorkflowNode, attempt, generation int) error {
	run, ok := e.repo.RunProgress(runID)
	if !ok {
		return fmt.Errorf("缺陷提单找不到当前运行")
	}
	scope := run.ExecutionContext
	wf := run.WorkflowSnapshot
	config := node.DefectIssue
	if config == nil || wf.Generic || wf.Shared || scope.Purpose != "" || scope.SharedScheduleID != "" ||
		scope.ProjectID == "" || scope.ProjectID != wf.ProjectID || scope.IssueID == "" {
		return fmt.Errorf("缺陷提单需要本项目的真实需求运行")
	}
	source, found := e.repo.Issue(scope.IssueID)
	project, hasProject := e.repo.Project(scope.ProjectID)
	if !found || !hasProject || source.ProjectID != scope.ProjectID {
		return fmt.Errorf("缺陷提单找不到本项目的来源需求")
	}
	raw, err := e.readDefectIssueArtifact(ctx, run, config.Routing, 1<<20)
	if err != nil {
		return err
	}
	var routing struct {
		Submit  bool   `json:"submitDefectIssue"`
		ID      string `json:"ticketId"`
		Defects []struct {
			Priority string `json:"priority"`
		} `json:"defects"`
	}
	if json.Unmarshal(raw, &routing) != nil || !routing.Submit || !defectTicketID.MatchString(routing.ID) ||
		routing.ID == source.ID || len(routing.Defects) == 0 {
		return fmt.Errorf("QA 路由缺少有效的提单决定、工单 ID 或缺陷")
	}
	rank := 2
	for _, defect := range routing.Defects {
		switch defect.Priority {
		case "P0":
			rank = 0
		case "P1":
			rank = min(rank, 1)
		case "P2":
		default:
			return fmt.Errorf("QA 路由包含无效的缺陷优先级")
		}
	}
	body, err := e.readDefectIssueArtifact(ctx, run, config.Defects, 1<<20)
	if err != nil {
		return err
	}
	if managedDelivery(run.WorkflowSnapshot) {
		var results struct {
			Defects []struct{ Priority, Summary string }
		}
		if json.Unmarshal(body, &results) != nil || len(results.Defects) != len(routing.Defects) {
			return fmt.Errorf("缺陷与测试结果不符")
		}
		var lines []string
		for i, d := range results.Defects {
			if d.Priority != routing.Defects[i].Priority || strings.TrimSpace(d.Summary) == "" {
				return fmt.Errorf("缺陷明细不完整")
			}
			lines = append(lines, "- "+d.Priority+" "+d.Summary)
		}
		body = []byte(strings.Join(lines, "\n"))
	}
	origin := domain.IssueDefectOrigin{IssueID: source.ID, RunID: runID, NodeID: node.ID}
	issue := domain.Issue{
		ID: routing.ID, ProjectID: source.ProjectID, Status: "todo",
		Title: fmt.Sprintf("【缺陷】%s-%d TEST 遗留问题", project.Key, source.Number),
		Description: fmt.Sprintf("来源需求 [%s-%d](/?projectId=%s&issueId=%s#/issues) · [测试运行](/#/runs/%s)\n\n%s",
			project.Key, source.Number, url.QueryEscape(source.ProjectID), url.QueryEscape(source.ID), url.PathEscape(runID), body),
		Kind: "issue", Source: "local", Priority: [...]string{"urgent", "high", "low"}[rank],
		AssigneeUserID: source.AssigneeUserID, RepositoryID: source.RepositoryID, RepositoryIDs: source.RepositoryIDs,
		SOPMode: domain.IssueSOPNone, AutomationState: "ignored",
	}
	issue.AppendOperation(domain.IssueOperation{Actor: "LoopForge", Action: "create", Detail: "根据 QA 归档创建遗留缺陷工单"})
	latest, found := e.repo.RunProgress(runID)
	if ctx.Err() != nil || !found || latest.CancelRequested || latest.PauseRequested || !e.ownsRun(latest) ||
		!shouldCommitNodeOutcome(latest, latest.Nodes[node.ID], generation, attempt, false) {
		return nil
	}
	for _, ref := range []domain.WorkflowArtifactRef{config.Routing, config.Defects} {
		before, after := run.Nodes[ref.NodeID], latest.Nodes[ref.NodeID]
		if after == nil || after.Status != "succeeded" || after.Attempt != before.Attempt {
			return fmt.Errorf("QA 产物在提单前已失效")
		}
	}
	ticket, err := e.repo.CreateDefectIssue(ctx, issue, origin)
	if err != nil {
		return fmt.Errorf("保存遗留缺陷工单: %w", err)
	}
	return e.updateRunErr(runID, func(r *domain.Run) {
		nr := r.Nodes[node.ID]
		if !shouldCommitNodeOutcome(*r, nr, generation, attempt, false) {
			return
		}
		nr.Status, nr.Error, nr.FinishedAt = "succeeded", "", time.Now().UTC()
		nr.Output = fmt.Sprintf("遗留缺陷工单 %s-%d（%s）", project.Key, ticket.Number, ticket.ID)
		e.event(r, node.ID, "node.succeeded", nr.Output)
	})
}

func (e *Engine) readDefectIssueArtifact(ctx context.Context, run domain.Run, ref domain.WorkflowArtifactRef, limit int64) ([]byte, error) {
	source := run.Nodes[ref.NodeID]
	if source == nil || source.Status != "succeeded" {
		return nil, fmt.Errorf("提单产物 %s/%s 的来源尚未成功", ref.NodeID, ref.Name)
	}
	var id string
	for _, artifact := range run.Artifacts {
		if artifact.NodeID != ref.NodeID || artifact.Name != ref.Name || artifact.Attempt != source.Attempt || artifact.RepositoryDir != "" {
			continue
		}
		if id != "" {
			return nil, fmt.Errorf("提单产物 %s/%s 存在多份当前归档", ref.NodeID, ref.Name)
		}
		id = artifact.ID
	}
	if id == "" {
		return nil, fmt.Errorf("缺少当前提单产物 %s/%s", ref.NodeID, ref.Name)
	}
	_, reader, err := e.repo.OpenArtifactContent(ctx, run.ID, id)
	if err != nil {
		return nil, fmt.Errorf("打开提单产物 %s/%s: %w", ref.NodeID, ref.Name, err)
	}
	defer reader.Close()
	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, fmt.Errorf("读取提单产物 %s/%s: %w", ref.NodeID, ref.Name, err)
	}
	if len(body) > int(limit) || !utf8.Valid(body) || strings.TrimSpace(string(body)) == "" {
		return nil, fmt.Errorf("提单产物 %s/%s 为空、超限或非 UTF-8", ref.NodeID, ref.Name)
	}
	return body, nil
}
