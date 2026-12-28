package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// mrPendingCommand prints the work branch tip on origin and how many commits
// it carries (unknown ancestry still requires MR verification) beyond the run's target branch; "- 0" when it was never pushed.
const mrPendingCommand = `refs="$(git ls-remote origin "refs/heads/$AGENTFLOW_WORK_BRANCH")" || exit 2
tip="$(printf '%s\n' "$refs" | cut -f1)"
if [ -z "$tip" ]; then echo "- 0"; exit 0; fi
base="refs/remotes/origin/$AGENTFLOW_BASE_BRANCH"
if ! git cat-file -e "$tip^{commit}" 2>/dev/null || ! git merge-base "$tip" "$base" >/dev/null 2>&1; then
  printf '%s unknown\n' "$tip"
  exit 0
fi
ahead="$(git rev-list --count "$tip" --not "$base")" || exit 2
printf '%s %s\n' "$tip" "$ahead"`

// errMRUnverifiable marks MR problems another agent iteration cannot fix: the
// host cannot be queried, so a person has to confirm the MR.
var errMRUnverifiable = errors.New("MR cannot be verified on the hosting platform")

// pushedWork is a repository's work branch tip on origin and how many commits
// it carries (unknown ancestry still requires MR verification) beyond the run's target branch.
type pushedWork struct {
	Tip   string
	Ahead int
}

// verifyRunMRs implements mode=mr gates. Every writable repository whose work
// branch on origin carries commits beyond the run's target branch needs an MR
// from that work branch into that target branch that carries the pushed tip:
// an open MR whose head is the tip (or whose host reports no head), or a
// merged MR whose head is the tip. An earlier MR merged before this run's
// pushes does not count.
//
// The lookup runs in the run's execution context: its project and gitToken,
// the credential the run pushed with.
func (e *Engine) verifyRunMRs(run domain.Run, gitToken string, pending func(domain.RepositoryContext) (pushedWork, error)) error {
	var problems []string
	unverifiable := false
	for _, rc := range run.RepositoryContexts() {
		work := writableWorkBranch(rc)
		if work == "" {
			continue
		}
		label := strings.TrimSpace(rc.Name)
		if label == "" {
			label = rc.RepositoryID
		}
		base := repositoryBaseBranch(rc)
		pushed, err := pending(rc)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s：无法读取远端工作分支 %s：%v", label, work, err))
			continue
		}
		if pushed.Ahead == 0 {
			continue
		}
		project := strings.TrimSpace(rc.GongfengProjectID)
		if managedDelivery(run.WorkflowSnapshot) && run.WorkflowSnapshot.ID == repo.DeliveryAcceptanceID {
			project = deliveryRemoteProject(rc)
		}
		if e.FindBranchMRsInto == nil || project == "" {
			problems = append(problems, fmt.Sprintf("%s：托管平台不支持自动核验 MR，请人工确认已创建 %s → %s 的 MR", label, work, base))
			unverifiable = true
			continue
		}
		lookupToken := gitToken
		if strings.HasPrefix(project, domain.MRProjectGitLab) {
			lookupToken = ""
		}
		mrs, err := e.FindBranchMRsInto(domain.BranchMRQuery{ProjectID: run.ExecutionContext.ProjectID, RemoteProject: project, SourceBranch: work, TargetBranch: base, GitToken: lookupToken, ResponsibleUserID: run.ExecutionContext.ResponsibleUserID})
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s：查询 %s → %s 的 MR 失败：%v", label, work, base, err))
			unverifiable = true
			continue
		}
		if problem := mrCoverageProblem(mrs, pushed.Tip); problem != "" {
			problems = append(problems, fmt.Sprintf("%s：%s → %s %s", label, work, base, problem))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	err := errors.New(strings.Join(problems, "；"))
	if unverifiable {
		return fmt.Errorf("%w：%w", errMRUnverifiable, err)
	}
	return err
}

// mrCoverageProblem returns "" when one of mrs carries tip, else what is wrong.
func mrCoverageProblem(mrs []domain.DeliveryMR, tip string) string {
	var stale, merged []string
	closed := 0
	for _, mr := range mrs {
		head := strings.TrimSpace(mr.HeadSHA)
		switch deliveryMRState(mr) {
		case "opened":
			if head == "" || head == tip {
				return ""
			}
			stale = append(stale, fmt.Sprintf("%s 的源提交是 %s", mr.URL, head))
		case "merged":
			if head == tip {
				return ""
			}
			merged = append(merged, mr.URL)
		default:
			closed++
		}
	}
	switch {
	case len(stale) > 0:
		return fmt.Sprintf("的 MR 还没有包含远端工作分支的 %s：%s", tip, strings.Join(stale, "，"))
	case len(merged) > 0:
		return fmt.Sprintf("只有已合并的 MR %s，不包含本轮推送的 %s，需要创建新的 MR", strings.Join(merged, "，"), tip)
	case closed > 0:
		return "的 MR 已关闭，需要重新打开或创建新的 MR"
	default:
		return "在托管平台上没有 MR/PR，需要创建"
	}
}

func deliveryMRState(mr domain.DeliveryMR) string {
	state := strings.TrimSpace(mr.GongfengState)
	if state == "" {
		state = strings.TrimSpace(mr.State)
	}
	if state == "reopened" {
		return "opened"
	}
	return state
}

func parseMRPending(output string) (pushedWork, error) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	fields := strings.Fields(last)
	if len(fields) != 2 {
		return pushedWork{}, fmt.Errorf("unexpected output %q", last)
	}
	// Do not deepen a checkout just to count commits. Only a proven zero
	// skips the MR gate. Otherwise verify the advertised tip on the host.
	if fields[1] == "unknown" && fields[0] != "-" {
		return pushedWork{Tip: fields[0], Ahead: -1}, nil
	}
	n, err := strconv.Atoi(fields[1])
	if err != nil {
		return pushedWork{}, fmt.Errorf("unexpected output %q", last)
	}
	return pushedWork{Tip: fields[0], Ahead: n}, nil
}

// Only derive an external project from the frozen HTTPS checkout. Never route a
// credential lookup using an agent-supplied link.
func deliveryRemoteProject(rc domain.RepositoryContext) string {
	if rc.Provider != domain.RepositoryProviderHTTPS {
		return strings.TrimSpace(rc.GongfengProjectID)
	}
	raw := strings.TrimSuffix(strings.TrimSuffix(rc.CloneURL, "/"), ".git")
	if !strings.HasPrefix(raw, "https://") {
		return ""
	}
	project := domain.MRProjectGitLab + strings.TrimPrefix(raw, "https://")
	if _, _, _, ok := domain.ExternalMRProject(project); !ok {
		return ""
	}
	return project
}

// Commit ancestry is checked separately by the delivery script. A direct push
// to the target branch must never stand in for the reviewed merge request.
func (e *Engine) verifyDeliveryMerge(run domain.Run, token string) error {
	var development struct {
		Ready    bool
		Versions map[string]string
	}
	var receipt string
	for _, a := range currentNodeArtifacts(run) {
		if a.RepositoryDir != "" || a.SHA256 != sha256Hex([]byte(a.Content)) {
			continue
		}
		if a.Path == "delivery/development.json" && a.NodeID == deliveryInputNode {
			if development.Versions != nil || json.Unmarshal([]byte(a.Content), &development) != nil {
				return errMRUnverifiable
			}
		}
		if a.Path == "delivery/mr-body.md" && a.NodeID == "mr" {
			if receipt != "" {
				return errMRUnverifiable
			}
			receipt = a.Content
		}
	}
	if !development.Ready || len(development.Versions) == 0 || receipt == "" || e.FindBranchMRsInto == nil {
		return errMRUnverifiable
	}
	for _, rc := range run.RepositoryContexts() {
		sha, ok := development.Versions[rc.RepositoryID]
		if !ok {
			continue
		}
		project := deliveryRemoteProject(rc)
		work, base := writableWorkBranch(rc), repositoryBaseBranch(rc)
		if project == "" || work == "" || base == "" || work == base || len(sha) != 40 && len(sha) != 64 || strings.Trim(sha, "0123456789abcdef") != "" {
			return errMRUnverifiable
		}
		query := domain.BranchMRQuery{ProjectID: run.ExecutionContext.ProjectID, RemoteProject: project, SourceBranch: work, TargetBranch: base, ResponsibleUserID: run.ExecutionContext.ResponsibleUserID}
		if strings.HasPrefix(project, "github:") {
			query.GitToken = token
		}
		items, err := e.FindBranchMRsInto(query)
		if err != nil {
			return fmt.Errorf("%w: %w", errMRUnverifiable, err)
		}
		for _, mr := range items {
			if mr.Project != project || mr.IID <= 0 || mr.URL != domain.GongfengMRURL(project, mr.IID) || mr.HeadSHA != sha || !domain.SameGitBranch(mr.TargetBranch, base) || deliveryMRState(mr) != "merged" {
				continue
			}
			for _, word := range strings.Fields(receipt) {
				if strings.Trim(word, "()[]<>。，,。") == mr.URL || strings.HasSuffix(word, "]("+mr.URL+")") {
					delete(development.Versions, rc.RepositoryID)
					break
				}
			}
		}
	}
	if len(development.Versions) > 0 {
		return fmt.Errorf("%w: 交付记录缺少与本次受测提交一致的已合并请求链接", errMRUnverifiable)
	}
	return nil
}
