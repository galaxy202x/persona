package clipshare

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// fakeLinuxTools puts fake wl-paste / wl-copy / xclip in a directory: types and content are files (the clipboard),
// and env is the session's environment.
func fakeLinuxTools(t *testing.T, env map[string]string, tools ...string) (dir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	dir = t.TempDir()
	types, content := filepath.Join(dir, "types"), filepath.Join(dir, "content")
	scripts := map[string]string{
		"wl-paste": "case \"$1\" in\n  --list-types) [ -f '" + types + "' ] && cat '" + types + "' || { echo 'No selection' >&2; exit 1; } ;;\n" +
			"  *) cat '" + content + "' ;;\nesac\n",
		"wl-copy": "echo \"$2\" > '" + types + "'; cat > '" + content + "'\n",
		"xclip": "case \"$3\" in\n  -o) if [ \"$5\" = TARGETS ]; then [ -f '" + types + "' ] && cat '" + types + "' || exit 1; else cat '" + content + "'; fi ;;\n" +
			"  -i) echo \"$5\" > '" + types + "'; cat > '" + content + "' ;;\nesac\n",
	}
	for _, name := range tools {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+scripts[name]), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	oldEnv, oldLook, oldOS := clipGetenv, clipLookPath, installOS
	clipGetenv = func(k string) string { return env[k] }
	clipLookPath = func(name string) (string, error) {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err != nil {
			return "", exec.ErrNotFound
		}
		return p, nil
	}
	installOS = "linux"
	t.Cleanup(func() { clipGetenv, clipLookPath, installOS = oldEnv, oldLook, oldOS })
	return dir
}

// No graphical session, or no tool for it: unsupported, with a reason the app can show.
func TestLinuxClipSupport(t *testing.T) {
	fakeLinuxTools(t, nil, "xclip")
	if s := Support(); s.Supported || s.Reason != proto.ClipboardReasonNoDisplay {
		t.Fatalf("headless: %+v", s)
	}
	_, err := Set(context.Background(), json.RawMessage(`{"text":"x"}`))
	if rpcCode(err) != proto.CodeClipboardUnsupported || err.Error() == "" {
		t.Fatalf("set headless: %v", err)
	}
	fakeLinuxTools(t, map[string]string{"WAYLAND_DISPLAY": "wayland-0"})
	if s := Support(); s.Supported || s.Reason != proto.ClipboardReasonNoTool {
		t.Fatalf("no tool: %+v", s)
	}
	// Wayland without wl-clipboard but with XWayland's DISPLAY and xclip: xclip.
	fakeLinuxTools(t, map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"}, "xclip")
	if b, ok := clipboardBackend().(linuxClip); !ok || b.wayland {
		t.Fatalf("xwayland: %#v", clipboardBackend())
	}
}

func TestLinuxClipRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name  string
		env   map[string]string
		tools []string
	}{
		{"wayland", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, []string{"wl-paste", "wl-copy"}},
		{"x11", map[string]string{"DISPLAY": ":0"}, []string{"xclip"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fakeLinuxTools(t, tc.env, tc.tools...)
			if c := getClip(t); c.Kind != proto.ClipboardKindEmpty {
				t.Fatalf("empty: %+v", c)
			}
			if _, err := Set(context.Background(), json.RawMessage(`{"text":"从手机来的 · ok"}`)); err != nil {
				t.Fatal(err)
			}
			if c := getClip(t); c.Kind != proto.ClipboardKindText || *c.Text != "从手机来的 · ok" {
				t.Fatalf("text: %+v", c)
			}
			if _, err := Set(context.Background(), mustJSON(proto.ClipboardContent{Image: &proto.ClipboardImage{Mime: "image/png", Data: tinyPNG}})); err != nil {
				t.Fatal(err)
			}
			if c := getClip(t); c.Kind != proto.ClipboardKindImage || string(c.Image.Data) != string(tinyPNG) {
				t.Fatalf("image: %+v", c)
			}
			_ = os.WriteFile(filepath.Join(dir, "types"), []byte("text/plain\nx-kde-passwordManagerHint\n"), 0o600)
			if c := getClip(t); c.Kind != proto.ClipboardKindConcealed || c.Text != nil {
				t.Fatalf("concealed: %+v", c)
			}
		})
	}
}

func TestLinuxClipSpacedTextMIMEAndJPEG(t *testing.T) {
	tinyJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xFF, 0xD9}

	for _, tc := range []struct {
		name  string
		env   map[string]string
		tools []string
	}{
		{"wayland", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, []string{"wl-paste", "wl-copy"}},
		{"x11", map[string]string{"DISPLAY": ":0"}, []string{"xclip"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fakeLinuxTools(t, tc.env, tc.tools...)

			// Spaced MIME parameter such as Chromium/GTK's "text/plain; charset=utf-8" must not be split on spaces.
			_ = os.WriteFile(filepath.Join(dir, "types"), []byte("text/plain; charset=utf-8\r\n"), 0o600)
			_ = os.WriteFile(filepath.Join(dir, "content"), []byte("hello linux"), 0o600)
			if c := getClip(t); c.Kind != proto.ClipboardKindText || c.Text == nil || *c.Text != "hello linux" {
				t.Fatalf("spaced text MIME: %+v", c)
			}

			// JPEG set->get round trip must return the JPEG image instead of empty.
			if _, err := Set(context.Background(), mustJSON(proto.ClipboardContent{
				Image: &proto.ClipboardImage{Mime: "image/jpeg", Data: tinyJPEG},
			})); err != nil {
				t.Fatalf("set jpeg: %v", err)
			}
			c := getClip(t)
			if c.Kind != proto.ClipboardKindImage || c.Image == nil || c.Image.Mime != "image/jpeg" || string(c.Image.Data) != string(tinyJPEG) {
				t.Fatalf("get jpeg: %+v", c)
			}

			// When both PNG and JPEG are offered, PNG remains preferred.
			_ = os.WriteFile(filepath.Join(dir, "types"), []byte("image/jpeg\nimage/png\n"), 0o600)
			_ = os.WriteFile(filepath.Join(dir, "content"), tinyPNG, 0o600)
			c = getClip(t)
			if c.Kind != proto.ClipboardKindImage || c.Image == nil || c.Image.Mime != "image/png" {
				t.Fatalf("prefer png over jpeg: %+v", c)
			}
		})
	}
}

func TestRapidLinuxClipTypeParsingAndMatching(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		spaces := strings.Repeat(" ", rapid.IntRange(0, 3).Draw(rt, "spaces"))
		charset := rapid.SampledFrom([]string{"utf-8", "UTF-8", "Utf-8"}).Draw(rt, "charset")
		advertised := "text/plain" + spaces + ";" + spaces + "charset=" + charset
		eol := rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(rt, "eol")
		raw := []byte("application/octet-stream" + eol + advertised + eol)
		parsed := parseLinuxTypes(raw)
		got, ok := findLinuxType(parsed, "text/plain;charset=utf-8")
		if !ok || got != advertised {
			rt.Fatalf("findLinuxType(%q) = (%q, %v), want (%q, true)", parsed, got, ok, advertised)
		}
	})
}
