package orca

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Images for Orca go to the user's cache, not the shared temp folder, and the ones Orca has long read are removed.
func TestOrcaImagesInTheUserCache(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the user cache folder is LocalAppData on Windows")
	}
	home, tmp := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cache, "persona", "orca-images")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old, fresh := filepath.Join(dir, "old.png"), filepath.Join(dir, "fresh.png")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-imageKeep - time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	paths, err := Images([]proto.Image{{Mime: "image/png", Data: "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("png bytes"))}})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || filepath.Dir(paths[0]) != dir || strings.HasPrefix(paths[0], tmp) {
		t.Fatalf("paths %v, want in %s", paths, dir)
	}
	if b, err := os.ReadFile(paths[0]); err != nil || string(b) != "png bytes" {
		t.Fatalf("read %q (%v)", b, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("an image older than a day is still there (%v)", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("a recent image was removed: %v", err)
	}
}

// A waiting message's pictures come back from their files as they are; what is gone, no picture, no file or too large is
// left out.
func TestPicturesReadsBackWhatIsThere(t *testing.T) {
	const png, heic = "\x89PNG\r\n\x1a\n.....", "ftypheic"
	dir := t.TempDir()
	for name, content := range map[string]string{"shot.png": png, "no-ending": png, "photo.HEIC": heic, "notes.png": "words", "large.png": png} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(filepath.Join(dir, "large.png"), pictureMax+1); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, name := range []string{"shot.png", "gone.png", "notes.png", ".", "large.png", "no-ending", "photo.HEIC"} {
		paths = append(paths, filepath.Join(dir, name))
	}
	got := Pictures(paths)
	want := []proto.Image{{Mime: "image/png", Data: png}, {Mime: "image/png", Data: png}, {Mime: "image/heic", Data: heic}}
	if len(got) != len(want) {
		t.Fatalf("read back %d pictures, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Mime != w.Mime || got[i].Data != base64.StdEncoding.EncodeToString([]byte(w.Data)) {
			t.Errorf("picture %d is %s, %d characters", i, got[i].Mime, len(got[i].Data))
		}
	}
}

func TestOrcaImagesHEICAndNormalizedMIMERoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("LocalAppData", filepath.Join(home, "AppData", "Local"))

	const (
		heicRaw = "\x00\x00\x00\x18ftypheic\x00\x00\x00\x00heic"
		heifRaw = "\x00\x00\x00\x18ftypmif1\x00\x00\x00\x00mif1"
		jpgRaw  = "\xff\xd8\xff\xe0\x00\x10JFIF"
	)
	paths, err := Images([]proto.Image{
		{Mime: "IMAGE/HEIC; charset=binary", Data: "data:image/heic;BASE64," + base64.StdEncoding.EncodeToString([]byte(heicRaw))},
		{Mime: "image/heif", Data: base64.StdEncoding.EncodeToString([]byte(heifRaw))},
		{Mime: "IMAGE/JPEG; quality=90", Data: base64.StdEncoding.EncodeToString([]byte(jpgRaw))},
	})
	if err != nil {
		t.Fatalf("Images: %v", err)
	}
	if len(paths) != 3 {
		t.Fatalf("got %d paths, want 3", len(paths))
	}
	wantExts := []string{".heic", ".heif", ".jpg"}
	for i, wantExt := range wantExts {
		if gotExt := filepath.Ext(paths[i]); gotExt != wantExt {
			t.Errorf("paths[%d] = %q, ext = %q, want %q", i, paths[i], gotExt, wantExt)
		}
	}
	pics := Pictures(paths)
	if len(pics) != 3 {
		t.Fatalf("Pictures round-trip returned %d images, want 3: %+v", len(pics), pics)
	}
	wantMimes := []string{"image/heic", "image/heif", "image/jpeg"}
	for i, wantMime := range wantMimes {
		if pics[i].Mime != wantMime {
			t.Errorf("pics[%d].Mime = %q, want %q", i, pics[i].Mime, wantMime)
		}
	}
}

func TestRapidOrcaImagesRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("LocalAppData", filepath.Join(home, "AppData", "Local"))

	type sample struct {
		mimeVariants []string
		wantExt      string
		wantMime     string
		raw          []byte
	}
	samples := []sample{
		{[]string{"image/png", "IMAGE/PNG", "image/png; charset=binary"}, ".png", "image/png", []byte("\x89PNG\r\n\x1a\n12345")},
		{[]string{"image/jpeg", "IMAGE/JPEG", "image/jpeg; q=90"}, ".jpg", "image/jpeg", []byte("\xff\xd8\xff\xe0\x00\x10JFIF")},
		{[]string{"image/gif", "IMAGE/GIF"}, ".gif", "image/gif", []byte("GIF89a\x01\x00\x01\x00")},
		{[]string{"image/webp", "IMAGE/WEBP; foo=bar"}, ".webp", "image/webp", []byte("RIFF\x10\x00\x00\x00WEBPVP8 ")},
		{[]string{"image/heic", "IMAGE/HEIC", "image/heic; charset=binary"}, ".heic", "image/heic", []byte("\x00\x00\x00\x18ftypheic")},
		{[]string{"image/heif", "IMAGE/HEIF"}, ".heif", "image/heif", []byte("\x00\x00\x00\x18ftypmif1")},
	}
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.SampledFrom(samples).Draw(rt, "sample")
		mimeStr := rapid.SampledFrom(s.mimeVariants).Draw(rt, "mime")
		data := base64.StdEncoding.EncodeToString(s.raw)
		if rapid.Bool().Draw(rt, "dataURL") {
			sep := rapid.SampledFrom([]string{";base64,", ";BASE64,"}).Draw(rt, "sep")
			data = "data:" + mimeStr + sep + data
		}
		paths, err := Images([]proto.Image{{Mime: mimeStr, Data: data}})
		if err != nil {
			rt.Fatalf("Images(%q): %v", mimeStr, err)
		}
		if len(paths) != 1 || filepath.Ext(paths[0]) != s.wantExt {
			rt.Fatalf("Images(%q) paths=%v, want ext %q", mimeStr, paths, s.wantExt)
		}
		pics := Pictures(paths)
		if len(pics) != 1 || pics[0].Mime != s.wantMime {
			rt.Fatalf("Pictures(%v) = %+v, want mime %q", paths, pics, s.wantMime)
		}
	})
}

func TestStripDataURLBase64ZeroAllocAndCases(t *testing.T) {
	largeB64 := strings.Repeat("ABCD", 256*1024) // 1 MiB uppercase base64
	if got := stripDataURLBase64(largeB64); got != largeB64 {
		t.Fatal("plain base64 payload modified")
	}
	if allocs := testing.AllocsPerRun(50, func() {
		if stripDataURLBase64(largeB64) == "" {
			t.Fatal("empty result")
		}
	}); allocs != 0 {
		t.Fatalf("stripDataURLBase64(plain 1MiB base64) allocs = %v, want 0", allocs)
	}

	withHeader := "DATA:IMAGE/HEIC; charset=binary;BASE64," + largeB64
	if got := stripDataURLBase64(withHeader); got != largeB64 {
		t.Fatal("data URL header not stripped")
	}
	if allocs := testing.AllocsPerRun(50, func() {
		if stripDataURLBase64(withHeader) == "" {
			t.Fatal("empty result")
		}
	}); allocs != 0 {
		t.Fatalf("stripDataURLBase64(data URL 1MiB) allocs = %v, want 0", allocs)
	}

	for _, tc := range []struct {
		in, want string
	}{
		{"", ""},
		{"AAAA", "AAAA"},
		{"data:;base64,AAAA", "AAAA"},
		{"data:image/png;base64,AAAA", "AAAA"},
		{"DATA:IMAGE/PNG;BASE64,AAAA", "AAAA"},
		{"data:text/plain,hello", "data:text/plain,hello"},
		{"not-a-header,AAAA", "not-a-header,AAAA"},
	} {
		if got := stripDataURLBase64(tc.in); got != tc.want {
			t.Errorf("stripDataURLBase64(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRapidStripDataURLBase64(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		payload := rapid.StringMatching(`[A-Za-z0-9+/=]{0,64}`).Draw(rt, "payload")
		if rapid.Bool().Draw(rt, "plain") {
			if got := stripDataURLBase64(payload); got != payload {
				rt.Fatalf("plain payload altered: %q -> %q", payload, got)
			}
			return
		}
		header := rapid.SampledFrom([]string{
			"data:image/png",
			"DATA:IMAGE/JPEG; charset=binary",
			"data:image/heic",
			"data:",
		}).Draw(rt, "header")
		marker := rapid.SampledFrom([]string{";base64,", ";BASE64,", ";Base64,"}).Draw(rt, "marker")
		if got := stripDataURLBase64(header + marker + payload); got != payload {
			rt.Fatalf("stripDataURLBase64(%q) = %q, want %q", header+marker+payload, got, payload)
		}
	})
}
