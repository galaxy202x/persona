package adbnode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

func writeMockADB(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("mock adb script requires POSIX sh")
	}
	p := filepath.Join(t.TempDir(), "mock-adb.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInstallUsesHostADBAndRejectsUnsafePaths(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "argv.log")
	adb := writeMockADB(t, `printf '%s\n' "$*" >> "`+logPath+`"
if [ "$1" = "-s" ]; then shift 2; fi
case "$1" in
  install)
    for last; do :; done
    case "$last" in
      *.apk|*.apex) ;;
      *) echo "adb: filename doesn't end .apk: $last" >&2; exit 1 ;;
    esac
    echo "Success"; exit 0 ;;
  shell) echo "unexpected shell invocation: $*" >&2; exit 1 ;;
esac
exit 1
`)
	tmpDir := t.TempDir()
	apk := filepath.Join(tmpDir, "app.apk")
	if err := os.WriteFile(apk, []byte("PK\x03\x04"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tmpDir, "link.apk")
	if err := os.Symlink(apk, link); err != nil {
		t.Fatal(err)
	}
	r := New(adb)

	// Valid absolute regular file installs via host-side `adb -s ... install -r <apk>`.
	res := Dispatch(context.Background(), r, adbwire.Call{
		Op:        "install",
		Serial:    "emulator-5554",
		Path:      apk,
		Reinstall: true,
	})
	ir, ok := res.(adbwire.Result)
	if !ok || !ir.OK {
		t.Fatalf("install failed: %+v", res)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	wantInstallArg := filepath.Clean(apk)
	if !strings.HasSuffix(wantInstallArg, ".apk") {
		t.Fatalf("expected .apk install path, got %q", wantInstallArg)
	}
	wantLine := "-s emulator-5554 install -r " + wantInstallArg
	if strings.TrimSpace(string(logged)) != wantLine {
		t.Fatalf("logged argv = %q, want %q", strings.TrimSpace(string(logged)), wantLine)
	}

	// Unsafe paths must fail closed before invoking adb.
	for _, tc := range []struct {
		name   string
		serial string
		path   string
	}{
		{"empty", "emulator-5554", ""},
		{"relative", "emulator-5554", "app.apk"},
		{"flag_like", "emulator-5554", "-g"},
		{"symlink", "emulator-5554", link},
		{"directory", "emulator-5554", tmpDir},
		{"control_char", "emulator-5554", apk + "\n--evil"},
		{"nul_byte", "emulator-5554", apk + "\x00"},
		{"bad_serial", "-H", apk},
	} {
		out := Dispatch(context.Background(), r, adbwire.Call{Op: "install", Serial: tc.serial, Path: tc.path})
		got, ok := out.(adbwire.Result)
		if !ok || got.OK || got.Error != "bad_args" {
			t.Errorf("install(%s) = %+v, want bad_args", tc.name, out)
		}
	}
}

func TestDisconnectUsesHostADBAndValidatesEndpoint(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "argv.log")
	adb := writeMockADB(t, `printf '%s\n' "$*" >> "`+logPath+`"
case "$1" in
  disconnect) echo "disconnected"; exit 0 ;;
  shell) echo "unexpected shell invocation: $*" >&2; exit 1 ;;
esac
exit 1
`)
	r := New(adb)

	// Global disconnect.
	if res := Dispatch(context.Background(), r, adbwire.Call{Op: "disconnect"}).(adbwire.Result); !res.OK {
		t.Fatalf("global disconnect failed: %+v", res)
	}
	// Endpoint-targeted disconnect via Address.
	if res := Dispatch(context.Background(), r, adbwire.Call{Op: "disconnect", Address: "192.0.2.5:37123"}).(adbwire.Result); !res.OK {
		t.Fatalf("targeted disconnect failed: %+v", res)
	}
	// Compatibility fallback via Serial when Address is empty.
	if res := Dispatch(context.Background(), r, adbwire.Call{Op: "disconnect", Serial: "[::1]:5555"}).(adbwire.Result); !res.OK {
		t.Fatalf("serial fallback disconnect failed: %+v", res)
	}
	// Injected / invalid endpoints must fail closed.
	for _, bad := range []string{"192.0.2.1:5555; rm -rf /", "-H:5555", "emulator-5554", "192.0.2.1:99999"} {
		res := Dispatch(context.Background(), r, adbwire.Call{Op: "disconnect", Address: bad}).(adbwire.Result)
		if res.OK || res.Error != "bad_args" {
			t.Errorf("disconnect(%q) = %+v, want bad_args", bad, res)
		}
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if len(lines) != 3 || lines[0] != "disconnect" || lines[1] != "disconnect 192.0.2.5:37123" || lines[2] != "disconnect [::1]:5555" {
		t.Fatalf("unexpected disconnect argv log: %q", lines)
	}
}

func TestScreenshotBoundedStreamStopsEarly(t *testing.T) {
	// Stream > MaxScreenshotBytes then wait so an unbounded buffer hangs or times out
	// instead of immediately rejecting with too_large.
	adb := writeMockADB(t, `dd if=/dev/zero bs=65536 count=160 2>/dev/null
sleep 10
`)
	r := New(adb)
	r.WaitDelay = 80 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res := r.Screenshot(ctx, "emulator-5554")
	if res.OK || res.Error != "too_large" {
		t.Fatalf("expected early too_large rejection, got %+v", res)
	}
}

func TestEndpointSerialShellSwipeAndBoundsValidation(t *testing.T) {
	adb := writeMockADB(t, `echo "executed: $*"; exit 0`)
	r := New(adb)

	for _, bad := range []string{"-H:5555", "192.0.2.1\n--evil:5555", "192.0.2.1:0", "192.0.2.1:99999"} {
		if res := r.Connect(context.Background(), bad); res.OK || res.Error != "bad_args" {
			t.Errorf("Connect(%q) = %+v, want bad_args", bad, res)
		}
	}
	if res := r.Connect(context.Background(), "[::1]:5555"); !res.OK {
		t.Errorf("Connect IPv6 endpoint failed: %+v", res)
	}
	if res := r.Shell(context.Background(), "-H", []string{"id"}, 5, 1024); res.OK || res.Error != "bad_args" {
		t.Errorf("Shell with flag-like serial -H = %+v, want bad_args", res)
	}
	if res := r.Shell(context.Background(), "s1", []string{"-n", "id"}, 5, 1024); res.OK || res.Error != "bad_args" {
		t.Errorf("Shell with flag-like cmd -n = %+v, want bad_args", res)
	}
	if res := r.Shell(context.Background(), "s1", []string{"echo\x00hi"}, 5, 1024); res.OK || res.Error != "bad_args" {
		t.Errorf("Shell with NUL byte = %+v, want bad_args", res)
	}
	tooMany := make([]string, MaxShellArgs+1)
	for i := range tooMany {
		tooMany[i] = "a"
	}
	if res := r.Shell(context.Background(), "s1", tooMany, 5, 1024); res.OK || res.Error != "bad_args" {
		t.Errorf("Shell with >MaxShellArgs = %+v, want bad_args", res)
	}
	if res := r.Swipe(context.Background(), "s1", -10, 0, 100, 100, 300); res.OK || res.Error != "bad_args" {
		t.Errorf("Swipe with negative x1 = %+v, want bad_args", res)
	}
	if res := r.LongPress(context.Background(), "s1", 10, -1, 800); res.OK || res.Error != "bad_args" {
		t.Errorf("LongPress with negative y = %+v, want bad_args", res)
	}
	if _, _, ok := boundsCenter("[10,20][30,40"); ok {
		t.Errorf("boundsCenter accepted missing closing bracket")
	}
	if _, _, ok := boundsCenter("[-50,-50][-10,-10]"); ok {
		t.Errorf("boundsCenter accepted negative off-screen bounds")
	}
	if !utf8.ValidString(clip("你好世界测试", 4)) {
		t.Errorf("clip split multi-byte UTF-8 rune")
	}
	// ADBPath with control character must fail cleanly.
	rBad := New("/usr/bin/adb\n--evil")
	if res := rBad.Devices(context.Background()); res.OK || res.Error != "bad_args" {
		t.Errorf("Devices with control char ADBPath = %+v, want bad_args", res)
	}
}

func TestCancellationPropagationAndNilSleepSafety(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "calls.log")
	adb := writeMockADB(t, `printf '%s\n' "$*" >> "`+calls+`"
echo "ok"
exit 0
`)
	r := New(adb)

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res := r.Shell(cctx, "s1", []string{"id"}, 5, 1024); res.Error != "canceled" {
		t.Errorf("canceled Shell got error=%q want canceled", res.Error)
	}
	if res := r.Screenshot(cctx, "s1"); res.Error != "canceled" {
		t.Errorf("canceled Screenshot got error=%q want canceled", res.Error)
	}
	if res := r.SetClipboard(cctx, "s1", "hello"); res.Error != "canceled" {
		t.Errorf("canceled SetClipboard got error=%q want canceled", res.Error)
	}
	if _, err := os.Stat(calls); err == nil {
		t.Errorf("pre-canceled calls must not spawn adb")
	}

	// MDNServices canceled during retry sleep must report canceled, not OK=true.
	r2 := New(writeMockADB(t, `exit 0`))
	cctx2, cancel2 := context.WithCancel(context.Background())
	r2.Sleep = func(ctx context.Context, d time.Duration) error {
		cancel2()
		return ctx.Err()
	}
	mres := r2.MDNServices(cctx2)
	if mres.OK || mres.Error != "canceled" {
		t.Errorf("canceled MDNServices got %+v, want OK=false error=canceled", mres)
	}

	// Zero-value Sleep and Now must not panic.
	r3 := &Runner{ADBPath: fakeADBPath(t)}
	cctx3, cancel3 := context.WithCancel(context.Background())
	cancel3()
	rep := r3.InputText(cctx3, TextOptions{Serial: "s1", Text: "hi", X: 10, Y: 20, ClipboardExternal: true})
	if rep.OK || rep.Error != "canceled" {
		t.Errorf("canceled InputText got %+v, want canceled", rep)
	}
}

func TestOrphanedGrandchildFDWaitDelay(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	adb := writeMockADB(t, `(sleep 30) &
echo "ready" > "`+ready+`"
exec sleep 30
`)
	r := New(adb)
	r.WaitDelay = 80 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan adbwire.Result, 1)
	go func() {
		done <- r.Shell(ctx, "s1", []string{"echo", "hi"}, 10, 1024)
	}()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case <-deadline.C:
			cancel()
			t.Fatal("mock adb never became ready")
		default:
			runtime.Gosched()
		}
	}
	cancel()
	watch := time.NewTimer(2 * time.Second)
	defer watch.Stop()
	select {
	case res := <-done:
		if res.Error != "canceled" {
			t.Fatalf("expected canceled, got %+v", res)
		}
	case <-watch.C:
		t.Fatalf("Runner.Shell hung on orphaned grandchild stdout/stderr FDs after cancel")
	}
}

func TestServeStrictObjectDecodeAndAdditiveFields(t *testing.T) {
	r := New(fakeADBPath(t))
	for _, bad := range []string{"null", "[]", "123", `{"op":"ping"} {"extra":1}`} {
		if _, err := Serve(context.Background(), r, "call", json.RawMessage(bad)); err == nil {
			t.Errorf("Serve(call, %s) succeeded, want error", bad)
		}
	}
	// Additive unknown wire field from a newer hub must still decode (A6).
	res, err := Serve(context.Background(), r, "call", json.RawMessage(`{"op":"ping","future_field":true}`))
	if err != nil {
		t.Fatalf("Serve additive field failed: %v", err)
	}
	if out, ok := res.(adbwire.Result); !ok || !out.OK || out.Stdout != "pong" {
		t.Fatalf("unexpected ping call result: %+v", res)
	}
	pong, err := Serve(context.Background(), nil, "ping", nil)
	if err != nil {
		t.Fatalf("Serve ping failed: %v", err)
	}
	raw, err := json.Marshal(pong)
	if err != nil || string(raw) != `{"ok":true,"pong":true}` {
		t.Fatalf("unexpected ping JSON: %s %v", string(raw), err)
	}
}

func TestBoundedBufferOnTruncCalledOnce(t *testing.T) {
	calls := 0
	b := boundedBuffer{Limit: 4, onTrunc: func() { calls++ }}
	_, _ = b.Write([]byte("ab"))
	_, _ = b.Write([]byte("cdef"))
	_, _ = b.Write([]byte("ghij"))
	if !b.Truncated || b.String() != "abcd" || calls != 1 {
		t.Fatalf("got truncated=%v str=%q calls=%d", b.Truncated, b.String(), calls)
	}
}
