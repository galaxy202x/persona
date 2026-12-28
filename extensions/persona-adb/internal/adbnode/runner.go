// Package adbnode implements the node-side ADB executor: it runs the local adb
// binary with argv arrays, parses `adb devices -l`, captures bounded output and
// implements the verified Chinese-text path (clipboard -> long-press -> system
// Paste menu). It has no Persona/SDK dependency so it can be unit tested with
// fake adb executables.
package adbnode

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

const (
	DefaultTimeoutSeconds = 30
	MaxTimeoutSeconds     = 300
	DefaultMaxOutputBytes = 64 << 10
	MaxOutputBytesCap     = 4 << 20
	MaxScreenshotBytes    = 8 << 20
	MaxShellArgs          = 64
	MaxShellArgBytes      = 64 << 10
	MaxTextBytes          = 20000
	DefaultWaitDelay      = 2 * time.Second
	longPressMinMs        = 700
	longPressMaxMs        = 2000
	pasteMenuWait         = 900 * time.Millisecond
)

// Errors are wire error codes.
var (
	ErrADBMissing = errors.New("adb executable not found")
	ErrTimeout    = errors.New("adb command timed out")
	ErrBadArgs    = errors.New("invalid adb arguments")
)

// Runner executes adb on the node machine.
type Runner struct {
	// ADBPath overrides PATH lookup when non-empty.
	ADBPath string
	// LookPath is injectable for tests.
	LookPath func(string) (string, error)
	// Now is injectable.
	Now func() time.Time
	// Sleep is injectable.
	Sleep func(context.Context, time.Duration) error
	// WaitDelay bounds how long cmd.Wait waits for inherited stdout/stderr pipes
	// after cancellation or timeout. Zero uses DefaultWaitDelay.
	WaitDelay time.Duration
}

// New builds a Runner with production defaults.
func New(adbPath string) *Runner {
	return &Runner{
		ADBPath:   adbPath,
		LookPath:  exec.LookPath,
		Now:       time.Now,
		Sleep:     sleepCtx,
		WaitDelay: DefaultWaitDelay,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (r *Runner) sleep(ctx context.Context, d time.Duration) error {
	if r != nil && r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	return sleepCtx(ctx, d)
}

func (r *Runner) waitDelay() time.Duration {
	if r != nil && r.WaitDelay > 0 {
		return r.WaitDelay
	}
	return DefaultWaitDelay
}

func ctxErrorResult(ctx context.Context, err error) adbwire.Result {
	if err == nil && ctx != nil {
		err = ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "timeout", Message: "adb command timed out"}
	}
	return adbwire.Result{OK: false, ExitCode: -1, Error: "canceled", Message: "adb command canceled"}
}

func redactPathText(s, path, replacement string) string {
	if s == "" || path == "" || path == "." || path == string(filepath.Separator) {
		return s
	}
	return strings.ReplaceAll(s, path, replacement)
}

// redactHostText removes node host paths from error text before it leaves the
// node: the resolved adb binary, the user's home directory, and any extra
// caller-supplied absolute paths.
func (r *Runner) redactHostText(s, bin string, extra ...string) string {
	if s == "" {
		return s
	}
	if bin != "" {
		base := filepath.Base(bin)
		if base == "." || base == string(filepath.Separator) || base == "" {
			base = "adb"
		}
		s = redactPathText(s, bin, base)
	}
	for _, p := range extra {
		if p == "" || p == "." || p == string(filepath.Separator) {
			continue
		}
		base := filepath.Base(p)
		if base == "." || base == string(filepath.Separator) || base == "" {
			base = "path"
		}
		s = redactPathText(s, p, base)
	}
	if home, err := os.UserHomeDir(); err == nil && len(home) > 1 {
		s = redactPathText(s, home, "~")
	}
	return s
}

func (r *Runner) redactResultHostText(res *adbwire.Result, bin string, extra ...string) {
	res.Stdout = r.redactHostText(res.Stdout, bin, extra...)
	res.Stderr = r.redactHostText(res.Stderr, bin, extra...)
	res.Message = r.redactHostText(res.Message, bin, extra...)
}

func validateOptionalSerial(serial string) (string, error) {
	if strings.TrimSpace(serial) == "" {
		return "", nil
	}
	return adbwire.ValidateSerial(serial)
}

// resolveADB finds the adb binary: explicit config first, then PATH, then the
// well-known platform-tools locations. The Persona node is often launched by
// launchd/systemd with a minimal PATH that does not include the Android SDK.
func (r *Runner) resolveADB() (string, error) {
	if p := strings.TrimSpace(r.ADBPath); p != "" {
		if adbwire.ContainsControlOrNUL(p) {
			return "", fmt.Errorf("%w: adb_path contains control characters", ErrBadArgs)
		}
		return p, nil
	}
	look := r.LookPath
	if look == nil {
		look = exec.LookPath
	}
	if p, err := look("adb"); err == nil {
		return p, nil
	}
	for _, cand := range wellKnownADBPaths() {
		if isExecutableFile(cand) {
			return cand, nil
		}
	}
	return "", ErrADBMissing
}

// wellKnownADBPaths returns platform-tools locations used by Android Studio and
// common package managers on the node's OS.
func wellKnownADBPaths() []string {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		switch runtime.GOOS {
		case "darwin":
			paths = append(paths,
				filepath.Join(home, "Library/Android/sdk/platform-tools/adb"),
				"/opt/homebrew/share/android-commandlinetools/platform-tools/adb",
				"/usr/local/share/android-sdk/platform-tools/adb",
			)
		default:
			paths = append(paths,
				filepath.Join(home, "Android/Sdk/platform-tools/adb"),
				filepath.Join(home, "android-sdk/platform-tools/adb"),
				"/opt/android-sdk/platform-tools/adb",
				"/usr/lib/android-sdk/platform-tools/adb",
			)
		}
	}
	return paths
}

func isExecutableFile(p string) bool {
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return false
	}
	return st.Mode()&0o111 != 0
}

// run executes one adb invocation and maps the result to the wire shape.
func (r *Runner) run(ctx context.Context, timeoutS int, maxOut int, args ...string) adbwire.Result {
	return r.runWithRedactions(ctx, timeoutS, maxOut, nil, args...)
}

func (r *Runner) runWithRedactions(ctx context.Context, timeoutS, maxOut int, extraPaths []string, args ...string) adbwire.Result {
	if err := ctx.Err(); err != nil {
		return ctxErrorResult(ctx, err)
	}
	if maxOut <= 0 {
		maxOut = DefaultMaxOutputBytes
	}
	if maxOut > MaxOutputBytesCap {
		maxOut = MaxOutputBytesCap
	}
	if timeoutS <= 0 {
		timeoutS = DefaultTimeoutSeconds
	}
	if timeoutS > MaxTimeoutSeconds {
		timeoutS = MaxTimeoutSeconds
	}
	bin, err := r.resolveADB()
	if err != nil {
		if errors.Is(err, ErrBadArgs) {
			return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}
		}
		return adbwire.Result{OK: false, ExitCode: -1, Error: "adb_missing", Message: err.Error()}
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutS)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cctx, bin, args...)
	cmd.WaitDelay = r.waitDelay()
	var stdout, stderr boundedBuffer
	stdout.Limit = maxOut
	stderr.Limit = maxOut
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := r.now()
	runErr := cmd.Run()
	_ = start

	res := adbwire.Result{
		Stdout:    stdout.String(),
		Stderr:    stderr.String(),
		Truncated: stdout.Truncated || stderr.Truncated,
	}
	if cctx.Err() != nil {
		res.OK = false
		res.ExitCode = -1
		if errors.Is(cctx.Err(), context.DeadlineExceeded) {
			res.Error = "timeout"
			res.Message = fmt.Sprintf("adb command timed out after %ds", timeoutS)
		} else {
			res.Error = "canceled"
			res.Message = "adb command canceled"
		}
		r.redactResultHostText(&res, bin, extraPaths...)
		return res
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
		res.OK = false
		if isMissingExec(runErr) {
			res.Error = "adb_missing"
			res.Message = "adb executable not found"
		} else {
			res.Error = "exit_nonzero"
			if res.Stderr != "" {
				res.Message = strings.TrimSpace(firstLines(res.Stderr, 3))
			} else if exitErr != nil {
				res.Message = fmt.Sprintf("adb exited with status %d", res.ExitCode)
			} else {
				res.Message = "adb command failed"
			}
		}
		r.redactResultHostText(&res, bin, extraPaths...)
		return res
	}
	res.OK = true
	res.ExitCode = 0
	return res
}

func (r *Runner) now() time.Time {
	if r != nil && r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func firstLines(s string, n int) string {
	lines := strings.SplitN(strings.TrimSpace(s), "\n", n+1)
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

// targetArgs prepends -s serial when set.
func targetArgs(serial string, rest ...string) []string {
	if strings.TrimSpace(serial) == "" {
		return rest
	}
	return append([]string{"-s", serial}, rest...)
}

// Devices runs `adb devices -l` and parses the rows.
func (r *Runner) Devices(ctx context.Context) adbwire.DevicesResult {
	res := r.run(ctx, 15, DefaultMaxOutputBytes, "devices", "-l")
	out := adbwire.DevicesResult{Result: res}
	if !res.OK {
		return out
	}
	bin, _ := r.resolveADB()
	out.ADBPath = bin
	out.Devices = parseDevices(res.Stdout)
	if err := ctx.Err(); err != nil {
		out.Result = ctxErrorResult(ctx, err)
		out.Devices = nil
		return out
	}
	ver := r.run(ctx, 10, 1024, "version")
	if ver.Error == "canceled" || ver.Error == "timeout" {
		out.Result = ver
		out.Devices = nil
		return out
	}
	if ver.OK {
		out.ADBVersion = strings.TrimSpace(firstLines(ver.Stdout, 1))
	}
	return out
}

// parseDevices parses `adb devices -l` output without external deps.
func parseDevices(stdout string) []adbwire.Device {
	var devs []adbwire.Device
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if fields[0] == "List" || fields[0] == "*" {
			continue
		}
		d := adbwire.Device{Serial: fields[0], State: fields[1]}
		for _, f := range fields[2:] {
			k, v, ok := strings.Cut(f, ":")
			if !ok {
				continue
			}
			switch k {
			case "model":
				d.Model = v
			case "product":
				d.Product = v
			case "device":
				d.Device = v
			case "transport_id":
				d.Transport = "usb"
			}
		}
		// transport:usb / transport:local is present as a key; keep raw hint.
		if d.Transport == "" {
			for _, f := range fields[2:] {
				if strings.HasPrefix(f, "transport:") {
					d.Transport = strings.TrimPrefix(f, "transport:")
				}
			}
		}
		devs = append(devs, d)
	}
	return devs
}

// Shell runs one adb shell command token vector. The tokens are passed as
// separate argv after `shell`; adb joins them for the device shell. Callers
// that need shell features (pipes, redirects) must pass a single command
// string as the sole token (the tool exposes both shapes).
func (r *Runner) Shell(ctx context.Context, serial string, args []string, timeoutS, maxOut int) adbwire.Result {
	cleanSerial, err := validateOptionalSerial(serial)
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}
	}
	if len(args) == 0 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "shell requires at least one argument"}
	}
	if len(args) > MaxShellArgs {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: fmt.Sprintf("shell accepts at most %d arguments", MaxShellArgs)}
	}
	first := strings.TrimSpace(args[0])
	if first == "" {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "shell command is empty"}
	}
	if strings.HasPrefix(first, "-") {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "shell command must not start with '-'"}
	}
	totalBytes := 0
	for _, tok := range args {
		if adbwire.ContainsNUL(tok) {
			return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "shell arguments must not contain NUL bytes"}
		}
		totalBytes += len(tok)
		if totalBytes > MaxShellArgBytes {
			return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: fmt.Sprintf("shell arguments exceed %d bytes", MaxShellArgBytes)}
		}
	}
	argv := append(targetArgs(cleanSerial, "shell"), args...)
	return r.run(ctx, timeoutS, maxOut, argv...)
}

// Screenshot captures a PNG via exec-out screencap -p (binary safe) while
// enforcing a hard memory ceiling on stdout capture.
func (r *Runner) Screenshot(ctx context.Context, serial string) adbwire.Result {
	if err := ctx.Err(); err != nil {
		return ctxErrorResult(ctx, err)
	}
	cleanSerial, err := validateOptionalSerial(serial)
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}
	}
	bin, err := r.resolveADB()
	if err != nil {
		if errors.Is(err, ErrBadArgs) {
			return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}
		}
		return adbwire.Result{OK: false, ExitCode: -1, Error: "adb_missing", Message: err.Error()}
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	argv := targetArgs(cleanSerial, "exec-out", "screencap", "-p")
	cmd := exec.CommandContext(cctx, bin, argv...)
	cmd.WaitDelay = r.waitDelay()
	stdout := boundedBuffer{Limit: MaxScreenshotBytes, onTrunc: cancel}
	stderr := boundedBuffer{Limit: 4096}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if stdout.Truncated {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "too_large", Message: fmt.Sprintf("screenshot exceeds %d bytes", MaxScreenshotBytes)}
	}
	if cctx.Err() != nil {
		if errors.Is(cctx.Err(), context.DeadlineExceeded) {
			return adbwire.Result{OK: false, ExitCode: -1, Error: "timeout", Message: "screenshot timed out"}
		}
		return adbwire.Result{OK: false, ExitCode: -1, Error: "canceled", Message: "screenshot canceled"}
	}
	if runErr != nil {
		code := "exit_nonzero"
		msg := strings.TrimSpace(stderr.String())
		if isMissingExec(runErr) {
			code = "adb_missing"
			msg = "adb executable not found"
		} else if msg == "" {
			if ec := exitCode(runErr); ec >= 0 {
				msg = fmt.Sprintf("adb exited with status %d", ec)
			} else {
				msg = "adb command failed"
			}
		}
		return adbwire.Result{OK: false, ExitCode: exitCode(runErr), Error: code, Message: r.redactHostText(msg, bin)}
	}
	data := stdout.Bytes()
	if len(data) < 8 || !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_png", Message: "screencap did not return a PNG; device may be locked or unsupported", Stderr: r.redactHostText(stderr.String(), bin)}
	}
	return adbwire.Result{
		OK:       true,
		ExitCode: 0,
		DataB64:  base64.StdEncoding.EncodeToString(data),
		DataKind: "png",
	}
}

// UIXML dumps the UI hierarchy and returns the XML text. It runs uiautomator
// dump to the device temp path then cats it.
func (r *Runner) UIXML(ctx context.Context, serial string) adbwire.Result {
	cleanSerial, err := validateOptionalSerial(serial)
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}
	}
	dump := r.Shell(ctx, cleanSerial, []string{"uiautomator", "dump", "/sdcard/persona-adb-ui.xml"}, 25, 4096)
	if !dump.OK {
		return dump
	}
	if err := ctx.Err(); err != nil {
		return ctxErrorResult(ctx, err)
	}
	res := r.Shell(ctx, cleanSerial, []string{"cat", "/sdcard/persona-adb-ui.xml"}, 25, 2<<20)
	if res.OK && strings.TrimSpace(res.Stdout) == "" {
		res.OK = false
		res.Error = "empty_ui"
		res.Message = "uiautomator dump produced no XML"
	}
	return res
}

// Tap sends input tap.
func (r *Runner) Tap(ctx context.Context, serial string, x, y int) adbwire.Result {
	if x < 0 || y < 0 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "coordinates must be non-negative"}
	}
	return r.Shell(ctx, serial, []string{"input", "tap", fmt.Sprint(x), fmt.Sprint(y)}, 15, 4096)
}

// Key sends a keyevent code.
func (r *Runner) Key(ctx context.Context, serial string, code int) adbwire.Result {
	if code < 0 || code > 10000 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "key code out of range"}
	}
	return r.Shell(ctx, serial, []string{"input", "keyevent", fmt.Sprint(code)}, 15, 4096)
}

// Swipe sends input swipe; coordinates must be non-negative and duration is clamped.
func (r *Runner) Swipe(ctx context.Context, serial string, x1, y1, x2, y2, durationMs int) adbwire.Result {
	if x1 < 0 || y1 < 0 || x2 < 0 || y2 < 0 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "coordinates must be non-negative"}
	}
	if durationMs <= 0 {
		durationMs = 300
	}
	if durationMs > 10000 {
		durationMs = 10000
	}
	return r.Shell(ctx, serial, []string{"input", "swipe",
		fmt.Sprint(x1), fmt.Sprint(y1), fmt.Sprint(x2), fmt.Sprint(y2), fmt.Sprint(durationMs)}, 20, 4096)
}

// LongPress performs a same-point swipe of the given duration.
func (r *Runner) LongPress(ctx context.Context, serial string, x, y, durationMs int) adbwire.Result {
	if x < 0 || y < 0 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "coordinates must be non-negative"}
	}
	if durationMs < longPressMinMs {
		durationMs = longPressMinMs
	}
	if durationMs > longPressMaxMs {
		durationMs = longPressMaxMs
	}
	return r.Swipe(ctx, serial, x, y, x, y, durationMs)
}

// Install executes host-side `adb [-s serial] install [-r] <path>` directly
// without invoking `adb shell`. Path must be an absolute non-symlink regular file.
func (r *Runner) Install(ctx context.Context, serial, apkPath string, reinstall bool, timeoutS int) adbwire.Result {
	cleanSerial, err := validateOptionalSerial(serial)
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}
	}
	p := strings.TrimSpace(apkPath)
	if p == "" {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "install requires a local apk path on the node"}
	}
	if len(p) > 4096 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "install path exceeds 4096 bytes"}
	}
	if adbwire.ContainsControlOrNUL(p) {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "install path must not contain control characters"}
	}
	if !filepath.IsAbs(p) {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "install path must be an absolute path on the node"}
	}
	p = filepath.Clean(p)
	fi, err := os.Lstat(p)
	if err != nil {
		msg := "install path is not accessible"
		if errors.Is(err, os.ErrNotExist) {
			msg = "install path does not exist"
		}
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: msg}
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "install path must not be a symlink"}
	}
	if !fi.Mode().IsRegular() {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "install path must be a regular file"}
	}
	apkFile, err := openInstallFileNoFollow(p)
	if err != nil {
		msg := "install path is not accessible"
		if errors.Is(err, os.ErrNotExist) {
			msg = "install path does not exist"
		}
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: msg}
	}
	fstat, err := apkFile.Stat()
	if err != nil {
		_ = apkFile.Close()
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "install path is not accessible"}
	}
	if !fstat.Mode().IsRegular() {
		_ = apkFile.Close()
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "install path must be a regular file"}
	}
	if err := apkFile.Close(); err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: "install path is not accessible"}
	}
	args := []string{"install"}
	if reinstall {
		args = append(args, "-r")
	}
	args = append(args, p)
	if timeoutS <= 0 {
		timeoutS = MaxTimeoutSeconds
	}
	res := r.runWithRedactions(ctx, timeoutS, 8192, []string{p}, targetArgs(cleanSerial, args...)...)
	return res
}

// Disconnect executes host-side `adb disconnect [host:port]` directly without
// invoking `adb shell`.
func (r *Runner) Disconnect(ctx context.Context, address string) adbwire.Result {
	addr := strings.TrimSpace(address)
	if addr == "" {
		return r.run(ctx, 15, 4096, "disconnect")
	}
	validAddr, err := adbwire.ValidateEndpoint(addr)
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}
	}
	return r.run(ctx, 15, 4096, "disconnect", validAddr)
}

// MDNServices runs the host-side `adb mdns services` discovery and parses
// advertised wireless-debugging endpoints. It is read-only and runs on the
// node host (not `adb shell`, which executes on the phone). A freshly started
// adb server often has an empty mDNS cache on the first query, so poll a few
// times until a connect endpoint appears or the deadline passes.
func (r *Runner) MDNServices(ctx context.Context) adbwire.MDNSResult {
	if err := ctx.Err(); err != nil {
		return adbwire.MDNSResult{Result: ctxErrorResult(ctx, err)}
	}
	// Ensure the local adb server is up so mDNS discovery is initialized.
	startRes := r.run(ctx, 15, 4096, "start-server")
	if startRes.Error == "canceled" || startRes.Error == "timeout" || ctx.Err() != nil {
		if startRes.Error == "" {
			startRes = ctxErrorResult(ctx, ctx.Err())
		}
		return adbwire.MDNSResult{Result: startRes}
	}
	var last adbwire.Result
	var all []adbwire.MDNSService
	seen := map[string]bool{}
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			if err := r.sleep(ctx, 1500*time.Millisecond); err != nil {
				return adbwire.MDNSResult{Result: ctxErrorResult(ctx, err)}
			}
		}
		res := r.run(ctx, 8, 16<<10, "mdns", "services")
		if res.Error == "canceled" || res.Error == "timeout" || ctx.Err() != nil {
			if res.Error == "" {
				res = ctxErrorResult(ctx, ctx.Err())
			}
			return adbwire.MDNSResult{Result: res}
		}
		last = res
		if !res.OK {
			continue
		}
		for _, svc := range parseMDNSServices(res.Stdout) {
			if !seen[svc.Address] {
				seen[svc.Address] = true
				all = append(all, svc)
			}
		}
		// Connect endpoints are what a reconnect needs; pairing-only rows do
		// not make this a success for discovery.
		for _, svc := range all {
			if strings.Contains(svc.Type, "_adb-tls-connect") || strings.Contains(svc.Name, "_adb-tls-connect") {
				out := adbwire.MDNSResult{Result: res, Services: all}
				return out
			}
		}
	}
	out := adbwire.MDNSResult{Result: last, Services: all}
	if len(all) == 0 && last.OK {
		out.Message = "no mDNS services advertised; the phone may be locked, wireless debugging suspended, or not on the same LAN"
	}
	return out
}

// parseMDNSServices extracts host:port endpoints from `adb mdns services`.
// Observed rows look like:
//
//	adb-ABCD1234._adb-tls-connect._tcp  _adb-tls-connect._tcp  10.254.72.195:37123
//
// Newer platform-tools print the endpoint as the final whitespace field; the
// service type column may be absent.
func parseMDNSServices(stdout string) []adbwire.MDNSService {
	var out []adbwire.MDNSService
	seen := map[string]bool{}
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" || strings.HasPrefix(line, "List of") || strings.HasPrefix(line, "Service Name") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		addr := fields[len(fields)-1]
		if !validEndpoint(addr) {
			continue
		}
		if seen[addr] {
			continue
		}
		seen[addr] = true
		svc := adbwire.MDNSService{Address: addr}
		if len(fields) >= 3 {
			svc.Name = fields[0]
			svc.Type = fields[1]
		} else {
			svc.Name = fields[0]
		}
		out = append(out, svc)
	}
	return out
}

// Connect runs `adb connect <host:port>` for a wireless debugging endpoint.
func (r *Runner) Connect(ctx context.Context, address string) adbwire.Result {
	addr, err := adbwire.ValidateEndpoint(address)
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "bad_args", Message: err.Error()}
	}
	return r.run(ctx, 15, 4096, "connect", addr)
}

func validEndpoint(s string) bool {
	_, err := adbwire.ValidateEndpoint(s)
	return err == nil
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// isMissingExec reports whether the adb binary could not be started (missing
// explicit path or PATH lookup failure wrapped by exec).
func isMissingExec(err error) bool {
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, ErrADBMissing) {
		return true
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) && errors.Is(pathErr.Err, os.ErrNotExist) {
		return true
	}
	return false
}
