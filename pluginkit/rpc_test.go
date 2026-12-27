package pluginkit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

type wireFrame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Event  string          `json:"event,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// rpcHarness runs Serve over in-memory pipes so tests exercise the real JSON-lines protocol.
type rpcHarness struct {
	t         *testing.T
	cancel    context.CancelFunc
	inW       *io.PipeWriter
	wmu       sync.Mutex
	serveDone chan struct{}
	serveErr  error

	mu      sync.Mutex
	pending map[string]chan wireFrame
	nextID  atomic.Int64

	events    chan wireFrame
	onHubCall func(method string, params json.RawMessage) (any, *Error)
}

func startRPCHarness(t *testing.T, p Plugin, onHubCall func(method string, params json.RawMessage) (any, *Error)) *rpcHarness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	h := &rpcHarness{
		t:         t,
		cancel:    cancel,
		inW:       inW,
		serveDone: make(chan struct{}),
		pending:   make(map[string]chan wireFrame),
		events:    make(chan wireFrame, 128),
		onHubCall: onHubCall,
	}

	go func() {
		h.serveErr = Serve(ctx, inR, outW, p)
		_ = outW.Close()
		close(h.serveDone)
	}()

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var f wireFrame
			if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
				continue
			}
			switch {
			case f.Method != "":
				// Reverse RPC from the plugin to the hub.
				go func(req wireFrame) {
					resp := wireFrame{ID: req.ID}
					if h.onHubCall == nil {
						resp.Error = &Error{Code: CodeUnknownMethod, Message: "unhandled hub call " + req.Method}
					} else {
						res, werr := h.onHubCall(req.Method, req.Params)
						if werr != nil {
							resp.Error = werr
						} else {
							raw, err := json.Marshal(res)
							if err != nil {
								resp.Error = &Error{Message: err.Error()}
							} else {
								resp.Result = raw
							}
						}
					}
					_ = h.sendFrame(resp)
				}(f)
			case f.Event != "":
				h.events <- f
			case f.ID != "":
				h.mu.Lock()
				ch := h.pending[f.ID]
				delete(h.pending, f.ID)
				h.mu.Unlock()
				if ch != nil {
					ch <- f
				}
			}
		}
	}()

	t.Cleanup(func() {
		_ = inW.Close()
		cancel()
		select {
		case <-h.serveDone:
		case <-time.After(3 * time.Second):
			t.Errorf("Serve did not exit on cleanup")
		}
		select {
		case <-readerDone:
		case <-time.After(3 * time.Second):
			t.Errorf("harness reader did not exit on cleanup")
		}
	})

	return h
}

func (h *rpcHarness) sendFrame(f wireFrame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	h.wmu.Lock()
	defer h.wmu.Unlock()
	_, err = h.inW.Write(b)
	return err
}

func (h *rpcHarness) call(method string, params any) wireFrame {
	h.t.Helper()
	id := fmt.Sprintf("req-%d", h.nextID.Add(1))
	ch := make(chan wireFrame, 1)
	h.mu.Lock()
	h.pending[id] = ch
	h.mu.Unlock()

	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			h.t.Fatalf("marshal %s params: %v", method, err)
		}
		raw = b
	}
	if err := h.sendFrame(wireFrame{ID: id, Method: method, Params: raw}); err != nil {
		h.t.Fatalf("send %s: %v", method, err)
	}
	select {
	case resp := <-ch:
		return resp
	case <-time.After(5 * time.Second):
		h.t.Fatalf("timed out waiting for reply to %s (%s)", method, id)
		return wireFrame{}
	}
}

func (h *rpcHarness) nextEvent() wireFrame {
	h.t.Helper()
	select {
	case ev := <-h.events:
		return ev
	case <-time.After(3 * time.Second):
		h.t.Fatal("timed out waiting for plugin event")
		return wireFrame{}
	}
}

func (h *rpcHarness) closeAndWait() error {
	_ = h.inW.Close()
	select {
	case <-h.serveDone:
		return h.serveErr
	case <-time.After(3 * time.Second):
		h.t.Fatal("timed out waiting for Serve to return")
		return nil
	}
}

func TestErrorAndWireError(t *testing.T) {
	cases := []struct {
		name     string
		err      *Error
		wantMsg  string
		wantCode string
	}{
		{
			name:     "coded via Errorf",
			err:      Errorf(CodeUnsupported, "gateway %s not supported (%d)", "gw-1", 404).(*Error),
			wantMsg:  "gateway gw-1 not supported (404)",
			wantCode: CodeUnsupported,
		},
		{
			name:     "empty code",
			err:      &Error{Message: "plain failure"},
			wantMsg:  "plain failure",
			wantCode: "",
		},
		{
			name:     "no contribution",
			err:      Errorf(CodeNoContribution, "missing %s", "alpha").(*Error),
			wantMsg:  "missing alpha",
			wantCode: CodeNoContribution,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.wantMsg {
				t.Errorf("Error() = %q, want %q", got, tc.wantMsg)
			}
			code, data := tc.err.WireError()
			if code != tc.wantCode || data != nil {
				t.Errorf("WireError() = (%q, %v), want (%q, nil)", code, data, tc.wantCode)
			}
			// Must satisfy ext.Coded so the SDK preserves the error code on the wire.
			var coded ext.Coded = tc.err
			if c, _ := coded.WireError(); c != tc.wantCode {
				t.Errorf("ext.Coded.WireError() = %q, want %q", c, tc.wantCode)
			}
		})
	}
}

func TestInitParamsHubCan(t *testing.T) {
	cases := []struct {
		name string
		caps []string
		ask  string
		want bool
	}{
		{name: "nil capabilities", caps: nil, ask: HubInboxGroup, want: false},
		{name: "empty capabilities", caps: []string{}, ask: HubInboxGroup, want: false},
		{name: "exact match", caps: []string{"other", HubInboxGroup}, ask: HubInboxGroup, want: true},
		{name: "missing capability", caps: []string{"other"}, ask: HubInboxGroup, want: false},
		{name: "case sensitive", caps: []string{"INBOX_GROUP"}, ask: HubInboxGroup, want: false},
		{name: "empty query", caps: []string{HubInboxGroup}, ask: "", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var p InitParams
			p.Hub.Capabilities = tc.caps
			if got := p.HubCan(tc.ask); got != tc.want {
				t.Errorf("HubCan(%q) = %v, want %v", tc.ask, got, tc.want)
			}
		})
	}
}

func TestContribution(t *testing.T) {
	cases := []struct {
		name   string
		params string
		want   string
	}{
		{name: "plain", params: `{"contribution":"github"}`, want: "github"},
		{name: "trimmed whitespace", params: `{"contribution":"  mail\t\n"}`, want: "mail"},
		{name: "missing field", params: `{"other":"x"}`, want: ""},
		{name: "empty object", params: `{}`, want: ""},
		{name: "null", params: `null`, want: ""},
		{name: "empty input", params: ``, want: ""},
		{name: "malformed json", params: `{broken`, want: ""},
		{name: "non-string contribution", params: `{"contribution":123}`, want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Contribution(json.RawMessage(tc.params)); got != tc.want {
				t.Errorf("Contribution(%q) = %q, want %q", tc.params, got, tc.want)
			}
		})
	}
}

func TestServeLifecycleAndDispatch(t *testing.T) {
	var gotInit InitParams
	var initCalls atomic.Int32

	manifest := json.RawMessage(`{"manifest_version":1,"id":"demo","version":"1.2.3","tags":["dev"],"icon":"icon.svg"}`)
	h := startRPCHarness(t, Plugin{
		ID:          "demo",
		Version:     "1.2.3",
		Manifest:    manifest,
		Contributes: map[string]any{"connectors": []string{"main"}},
		Init: func(p InitParams, _ *Hub) error {
			initCalls.Add(1)
			gotInit = p
			return nil
		},
		Handlers: map[string]Handler{
			"quota.query": func(_ context.Context, _ *Hub, params json.RawMessage) (any, error) {
				return map[string]any{"echo": json.RawMessage(params)}, nil
			},
			"connector.inbox.collect": func(_ context.Context, _ *Hub, params json.RawMessage) (any, error) {
				return map[string]string{"contribution": Contribution(params)}, nil
			},
			"connector.fail_coded": func(_ context.Context, _ *Hub, _ json.RawMessage) (any, error) {
				return nil, Errorf(CodeNoContribution, "unknown connector %s", "ghost")
			},
			"connector.fail_plain": func(_ context.Context, _ *Hub, _ json.RawMessage) (any, error) {
				return nil, errors.New("boom")
			},
			"nilns.noop": nil,
			"bare": func(_ context.Context, _ *Hub, _ json.RawMessage) (any, error) {
				return "unreachable", nil
			},
		},
	}, nil)

	// 1. manifest works before initialize and strips source-only tags/icon.
	mresp := h.call("manifest", nil)
	if mresp.Error != nil {
		t.Fatalf("manifest error: %+v", mresp.Error)
	}
	var mfields map[string]any
	if err := json.Unmarshal(mresp.Result, &mfields); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if mfields["id"] != "demo" || mfields["tags"] != nil || mfields["icon"] != nil {
		t.Fatalf("unexpected manifest payload: %s", mresp.Result)
	}

	// 2. Calling ping or a business method before initialize fails with not_initialized.
	for _, method := range []string{"ping", "quota.query"} {
		resp := h.call(method, map[string]any{})
		if resp.Error == nil || resp.Error.Code != CodeNotInitialized {
			t.Fatalf("%s before initialize: got %+v, want code %s", method, resp, CodeNotInitialized)
		}
	}

	// 3. Wrong protocol version fails with wrong_protocol.
	wrong := h.call("initialize", map[string]any{"protocol": Protocol + 99})
	if wrong.Error == nil || wrong.Error.Code != CodeWrongProtocol {
		t.Fatalf("wrong protocol: got %+v, want code %s", wrong, CodeWrongProtocol)
	}

	// 4. Valid initialize using new "extension" key populates InitParams.Plugin via in.Info().
	initResp := h.call("initialize", map[string]any{
		"protocol": Protocol,
		"hub": map[string]any{
			"build":            4200,
			"extension_points": map[string]int{"quota": 1},
			"role":             "center",
			"capabilities":     []string{HubInboxGroup},
		},
		"extension": map[string]any{
			"id":       "demo",
			"version":  "1.2.3",
			"dir":      "/opt/demo",
			"data_dir": "/var/lib/demo",
		},
		"config":  map[string]any{"flag": true},
		"secrets": map[string]string{"token": "redacted-placeholder"},
		"granted": map[string]any{"network": []string{"gateway.example.com"}, "launcher_keys": true},
		"active":  map[string][]string{"connectors": {"main"}},
	})
	if initResp.Error != nil {
		t.Fatalf("initialize error: %+v", initResp.Error)
	}
	if initCalls.Load() != 1 {
		t.Fatalf("Init called %d times, want 1", initCalls.Load())
	}
	if gotInit.Protocol != Protocol ||
		gotInit.Hub.Build != 4200 ||
		gotInit.Hub.Role != "center" ||
		!gotInit.HubCan(HubInboxGroup) ||
		gotInit.Plugin.ID != "demo" ||
		gotInit.Plugin.Version != "1.2.3" ||
		gotInit.Plugin.Dir != "/opt/demo" ||
		gotInit.Plugin.DataDir != "/var/lib/demo" ||
		gotInit.Secrets["token"] != "redacted-placeholder" ||
		len(gotInit.Active["connectors"]) != 1 || gotInit.Active["connectors"][0] != "main" {
		t.Fatalf("unexpected InitParams: %+v", gotInit)
	}
	var initResult struct {
		Protocol    int                        `json:"protocol"`
		ID          string                     `json:"id"`
		Version     string                     `json:"version"`
		Contributes map[string]json.RawMessage `json:"contributes"`
	}
	if err := json.Unmarshal(initResp.Result, &initResult); err != nil {
		t.Fatalf("unmarshal initialize result: %v", err)
	}
	if initResult.Protocol != Protocol || initResult.ID != "demo" || initResult.Version != "1.2.3" || string(initResult.Contributes["connectors"]) != `["main"]` {
		t.Fatalf("unexpected initialize result: %+v", initResult)
	}

	// 5. ping succeeds after initialize.
	if resp := h.call("ping", nil); resp.Error != nil {
		t.Fatalf("ping error: %+v", resp.Error)
	}

	// 6. Handler dispatch table: multi-segment method, coded error, plain error, unknown/nil/bare methods.
	cases := []struct {
		name     string
		method   string
		params   any
		wantCode string
		wantMsg  string
		wantRes  string
	}{
		{
			name:    "single dot method",
			method:  "quota.query",
			params:  map[string]string{"query_id": "q1"},
			wantRes: `{"echo":{"query_id":"q1"}}`,
		},
		{
			name:    "multi dot method",
			method:  "connector.inbox.collect",
			params:  map[string]string{"contribution": "  main  "},
			wantRes: `{"contribution":"main"}`,
		},
		{
			name:     "coded handler error",
			method:   "connector.fail_coded",
			wantCode: CodeNoContribution,
			wantMsg:  "unknown connector ghost",
		},
		{
			name:     "plain handler error has no code",
			method:   "connector.fail_plain",
			wantCode: "",
			wantMsg:  "boom",
		},
		{
			name:     "unknown submethod in registered namespace",
			method:   "connector.does_not_exist",
			wantCode: CodeUnknownMethod,
			wantMsg:  "unknown method connector.does_not_exist",
		},
		{
			name:     "nil handler entry in map",
			method:   "nilns.noop",
			wantCode: CodeUnknownMethod,
			wantMsg:  "unknown method nilns.noop",
		},
		{
			name:     "unknown namespace",
			method:   "other.method",
			wantCode: CodeUnknownMethod,
		},
		{
			name:     "dotless method ignored on registration",
			method:   "bare",
			wantCode: CodeUnknownMethod,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := h.call(tc.method, tc.params)
			if tc.wantRes != "" {
				if resp.Error != nil {
					t.Fatalf("unexpected error: %+v", resp.Error)
				}
				if string(resp.Result) != tc.wantRes {
					t.Errorf("result = %s, want %s", resp.Result, tc.wantRes)
				}
				return
			}
			if resp.Error == nil {
				t.Fatalf("expected error, got result %s", resp.Result)
			}
			if resp.Error.Code != tc.wantCode {
				t.Errorf("error code = %q, want %q", resp.Error.Code, tc.wantCode)
			}
			if tc.wantMsg != "" && resp.Error.Message != tc.wantMsg {
				t.Errorf("error message = %q, want %q", resp.Error.Message, tc.wantMsg)
			}
		})
	}

	// 7. Closing stdin (EOF) causes Serve to return nil.
	if err := h.closeAndWait(); err != nil {
		t.Fatalf("Serve returned %v on EOF, want nil", err)
	}
}

func TestServeInitVariantsAndStreamErrors(t *testing.T) {
	t.Run("legacy plugin key preserved and nil Init allowed", func(t *testing.T) {
		var seen InitParams
		h := startRPCHarness(t, Plugin{
			ID:      "legacy",
			Version: "0.1.0",
			Init: func(p InitParams, _ *Hub) error {
				seen = p
				return nil
			},
		}, nil)

		resp := h.call("initialize", map[string]any{
			"protocol": Protocol,
			"plugin": map[string]any{
				"id":       "legacy-id",
				"version":  "0.1.0",
				"dir":      "/legacy/dir",
				"data_dir": "/legacy/data",
			},
		})
		if resp.Error != nil {
			t.Fatalf("initialize error: %+v", resp.Error)
		}
		if seen.Plugin.ID != "legacy-id" || seen.Plugin.Dir != "/legacy/dir" || seen.Plugin.DataDir != "/legacy/data" {
			t.Fatalf("legacy plugin info not preserved: %+v", seen.Plugin)
		}

		// No manifest configured returns unknown_method.
		mresp := h.call("manifest", nil)
		if mresp.Error == nil || mresp.Error.Code != CodeUnknownMethod {
			t.Fatalf("manifest without Manifest bytes: got %+v, want %s", mresp, CodeUnknownMethod)
		}
	})

	t.Run("nil Init succeeds", func(t *testing.T) {
		h := startRPCHarness(t, Plugin{ID: "noinit", Version: "1.0.0"}, nil)
		if resp := h.call("initialize", map[string]any{"protocol": Protocol}); resp.Error != nil {
			t.Fatalf("initialize with nil Init: %+v", resp.Error)
		}
		if resp := h.call("ping", nil); resp.Error != nil {
			t.Fatalf("ping after nil Init: %+v", resp.Error)
		}
	})

	t.Run("Init error propagates code and keeps plugin uninitialized", func(t *testing.T) {
		h := startRPCHarness(t, Plugin{
			ID: "failinit",
			Init: func(InitParams, *Hub) error {
				return Errorf(CodeUnsupported, "missing capability")
			},
		}, nil)
		resp := h.call("initialize", map[string]any{"protocol": Protocol})
		if resp.Error == nil || resp.Error.Code != CodeUnsupported || resp.Error.Message != "missing capability" {
			t.Fatalf("Init error reply = %+v", resp)
		}
		ping := h.call("ping", nil)
		if ping.Error == nil || ping.Error.Code != CodeNotInitialized {
			t.Fatalf("ping after failed Init = %+v, want %s", ping, CodeNotInitialized)
		}
	})

	t.Run("non-EOF reader error returned by Serve", func(t *testing.T) {
		wantErr := errors.New("broken stdin")
		err := Serve(context.Background(), errReader{err: wantErr}, io.Discard, Plugin{ID: "err"})
		if !errors.Is(err, wantErr) {
			t.Fatalf("Serve error = %v, want %v", err, wantErr)
		}
	})
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestHubCallAndNotify(t *testing.T) {
	t.Run("connected hub call, coded error translation, plain error and notify", func(t *testing.T) {
		var pluginHub *Hub
		h := startRPCHarness(t, Plugin{
			ID: "caller",
			Init: func(_ InitParams, hub *Hub) error {
				pluginHub = hub
				return nil
			},
			Handlers: map[string]Handler{
				"demo.call_ok": func(ctx context.Context, hub *Hub, _ json.RawMessage) (any, error) {
					var out map[string]string
					if err := hub.Call(ctx, "host.echo", map[string]string{"v": "hello"}, &out); err != nil {
						return nil, err
					}
					return out, nil
				},
				"demo.call_coded": func(ctx context.Context, hub *Hub, _ json.RawMessage) (any, error) {
					var out map[string]any
					err := hub.Call(ctx, "host.denied", nil, &out)
					var pe *Error
					if !errors.As(err, &pe) {
						return nil, fmt.Errorf("expected *pluginkit.Error, got %T (%v)", err, err)
					}
					return map[string]string{"code": pe.Code, "message": pe.Message}, nil
				},
				"demo.call_badjson": func(ctx context.Context, hub *Hub, _ json.RawMessage) (any, error) {
					var out int
					err := hub.Call(ctx, "host.echo", map[string]string{"v": "not-an-int"}, &out)
					if err == nil {
						return nil, errors.New("expected decode error")
					}
					var pe *Error
					if errors.As(err, &pe) {
						return nil, fmt.Errorf("decode error should not become *pluginkit.Error: %+v", pe)
					}
					return map[string]bool{"non_coded_err": true}, nil
				},
				"demo.notify": func(_ context.Context, hub *Hub, _ json.RawMessage) (any, error) {
					return map[string]bool{"sent": true}, hub.Notify("api.broadcast", map[string]string{"topic": "news"})
				},
			},
		}, func(method string, params json.RawMessage) (any, *Error) {
			switch method {
			case "host.echo":
				var in map[string]string
				_ = json.Unmarshal(params, &in)
				return map[string]string{"echoed": in["v"]}, nil
			case "host.denied":
				return nil, &Error{Code: "forbidden", Message: "permission denied"}
			default:
				return nil, &Error{Code: CodeUnknownMethod, Message: "unknown " + method}
			}
		})

		if resp := h.call("initialize", map[string]any{"protocol": Protocol}); resp.Error != nil {
			t.Fatalf("initialize: %+v", resp.Error)
		}
		if pluginHub == nil {
			t.Fatal("Init did not receive hub")
		}

		okResp := h.call("demo.call_ok", nil)
		if okResp.Error != nil || string(okResp.Result) != `{"echoed":"hello"}` {
			t.Fatalf("call_ok = %+v", okResp)
		}

		codedResp := h.call("demo.call_coded", nil)
		if codedResp.Error != nil || string(codedResp.Result) != `{"code":"forbidden","message":"permission denied"}` {
			t.Fatalf("call_coded = %+v", codedResp)
		}

		badJSONResp := h.call("demo.call_badjson", nil)
		if badJSONResp.Error != nil || string(badJSONResp.Result) != `{"non_coded_err":true}` {
			t.Fatalf("call_badjson = %+v", badJSONResp)
		}

		notifyResp := h.call("demo.notify", nil)
		if notifyResp.Error != nil {
			t.Fatalf("notify error: %+v", notifyResp.Error)
		}
		ev := h.nextEvent()
		if ev.Event != "api.broadcast" || string(ev.Params) != `{"topic":"news"}` {
			t.Fatalf("unexpected event: %+v", ev)
		}
	})

	t.Run("writer mode, nil receiver and zero hub guards", func(t *testing.T) {
		var buf bytes.Buffer
		testHub := &Hub{w: &buf}

		if err := testHub.Notify("connector.changed", map[string]string{"scope": "inbox"}); err != nil {
			t.Fatalf("writer Notify: %v", err)
		}
		if got := buf.String(); got != "{\"event\":\"connector.changed\",\"params\":{\"scope\":\"inbox\"}}\n" {
			t.Fatalf("writer output = %q", got)
		}

		// Unmarshalable params must return an error without writing partial bytes.
		beforeLen := buf.Len()
		if err := testHub.Notify("bad", make(chan int)); err == nil {
			t.Fatal("expected marshal error for chan params")
		}
		if buf.Len() != beforeLen {
			t.Fatalf("buffer mutated on marshal error: %q", buf.String()[beforeLen:])
		}

		// Call without ext.Hub returns CodeUnknownMethod.
		var pe *Error
		if err := testHub.Call(context.Background(), "quota.http", nil, nil); !errors.As(err, &pe) || pe.Code != CodeUnknownMethod {
			t.Fatalf("writer Call error = %v, want code %s", err, CodeUnknownMethod)
		}

		// Nil receiver and zero-value Hub must not panic.
		var nilHub *Hub
		if err := nilHub.Call(context.Background(), "quota.http", nil, nil); !errors.As(err, &pe) || pe.Code != CodeUnknownMethod {
			t.Fatalf("nilHub.Call error = %v, want code %s", err, CodeUnknownMethod)
		}
		if err := nilHub.Notify("ui.badge", nil); !errors.As(err, &pe) || pe.Code != CodeNotInitialized {
			t.Fatalf("nilHub.Notify error = %v, want code %s", err, CodeNotInitialized)
		}
		var zeroHub Hub
		if err := zeroHub.Notify("ui.badge", nil); !errors.As(err, &pe) || pe.Code != CodeNotInitialized {
			t.Fatalf("zeroHub.Notify error = %v, want code %s", err, CodeNotInitialized)
		}
	})
}

func TestServeAndHubConcurrentRace(t *testing.T) {
	const workers = 24

	h := startRPCHarness(t, Plugin{
		ID: "concurrent",
		Handlers: map[string]Handler{
			"work.run": func(ctx context.Context, hub *Hub, params json.RawMessage) (any, error) {
				var in struct {
					N int `json:"n"`
				}
				if err := json.Unmarshal(params, &in); err != nil {
					return nil, err
				}
				if err := hub.Notify("work.started", map[string]int{"n": in.N}); err != nil {
					return nil, err
				}
				if in.N%5 == 0 {
					return nil, Errorf(CodeUnsupported, "skip %d", in.N)
				}
				var hubOut struct {
					Doubled int `json:"doubled"`
				}
				if err := hub.Call(ctx, "host.double", map[string]int{"n": in.N}, &hubOut); err != nil {
					return nil, err
				}
				return map[string]int{"n": in.N, "doubled": hubOut.Doubled}, nil
			},
		},
	}, func(method string, params json.RawMessage) (any, *Error) {
		if method != "host.double" {
			return nil, &Error{Code: CodeUnknownMethod, Message: method}
		}
		var in struct {
			N int `json:"n"`
		}
		_ = json.Unmarshal(params, &in)
		return map[string]int{"doubled": in.N * 2}, nil
	})

	if resp := h.call("initialize", map[string]any{"protocol": Protocol}); resp.Error != nil {
		t.Fatalf("initialize: %+v", resp.Error)
	}

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			resp := h.call("work.run", map[string]int{"n": n})
			if n%5 == 0 {
				if resp.Error == nil || resp.Error.Code != CodeUnsupported {
					errs <- fmt.Errorf("n=%d: got %+v, want %s", n, resp, CodeUnsupported)
				}
				return
			}
			if resp.Error != nil {
				errs <- fmt.Errorf("n=%d: unexpected error %+v", n, resp.Error)
				return
			}
			var out struct {
				N       int `json:"n"`
				Doubled int `json:"doubled"`
			}
			if err := json.Unmarshal(resp.Result, &out); err != nil || out.N != n || out.Doubled != n*2 {
				errs <- fmt.Errorf("n=%d: got %s (%v)", n, resp.Result, err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	seenEvents := make(map[int]bool, workers)
	for range workers {
		ev := h.nextEvent()
		if ev.Event != "work.started" {
			t.Fatalf("unexpected event %q", ev.Event)
		}
		var p struct {
			N int `json:"n"`
		}
		if err := json.Unmarshal(ev.Params, &p); err != nil {
			t.Fatalf("unmarshal event params: %v", err)
		}
		seenEvents[p.N] = true
	}
	if len(seenEvents) != workers {
		t.Fatalf("saw %d distinct work.started events, want %d", len(seenEvents), workers)
	}

	// Concurrent writer-mode Hub.Notify must serialize whole JSON lines without interleaving.
	var buf bytes.Buffer
	writerHub := &Hub{w: &buf}
	var nwg sync.WaitGroup
	for i := range workers {
		nwg.Add(1)
		go func(n int) {
			defer nwg.Done()
			if err := writerHub.Notify("tick", map[string]int{"n": n}); err != nil {
				t.Errorf("Notify(%d): %v", n, err)
			}
		}(i)
	}
	nwg.Wait()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != workers {
		t.Fatalf("writer produced %d lines, want %d", len(lines), workers)
	}
	for i, line := range lines {
		var f wireFrame
		if err := json.Unmarshal([]byte(line), &f); err != nil || f.Event != "tick" {
			t.Errorf("line %d corrupted: %q (%v)", i, line, err)
		}
	}
}
