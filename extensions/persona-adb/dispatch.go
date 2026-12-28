package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbnode"
	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

const (
	maxHubShellCommandBytes      = 8192
	maxHubShellTimeoutS          = 300
	defaultDetachedActionTimeout = (maxHubShellTimeoutS + 30) * time.Second
)

// toolArgs is the union of all tool argument shapes.
type toolArgs struct {
	Serial            string   `json:"serial"`
	Command           string   `json:"command"`
	Argv              []string `json:"argv"`
	X                 *int     `json:"x"`
	Y                 *int     `json:"y"`
	X1                *int     `json:"x1"`
	Y1                *int     `json:"y1"`
	X2                *int     `json:"x2"`
	Y2                *int     `json:"y2"`
	DurationMs        int      `json:"duration_ms"`
	KeyCode           *int     `json:"key_code"`
	Text              string   `json:"text"`
	Address           string   `json:"address"`
	LongPressMs       int      `json:"long_press_ms"`
	TryKey279First    bool     `json:"try_key279_first"`
	UseADBKeyboard    *bool    `json:"use_adbkeyboard"`
	PasteX            int      `json:"paste_x"`
	PasteY            int      `json:"paste_y"`
	ClipboardExternal bool     `json:"clipboard_external"`
	Path              string   `json:"path"`
	Reinstall         *bool    `json:"reinstall"`
	TimeoutS          int      `json:"timeout_seconds"`
	Limit             int      `json:"limit"`
}

type auditListResult struct {
	Records []auditEntry `json:"records"`
}

type screenshotResult struct {
	OK     bool   `json:"ok"`
	Path   string `json:"path"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
	Kind   string `json:"kind"`
}

type doctorResult struct {
	Machine    string           `json:"machine"`
	Configured bool             `json:"configured"`
	State      string           `json:"state,omitempty"`
	ADBPath    string           `json:"adb_path,omitempty"`
	ADBVersion string           `json:"adb_version,omitempty"`
	Devices    []adbwire.Device `json:"devices,omitempty"`
	OK         *bool            `json:"ok,omitempty"`
	Error      string           `json:"error,omitempty"`
	Message    string           `json:"message,omitempty"`
}

func parseArgs(raw json.RawMessage) (toolArgs, error) {
	var a toolArgs
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return a, nil
	}
	if trimmed[0] != '{' {
		return a, errors.New("invalid arguments: expected JSON object")
	}
	if err := adbwire.CheckStrictJSONObject(raw, adbwire.MaxToolArgsJSONBytes); err != nil {
		return a, fmt.Errorf("invalid arguments: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return a, fmt.Errorf("invalid arguments: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return a, errors.New("invalid arguments: unexpected trailing tokens")
	}
	return a, nil
}

// resolveShellArgs computes the exact shell argv vector and display string for
// personaadb_shell. Both describeAction (approval card) and runShell execute
// through this helper so what the owner approves always equals what runs.
func resolveShellArgs(args toolArgs) ([]string, string, error) {
	cmdTrim := strings.TrimSpace(args.Command)
	if len(args.Argv) > 0 {
		if len(args.Argv) > adbnode.MaxShellArgs {
			return nil, "", fmt.Errorf("argv accepts at most %d items", adbnode.MaxShellArgs)
		}
		first := strings.TrimSpace(args.Argv[0])
		if first == "" {
			return nil, "", errors.New("argv[0] must not be empty")
		}
		if strings.HasPrefix(first, "-") {
			return nil, "", errors.New("shell command must not start with '-'")
		}
		total := 0
		for _, tok := range args.Argv {
			if adbwire.ContainsNUL(tok) {
				return nil, "", errors.New("argv must not contain NUL bytes")
			}
			total += len(tok)
			if total > maxHubShellCommandBytes {
				return nil, "", fmt.Errorf("argv exceeds %d bytes", maxHubShellCommandBytes)
			}
		}
		joined := strings.Join(args.Argv, " ")
		if cmdTrim != "" && cmdTrim != strings.TrimSpace(joined) {
			return nil, "", errors.New("command and argv conflict; pass only one or ensure they match")
		}
		return append([]string(nil), args.Argv...), joined, nil
	}
	if cmdTrim == "" {
		return nil, "", errors.New("command or argv is required")
	}
	if len(args.Command) > maxHubShellCommandBytes {
		return nil, "", fmt.Errorf("command exceeds %d bytes", maxHubShellCommandBytes)
	}
	if adbwire.ContainsNUL(args.Command) {
		return nil, "", errors.New("command must not contain NUL bytes")
	}
	if strings.HasPrefix(cmdTrim, "-") {
		return nil, "", errors.New("shell command must not start with '-'")
	}
	return []string{args.Command}, args.Command, nil
}

// callTool executes a tool after the confirmation gate has passed (or cards
// are disabled). confirmed records whether an approval card authorized it.
func (a *hubApp) callTool(ctx context.Context, name string, raw json.RawMessage, confirmed bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	args, err := parseArgs(raw)
	if err != nil {
		return "", err
	}
	cfg, _, audit := a.snapshot()
	start := time.Now()
	rec := auditEntry{
		Time:        nowRFC3339(),
		Tool:        name,
		Machine:     cfg.machine(),
		Confirmed:   confirmed,
		ConfirmMode: confirmMode(confirmed, cfg.confirmationRequired()),
	}

	var result any
	var resolvedSerial string
	var callErr error
	switch name {
	case "personaadb_devices":
		result = a.listDevices(ctx)
		if ctx.Err() != nil {
			callErr = ctx.Err()
		}
	case "personaadb_mdns":
		result, callErr = a.mdns(ctx)
	case "personaadb_doctor":
		result, callErr = a.doctor(ctx)
	case "personaadb_audit":
		limit := args.Limit
		if limit == 0 {
			limit = 50
		}
		result = auditListResult{Records: audit.tail(limit)}
	case "personaadb_screenshot":
		result, resolvedSerial, callErr = a.screenshot(ctx, args)
	case "personaadb_ui_tree":
		result, resolvedSerial, callErr = a.uiTree(ctx, args)
	case "personaadb_shell":
		result, resolvedSerial, callErr = a.runShell(ctx, args)
	case "personaadb_tap":
		result, resolvedSerial, callErr = a.tap(ctx, args)
	case "personaadb_swipe":
		result, resolvedSerial, callErr = a.swipe(ctx, args)
	case "personaadb_key":
		result, resolvedSerial, callErr = a.key(ctx, args)
	case "personaadb_text":
		result, resolvedSerial, callErr = a.inputText(ctx, args)
	case "personaadb_install":
		result, resolvedSerial, callErr = a.install(ctx, args)
	case "personaadb_connect":
		result, callErr = a.connect(ctx, args)
	case "personaadb_disconnect":
		result, resolvedSerial, callErr = a.disconnect(ctx, args)
	default:
		callErr = fmt.Errorf("unknown tool %q", name)
	}

	rec.DurationMS = time.Since(start).Milliseconds()
	rec.OK = callErr == nil && resultOK(result)
	rec.Serial = firstNonEmpty(resolvedSerial, strings.TrimSpace(args.Serial))
	switch r := result.(type) {
	case adbwire.TextResult:
		recordWireResult(&rec, r.Result)
	case adbwire.Result:
		recordWireResult(&rec, r)
	case adbwire.DevicesResult:
		recordWireResult(&rec, r.Result)
	case adbwire.MDNSResult:
		recordWireResult(&rec, r.Result)
	case screenshotResult:
		rec.OutBytes = r.Bytes
		rec.OutSHA256 = r.SHA256
	case doctorResult:
		rec.Error = r.Error
	}
	if callErr != nil {
		rec.Error = firstNonEmpty(rec.Error, callErr.Error())
	}
	rec.Op = opForTool(name)
	rec.Argv = auditArgv(name, args)
	audit.append(rec)

	if callErr != nil {
		return "", callErr
	}
	return renderResult(name, result), nil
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

func recordWireResult(rec *auditEntry, r adbwire.Result) {
	rec.ExitCode = r.ExitCode
	rec.Error = r.Error
	rec.OutBytes = len(r.Stdout) + len(r.Stderr)
	if rec.OutBytes > 0 {
		rec.OutSHA256 = hashBytes([]byte(r.Stdout + r.Stderr))
	}
}

func opForTool(name string) string {
	return strings.TrimPrefix(name, "personaadb_")
}

func auditArgv(name string, a toolArgs) []string {
	switch name {
	case "personaadb_shell":
		if len(a.Argv) > 0 {
			return append([]string{"shell"}, a.Argv...)
		}
		if a.Command != "" {
			return []string{"shell", a.Command}
		}
		return nil
	case "personaadb_install":
		if p, err := normalizeInstallPath(a.Path); err == nil {
			return []string{"install", p}
		}
		return []string{"install", a.Path}
	case "personaadb_connect":
		if addr, err := adbwire.ValidateEndpoint(a.Address); err == nil {
			return []string{"connect", addr}
		}
		return []string{"connect", a.Address}
	case "personaadb_disconnect":
		if s := strings.TrimSpace(a.Serial); s != "" {
			return []string{"disconnect", s}
		}
		return []string{"disconnect"}
	default:
		return nil
	}
}

func resultOK(v any) bool {
	switch r := v.(type) {
	case adbwire.TextResult:
		return r.OK
	case adbwire.Result:
		return r.OK
	case adbwire.DevicesResult:
		return r.OK
	case adbwire.MDNSResult:
		return r.OK
	case screenshotResult:
		return r.OK
	case doctorResult:
		return r.OK != nil && *r.OK
	case auditListResult:
		return true
	default:
		return false
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ---- device-routed call helpers ----

func (a *hubApp) routeCall(ctx context.Context, serial string, call adbwire.Call) (string, string, adbwire.Result, error) {
	if err := ctx.Err(); err != nil {
		return "", "", nodeCallErrResult(ctx, err), err
	}
	cfg, _, _ := a.snapshot()
	machine := cfg.machine()
	if machine == "" {
		return "", "", adbwire.Result{OK: false, ExitCode: -1, Error: "no_machine", Message: "no ADB jump node configured"}, errors.New("no ADB jump node configured")
	}
	authorized, err := a.authorizeSerial(ctx, serial)
	if err != nil {
		if ctx.Err() != nil {
			return machine, "", nodeCallErrResult(ctx, ctx.Err()), ctx.Err()
		}
		return machine, "", adbwire.Result{OK: false, ExitCode: -1, Error: "device_error", Message: err.Error()}, err
	}
	call.Serial = authorized
	opCtx := ctx
	if isWriteOp(call.Op) {
		leases := a.leaseTable()
		owner := leases.nextOwner()
		var opCancel context.CancelFunc
		opCtx, opCancel = context.WithCancel(ctx)
		defer opCancel()
		if !leases.acquireWithCancel(authorized, owner, opCancel) {
			return machine, authorized, adbwire.Result{OK: false, ExitCode: -1, Error: "device_busy", Message: "another persona-adb call holds the device lease; wait or cancel it"}, errors.New("device busy")
		}
		stopKeeper := leases.startLeaseKeeper(opCtx, authorized, owner, a.leaseRenewInterval(), opCancel)
		defer func() {
			stopKeeper()
			leases.release(authorized, owner)
		}()
	}
	res := a.nodeCall(opCtx, machine, call)
	if err := ctx.Err(); err != nil {
		return machine, authorized, res, err
	}
	if opCtx.Err() != nil {
		return machine, authorized, adbwire.Result{
			OK: false, ExitCode: -1, Error: "lease_revoked",
			Message: "device lease was revoked while call was in flight",
		}, nil
	}
	return machine, authorized, res, nil
}

// routeCallText is routeCall for Op=text but decodes the structured
// TextResult so the path/steps/menu/readback trace reaches the agent.
func (a *hubApp) routeCallText(ctx context.Context, serial string, call adbwire.Call) (string, string, adbwire.TextResult, error) {
	if err := ctx.Err(); err != nil {
		return "", "", adbwire.TextResult{Result: nodeCallErrResult(ctx, err)}, err
	}
	cfg, _, _ := a.snapshot()
	machine := cfg.machine()
	if machine == "" {
		return "", "", adbwire.TextResult{Result: adbwire.Result{OK: false, ExitCode: -1, Error: "no_machine", Message: "no ADB jump node configured"}}, errors.New("no ADB jump node configured")
	}
	authorized, err := a.authorizeSerial(ctx, serial)
	if err != nil {
		if ctx.Err() != nil {
			return machine, "", adbwire.TextResult{Result: nodeCallErrResult(ctx, ctx.Err())}, ctx.Err()
		}
		return machine, "", adbwire.TextResult{Result: adbwire.Result{OK: false, ExitCode: -1, Error: "device_error", Message: err.Error()}}, err
	}
	call.Serial = authorized
	opCtx := ctx
	if isWriteOp(call.Op) {
		leases := a.leaseTable()
		owner := leases.nextOwner()
		var opCancel context.CancelFunc
		opCtx, opCancel = context.WithCancel(ctx)
		defer opCancel()
		if !leases.acquireWithCancel(authorized, owner, opCancel) {
			return machine, authorized, adbwire.TextResult{Result: adbwire.Result{OK: false, ExitCode: -1, Error: "device_busy", Message: "another persona-adb call holds the device lease; wait or cancel it"}}, errors.New("device busy")
		}
		stopKeeper := leases.startLeaseKeeper(opCtx, authorized, owner, a.leaseRenewInterval(), opCancel)
		defer func() {
			stopKeeper()
			leases.release(authorized, owner)
		}()
	}
	res := a.nodeCallText(opCtx, machine, call)
	if err := ctx.Err(); err != nil {
		return machine, authorized, res, err
	}
	if opCtx.Err() != nil {
		return machine, authorized, adbwire.TextResult{
			Result: adbwire.Result{
				OK: false, ExitCode: -1, Error: "lease_revoked",
				Message: "device lease was revoked while call was in flight",
			},
			Path: "failed",
		}, nil
	}
	return machine, authorized, res, nil
}

func isWriteOp(op string) bool {
	switch op {
	case "shell", "tap", "swipe", "key", "longpress", "text", "install", "connect", "disconnect":
		return true
	default:
		return false
	}
}

func (a *hubApp) simpleCall(ctx context.Context, serial string, call adbwire.Call) (any, string, error) {
	_, resolved, res, err := a.routeCall(ctx, serial, call)
	if err != nil && ctx.Err() != nil {
		return res, resolved, ctx.Err()
	}
	if err != nil && res.Error == "device_busy" {
		return res, resolved, nil
	}
	return res, resolved, err
}

func (a *hubApp) tap(ctx context.Context, args toolArgs) (any, string, error) {
	if args.X == nil || args.Y == nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "x and y coordinates are required"}, "", nil
	}
	if *args.X < 0 || *args.Y < 0 || *args.X > 100000 || *args.Y > 100000 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "x and y coordinates must be within 0..100000"}, "", nil
	}
	return a.simpleCall(ctx, args.Serial, adbwire.Call{Op: "tap", X: *args.X, Y: *args.Y})
}

func resolveSwipeStart(primary, legacy *int, name string) (int, error) {
	if primary != nil && legacy != nil && *primary != *legacy {
		return 0, fmt.Errorf("conflicting %s1 and %s coordinates", name, name)
	}
	if primary != nil {
		return *primary, nil
	}
	if legacy != nil {
		return *legacy, nil
	}
	return 0, fmt.Errorf("%s1 is required", name)
}

func (a *hubApp) swipe(ctx context.Context, args toolArgs) (any, string, error) {
	x1, err := resolveSwipeStart(args.X1, args.X, "x")
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}, "", nil
	}
	y1, err := resolveSwipeStart(args.Y1, args.Y, "y")
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}, "", nil
	}
	if args.X2 == nil || args.Y2 == nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "x2 and y2 are required"}, "", nil
	}
	x2, y2 := *args.X2, *args.Y2
	if x1 < 0 || y1 < 0 || x2 < 0 || y2 < 0 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "swipe coordinates must be non-negative"}, "", nil
	}
	return a.simpleCall(ctx, args.Serial, adbwire.Call{
		Op: "swipe", X: x1, Y: y1, X2: x2, Y2: y2, DurationMs: args.DurationMs,
	})
}

func (a *hubApp) key(ctx context.Context, args toolArgs) (any, string, error) {
	if args.KeyCode == nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "key_code is required"}, "", nil
	}
	if *args.KeyCode < 0 || *args.KeyCode > 10000 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "key_code must be between 0 and 10000"}, "", nil
	}
	return a.simpleCall(ctx, args.Serial, adbwire.Call{Op: "key", KeyCode: *args.KeyCode})
}

func (a *hubApp) runShell(ctx context.Context, args toolArgs) (any, string, error) {
	shellArgs, _, err := resolveShellArgs(args)
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}, "", nil
	}
	timeoutS := args.TimeoutS
	if timeoutS <= 0 {
		cfg, _, _ := a.snapshot()
		timeoutS = cfg.timeoutS()
	}
	if timeoutS > maxHubShellTimeoutS {
		timeoutS = maxHubShellTimeoutS
	}
	call := adbwire.Call{Op: "shell", Args: shellArgs, TimeoutSeconds: timeoutS}
	_, resolved, res, err := a.routeCall(ctx, args.Serial, call)
	if err != nil {
		if ctx.Err() != nil {
			return res, resolved, ctx.Err()
		}
		return res, resolved, nil
	}
	return res, resolved, nil
}

func (a *hubApp) screenshot(ctx context.Context, args toolArgs) (any, string, error) {
	_, resolved, res, err := a.routeCall(ctx, args.Serial, adbwire.Call{Op: "screenshot"})
	if err != nil {
		if ctx.Err() != nil {
			return res, resolved, ctx.Err()
		}
		return res, resolved, nil
	}
	if !res.OK {
		return res, resolved, nil
	}
	maxB64 := base64.StdEncoding.EncodedLen(adbnode.MaxScreenshotBytes)
	if len(res.DataB64) > maxB64 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "too_large", Message: fmt.Sprintf("screenshot payload exceeds %d bytes", adbnode.MaxScreenshotBytes)}, resolved, nil
	}
	png, decErr := base64.StdEncoding.DecodeString(res.DataB64)
	if decErr != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "decode_failed", Message: decErr.Error()}, resolved, nil
	}
	if len(png) > adbnode.MaxScreenshotBytes {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "too_large", Message: fmt.Sprintf("screenshot exceeds %d bytes", adbnode.MaxScreenshotBytes)}, resolved, nil
	}
	if len(png) < 8 || !bytes.HasPrefix(png, []byte("\x89PNG\r\n\x1a\n")) {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_png", Message: "screenshot payload is not a valid PNG"}, resolved, nil
	}
	dir, dirErr := a.filesDir("screenshots")
	if dirErr != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "save_failed", Message: dirErr.Error()}, resolved, nil
	}
	path, wErr := a.writeArtifactAtomic(dir, sanitize(resolved), ".png", png)
	if wErr != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "save_failed", Message: wErr.Error()}, resolved, nil
	}
	return screenshotResult{
		OK:     true,
		Path:   path,
		Bytes:  len(png),
		SHA256: hashBytes(png),
		Kind:   "png",
	}, resolved, nil
}

func (a *hubApp) uiTree(ctx context.Context, args toolArgs) (any, string, error) {
	_, resolved, res, err := a.routeCall(ctx, args.Serial, adbwire.Call{Op: "ui_tree"})
	if err != nil {
		if ctx.Err() != nil {
			return res, resolved, ctx.Err()
		}
		return res, resolved, nil
	}
	if res.OK {
		if dir, dirErr := a.filesDir("uitree"); dirErr == nil {
			_, _ = a.writeArtifactAtomic(dir, sanitize(resolved), ".xml", []byte(res.Stdout))
		}
		res.Stdout = clipForModel(res.Stdout, 20000)
	}
	return res, resolved, nil
}

func (a *hubApp) inputText(ctx context.Context, args toolArgs) (any, string, error) {
	if strings.TrimSpace(args.Text) == "" {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "text is empty"}, "", nil
	}
	if len(args.Text) > adbnode.MaxTextBytes {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: fmt.Sprintf("text exceeds %d bytes", adbnode.MaxTextBytes)}, "", nil
	}
	if adbwire.ContainsNUL(args.Text) {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "text must not contain NUL bytes"}, "", nil
	}
	if args.X == nil || args.Y == nil || *args.X <= 0 || *args.Y <= 0 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "positive x and y target coordinates are required"}, "", nil
	}
	if args.PasteX < 0 || args.PasteY < 0 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "paste coordinates must be non-negative"}, "", nil
	}
	useKB := true
	if args.UseADBKeyboard != nil {
		useKB = *args.UseADBKeyboard
	}
	call := adbwire.Call{
		Op: "text", Text: args.Text, X: *args.X, Y: *args.Y,
		DurationMs:        args.LongPressMs,
		TryKey279First:    args.TryKey279First,
		UseADBKeyboard:    &useKB,
		PasteX:            args.PasteX,
		PasteY:            args.PasteY,
		ClipboardExternal: args.ClipboardExternal,
	}
	_, resolved, res, err := a.routeCallText(ctx, args.Serial, call)
	if err != nil {
		if ctx.Err() != nil {
			return res, resolved, ctx.Err()
		}
		return res, resolved, nil
	}
	return res, resolved, nil
}

func normalizeInstallPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("path is required")
	}
	if len(p) > 4096 || adbwire.ContainsControlOrNUL(p) || !filepath.IsAbs(p) {
		return "", errors.New("path must be an absolute path without control characters")
	}
	return filepath.Clean(p), nil
}

func (a *hubApp) install(ctx context.Context, args toolArgs) (any, string, error) {
	p, err := normalizeInstallPath(args.Path)
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}, "", nil
	}
	reinstall := true
	if args.Reinstall != nil {
		reinstall = *args.Reinstall
	}
	_, resolved, res, err := a.routeCall(ctx, args.Serial, adbwire.Call{Op: "install", Path: p, Reinstall: reinstall})
	if err != nil {
		if ctx.Err() != nil {
			return res, resolved, ctx.Err()
		}
		return res, resolved, nil
	}
	return res, resolved, nil
}

// nodeOnlyCall forwards a device-independent node op (connect/disconnect).
// It must not go through authorizeSerial, which resolves an empty serial
// against the online device set and would reject connect when zero devices
// are currently listed (the exact situation wireless reconnect fixes).
func (a *hubApp) nodeOnlyCall(ctx context.Context, call adbwire.Call) (adbwire.Result, error) {
	if err := ctx.Err(); err != nil {
		return nodeCallErrResult(ctx, err), err
	}
	cfg, _, _ := a.snapshot()
	machine := cfg.machine()
	if machine == "" {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "no_machine", Message: "no ADB jump node configured"}, nil
	}
	res := a.nodeCall(ctx, machine, call)
	if err := ctx.Err(); err != nil {
		return res, err
	}
	return res, nil
}

func (a *hubApp) mdns(ctx context.Context) (any, error) {
	if err := ctx.Err(); err != nil {
		return adbwire.MDNSResult{Result: nodeCallErrResult(ctx, err)}, err
	}
	cfg, _, _ := a.snapshot()
	machine := cfg.machine()
	if machine == "" {
		return adbwire.MDNSResult{Result: adbwire.Result{OK: false, ExitCode: -1, Error: "no_machine", Message: "no ADB jump node configured"}}, nil
	}
	res := a.nodeCallMDNS(ctx, machine, adbwire.Call{Op: "mdns"})
	if err := ctx.Err(); err != nil {
		return res, err
	}
	return res, nil
}

func (a *hubApp) connect(ctx context.Context, args toolArgs) (any, error) {
	address, err := adbwire.ValidateEndpoint(args.Address)
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}, nil
	}
	return a.nodeOnlyCall(ctx, adbwire.Call{Op: "connect", Address: address})
}

func (a *hubApp) disconnect(ctx context.Context, args toolArgs) (any, string, error) {
	serial := strings.TrimSpace(args.Serial)
	if serial != "" {
		endpoint, err := adbwire.ValidateEndpoint(serial)
		if err != nil {
			return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "disconnect serial must be a valid host:port wireless endpoint"}, "", nil
		}
		res, callErr := a.nodeOnlyCall(ctx, adbwire.Call{Op: "disconnect", Address: endpoint})
		a.leaseTable().revoke(endpoint)
		return res, endpoint, callErr
	}
	res, callErr := a.nodeOnlyCall(ctx, adbwire.Call{Op: "disconnect"})
	a.leaseTable().revokeAll()
	return res, "", callErr
}

func (a *hubApp) doctor(ctx context.Context) (doctorResult, error) {
	if err := ctx.Err(); err != nil {
		return doctorResult{}, err
	}
	cfg, _, _ := a.snapshot()
	out := doctorResult{Machine: cfg.machine(), Configured: cfg.machine() != ""}
	if cfg.machine() == "" {
		out.State = "not_configured"
		return out, nil
	}
	devices := a.listDevices(ctx)
	if err := ctx.Err(); err != nil {
		return out, err
	}
	ok := devices.OK
	out.ADBPath = devices.ADBPath
	out.ADBVersion = devices.ADBVersion
	out.Devices = devices.Devices
	out.OK = &ok
	if !devices.OK {
		out.Error = devices.Error
		out.Message = devices.Message
	}
	return out, nil
}

// ---- confirmation actions ----

var dangerPatterns = []struct {
	category string
	re       *regexp.Regexp
}{
	{"uninstall", regexp.MustCompile(`(?i)\bpm\s+uninstall\b|\badb\s+uninstall\b`)},
	{"clear_data", regexp.MustCompile(`(?i)\bpm\s+clear\b`)},
	{"delete_file", regexp.MustCompile(`(?i)\brm\s+-[rRf]|\brm\s+.*\*/`)},
	{"system_security", regexp.MustCompile(`(?i)\bsettings\s+put\s+secure\b|\bpm\s+grant\b|\bappops\b|\bime\s+(set|enable)\b|\blocksettings\b`)},
	{"install", regexp.MustCompile(`(?i)\binstall\b`)},
	{"reboot", regexp.MustCompile(`(?i)\breboot\b|\bsetprop\b`)},
}

// classifyDanger returns the matched categories for a shell command. This is
// intentionally coarse (false positives are acceptable; the card shows the
// full command). It is NOT a filter: unmatched commands still run.
func classifyDanger(command string) []string {
	var cats []string
	for _, p := range dangerPatterns {
		if p.re.MatchString(command) {
			cats = append(cats, p.category)
		}
	}
	return cats
}

func (a *hubApp) describeAction(ctx context.Context, name string, raw json.RawMessage) (describeActionResult, error) {
	if err := ctx.Err(); err != nil {
		return describeActionResult{}, err
	}
	if !isWriteTool(name) {
		return describeActionResult{}, fmt.Errorf("unknown action tool %q", name)
	}
	args, err := parseArgs(raw)
	if err != nil {
		return describeActionResult{}, err
	}
	summary := fmt.Sprintf("ADB write action %s.", name)
	cats := []string{}
	switch name {
	case "personaadb_shell":
		_, display, shellErr := resolveShellArgs(args)
		if shellErr != nil {
			return describeActionResult{}, shellErr
		}
		cats = classifyDanger(display)
		if len(cats) > 0 {
			summary = fmt.Sprintf("ADB command matches sensitive categories %v:\n%s", cats, clipForModel(display, 500))
		} else {
			summary = "ADB shell command will run directly on the phone (no high-risk pattern matched; review the command):\n" + clipForModel(display, 500)
		}
	case "personaadb_install":
		p, pErr := normalizeInstallPath(args.Path)
		if pErr != nil {
			return describeActionResult{}, pErr
		}
		cats = []string{"install"}
		summary = "Install APK on the phone from the node path: " + clipForModel(p, 500)
	case "personaadb_connect":
		addr, addrErr := adbwire.ValidateEndpoint(args.Address)
		if addrErr != nil {
			return describeActionResult{}, addrErr
		}
		cats = []string{"connect"}
		summary = "Connect wireless ADB endpoint on the node: " + addr
	case "personaadb_disconnect":
		cats = []string{"disconnect"}
		if s := strings.TrimSpace(args.Serial); s != "" {
			addr, addrErr := adbwire.ValidateEndpoint(s)
			if addrErr != nil {
				return describeActionResult{}, errors.New("disconnect serial must be a valid host:port wireless endpoint")
			}
			summary = "Disconnect wireless ADB endpoint " + addr + " and release its device lease."
		} else {
			summary = "Disconnect wireless ADB endpoints and release all device leases."
		}
	}
	return describeActionResult{
		Action:     actionDescriptor{Name: name, Visible: "owner"},
		Summary:    summary,
		Categories: cats,
	}, nil
}

func actionFingerprint(name string, raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	var compact bytes.Buffer
	if len(trimmed) > 0 && json.Compact(&compact, trimmed) == nil {
		trimmed = compact.Bytes()
	}
	buf := make([]byte, 0, len(name)+1+len(trimmed))
	buf = append(buf, name...)
	buf = append(buf, 0)
	buf = append(buf, trimmed...)
	return hashBytes(buf)
}

func (a *hubApp) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (doActionResult, error) {
	if err := ctx.Err(); err != nil {
		return doActionResult{}, err
	}
	if !isWriteTool(name) {
		return doActionResult{}, fmt.Errorf("unknown action tool %q", name)
	}
	// The hub only routes here after the owner approved the card. Deduplicate
	// retries by request_id and detach execution from the leader's request
	// context with a bounded timeout so leader cancellation never aborts an
	// already-started phone write or poisons coalesced waiters and retries.
	fp := actionFingerprint(name, raw)
	baseCtx := context.WithoutCancel(ctx)
	timeout := a.actionWriteTimeout()
	text, err := a.writeLedger().do(ctx, requestID, fp, func() (string, error) {
		writeCtx, cancel := context.WithTimeout(baseCtx, timeout)
		defer cancel()
		return a.callTool(writeCtx, name, raw, true)
	})
	if err != nil {
		return doActionResult{}, err
	}
	return doActionResult{Text: text, RequestID: requestID}, nil
}

// ---- rendering / fs helpers ----

func (a *hubApp) filesDir(sub string) (string, error) {
	a.mu.Lock()
	dir := a.dataDir
	if dir == "" {
		if a.fallbackDir == "" {
			tmp, err := os.MkdirTemp("", "persona-adb-*")
			if err != nil {
				a.mu.Unlock()
				return "", errors.New("could not create artifact directory")
			}
			a.fallbackDir = tmp
		}
		dir = a.fallbackDir
	}
	a.mu.Unlock()
	if err := ensureSafeDir(dir); err != nil {
		return "", err
	}
	target := filepath.Join(dir, sub)
	if err := ensureSafeDir(target); err != nil {
		return "", err
	}
	return target, nil
}

func (a *hubApp) writeArtifactAtomic(dir, prefix, ext string, data []byte) (string, error) {
	if err := ensureSafeDir(dir); err != nil {
		return "", err
	}
	seq := a.fileSeq.Add(1)
	name := fmt.Sprintf("%s-%s-%d%s", prefix, time.Now().UTC().Format("20060102-150405"), seq, ext)
	finalPath := filepath.Join(dir, name)
	if err := rejectSymlink(finalPath); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", errors.New("could not create artifact file")
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", errors.New("could not write artifact file")
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", errors.New("could not write artifact file")
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", errors.New("could not write artifact file")
	}
	if err := tmp.Close(); err != nil {
		return "", errors.New("could not write artifact file")
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", errors.New("could not store artifact file")
	}
	cleanup = false
	return finalPath, nil
}

func sanitize(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "nodefault"
	}
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.TrimLeft(b.String(), ".")
	if out == "" {
		return "nodefault"
	}
	if len(out) > 64 {
		return out[:64]
	}
	return out
}

func clipForModel(s string, n int) string {
	return adbwire.ClipUTF8(s, n, "\n…[truncated]")
}

func renderResult(name string, v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
