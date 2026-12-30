package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"reflect"
	"regexp"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

var deliveryCommitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func dualRepoGitWriteStep(w domain.WorkflowDefinition, nodeID string) bool {
	return repo.IsDualRepo(w) && (w.BuiltinOrigin.Source == "generic-dualrepo-development" && nodeID == "development-submit" ||
		w.BuiltinOrigin.Source == "generic-dualrepo-delivery" && nodeID == "acceptance-merge")
}

func dualRepoRepositoryGuardStep(w domain.WorkflowDefinition, nodeID string) bool {
	return dualRepoGitWriteStep(w, nodeID) || repo.IsDualRepo(w) && w.BuiltinOrigin.Source == "generic-dualrepo-delivery" && nodeID == "acceptance-ready"
}

// Repository requirements belong to the executing step, not to enabling a
// planning graph. Use frozen reviewed evidence, never names or project totals.
// This guard also covers project copies installed before this release.
func (e *Engine) guardDualRepoRepositories(run domain.Run, nodeID, command string) (string, error) {
	w := run.WorkflowSnapshot
	if node := reviewNode(w, nodeID); node.GitWrite != nil {
		return e.guardConfiguredGitWrite(run, node, command)
	}
	if !dualRepoRepositoryGuardStep(w, nodeID) {
		return command, nil
	}
	if run.ExecutionContext.DeliveryMode == workspaceDeliveryMode {
		return e.guardWorkspaceDelivery(run, nodeID, command)
	}
	fail := func(reason string) (string, error) {
		return "", fmt.Errorf("交付仓库检查失败：%s；未执行提交或合并", reason)
	}
	project, ok := e.repo.Project(run.ExecutionContext.ProjectID)
	if !ok || project.ID != w.ProjectID || project.ArchivedAt != nil || !project.HasWritableMember(run.ExecutionContext.ResponsibleUserID) {
		return fail("当前责任人无本项目写权限")
	}
	technical, err := originalInput(run, "technical-evidence")
	if err != nil {
		return fail("缺少可信的已审技术仓库范围")
	}
	var design struct {
		Repositories []struct {
			ID     string `json:"id"`
			Path   string `json:"repoPath"`
			Access string `json:"access"`
		} `json:"repositories"`
	}
	if json.Unmarshal([]byte(technical.Content), &design) != nil {
		return fail("已审技术仓库范围无效")
	}
	hashes := map[string]string{artifactInputRelPath(run, technical): technical.SHA256}
	bindings := map[string]domain.RepositoryContext{}
	ids := map[string]bool{}
	for _, rc := range run.RepositoryContexts() {
		p, err := deliveryRepositoryPath(rc.WorkspaceDir)
		if err != nil || bindings[p].RepositoryID != "" || rc.RepositoryID == "" || ids[rc.RepositoryID] {
			return fail("运行仓库绑定重复或路径无效")
		}
		bindings[p], ids[rc.RepositoryID] = rc, true
	}
	targets := map[string]domain.RepositoryContext{}
	designIDs := map[string]string{}
	designPaths := map[string]bool{}
	changeIDs := map[string]string{}
	for _, row := range design.Repositories {
		p, err := deliveryRepositoryPath(row.Path)
		if err != nil || p != row.Path || strings.TrimSpace(row.ID) == "" || designIDs[row.ID] != "" || designPaths[p] {
			return fail("已审仓库标识或路径无效")
		}
		designIDs[row.ID] = p
		designPaths[p] = true
		if row.Access != "change" {
			continue
		}
		rc, exists := bindings[p]
		stored, found := e.repo.Repository(rc.RepositoryID)
		if !exists || !found || stored.ProjectID != project.ID || rc.ReadOnly || rc.AlignOnly || strings.TrimSpace(rc.CloneURL) == "" ||
			strings.TrimSpace(stored.CloneURL) != strings.TrimSpace(rc.CloneURL) || strings.TrimSpace(rc.WorkBranch) == "" || rc.WorkBranch == rc.DefaultBranch ||
			rc.DefaultBranch == "" || rc.DefaultBranch != stored.DefaultBranch {
			return fail("已审改动仓缺少本项目可写绑定或分支不符")
		}
		if _, duplicate := targets[p]; duplicate {
			return fail("多个已审改动仓指向同一目标")
		}
		targets[p] = rc
		changeIDs[row.ID] = p
	}
	if len(targets) == 0 {
		return fail("没有已审改动仓，不能以空目标完成代码提交或合并")
	}
	if nodeID != "development-submit" {
		packages, err := originalInput(run, "test-packages")
		if err != nil {
			return fail("缺少可信的提测提交")
		}
		var build struct {
			Commits map[string]string `json:"commits"`
		}
		if json.Unmarshal([]byte(packages.Content), &build) != nil {
			return fail("提测提交无效")
		}
		hashes[artifactInputRelPath(run, packages)] = packages.SHA256
		for id := range changeIDs {
			if !deliveryCommitSHA.MatchString(build.Commits[id]) {
				return fail("已审改动仓缺少有效提测提交")
			}
		}
		for _, rc := range targets {
			if rc.DefaultBranch != "test" {
				return fail("仅允许合入已绑定的 test 分支")
			}
		}
		if nodeID == "acceptance-merge" {
			gate := run.Nodes["product-acceptance"]
			if gate == nil || gate.Status != "succeeded" || gate.Attempt < 1 || reviewNode(w, "product-acceptance").Type != "approval" {
				return fail("产品验收审批未通过")
			}
			a, err := currentFile(run, "acceptance-ready", "acceptance-receipt", ".loopforge-delivery/acceptance-receipt.json", "application/json")
			if err != nil {
				return fail("缺少当前验收回执")
			}
			var receipt struct {
				Commits      map[string]string `json:"commits"`
				Repositories []struct {
					ID     string `json:"repoId"`
					Path   string `json:"repoPath"`
					Branch string `json:"branch"`
					Commit string `json:"commit"`
					Target string `json:"targetBranch"`
				} `json:"repositories"`
			}
			if json.Unmarshal([]byte(a.Content), &receipt) != nil || !reflect.DeepEqual(receipt.Commits, build.Commits) || len(receipt.Repositories) != len(targets) {
				return fail("验收目标与全部已审改动仓不一致")
			}
			seen := map[string]bool{}
			for _, row := range receipt.Repositories {
				p, err := deliveryRepositoryPath(row.Path)
				rc, exists := targets[p]
				// The frozen acceptance script records the reviewed design's
				// repository ID, not the platform catalog ID. Bind that identity
				// to its unique reviewed path, then check the actual project
				// repository and branches through targets above.
				if err != nil || p != row.Path || !exists || seen[p] || changeIDs[row.ID] != p || row.Branch != rc.WorkBranch || row.Target != rc.DefaultBranch {
					return fail("验收目标漏仓、多仓或绑定不符")
				}
				seen[p] = true
				for id, expected := range changeIDs {
					if expected == p && row.Commit != build.Commits[id] {
						return fail("逐仓验收提交与已审提测提交不符")
					}
				}
			}
			hashes[artifactInputRelPath(run, a)] = a.SHA256
		}
	}
	// Inputs were restored from the artifact store. Check their bytes again on
	// the actual machine before letting the frozen script read its aliases.
	raw, _ := json.Marshal(hashes)
	guard := "import hashlib,json,pathlib\nroot=pathlib.Path.cwd().resolve()\nfor name,digest in json.loads(" + fmt.Sprintf("%q", string(raw)) + ").items():\n p=root/name\n if p.is_symlink() or not p.resolve().is_relative_to(root) or not p.is_file() or hashlib.sha256(p.read_bytes()).hexdigest()!=digest: raise RuntimeError('交付输入与冻结归档不一致，未执行提交或合并')\n"
	if dualRepoGitWriteStep(w, nodeID) {
		// Run on the actual execution host with its task-scoped Git credentials.
		// A dry run checks receive-pack access for every target before the first
		// real push. Server hooks, branch policy changes and races can still
		// reject the final push; the original script preserves incomplete state.
		var probes []map[string]string
		for p, rc := range targets {
			branch := rc.DefaultBranch
			if nodeID == "development-submit" {
				branch = rc.WorkBranch
			}
			probes = append(probes, map[string]string{"path": p, "remote": rc.CloneURL, "branch": branch, "fallback": rc.DefaultBranch})
		}
		raw, _ := json.Marshal(probes)
		guard += "import subprocess\n" +
			"def git(d,*args):\n r=subprocess.run(['git','-C',str(d),*args],capture_output=True,text=True,timeout=30)\n if r.returncode: raise RuntimeError('Git 写入授权预检失败，未执行提交或合并；请核对本轮责任人的仓库写权限')\n return r.stdout.strip()\n" +
			"for item in json.loads(" + fmt.Sprintf("%q", string(raw)) + "):\n" +
			" d=(root/item['path']).resolve()\n if not d.is_relative_to(root) or git(d,'remote','get-url','--push','--all','origin')!=item['remote']: raise RuntimeError('推送目标与已审绑定不符，未执行提交或合并')\n" +
			" branch=item['branch']\n advertised=git(d,'ls-remote','--heads','origin','refs/heads/'+branch)\n ref=branch if advertised else item['fallback']\n" +
			" git(d,'fetch','--no-tags','origin','refs/heads/'+ref)\n git(d,'push','--dry-run','--porcelain','origin','FETCH_HEAD:refs/heads/'+branch)\n"
	}
	return "python3 -c " + shellSingleQuote(guard) + " || exit 1\n" + command, nil
}

func deliveryRepositoryPath(value string) (string, error) {
	if strings.Contains(value, "\\") || path.IsAbs(value) {
		return "", errors.New("invalid repository path")
	}
	p := path.Clean(value)
	if p == ".." || strings.HasPrefix(p, "../") {
		return "", errors.New("invalid repository path")
	}
	return p, nil
}
