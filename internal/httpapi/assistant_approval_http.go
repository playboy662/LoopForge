package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

// approvalEgressAllowCIDRsEnv lists comma-separated CIDR networks that the
// control plane's approval HTTP reviewer and custom-API model prober may dial
// even when they are non-public (for example an internal model gateway).
const approvalEgressAllowCIDRsEnv = "AGENTFLOW_APPROVAL_EGRESS_ALLOW_CIDRS"

var approvalNonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("2001:db8::/32"),
}

// approvalHTTPClientFactory creates an egress-guarded HTTP client for each
// call so allowlist changes take effect without reusing stale connections.
var approvalHTTPClientFactory = newApprovalEgressClient

func newApprovalEgressClient(timeout time.Duration) *http.Client {
	return newApprovalEgressClientWithResolver(timeout, approvalAllowedEgressPrefixes(), nil)
}

type approvalPlaintextHTTPKey struct{}

type approvalEgressTransport struct {
	base http.RoundTripper
}

func (t approvalEgressTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL != nil && strings.EqualFold(req.URL.Scheme, "http") {
		req = req.Clone(context.WithValue(req.Context(), approvalPlaintextHTTPKey{}, true))
	}
	return t.base.RoundTrip(req)
}

func newApprovalEgressClientWithResolver(timeout time.Duration, allowed []netip.Prefix, resolver *net.Resolver) *http.Client {
	if timeout <= 0 {
		timeout = assistantApprovalMaxTimeout
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           approvalEgressDialContext(allowed, resolver),
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: approvalEgressTransport{base: transport},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// approvalEgressDialContext enforces checkApprovalEgressAddress on every
// resolved IP and records any policy rejection per dial attempt. When a
// multi-address dial fails overall, Go's net.Dialer may return only the first
// ordinary connection error and discard a subsequent address's Control error;
// surfacing the recorded policy rejection ensures callers never treat a
// policy-blocked host as an ordinary failure and fall back to a local CLI.
func approvalEgressDialContext(allowed []netip.Prefix, resolver *net.Resolver) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		plaintextHTTP, _ := ctx.Value(approvalPlaintextHTTPKey{}).(bool)
		var mu sync.Mutex
		var blocked error
		dialer := &net.Dialer{
			Timeout:  10 * time.Second,
			Resolver: resolver,
			Control: func(_, address string, _ syscall.RawConn) error {
				err := checkApprovalEgressAddress(address, allowed, plaintextHTTP)
				if err != nil {
					mu.Lock()
					if blocked == nil {
						blocked = err
					}
					mu.Unlock()
				}
				return err
			},
		}
		conn, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			mu.Lock()
			policyErr := blocked
			mu.Unlock()
			if policyErr != nil {
				return nil, policyErr
			}
			return nil, err
		}
		return conn, nil
	}
}

func approvalAllowedEgressPrefixes() []netip.Prefix {
	var out []netip.Prefix
	for _, raw := range strings.Split(os.Getenv(approvalEgressAllowCIDRsEnv), ",") {
		if prefix, err := netip.ParsePrefix(strings.TrimSpace(raw)); err == nil {
			out = append(out, prefix.Masked())
		}
	}
	return out
}

func checkApprovalEgressAddress(address string, allowed []netip.Prefix, plaintextHTTP bool) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return errApprovalPolicyBlocked{msg: fmt.Sprintf("审查接口连接地址无效 %q", address)}
	}
	ip := ap.Addr().Unmap()
	for _, prefix := range allowed {
		if prefix.Contains(ip) {
			return nil
		}
	}
	if !approvalIsPublicIP(ip) {
		return errApprovalPolicyBlocked{msg: fmt.Sprintf("审查接口不允许访问私有或本地地址 %s（如需访问内网网关，请配置 %s）", ip, approvalEgressAllowCIDRsEnv)}
	}
	if plaintextHTTP {
		return errApprovalPolicyBlocked{msg: fmt.Sprintf("审查接口对公网地址 %s 仅允许使用 https://（如需通过 http:// 访问内网网关，请配置 %s）", ip, approvalEgressAllowCIDRsEnv)}
	}
	return nil
}

func approvalIsPublicIP(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, prefix := range approvalNonPublicPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// errApprovalPolicyBlocked marks a control-plane egress or redirect policy
// rejection. Unlike ordinary transport failures, it aborts the review
// immediately without falling back to spawning a local CLI with the same
// credentials/Base URL or trying alternative candidates.
type errApprovalPolicyBlocked struct {
	msg string
}

func (e errApprovalPolicyBlocked) Error() string { return e.msg }

// An attempted inference must never cascade into another candidate or CLI.
type errApprovalStopped struct {
	msg string
}

func (e errApprovalStopped) Error() string { return e.msg }

type approvalHTTPTarget struct {
	Protocol string
	Endpoint string
	APIKey   string
	Model    string
	authMode string
}

func resolveApprovalHTTPTarget(user domain.User, model string) (approvalHTTPTarget, bool) {
	engine, modelID := assistantModelEngine(strings.TrimSpace(model))
	modelID = strings.TrimSpace(modelID)
	// CLI default aliases (e.g. "codex:default", "claude-code:default") and
	// Claude Code's short CLI aliases are resolved by the CLI itself and are
	// not raw upstream model IDs, so skip direct HTTP and let the CLI run.
	if modelID == "" || strings.EqualFold(modelID, assistantDefaultModel) {
		return approvalHTTPTarget{}, false
	}
	if engine == assistantEngineClaude {
		switch strings.ToLower(modelID) {
		case "sonnet", "haiku", "opus":
			return approvalHTTPTarget{}, false
		}
	}
	if engine == runtime.AgentCLIAntigravity {
		for _, alias := range executorModelCatalogs("", assistantModelCatalog{})[engine].Models {
			if modelID == alias.ID {
				return approvalHTTPTarget{}, false
			}
		}
	}
	var protocol, baseURL, apiKey string
	var authMode string
	switch engine {
	case assistantEngineClaude:
		apiKey, authMode = domain.SplitClaudeCodeCredential(user.ClaudeCodeAPIKey)
		baseURL = strings.TrimSpace(user.ClaudeCodeBaseURL)
		protocol = runtime.AgentCLIProtocolMessages
	case assistantEngineCodex:
		apiKey = strings.TrimSpace(user.CodexAPIKey)
		baseURL = strings.TrimSpace(user.CodexBaseURL)
		protocol = runtime.AgentCLIProtocolResponses
	case assistantEngineCodeBuddy, runtime.AgentCLICursor:
		return approvalHTTPTarget{}, false
	default:
		if !runtime.IsAgentCLI(engine) {
			return approvalHTTPTarget{}, false
		}
		cred := user.AgentCLICredentials[engine]
		apiKey = strings.TrimSpace(cred.APIKey)
		baseURL = strings.TrimSpace(cred.BaseURL)
		protocol = runtime.AgentCLIProtocol(engine, cred.Protocol)
		if baseURL == "" {
			switch {
			case engine == runtime.AgentCLIDeepSeek:
				baseURL = "https://api.deepseek.com/v1"
				protocol = runtime.AgentCLIProtocolChat
			case protocol == runtime.AgentCLIProtocolGemini:
				baseURL = "https://generativelanguage.googleapis.com"
			default:
				return approvalHTTPTarget{}, false
			}
		}
	}
	target, ok := buildApprovalHTTPTarget(protocol, baseURL, apiKey, modelID)
	if ok {
		target.authMode = authMode
	}
	return target, ok
}

func resolveApprovalCustomAPITarget(cfg domain.ApprovalReviewAPIConfig) (approvalHTTPTarget, bool) {
	key, mode := approvalAPIAuth(cfg.Protocol, cfg.BaseURL, cfg.APIKey)
	target, ok := buildApprovalHTTPTarget(cfg.Protocol, cfg.BaseURL, key, cfg.Model)
	target.authMode = mode
	return target, ok
}

// Choose once, before sending credentials. Custom Messages proxies follow
// discovery's Bearer default. Explicit prefixes override the default.
func approvalAPIAuth(protocol, base, key string) (string, string) {
	key = strings.TrimSpace(key)
	if scheme, value, ok := strings.Cut(key, " "); ok {
		switch strings.ToLower(scheme) {
		case "bearer":
			return strings.TrimSpace(value), domain.ClaudeCodeAuthBearer
		case "x-api-key":
			if protocol == runtime.AgentCLIProtocolMessages {
				return strings.TrimSpace(value), domain.ClaudeCodeAuthAPIKey
			}
		}
	}
	if protocol == runtime.AgentCLIProtocolMessages {
		u, _ := url.Parse(strings.TrimSpace(base))
		if u != nil && u.Hostname() != "" && !strings.EqualFold(u.Hostname(), "api.anthropic.com") {
			return key, domain.ClaudeCodeAuthBearer
		}
		return key, domain.ClaudeCodeAuthAPIKey
	}
	return key, ""
}

func buildApprovalHTTPTarget(protocol, baseURL, apiKey, modelID string) (approvalHTTPTarget, bool) {
	protocol = strings.TrimSpace(protocol)
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	apiKey = strings.TrimSpace(apiKey)
	modelID = strings.TrimSpace(modelID)
	if apiKey == "" || modelID == "" {
		return approvalHTTPTarget{}, false
	}
	if baseURL == "" {
		switch protocol {
		case runtime.AgentCLIProtocolMessages:
			baseURL = "https://api.anthropic.com"
		case runtime.AgentCLIProtocolResponses, runtime.AgentCLIProtocolChat:
			baseURL = "https://api.openai.com/v1"
		case runtime.AgentCLIProtocolGemini:
			baseURL = "https://generativelanguage.googleapis.com"
		default:
			return approvalHTTPTarget{}, false
		}
	}
	if !strings.HasPrefix(baseURL, "https://") && !strings.HasPrefix(baseURL, "http://") {
		return approvalHTTPTarget{}, false
	}
	var endpoint string
	switch protocol {
	case runtime.AgentCLIProtocolMessages:
		switch {
		case strings.HasSuffix(baseURL, "/messages"):
			endpoint = baseURL
		case strings.HasSuffix(baseURL, "/v1"):
			endpoint = baseURL + "/messages"
		default:
			endpoint = baseURL + "/v1/messages"
		}
	case runtime.AgentCLIProtocolResponses:
		if strings.HasSuffix(baseURL, "/responses") {
			endpoint = baseURL
		} else {
			endpoint = baseURL + "/responses"
		}
	case runtime.AgentCLIProtocolChat:
		if strings.HasSuffix(baseURL, "/chat/completions") {
			endpoint = baseURL
		} else {
			endpoint = baseURL + "/chat/completions"
		}
	case runtime.AgentCLIProtocolGemini:
		modelPath := strings.TrimPrefix(modelID, "models/")
		switch {
		case strings.HasSuffix(baseURL, ":generateContent"):
			endpoint = baseURL
		case strings.HasSuffix(baseURL, "/v1beta"):
			endpoint = baseURL + "/models/" + url.PathEscape(modelPath) + ":generateContent"
		default:
			endpoint = baseURL + "/v1beta/models/" + url.PathEscape(modelPath) + ":generateContent"
		}
	default:
		return approvalHTTPTarget{}, false
	}
	return approvalHTTPTarget{
		Protocol: protocol,
		Endpoint: endpoint,
		APIKey:   apiKey,
		Model:    modelID,
	}, true
}

// runAssistantApprovalHTTP executes a direct, tool-free single-turn review call
// against OpenAI, Anthropic, or Gemini compatible endpoints, disabling
// reasoning/thinking first so reviews finish in ~1s with minimal tokens instead
// of cold-starting a full CLI subprocess.
func runAssistantApprovalHTTP(ctx context.Context, target approvalHTTPTarget, systemPrompt, prompt string) (assistantApprovalReview, error) {
	ctx, cancel := context.WithTimeout(ctx, assistantApprovalMaxTimeout)
	defer cancel()
	payloads := approvalHTTPPayloads(target.Protocol, target.Model, systemPrompt, prompt)
	// Compatibility negotiation and transient failures consume the same budget.
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return assistantApprovalReview{}, ctx.Err()
		}
		raw, status, after, err := postApprovalHTTP(ctx, target, payloads[0])
		var policy errApprovalPolicyBlocked
		if errors.As(err, &policy) {
			return assistantApprovalReview{}, policy
		}
		if ctx.Err() != nil {
			return assistantApprovalReview{}, ctx.Err()
		}
		var providerDelay time.Duration
		reason, retry := classifyApprovalFailure(status, raw, err, &providerDelay)
		if err == nil {
			text, parseErr := extractApprovalHTTPText(target.Protocol, raw)
			if parseErr == nil {
				if review, e := decodeAssistantApprovalReview(text); e == nil {
					if ctx.Err() != nil {
						return assistantApprovalReview{}, ctx.Err()
					}
					return review, nil
				}
			}
			reason = "invalid review output"
			if cause, _ := approvalFailure(status, raw, errors.New("invalid output")); cause == "quota exhausted" || cause == "quota or credits" || cause == "authentication or permission denied" {
				reason = cause
			}
		}
		if reason == approvalUnsupportedReasoning && len(payloads) > 1 {
			payloads = payloads[1:]
			retry = true
		}
		msg := fmt.Sprintf("%s (attempt %d/3)", reason, attempt)
		if status != 0 {
			msg = fmt.Sprintf("HTTP %d %s", status, msg)
		}
		assistantDiagnosticsFrom(ctx).platform("model.request_failed", msg, domain.User{})
		stop := errApprovalStopped{msg: msg}
		if !retry || attempt >= 3 {
			return assistantApprovalReview{}, stop
		}
		delay, ok := approvalRetryDelay(after, attempt, time.Now())
		delay = max(delay, providerDelay)
		deadline, _ := ctx.Deadline()
		if !ok || delay >= time.Until(deadline) {
			stop.msg += ": retry window unavailable"
			return assistantApprovalReview{}, stop
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return assistantApprovalReview{}, ctx.Err()
		case <-timer.C:
		}
	}
}

func approvalRetryDelay(after string, attempt int, now time.Time) (time.Duration, bool) {
	delay := 200 * time.Millisecond << (attempt - 1)
	after = strings.TrimSpace(after)
	if after == "" {
		return delay, true
	}
	if seconds, err := strconv.ParseUint(after, 10, 32); err == nil {
		return max(delay, time.Duration(seconds)*time.Second), true
	}
	date, err := http.ParseTime(after)
	return max(delay, date.Sub(now)), err == nil
}

const approvalUnsupportedReasoning = "unsupported reasoning option"

// Retry only a pre-send dial failure or an explicit provider rejection.
// A bare 429 can be billing, and a gateway 5xx can hide a completed POST.
func approvalFailure(status int, raw []byte, err error) (string, bool) {
	var delay time.Duration
	return classifyApprovalFailure(status, raw, err, &delay)
}
func classifyApprovalFailure(status int, raw []byte, err error, delay *time.Duration) (string, bool) {
	if err == nil {
		return "", false
	}
	var op *net.OpError
	if status == 0 && errors.As(err, &op) && op.Op == "dial" && (op.Timeout() || errors.Is(op, syscall.ECONNREFUSED)) {
		return "connection unavailable", true
	}
	if raw == nil {
		return "unknown request outcome", false
	}
	// Accept only an error envelope. A mixed result, even nested inside
	// error, cannot establish that the upstream refused the request.
	var envelope struct {
		Type      string
		RequestID string `json:"request_id"`
		Error     struct {
			Code, Type, Message, Param string
			RequestID                  string `json:"request_id"`
		}
	}
	body := strings.ToLower(strings.TrimSpace(string(raw)))
	if json.Valid(raw) {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if !uniqueApprovalJSON(raw) || decoder.Decode(&envelope) != nil || envelope.Type != "" && envelope.Type != "error" {
			return "ambiguous response", false
		}
		body = strings.ToLower(envelope.Error.Message + " " + envelope.Error.Code + " " + envelope.Error.Type)
	}
	rejection := envelope.Error
	for _, word := range assistantQuotaWording {
		if strings.Contains(body, word) {
			return "quota exhausted", false
		}
	}
	if status == 402 || strings.Contains(body, "credit") || strings.Contains(body, "quota") || strings.Contains(body, "balance") || strings.Contains(body, "额度") || strings.Contains(body, "充值") || strings.Contains(body, "余额") || strings.Contains(body, "billing") {
		return "quota or credits", false
	}
	if status == 401 || status == 403 {
		return "authentication or permission denied", false
	}
	normalized := strings.NewReplacer("_", " ", "-", " ").Replace(body)
	for _, word := range []string{"permission", "not authorized", "not authorised", "not allowed", "unauthorized", "forbidden", "权限", "鉴权", "invalid api key", "authentication", "access denied", "invalid token", "401", "403"} {
		if strings.Contains(normalized, word) {
			return "authentication or permission denied", false
		}
	}
	if (status == 400 || status == 422) && rejection.Type == "invalid_request_error" && rejection.Code == "unsupported_parameter" && rejection.Param == "reasoning_effort" && rejection.Message == "reasoning_effort unsupported" {
		return approvalUnsupportedReasoning, false
	}
	if strings.Contains(normalized, "invalid parameter") || strings.Contains(normalized, "invalid request") {
		return "invalid parameters", false
	}
	if status == 400 || status == 422 {
		message := strings.TrimSpace(body)
		if json.Valid(raw) {
			if rejection.Code != "" && rejection.Code != "unsupported_parameter" || rejection.Type != "" && rejection.Type != "invalid_request_error" {
				return "invalid parameters", false
			}
			message = strings.ToLower(rejection.Message)
		}
		switch message {
		case "thinking unsupported", "thinkingbudget unsupported", "reasoning_effort unsupported", "reasoning unsupported":
			return approvalUnsupportedReasoning, false
		}
		return "invalid parameters", false
	}
	// A code alone may describe a temporary rejection. If the provider
	// adds detail, require that it agrees rather than guessing from substrings.
	message := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(rejection.Message)), ".")
	if rejection.Param != "" {
		return "ambiguous response", false
	}
	if status == 429 {
		switch message {
		case "", "rate limit", "rate limit exceeded", "too many requests", "temporarily rate limited":
		default:
			// Only a complete matching per-minute rejection carries a usable
			// wait hint. Unknown units or additional prose remain ambiguous.
			prefix := "rate limit reached on " + rejection.Type + " per min. please try again in "
			wait, matched := strings.CutPrefix(message, prefix)
			if !matched || rejection.Type != "tokens" && rejection.Type != "requests" || rejection.Code != "rate_limit_exceeded" {
				return "unconfirmed rate limit", false
			}
			duration, parseErr := time.ParseDuration(wait)
			if parseErr != nil || duration <= 0 {
				return "unconfirmed rate limit", false
			}
			*delay = duration
		}
		switch rejection.Type {
		case "", "tokens", "requests", "rate_limit_error":
			if rejection.Code == "rate_limit_exceeded" || rejection.Type == "rate_limit_error" && rejection.Code == "" {
				return "temporary rate limit", true
			}
		}
	}
	if (status == 503 || status == 529) && rejection.Type == "overloaded_error" && rejection.Code == "" {
		switch message {
		case "", "overloaded", "temporarily overloaded", "server overloaded":
			return "provider overloaded", true
		}
	}
	return "request rejected or outcome unknown", false
}

func approvalHTTPPayloads(protocol, model, systemPrompt, prompt string) []map[string]any {
	switch protocol {
	case runtime.AgentCLIProtocolMessages:
		return []map[string]any{
			{
				"model":      model,
				"max_tokens": 256,
				"thinking":   map[string]any{"type": "disabled"},
				"system":     systemPrompt,
				"messages":   []map[string]any{{"role": "user", "content": prompt}},
			},
			{
				"model":      model,
				"max_tokens": 1024,
				"system":     systemPrompt,
				"messages":   []map[string]any{{"role": "user", "content": prompt}},
			},
		}
	case runtime.AgentCLIProtocolResponses:
		return []map[string]any{
			{
				"model":             model,
				"max_output_tokens": 256,
				"reasoning":         map[string]any{"effort": "none"},
				"instructions":      systemPrompt,
				"input":             prompt,
			},
			{
				"model":             model,
				"max_output_tokens": 1024,
				"reasoning":         map[string]any{"effort": "low"},
				"instructions":      systemPrompt,
				"input":             prompt,
			},
			{
				"model":             model,
				"max_output_tokens": 1024,
				"instructions":      systemPrompt,
				"input":             prompt,
			},
		}
	case runtime.AgentCLIProtocolGemini:
		sys := map[string]any{"parts": []map[string]any{{"text": systemPrompt}}}
		contents := []map[string]any{{"role": "user", "parts": []map[string]any{{"text": prompt}}}}
		return []map[string]any{
			{
				"systemInstruction": sys,
				"contents":          contents,
				"generationConfig": map[string]any{
					"maxOutputTokens":  256,
					"temperature":      0,
					"responseMimeType": "application/json",
					"thinkingConfig":   map[string]any{"thinkingBudget": 0},
				},
			},
			{
				"systemInstruction": sys,
				"contents":          contents,
				"generationConfig": map[string]any{
					"maxOutputTokens": 1024,
					"temperature":     0,
				},
			},
		}
	default: // chat completions
		msgs := []map[string]any{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": prompt},
		}
		return []map[string]any{
			{
				"model":            model,
				"max_tokens":       256,
				"temperature":      0,
				"reasoning_effort": "none",
				"messages":         msgs,
			},
			{
				"model":      model,
				"max_tokens": 1024,
				"messages":   msgs,
			},
		}
	}
}

func postApprovalHTTP(ctx context.Context, target approvalHTTPTarget, payload map[string]any) ([]byte, int, string, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, "", err
	}
	scheme := "bearer"
	if target.authMode == domain.ClaudeCodeAuthAPIKey || target.authMode == "" && target.Protocol == runtime.AgentCLIProtocolMessages {
		scheme = "x-api-key"
	}
	if target.authMode == "" && target.Protocol == runtime.AgentCLIProtocolGemini {
		scheme = "x-goog-api-key"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.Endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if target.Protocol == runtime.AgentCLIProtocolMessages {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	switch scheme {
	case "x-api-key":
		req.Header.Set("x-api-key", target.APIKey)
	case "x-goog-api-key":
		req.Header.Set("x-goog-api-key", target.APIKey)
	default:
		req.Header.Set("Authorization", "Bearer "+target.APIKey)
	}
	// Bound direct HTTP inference at assistantApprovalMaxTimeout (5m) so
	// slow reasoning models succeed without leaking hung connections.
	client := approvalHTTPClientFactory(assistantApprovalMaxTimeout)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		var policyErr errApprovalPolicyBlocked
		if errors.As(err, &policyErr) {
			return nil, 0, "", policyErr
		}
		return nil, 0, "", err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		return nil, resp.StatusCode, "", errApprovalPolicyBlocked{msg: fmt.Sprintf("审查接口返回重定向 HTTP %d，已拒绝跟随跳转", resp.StatusCode)}
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, (512<<10)+1))
	resp.Body.Close()
	if readErr != nil {
		return nil, resp.StatusCode, "", readErr
	}
	if len(raw) > 512<<10 {
		return nil, resp.StatusCode, "", errors.New("oversized response")
	}
	if resp.StatusCode == http.StatusOK {
		return raw, resp.StatusCode, "", nil
	}
	return raw, resp.StatusCode, strings.Join(resp.Header.Values("Retry-After"), ","), fmt.Errorf("HTTP %d", resp.StatusCode)
}

// encoding/json normally accepts duplicate keys and keeps only the last
// verdict. Reject them, including escaped and case-variant duplicates.
func uniqueApprovalJSON(raw []byte) bool {
	if !json.Valid(raw) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var visit func(int) bool
	visit = func(depth int) bool {
		if depth > 64 {
			return false
		}
		token, err := dec.Token()
		if err != nil {
			return false
		}
		switch token {
		case json.Delim('{'):
			seen := map[string]bool{}
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return false
				}
				key := strings.ToLower(k.(string))
				if seen[key] || !visit(depth+1) {
					return false
				}
				seen[key] = true
			}
		case json.Delim('['):
			for dec.More() {
				if !visit(depth + 1) {
					return false
				}
			}
		default:
			return true
		}
		_, err = dec.Token()
		return err == nil
	}
	return visit(0)
}

func completeApprovalOutput(value any) bool {
	switch v := value.(type) {
	case []any:
		for _, elem := range v {
			if !completeApprovalOutput(elem) {
				return false
			}
		}
	case map[string]any:
		for k, field := range v {
			if field == nil {
				if k == "finish_reason" || k == "finishReason" || k == "stop_reason" || k == "status" {
					return false
				}
				continue
			}
			switch strings.ToLower(k) {
			case "ok", "success":
				if field != true {
					return false
				}
			case "code", "status_code", "statuscode", "http_status", "httpstatus", "errorcode", "error_code", "error_message", "errormessage", "exception", "failed", "failure", "fault":
				// Model protocols do not use business status wrappers.
				return false
			case "role":
				if field != "assistant" && field != "model" {
					return false
				}
			case "blocked":
				if field != false {
					return false
				}
			case "tool_calls":
				if list, ok := field.([]any); !ok || len(list) > 0 {
					return false
				}
			case "error", "errors", "delta", "tool_use", "refusal", "incomplete_details", "function_call", "functioncall", "blockreason":
				return false
			case "status":
				if field != "completed" {
					return false
				}
			case "finish_reason", "finishreason":
				if field != "stop" && field != "STOP" {
					return false
				}
			case "stop_reason":
				if field != "end_turn" && field != "stop_sequence" {
					return false
				}
			case "type":
				if field == "error" || field == "tool_use" || field == "function_call" || field == "refusal" {
					return false
				}
			}
			if !completeApprovalOutput(field) {
				return false
			}
		}
	}
	return true
}

// Accept only documented fields on the decision path. Unknown proxy fields
// there may change the meaning of an otherwise valid verdict.
func approvalFields(m map[string]any, keys string) bool {
	if m == nil {
		return false
	}
	fields := strings.Fields(keys)
	for key := range m {
		if !slices.Contains(fields, key) {
			return false
		}
	}
	return true
}

func approvalSingle(v any) map[string]any {
	list, _ := v.([]any)
	if len(list) != 1 {
		return nil
	}
	m, _ := list[0].(map[string]any)
	return m
}

func approvalFilters(v any) bool {
	if v == nil {
		return true
	}
	filters, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for _, raw := range filters {
		rating, _ := raw.(map[string]any)
		if !approvalFields(rating, "filtered severity detected") || rating["filtered"] != false || rating["detected"] != nil && rating["detected"] != false {
			return false
		}
	}
	return true
}

func approvalSafetyRatings(value any) bool {
	if value == nil {
		return true
	}
	ratings, ok := value.([]any)
	if !ok {
		return false
	}
	for _, raw := range ratings {
		rating, _ := raw.(map[string]any)
		if !approvalFields(rating, "category probability probabilityScore severity severityScore blocked") || rating["blocked"] != nil && rating["blocked"] != false {
			return false
		}
	}
	return true
}

func extractApprovalHTTPText(protocol string, raw []byte) (string, error) {
	var m map[string]any
	invalid := errors.New("ambiguous or incomplete approval response")
	if !uniqueApprovalJSON(raw) || json.Unmarshal(raw, &m) != nil {
		return "", invalid
	}
	// Responses metadata is caller-supplied string data, not a verdict.
	if protocol == runtime.AgentCLIProtocolResponses && m["metadata"] != nil {
		meta, ok := m["metadata"].(map[string]any)
		if !ok {
			return "", invalid
		}
		for _, v := range meta {
			if _, ok := v.(string); !ok {
				return "", invalid
			}
		}
		delete(m, "metadata")
	}
	if !completeApprovalOutput(m) {
		return "", invalid
	}
	const common = "id model usage provider request_id ok success error "
	if p, ok := m["provider"]; ok {
		if _, ok := p.(string); !ok {
			return "", invalid
		}
	}
	for _, key := range []string{"success", "ok"} {
		if v, ok := m[key]; ok && v != true {
			return "", invalid
		}
	}
	var blocks []any
	var textType string
	switch protocol {
	case runtime.AgentCLIProtocolMessages:
		if !approvalFields(m, common+"type role content stop_reason stop_sequence container context_management stop_details") || m["context_management"] != nil || m["stop_details"] != nil || m["type"] != "message" || m["role"] != "assistant" || m["stop_reason"] != "end_turn" || m["container"] != nil {
			return "", invalid
		}
		blocks, _ = m["content"].([]any)
		textType = "text"
	case runtime.AgentCLIProtocolResponses:
		if !approvalFields(m, common+"object status output created_at completed_at incomplete_details service_tier background billing instructions max_output_tokens max_tool_calls metadata parallel_tool_calls previous_response_id prompt prompt_cache_key prompt_cache_retention reasoning safety_identifier store temperature text tool_choice tools top_logprobs top_p truncation user conversation context_management") || m["context_management"] != nil || m["object"] != "response" || m["status"] != "completed" {
			return "", invalid
		}
		items, _ := m["output"].([]any)
		found := false
		for _, item := range items {
			obj, _ := item.(map[string]any)
			if obj["type"] == "reasoning" && approvalFields(obj, "id type summary encrypted_content content status") {
				continue
			}
			if found || !approvalFields(obj, "id type status role content phase") || obj["type"] != "message" || obj["role"] != "assistant" || obj["status"] != "completed" || obj["phase"] != nil && obj["phase"] != "final_answer" {
				return "", invalid
			}
			found = true
			blocks, _ = obj["content"].([]any)
		}
		textType = "output_text"
	case runtime.AgentCLIProtocolGemini:
		if !approvalFields(m, common+"candidates modelVersion responseId usageMetadata promptFeedback createTime") {
			return "", invalid
		}
		if m["promptFeedback"] != nil {
			feedback, _ := m["promptFeedback"].(map[string]any)
			if !approvalFields(feedback, "safetyRatings") || !approvalSafetyRatings(feedback["safetyRatings"]) {
				return "", invalid
			}
		}
		candidate := approvalSingle(m["candidates"])
		if detail := candidate["finishMessage"]; detail != nil {
			// A conflicting finish explanation must not authorize a write.
			text, ok := detail.(string)
			if !ok {
				return "", invalid
			}
			switch strings.ToLower(strings.TrimSpace(text)) {
			case "", "done", "stop", "completed":
			default:
				return "", invalid
			}
		}
		content, _ := candidate["content"].(map[string]any)
		if !approvalFields(candidate, "index finishReason content safetyRatings citationMetadata avgLogprobs groundingMetadata finishMessage logprobsResult") || candidate["logprobsResult"] != nil || candidate["finishReason"] != "STOP" || !approvalSafetyRatings(candidate["safetyRatings"]) || !approvalFields(content, "role parts") || content["role"] != "model" {
			return "", invalid
		}
		blocks, _ = content["parts"].([]any)
	case runtime.AgentCLIProtocolChat:
		if !approvalFields(m, common+"object choices created system_fingerprint service_tier prompt_filter_results") || m["object"] != nil && m["object"] != "chat.completion" {
			return "", invalid
		}
		if raw, ok := m["prompt_filter_results"]; ok {
			prompts, ok := raw.([]any)
			if !ok {
				return "", invalid
			}
			for _, p := range prompts {
				result, _ := p.(map[string]any)
				if !approvalFields(result, "prompt_index content_filter_results") || result["content_filter_results"] == nil || !approvalFilters(result["content_filter_results"]) {
					return "", invalid
				}
			}
		}
		choice := approvalSingle(m["choices"])
		msg, _ := choice["message"].(map[string]any)
		if finish, ok := choice["native_finish_reason"]; ok && finish != "stop" {
			return "", invalid
		}
		if reasoning := msg["reasoning"]; reasoning != nil {
			if _, ok := reasoning.(string); !ok {
				return "", invalid
			}
		}
		if details := msg["reasoning_details"]; details != nil {
			if list, ok := details.([]any); !ok || len(list) != 0 {
				return "", invalid
			}
		}
		if !approvalFields(choice, "index message finish_reason native_finish_reason logprobs content_filter_results") || choice["finish_reason"] != "stop" || !approvalFilters(choice["content_filter_results"]) || !approvalFields(msg, "role content refusal annotations tool_calls function_call reasoning_content reasoning reasoning_details") || msg["role"] != "assistant" {
			return "", invalid
		}
		if text, ok := msg["content"].(string); ok && text != "" {
			return text, nil
		}
		blocks, _ = msg["content"].([]any)
		textType = "text"
	default:
		return "", invalid
	}
	var result string
	for _, raw := range blocks {
		part, _ := raw.(map[string]any)
		if protocol == runtime.AgentCLIProtocolMessages && (part["type"] == "thinking" || part["type"] == "redacted_thinking") && approvalFields(part, "type thinking signature data") {
			continue
		}
		if protocol == runtime.AgentCLIProtocolGemini {
			if !approvalFields(part, "text thought thoughtSignature") {
				return "", invalid
			}
			if part["thought"] == true {
				continue
			}
			if part["thought"] != nil && part["thought"] != false {
				return "", invalid
			}
		} else if !approvalFields(part, "type text annotations logprobs citations") || part["type"] != textType {
			return "", invalid
		}
		text, _ := part["text"].(string)
		if text == "" || result != "" {
			return "", invalid
		}
		result = text
	}
	if result == "" {
		return "", invalid
	}
	return result, nil
}
