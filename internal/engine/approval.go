package engine

import (
	"fmt"
	"strings"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func validateRejectionReason(wf domain.WorkflowDefinition, req domain.RejectRequest) error {
	for _, node := range wf.Nodes {
		if node.ID == req.NodeID && node.RequireRejectReason && strings.TrimSpace(req.Reason) == "" {
			return apperr.New(apperr.Invalid, "请填写不通过原因，供开发修改")
		}
	}
	return nil
}

// Attach identity to the same revision-guarded event as the gate transition.
// Automated decisions and unauthenticated service actions have no personal history.
func recordGateActor(r *domain.Run, wf domain.WorkflowDefinition, nodeID string, actorID int64, note string) {
	if actorID <= 0 {
		return
	}
	name := nodeID
	for _, node := range wf.Nodes {
		if node.ID == nodeID && node.Name != "" {
			name = node.Name
			break
		}
	}
	r.Events[len(r.Events)-1].Decision = &domain.GateDecision{ActorID: actorID, Workflow: wf.Name, Node: name, Attempt: r.Nodes[nodeID].Attempt, Note: strings.TrimSpace(note)}
}

// checkDeliveryReviewer mirrors the HTTP designated-approver rule for the
// managed final gate. Other entry points cannot omit the identity or round.
func (e *Engine) checkDeliveryReviewer(r domain.Run, nodeID string, actor int64, expected []NodeExpectation) error {
	wf := r.WorkflowSnapshot
	if !managedDelivery(wf) || wf.ID != repo.DeliveryAcceptanceID || nodeID != "accept" {
		return nil
	}
	if len(expected) != 1 || expected[0].NodeID != nodeID || expected[0].Status != "waiting_approval" || expected[0].Attempt <= 0 || actor <= 0 {
		return fmt.Errorf("请以本人身份确认当前轮次的验收")
	}
	approvers := wf.ApprovalNodeApprovers(nodeID)
	user, ok := e.repo.User(actor)
	if !ok || user.Disabled() || approvers == nil {
		return fmt.Errorf("无法核实验收人或授权规则")
	}
	issueProject := ""
	if issue, ok := e.repo.Issue(r.ExecutionContext.IssueID); ok {
		issueProject = issue.ProjectID
	}
	project, ok := e.repo.Project(domain.RunProjectID(r, issueProject))
	if !ok || issueProject != "" && issueProject != project.ID {
		return fmt.Errorf("无法核实验收项目")
	}
	if !approvers.Allows(actor, project, r.ExecutionContext.ResponsibleUserID) && !e.repo.IsPlatformAdmin(user.LoginName) {
		return fmt.Errorf("当前用户无权验收此项目")
	}
	return nil
}
