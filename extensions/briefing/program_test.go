package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPrepareBoundedSummary(test *testing.T) {
	facts := snapshot{At: time.Now(), Waiting: 31, Failed: 2, Done: 1, Accept: 30, Later: 4, Topics: 3}
	ordered := []string{"waiting", "failed", "done", "accept", "later", "topics"}
	result := prepare(facts)
	if !slices.Equal(result.Summary, ordered) || result.Quiet || !result.Checkpoint || result.WaitingRows != 30 || result.AcceptRows != 30 {
		test.Fatalf("complete snapshot: %+v", result)
	}
	facts.Truncated = true
	result = prepare(facts)
	if result.Checkpoint || result.Quiet || !slices.Equal(result.Summary, append(ordered, "incomplete")) {
		test.Fatalf("truncated snapshot: %+v", result)
	}
	facts = snapshot{At: facts.At, Report: true}
	if result = prepare(facts); !result.FallbackOnly || result.Quiet || result.Checkpoint {
		test.Fatalf("report: %+v", result)
	}
}

func TestQuietWindow(test *testing.T) {
	now := time.Now()
	boundary := now.Add(-12 * time.Hour)
	facts := snapshot{At: now, DisabledAt: &boundary}
	if prepare(facts).Quiet {
		test.Fatal("missed a disable at the start of the window")
	}
	boundary = boundary.Add(-time.Nanosecond)
	if result := prepare(facts); !result.Quiet || !slices.Equal(result.Summary, []string{"none"}) {
		test.Fatalf("old disable: %+v", result)
	}
	facts.WaitingUnknown = true
	if result := prepare(facts); result.Quiet || !slices.Equal(result.Summary, []string{"waiting_unknown"}) {
		test.Fatalf("unknown waits: %+v", result)
	}
}

func TestPrepareRejectsUnexpectedData(test *testing.T) {
	const valid = `{"At":"2026-12-01T00:00:00Z"}`
	program := Program()
	for _, body := range []string{`{}`, `{`, valid + valid, valid + strings.Repeat(" ", 4096), `{"At":"2026-12-01T00:00:00Z","Title":"private"}`} {
		response := httptest.NewRecorder()
		program.HTTP.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/prepare", strings.NewReader(body)))
		if response.Code != http.StatusBadRequest {
			test.Fatalf("accepted invalid projection (%d bytes): %d", len(body), response.Code)
		}
	}
}

func TestManifestMetadataAndLocalesAligned(t *testing.T) {
	var rawManifest struct {
		ID          string `json:"id"`
		Version     string `json:"version"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(authorManifest, &rawManifest); err != nil {
		t.Fatalf("unmarshal author manifest: %v", err)
	}
	prog := Program()
	if prog.ID != rawManifest.ID || prog.Version != rawManifest.Version {
		t.Fatalf("program identity (%q, %q) != manifest (%q, %q)", prog.ID, prog.Version, rawManifest.ID, rawManifest.Version)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(prog.Manifest, &fields); err != nil {
		t.Fatalf("unmarshal packaged manifest: %v", err)
	}
	for _, stripped := range []string{"tags", "replaces", "icon"} {
		if _, exists := fields[stripped]; exists {
			t.Fatalf("packaged manifest retained source-only field %q", stripped)
		}
	}
	// Mutating a returned Program().Manifest must not corrupt the package manifest.
	original := bytes.Clone(manifest)
	prog.Manifest[0] = 'X'
	if !bytes.Equal(manifest, original) {
		t.Fatal("mutating Program().Manifest mutated shared manifest bytes")
	}

	type localeEntry struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	for _, lang := range []string{"en", "ja", "zh-Hans"} {
		raw, ok := Locales[lang]
		if !ok {
			t.Fatalf("missing locale %q", lang)
		}
		var entry localeEntry
		if err := json.Unmarshal(raw, &entry); err != nil {
			t.Fatalf("locale %q invalid JSON: %v", lang, err)
		}
		if strings.TrimSpace(entry.Name) == "" || strings.TrimSpace(entry.Description) == "" {
			t.Fatalf("locale %q has empty name or description: %+v", lang, entry)
		}
		if lang == "en" && (entry.Name != rawManifest.Name || entry.Description != rawManifest.Description) {
			t.Fatalf("en locale %+v != manifest (%q, %q)", entry, rawManifest.Name, rawManifest.Description)
		}
	}
}

func TestPackagedManifestRejectsMalformedInputs(t *testing.T) {
	malformed := []struct {
		name string
		raw  string
	}{
		{"null", `null`},
		{"array", `[]`},
		{"invalid_json", `{`},
		{"duplicate_key", `{"id":"briefing","version":"1.0.0","version":"1.0.1"}`},
		{"trailing_object", `{"id":"briefing","version":"1.0.0"}{}`},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("packagedManifest(%s) did not panic", tc.name)
				}
			}()
			_ = packagedManifest([]byte(tc.raw))
		})
	}
	badMeta := []string{
		`{}`,
		`null`,
		`{"id":"","version":"1.0.0"}`,
		`{"id":"briefing","version":""}`,
		`{"id":" briefing","version":"1.0.0"}`,
		`{"id":"briefing","version":"1.0.0 "}`,
		`{"id":null,"version":"1.0.0"}`,
		`{"ID":"briefing","version":"1.0.0"}`,
		`{"id":"briefing","VERSION":"1.0.0"}`,
	}
	for _, raw := range badMeta {
		if _, err := parseManifestMetadata([]byte(raw)); err == nil {
			t.Fatalf("parseManifestMetadata(%s) succeeded, want error", raw)
		}
	}
}

func TestProgramFromAuthorManifestReflectsVersionOverlay(t *testing.T) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(authorManifest, &fields); err != nil {
		t.Fatal(err)
	}
	fields["version"] = json.RawMessage(`"1.0.9"`)
	fields["tags"] = json.RawMessage(`["daily"]`)
	fields["replaces"] = json.RawMessage(`"legacy-briefing"`)
	overlaid, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	prog := programFromAuthorManifest(overlaid)
	if prog.ID != "briefing" || prog.Version != "1.0.9" {
		t.Fatalf("overlaid program identity = (%q, %q), want (briefing, 1.0.9)", prog.ID, prog.Version)
	}

	// Exercise real JSON-RPC handshake over ext.Serve to confirm initialize and manifest both report 1.0.9.
	progIn, hubOut := io.Pipe()
	hubIn, progOut := io.Pipe()
	served := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		err := ext.Serve(ctx, progIn, progOut, prog)
		_ = progOut.Close()
		served <- err
	}()
	defer func() {
		_ = hubOut.Close()
		_ = hubIn.Close()
	}()

	reader := bufio.NewReader(hubIn)
	send := func(line string) string {
		t.Helper()
		if _, err := io.WriteString(hubOut, line+"\n"); err != nil {
			t.Fatalf("write rpc line: %v", err)
		}
		reply, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read rpc reply: %v", err)
		}
		return reply
	}

	// manifest RPC returns stripped manifest with overlaid version.
	manifestReply := send(`{"id":"m1","method":"manifest","params":{}}`)
	var manifestEnv struct {
		ID     string `json:"id"`
		Result struct {
			ID       string `json:"id"`
			Version  string `json:"version"`
			Icon     string `json:"icon"`
			Replaces string `json:"replaces"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(manifestReply), &manifestEnv); err != nil {
		t.Fatalf("decode manifest reply: %v (%s)", err, manifestReply)
	}
	if manifestEnv.Result.ID != "briefing" || manifestEnv.Result.Version != "1.0.9" ||
		manifestEnv.Result.Icon != "" || manifestEnv.Result.Replaces != "" {
		t.Fatalf("unexpected manifest RPC reply: %+v", manifestEnv.Result)
	}

	// initialize RPC returns overlaid version.
	initReply := send(`{"id":"i1","method":"initialize","params":{"protocol":1,"extension":{"id":"briefing","version":"1.0.9"}}}`)
	var initEnv struct {
		ID     string                `json:"id"`
		Result wire.InitializeResult `json:"result"`
	}
	if err := json.Unmarshal([]byte(initReply), &initEnv); err != nil {
		t.Fatalf("decode initialize reply: %v (%s)", err, initReply)
	}
	if initEnv.Result.Protocol != ext.Protocol || initEnv.Result.ID != "briefing" || initEnv.Result.Version != "1.0.9" {
		t.Fatalf("unexpected initialize result: %+v", initEnv.Result)
	}

	// ping succeeds after initialize.
	pingReply := send(`{"id":"p1","method":"ping","params":{}}`)
	if !strings.Contains(pingReply, `"id":"p1"`) || strings.Contains(pingReply, `"error"`) {
		t.Fatalf("unexpected ping reply: %s", pingReply)
	}

	_ = hubOut.Close()
	if err := <-served; !errors.Is(err, io.EOF) {
		t.Fatalf("ext.Serve exit = %v, want io.EOF", err)
	}
}

func TestPrepareNilBodyAndMethodGuards(t *testing.T) {
	prog := Program()

	req, err := http.NewRequest(http.MethodPost, "/prepare", nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	prog.HTTP.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("nil body status = %d, want 400", rec.Code)
	}

	getRec := httptest.NewRecorder()
	prog.HTTP.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/prepare", nil))
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /prepare status = %d, want 405", getRec.Code)
	}

	notFoundRec := httptest.NewRecorder()
	prog.HTTP.ServeHTTP(notFoundRec, httptest.NewRequest(http.MethodPost, "/other", strings.NewReader(`{}`)))
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("POST /other status = %d, want 404", notFoundRec.Code)
	}
}

func TestPrepareRejectsMalformedAmbiguousAndNegativeSnapshots(t *testing.T) {
	const baseAt = `"At":"2026-12-01T00:00:00Z"`
	prog := Program()

	// Explicit null on nullable DisabledAt must stay accepted (matching briefingadapt.projection marshaling).
	nullDisableRec := httptest.NewRecorder()
	prog.HTTP.ServeHTTP(nullDisableRec, httptest.NewRequest(http.MethodPost, "/prepare",
		strings.NewReader(`{`+baseAt+`,"DisabledAt":null}`)))
	if nullDisableRec.Code != http.StatusOK {
		t.Fatalf("DisabledAt:null status = %d, want 200", nullDisableRec.Code)
	}

	// Exact maxPrepareBodyBytes (4096) succeeds; 4097 bytes fails.
	validBody := `{` + baseAt + `}`
	exactLimit := validBody + strings.Repeat(" ", maxPrepareBodyBytes-len(validBody))
	if len(exactLimit) != maxPrepareBodyBytes {
		t.Fatalf("exactLimit len = %d", len(exactLimit))
	}
	exactRec := httptest.NewRecorder()
	prog.HTTP.ServeHTTP(exactRec, httptest.NewRequest(http.MethodPost, "/prepare", strings.NewReader(exactLimit)))
	if exactRec.Code != http.StatusOK {
		t.Fatalf("exact 4096-byte body status = %d, want 200", exactRec.Code)
	}
	overLimit := exactLimit + " "
	overRec := httptest.NewRecorder()
	prog.HTTP.ServeHTTP(overRec, httptest.NewRequest(http.MethodPost, "/prepare", strings.NewReader(overLimit)))
	if overRec.Code != http.StatusBadRequest {
		t.Fatalf("4097-byte body status = %d, want 400", overRec.Code)
	}

	rejected := []struct {
		name string
		body string
	}{
		{"empty", ``},
		{"top_null", `null`},
		{"top_array", `[]`},
		{"top_number", `123`},
		{"zero_at", `{"At":"0001-01-01T00:00:00Z"}`},
		{"zero_disabled_at", `{` + baseAt + `,"DisabledAt":"0001-01-01T00:00:00Z"}`},
		{"bad_disabled_at", `{` + baseAt + `,"DisabledAt":"not-a-time"}`},
		{"dup_waiting", `{` + baseAt + `,"Waiting":5,"Waiting":0}`},
		{"dup_report", `{` + baseAt + `,"Report":true,"Report":false}`},
		{"dup_disabled_at", `{` + baseAt + `,"DisabledAt":null,"DisabledAt":"2026-12-01T00:00:00Z"}`},
		{"folded_at", `{"at":"2026-12-01T00:00:00Z"}`},
		{"folded_waiting", `{` + baseAt + `,"waiting":5}`},
		{"folded_WAITING", `{` + baseAt + `,"WAITING":5}`},
		{"folded_report", `{` + baseAt + `,"report":true}`},
		{"folded_disabledAt", `{` + baseAt + `,"disabledAt":null}`},
		{"null_at", `{"At":null}`},
		{"null_report", `{` + baseAt + `,"Report":null}`},
		{"null_truncated", `{` + baseAt + `,"Truncated":null}`},
		{"null_waiting_unknown", `{` + baseAt + `,"WaitingUnknown":null}`},
		{"null_incomplete", `{` + baseAt + `,"Incomplete":null}`},
		{"null_waiting", `{` + baseAt + `,"Waiting":null}`},
		{"null_day", `{` + baseAt + `,"Day":null}`},
		{"null_undated_disable", `{` + baseAt + `,"UndatedDisable":null}`},
		{"float_waiting", `{` + baseAt + `,"Waiting":1.5}`},
		{"sci_waiting", `{` + baseAt + `,"Waiting":1e2}`},
		{"string_waiting", `{` + baseAt + `,"Waiting":"1"}`},
		{"overflow_waiting", `{` + baseAt + `,"Waiting":99999999999999999999999}`},
		{"bool_as_int", `{` + baseAt + `,"Report":1}`},
		{"trailing_comma", `{` + baseAt + `,}`},
		{"trailing_token", `{` + baseAt + `} null`},
	}
	for _, field := range []string{
		"Waiting", "Failed", "Done", "Accept", "Later", "Topics", "Progress",
		"Decisions", "Followups", "Changes", "Captures", "Suggestions", "Contributions",
	} {
		rejected = append(rejected, struct {
			name string
			body string
		}{
			name: "negative_" + field,
			body: fmt.Sprintf(`{%s,%q:-1}`, baseAt, field),
		})
	}

	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			prog.HTTP.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/prepare", strings.NewReader(tc.body)))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("accepted %s (%s): status=%d body=%s", tc.name, tc.body, rec.Code, strings.TrimSpace(rec.Body.String()))
			}
		})
	}
}

func TestSnapshotDecoderFieldParity(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	disabled := at.Add(-3 * time.Hour)
	full := snapshot{
		At:              at,
		Report:          true,
		Truncated:       true,
		WaitingUnknown:  true,
		Incomplete:      true,
		Waiting:         3,
		Failed:          4,
		Done:            5,
		Accept:          6,
		Later:           7,
		Topics:          8,
		Progress:        9,
		Decisions:       10,
		Followups:       11,
		Changes:         12,
		Captures:        13,
		Suggestions:     14,
		Contributions:   15,
		Day:             true,
		Activity:        true,
		Confirmations:   true,
		LeaderUpdate:    true,
		DirectionUpdate: true,
		DisabledAt:      &disabled,
		UndatedDisable:  true,
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeSnapshot(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode full snapshot: %v", err)
	}
	if decoded.DisabledAt == nil || !decoded.DisabledAt.Equal(disabled) || !decoded.At.Equal(at) {
		t.Fatalf("timestamps mismatch: %+v", decoded)
	}
	decoded.At, decoded.DisabledAt = at, &disabled
	if !reflect.DeepEqual(decoded, full) {
		t.Fatalf("decoded snapshot mismatch:\n got=%+v\nwant=%+v", decoded, full)
	}

	// Every struct field's lowercased variant must be rejected by decodeSnapshot.
	typ := reflect.TypeFor[snapshot]()
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		folded := strings.ToLower(name)
		var payload string
		if name == "At" {
			payload = fmt.Sprintf(`{%q:"2026-12-01T00:00:00Z"}`, folded)
		} else {
			payload = fmt.Sprintf(`{"At":"2026-12-01T00:00:00Z",%q:null}`, folded)
		}
		if _, err := decodeSnapshot(strings.NewReader(payload)); err == nil {
			t.Fatalf("folded field %q was accepted", folded)
		}
	}
}

func TestPrepareTimezonesAndDirectNegativeClamping(t *testing.T) {
	shanghai := time.FixedZone("UTC+8", 8*3600)
	newYork := time.FixedZone("UTC-5", -5*3600)
	at := time.Date(2026, 12, 1, 20, 0, 0, 0, shanghai) // 12:00 UTC
	exactStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if prepare(snapshot{At: at, DisabledAt: &exactStart}).Quiet {
		t.Fatal("cross-timezone disable at exact -12h boundary should not be quiet")
	}
	justBefore := exactStart.Add(-time.Nanosecond).In(newYork)
	if !prepare(snapshot{At: at, DisabledAt: &justBefore}).Quiet {
		t.Fatal("cross-timezone disable before -12h boundary should be quiet")
	}

	zeroTime := time.Time{}
	nearZeroAt := time.Date(1, 1, 1, 6, 0, 0, 0, time.UTC)
	res := prepare(snapshot{
		At:         nearZeroAt,
		Waiting:    -10,
		Accept:     -3,
		Failed:     -1,
		Progress:   -2,
		Decisions:  -4,
		DisabledAt: &zeroTime,
	})
	if res.WaitingRows != 0 || res.AcceptRows != 0 || !res.Quiet || !slices.Equal(res.Summary, []string{"none"}) {
		t.Fatalf("direct negative/zero-disable clamping failed: %+v", res)
	}
}

func TestRunLifecycleValidationAndStaleSocket(t *testing.T) {
	// Pre-canceled context exits immediately without touching the socket.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Run(canceled, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run(canceled) = %v, want context.Canceled", err)
	}

	// Nil context does not panic and rejects missing socket.
	t.Setenv("PERSONA_EXTENSION_SOCKET", "")
	t.Setenv("PERSONA_PLUGIN_SOCKET", "")
	var nilCtx context.Context
	if err := Run(nilCtx, ""); err == nil || !strings.Contains(err.Error(), "missing extension HTTP socket") {
		t.Fatalf("Run(nil) with empty socket = %v, want missing socket error", err)
	}

	// Non-socket file, directory, and symlink are refused without modifying them.
	dir := t.TempDir()
	regularFile := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(regularFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), strings.NewReader(""), io.Discard, regularFile, Program()); err == nil {
		t.Fatal("expected error for regular file socket path")
	}
	if data, err := os.ReadFile(regularFile); err != nil || string(data) != "keep" {
		t.Fatalf("regular file was modified or removed: %q, %v", data, err)
	}

	subDir := filepath.Join(dir, "subdir")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), strings.NewReader(""), io.Discard, subDir, Program()); err == nil {
		t.Fatal("expected error for directory socket path")
	}
	if info, err := os.Stat(subDir); err != nil || !info.IsDir() {
		t.Fatalf("directory was removed: %v", err)
	}

	linkPath := filepath.Join(dir, "link.sock")
	if err := os.Symlink(regularFile, linkPath); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), strings.NewReader(""), io.Discard, linkPath, Program()); err == nil {
		t.Fatal("expected error for symlink socket path")
	}
	if _, err := os.Lstat(linkPath); err != nil {
		t.Fatalf("symlink was removed: %v", err)
	}

	// Stale Unix socket is safely replaced and serves both HTTP (/health, /prepare) and RPC.
	sock := filepath.Join(dir, "briefing.sock")
	staleLn, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	staleLn.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = staleLn.Close()

	progIn, hubOut := io.Pipe()
	hubIn, progOut := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), progIn, progOut, sock, Program())
		_ = progOut.Close()
	}()
	defer func() {
		_ = hubOut.Close()
		_ = hubIn.Close()
	}()

	// Handshake proves BindHTTP already succeeded before RPC started.
	if _, err := io.WriteString(hubOut, `{"id":"1","method":"initialize","params":{"protocol":1,"extension":{"id":"briefing","version":"1.0.0"}}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(hubIn).ReadString('\n')
	if err != nil || !strings.Contains(line, `"version":"1.0.0"`) {
		t.Fatalf("initialize over run() failed: line=%q err=%v", line, err)
	}

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	}
	defer client.CloseIdleConnections()

	healthResp, err := client.Get("http://unix/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	healthBody, readErr := io.ReadAll(healthResp.Body)
	_ = healthResp.Body.Close()
	if healthResp.StatusCode != http.StatusOK || readErr != nil || string(healthBody) != "ok" {
		t.Fatalf("GET /health status=%d body=%q err=%v", healthResp.StatusCode, healthBody, readErr)
	}

	prepResp, err := client.Post("http://unix/prepare", "application/json",
		strings.NewReader(`{"At":"2026-12-01T00:00:00Z","Waiting":35,"Done":2,"DisabledAt":null}`))
	if err != nil {
		t.Fatalf("POST /prepare: %v", err)
	}
	var got plan
	decErr := json.NewDecoder(prepResp.Body).Decode(&got)
	_, _ = io.Copy(io.Discard, prepResp.Body)
	_ = prepResp.Body.Close()
	if prepResp.StatusCode != http.StatusOK || decErr != nil {
		t.Fatalf("POST /prepare status=%d err=%v", prepResp.StatusCode, decErr)
	}
	if !slices.Equal(got.Summary, []string{"waiting", "done"}) || got.WaitingRows != 30 || got.Quiet || !got.Checkpoint {
		t.Fatalf("POST /prepare plan = %+v", got)
	}

	client.CloseIdleConnections()
	_ = hubOut.Close()
	if err := <-done; err != nil {
		t.Fatalf("run() shutdown error: %v", err)
	}
}

func TestRunPreservesSignalContextDuringHTTPDrain(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "drain.sock")

	entered := make(chan struct{})
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /prepare", func(out http.ResponseWriter, req *http.Request) {
		close(entered)
		<-release
		out.Header().Set("Content-Type", "application/json")
		_, _ = out.Write([]byte(`{"Summary":["none"],"Quiet":true,"Checkpoint":true}` + "\n"))
	})
	prog := ext.Program{ID: about.ID, Version: about.Version, Manifest: bytes.Clone(manifest), HTTP: mux}

	sigCtx, stopSig := context.WithCancel(context.Background())
	defer stopSig()

	progIn, hubOut := io.Pipe()
	hubIn, progOut := io.Pipe()
	runDone := make(chan error, 1)
	go func() {
		runDone <- run(sigCtx, progIn, progOut, sock, prog)
		_ = progOut.Close()
	}()
	defer func() {
		_ = hubOut.Close()
		_ = hubIn.Close()
	}()

	// Complete initialize so we know the socket is bound and serving.
	if _, err := io.WriteString(hubOut, `{"id":"1","method":"initialize","params":{"protocol":1}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(hubIn).ReadString('\n'); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	}
	defer client.CloseIdleConnections()

	httpResult := make(chan int, 1)
	go func() {
		resp, err := client.Post("http://unix/prepare", "application/json", strings.NewReader(`{"At":"2026-12-01T00:00:00Z"}`))
		if err != nil {
			httpResult <- -1
			return
		}
		_ = resp.Body.Close()
		httpResult <- resp.StatusCode
	}()

	<-entered
	// Close RPC stdin while the HTTP request is still in flight.
	_ = hubOut.Close()

	// Verify sigCtx is NOT canceled while HTTP drain is active, and run() has not exited early.
	if sigCtx.Err() != nil {
		t.Fatalf("signal parent context canceled prematurely during drain: %v", sigCtx.Err())
	}
	select {
	case err := <-runDone:
		t.Fatalf("run() returned before HTTP request drained: %v", err)
	default:
	}

	close(release)
	if code := <-httpResult; code != http.StatusOK {
		t.Fatalf("in-flight HTTP request status = %d, want 200", code)
	}
	if err := <-runDone; err != nil {
		t.Fatalf("run() returned error after graceful drain: %v", err)
	}
	if sigCtx.Err() != nil {
		t.Fatalf("run() canceled parent signal context: %v", sigCtx.Err())
	}
}

func TestConcurrentPrepareHTTPRequests(t *testing.T) {
	prog := Program()
	var wg sync.WaitGroup
	const workers = 16
	const perWorker = 50
	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range perWorker {
				waiting := (worker + i) % 45
				accept := (worker*3 + i) % 35
				truncated := (worker+i)%5 == 0
				body := fmt.Sprintf(`{"At":"2026-12-01T00:00:00Z","Waiting":%d,"Accept":%d,"Truncated":%t,"DisabledAt":null}`,
					waiting, accept, truncated)
				rec := httptest.NewRecorder()
				prog.HTTP.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/prepare", strings.NewReader(body)))
				if rec.Code != http.StatusOK {
					t.Errorf("worker %d iter %d status=%d", worker, i, rec.Code)
					return
				}
				var got plan
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
					t.Errorf("worker %d iter %d decode: %v", worker, i, err)
					return
				}
				want := prepare(snapshot{
					At:        time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
					Waiting:   waiting,
					Accept:    accept,
					Truncated: truncated,
				})
				if !reflect.DeepEqual(got, want) {
					t.Errorf("worker %d iter %d mismatch: got=%+v want=%+v", worker, i, got, want)
					return
				}
			}
		}(w)
	}
	wg.Wait()
}

// TestPrepareAndDecodeSeededProperties verifies plan generation and HTTP decoding
// invariants across bounded seeded inputs with anti-vacuity coverage gates.
func TestPrepareAndDecodeSeededProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261227, 44199))
	prog := Program()
	zones := []*time.Location{
		time.UTC,
		time.FixedZone("UTC+8", 8*3600),
		time.FixedZone("UTC-5", -5*3600),
		time.FixedZone("UTC+5:30", 5*3600+1800),
	}
	canonicalOrder := []string{"waiting", "failed", "done", "accept", "later", "topics", "incomplete"}
	pickCount := func() int {
		switch rng.IntN(7) {
		case 0, 1, 2:
			return 0
		case 3:
			return 1
		case 4:
			return 29 + rng.IntN(3) // 29, 30, 31 boundary
		case 5:
			return 32 + rng.IntN(50)
		default:
			return 2 + rng.IntN(5)
		}
	}

	var (
		seenQuiet          int
		seenNonQuiet       int
		seenReport         int
		seenTruncated      int
		seenWaitingUnknown int
		seenRecentDisable  int
		seenStaleDisable   int
		seenRowCap         int
		seenNegativeClamp  int
		seenRejectedMutant int
	)

	const trials = 512
	for trial := range trials {
		loc := zones[rng.IntN(len(zones))]
		at := time.Date(2026, 12, 1+rng.IntN(20), rng.IntN(24), rng.IntN(60), rng.IntN(60), 0, loc)
		var disabledAt *time.Time
		switch rng.IntN(6) {
		case 0:
			// nil
		case 1:
			ts := at.Add(-12 * time.Hour).In(zones[rng.IntN(len(zones))])
			disabledAt = &ts
		case 2:
			ts := at.Add(-12*time.Hour - time.Nanosecond).In(zones[rng.IntN(len(zones))])
			disabledAt = &ts
		case 3:
			ts := at.Add(-time.Duration(1+rng.IntN(11)) * time.Hour).In(zones[rng.IntN(len(zones))])
			disabledAt = &ts
		case 4:
			ts := at.Add(-time.Duration(13+rng.IntN(48)) * time.Hour).In(zones[rng.IntN(len(zones))])
			disabledAt = &ts
		case 5:
			ts := at.Add(time.Minute).In(zones[rng.IntN(len(zones))])
			disabledAt = &ts
		}

		// Force some quiet-eligible candidates so anti-vacuity exercises quiet transitions thoroughly.
		sparse := trial%5 == 0
		facts := snapshot{At: at, DisabledAt: disabledAt}
		if !sparse {
			facts.Report = rng.IntN(5) == 0
			facts.Truncated = rng.IntN(5) == 0
			facts.WaitingUnknown = rng.IntN(5) == 0
			facts.Incomplete = rng.IntN(5) == 0
			facts.Waiting = pickCount()
			facts.Failed = pickCount()
			facts.Done = pickCount()
			facts.Accept = pickCount()
			facts.Later = pickCount()
			facts.Topics = pickCount()
			facts.Progress = pickCount()
			facts.Decisions = pickCount()
			facts.Followups = pickCount()
			facts.Changes = pickCount()
			facts.Captures = pickCount()
			facts.Suggestions = pickCount()
			facts.Contributions = pickCount()
			facts.Day = rng.IntN(6) == 0
			facts.Activity = rng.IntN(6) == 0
			facts.Confirmations = rng.IntN(6) == 0
			facts.LeaderUpdate = rng.IntN(6) == 0
			facts.DirectionUpdate = rng.IntN(6) == 0
			facts.UndatedDisable = rng.IntN(6) == 0
		}

		got := prepare(facts)
		// Host contract invariants (matching server/internal/assistant/briefingadapt/plan.go).
		if got.FallbackOnly != facts.Report {
			t.Fatalf("trial %d: FallbackOnly=%t want %t", trial, got.FallbackOnly, facts.Report)
		}
		if len(got.Summary) == 0 || len(got.Summary) > 7 {
			t.Fatalf("trial %d: Summary len=%d (%v)", trial, len(got.Summary), got.Summary)
		}
		if got.WaitingRows < 0 || got.WaitingRows != min(facts.Waiting, 30) {
			t.Fatalf("trial %d: WaitingRows=%d want %d", trial, got.WaitingRows, min(facts.Waiting, 30))
		}
		if got.AcceptRows < 0 || got.AcceptRows != min(facts.Accept, 30) {
			t.Fatalf("trial %d: AcceptRows=%d want %d", trial, got.AcceptRows, min(facts.Accept, 30))
		}
		if got.Checkpoint != (!facts.Report && !facts.Truncated) {
			t.Fatalf("trial %d: Checkpoint=%t", trial, got.Checkpoint)
		}
		if (facts.Report || facts.Truncated) && (got.Checkpoint || got.Quiet) {
			t.Fatalf("trial %d: report/truncated cannot checkpoint or stay quiet: %+v", trial, got)
		}
		if slices.Contains(got.Summary, "incomplete") != (facts.Incomplete || facts.Truncated) {
			t.Fatalf("trial %d: incomplete marker mismatch: %+v", trial, got.Summary)
		}
		if facts.WaitingUnknown && slices.Contains(got.Summary, "waiting") {
			t.Fatalf("trial %d: waiting section emitted while WaitingUnknown=true", trial)
		}
		if slices.Equal(got.Summary, []string{"none"}) {
			if facts.WaitingUnknown {
				t.Fatalf("trial %d: emitted none while WaitingUnknown=true", trial)
			}
		} else if slices.Equal(got.Summary, []string{"waiting_unknown"}) {
			if !facts.WaitingUnknown {
				t.Fatalf("trial %d: emitted waiting_unknown while WaitingUnknown=false", trial)
			}
		} else {
			prevIdx := -1
			for _, sec := range got.Summary {
				idx := slices.Index(canonicalOrder, sec)
				if idx <= prevIdx {
					t.Fatalf("trial %d: non-canonical summary order %v", trial, got.Summary)
				}
				prevIdx = idx
			}
		}

		// HTTP round-trip must match direct prepare().
		payload, err := json.Marshal(facts)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		prog.HTTP.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/prepare", bytes.NewReader(payload)))
		if rec.Code != http.StatusOK {
			t.Fatalf("trial %d: valid HTTP payload returned %d", trial, rec.Code)
		}
		var httpPlan plan
		if err := json.Unmarshal(rec.Body.Bytes(), &httpPlan); err != nil {
			t.Fatalf("trial %d: decode HTTP plan: %v", trial, err)
		}
		if !reflect.DeepEqual(httpPlan, got) {
			t.Fatalf("trial %d: HTTP plan %+v != direct plan %+v", trial, httpPlan, got)
		}

		// Anti-vacuity counters.
		if got.Quiet {
			seenQuiet++
		} else {
			seenNonQuiet++
		}
		if facts.Report {
			seenReport++
		}
		if facts.Truncated {
			seenTruncated++
		}
		if facts.WaitingUnknown {
			seenWaitingUnknown++
		}
		if disabledAt != nil && !disabledAt.Before(at.Add(-12*time.Hour)) {
			seenRecentDisable++
		}
		if disabledAt != nil && disabledAt.Before(at.Add(-12*time.Hour)) {
			seenStaleDisable++
		}
		if facts.Waiting > 30 || facts.Accept > 30 {
			seenRowCap++
		}

		// Direct negative clamping check on subset of trials.
		if trial%8 == 0 {
			neg := facts
			neg.Waiting = -(1 + rng.IntN(20))
			neg.Accept = -(1 + rng.IntN(20))
			clamped := prepare(neg)
			if clamped.WaitingRows != 0 || clamped.AcceptRows != 0 {
				t.Fatalf("trial %d: negative counts were not clamped: %+v", trial, clamped)
			}
			seenNegativeClamp++

			// Also verify HTTP rejects negative mutation.
			negRaw, _ := json.Marshal(neg)
			negRec := httptest.NewRecorder()
			prog.HTTP.ServeHTTP(negRec, httptest.NewRequest(http.MethodPost, "/prepare", bytes.NewReader(negRaw)))
			if negRec.Code != http.StatusBadRequest {
				t.Fatalf("trial %d: negative HTTP payload accepted: %d", trial, negRec.Code)
			}
			seenRejectedMutant++
		}
	}

	// Anti-vacuity assertions.
	for name, count := range map[string]int{
		"quiet":          seenQuiet,
		"non_quiet":      seenNonQuiet,
		"report":         seenReport,
		"truncated":      seenTruncated,
		"waiting_unk":    seenWaitingUnknown,
		"recent_disable": seenRecentDisable,
		"stale_disable":  seenStaleDisable,
		"row_cap":        seenRowCap,
		"negative_clamp": seenNegativeClamp,
		"rejected_mut":   seenRejectedMutant,
	} {
		if count < 10 {
			t.Fatalf("anti-vacuity gate failed: %s exercised only %d times (want >= 10)", name, count)
		}
	}
}

// TestCoordinateRunSeededProperties exercises randomized shutdown interleavings
// of coordinateRun without any sleeps and enforces anti-vacuity coverage gates.
func TestCoordinateRunSeededProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261227, 88801))

	type httpMode int
	const (
		httpDrainClean httpMode = iota
		httpDrainErr
		httpEarlyErr
		httpEarlyNil
	)
	type rpcMode int
	const (
		rpcEOF rpcMode = iota
		rpcErr
		rpcBlockUntilCancel
		rpcConcurrentErrOnCancel
	)

	var (
		seenCleanEOF       int
		seenHTTPDrainErr   int
		seenHTTPEarlyErr   int
		seenHTTPEarlyNil   int
		seenRPCErr         int
		seenExternalCancel int
		seenConcurrentBoth int
	)

	errHTTP := errors.New("http failure")
	errRPC := errors.New("rpc failure")

	const trials = 256
	for trial := range trials {
		hMode := httpMode(rng.IntN(4))
		rMode := rpcMode(rng.IntN(4))
		externalCancel := rng.IntN(3) == 0
		if (hMode == httpDrainClean || hMode == httpDrainErr) && (rMode == rpcBlockUntilCancel || rMode == rpcConcurrentErrOnCancel) && !externalCancel {
			externalCancel = true // ensure termination trigger exists
		}

		sigCtx, stopSig := context.WithCancel(context.Background())
		runCtx, cancelRun := context.WithCancel(sigCtx)

		httpStarted := make(chan struct{})
		httpFinished := make(chan struct{})
		rpcStarted := make(chan struct{})
		releaseDrain := make(chan struct{})

		serveHTTP := func() error {
			defer close(httpFinished)
			close(httpStarted)
			switch hMode {
			case httpEarlyErr:
				return errHTTP
			case httpEarlyNil:
				return nil
			case httpDrainClean:
				<-runCtx.Done()
				<-releaseDrain
				return nil
			case httpDrainErr:
				<-runCtx.Done()
				<-releaseDrain
				return errHTTP
			default:
				return nil
			}
		}

		serveRPC := func(ctx context.Context) error {
			close(rpcStarted)
			switch rMode {
			case rpcEOF:
				return io.EOF
			case rpcErr:
				return errRPC
			case rpcBlockUntilCancel:
				<-ctx.Done()
				return io.EOF
			case rpcConcurrentErrOnCancel:
				<-ctx.Done()
				return errRPC
			default:
				return io.EOF
			}
		}

		done := make(chan error, 1)
		go func() {
			done <- coordinateRun(runCtx, cancelRun, serveHTTP, serveRPC)
		}()

		<-httpStarted
		<-rpcStarted

		if externalCancel {
			stopSig()
			seenExternalCancel++
		}

		// When HTTP waits on runCtx.Done(), verify coordinateRun does not return before releaseDrain closes.
		if hMode == httpDrainClean || hMode == httpDrainErr {
			<-runCtx.Done()
			if !externalCancel && sigCtx.Err() != nil {
				t.Fatalf("trial %d: coordinateRun canceled parent signal context", trial)
			}
			select {
			case err := <-done:
				t.Fatalf("trial %d: coordinateRun returned before HTTP drain completed: %v", trial, err)
			default:
			}
			close(releaseDrain)
		}

		gotErr := <-done
		select {
		case <-httpFinished:
		default:
			t.Fatalf("trial %d: serveHTTP not finished when coordinateRun returned", trial)
		}
		if runCtx.Err() == nil {
			t.Fatalf("trial %d: runCtx still active after coordinateRun returned", trial)
		}
		if !externalCancel && sigCtx.Err() != nil {
			t.Fatalf("trial %d: parent signal context was canceled without external signal", trial)
		}
		stopSig()

		if errors.Is(gotErr, io.EOF) {
			t.Fatalf("trial %d: io.EOF leaked out of coordinateRun: %v", trial, gotErr)
		}
		wantHTTP := hMode == httpEarlyErr || hMode == httpDrainErr
		if wantHTTP && !errors.Is(gotErr, errHTTP) {
			t.Fatalf("trial %d: missing http error (got=%v)", trial, gotErr)
		}
		if !wantHTTP && errors.Is(gotErr, errHTTP) {
			t.Fatalf("trial %d: unexpected http error (got=%v)", trial, gotErr)
		}
		if rMode == rpcErr && !externalCancel && (hMode == httpDrainClean || hMode == httpDrainErr) {
			if !errors.Is(gotErr, errRPC) {
				t.Fatalf("trial %d: missing rpc error (got=%v)", trial, gotErr)
			}
		}

		switch {
		case hMode == httpDrainClean && rMode == rpcEOF && !externalCancel:
			if gotErr != nil {
				t.Fatalf("trial %d: clean EOF drain returned %v", trial, gotErr)
			}
			seenCleanEOF++
		case hMode == httpDrainErr:
			seenHTTPDrainErr++
		case hMode == httpEarlyErr:
			seenHTTPEarlyErr++
		case hMode == httpEarlyNil:
			seenHTTPEarlyNil++
		}
		if errors.Is(gotErr, errRPC) {
			seenRPCErr++
		}
		if errors.Is(gotErr, errHTTP) && errors.Is(gotErr, errRPC) {
			seenConcurrentBoth++
		}
	}

	for name, count := range map[string]int{
		"clean_eof":       seenCleanEOF,
		"http_drain_err":  seenHTTPDrainErr,
		"http_early_err":  seenHTTPEarlyErr,
		"http_early_nil":  seenHTTPEarlyNil,
		"rpc_err":         seenRPCErr,
		"external_cancel": seenExternalCancel,
		"concurrent_both": seenConcurrentBoth,
	} {
		if count < 5 {
			t.Fatalf("anti-vacuity gate failed: %s exercised only %d times (want >= 5)", name, count)
		}
	}
}
