package engine

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"slices"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

const workspaceDeliveryMode = "workspace_v1"
const gitDeliveryMode = "git_v1"
const workspaceReleaseParts = 32

//go:embed workspace_delivery.py
var workspaceDeliveryPython string

func (e *Engine) requireWorkspaceDeliveryRunner(mode, runnerID string) error {
	if mode != workspaceDeliveryMode || runnerID == "" {
		return nil
	}
	runner, ok := e.repo.Runner(runnerID)
	if !ok {
		return errors.New("工作区交付执行机器不存在")
	}
	return workspaceRunnerCapabilityError(mode, runner)
}

func workspaceRunnerCapabilityError(mode string, runner domain.Runner) error {
	if mode == workspaceDeliveryMode && runner.ID != "" && !runner.SupportsArtifactTransfer() {
		return fmt.Errorf("工作区正式交付需要执行机器支持产物传输，请升级至 %s 或更新版本", domain.RunnerVersionArtifactTransfer)
	}
	return nil
}

// Match the snapshot script's allowlist before a technical plan is approved.
// Actual file types, private-key contents and bytes are checked on the runner.
func validWorkspaceSourcePath(value string) bool {
	if value == "" || path.IsAbs(value) || path.Clean(value) != value || strings.Contains(value, "\\") {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		low := strings.ToLower(part)
		if part == ".." || strings.HasPrefix(low, ".loopforge") || strings.HasPrefix(low, ".env") || slices.Contains([]string{".git", ".agentflow", ".ssh", ".aws", ".kube", "node_modules", "__pycache__", ".venv", "venv", "target", "build", "dist", ".runtime", ".data", ".cache", ".npm", ".gradle", ".m2", ".idea", "credentials", "credentials.json", "id_rsa", "id_ed25519", ".netrc", ".npmrc", ".pypirc", "settings-security.xml"}, low) {
			return false
		}
		for _, suffix := range []string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore"} {
			if strings.HasSuffix(low, suffix) {
				return false
			}
		}
	}
	return true
}

// BindDualRepoDeliveryMode freezes a server-owned choice. Missing credentials,
// invalid bindings and checkout failures never select workspace delivery.
func (e *Engine) BindDualRepoDeliveryMode(w domain.WorkflowDefinition, repositories []domain.RepositoryContext, ec *domain.TelemetryContext) error {
	if !repo.IsDualRepo(w) {
		return nil
	}
	mode := gitDeliveryMode
	if len(normalizeRepositories(repositories)) == 0 {
		p, ok := e.repo.Project(ec.ProjectID)
		if !ok {
			return errors.New("无法核实交付项目")
		}
		bound := strings.TrimSpace(p.DefaultRepositoryID) != ""
		if issue, ok := e.repo.Issue(ec.IssueID); ok {
			if issue.ProjectID != ec.ProjectID {
				return errors.New("交付需求不属于本项目")
			}
			bound = bound || len(issue.EffectiveRepositoryIDs()) != 0
		}
		if bound {
			return errors.New("项目或需求已有仓库绑定，不能降级为无仓工作区交付")
		}
		mode = workspaceDeliveryMode
	}
	if ec.ParentRunID != "" {
		parent, ok := e.repo.RunProgress(ec.ParentRunID)
		if !ok || parent.ExecutionContext.ProjectID != ec.ProjectID || parent.ExecutionContext.IssueID != ec.IssueID {
			return errors.New("无法核实父流程交付模式")
		}
		// In-flight legacy runs retain their original Git semantics.
		inherited := parent.ExecutionContext.DeliveryMode
		if inherited == "" {
			inherited = gitDeliveryMode
		}
		if inherited != mode {
			return errors.New("父子流程交付模式或仓库绑定发生变化")
		}
	}
	ec.DeliveryMode = mode
	return nil
}

func isWorkspaceDelivery(r domain.Run) bool {
	return repo.IsDualRepo(r.WorkflowSnapshot) && r.ExecutionContext.DeliveryMode == workspaceDeliveryMode && len(r.RepositoryContexts()) == 0
}

const workspaceDeliveryPrompt = `
本次运行由平台冻结为 deliveryMode=workspace_v1：项目和需求没有任何仓库绑定。Git相关规则仅适用于git_v1，本次不得创建假仓库、伪造commit或跳过审批。只在app/开发；四处人工审批、原件digest、轮次、独立QA、返工及实机验收沿用原流程。
技术证据必须 deliveryMode="workspace_v1", repositories=[], deployables=[], deliveryPolicy.scope="workspace"，workspace={"root":"app","sourcePaths":[明确允许归档的相对源码路径]}。services保留原id/kind/changeRequired/path/buildCommand/testCommand/packagePath/acceptanceServices等契约，path相对app，不填写repoId，deployableIds=[]。源码路径不得含凭据、.env、Git元数据、依赖缓存或其他项目。不存在的必需环境、DB、资源不能伪报已验证。
开发报告保留flowId/baseId/planDigest/roundId、scopeChangeRequired/status/summary/nacosConfig。平台冻结真实文件字节和模式为sourceDigest，在全新目录执行方案的install/build/test，再归档所测源码和制品。commits={}只为兼容旧消息字段，不代表Git成功。QA使用已归档包启动真实服务，报告及acceptance-runtime必须携带deliveryMode和sourceDigest，commits={}；版本漂移或缺包必须停止。acceptance-runtime仍需真实PID/startTime、packageHashes、entries和可恢复脚本。验收同意确认工作区版本归档，不执行Git合并。正式release-manifest.json、release-part-00..31和restore.py支持离线恢复；checkpoint不是交付下载件。
`

// Adapt only a new run snapshot. Existing project IDs, child references,
// approvals, prompts and historical runs remain in their original catalog.
func adaptWorkspaceDelivery(w domain.WorkflowDefinition, ec domain.TelemetryContext) (domain.WorkflowDefinition, error) {
	if !repo.IsDualRepo(w) || ec.DeliveryMode != workspaceDeliveryMode {
		return w, nil
	}
	canonical, err := repo.ReleasedDualRepoWorkflow(w.BuiltinOrigin.Source)
	if err != nil {
		return w, err
	}
	w.Nodes = slices.Clone(w.Nodes)
	for i := range w.Nodes {
		n := &w.Nodes[i]
		if n.Type == "agent" {
			n.NodePrompt += workspaceDeliveryPrompt
			if w.BuiltinOrigin.Source == "generic-dualrepo-testing" && n.ID == "qa-execute" {
				n.NodePrompt += "\n验收恢复入口固定写入.loopforge-delivery/restore-runtime.py，runtime.restoreScript指向此路径。脚本须从当前工作目录用已测包恢复真实服务和acceptance-runtime.json，身份与源码不可改变；runId从AGENTFLOW_WORKSPACE_OWNER读取，不硬编码原运行、绝对目录或任何凭据。\n"
				n.ArtifactOutputs = append(slices.Clone(n.ArtifactOutputs), domain.ArtifactContract{Name: "acceptance-runtime", Path: ".loopforge-delivery/acceptance-runtime.json", MediaType: "application/json", Required: true}, domain.ArtifactContract{Name: "restore-runtime", Path: ".loopforge-delivery/restore-runtime.py", MediaType: "text/x-python", Required: true})
			}
			continue
		}
		if n.Type != "script" {
			continue
		}
		original := reviewNode(canonical, n.ID)
		var before, after string
		var adapt bool
		script := n.Script
		switch w.BuiltinOrigin.Source + "/" + n.ID {
		case repo.DualRepoFull + "/start", "generic-dualrepo-product/start":
			// A customized start remains intact; initialize after its own checks.
			script += "\n_ws_init()\n"
		case "generic-dualrepo-development/stage-entry":
			before, after, adapt = "rr=t.get('repositories')", "aids = {", true
			script, err = replaceWorkspaceSection(script, before, after, "_ws_validate_plan(t)\nsmap = {s['id']:s for s in t['services']}\n\n")
			script = "_ws_materialize_flow()\n" + script
		case "generic-dualrepo-development/development-submit":
			before, adapt = "\nimport os\n\nd = inp('development-stage', 'development-evidence')", true
			j := strings.Index(script, before)
			if j < 0 {
				err = errors.New("提交脚本结构不匹配")
			} else {
				script = script[:j] + "\n_ws_submit()\n"
			}
		case "generic-dualrepo-development/package-test":
			adapt = true
			script = "_ws_package()\n"
		case "generic-dualrepo-testing/stage-entry", "generic-dualrepo-delivery/stage-entry":
			adapt = true
			script = "_ws_restore_inputs()\n" + script
		case "generic-dualrepo-testing/qa-prepare":
			adapt = true
			script, err = replaceWorkspaceSection(script, "new_commits = {", "links = assigned", "new_commits = {}\n_ws_verify_release(build)\nneed(d.get('sourceDigest') == build['sourceDigest'], '源码版本与提测包不一致')\nruntime_services = {s['id']:s for s in services() if s['kind'] in ('backend','frontend','shell','microfrontend')}\npackages = exact(build['packages'], 'serviceId', runtime_services, '提测包')\n\n")
			// Every workspace change retests the complete approved case set.
			script = strings.Replace(script, "if previous.get('kind') == 'independent-qa':", "if False: # workspace rounds always retest all approved cases", 1)
			script += "\n_ws_stamp('qa-checkout.json', build)\n"
		case "generic-dualrepo-testing/qa-check":
			adapt = true
			script = strings.Replace(script, "'roundId', 'commits'):", "'roundId', 'commits', 'deliveryMode', 'sourceDigest'):", 1)
		case "generic-dualrepo-delivery/acceptance-ready":
			adapt = true
			script = strings.Replace(script, "packages = assigned('test-packages')", "packages = assigned('test-packages')\n_ws_verify_release(packages)", 1)
			script = strings.Replace(script, "hashes = {}\nfor pkg", "if any(runtime.get(k) != packages[k] for k in ('deliveryMode','sourceDigest')): raise RuntimeError('验收运行源码版本不一致')\nhashes = {}\nfor pkg", 1)
			script = strings.Replace(script, "receipt = {**identity,", "receipt = {'deliveryMode':'workspace_v1', 'sourceDigest':packages['sourceDigest'], **identity,", 1)
			script = strings.ReplaceAll(script, "同意后合并本次版本到 test", "同意后归档本次已测试的工作区源码和制品")
		case "generic-dualrepo-delivery/acceptance-merge":
			adapt = true
			script = "_ws_confirm()\n"
		case "generic-dualrepo-delivery/delivery":
			adapt = true
			// Archive collection happens after script exit; retain the only copy.
			j := strings.Index(script, "for name in ('acceptance-receipt.json'")
			if j < 0 {
				err = errors.New("交付清理脚本结构不匹配")
			} else {
				script = script[:j] + "\n_ws_export_release()\n"
			}
			script = strings.Replace(script, "merged['status'] == 'merged'", "merged['status'] == 'workspace_confirmed'", 1)
			script = strings.ReplaceAll(script, "## Git 分支", "## 工作区版本")
			script = strings.ReplaceAll(script, "产品验收与合并", "产品验收与归档")
		}
		if err != nil {
			return w, err
		}
		if adapt && (original.ID == "" || n.Script != original.Script || n.ScriptLanguage != original.ScriptLanguage) {
			return w, fmt.Errorf("工作区交付步骤 %s 已自定义；请显式核对并更新该步骤，未覆盖原配置", n.ID)
		}
		script = strings.ReplaceAll(script, "def stage_owner():\n    return json.loads(Path('.loopforge-delivery/flow.json').read_text())['workspaceRunId']", "def stage_owner():\n    return os.environ['AGENTFLOW_WORKSPACE_OWNER']")
		n.Script = workspaceDeliveryPython + "\n" + script
		if n.ID == "package-test" || w.BuiltinOrigin.Source == "generic-dualrepo-delivery" && n.ID == "delivery" {
			n.ArtifactOutputs = append(slices.Clone(n.ArtifactOutputs), workspaceReleaseContracts()...)
		}
	}
	return w, nil
}

func replaceWorkspaceSection(script, from, to, replacement string) (string, error) {
	a, b := strings.Index(script, from), strings.Index(script, to)
	if a < 0 || b <= a {
		return "", errors.New("工作区适配与发布脚本不匹配")
	}
	return script[:a] + replacement + script[b:], nil
}

func workspaceReleaseContracts() []domain.ArtifactContract {
	root := ".loopforge-delivery/release/"
	out := []domain.ArtifactContract{{Name: "release-manifest", Path: root + "release-manifest.json", MediaType: "application/json", Required: true}, {Name: "restore-workspace", Path: root + "restore.py", MediaType: "text/x-python", Required: true}}
	for i := range workspaceReleaseParts {
		out = append(out, domain.ArtifactContract{Name: fmt.Sprintf("release-part-%02d", i), Path: fmt.Sprintf("%srelease-part-%02d.bin", root, i), MediaType: "application/octet-stream"})
	}
	return out
}

// Archive metadata and every part must be committed together before success.
func (e *Engine) validateWorkspaceRelease(ctx context.Context, run domain.Run, node domain.WorkflowNode, artifacts []domain.Artifact) error {
	if isWorkspaceDelivery(run) && run.WorkflowSnapshot.BuiltinOrigin.Source == "generic-dualrepo-delivery" && node.ID == "delivery" {
		// RunProgress omits bodies. Read only the frozen build reference, never
		// the complete run (which may contain hundreds of MiB of release parts).
		run.Artifacts = slices.Clone(run.Artifacts)
		for i, frozen := range run.Artifacts {
			if frozen.NodeID != deliveryInputNode || frozen.Name != "test-packages" {
				continue
			}
			if frozen.ID == "" || frozen.RunID != run.ID || frozen.Attempt != 0 || frozen.Stale || frozen.RepositoryDir != "" || frozen.Size <= 0 || frozen.Size > domain.MaxSOPArtifactBytes {
				return errTechnical
			}
			stored, body, err := e.repo.OpenArtifactContent(ctx, run.ID, frozen.ID)
			if err != nil {
				return errTechnical
			}
			data, readErr := io.ReadAll(io.LimitReader(body, frozen.Size+1))
			closeErr := body.Close()
			if readErr != nil || closeErr != nil || stored.ID != frozen.ID || stored.RunID != frozen.RunID || stored.NodeID != frozen.NodeID || stored.Attempt != frozen.Attempt || stored.Name != frozen.Name || stored.Path != frozen.Path || stored.MediaType != frozen.MediaType || stored.RepositoryDir != frozen.RepositoryDir || stored.BlobID != frozen.BlobID || stored.Size != frozen.Size || stored.SHA256 != frozen.SHA256 || int64(len(data)) != frozen.Size || sha256Hex(data) != frozen.SHA256 {
				return errTechnical
			}
			run.Artifacts[i].Content = string(data)
		}
	}
	return validateWorkspaceReleaseArtifacts(run, node, artifacts)
}

func validateWorkspaceReleaseArtifacts(run domain.Run, node domain.WorkflowNode, artifacts []domain.Artifact) error {
	if !isWorkspaceDelivery(run) || node.ID != "package-test" && !(run.WorkflowSnapshot.BuiltinOrigin.Source == "generic-dualrepo-delivery" && node.ID == "delivery") {
		return nil
	}
	var manifest workspaceReleaseManifest
	var manifestArtifact, buildArtifact domain.Artifact
	parts := map[string]domain.Artifact{}
	for _, a := range artifacts {
		if a.Name == "release-manifest" {
			manifestArtifact = a
			if json.Unmarshal([]byte(a.Content), &manifest) != nil {
				return errors.New("工作区交付清单无效")
			}
		}
		if a.Name == "test-packages" {
			buildArtifact = a
		}
		if strings.HasPrefix(a.Name, "release-part-") {
			parts[a.Name] = a
		}
	}
	if buildArtifact.ID == "" {
		var err error
		if node.ID == "delivery" {
			buildArtifact, err = originalInput(run, "test-packages")
		} else {
			buildArtifact, err = currentFile(run, "package-test", "test-packages", ".loopforge-delivery/test-packages.json", "application/json")
		}
		if err != nil {
			return err
		}
	}
	var build workspaceBuildMetadata
	if json.Unmarshal([]byte(buildArtifact.Content), &build) != nil || !workspaceReleaseMatches(build, manifest, manifestArtifact.SHA256) {
		return errors.New("正式工作区归档与本轮已测版本不一致")
	}
	if manifest.Version != workspaceDeliveryMode || len(manifest.Parts) == 0 || len(manifest.Parts) > workspaceReleaseParts || len(parts) != len(manifest.Parts) || manifest.SourceDigest == "" {
		return errors.New("工作区交付分块清单缺失或不完整")
	}
	for i, part := range manifest.Parts {
		name := fmt.Sprintf("release-part-%02d", i)
		a, ok := parts[name]
		if !ok || part.Name != name+".bin" || part.SHA256 != a.SHA256 || part.Size != a.Size || part.Size <= 0 || part.Size > 8<<20 {
			return errors.New("工作区交付分块与归档不一致，保留工作区等待恢复")
		}
	}
	return nil
}

type workspaceReleaseManifest struct {
	Version                             string `json:"version"`
	FlowID, BaseID, PlanDigest, RoundID string
	SourceDigest                        string            `json:"sourceDigest"`
	ArchiveSHA256                       string            `json:"archiveSHA256"`
	PackageHashes                       map[string]string `json:"packageHashes"`
	Parts                               []struct {
		Name, SHA256 string
		Size         int64
	} `json:"parts"`
}

type workspaceBuildMetadata struct {
	FlowID, BaseID, PlanDigest, RoundID               string
	DeliveryMode, SourceDigest, ReleaseManifestSHA256 string
	Commits                                           map[string]string
	Packages                                          []struct{ ServiceID, SHA256 string }
}

func workspaceReleaseMatches(b workspaceBuildMetadata, m workspaceReleaseManifest, digest string) bool {
	if b.DeliveryMode != workspaceDeliveryMode || b.Commits == nil || len(b.Commits) != 0 || len(b.SourceDigest) != 64 || strings.Trim(b.SourceDigest, "0123456789abcdef") != "" || b.ReleaseManifestSHA256 != digest || m.Version != workspaceDeliveryMode || b.SourceDigest != m.SourceDigest || b.FlowID == "" || b.BaseID == "" || b.PlanDigest == "" || b.RoundID == "" || b.FlowID != m.FlowID || b.BaseID != m.BaseID || b.PlanDigest != m.PlanDigest || b.RoundID != m.RoundID || len(b.Packages) == 0 {
		return false
	}
	hashes := map[string]string{}
	for _, p := range b.Packages {
		if p.ServiceID == "" || len(p.SHA256) != 64 || hashes[p.ServiceID] != "" {
			return false
		}
		hashes[p.ServiceID] = p.SHA256
	}
	return reflect.DeepEqual(hashes, m.PackageHashes)
}

func (e *Engine) guardWorkspaceDelivery(run domain.Run, nodeID, command string) (string, error) {
	fail := errors.New("工作区交付原件、源码版本或审批不一致，未执行交付")
	if !isWorkspaceDelivery(run) {
		return "", fail
	}
	p, ok := e.repo.Project(run.ExecutionContext.ProjectID)
	if !ok || p.ArchivedAt != nil || p.ID != run.WorkflowSnapshot.ProjectID || !p.HasWritableMember(run.ExecutionContext.ResponsibleUserID) {
		return "", fail
	}
	technical, err := originalInput(run, "technical-evidence")
	var design map[string]any
	if err != nil || json.Unmarshal([]byte(technical.Content), &design) != nil || validateTechnicalEvidenceForMode(design, workspaceDeliveryMode) != nil {
		return "", fail
	}
	hashes := map[string]string{artifactInputRelPath(run, technical): technical.SHA256}
	if nodeID != "development-submit" {
		build, err := originalInput(run, "test-packages")
		manifest, manifestErr := originalInput(run, "release-manifest")
		var b workspaceBuildMetadata
		var m workspaceReleaseManifest
		if err != nil || manifestErr != nil || json.Unmarshal([]byte(build.Content), &b) != nil || json.Unmarshal([]byte(manifest.Content), &m) != nil || !workspaceReleaseMatches(b, m, manifest.SHA256) {
			return "", fail
		}
		hashes[artifactInputRelPath(run, build)], hashes[artifactInputRelPath(run, manifest)] = build.SHA256, manifest.SHA256
		if nodeID == "acceptance-merge" {
			gate := run.Nodes["product-acceptance"]
			a, err := currentFile(run, "acceptance-ready", "acceptance-receipt", ".loopforge-delivery/acceptance-receipt.json", "application/json")
			var receipt struct {
				FlowID, BaseID, PlanDigest, RoundID string
				DeliveryMode, SourceDigest          string
				Commits                             map[string]string
				Repositories                        []any
				PackageHashes                       map[string]string
			}
			if gate == nil || gate.Status != "succeeded" || gate.Attempt < 1 || reviewNode(run.WorkflowSnapshot, "product-acceptance").Type != "approval" || err != nil || json.Unmarshal([]byte(a.Content), &receipt) != nil || receipt.DeliveryMode != workspaceDeliveryMode || receipt.SourceDigest != b.SourceDigest || receipt.FlowID != b.FlowID || receipt.BaseID != b.BaseID || receipt.PlanDigest != b.PlanDigest || receipt.RoundID != b.RoundID || !reflect.DeepEqual(receipt.PackageHashes, m.PackageHashes) || receipt.Commits == nil || len(receipt.Commits) != 0 || receipt.Repositories == nil || len(receipt.Repositories) != 0 {
				return "", fail
			}
			hashes[artifactInputRelPath(run, a)] = a.SHA256
		}
	}
	raw, _ := json.Marshal(hashes)
	guard := "import hashlib,json,pathlib\nroot=pathlib.Path.cwd().resolve()\nfor name,digest in json.loads(" + fmt.Sprintf("%q", string(raw)) + ").items():\n p=root/name\n if p.is_symlink() or not p.resolve().is_relative_to(root) or not p.is_file() or hashlib.sha256(p.read_bytes()).hexdigest()!=digest: raise RuntimeError('工作区交付原件字节与归档不符')\n"
	return "python3 -c " + shellSingleQuote(guard) + " || exit 1\n" + command, nil
}

func workspaceBuildInputs(dev domain.Run, build domain.Artifact) ([]domain.Artifact, error) {
	if !isWorkspaceDelivery(dev) {
		return nil, errCases
	}
	var b struct{ DeliveryMode, SourceDigest, ReleaseManifestSHA256 string }
	if json.Unmarshal([]byte(build.Content), &b) != nil || b.DeliveryMode != workspaceDeliveryMode {
		return nil, errCases
	}
	var artifacts []domain.Artifact
	for _, contract := range workspaceReleaseContracts() {
		if strings.HasPrefix(contract.Name, "release-part-") {
			continue
		}
		a, err := currentFile(dev, "package-test", contract.Name, contract.Path, contract.MediaType)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, a)
	}
	manifest := artifacts[0]
	var m workspaceReleaseManifest
	if json.Unmarshal([]byte(manifest.Content), &m) != nil || manifest.SHA256 != b.ReleaseManifestSHA256 || m.SourceDigest != b.SourceDigest {
		return nil, errCases
	}
	for i := range m.Parts {
		if i >= workspaceReleaseParts {
			return nil, errCases
		}
		contract := workspaceReleaseContracts()[i+2]
		a, err := currentFile(dev, "package-test", contract.Name, contract.Path, contract.MediaType)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, a)
	}
	if err := validateWorkspaceReleaseArtifacts(dev, reviewNode(dev.WorkflowSnapshot, "package-test"), append(slices.Clone(artifacts), build)); err != nil {
		return nil, err
	}
	return artifacts, nil
}

// The parent names an exact testing child. A standalone delivery may only use
// an unambiguous successful QA result pinned to the selected build and reviews;
// a latest filename or an unrelated successful run is never a handoff.
func (e *Engine) workspaceQAInputs(w domain.WorkflowDefinition, ec *domain.TelemetryContext, build domain.Artifact) ([]domain.Artifact, error) {
	root, ok := e.repo.Workflow(w.BuiltinOrigin.Group)
	if !ok || !repo.IsDualRepo(root) || root.ProjectID != ec.ProjectID {
		return nil, errCases
	}
	qaID := reviewNode(root, "testing").SOPWorkflowID
	selected := ec.WorkspaceQARunID
	var parent domain.Run
	if ec.ParentRunID != "" {
		parent, ok = e.repo.RunProgress(ec.ParentRunID)
		n := parent.Nodes["testing"]
		pc := parent.ExecutionContext
		if !ok || parent.WorkflowID != root.ID || pc.ProjectID != ec.ProjectID || pc.IssueID != ec.IssueID || pc.ResponsibleUserID != ec.ResponsibleUserID || pc.DeliveryMode != workspaceDeliveryMode || workspaceRunID(parent) != ec.WorkspaceRunID || reviewNode(parent.WorkflowSnapshot, ec.ParentNodeID).SOPWorkflowID != w.ID || n == nil || n.Status != "succeeded" || n.Attempt < 1 || reviewNode(parent.WorkflowSnapshot, "testing").SOPWorkflowID != qaID {
			return nil, errCases
		}
		if selected != "" && selected != n.ChildRunID {
			return nil, errCases
		}
		selected = n.ChildRunID
		if selected == "" {
			return nil, errCases
		}
	}
	var source domain.Run
	for _, candidate := range e.repo.Runs() {
		c := candidate.ExecutionContext
		if ec.ParentRunID == "" && (c.ParentRunID != "" || c.ParentNodeID != "") {
			continue
		}
		if selected != "" && candidate.ID != selected {
			continue
		}
		if candidate.Status != "succeeded" || candidate.WorkflowID != qaID || !repo.IsDualRepo(candidate.WorkflowSnapshot) || candidate.WorkflowSnapshot.BuiltinOrigin.Source != "generic-dualrepo-testing" || candidate.WorkflowSnapshot.BuiltinOrigin.Group != w.BuiltinOrigin.Group || c.DeliveryMode != workspaceDeliveryMode || c.ProjectID != ec.ProjectID || c.IssueID != ec.IssueID || c.ResponsibleUserID != ec.ResponsibleUserID || c.DevelopmentRunID != ec.DevelopmentRunID || c.TestPackagesArtifactID != build.ID || c.TechnicalRunID != ec.TechnicalRunID || c.TechnicalReviewDigest != ec.TechnicalReviewDigest || c.ProductRunID != ec.ProductRunID || c.ProductReviewDigest != ec.ProductReviewDigest || c.CasesRunID != ec.CasesRunID || c.CasesReviewDigest != ec.CasesReviewDigest || c.IsEvolutionReplay() {
			continue
		}
		if ec.ParentRunID != "" && !linkedSOP(parent, reviewNode(parent.WorkflowSnapshot, "testing"), candidate) {
			return nil, errCases
		}
		if source.ID != "" {
			return nil, errors.New("同一已测版本存在多份QA运行，请从00确切父子链继续，未猜测测试来源")
		}
		var ok bool
		source, ok = e.repo.RunState(candidate.ID)
		if !ok || source.Revision != candidate.Revision {
			return nil, errCases
		}
	}
	if source.ID == "" {
		return nil, errors.New("缺少同一需求、已审方案与提测版本的成功QA原件")
	}
	var expected map[string]any
	if json.Unmarshal([]byte(build.Content), &expected) != nil {
		return nil, errCases
	}
	var out []domain.Artifact
	for _, spec := range []struct{ node, name, path, media, input string }{
		{"qa-prepare", "qa-checkout", ".loopforge-delivery/qa-checkout.json", "application/json", "workspace-qa-checkout"},
		{"qa-route", "qa-routing", ".loopforge-delivery/qa-routing.json", "application/json", "workspace-qa-routing"},
		{"qa-execute", "acceptance-runtime", ".loopforge-delivery/acceptance-runtime.json", "application/json", "workspace-acceptance-runtime"},
		{"qa-execute", "restore-runtime", ".loopforge-delivery/restore-runtime.py", "text/x-python", "workspace-restore-runtime"},
	} {
		a, err := currentFile(source, spec.node, spec.name, spec.path, spec.media)
		if err != nil {
			return nil, err
		}
		if spec.media == "application/json" {
			var value map[string]any
			if json.Unmarshal([]byte(a.Content), &value) != nil {
				return nil, errCases
			}
			for _, k := range []string{"flowId", "baseId", "planDigest", "roundId", "sourceDigest", "deliveryMode"} {
				if value[k] != expected[k] {
					return nil, errCases
				}
			}
			if spec.name == "qa-routing" && value["readyForDelivery"] != true {
				return nil, errCases
			}
		}
		a.Name = spec.input
		out = append(out, a)
	}
	ec.WorkspaceQARunID = source.ID
	return out, nil
}
