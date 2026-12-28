package wa

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const hubMaxResponseBytes = 16 << 20

// hubAPI talks to Persona Hub's HTTP API using the extension's scoped Bearer token.
type hubAPI struct {
	base, token string
	http        *http.Client
}

func validHubBaseURL(raw string) (string, bool) {
	if raw == "" || hasUnsafeSingleLineControl(raw) {
		return "", false
	}
	for _, r := range raw {
		if unicode.IsSpace(r) {
			return "", false
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	if u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}
	if portStr := u.Port(); portStr != "" {
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return "", false
		}
	}
	return strings.TrimRight(raw, "/"), true
}

func validHubToken(token string) bool {
	if token == "" || hasUnsafeSingleLineControl(token) {
		return false
	}
	for _, r := range token {
		if unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func newHubAPI(base, token string) *hubAPI {
	base = strings.TrimSpace(base)
	token = strings.TrimSpace(token)
	if base == "" || token == "" {
		return nil
	}
	cleanBase, ok := validHubBaseURL(base)
	if !ok || !validHubToken(token) {
		return nil
	}
	return &hubAPI{
		base:  cleanBase,
		token: token,
		http:  ext.NewSafeHTTPClient(2 * time.Minute),
	}
}

type redactedTransportError struct {
	msg   string
	cause error
}

func (e *redactedTransportError) Error() string { return e.msg }
func (e *redactedTransportError) Unwrap() error { return e.cause }

func redactHubTransportError(err error, token string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "[redacted]")
	}
	msg = scrubErrorText(msg)
	return &redactedTransportError{msg: msg, cause: err}
}

// hubError captures structured non-2xx responses from the Persona Hub HTTP API.
type hubError struct {
	method, path       string
	status             int
	code, reason, text string
	launcher           string
	model              string
	machineName        string
	availableModels    []string
	availableLaunchers []string
	retryable          *bool
	delivered          string
	retryAfter         time.Duration
	body               []byte
	cause              error
}

func (e *hubError) Error() string { return fmt.Sprintf("hub %s %s: %s", e.method, e.path, e.text) }
func (e *hubError) Unwrap() error { return e.cause }

func hubErrorOf(err error) *hubError {
	var he *hubError
	if errors.As(err, &he) {
		return he
	}
	return nil
}

func (h *hubAPI) call(ctx context.Context, method, path string, in, out any) error {
	_, err := h.callWithStatus(ctx, method, path, in, out)
	return err
}

func (h *hubAPI) callWithStatus(ctx context.Context, method, path string, in, out any) (int, error) {
	status, _, err := h.callWithHeaders(ctx, method, path, nil, in, out)
	return status, err
}

func (h *hubAPI) callWithHeaders(ctx context.Context, method, path string, headers map[string]string, in, out any) (int, http.Header, error) {
	if h == nil {
		return 0, nil, errors.New("the hub's API is not available to the plugin (permissions.hub)")
	}
	var query url.Values
	if method == http.MethodGet {
		if q, ok := in.(url.Values); ok {
			query, in = q, nil
		}
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, body)
	if err != nil {
		return 0, nil, redactHubTransportError(err, h.token)
	}
	if query != nil {
		req.URL.RawQuery = query.Encode()
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := h.http.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return 0, nil, redactHubTransportError(err, h.token)
	}
	defer resp.Body.Close()
	raw, readErr := readLimitedBody(resp.Body, hubMaxResponseBytes)
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error              string   `json:"error"`
			Code               string   `json:"code"`
			Reason             string   `json:"reason"`
			Launcher           string   `json:"launcher"`
			Model              string   `json:"model"`
			MachineName        string   `json:"machine_name"`
			AvailableModels    []string `json:"available_models"`
			AvailableLaunchers []string `json:"available_launchers"`
			Retryable          *bool    `json:"retryable"`
			Delivered          string   `json:"delivered"`
			RetryAfter         float64  `json:"retry_after"`
		}
		if readErr == nil {
			_ = json.Unmarshal(raw, &e)
		}
		if e.Error == "" {
			e.Error = resp.Status
		}
		return resp.StatusCode, resp.Header, &hubError{
			method:             method,
			path:               path,
			status:             resp.StatusCode,
			code:               e.Code,
			reason:             e.Reason,
			text:               e.Error,
			launcher:           e.Launcher,
			model:              e.Model,
			machineName:        e.MachineName,
			availableModels:    e.AvailableModels,
			availableLaunchers: e.AvailableLaunchers,
			retryable:          e.Retryable,
			delivered:          strings.TrimSpace(e.Delivered),
			retryAfter:         parseRetryAfter(resp.Header.Get("Retry-After"), e.RetryAfter, time.Now()),
			body:               raw,
		}
	}
	if readErr != nil {
		if method != http.MethodGet && method != http.MethodHead {
			return resp.StatusCode, resp.Header, &hubError{
				method:    method,
				path:      path,
				status:    resp.StatusCode,
				delivered: "unknown",
				text:      "reading response: " + readErr.Error(),
				cause:     readErr,
			}
		}
		return resp.StatusCode, resp.Header, fmt.Errorf("hub %s %s: reading response: %w", method, path, readErr)
	}
	if out != nil {
		if dst, ok := out.(*[]byte); ok {
			*dst = append((*dst)[:0], raw...)
			return resp.StatusCode, resp.Header, nil
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			return resp.StatusCode, resp.Header, nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			if method != http.MethodGet && method != http.MethodHead {
				return resp.StatusCode, resp.Header, &hubError{
					method:    method,
					path:      path,
					status:    resp.StatusCode,
					delivered: "unknown",
					text:      "decoding response: " + err.Error(),
					cause:     err,
				}
			}
			return resp.StatusCode, resp.Header, err
		}
	}
	return resp.StatusCode, resp.Header, nil
}

func readLimitedBody(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("response body exceeds %d bytes", limit)
	}
	return b, nil
}

func parseRetryAfter(header string, bodySeconds float64, now time.Time) time.Duration {
	if s := strings.TrimSpace(header); s != "" {
		if secs, err := strconv.Atoi(s); err == nil {
			if secs > 0 {
				return time.Duration(secs) * time.Second
			}
			return 0
		}
		if at, err := http.ParseTime(s); err == nil {
			if d := at.Sub(now); d > 0 {
				return d
			}
			return 0
		}
	}
	if bodySeconds > 0 {
		return time.Duration(bodySeconds * float64(time.Second))
	}
	return 0
}

func errorAlreadyDelivered(err error) bool {
	var he *hubError
	return errors.As(err, &he) && he.delivered != "" && !strings.EqualFold(strings.TrimSpace(he.delivered), "none")
}

// isAmbiguousContinuationTransportError reports whether err is a transport, timeout, or gateway
// error (or an explicit delivered != "none" response) where delivery to an existing session is
// uncertain, so continuations must abort instead of opening a replacement conversation.
func isAmbiguousContinuationTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errorAlreadyDelivered(err) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return false
	}
	var he *hubError
	if errors.As(err, &he) {
		if strings.EqualFold(strings.TrimSpace(he.delivered), "none") {
			return false
		}
		switch he.status {
		case http.StatusRequestTimeout,
			http.StatusBadGateway,
			http.StatusServiceUnavailable,
			http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func conversationGone(err error) bool {
	he := hubErrorOf(err)
	if he == nil {
		return false
	}
	return he.status == http.StatusGone || he.code == "conversation_deleted" || he.status == http.StatusNotFound
}

func notOpened(err error) bool {
	he := hubErrorOf(err)
	if he == nil {
		return false
	}
	return he.status == http.StatusForbidden && he.code == "permission_mode_refused" && he.reason == "not_opened"
}

func modelOrLauncherRefused(err error) bool {
	he := hubErrorOf(err)
	if he == nil {
		return false
	}
	return he.code == "model_not_offered" || he.code == "launcher_missing"
}

type waErrorKind int

const (
	waErrUnknown waErrorKind = iota
	waErrTimeout
	waErrRateLimit
	waErrPermission
	waErrModelOrLauncher
	waErrMachineUnavailable
	waErrTooLong
)

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func classifyHubError(he *hubError) waErrorKind {
	if he == nil {
		return waErrUnknown
	}
	code := strings.ToLower(strings.TrimSpace(he.code))
	text := strings.ToLower(strings.TrimSpace(he.text))
	switch {
	case he.status == http.StatusTooManyRequests || containsAny(code, "rate_limit", "too_many"):
		return waErrRateLimit
	case he.status == http.StatusRequestTimeout || he.status == http.StatusGatewayTimeout ||
		containsAny(code, "timeout", "timed_out") ||
		containsAny(text, "timeout", "timed out", "deadline", "超时"):
		return waErrTimeout
	case code == "permission_denied" || he.status == http.StatusUnauthorized || he.status == http.StatusForbidden:
		return waErrPermission
	case containsAny(code, "launcher", "model", "effort") ||
		(containsAny(text, "launcher", "model", "effort", "启动器", "模型") &&
			containsAny(text, "unknown", "invalid", "unavailable", "not found", "not installed", "unsupported", "disabled", "not available", "找不到", "不可用", "不支持", "无效", "未安装")):
		return waErrModelOrLauncher
	case containsAny(code, "machine", "node_offline", "host_offline", "offline") ||
		(containsAny(text, "machine", "computer", "host", "node", "电脑", "机器") &&
			containsAny(text, "offline", "unknown", "not found", "unavailable", "disconnected", "unreachable", "离线", "找不到", "不可用", "无法连接")):
		return waErrMachineUnavailable
	default:
		return waErrUnknown
	}
}

func classifyErrorText(raw string) waErrorKind {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "" {
		return waErrUnknown
	}
	switch {
	case containsAny(lower, "timeout", "timed out", "deadline", "长时间未启动", "超时"):
		return waErrTimeout
	case containsAny(lower, "rate limit", "rate_limit", "too many requests", "429", "quota", "限流", "过于频繁", "额度"):
		return waErrRateLimit
	case containsAny(lower, "permission_denied", "permission denied", "unauthorized", "forbidden", "invalid_api_key", "api key", "权限不足", "缺少权限", "鉴权", "未授权"):
		return waErrPermission
	case containsAny(lower, "launcher", "model", "effort", "启动器", "模型") &&
		containsAny(lower, "unknown", "invalid", "unavailable", "not found", "not installed", "unsupported", "disabled", "not available", "找不到", "不可用", "不支持", "无效", "未安装"):
		return waErrModelOrLauncher
	case (containsAny(lower, "machine", "computer", "host", "node", "电脑", "机器") &&
		containsAny(lower, "offline", "unknown", "not found", "unavailable", "disconnected", "unreachable", "离线", "找不到", "不可用", "无法连接", "断开")) ||
		containsAny(lower, "offline", "disconnected", "unreachable", "离线", "无法连接"):
		return waErrMachineUnavailable
	case containsAny(lower, "context length", "context_length", "too long", "max tokens", "token limit", "上下文过长", "内容过长"):
		return waErrTooLong
	default:
		return waErrUnknown
	}
}

var startRefusalCopy = map[string]string{
	"no_machine":                 "还没有可以运行助手的电脑。请先在设置里添加一台电脑，再重新发送。",
	"machine_pending":            "这台电脑还没确认是你的，确认后才能在上面开始处理。请先在设置里确认{pc}，再重新发送。",
	"machine_unhealthy":          "{on}的状态现在不适合开始新的处理（比如磁盘或内存不够），什么都没运行。请到{pc}上看看，再重新发送。",
	"node_outdated":              "{on}的版本太旧，不支持这次请求。请先把{pc}更新到最新版本，再重新发送。",
	"claude_missing":             "{on}还没有安装 Claude Code。请装好后再重新发送。",
	"not_logged_in":              "{on}这个对话专用的 Claude Code 配置还没有登录。请在{pc}上登录这个配置，或者改用 API Key，再重新发送。",
	"claude_not_logged_in":       "{on}所选的 Claude Code 配置还没有登录，什么都没运行。请在{pc}的终端里对这个配置运行 claude auth login 登录，再重新发送。",
	"codex_not_logged_in":        "{on}的 Codex 还没有登录，什么都没运行。请在{pc}的终端里运行 codex login 登录，再重新发送。",
	"codex_invalid_config_model": "{on}的 Codex 配置里写了无效的模型。请在{pc}上改正 Codex 的模型设置，再重新发送。",
	"launcher_incompatible":      "所选的启动器不能处理这种请求。请到设置里换一个启动器，再重新发送。",
	"launcher_kind_missing":      "{on}没有能运行这种 Agent 的启动器。请到设置里换一个启动器，再重新发送。",
	"terminal_not_ready":         "{on}新开的终端没有收下启动命令，什么都没运行。请稍后重新发送。",
	"shell_waiting":              "{on}新开的终端停在了一个提问上（比如更新提示），什么都没运行。请在{pc}的终端里回答它，再重新发送。",
	"start_line_rejected":        "{on}新开的终端没有接受启动命令，什么都没运行。请检查{pc}上终端的启动设置，再重新发送。",
	"directory_untypable":        "工作目录的名字里有终端无法输入的字符，什么都没运行。请换一个目录，再重新发送。",
	"agent_start_stalled":        "{on}的 Agent 已经打开，但一直没有准备好。请稍后重新发送；一直这样的话，请到{pc}上看看。",
	"agy_companion_offline":      "{on}的 Antigravity 没有连接，什么都没运行。请在{pc}上打开 Antigravity，再重新发送。",
	"agy_pool_full":              "{on}的 Antigravity 正忙，暂时开不了新的 Agent，什么都没运行。请稍后重新发送。",
	"agy_upgrading":              "{on}的 Antigravity 正在升级，什么都没运行。请稍后重新发送。",
	"agy_cold_start_timeout":     "{on}的 Antigravity 启动得太慢，什么都没运行。请稍后重新发送。",
	"agy_start_timeout":          "{on}的 Antigravity Agent 一直没有准备好。请稍后重新发送；一直这样的话，请到{pc}上看看。",
	"agy_incompatible":           "{on}安装的 Antigravity 版本不兼容，什么都没运行。请在{pc}上更新 Antigravity，再重新发送。",
	"workspace_start_in_flight":  "同一个工作目录里已经有一个 Agent 正在启动，什么都没运行。请等它启动后再发送。",
	"workspace_session_active":   "同一个工作目录里已经有一个 Agent 在运行，什么都没运行。请等它结束后再发送。",
}

var hubWordedRefusals = map[string]bool{
	"not_logged_in":        true,
	"claude_not_logged_in": true,
	"codex_not_logged_in":  true,
}

var (
	refusalInternalNames = []string{"Persona", "persona", "hub", "Hub", "扩展", "插件"}
	pathLikeRe           = regexp.MustCompile(`[/\\][^\s/\\]`)
	hostLikeRe           = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b|(?i)\b[0-9a-f]{0,4}(?::[0-9a-f]{0,4}){2,}\b|[A-Za-z0-9-]+\.[A-Za-z][A-Za-z0-9-]*`)
	stackLikeRe          = regexp.MustCompile(`\.go:\d+|goroutine \d+|panic:`)
	markupTagRe          = regexp.MustCompile(`</?[A-Za-z][^>]*>`)
	mdLinkRe             = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	quotableNameRe       = regexp.MustCompile(`^[\p{L}\p{N} ._+:-]+$`)
	redactAuthRe         = regexp.MustCompile(`(?i)\b(?:bearer|token|authorization|api[_-]?key|secret|password)\b\s*[:=]`)
)

func inertText(s string) string {
	s = markupTagRe.ReplaceAllString(s, "")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	return strings.NewReplacer("<", "＜", ">", "＞", "](", "]（").Replace(s)
}

func plainRefusal(s string) string {
	s = strings.TrimSpace(inertText(s))
	if s == "" || strings.ContainsAny(s, "\r\n") || utf8.RuneCountInString(s) > 300 ||
		redactAuthRe.MatchString(s) || pathLikeRe.MatchString(s) || hostLikeRe.MatchString(s) ||
		stackLikeRe.MatchString(s) || containsAny(s, refusalInternalNames...) {
		return ""
	}
	return s
}

func quotableValue(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > 64 || !quotableNameRe.MatchString(s) {
		return ""
	}
	return plainRefusal(s)
}

func refusalMachine(he *hubError) string {
	if name := plainRefusal(he.machineName); name != "" && utf8.RuneCountInString(name) <= 64 {
		return name
	}
	return ""
}

func isStartCall(he *hubError) bool {
	return he.method == http.MethodPost && (he.path == "/api/v1/assistant/conversations" || he.path == "/api/v1/sessions")
}

func startRefusalReason(he *hubError) (string, bool) {
	if he == nil {
		return "", false
	}
	words, known := startRefusalCopy[he.code]
	if !known || !(he.status == http.StatusConflict || (he.status == http.StatusServiceUnavailable && he.code == "terminal_not_ready")) {
		return "", false
	}
	if hubWordedRefusals[he.code] {
		if sentence := plainRefusal(he.text); sentence != "" {
			return sentence, true
		}
	}
	on, pc := "目标电脑上", "目标电脑"
	if name := refusalMachine(he); name != "" {
		on, pc = name+" 上", " "+name+" "
	}
	words = strings.NewReplacer("{on}", on, "{pc}", pc).Replace(words)
	return strings.NewReplacer(" ，", "，", " 。", "。").Replace(words), true
}

func lastRune(s string) string {
	r, size := utf8.DecodeLastRuneInString(s)
	if size == 0 {
		return ""
	}
	return string(r)
}

func startRefusal(he *hubError) (string, bool) {
	if he == nil || !isStartCall(he) {
		return "", false
	}
	reason, ok := startRefusalReason(he)
	if !ok {
		return "", false
	}
	if !strings.ContainsAny(lastRune(reason), "。.！？!?") {
		reason += "。"
	}
	return "这次没能开始处理（错误码 " + he.code + "）：" + reason, true
}

func cleanChoicesList(items []string, limit int) string {
	var clean []string
	seen := map[string]bool{}
	truncated := false
	for _, raw := range items {
		v := quotableValue(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		if len(clean) == limit {
			truncated = true
			break
		}
		clean = append(clean, v)
	}
	if len(clean) == 0 {
		return ""
	}
	joined := strings.Join(clean, "、")
	if truncated {
		joined += " 等"
	}
	return joined
}

func runSettingsLocation(run *AgentRun) string {
	if run == nil {
		return "设置里的 WhatsApp 助手配置"
	}
	switch run.RouteSource {
	case "model_alias":
		return "设置 › WhatsApp › 模型别名短命令"
	case "prefix_route":
		return "设置 › WhatsApp › 短命令前缀分流"
	default:
		if run.RoutePrefix != "" {
			return "设置 › WhatsApp › 短命令前缀分流"
		}
		return "设置 › WhatsApp › /agent 用的启动器"
	}
}

func runTriggerSubject(run *AgentRun) string {
	if run != nil {
		if p := strings.TrimSpace(run.RoutePrefix); p != "" {
			return "短命令「" + p + "」"
		}
		if p := strings.TrimSpace(run.MatchedPrefix); p != "" {
			return "短命令「" + p + "」"
		}
	}
	return "当前配置"
}

func formatModelNotOfferedReply(run *AgentRun, he *hubError) string {
	subject := runTriggerSubject(run)
	model := quotableValue(he.model)
	launcher := quotableValue(he.launcher)
	if run != nil {
		if model == "" {
			model = quotableValue(run.RouteModel)
		}
		if launcher == "" {
			launcher = quotableValue(run.RouteLauncher)
		}
		if launcher == "" {
			launcher = quotableValue(run.NamedLauncher)
		}
	}
	var b strings.Builder
	b.WriteString("这次没能开始处理：")
	b.WriteString(subject)
	switch {
	case model != "" && launcher != "":
		fmt.Fprintf(&b, "指定的模型「%s」在启动器「%s」上不可用。", model, launcher)
	case model != "":
		fmt.Fprintf(&b, "指定的模型「%s」当前不可用。", model)
	default:
		b.WriteString("指定的模型当前不可用。")
	}
	if avail := cleanChoicesList(he.availableModels, 20); avail != "" {
		fmt.Fprintf(&b, "可用模型：%s。", avail)
	}
	fmt.Fprintf(&b, "请到%s修改后再试。", runSettingsLocation(run))
	return b.String()
}

func formatLauncherMissingReply(run *AgentRun, he *hubError) string {
	subject := runTriggerSubject(run)
	launcher := quotableValue(he.launcher)
	if run != nil {
		if launcher == "" {
			launcher = quotableValue(run.RouteLauncher)
		}
		if launcher == "" {
			launcher = quotableValue(run.NamedLauncher)
		}
	}
	var b strings.Builder
	b.WriteString("这次没能开始处理：")
	b.WriteString(subject)
	if launcher != "" {
		fmt.Fprintf(&b, "指定的启动器「%s」不存在或当前不可用。", launcher)
	} else {
		b.WriteString("指定的启动器不存在或当前不可用。")
	}
	if avail := cleanChoicesList(he.availableLaunchers, 20); avail != "" {
		fmt.Fprintf(&b, "可用启动器：%s。", avail)
	}
	fmt.Fprintf(&b, "请到%s修改后再试。", runSettingsLocation(run))
	return b.String()
}

func waStartErrorForRun(run *AgentRun, err error) string {
	if he := hubErrorOf(err); he != nil {
		switch he.code {
		case "model_not_offered":
			return formatModelNotOfferedReply(run, he)
		case "launcher_missing":
			return formatLauncherMissingReply(run, he)
		}
	}
	return waStartErrorText(err)
}

func waStartErrorText(err error) string {
	if err == nil {
		return "这次没能开始处理，请稍后再试。"
	}
	if he := hubErrorOf(err); he != nil {
		if text, ok := startRefusal(he); ok {
			return text
		}
		switch classifyHubError(he) {
		case waErrRateLimit:
			return "这次没能开始处理，请求过于频繁，请稍后再试。"
		case waErrTimeout:
			return "这次没能开始处理，请求超时了，请稍后再试。"
		case waErrPermission:
			return "这次没能开始处理，当前权限不足，请检查助手设置后再试。"
		case waErrModelOrLauncher:
			return "这次没能开始处理，当前配置的模型或启动器不可用，请到设置里调整后再试。"
		case waErrMachineUnavailable:
			return "这次没能开始处理，目标电脑当前离线或不可用，请检查后再试。"
		}
		switch {
		case he.status == http.StatusBadRequest || he.status == http.StatusUnprocessableEntity:
			return "这次没能开始处理，当前配置或请求参数无效，请检查设置后再试。"
		case he.status >= 500:
			return "这次没能开始处理，助手暂时无法响应，请稍后再试。"
		default:
			return "这次没能开始处理，请稍后再试。"
		}
	}
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "这次没能开始处理，请求超时了，请稍后再试。"
	case errors.Is(err, context.Canceled):
		return "这次没能开始处理，操作已取消。"
	case errors.As(err, &ne), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "这次没能开始处理，助手暂时无法连接，请稍后再试。"
	}
	return "这次没能开始处理，请稍后再试。"
}

func waDeliveryErrorText(raw string) string {
	switch classifyErrorText(raw) {
	case waErrTimeout:
		return "这次请求未能送达，助手启动或响应超时，请稍后重试。"
	case waErrMachineUnavailable:
		return "这次请求未能送达，目标电脑当前离线或无法连接，请检查后重试。"
	case waErrModelOrLauncher:
		return "这次请求未能送达，当前配置的模型或启动器不可用，请到设置里调整后再试。"
	case waErrPermission:
		return "这次请求未能送达，当前权限不足，请检查助手设置后再试。"
	case waErrRateLimit:
		return "这次请求未能送达，请求过于频繁，请稍后再试。"
	default:
		return "这次请求未能送达，请稍后重试。"
	}
}

func waTurnErrorText(raw string) string {
	switch classifyErrorText(raw) {
	case waErrTimeout:
		return "这次处理超时了，请稍后再试。"
	case waErrRateLimit:
		return "这次处理因请求过于频繁未能完成，请稍后再试。"
	case waErrModelOrLauncher:
		return "这次处理没能完成，当前配置的模型或启动器不可用，请到设置里调整后再试。"
	case waErrTooLong:
		return "这次处理内容过长未能完成，请精简后重试。"
	case waErrPermission:
		return "这次处理因权限或授权异常未能完成，请检查助手设置后再试。"
	case waErrMachineUnavailable:
		return "这次处理中断了，目标电脑连接异常，请检查后再试。"
	default:
		return agentFailedTurnNotice
	}
}

func waStopErrorText(err error) string {
	if he := hubErrorOf(err); he != nil {
		switch classifyHubError(he) {
		case waErrTimeout:
			return "已停止回复这个请求，但停止后台处理时超时了，请稍后重试 /stop 或在助手端手动停止。"
		case waErrPermission:
			return "已停止回复这个请求，但当前权限不足，未能停下后台处理，请检查设置或在助手端手动停止。"
		}
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return "已停止回复这个请求，但停止后台处理时超时了，请稍后重试 /stop 或在助手端手动停止。"
	}
	return "已停止回复这个请求，但暂时没能停下后台处理，请稍后重试 /stop 或在助手端手动停止。"
}

// safeHubMessage maps any hub API / transport error to a concise, implementation-neutral
// plain-Chinese message suitable for logs and persisted error summaries.
func safeHubMessage(err error) string {
	if err == nil {
		return ""
	}
	if he := hubErrorOf(err); he != nil {
		if reason, ok := startRefusalReason(he); ok {
			return strings.TrimRight(reason, "。.！？!?") + "（错误码 " + he.code + "）"
		}
		switch classifyHubError(he) {
		case waErrRateLimit:
			return "请求过于频繁，请稍后再试"
		case waErrTimeout:
			return "请求超时，请稍后再试"
		case waErrPermission:
			if he.code == "permission_denied" {
				return "缺少对应权限，请检查助手授权设置"
			}
			if he.status == http.StatusUnauthorized {
				return "授权状态异常，请检查设置后重试"
			}
			return "没有权限执行该操作"
		case waErrModelOrLauncher:
			return "当前配置的模型或启动器不可用，请到设置里调整后再试"
		case waErrMachineUnavailable:
			return "目标电脑当前离线或不可用，请检查后再试"
		}
		switch {
		case he.status == http.StatusNotFound || he.status == http.StatusGone || he.code == "conversation_deleted":
			return "未找到对应的会话或条目"
		case he.status == http.StatusConflict:
			return "当前状态冲突，请刷新后重试"
		case he.status == http.StatusBadRequest || he.status == http.StatusUnprocessableEntity:
			return "请求参数无效，请检查设置后再试"
		case he.status >= 500:
			return "助手服务暂时异常，请稍后再试"
		default:
			return "暂时未能完成该请求，请稍后再试"
		}
	}
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "请求超时，请稍后再试"
	case errors.Is(err, context.Canceled):
		return "操作已取消"
	case errors.As(err, &ne), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "暂时无法连接助手，请稍后再试"
	}
	return "助手暂时不可用，请稍后再试"
}
