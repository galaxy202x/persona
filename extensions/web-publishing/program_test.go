package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPublishingSchema(t *testing.T) {
	var parsed struct {
		Contributes struct {
			Tools []wire.MCPToolItem `json:"mcp_tools"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &parsed); err != nil || len(parsed.Contributes.Tools) != 3 {
		t.Fatal("invalid manifest", err)
	}
	tool := parsed.Contributes.Tools[0]
	if len(tool.Description) > 2000 {
		t.Fatalf("web_publish description grew too large (%d bytes)", len(tool.Description))
	}
	for _, want := range []string{
		"window.persona.storage",
		"ready",
		"mode",
		"signIn()",
		"get(",
		"set(",
		"delete(",
		"list(",
		"'mine'",
		"'public-read'",
		"localStorage",
		"IndexedDB",
		"persona-login-badge",
		"URL params",
		"Service Workers",
		"relative",
		"state_list",
		"state_get",
		"state_set",
		"state_delete",
		"'guest-append'",
		"append('guest-append',",
		"canAppend",
		"guest_append",
		"VALUE_TOO_LARGE",
		"RATE_LIMITED",
		"retryAfter",
		"QUOTA_EXCEEDED",
		"GUEST_APPEND_DISABLED",
	} {
		if !strings.Contains(tool.Description, want) {
			t.Errorf("web_publish description missing %q", want)
		}
	}

	var schema map[string]any
	if err := json.Unmarshal([]byte(tool.InputSchema), &schema); err != nil {
		t.Fatalf("unmarshal input schema: %v", err)
	}
	props, _ := schema["properties"].(map[string]any)
	for name, rawProp := range props {
		p, _ := rawProp.(map[string]any)
		if _, ok := p["type"]; !ok {
			t.Errorf("web_publish schema property %q missing type", name)
		}
		if rawEnum, hasEnum := p["enum"]; hasEnum {
			vals, ok := rawEnum.([]any)
			if !ok || len(vals) == 0 {
				t.Errorf("web_publish schema property %q has empty enum", name)
			}
			for _, v := range vals {
				if s, ok := v.(string); ok && s == "" {
					t.Errorf("web_publish schema property %q enum contains empty string", name)
				}
			}
		}
	}
}

func TestStrictToolPreparation(test *testing.T) {
	tooDeep := strings.Repeat(`{"a":`, maxJSONDepth+2) + `1` + strings.Repeat(`}`, maxJSONDepth+2)
	oversizedValue := `{"action":"state_set","scope":"mine","key":"k","value":"` + strings.Repeat("v", maxStateValueBytes+16) + `"}`
	oversizedReview := `{"id":"` + strings.Repeat("r", maxReviewArgsBytes) + `"}`
	longKey := strings.Repeat("k", maxStateKeyBytes+1)
	longID := strings.Repeat("x", maxIdentifierBytes+1)

	for _, invalid := range []struct {
		name wire.MCPToolName
		args string
	}{
		{publish, `{"html":"a","auto_approve":true}`},
		{publish, `{"action":"state_get","confirm_auto":true}`},
		{publish, `{"action":"guest_append","guest_append":"on"}`},
		{publish, `{"html":"a","source_path":"site"}`},
		{publish, `{"html":"a","suggested_expiry_days":2}`},
		{publish, `{"action":"list","suggested_expiry_days":99}`},
		{publish, `{"action":"list"} {}`},
		{publish, `null`},
		{publish, `[]`},
		{publish, `{"action":"drop_all"}`},
		{publish, `{"action":"   "}`},
		{publish, `{"action":"PUBLISH","html":"<p>x</p>"}`},
		{publish, `{"ACTION":"list"}`},
		{publish, `{"Action":"list"}`},
		{publish, `{"action":"list","action":"publish","html":"<p>x</p>"}`},
		{publish, `{"action":"guest_append","enabled":false,"enabled":true}`},
		{publish, `{"html":"<p>x</p>","network_level":"unrestricted"}`},
		{publish, `{"html":"<p>x</p>","downloads_policy":"always"}`},
		{publish, `{"action":"state_get","scope":"admin"}`},
		{publish, `{"action":"state_set","scope":"guest-append","key":"k","value":1}`},
		{publish, `{"action":"state_set","if_match":-1}`},
		{publish, `{"action":"state_list","limit":0}`},
		{publish, `{"action":"state_list","limit":-5}`},
		{publish, `{"action":"state_list","limit":101}`},
		{publish, `{"action":"state_get","key":""}`},
		{publish, `{"action":"state_get","key":"../secret"}`},
		{publish, `{"action":"state_get","key":"bad key"}`},
		{publish, `{"action":"state_get","key":"` + longKey + `"}`},
		{publish, `{"action":"state_list","prefix":"../secret"}`},
		{publish, `{"action":"state_list","prefix":"bad prefix"}`},
		{publish, `{"action":"state_list","prefix":"` + longKey + `"}`},
		{publish, oversizedValue},
		{publish, `{"action":"state_set","scope":"mine","key":"k","value":{"dup":1,"dup":2}}`},
		{publish, `{"action":"state_set","scope":"mine","key":"k","value":` + tooDeep + `}`},
		{publish, `{"from_view":{"id":"view_1","version":0}}`},
		{publish, `{"from_view":{"id":"view_1","version":-1}}`},
		{publish, `{"from_view":{"id":"   ","version":1}}`},
		{publish, `{"from_view":{"id":"view_1"}}`},
		{publish, `{"from_view":{"version":1}}`},
		{publish, `{"from_view":{"ID":"view_1","version":1}}`},
		{publish, `{"from_view":{"id":"view_1","id":"view_2","version":1}}`},
		{publish, `{"from_view":{"id":"view_\u00001","version":1}}`},
		{publish, `{"html":"<p>x</p>","target_artifact_id":"art_\u202e1"}`},
		{publish, `{"action":"withdraw","draft_id":"dr_\n1"}`},
		{publish, `{"source_path":"site/\u0000index.html"}`},
		{publish, `{"action":"state_list","cursor":"cur\u007f1"}`},
		{comments, `{"id":" "}`},
		{comments, `{"id":"rev","unknown":true}`},
		{comments, `null`},
		{comments, `{"ID":"rev"}`},
		{comments, `{"id":"rev_a","id":"rev_b"}`},
		{comments, `{"id":"rev","include_comments":true,"include_comments":false}`},
		{comments, `{"id":"rev\n1"}`},
		{comments, `{"id":"rev\u202e1"}`},
		{comments, `{"id":"rev","section_key":"sec\u007f1"}`},
		{comments, `{"id":"` + longID + `"}`},
		{comments, oversizedReview},
		{shares, `{"unknown":true}`},
		{shares, `null`},
		{shares, `[]`},
		{shares, `{"Source_Machine":"m1"}`},
		{shares, `{"source_machine":"m1","source_machine":"m2"}`},
		{shares, `{"source_machine":"m\u00001"}`},
		{shares, `{"source_session":"s\u202e1"}`},
		{shares, `{"source_machine":"` + longID + `"}`},
	} {
		if _, err := prepare(wire.MCPToolCallParams{Contribution: invalid.name, Args: wire.MCPToolArguments(invalid.args)}); err == nil {
			test.Errorf("%s accepted %s", invalid.name, invalid.args)
		}
	}
	for args, want := range map[string]publishPlan{
		`{"html":"<p>private</p>"}`: {Action: "publish"},
		`{"action":"publish","enabled":null,"from_view":{},"suggested_expiry_days":null}`:                                   {Action: "publish"},
		`{"action":"publish","from_view":{"id":"view_1","version":2},"network_level":"standard","downloads_policy":"deny"}`: {Action: "publish"},
		`{"action":"list","enabled":null,"suggested_expiry_days":null}`:                                                     {Action: "list"},
		`{"action":"withdraw"}`:  {Action: "withdraw"},
		`{"action":"unpublish"}`: {Action: "unpublish"},
		`{"action":"state_list","target_artifact_id":"art","scope":"mine","prefix":"items/","limit":25,"include_values":true}`: {Action: "state_list"},
		`{"action":"state_get","target_artifact_id":"art","scope":"guest-append","key":"items/a:1_b-2.json"}`:                  {Action: "state_get"},
		`{"action":"state_set","target_artifact_id":"art","scope":"mine","key":"flag","value":null,"if_match":0}`:              {Action: "state_set"},
		`{"action":"state_set","target_artifact_id":"art","scope":"public-read","key":"cfg","value":{"CustomCase":{"K":1}}}`:   {Action: "state_set"},
		`{"action":"state_delete","target_artifact_id":"art","scope":"guest-append","key":"entry-1","if_match":3}`:             {Action: "state_delete"},
		`{"action":"guest_append"}`:                 {Action: "guest_append"},
		`{"action":"guest_append","enabled":false}`: {Action: "guest_append", GuestAppend: "off"},
		`{"action":"guest_append","enabled":true}`:  {Action: "guest_append", GuestAppend: "on"},
	} {
		got, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(args)})
		if err != nil || got != want {
			test.Errorf("%s: got %+v, %v", args, got, err)
		}
	}

	if got, err := prepare(wire.MCPToolCallParams{Contribution: shares, Args: wire.MCPToolArguments(`{"source_machine":" mac-1 ","source_session":" sess-9 ","include_revoked":true}`)}); err != nil {
		test.Fatalf("shares valid: %v", err)
	} else if raw, err := json.Marshal(got); err != nil || string(raw) != `{"source_machine":"mac-1","source_session":"sess-9","include_revoked":true}` {
		test.Fatalf("shares encoded = %s, err=%v", raw, err)
	}

	if got, err := prepare(wire.MCPToolCallParams{Contribution: comments, Args: wire.MCPToolArguments(`{"id":" rev_1 ","section_key":" sec-api "}`)}); err != nil {
		test.Fatalf("comments valid: %v", err)
	} else if raw, err := json.Marshal(got); err != nil || string(raw) != `{"id":"rev_1","section_key":"sec-api","include_comments":true}` {
		test.Fatalf("comments encoded = %s, err=%v", raw, err)
	}
}

func TestCallRespectsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := call(ctx, wire.MCPToolCallParams{
		Contribution: publish,
		Args:         wire.MCPToolArguments(`{"action":"list"}`),
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("call on canceled ctx = %v, want context.Canceled", err)
	}
}

func TestRenderBodyLimits(t *testing.T) {
	oversized := `{"reviews":[{"title":"` + strings.Repeat("a", maxRenderBodyBytes+1024) + `"}]}`
	oversizedTrailing := `{"reviews":[]}` + strings.Repeat(" ", maxRenderBodyBytes+1024)
	deepNested := `{"reviews":[],"extra":` + strings.Repeat(`[`, maxJSONDepth+2) + `1` + strings.Repeat(`]`, maxJSONDepth+2) + `}`
	additiveHubPayload := `{
		"review":{"id":"r1","title":"t","future_field":true},
		"comments":[{"id":"c1","section_key":"sec-1","author_name":"Alice","body":"hi","resolved_by":"owner","resolved_at":"2026-12-27T00:00:00Z"}],
		"events":[{"id":"e1","comment_id":"c1","actor_role":"owner","actor_name":"Owner","event_kind":"reply"}]
	}`

	for _, tc := range []struct {
		name      string
		method    string
		path      string
		body      string
		nilBody   bool
		cancelCtx bool
		wantCode  int
		wantAllow string
	}{
		{name: "shares valid", method: http.MethodPost, path: "/shares", body: `{"reviews":[]}`, wantCode: http.StatusOK},
		{name: "shares bad json", method: http.MethodPost, path: "/shares", body: `{`, wantCode: http.StatusBadRequest},
		{name: "shares null", method: http.MethodPost, path: "/shares", body: `null`, wantCode: http.StatusBadRequest},
		{name: "shares array", method: http.MethodPost, path: "/shares", body: `[]`, wantCode: http.StatusBadRequest},
		{name: "shares trailing object", method: http.MethodPost, path: "/shares", body: `{"reviews":[]} {"reviews":[]}`, wantCode: http.StatusBadRequest},
		{name: "shares duplicate key", method: http.MethodPost, path: "/shares", body: `{"reviews":[],"reviews":[]}`, wantCode: http.StatusBadRequest},
		{name: "shares deep nesting", method: http.MethodPost, path: "/shares", body: deepNested, wantCode: http.StatusBadRequest},
		{name: "shares oversized", method: http.MethodPost, path: "/shares", body: oversized, wantCode: http.StatusRequestEntityTooLarge},
		{name: "shares oversized trailing", method: http.MethodPost, path: "/shares", body: oversizedTrailing, wantCode: http.StatusRequestEntityTooLarge},
		{name: "shares nil body", method: http.MethodPost, path: "/shares", nilBody: true, wantCode: http.StatusBadRequest},
		{name: "shares get refused", method: http.MethodGet, path: "/shares", body: `{"reviews":[]}`, wantCode: http.StatusMethodNotAllowed, wantAllow: http.MethodPost},
		{name: "shares delete refused", method: http.MethodDelete, path: "/shares", body: `{"reviews":[]}`, wantCode: http.StatusMethodNotAllowed, wantAllow: http.MethodPost},
		{name: "shares canceled context", method: http.MethodPost, path: "/shares", body: `{"reviews":[]}`, cancelCtx: true, wantCode: http.StatusRequestTimeout},
		{name: "comments valid", method: http.MethodPost, path: "/comments", body: `{"review":{"id":"r1","title":"t"}}`, wantCode: http.StatusOK},
		{name: "comments additive hub fields", method: http.MethodPost, path: "/comments", body: additiveHubPayload, wantCode: http.StatusOK},
		{name: "comments bad json", method: http.MethodPost, path: "/comments", body: `{`, wantCode: http.StatusBadRequest},
		{name: "comments null", method: http.MethodPost, path: "/comments", body: `null`, wantCode: http.StatusBadRequest},
		{name: "comments duplicate section_titles", method: http.MethodPost, path: "/comments", body: `{"review":{"id":"r1","title":"t"},"section_titles":{"s":"a","s":"b"}}`, wantCode: http.StatusBadRequest},
		{name: "comments oversized", method: http.MethodPost, path: "/comments", body: oversized, wantCode: http.StatusRequestEntityTooLarge},
		{name: "summary valid", method: http.MethodPost, path: "/summary", body: `{"review":{"id":"r1","title":"t"}}`, wantCode: http.StatusOK},
		{name: "summary oversized", method: http.MethodPost, path: "/summary", body: oversized, wantCode: http.StatusRequestEntityTooLarge},
		{name: "summary put refused", method: http.MethodPut, path: "/summary", body: `{"review":{"id":"r1","title":"t"}}`, wantCode: http.StatusMethodNotAllowed, wantAllow: http.MethodPost},
		{name: "unknown path", method: http.MethodPost, path: "/unknown", body: `{}`, wantCode: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var req *http.Request
			if tc.nilBody {
				req = httptest.NewRequest(tc.method, tc.path, nil)
				req.Body = nil
			} else {
				req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			}
			if tc.cancelCtx {
				ctx, cancel := context.WithCancel(req.Context())
				cancel()
				req = req.WithContext(ctx)
			}
			rec := httptest.NewRecorder()
			render(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("%s %s: status = %d, want %d", tc.method, tc.path, rec.Code, tc.wantCode)
			}
			if tc.wantAllow != "" && rec.Header().Get("Allow") != tc.wantAllow {
				t.Fatalf("%s %s: Allow = %q, want %q", tc.method, tc.path, rec.Header().Get("Allow"), tc.wantAllow)
			}
			if tc.wantCode == http.StatusOK {
				var rendered string
				if err := json.Unmarshal(rec.Body.Bytes(), &rendered); err != nil {
					t.Fatalf("decode rendered JSON string: %v (body=%q)", err, rec.Body.String())
				}
			}
		})
	}

	rec := httptest.NewRecorder()
	render(rec, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("nil req: status = %d, want 400", rec.Code)
	}
}

func shortTempSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wp")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestRunStaleSocketRecoveryAndNonSocketRefusal(t *testing.T) {
	t.Run("recovers stale unix socket", func(t *testing.T) {
		sock := filepath.Join(shortTempSocketDir(t), "ext.sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatalf("listen stale socket: %v", err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		if err := ln.Close(); err != nil {
			t.Fatalf("close stale listener: %v", err)
		}

		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		done := make(chan error, 1)
		go func() {
			defer outW.Close()
			done <- run(t.Context(), inR, outW, sock, Program())
		}()

		client := &http.Client{
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", sock)
				},
			},
		}
		t.Cleanup(client.CloseIdleConnections)

		// Wait for listener readiness by completing an RPC initialize handshake (socket is bound before ext.Serve).
		if _, err := io.WriteString(inW, `{"id":"1","method":"initialize","params":{"protocol":1}}`+"\n"); err != nil {
			t.Fatalf("write initialize: %v", err)
		}
		if _, err := bufio.NewReader(outR).ReadBytes('\n'); err != nil {
			t.Fatalf("read initialize reply: %v", err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://ext/shares", strings.NewReader(`{"reviews":[]}`))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST /shares over recovered socket: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "count: 0") {
			t.Fatalf("POST /shares = %d %q", resp.StatusCode, body)
		}

		if err := inW.Close(); err != nil {
			t.Fatalf("close stdin: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatalf("run returned error: %v", err)
		}
	})

	t.Run("refuses regular file without deleting it", func(t *testing.T) {
		dir := shortTempSocketDir(t)
		regular := filepath.Join(dir, "not-a-socket")
		const marker = "keep-me"
		if err := os.WriteFile(regular, []byte(marker), 0o600); err != nil {
			t.Fatalf("write regular file: %v", err)
		}
		if err := run(t.Context(), strings.NewReader(""), io.Discard, regular, Program()); err == nil {
			t.Fatal("run succeeded on regular file path")
		}
		got, err := os.ReadFile(regular)
		if err != nil || string(got) != marker {
			t.Fatalf("regular file was altered or removed: data=%q err=%v", got, err)
		}
	})

	t.Run("refuses symlink without touching target", func(t *testing.T) {
		dir := shortTempSocketDir(t)
		target := filepath.Join(dir, "target.txt")
		link := filepath.Join(dir, "sock-link")
		if err := os.WriteFile(target, []byte("intact"), 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if err := run(t.Context(), strings.NewReader(""), io.Discard, link, Program()); err == nil {
			t.Fatal("run succeeded on symlink path")
		}
		if _, err := os.Lstat(link); err != nil {
			t.Fatalf("symlink was removed: %v", err)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "intact" {
			t.Fatalf("symlink target altered: data=%q err=%v", got, err)
		}
	})

	t.Run("fails fast on canceled context without touching socket", func(t *testing.T) {
		dir := shortTempSocketDir(t)
		sock := filepath.Join(dir, "untouched.sock")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := run(ctx, strings.NewReader(""), io.Discard, sock, Program())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run(canceled) = %v, want context.Canceled", err)
		}
		if _, statErr := os.Lstat(sock); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("socket path touched on canceled ctx: %v", statErr)
		}
	})
}

func TestRunPreservesParentContextDuringHTTPDrain(t *testing.T) {
	sock := filepath.Join(shortTempSocketDir(t), "drain.sock")
	reqEntered := make(chan struct{})
	releaseReq := make(chan struct{})
	base := Program()
	base.HTTP = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(reqEntered)
		<-releaseReq
		render(w, r)
	})

	parentCtx, parentCancel := context.WithCancel(t.Context())
	defer parentCancel()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	runDone := make(chan error, 1)
	go func() {
		defer outW.Close()
		runDone <- run(parentCtx, inR, outW, sock, base)
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	}
	t.Cleanup(client.CloseIdleConnections)

	// Wait until ext.Serve is active (socket is already bound before ext.Serve starts).
	if _, err := io.WriteString(inW, `{"id":"1","method":"initialize","params":{"protocol":1}}`+"\n"); err != nil {
		t.Fatalf("write initialize: %v", err)
	}
	if _, err := bufio.NewReader(outR).ReadBytes('\n'); err != nil {
		t.Fatalf("read initialize reply: %v", err)
	}

	httpResp := make(chan int, 1)
	httpErrCh := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://ext/shares", strings.NewReader(`{"reviews":[]}`))
		if err != nil {
			httpErrCh <- err
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			httpErrCh <- err
			return
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		httpResp <- resp.StatusCode
	}()

	<-reqEntered
	// Closing stdin triggers graceful shutdown drain; parentCtx (signal context) must stay active.
	if err := inW.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	if parentCtx.Err() != nil {
		t.Fatalf("parent signal context was canceled during HTTP drain: %v", parentCtx.Err())
	}

	close(releaseReq)
	select {
	case err := <-httpErrCh:
		t.Fatalf("in-flight HTTP request failed during drain: %v", err)
	case code := <-httpResp:
		if code != http.StatusOK {
			t.Fatalf("in-flight HTTP status = %d, want 200", code)
		}
	}
	if err := <-runDone; err != nil {
		t.Fatalf("run returned error after graceful drain: %v", err)
	}
}

func TestCoordinateRunSeededProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x77656270, 0x7075626c))
	errHTTPBoom := errors.New("http failed")
	errRPCBoom := errors.New("rpc failed")

	var (
		seenRPCEOF            int
		seenRPCError          int
		seenHTTPError         int
		seenBothErrors        int
		seenParentCancel      int
		seenRPCBlockedOnExit  int
		seenCancelInvocations int
		seenHTTPDrained       int
	)

	const iterations = 120
	for i := range iterations {
		mode := i % 6
		if i >= 6 {
			mode = rng.IntN(6)
		}

		parentCtx, parentCancel := context.WithCancel(t.Context())
		runCtx, rawCancel := context.WithCancel(parentCtx)
		var cancelCalls atomic.Int32
		cancel := func() {
			cancelCalls.Add(1)
			rawCancel()
		}

		var httpDrained atomic.Bool
		releaseBlockedRPC := make(chan struct{})
		rpcExited := make(chan struct{})

		var (
			serveHTTP func() error
			serveRPC  func(context.Context) error
		)

		switch mode {
		case 0: // Normal stdin EOF -> HTTP drains cleanly, parentCtx stays intact.
			seenRPCEOF++
			serveHTTP = func() error {
				<-runCtx.Done()
				httpDrained.Store(true)
				return nil
			}
			serveRPC = func(context.Context) error {
				defer close(rpcExited)
				return io.EOF
			}
		case 1: // Non-EOF RPC error -> error preserved, HTTP drains.
			seenRPCError++
			serveHTTP = func() error {
				<-runCtx.Done()
				httpDrained.Store(true)
				return nil
			}
			serveRPC = func(context.Context) error {
				defer close(rpcExited)
				return errRPCBoom
			}
		case 2: // HTTP fails immediately -> cancels runCtx, propagates HTTP error.
			seenHTTPError++
			serveHTTP = func() error {
				httpDrained.Store(true)
				return errHTTPBoom
			}
			serveRPC = func(ctx context.Context) error {
				defer close(rpcExited)
				<-ctx.Done()
				return io.EOF
			}
		case 3: // Both RPC and HTTP return distinct non-EOF errors -> both preserved.
			seenBothErrors++
			rpcReady := make(chan struct{})
			serveHTTP = func() error {
				<-rpcReady
				httpDrained.Store(true)
				return errHTTPBoom
			}
			serveRPC = func(context.Context) error {
				defer close(rpcExited)
				close(rpcReady)
				return errRPCBoom
			}
		case 4: // Parent cancel (signal) -> HTTP drains cleanly, returns nil.
			seenParentCancel++
			started := make(chan struct{})
			var once sync.Once
			serveHTTP = func() error {
				once.Do(func() { close(started) })
				<-runCtx.Done()
				httpDrained.Store(true)
				return nil
			}
			serveRPC = func(ctx context.Context) error {
				defer close(rpcExited)
				<-ctx.Done()
				return io.EOF
			}
			go func() {
				<-started
				parentCancel()
			}()
		case 5: // RPC remains blocked on stdin after HTTP stops -> coordinateRun must not deadlock.
			seenRPCBlockedOnExit++
			serveHTTP = func() error {
				httpDrained.Store(true)
				return errHTTPBoom
			}
			serveRPC = func(context.Context) error {
				defer close(rpcExited)
				<-releaseBlockedRPC
				return io.EOF
			}
		}

		gotErr := coordinateRun(runCtx, cancel, serveHTTP, serveRPC)

		if cancelCalls.Load() == 0 {
			t.Fatalf("iter %d (mode %d): cancel was never invoked", i, mode)
		}
		seenCancelInvocations++
		if !httpDrained.Load() {
			t.Fatalf("iter %d (mode %d): returned before HTTP finished draining", i, mode)
		}
		seenHTTPDrained++

		switch mode {
		case 0:
			if gotErr != nil {
				t.Fatalf("iter %d (rpc EOF): got %v, want nil", i, gotErr)
			}
			if parentCtx.Err() != nil {
				t.Fatalf("iter %d (rpc EOF): parentCtx canceled unexpectedly", i)
			}
		case 1:
			if !errors.Is(gotErr, errRPCBoom) {
				t.Fatalf("iter %d (rpc error): got %v, want %v", i, gotErr, errRPCBoom)
			}
		case 2:
			if !errors.Is(gotErr, errHTTPBoom) {
				t.Fatalf("iter %d (http error): got %v, want %v", i, gotErr, errHTTPBoom)
			}
		case 3:
			if !errors.Is(gotErr, errHTTPBoom) || !errors.Is(gotErr, errRPCBoom) {
				t.Fatalf("iter %d (both errors): got %v, want both %v and %v", i, gotErr, errRPCBoom, errHTTPBoom)
			}
		case 4:
			if gotErr != nil {
				t.Fatalf("iter %d (parent cancel): got %v, want nil", i, gotErr)
			}
		case 5:
			if !errors.Is(gotErr, errHTTPBoom) {
				t.Fatalf("iter %d (rpc blocked): got %v, want %v", i, gotErr, errHTTPBoom)
			}
		}

		close(releaseBlockedRPC)
		parentCancel()
		<-rpcExited
	}

	// Anti-vacuity gates: every interleaving class and invariant must execute.
	for name, count := range map[string]int{
		"rpcEOF":            seenRPCEOF,
		"rpcError":          seenRPCError,
		"httpError":         seenHTTPError,
		"bothErrors":        seenBothErrors,
		"parentCancel":      seenParentCancel,
		"rpcBlockedOnExit":  seenRPCBlockedOnExit,
		"cancelInvocations": seenCancelInvocations,
		"httpDrained":       seenHTTPDrained,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: %s count = 0", name)
		}
	}
	if seenCancelInvocations != iterations || seenHTTPDrained != iterations {
		t.Fatalf("anti-vacuity failure: cancel=%d drained=%d, want %d", seenCancelInvocations, seenHTTPDrained, iterations)
	}
}
