package gitwork

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"agentflow/internal/domain"
)

// HTTPCredential authenticates exactly one HTTP(S) endpoint. The map containing it
// belongs to a live execution; it is never written to a checkout or git config.
type HTTPCredential struct {
	Username string
	Token    string
}

type httpCredentialsKey struct{}
type httpRemoteKey struct{}

// WithHTTPCredentials binds the only HTTP(S) credentials this execution may use.
// Empty and nil maps deliberately provide no credentials.
func WithHTTPCredentials(ctx context.Context, credentials map[string]HTTPCredential) context.Context {
	return context.WithValue(ctx, httpCredentialsKey{}, credentials)
}

// WithHTTPRemote identifies the repository for commands such as fetch origin,
// whose arguments do not contain its URL. Explicit URL arguments take priority.
func WithHTTPRemote(ctx context.Context, remote string) context.Context {
	return context.WithValue(ctx, httpRemoteKey{}, remote)
}

func httpCredentialForCommand(ctx context.Context, args []string) (credential HTTPCredential, endpoint domain.GitHTTPEndpoint, remoteURL *url.URL) {
	credentials, _ := ctx.Value(httpCredentialsKey{}).(map[string]HTTPCredential)
	if len(credentials) == 0 {
		return HTTPCredential{}, domain.GitHTTPEndpoint{}, nil
	}
	remote, _ := ctx.Value(httpRemoteKey{}).(string)
	for _, arg := range args {
		lower := strings.ToLower(arg)
		if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") {
			remote = arg
			break
		}
		// A refspec such as HEAD:refs/heads/topic is also accepted by Git's
		// loose scp syntax. Use only explicit, managed SSH addresses here.
		if strings.Contains(arg, "://") && IsSSHReference(arg) {
			return
		}
		if strings.Contains(arg, "@") {
			if _, err := ParseSSHRemote(arg); err == nil {
				return
			}
		}
	}
	u, err := url.Parse(remote)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return HTTPCredential{}, domain.GitHTTPEndpoint{}, nil
	}
	endpoint, err = domain.ParseGitHTTPEndpoint(u.Scheme + "://" + u.Host)
	if err != nil {
		return HTTPCredential{}, domain.GitHTTPEndpoint{}, nil
	}
	credential = credentials[endpoint.Scope()]
	if credential.Username == "" {
		credential.Username = "x-access-token"
	}
	return credential, endpoint, u
}

const (
	gitHTTPHostEnv    = "AGENTFLOW_GIT_HTTP_HOST"
	gitHTTPURLHostEnv = "AGENTFLOW_GIT_HTTP_URL_HOST"
	gitHTTPSchemeEnv  = "AGENTFLOW_GIT_HTTP_SCHEME"
)

// scopedCredentialHelper accepts Git's protocol, rather than returning a
// password to every host a redirect, submodule or checkout might request.
func scopedCredentialHelper() string {
	return `!f() {
		test "$1" = get || exit 0
		protocol= host=
		while IFS= read -r line && test -n "$line"; do
			case "$line" in
				protocol=*) protocol=${line#protocol=} ;;
				host=*) host=${line#host=} ;;
			esac
		done
		test "$protocol" = "$` + gitHTTPSchemeEnv + `" || exit 0
		host=$(printf '%s' "$host" | tr '[:upper:]' '[:lower:]')
		case "$protocol" in
			http) port=80 ;;
			https) port=443 ;;
			*) exit 0 ;;
		esac
		urlhost=$` + gitHTTPURLHostEnv + `
		case "${host%:$port}" in
			"$` + gitHTTPHostEnv + `"|"${urlhost%:$port}")
				printf 'username=%s\npassword=%s\n' "$` + gitHTTPUserEnv + `" "$` + gitHTTPPassEnv + `" ;;
		esac
	}; f`
}

func scopedHTTPAuthArgs(credential HTTPCredential) []string {
	args := []string{"-c", "credential.helper="}
	if credential.Token != "" {
		args = append(args, "-c", "credential.helper="+scopedCredentialHelper())
	}
	return args
}

func privateHTTPHome(ctx context.Context) (string, func(), error) {
	if UsesSSH(ctx) {
		return "", func() {}, nil
	}
	home, err := os.MkdirTemp("", "loopforge-git-home-")
	return home, func() { _ = os.RemoveAll(home) }, err
}

func redactContextGitSecrets(ctx context.Context, text string) string {
	credentials, _ := ctx.Value(httpCredentialsKey{}).(map[string]HTTPCredential)
	for _, credential := range credentials {
		text = Redact(text, credential.Token)
	}
	return text
}

// RequireHTTPDelivery checks only the frozen grant for the selected remote.
// SSH, file remotes and ordinary anonymous checkouts use their existing path.
func RequireHTTPDelivery(remote string, snapshot map[string]domain.GitHTTPExecutionCredential) error {
	endpoint, ok := GitHTTPRemoteEndpoint(remote)
	if !ok {
		if scheme, _, found := strings.Cut(strings.ToLower(strings.TrimSpace(remote)), "://"); found && (scheme == "http" || scheme == "https") {
			return fmt.Errorf("不支持的 Git HTTP(S) 目标，请检查地址及主机授权")
		}
		return nil
	}
	host := endpoint.Scope()
	cred, ok := snapshot[host]
	if !ok {
		return fmt.Errorf("%s 未配置本次执行所需的 Git 访问令牌，请检查个人设置中的协议、主机、端口及 HTTP 主机授权后重试", host)
	}
	if cred.Host != host || strings.TrimSpace(cred.Token) == "" || (!cred.ExpiresAt.IsZero() && !cred.ExpiresAt.After(time.Now())) {
		return fmt.Errorf("%s Git 访问令牌已失效或目标不匹配，请更新个人设置后重试", host)
	}
	return nil
}

// ProbeHTTPDelivery performs a read-only check on the execution host. An
// anonymous response cannot establish write access or branch permissions.
func ProbeHTTPDelivery(ctx context.Context, dir, remote string, snapshot map[string]domain.GitHTTPExecutionCredential) error {
	if err := RequireHTTPDelivery(remote, snapshot); err != nil {
		return err
	}
	ep, ok := GitHTTPRemoteEndpoint(remote)
	if !ok {
		return nil
	}
	u, err := url.Parse(remote)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("请使用不含凭据或查询参数的 Git HTTP(S) 仓库地址")
	}
	if dir != "" {
		target, err := Run(ctx, dir, "remote", "get-url", "--push", "--all", "origin")
		if err != nil || strings.TrimSpace(target) != remote {
			return fmt.Errorf("工作区推送目标与绑定仓库不一致，请核对 origin，已保留本地改动")
		}
	}
	if dir == "" {
		dir, err = os.MkdirTemp("", "loopforge-git-preflight-")
		if err != nil {
			return fmt.Errorf("无法创建 Git 预检目录")
		}
		defer os.RemoveAll(dir)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cred := snapshot[ep.Scope()]
	ctx = WithHTTPCredentials(ctx, map[string]HTTPCredential{ep.Scope(): {Username: cred.GitUsername(), Token: cred.Token}})
	_, err = Run(ctx, dir, "-c", "http.followRedirects=false", "ls-remote", "--", remote, "HEAD")
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	for _, hint := range []string{"authentication failed", "401", "403", "access denied", "could not read username", "authorization failed"} {
		if strings.Contains(msg, hint) {
			return fmt.Errorf("%s Git 访问令牌已失效或仓库权限不足，请更新个人设置后重试，已保留工作区改动", ep.Scope())
		}
	}
	return fmt.Errorf("%s Git 仓库预检读取失败，请检查仓库路径、网络及访问权限后重试，已保留工作区改动", ep.Scope())
}
