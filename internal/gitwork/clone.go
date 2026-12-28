package gitwork

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"agentflow/internal/procwatch"
)

// All managed checkouts use the same transfer policy, including legacy callers.
type CloneOptions struct {
	SingleBranch bool
	Shallow      bool
}

func (CloneOptions) command(_ bool, args ...string) []string {
	// Local paths otherwise bypass upload-pack and ignore --depth.
	return append([]string{"clone", "--progress", "--no-local", "--single-branch", "--depth=1", "--no-tags"}, args...)
}

func WatchClone(ctx context.Context, workspace string, watch procwatch.Options, options CloneOptions, args ...string) (string, error) {
	var tail string
	err := procwatch.WithinTimeout(ctx, watch, func(ctx context.Context) error {
		var err error
		tail, err = Watch(ctx, workspace, watch, options.command(false, args...)...)
		if err != nil && strings.Contains(strings.ToLower(tail+err.Error()), "does not support shallow") {
			return fmt.Errorf("远端不支持深度 1，已停止，未改用完整克隆: %w", err)
		}
		return err
	})
	return tail, err
}

var commitID = regexp.MustCompile("^(?:[a-fA-F0-9]{40}|[a-fA-F0-9]{64})$")

// PinnedCommit accepts full object IDs only. Short hashes may be branch names.
func PinnedCommit(ref string) bool { return commitID.MatchString(ref) }

// CheckoutPinnedCommit never substitutes the advertised default branch for an
// unavailable object. The private tracking ref lets baseline recording use the
// same lookup as a normal branch without following any moving remote head.
func CheckoutPinnedCommit(ctx context.Context, workspace, remote, ref string, watch procwatch.Options) error {
	if !PinnedCommit(ref) {
		return fmt.Errorf("invalid pinned commit")
	}
	if err := ValidateRemoteURL(remote, true); err != nil {
		return err
	}
	return procwatch.WithinTimeout(ctx, watch, func(ctx context.Context) error {
		init := []string{"init", "-q"}
		if len(ref) == 64 {
			init = append(init, "--object-format=sha256")
		}
		if _, err := C(ctx, workspace, init...); err != nil {
			return err
		}
		if _, err := C(ctx, workspace, "config", "remote.origin.url", remote); err != nil {
			return err
		}
		if _, err := Watch(ctx, workspace, watch, "fetch", "--depth=1", "--no-tags", "--progress", "origin", ref); err != nil {
			return fmt.Errorf("指定提交 %s 无法按深度 1 获取: %w", ref, err)
		}
		if got, ok := RevParse(ctx, workspace, "FETCH_HEAD"); !ok || !strings.EqualFold(got, ref) {
			return fmt.Errorf("指定提交 %s 与实际拉取结果不符", ref)
		}
		if _, err := C(ctx, workspace, "update-ref", "refs/remotes/origin/"+ref, ref); err != nil {
			return err
		}
		_, err := C(ctx, workspace, "checkout", "--detach", "--quiet", ref)
		return err
	})
}
