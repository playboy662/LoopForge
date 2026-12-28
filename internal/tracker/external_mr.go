package tracker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitegress"
)

// GitHTTPCredentialStore is implemented by a ProjectAuthStore that keeps
// users' per-host Git HTTP credentials.
type GitHTTPCredentialStore interface {
	GitHTTPCredentialForHost(ctx context.Context, userID int64, host string) (domain.GitHTTPCredentialSecret, bool)
}

// refreshExternalDelivery refreshes a GitHub Enterprise PR or GitLab MR with
// the Git HTTP credential of the user who registered it. Without one the row
// is left as is: ok is false and there is no error.
func (s *Service) refreshExternalDelivery(store MRDeliveryStore, row domain.MRDeliveryState) (ok bool, err error) {
	platform, host, path, valid := domain.ExternalMRProject(row.MRProject)
	if strings.HasPrefix(row.MRProject, "github:") {
		info, ok := domain.ParseRepositoryURL("https://github.com/" + strings.TrimPrefix(row.MRProject, "github:"))
		if ok && info.Project == row.MRProject {
			platform, host, path, valid = domain.GitPlatformGitHub, "github.com", strings.TrimPrefix(row.MRProject, "github:"), true
		}
	}
	if !valid || row.MRIID <= 0 {
		return false, fmt.Errorf("invalid MR project %q", row.MRProject)
	}
	creds, _ := s.projectAuthStore().(GitHTTPCredentialStore)
	if creds == nil || row.RegisteredBy <= 0 {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cred, found := creds.GitHTTPCredentialForHost(ctx, row.RegisteredBy, host)
	if !found || cred.Token == "" || cred.Platform != platform {
		return false, nil
	}
	var state, target string
	var mergedAt time.Time
	if platform == domain.GitPlatformGitLab {
		var mr struct {
			State        string     `json:"state"`
			TargetBranch string     `json:"target_branch"`
			MergedAt     *time.Time `json:"merged_at"`
		}
		if err := s.gitHostGet(ctx, store.PlatformGitHTTPSAddresses, cred, "/projects/"+url.PathEscape(path)+"/merge_requests/"+strconv.Itoa(row.MRIID), &mr); err != nil {
			return false, err
		}
		if mr.State == "locked" {
			mr.State = "opened"
		}
		state, target = normalizeMRState(mr.State), mr.TargetBranch
		if mr.MergedAt != nil && state == "merged" {
			mergedAt = mr.MergedAt.UTC()
		}
	} else {
		var p githubPull
		if err := s.gitHostGet(ctx, store.PlatformGitHTTPSAddresses, cred, "/repos/"+path+"/pulls/"+strconv.Itoa(row.MRIID), &p); err != nil {
			return false, err
		}
		d := p.delivery(row.MRProject)
		state, target, mergedAt = d.GongfengState, d.TargetBranch, p.mergedAt()
	}
	if state == "" {
		return false, fmt.Errorf("%s returned no state for %s!%d", host, row.MRProject, row.MRIID)
	}
	return true, store.UpdateMRDeliveryState(row.MRProject, row.MRIID, state, target, mergedAt, time.Now().UTC())
}

func (s *Service) gitHostGet(ctx context.Context, lookup gitegress.HTTPSHostLookup, cred domain.GitHTTPCredentialSecret, path string, out any) error {
	return s.gitHostJSON(ctx, lookup, cred, http.MethodGet, path, nil, out)
}
func (s *Service) gitHostJSON(ctx context.Context, lookup gitegress.HTTPSHostLookup, cred domain.GitHTTPCredentialSecret, method, path string, data any, out any) error {
	base, client := cred.APIBase(), gitegress.Client(lookup)
	if cred.Host == "github.com" && s.githubAPIBase != "" {
		base, client = s.githubAPIBase, http.DefaultClient
	}
	if s.gitHostAPIBase != "" {
		base, client = s.gitHostAPIBase, http.DefaultClient
	}
	if base == "" {
		return fmt.Errorf("%s has no API the platform can call", cred.Host)
	}
	var body io.Reader
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(cred.APIAuthHeader())
	if cred.Platform == domain.GitPlatformGitHub {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s request failed: %w", cred.Host, err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("%s returned HTTP %d; check the registering user's Git access token for this host", cred.Host, res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
}

// gitLabBranchMRs uses the same authenticated, host-scoped transport as MR sync.
// A fork with the same branch name does not represent the pushed work branch.
func (s *Service) gitLabBranchMRs(q domain.BranchMRQuery, host, path string) ([]domain.DeliveryMR, error) {
	store, ok := s.projectAuthStore().(interface {
		GitHTTPCredentialStore
		MRDeliveryStore
	})
	if !ok || q.ResponsibleUserID <= 0 || q.ProjectID == "" {
		return nil, fmt.Errorf("GitLab MR lookup requires a project and responsible user")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	credential, ok := store.GitHTTPCredentialForHost(ctx, q.ResponsibleUserID, host)
	if !ok || credential.Platform != domain.GitPlatformGitLab || credential.Host != host || credential.Token == "" {
		return nil, fmt.Errorf("missing GitLab authorization for %s", host)
	}
	query := url.Values{"source_branch": {q.SourceBranch}, "target_branch": {q.TargetBranch}, "scope": {"all"}, "per_page": {"100"}}
	var items []struct {
		IID        int
		State, SHA string
		Source     string     `json:"source_branch"`
		Target     string     `json:"target_branch"`
		SourceID   int64      `json:"source_project_id"`
		TargetID   int64      `json:"target_project_id"`
		WebURL     string     `json:"web_url"`
		MergedAt   *time.Time `json:"merged_at"`
	}
	if err := s.gitHostGet(ctx, store.PlatformGitHTTPSAddresses, credential, "/projects/"+url.PathEscape(path)+"/merge_requests?"+query.Encode(), &items); err != nil {
		return nil, err
	}
	var result []domain.DeliveryMR
	for _, m := range items {
		if m.SourceID <= 0 || m.SourceID != m.TargetID || m.Source != q.SourceBranch || m.Target != q.TargetBranch || m.IID <= 0 || m.WebURL != domain.GongfengMRURL(q.RemoteProject, m.IID) || m.SHA == "" {
			continue
		}
		if m.State == "merged" && (m.MergedAt == nil || m.MergedAt.IsZero()) {
			continue
		}
		result = append(result, domain.DeliveryMR{Project: q.RemoteProject, IID: m.IID, URL: m.WebURL, TargetBranch: m.Target, State: m.State, HeadSHA: m.SHA})
	}
	return result, nil
}

// MergeTestedGitLab is used only after the delivery owner's acceptance.
// Never repeat a write on an uncertain result. GitLab enforces merge rules
// and checks the source SHA again atomically when processing the PUT.
func (s *Service) MergeTestedGitLab(ctx context.Context, q domain.BranchMRQuery, sha string) (string, error) {
	platform, host, path, valid := domain.ExternalMRProject(q.RemoteProject)
	store, ok := s.projectAuthStore().(interface {
		GitHTTPCredentialStore
		MRDeliveryStore
	})
	if !ok || !valid || platform != domain.GitPlatformGitLab || q.ProjectID == "" || q.ResponsibleUserID <= 0 || !domain.ValidGitBranchName(q.SourceBranch) || !domain.ValidGitBranchName(q.TargetBranch) || q.SourceBranch == q.TargetBranch || len(sha) != 40 || strings.Trim(sha, "0123456789abcdef") != "" {
		return "", fmt.Errorf("invalid GitLab delivery scope")
	}
	cred, ok := store.GitHTTPCredentialForHost(ctx, q.ResponsibleUserID, host)
	if !ok || cred.Platform != platform || cred.Host != host || cred.Token == "" {
		return "", fmt.Errorf("GitLab project authorization unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	call := func(method, rel string, data, out any) error {
		return s.gitHostJSON(ctx, store.PlatformGitHTTPSAddresses, cred, method, "/projects/"+url.PathEscape(path)+rel, data, out)
	}
	branch := func(name string, protected bool) (string, error) {
		var ref struct {
			Name      string
			Protected bool
			Commit    struct{ ID string }
		}
		if err := call("GET", "/repository/branches/"+url.PathEscape(name), nil, &ref); err != nil {
			return "", err
		}
		if ref.Name != name || ref.Protected != protected || ref.Commit.ID == "" {
			return "", fmt.Errorf("GitLab branch protection or identity mismatch")
		}
		return ref.Commit.ID, nil
	}
	source, err := branch(q.SourceBranch, false)
	if err != nil {
		return "", err
	}
	if source != sha {
		return "", fmt.Errorf("GitLab source is not the tested commit")
	}
	if _, err := branch(q.TargetBranch, true); err != nil {
		return "", err
	}
	type response struct {
		IID        int
		Source     string     `json:"source_branch"`
		Target     string     `json:"target_branch"`
		From       int64      `json:"source_project_id"`
		To         int64      `json:"target_project_id"`
		URL        string     `json:"web_url"`
		Merge      string     `json:"merge_commit_sha"`
		Detail     string     `json:"detailed_merge_status"`
		MergedAt   *time.Time `json:"merged_at"`
		State, SHA string
	}
	var found []response
	query := url.Values{"source_branch": {q.SourceBranch}, "target_branch": {q.TargetBranch}, "scope": {"all"}}
	if err := call("GET", "/merge_requests?"+query.Encode(), nil, &found); err != nil {
		return "", err
	}
	var m response
	switch len(found) {
	case 0:
		if err := call("POST", "/merge_requests", map[string]any{"source_branch": q.SourceBranch, "target_branch": q.TargetBranch, "title": "交付已验收的工作分支 " + q.SourceBranch, "remove_source_branch": false, "squash": false}, &m); err != nil {
			return "", err
		}
	case 1:
		m = found[0]
	default:
		return "", fmt.Errorf("ambiguous GitLab merge requests")
	}
	iid := m.IID
	pathMR := "/merge_requests/" + strconv.Itoa(iid)
	check := func() bool {
		return iid > 0 && m.IID == iid && m.From > 0 && m.From == m.To && m.Source == q.SourceBranch && m.Target == q.TargetBranch && m.URL == domain.GongfengMRURL(q.RemoteProject, iid) && m.SHA == sha
	}
	if !check() {
		return "", fmt.Errorf("unexpected GitLab MR or source commit")
	}
	submitted := false
	for {
		m = response{}
		if err := call("GET", pathMR, nil, &m); err != nil {
			return "", err
		}
		if !check() {
			return "", fmt.Errorf("GitLab MR changed")
		}
		if m.State == "merged" && m.MergedAt != nil && !m.MergedAt.IsZero() {
			target, err := branch(q.TargetBranch, true)
			if err != nil {
				return "", err
			}
			if target != m.Merge && target != sha {
				return "", fmt.Errorf("target is not the verified GitLab merge result")
			}
			return m.URL, nil
		}
		if !submitted && m.State == "opened" && m.Detail == "mergeable" {
			var result response
			if err := call("PUT", pathMR+"/merge", map[string]any{"sha": sha, "should_remove_source_branch": false, "squash": false}, &result); err != nil {
				return "", err
			}
			submitted = true
		} else if !(submitted && (m.State == "opened" || m.State == "locked") || m.State == "opened" && (m.Detail == "checking" || m.Detail == "preparing" || m.Detail == "unchecked")) {
			return "", fmt.Errorf("GitLab merge unavailable: %s/%s", m.State, m.Detail)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
