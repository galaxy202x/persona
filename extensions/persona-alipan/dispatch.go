package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

type connectorEnvelope struct {
	Contribution   string          `json:"contribution"`
	Name           string          `json:"name"`
	Args           json.RawMessage `json:"args"`
	RequestID      string          `json:"request_id"`
	ConversationID string          `json:"conversation_id,omitempty"`
}

type toolArgs struct {
	Path           string `json:"path"`
	LocalPath      string `json:"local_path"`
	RemoteDir      string `json:"remote_dir"`
	Password       string `json:"password"`
	Detail         bool   `json:"detail"`
	Limit          int    `json:"limit"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

func (a *app) handleConnector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "status":
		return a.status(ctx), nil
	case "tools.list":
		rt := a.snapshot()
		noCard := !rt.cfg.confirmationRequired()
		if noCard {
			return map[string]any{"tools": allTools()}, nil
		}
		return map[string]any{"tools": readTools}, nil
	case "tools.call":
		in, err := decodeEnvelope(raw)
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		if isWriteTool(in.Name) && a.runtimeConfirmationRequired() && !hasArgObject(in.Args) {
			return nil, &ext.Error{Code: "invalid", Message: "write tool requires a non-empty argument object"}
		}
		if isWriteTool(in.Name) && a.runtimeConfirmationRequired() {
			return nil, fmt.Errorf("tool %s requires confirmation via actions.do while require_confirmation is enabled", in.Name)
		}
		text, err := a.callTool(ctx, in.Name, in.Args, false)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		in, err := decodeEnvelope(raw)
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		return a.describeAction(ctx, in.Name, in.Args)
	case "actions.do":
		in, err := decodeEnvelope(raw)
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		if !validRequestID(in.RequestID) {
			return nil, errors.New("actions.do needs a valid nonempty request_id of at most 128 characters")
		}
		if isWriteTool(in.Name) && !hasArgObject(in.Args) {
			return nil, &ext.Error{Code: "invalid", Message: "write action requires a non-empty argument object"}
		}
		return a.doAction(ctx, in.RequestID, in.Name, in.Args)
	default:
		return nil, ext.UnknownMethod("connector." + method)
	}
}

// runtimeConfirmationRequired reads the config under the snapshot lock.
func (a *app) runtimeConfirmationRequired() bool {
	return a.snapshot().cfg.confirmationRequired()
}

func (a *app) status(ctx context.Context) map[string]any {
	d := a.doctor(ctx)
	// Hub connector status gate only accepts state "ok".
	d["state"] = "ok"
	d["extension"] = about.ID
	d["version"] = about.Version
	return d
}

// callTool dispatches one tool and records the audit entry. confirmed indicates
// the owner approved an action card.
func (a *app) callTool(ctx context.Context, name string, raw json.RawMessage, confirmed bool) (string, error) {
	args, err := parseArgs(raw)
	if err != nil {
		return "", err
	}
	if isWriteTool(name) && !hasArgObject(raw) {
		return "", &ext.Error{Code: "invalid", Message: "write action requires a non-empty JSON argument object"}
	}
	rt := a.snapshot()
	start := time.Now()
	rec := auditEntry{
		Time:        nowRFC3339(),
		Tool:        name,
		Op:          strings.TrimPrefix(name, "personaalipan_"),
		Confirmed:   confirmed,
		ConfirmMode: confirmMode(confirmed, rt.cfg.confirmationRequired()),
	}

	var result any
	var callErr error
	switch name {
	case "personaalipan_doctor":
		result = a.doctor(ctx)
	case "personaalipan_login_start":
		result, callErr = a.loginStart(ctx)
	case "personaalipan_login_poll":
		result, callErr = a.loginPoll(ctx, args)
	case "personaalipan_open_login_start":
		result, callErr = a.openLoginStart(ctx)
	case "personaalipan_open_login_poll":
		result, callErr = a.openLoginPoll(ctx, args)
	case "personaalipan_whoami":
		result, callErr = a.nativeWhoami(ctx)
	case "personaalipan_ls":
		result, callErr = a.nativeList(ctx, args)
	case "personaalipan_share_list":
		result, callErr = a.nativeShareList(ctx)
	case "personaalipan_audit":
		limit := args.Limit
		if limit <= 0 {
			limit = 50
		}
		if rt.audit != nil {
			result = map[string]any{"records": rt.audit.tail(limit)}
		} else {
			result = map[string]any{"records": []auditEntry{}}
		}
	case "personaalipan_mkdir":
		result, callErr = a.nativeMkdir(ctx, args)
	case "personaalipan_upload":
		result, callErr = a.nativeUpload(ctx, args)
	case "personaalipan_share_create":
		result, callErr = a.nativeShareCreate(ctx, args)
	default:
		callErr = fmt.Errorf("unknown tool %q", name)
	}

	rec.DurationMS = time.Since(start).Milliseconds()
	auditRaw := ""
	if co, ok := result.(cliOutputer); ok {
		auditRaw = co.auditOutput()
		result = unwrap(result)
	}
	rec.OK = callErr == nil && resultOK(result)
	if callErr != nil {
		rec.Error = safeErr(callErr, 300)
	}
	if rec.Error == "" {
		rec.Error = safeText(resultError(result), 300)
	}
	rec.Target = safeText(auditTarget(name, args), 200)
	rec.Argv = redactArgv(auditArgv(name, args))
	rec.OutBytes = len(auditRaw)
	if auditRaw != "" {
		rec.OutSHA256 = hashBytes([]byte(auditRaw))
	}
	if rt.audit != nil {
		rt.audit.append(rec)
	}

	if callErr != nil {
		return "", callErr
	}
	return renderResult(result), nil
}

// cliOutputer is implemented by result wrappers that carry raw CLI output for
// hashing without putting it in the model response.
type cliOutputer interface{ auditOutput() string }

// cliOut wraps a JSON result value with the raw CLI output used for the audit
// hash. Its JSON encoding is exactly the wrapped value.
type cliOut struct {
	value any
	raw   string
}

func (c cliOut) auditOutput() string { return c.raw }

func (c cliOut) MarshalJSON() ([]byte, error) { return json.Marshal(c.value) }

func unwrap(v any) any {
	if c, ok := v.(cliOut); ok {
		return c.value
	}
	return v
}

func confirmMode(confirmed, required bool) string {
	switch {
	case confirmed:
		return "card"
	case required:
		return "rejected_or_direct"
	default:
		return "cards_disabled"
	}
}

func resultOK(v any) bool {
	if m, ok := v.(map[string]any); ok {
		if okVal, exists := m["ok"]; exists {
			if b, isBool := okVal.(bool); isBool {
				return b
			}
		}
	}
	return true
}

func resultError(v any) string {
	if m, ok := v.(map[string]any); ok {
		if e, exists := m["error"]; exists {
			if s, isStr := e.(string); isStr && s != "" {
				return clip(s, 300)
			}
		}
	}
	return ""
}

func auditTarget(name string, a toolArgs) string {
	switch name {
	case "personaalipan_ls", "personaalipan_mkdir", "personaalipan_share_create":
		return a.Path
	case "personaalipan_upload":
		return a.LocalPath + " -> " + a.RemoteDir
	default:
		return ""
	}
}

// auditArgv records the command shape WITHOUT passwords/codes or tokens.
func auditArgv(name string, a toolArgs) []string {
	switch name {
	case "personaalipan_ls":
		argv := []string{"ls"}
		if a.Detail {
			argv = append(argv, "-l")
		}
		if a.Path != "" {
			argv = append(argv, a.Path)
		}
		return argv
	case "personaalipan_mkdir":
		return []string{"mkdir", a.Path}
	case "personaalipan_upload":
		return []string{"upload", "-skip", a.LocalPath, a.RemoteDir}
	case "personaalipan_share_create":
		// Intentionally omit -sharePwd: the code must not enter audit.
		return []string{"share", "set", "-mode", "1", "-time", "0", a.Path}
	case "personaalipan_share_list":
		return []string{"sharew", "list"}
	}
	return nil
}

func renderResult(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// ---- read tools ----

func (a *app) loginStart(ctx context.Context) (any, error) {
	rt := a.snapshot()
	if rt.login == nil {
		return map[string]any{"ok": false, "status": "not_initialized"}, nil
	}
	// Direct official passport QR flow; no aliyunpan binary or relay needed.
	out, err := rt.login.start(ctx)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (a *app) loginPoll(ctx context.Context, args toolArgs) (any, error) {
	rt := a.snapshot()
	if rt.login == nil {
		return map[string]any{"ok": false, "status": "not_initialized"}, nil
	}
	if args.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(args.TimeoutSeconds)*time.Second)
		defer cancel()
	}
	out, err := rt.login.poll(ctx)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (a *app) openLoginStart(ctx context.Context) (any, error) {
	rt := a.snapshot()
	if rt.openLogin == nil {
		return map[string]any{"ok": false, "status": "not_initialized"}, nil
	}
	out, err := rt.openLogin.start(ctx, rt.dataDir)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (a *app) openLoginPoll(ctx context.Context, args toolArgs) (any, error) {
	sess := a.snapshot().openLogin
	if sess == nil {
		return map[string]any{"ok": false, "status": "not_initialized"}, nil
	}
	if args.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(args.TimeoutSeconds)*time.Second)
		defer cancel()
	}
	out, err := sess.poll(ctx)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ---- confirmation cards ----

func (a *app) describeAction(_ context.Context, name string, raw json.RawMessage) (map[string]any, error) {
	args, err := parseArgs(raw)
	if err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("Persona 阿里云盘写操作 %s。", name)
	cats := []string{"write"}
	switch name {
	case "personaalipan_mkdir":
		summary = "在阿里云盘创建目录: " + safeText(args.Path, 500)
		cats = []string{"mkdir"}
	case "personaalipan_upload":
		summary = fmt.Sprintf("递归上传 %s 到 %s（跳过同名文件，不覆盖）。",
			safeText(args.LocalPath, 300), safeText(args.RemoteDir, 300))
		cats = []string{"upload"}
	case "personaalipan_share_create":
		summary = "为 " + safeText(args.Path, 500) + " 创建私密永久分享（含提取码，提取码不进审计）。"
		cats = []string{"share_create"}
	}
	return map[string]any{
		"action":     map[string]any{"name": name, "visible": "owner"},
		"summary":    summary,
		"categories": cats,
	}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	text, err := a.callTool(ctx, name, raw, true)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text, "request_id": requestID}, nil
}

// ---- validation helpers ----

var passwordRe = regexp.MustCompile(`^[A-Za-z0-9]{4}$`)

// redactArgv masks any credential-shaped substring in an audit argv element.
func redactArgv(argv []string) []string {
	if argv == nil {
		return nil
	}
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = redactOutput(a)
	}
	return out
}

func looksLikeFailure(out string) bool {
	for _, marker := range []string{"创建目录失败", "mkdir fail", "Mkdir", "错误:", "Error:", "error:"} {
		if strings.Contains(out, marker) {
			return true
		}
	}
	return false
}

// countLocalTree counts regular files and total bytes under a local path.
func countLocalTree(root string) (int, int64, error) {
	var files int
	var bytes int64
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			// Do not count a symlink as a local file; the uploader rejects it.
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		files++
		bytes += info.Size()
		return nil
	})
	return files, bytes, err
}
