package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// These are immutable run inputs, never successful node outputs. The existing
// local and runner checkout paths restore them before the first receive step.
const deliveryInputNode = "delivery-input"

// Only a top-level start imports a handoff. Inside 00 the same definitions use
// the parent's shared checkout and their original inter-stage gates.
func (e *Engine) deliveryInputs(wf *domain.WorkflowDefinition, repos []domain.RepositoryContext, ec domain.TelemetryContext) ([]domain.Artifact, error) {
	id := wf.ID
	if repo.IsProjectTestingStage(*wf) {
		return nil, errors.New("请从需求选择 04 测试与缺陷，不能直接派发私有实例")
	}
	if !repo.IsDeliveryStage(id) {
		return nil, nil
	}
	if !wf.Generic || wf.Disabled || wf.Status != "published" {
		return nil, errors.New("所选阶段未安装、未发布或已禁用")
	}
	issue, ok := e.repo.Issue(ec.IssueID)
	project, exists := e.repo.Project(ec.ProjectID)
	if !exists || !ok || issue.ProjectID != project.ID || ec.Purpose != "" || ec.SharedScheduleID != "" || ec.ParentRunID != "" || ec.WorkspaceRunID != "" {
		return nil, errors.New("请从本项目已保存的真实需求单独发起该阶段")
	}
	if id == repo.DeliveryTestingTemplateID {
		qa, ok := e.repo.Workflow(repo.DeliveryTestingID(project.ID))
		if !ok || qa.ProjectID != project.ID || !repo.IsProjectTestingStage(qa) || qa.Generic || qa.Shared || qa.Disabled || qa.Status != "published" {
			return nil, errors.New("缺少可用的项目私有测试流程，请由项目负责人绑定 04 或 00，并检查测试流程状态")
		}
		if managedDelivery(*wf) != managedDelivery(qa) {
			return nil, errors.New("项目测试阶段和当前交接版本不一致，请先核对项目 04 版本")
		}
		*wf = qa
	}
	if id == repo.DeliveryAcceptanceID {
		if owner, ok := e.repo.User(project.OwnerID); !ok || owner.Disabled() {
			return nil, errors.New("05 验收与交付需要可用的项目 Owner")
		}
	}
	plan := id == repo.DeliveryProductID || id == repo.DeliveryArchitectureID
	writable := false
	for i, rc := range repos {
		stored, ok := e.repo.Repository(rc.RepositoryID)
		if !ok || stored.ProjectID != project.ID {
			return nil, errors.New("只能使用当前项目已绑定的仓库")
		}
		if plan {
			repos[i].ReadOnly = true
			repos[i].WorkBranch, repos[i].RequireExistingWorkBranch, repos[i].CreateNewWorkBranch = "", false, false
		} else if !rc.AlignOnly && !rc.ReadOnly && repositoryCheckoutRemote(rc) != "" {
			writable = true
		}
	}
	if !plan && !writable {
		return nil, errors.New("请绑定可检出的本项目工作仓库")
	}
	prior := map[string]string{repo.DeliveryArchitectureID: repo.DeliveryProductID, repo.DeliveryDevelopmentID: repo.DeliveryArchitectureID, repo.DeliveryTestingTemplateID: repo.DeliveryDevelopmentID, repo.DeliveryAcceptanceID: repo.DeliveryTestingID(project.ID)}
	var source domain.Run
	if previous := prior[id]; previous != "" {
		var err error
		source, err = e.repo.LatestIssueStage(project.ID, issue.ID, previous)
		if err != nil {
			return nil, err
		}
		if source.ID != "" {
			if source.WorkflowSnapshot.ID != previous || source.ExecutionContext.IsEvolutionReplay() || (id == repo.DeliveryAcceptanceID && !repo.IsProjectTestingStage(source.WorkflowSnapshot)) {
				return nil, errors.New("上游流程来源不匹配，请先确认交接记录")
			}
			for _, n := range source.WorkflowSnapshot.Nodes {
				if n.Type == "approval" && (source.Nodes[n.ID] == nil || source.Nodes[n.ID].Status != "succeeded") {
					return nil, errors.New("上游评审还未通过")
				}
			}
		}
	}
	inputs := map[string]string{}
	var files []domain.Artifact
	managed := managedDelivery(*wf)
	if managed && source.ID != "" {
		if !managedDelivery(source.WorkflowSnapshot) {
			return nil, errors.New("上游为旧版交接，请使用同版本流程")
		}
		// A newer review or build invalidates an otherwise successful older
		// handoff. Compare the issue's own stages only, never issue attachments.
		for _, stage := range []string{repo.DeliveryProductID, repo.DeliveryArchitectureID, repo.DeliveryDevelopmentID} {
			if stage == prior[id] {
				break
			}
			latest, err := e.repo.LatestIssueStage(project.ID, issue.ID, stage)
			if err != nil {
				return nil, err
			}
			if latest.ID != "" && latest.CreatedAt.After(source.CreatedAt) {
				return nil, errors.New("需求已有更新的审核或构建版本，请重新核对上游交接")
			}
		}
		for _, step := range source.WorkflowSnapshot.Nodes {
			if step.ReviewKind != "" {
				if _, err := checkReviewReceipt(source, step.ID); err != nil {
					return nil, err
				}
				if !source.Nodes[step.ID].ReviewBatch.Accepted {
					return nil, errors.New("上游文件未确认")
				}
			}
		}
	}
	if source.ID != "" {
		for _, a := range currentNodeArtifacts(source) {
			if managed && strings.HasPrefix(a.Path, "delivery/confirmed/") {
				n := source.Nodes[a.NodeID]
				if a.RepositoryDir != "" || a.SHA256 != sha256Hex([]byte(a.Content)) || a.NodeID != deliveryInputNode && (n == nil || n.ReviewBatch == nil || !n.ReviewBatch.Accepted) {
					return nil, errors.New("确认件来源或内容无效")
				}
				files = append(files, a)
				continue
			}
			if a.RepositoryDir != "" || path.Dir(a.Path) != "delivery" || (a.NodeID != deliveryInputNode && source.Nodes[a.NodeID] == nil) {
				continue
			}
			if a.SHA256 != "" && a.SHA256 != sha256Hex([]byte(a.Content)) {
				return nil, errors.New("交接归档内容不完整，请重新检查上游产物")
			}
			name := path.Base(a.Path)
			if _, duplicate := inputs[name]; duplicate {
				return nil, fmt.Errorf("上游交接存在多份 %s，请先确认", name)
			}
			inputs[name] = a.Content
		}
	} else if plan {
		text := strings.TrimSpace(issue.Description)
		if issue.Clarification.Status == domain.ClarificationReady || issue.Clarification.Status == "" {
			text = strings.TrimSpace(text + "\n" + issue.Clarification.Summary)
		}
		text = strings.TrimSpace(text + "\n" + ec.ConfirmedRequirement)
		if text == "" {
			return nil, errors.New("请先补齐并确认需求说明或澄清结论，不能只凭标题生成方案")
		}
		inputs["requirement.md"] = issue.Title + "\n\n" + text
		scopeRepos := make([]map[string]any, 0, len(repos))
		for _, rc := range repos {
			scopeRepos = append(scopeRepos, map[string]any{"id": rc.RepositoryID, "base": rc.BaseBranch, "work": "", "readOnly": true})
		}
		scope, _ := json.Marshal(scopeRepos)
		inputs["scope.json"] = string(scope)
	} else if !managed && id != repo.DeliveryAcceptanceID {
		// Explicit files are inputs only. A file named approved.json cannot
		// stand in for a human approval, nor can an upload release a build.
		files, err := e.repo.IssueAttachmentsWithData(issue.ID)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if id == repo.DeliveryDevelopmentID && (f.Name == "development.json" || f.Name == "commits.md" || f.Name == "build.md") {
				continue
			}
			switch f.Name {
			case "design.md", "cases.md", "architecture.md", "schema.md", "development.json", "build.md", "commits.md":
				if _, duplicate := inputs[f.Name]; duplicate {
					return nil, fmt.Errorf("同名需求附件 %s 存在多份，请明确保留一份", f.Name)
				}
				inputs[f.Name] = string(f.Data)
			}
		}
		inputs["requirement.md"] = strings.TrimSpace(issue.Description)
	}
	need := []string{}
	if managed && id != repo.DeliveryProductID {
		if source.ID == "" && id != repo.DeliveryArchitectureID {
			return nil, errors.New("缺少本需求已确认的上游交接")
		}
		if source.ID == "" {
			need = []string{"requirement.md"}
		}
		if id == repo.DeliveryDevelopmentID || id == repo.DeliveryTestingTemplateID || id == repo.DeliveryAcceptanceID {
			hasCases := false
			for _, a := range files {
				if strings.HasPrefix(a.Path, "delivery/confirmed/cases/") {
					hasCases = true
				}
			}
			if !hasCases {
				return nil, errors.New("缺少本需求已确认的测试用例")
			}
		}
		if id == repo.DeliveryTestingTemplateID {
			need = []string{"development.json", "build.md", "commits.md"}
		}
		if id == repo.DeliveryAcceptanceID {
			var proof struct{ Passed bool }
			if json.Unmarshal([]byte(inputs["routing.json"]), &proof) != nil || !proof.Passed {
				return nil, errors.New("本需求测试尚未通过")
			}
			need = []string{"development.json", "build.md", "commits.md", "results.json", "routing.json"}
		}
	} else {
		switch id {
		case repo.DeliveryProductID:
			need = []string{"scope.json", "requirement.md"}
		case repo.DeliveryArchitectureID:
			if source.ID == "" {
				need = []string{"requirement.md"}
			} else {
				need = []string{"product.md", "approved.json", "prd.md", "prototype.html", "ui.md"}
				var approved map[string]string
				if json.Unmarshal([]byte(inputs["approved.json"]), &approved) != nil {
					return nil, errors.New("缺少产品人审冻结记录")
				}
				for _, name := range []string{"prd.md", "prototype.html", "ui.md"} {
					if approved[name] != sha256Hex([]byte(inputs[name])) {
						return nil, fmt.Errorf("产品人审版本与 %s 不一致", name)
					}
				}
			}
		case repo.DeliveryDevelopmentID:
			need = []string{"design.md", "architecture.md", "schema.md", "cases.md"}
		case repo.DeliveryTestingTemplateID:
			need = []string{"development.json", "build.md", "commits.md", "architecture.md", "cases.md"}
		case repo.DeliveryAcceptanceID:
			var routing struct{ Passed bool }
			if source.ID == "" || json.Unmarshal([]byte(inputs["routing.json"]), &routing) != nil || !routing.Passed {
				return nil, errors.New("请先完成同一需求的 04 测试并确认通过，不能用附件替代实测结果")
			}
			need = []string{"development.json", "tests.md", "results.json", "routing.json", "testing.md", "design.md"}
			if inputs["approved.json"] == "" {
				need = append(need, "requirement.md")
			} else {
				need = append(need, "product.md")
			}
		}
	}
	for _, name := range need {
		if strings.TrimSpace(inputs[name]) == "" {
			return nil, fmt.Errorf("请先完成上游交接或补齐真实需求材料，缺少 %s（需要 %s）", name, strings.Join(need, "、"))
		}
	}
	if id == repo.DeliveryTestingTemplateID || id == repo.DeliveryAcceptanceID {
		if err := bindTestVersions(repos, source, inputs["development.json"]); err != nil {
			return nil, err
		}
	}
	if !managed && (id == repo.DeliveryArchitectureID || id == repo.DeliveryAcceptanceID) && inputs["approved.json"] == "" {
		supported := false
		for _, n := range wf.Nodes {
			if strings.Contains(n.Script, "AGENTFLOW_CONFIRMED_REQUIREMENT") {
				supported = true
				break
			}
		}
		if !supported {
			return nil, errors.New("当前阶段模板不支持从已确认需求独立开始，请先升级模板或补齐产品交接")
		}
	}
	for name, body := range inputs {
		switch name {
		case "scope.json", "requirement.md", "product.md", "approved.json", "prd.md", "prototype.html", "ui.md", "design.md", "architecture.md", "schema.md", "cases.md", "development.json", "build.md", "commits.md", "tests.md", "results.json", "routing.json", "testing.md":
			if body == "" {
				continue
			}
			if !utf8.ValidString(body) || len(body) > domain.MaxInlineRunnerArtifactBytes {
				return nil, fmt.Errorf("交接材料 %s 超限或不是 UTF-8 文本", name)
			}
			files = append(files, domain.Artifact{Name: name, Path: "delivery/" + name, Content: body, MediaType: "text/plain"})
		}
	}
	return files, nil
}

// Bind only a branch from the matching repository. Its HEAD is checked again
// after checkout, before the test or acceptance node can run.
func bindTestVersions(repos []domain.RepositoryContext, source domain.Run, body string) error {
	var proof struct {
		Ready    bool
		Versions map[string]string
	}
	if json.Unmarshal([]byte(body), &proof) != nil || !proof.Ready || len(proof.Versions) == 0 {
		return errors.New("缺少真实可测试版本，请提供已构建工作分支和提交记录")
	}
	for i, rc := range repos {
		sha, ok := proof.Versions[rc.RepositoryID]
		if !ok {
			repos[i].ReadOnly = true
			repos[i].WorkBranch = ""
			repos[i].RequireExistingWorkBranch = false
			continue
		}
		if rc.ReadOnly || rc.AlignOnly || (len(sha) != 40 && len(sha) != 64) || strings.Trim(sha, "0123456789abcdef") != "" {
			return errors.New("受测仓库权限或提交 SHA 无效")
		}
		branch := rc.WorkBranch
		for _, upstream := range source.RepositoryContexts() {
			if upstream.RepositoryID != rc.RepositoryID {
				continue
			}
			if upstream.BaseBranch != rc.BaseBranch || branch != "" && branch != upstream.WorkBranch {
				return errors.New("当前分支与上游版本不一致，请先确认分支")
			}
			branch = upstream.WorkBranch
		}
		if !domain.ValidGitBranchName(branch) || branch == rc.BaseBranch || branch == rc.DefaultBranch || branch == rc.IntegrateBranch {
			return errors.New("请为受测版本选择已有工作分支")
		}
		repos[i].WorkBranch, repos[i].RequireExistingWorkBranch = branch, true
		delete(proof.Versions, rc.RepositoryID)
	}
	if len(proof.Versions) > 0 {
		return errors.New("受测仓库与当前需求绑定不一致")
	}
	return nil
}

// The optional evidence is the exact report just collected from the test
// invocation. Later steps use the immutable receipt stored on the run.
func deliveryCheckoutCommand(run domain.Run, nodeID string, evidence ...domain.Artifact) (string, error) {
	if managedDelivery(run.WorkflowSnapshot) {
		final := run.WorkflowSnapshot.ID == repo.DeliveryAcceptanceID
		frozen := map[string]string{}
		for _, a := range append(currentNodeArtifacts(run), evidence...) {
			if !reviewInputPath(a.Path) {
				continue
			}
			if (final || (a.Path != "delivery/results.json" && a.Path != "delivery/routing.json")) && a.NodeID != deliveryInputNode {
				return "", errors.New("受测材料并非来自上游交接")
			}
			if a.RepositoryDir != "" || a.SHA256 == "" || frozen[a.Path] != "" {
				return "", errors.New("受测交接材料不完整或重复")
			}
			frozen[a.Path] = a.SHA256
		}
		if frozen["delivery/development.json"] == "" || frozen["delivery/build.md"] == "" || frozen["delivery/commits.md"] == "" {
			return "", errors.New("缺少受测版本归档")
		}
		requireReport := final || nodeID == "test" && evidence != nil || nodeID == "results" || nodeID == "route" || nodeID == "handoff"
		if requireReport {
			if _, err := readDeliveryEvidence(run, run.ExecutionContext.ExecutionRunnerID, evidence); err != nil {
				return "", err
			}
		}
		if final && frozen["delivery/routing.json"] == "" {
			return "", errors.New("缺少本轮测试结论")
		}
		raw, _ := json.Marshal(frozen)
		stage := "test"
		if final {
			stage = "final"
		}
		return "python3 -I -c " + shellSingleQuote(checkDeliveryCheckout) + " " + shellSingleQuote(frozen["delivery/development.json"]) + " " + shellSingleQuote(string(raw)) + " " + stage, nil
	}

	for _, a := range run.Artifacts {
		if a.NodeID == deliveryInputNode && a.Path == "delivery/development.json" && a.SHA256 != "" {
			return "python3 -c " + shellSingleQuote(checkDeliveryCheckout) + " " + shellSingleQuote(a.SHA256), nil
		}
	}
	return "", errors.New("缺少受测版本归档，请重新检查交接材料")
}

const checkDeliveryCheckout = `import hashlib, json, os, subprocess, sys
from pathlib import Path
proof=Path("delivery/development.json").read_bytes()
if hashlib.sha256(proof).hexdigest()!=sys.argv[1]: raise SystemExit("受测版本与交接归档不一致")
data=json.loads(proof)
versions=data["versions"]
strict=len(sys.argv)>2
if strict:
    if data.get("ready") is not True or not versions: raise SystemExit("没有已构建的交接版本")
    frozen=json.loads(sys.argv[2])
    for name,digest in frozen.items():
        p=Path(name)
        if any(x.is_symlink() for x in [p,*p.parents]) or not p.is_file(): raise SystemExit("受测材料缺失或为链接")
        body=p.read_bytes()
        if hashlib.sha256(body).hexdigest()!=digest: raise SystemExit("受测材料已变化")
        if name=="delivery/results.json" and json.loads(body).get("versions")!=versions: raise SystemExit("测试报告版本与交接提交不一致")
        if name=="delivery/routing.json" and sys.argv[3]=="final" and json.loads(body).get("passed") is not True: raise SystemExit("实际测试未通过")
for repo in json.loads(os.environ["AGENTFLOW_RUN_REPOSITORIES_JSON"]):
    sha=versions.pop(repo["repositoryId"],None)
    if sha is None: continue
    actual=subprocess.check_output(["git","-C",repo.get("workspaceDir") or ".","rev-parse","HEAD"],text=True).strip()
    if actual!=sha: raise SystemExit("工作分支已变化，请重新构建并确认受测版本")
    if strict:
        git=["git","--no-optional-locks","-C",repo.get("workspaceDir") or "."]
        if subprocess.check_output(git+["rev-parse","--show-prefix"]).strip(): raise SystemExit("受测目录不是仓库根")
        status=subprocess.check_output(git+["status","--porcelain=v1","-z","--untracked-files=all","--ignore-submodules=none"])
        for entry in status.split(b"\0"):
            if not entry: continue
            if not repo.get("workspaceDir") and entry.startswith((b"?? delivery/",b"?? .agentflow/")): continue
            raise SystemExit("受测工作树存在未提交改动，请重新构建并测试")
if versions: raise SystemExit("受测仓库不完整")`
