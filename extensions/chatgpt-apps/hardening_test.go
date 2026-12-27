package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHardeningReInitDoesNotPanic(t *testing.T) {
	f := newFakeChatGPT(t)
	h := start(t, f, "zh-Hans")
	in := &ext.Init{}
	in.InitializeParams.Extension = &wire.ExtensionInfo{ID: "chatgpt-apps", Version: manifestVersion(), DataDir: h.data}
	in.InitializeParams.Hub.Locale = "en"
	if _, err := h.app.init(context.Background(), in, h.app.hub); err != nil {
		t.Fatalf("second init failed: %v", err)
	}
}

func TestHardeningEmptyMarketLongSearchLongKeysAndPluginBounds(t *testing.T) {
	f := newFakeChatGPT(t)
	h := start(t, f, "zh-Hans")
	h.signIn()

	// 1. Empty marketplace (no plugins at all) must still produce a CheckView-valid view (no empty section).
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/backend-api/ps/plugins/installed":
			writeJSON(w, 200, map[string]any{"plugins": []any{}, "pagination": map[string]any{}})
		case r.URL.Path == "/backend-api/ps/plugins/list":
			writeJSON(w, 200, map[string]any{"plugins": []any{}, "pagination": map[string]any{}})
		case r.URL.Path == "/backend-api/ps/mcp":
			writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"tools": []any{}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(emptySrv.Close)
	h.app.ep.API = emptySrv.URL + "/backend-api"
	h.app.clearCaches()
	v := h.page(uiState{}, 3, "")
	if len(v.Sections) == 0 || len(v.Sections[0].Items) == 0 {
		t.Fatalf("empty market produced empty view: %s", dump(v))
	}

	// 2. Huge search query (>4096 chars) must be clipped so Search.Value and State pass CheckView.
	longQ := strings.Repeat("q", 5000)
	res := h.tap(uiState{}, "search", map[string]string{"q": longQ})
	if res.View == nil {
		t.Fatal("nil view for long search")
	}
	if len(res.View.State) > wire.StateMost {
		t.Fatalf("state length %d > %d", len(res.View.State), wire.StateMost)
	}

	// 3. Long/duplicate plugin IDs, blank titles, invalid ShareURL, and >300 skills+apps must pass CheckView.
	longID := "plugin_" + strings.Repeat("x", 200)
	skills := make([]any, 0, 220)
	for i := range 220 {
		name := fmt.Sprintf("skill-%d", i)
		if i == 0 {
			name = "   "
		}
		skills = append(skills, map[string]any{"name": name, "description": "desc"})
	}
	appIDs := make([]string, 0, 150)
	batchApps := make([]any, 0, 150)
	for i := range 150 {
		id := fmt.Sprintf("connector_%s_%03d", strings.Repeat("a", 130), i)
		appIDs = append(appIDs, id)
		batchApps = append(batchApps, map[string]any{"id": id, "name": "", "supported_auth_types": []string{"OAUTH"}})
	}
	bigPlugin := map[string]any{
		"id": longID, "name": "", "share_url": "javascript:alert(1)",
		"release": map[string]any{
			"display_name": "", "description": "desc", "version": "1.0.0",
			"app_ids": appIDs, "skills": skills,
			"interface": map[string]any{"developer_name": "Dev"},
		},
	}
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/backend-api/ps/plugins/installed":
			writeJSON(w, 200, map[string]any{"plugins": []any{bigPlugin, bigPlugin}, "pagination": map[string]any{}})
		case r.URL.Path == "/backend-api/ps/plugins/list":
			writeJSON(w, 200, map[string]any{"plugins": []any{bigPlugin, bigPlugin}, "pagination": map[string]any{}})
		case strings.HasPrefix(r.URL.Path, "/backend-api/ps/plugins/"):
			writeJSON(w, 200, bigPlugin)
		case r.URL.Path == "/backend-api/ps/apps/batch":
			writeJSON(w, 200, map[string]any{"apps": batchApps})
		case r.URL.Path == "/backend-api/ps/mcp":
			writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"tools": []any{}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(bigSrv.Close)
	h.app.ep.API = bigSrv.URL + "/backend-api"
	h.app.clearCaches()

	// Marketplace with duplicate & >128-byte IDs and blank titles.
	_ = h.page(uiState{}, 3, "")
	// Plugin detail page with >300 apps+skills, >128-byte app IDs, blank skill name, and javascript: ShareURL.
	pv := h.page(uiState{Page: pagePlugin, ID: longID}, 3, "")
	for _, it := range items(pv) {
		if it.Type == wire.ComponentLink && !strings.HasPrefix(it.URL, "https://") {
			t.Fatalf("non-https connect URL leaked: %q", it.URL)
		}
	}
}

func TestHardeningPaginationCyclesStopAndDedup(t *testing.T) {
	f := newFakeChatGPT(t)
	h := start(t, f, "en")
	h.signIn()

	listCalls := 0
	mcpCalls := 0
	cycleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/backend-api/ps/plugins/installed":
			listCalls++
			tok := r.URL.Query().Get("pageToken")
			next := "tok-a"
			if tok == "tok-a" {
				next = "tok-b"
			} else if tok == "tok-b" {
				next = "tok-a"
			}
			writeJSON(w, 200, map[string]any{
				"plugins":    []any{map[string]any{"id": "plugin_1", "name": "p1"}},
				"pagination": map[string]any{"next_page_token": next},
			})
		case r.URL.Path == "/backend-api/ps/mcp":
			mcpCalls++
			var req struct {
				ID     any            `json:"id"`
				Params map[string]any `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			cur, _ := req.Params["cursor"].(string)
			next := "c1"
			if cur == "c1" {
				next = "c2"
			} else if cur == "c2" {
				next = "c1"
			}
			writeJSON(w, 200, map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"tools":      []any{map[string]any{"name": "app.read_it"}},
					"nextCursor": next,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(cycleSrv.Close)
	h.app.ep.API = cycleSrv.URL + "/backend-api"
	h.app.clearCaches()

	ps, err := h.app.installed(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if listCalls > 3 || len(ps) != 1 {
		t.Fatalf("installed cycle did not stop/dedup: calls=%d len=%d", listCalls, len(ps))
	}

	tools, err := h.app.listTools(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if mcpCalls > 3 || len(tools) != 1 {
		t.Fatalf("listTools cycle did not stop/dedup: calls=%d len=%d", mcpCalls, len(tools))
	}
}

func TestHardeningShortExactRuneBoundAndPartialDirIgnored(t *testing.T) {
	if got := short("一二三四五", 3); utf8.RuneCountInString(got) > 3 {
		t.Fatalf("short(5 runes, 3) = %q (%d runes > 3)", got, utf8.RuneCountInString(got))
	}
	if got := short("hello", 0); got != "" {
		t.Fatalf("short(hello, 0) = %q", got)
	}
	if got := short("hello", -2); got != "" {
		t.Fatalf("short(hello, -2) = %q", got)
	}

	// pluginSkill must ignore stray .partial directories when picking the latest installed version.
	f := newFakeChatGPT(t)
	h := start(t, f, "en")
	h.signIn()
	goodDir := filepath.Join(h.data, "plugins", "example-notes", "1.2.0", "skills", "notes")
	if err := os.MkdirAll(goodDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goodDir, "SKILL.md"), []byte("good skill"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Lexicographically greater than "1.2.0"!
	partialDir := filepath.Join(h.data, "plugins", "example-notes", "9.9.9.partial")
	if err := os.MkdirAll(partialDir, 0o755); err != nil {
		t.Fatal(err)
	}
	text, err := h.tool("chatgpt_plugin_skill", map[string]any{"plugin": "example-notes", "skill": "notes"})
	if err != nil || !strings.Contains(text, "good skill") {
		t.Fatalf("pluginSkill picked .partial dir: %q %v", text, err)
	}

	// extract must reject tar entry named "." with TypeReg.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: ".", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	_ = gz.Close()
	if err := extract(bytes.NewReader(buf.Bytes()), filepath.Join(t.TempDir(), "out")); err == nil {
		t.Fatal("extract accepted regular file named '.'")
	}
}

func TestPluginSkillSelectsHighestSemverRelease(t *testing.T) {
	f := newFakeChatGPT(t)
	h := start(t, f, "en")
	h.signIn()

	writeSkill := func(plugin, ver, skill, body string) {
		t.Helper()
		dir := filepath.Join(h.data, "plugins", plugin, ver, "skills", skill)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeSkill("example-notes", "0.9.0", "notes", "skill from 0.9.0")
	writeSkill("example-notes", "0.10.0-rc.2", "notes", "skill from 0.10.0-rc.2")
	writeSkill("example-notes", "0.10.0-rc.10", "notes", "skill from 0.10.0-rc.10")
	writeSkill("example-notes", "0.10.0", "notes", "skill from 0.10.0")
	writeSkill("example-notes", "0.10.0", "summary", "new skill in 0.10.0")

	listOut, err := h.tool("chatgpt_plugin_skill", map[string]any{"plugin": "example-notes"})
	if err != nil {
		t.Fatalf("chatgpt_plugin_skill list: %v", err)
	}
	if !strings.Contains(listOut, `"version": "0.10.0"`) || !strings.Contains(listOut, `"summary"`) {
		t.Fatalf("expected 0.10.0 skill list, got: %s", listOut)
	}

	readOut, err := h.tool("chatgpt_plugin_skill", map[string]any{"plugin": "example-notes", "skill": "notes"})
	if err != nil || !strings.Contains(readOut, "skill from 0.10.0") {
		t.Fatalf("expected skill body from 0.10.0, got: %s (err=%v)", readOut, err)
	}

	// Pre-release numeric ordering when no stable release of that core exists yet (rc.10 > rc.2 > 1.2.0).
	writeSkill("example-mail", "1.2.0", "mail", "skill from 1.2.0")
	writeSkill("example-mail", "1.10.0-rc.2", "mail", "skill from 1.10.0-rc.2")
	writeSkill("example-mail", "1.10.0-rc.10", "mail", "skill from 1.10.0-rc.10")

	mailOut, err := h.tool("chatgpt_plugin_skill", map[string]any{"plugin": "example-mail", "skill": "mail"})
	if err != nil || !strings.Contains(mailOut, "skill from 1.10.0-rc.10") {
		t.Fatalf("expected skill body from 1.10.0-rc.10, got: %s (err=%v)", mailOut, err)
	}
}

// rawTarEntry is a tar header plus its on-disk payload, used to build archives
// with type flags or declared sizes that archive/tar's writer normalizes.
type rawTarEntry struct {
	name     string
	typeflag byte
	size     int64
	payload  []byte
}

// writeRawTarHeader writes one USTAR header block with a valid checksum.
func writeRawTarHeader(buf *bytes.Buffer, e rawTarEntry) {
	var hdr [512]byte
	copy(hdr[0:100], e.name)
	copy(hdr[100:108], "0000644\x00")
	copy(hdr[108:116], "0000000\x00")
	copy(hdr[116:124], "0000000\x00")
	copy(hdr[124:136], fmt.Sprintf("%011o\x00", e.size))
	copy(hdr[136:148], "00000000000\x00")
	copy(hdr[148:156], "        ")
	hdr[156] = e.typeflag
	copy(hdr[257:263], "ustar\x00")
	copy(hdr[263:265], "00")
	copy(hdr[265:297], "root")
	copy(hdr[297:329], "root")
	checksum := 0
	for _, b := range hdr {
		checksum += int(b)
	}
	copy(hdr[148:156], fmt.Sprintf("%06o\x00 ", checksum))
	buf.Write(hdr[:])
}

// buildRawTarGz assembles a gzip-compressed tar from raw entries and pads each
// payload to a 512-byte block.
func buildRawTarGz(t *testing.T, entries []rawTarEntry) []byte {
	t.Helper()
	var raw bytes.Buffer
	for _, e := range entries {
		writeRawTarHeader(&raw, e)
		if len(e.payload) > 0 {
			raw.Write(e.payload)
			pad := (512 - len(e.payload)%512) % 512
			raw.Write(make([]byte, pad))
		}
	}
	raw.Write(make([]byte, 1024))
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	if _, err := gz.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}

// paxRecord builds one length-delimited PAX record, including a value that may
// contain bytes (such as NUL) the fixed header name field cannot carry.
func paxRecord(key, value string) []byte {
	body := key + "=" + value + "\n"
	length := len(body) + 2
	for {
		record := fmt.Sprintf("%d %s", length, body)
		if len(record) == length {
			return []byte(record)
		}
		length = len(record)
	}
}

// withSmallDecompressedBudget shrinks the total decompressed budget so bomb tests
// run quickly and allocate almost no memory.
func withSmallDecompressedBudget(t *testing.T, limit int64) {
	t.Helper()
	previous := decompressedLimit
	decompressedLimit = limit
	t.Cleanup(func() { decompressedLimit = previous })
}

func TestValidateTarNameRejectsControlBytesAndBackslash(t *testing.T) {
	invalid := []string{
		"a\x00b",
		"notes\x01secret.md",
		"notes\tdir.md",
		"del\x7fchar",
		`notes\dir\file.md`,
	}
	for _, name := range invalid {
		if err := validateTarName(name); err == nil {
			t.Errorf("validateTarName accepted %q", name)
		}
	}
	valid := []string{"skills/notes/SKILL.md", "skills/notes/reference/fields.md", "a b/c-d_e.f"}
	for _, name := range valid {
		if err := validateTarName(name); err != nil {
			t.Errorf("validateTarName rejected %q: %v", name, err)
		}
	}
}

func TestExtractRejectsNamesWithNULControlAndBackslash(t *testing.T) {
	cases := []struct {
		name     string
		entry    rawTarEntry
		wantText string // empty: any error is acceptable (the stdlib may reject NUL first)
	}{
		{
			name:     "backslash",
			entry:    rawTarEntry{name: `skills\evil.md`, typeflag: tar.TypeReg, size: 1, payload: []byte("x")},
			wantText: "invalid path",
		},
		{
			name:     "backslash traversal",
			entry:    rawTarEntry{name: `sub\..\file`, typeflag: tar.TypeReg, size: 1, payload: []byte("x")},
			wantText: "invalid path",
		},
		{
			name:     "backslash nested",
			entry:    rawTarEntry{name: `a\b`, typeflag: tar.TypeReg, size: 1, payload: []byte("x")},
			wantText: "invalid path",
		},
		{
			name:     "control byte",
			entry:    rawTarEntry{name: "skills\x01evil.md", typeflag: tar.TypeReg, size: 1, payload: []byte("x")},
			wantText: "invalid path",
		},
		{
			name: "NUL via PAX path record",
			entry: func() rawTarEntry {
				pax := paxRecord("path", "skills\x00evil.md")
				return rawTarEntry{name: "PaxHeaders.evil/0", typeflag: tar.TypeXHeader, size: int64(len(pax)), payload: pax}
			}(),
			wantText: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries := []rawTarEntry{tc.entry}
			if tc.entry.typeflag == tar.TypeXHeader {
				// The PAX meta header applies to the following regular entry.
				entries = append(entries, rawTarEntry{name: "ignored.md", typeflag: tar.TypeReg, size: 1, payload: []byte("x")})
			}
			archive := buildRawTarGz(t, entries)
			err := extract(bytes.NewReader(archive), t.TempDir())
			if err == nil {
				t.Fatal("extract accepted an unsafe tar entry name")
			}
			if tc.wantText != "" && !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("extract error = %v, want substring %q", err, tc.wantText)
			}
		})
	}
}

func TestExtractDecompressedBudgetStopsZeroBlockBomb(t *testing.T) {
	withSmallDecompressedBudget(t, 16<<10)

	// A few hundred KiB of zeros compresses to almost nothing but expands well
	// past the small test budget while the declared size stays under maxPackage.
	payload := make([]byte, 512<<10)
	archive := buildRawTarGz(t, []rawTarEntry{
		{name: "skills/notes/big.md", typeflag: tar.TypeReg, size: int64(len(payload)), payload: payload},
	})
	err := extract(bytes.NewReader(archive), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "decompressed size limit") {
		t.Fatalf("expected decompressed size limit error, got %v", err)
	}
}

func TestExtractDecompressedBudgetStopsLargePAXHeader(t *testing.T) {
	for _, typeflag := range []byte{tar.TypeXHeader, tar.TypeXGlobalHeader} {
		t.Run(fmt.Sprintf("type-%d", typeflag), func(t *testing.T) {
			withSmallDecompressedBudget(t, 16<<10)
			// Zero-filled PAX payload: the budget trips while the header body is read,
			// before the parser or the regular file could consume it.
			payload := make([]byte, 256<<10)
			archive := buildRawTarGz(t, []rawTarEntry{
				{name: "PaxHeaders.evil/0", typeflag: typeflag, size: int64(len(payload)), payload: payload},
			})
			err := extract(bytes.NewReader(archive), t.TempDir())
			if err == nil || !strings.Contains(err.Error(), "decompressed size limit") {
				t.Fatalf("type %d: expected decompressed size limit error, got %v", typeflag, err)
			}
		})
	}
}

func TestExtractRejectsSymlinkEscape(t *testing.T) {
	cases := []struct {
		name        string
		linkName    string
		entryName   string
		entryBody   string
		outsideRel  string
		wantOutside string // content the outside file must keep; empty means it must stay absent
	}{
		{
			name:        "symlinked parent directory",
			linkName:    "escape",
			entryName:   "escape/pwned.txt",
			entryBody:   "pwn",
			outsideRel:  "pwned.txt",
			wantOutside: "",
		},
		{
			name:        "symlinked target file",
			linkName:    "evil.txt",
			entryName:   "evil.txt",
			entryBody:   "pwn",
			outsideRel:  "target.txt",
			wantOutside: "target",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			outside := t.TempDir()
			linkPath := filepath.Join(root, tc.linkName)
			if tc.linkName == "escape" {
				if err := os.Symlink(outside, linkPath); err != nil {
					t.Fatal(err)
				}
			} else {
				outsideFile := filepath.Join(outside, "target.txt")
				if err := os.WriteFile(outsideFile, []byte("target"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outsideFile, linkPath); err != nil {
					t.Fatal(err)
				}
			}
			archive := buildRawTarGz(t, []rawTarEntry{
				{name: tc.entryName, typeflag: tar.TypeReg, size: int64(len(tc.entryBody)), payload: []byte(tc.entryBody)},
			})
			err := extract(bytes.NewReader(archive), root)
			if err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("expected symlink rejection, got %v", err)
			}
			leaked := filepath.Join(outside, tc.outsideRel)
			if tc.wantOutside == "" {
				if _, statErr := os.Stat(leaked); !os.IsNotExist(statErr) {
					t.Fatalf("entry escaped through the symlink: %s (stat=%v)", leaked, statErr)
				}
			} else {
				body, readErr := os.ReadFile(leaked)
				if readErr != nil || string(body) != tc.wantOutside {
					t.Fatalf("outside file changed through symlink: body=%q err=%v", body, readErr)
				}
			}
		})
	}
}

func TestExtractRejectsTruncatedFilePayload(t *testing.T) {
	var raw bytes.Buffer
	writeRawTarHeader(&raw, rawTarEntry{name: "skills/notes/short.md", typeflag: tar.TypeReg, size: 8})
	raw.Write([]byte("abc")) // only 3 of the 8 declared bytes arrive before the archive ends
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	if _, err := gz.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	err := extract(bytes.NewReader(compressed.Bytes()), t.TempDir())
	if err == nil {
		t.Fatal("extract accepted a truncated file payload")
	}
}

func TestExtractValidBundleWritesEveryFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pkg")
	if err := extract(bytes.NewReader(bundle(t, false)), dir); err != nil {
		t.Fatalf("extract valid bundle: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "skills", "notes", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "read_note") {
		t.Fatalf("SKILL.md content mismatch: %q", body)
	}
	fields, err := os.ReadFile(filepath.Join(dir, "skills", "notes", "reference", "fields.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fields), "note's id") {
		t.Fatalf("fields.md content mismatch: %q", fields)
	}
	if _, err := os.Stat(filepath.Join(dir, ".app.json")); err != nil {
		t.Fatalf(".app.json missing: %v", err)
	}
}

func TestExtractAcceptsLongPAXName(t *testing.T) {
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	tw := tar.NewWriter(gz)
	name := "skills/" + strings.Repeat("a", 120) + "/SKILL.md"
	body := []byte("long name skill")
	if err := tw.WriteHeader(&tar.Header{
		Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := extract(bytes.NewReader(compressed.Bytes()), dir); err != nil {
		t.Fatalf("extract long PAX name: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(body) {
		t.Fatalf("content mismatch: %q", got)
	}
}

func TestByteBudgetReaderFailsClosedInsteadOfSilentEOF(t *testing.T) {
	// Exactly the limit is allowed and ends cleanly.
	exact := &byteBudgetReader{r: strings.NewReader("abc"), limit: 3, err: errPackageDownloadTooLarge}
	data, err := io.ReadAll(exact)
	if err != nil || string(data) != "abc" {
		t.Fatalf("exact-limit read: data=%q err=%v", data, err)
	}

	// One byte over the limit must be a hard, explicit error, not a clean EOF.
	over := &byteBudgetReader{r: strings.NewReader("abcd"), limit: 3, err: errPackageDownloadTooLarge}
	data, err = io.ReadAll(over)
	if err == nil || !strings.Contains(err.Error(), "download size limit") {
		t.Fatalf("over-limit read: data=%q err=%v", data, err)
	}
	if len(data) != 4 {
		t.Fatalf("read %d bytes before the cutoff, want the 3-byte limit plus the one detecting byte", len(data))
	}
}
