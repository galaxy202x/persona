package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
)

type wsAck struct{ code int }

type wsConn struct {
	send chan *botcodec.Frame
	acks chan wsAck
	done chan struct{}
}

type wsServer struct {
	t *testing.T

	server        *httptest.Server
	mu            sync.Mutex
	conns         []*wsConn
	endpointCalls int
	failCode      int
	resetHdr      string
	pings         int
	closeOnAccept bool
}

func newWSServer(t *testing.T, s *wsServer) *wsServer {
	t.Helper()
	if s == nil {
		s = &wsServer{}
	}
	s.t = t
	mux := http.NewServeMux()
	mux.HandleFunc("/callback/ws/endpoint", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.endpointCalls++
		fail, reset := s.failCode, s.resetHdr
		s.mu.Unlock()
		if fail != 0 {
			if reset != "" {
				w.Header().Set("X-Ogw-Ratelimit-Reset", reset)
			}
			w.WriteHeader(fail)
			_, _ = w.Write([]byte(`{"code":99991400,"msg":"rate limited"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fmt.Sprintf(`{"code":0,"data":{"URL":"ws://%s/ws?service_id=42","ClientConfig":{"PingInterval":30}}}`,
			r.Host)))
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()

		peer := &wsConn{send: make(chan *botcodec.Frame, 8), acks: make(chan wsAck, 8), done: make(chan struct{})}
		s.mu.Lock()
		s.conns = append(s.conns, peer)
		closeOnAccept := s.closeOnAccept
		s.mu.Unlock()
		if closeOnAccept {
			_ = c.Close(websocket.StatusNormalClosure, "")
			close(peer.done)
			return
		}

		go func() {
			for {
				select {
				case f := <-peer.send:
					if err := c.Write(ctx, websocket.MessageBinary, f.Marshal()); err != nil {
						return
					}
				case <-ctx.Done():
					return
				}
			}
		}()

		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				close(peer.done)
				return
			}
			f, err := botcodec.UnmarshalFrame(data)
			if err != nil {
				continue
			}
			if f.Method == botcodec.FrameControl && f.Header("type") == "ping" {
				s.mu.Lock()
				s.pings++
				s.mu.Unlock()
				pong := &botcodec.Frame{Service: f.Service, Method: botcodec.FrameControl,
					Headers: []botcodec.Header{{Key: "type", Value: "pong"}},
					Payload: []byte(`{"PingInterval":30}`)}
				_ = c.Write(ctx, websocket.MessageBinary, pong.Marshal())
				continue
			}
			if f.Header("biz_rt") != "" {
				var body struct {
					Code int `json:"code"`
				}
				code := -1
				if json.Unmarshal(f.Payload, &body) == nil {
					code = body.Code
				}
				select {
				case peer.acks <- wsAck{code: code}:
				default:
				}
			}
		}
	})
	s.server = httptest.NewServer(mux)
	t.Cleanup(s.server.Close)
	return s
}

func (s *wsServer) waitConn(t *testing.T) *wsConn {
	t.Helper()
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.conns) > 0
	}, "no websocket connection")
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns[len(s.conns)-1]
}

func (s *wsServer) push(peer *wsConn, payload []byte, sum, seq int) {
	f := &botcodec.Frame{Service: 42, Method: botcodec.FrameData,
		Headers: []botcodec.Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: "om_1"}},
		Payload: payload}
	if sum > 1 {
		f.Headers = append(f.Headers,
			botcodec.Header{Key: "sum", Value: fmt.Sprint(sum)},
			botcodec.Header{Key: "seq", Value: fmt.Sprint(seq)},
			botcodec.Header{Key: "message_id", Value: "om_split"})
	}
	peer.send <- f
}

func (s *wsServer) pushParts(peer *wsConn, payload []byte, parts int) {
	size := len(payload) / parts
	for i := 0; i < parts; i++ {
		end := len(payload)
		if i < parts-1 {
			end = (i + 1) * size
		}
		s.push(peer, payload[i*size:end], parts, i)
	}
}

func (s *wsServer) waitAck(t *testing.T, peer *wsConn) wsAck {
	t.Helper()
	select {
	case a := <-peer.acks:
		return a
	case <-time.After(3 * time.Second):
		t.Fatal("no ack")
		return wsAck{}
	}
}

func testConnection(t *testing.T, srv *wsServer, h PayloadHandler, wait func(context.Context, time.Duration) error) (context.Context, context.CancelFunc, *connection) {
	t.Helper()
	client := larkauth.NewClient(http.DefaultClient, time.Now, larkauth.App{
		AppID: "cli_test_app", AppSecret: "secret", Open: srv.server.URL,
	}, nil)
	if wait == nil {
		wait = func(context.Context, time.Duration) error { return nil }
	}
	c := newConnection(config{
		appID: testAppID, domain: srv.server.URL, contribution: "feishu",
		platform: client, now: time.Now, wait: wait,
		pingInterval: 50 * time.Millisecond, logf: func(string, ...any) {},
	}, h)
	ctx, cancel := context.WithCancel(context.Background())
	return ctx, cancel, c
}

func waitFor(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
		// Timer-driven poll keeps the test responsive without a fixed sleep.
		select {
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestConnectionHandshakeHeartbeatAndAck(t *testing.T) {
	srv := newWSServer(t, nil)
	got := make(chan []byte, 1)
	ctx, cancel, c := testConnection(t, srv, func(_ context.Context, p []byte) ([]byte, error) {
		got <- p
		return []byte(`{"ok":true}`), nil
	}, nil)
	defer cancel()
	go c.Run(ctx)

	peer := srv.waitConn(t)
	waitFor(t, func() bool { srv.mu.Lock(); defer srv.mu.Unlock(); return srv.pings >= 1 }, "ping not sent")

	payload := messageEnvelope(ownerDM)
	srv.push(peer, payload, 0, 0)
	select {
	case p := <-got:
		if string(p) != string(payload) {
			t.Fatalf("payload mismatch")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handler not called")
	}
	ack := srv.waitAck(t, peer)
	if ack.code != 200 {
		t.Fatalf("ack code = %d, want 200", ack.code)
	}

	cancel()
	select {
	case <-peer.done:
	case <-time.After(2 * time.Second):
		t.Fatal("connection did not close on cancel")
	}
}

func TestConnectionAcksHostFailureWithErrorCode(t *testing.T) {
	srv := newWSServer(t, nil)
	ctx, cancel, c := testConnection(t, srv, func(context.Context, []byte) ([]byte, error) {
		return nil, errHostDown
	}, nil)
	defer cancel()
	go c.Run(ctx)
	peer := srv.waitConn(t)
	srv.push(peer, []byte(`{"event":{}}`), 0, 0)
	if ack := srv.waitAck(t, peer); ack.code != 500 {
		t.Fatalf("failure ack code = %d, want 500", ack.code)
	}
	cancel()
}

func TestConnectionReassemblesSplitFramesOnce(t *testing.T) {
	srv := newWSServer(t, nil)
	calls := 0
	var mu sync.Mutex
	ctx, cancel, c := testConnection(t, srv, func(_ context.Context, p []byte) ([]byte, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		if len(p) == 0 {
			t.Fatal("empty assembled payload")
		}
		return nil, nil
	}, nil)
	defer cancel()
	go c.Run(ctx)
	peer := srv.waitConn(t)

	payload := []byte(`{"schema":"2.0","header":{"event_type":"im.message.receive_v1"},"event":{"x":` +
		string(bytesRepeated('y', 5000)) + `}}`)
	srv.pushParts(peer, payload, 4)
	if ack := srv.waitAck(t, peer); ack.code != 200 {
		t.Fatalf("ack = %d", ack.code)
	}
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return calls == 1 }, "assembled handler calls != 1")
	cancel()
}

func TestConnectionReconnectsAfterServerClose(t *testing.T) {
	srv := newWSServer(t, &wsServer{closeOnAccept: true})
	ctx, cancel, c := testConnection(t, srv, func(context.Context, []byte) ([]byte, error) { return nil, nil }, nil)
	defer cancel()
	go c.Run(ctx)
	waitFor(t, func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.conns) >= 2
	}, "did not reconnect")
	cancel()
}

func TestEndpointValidation(t *testing.T) {
	if _, err := validateEndpoint("https://open.feishu.cn", "ws://open.feishu.cn/ws"); err == nil {
		t.Fatal("plaintext ws downgrade must be refused")
	}
	u, err := validateEndpoint("https://open.feishu.cn", "wss://open.feishu.cn/ws")
	if err != nil || u.Hostname() != "open.feishu.cn" {
		t.Fatalf("same host wss accepted: %v %v", u, err)
	}
	if _, err := validateEndpoint("https://open.feishu.cn", "wss://evil.example.com/ws"); err == nil {
		t.Fatal("cross-domain host must be refused")
	}
	if _, err := validateEndpoint("https://open.feishu.cn", "wss://sub.feishu.cn/ws"); err != nil {
		t.Fatalf("suffix host should be allowed: %v", err)
	}
	if _, err := validateEndpoint("http://127.0.0.1:8080", "ws://127.0.0.2:8080/ws"); err == nil {
		t.Fatal("http origin must require same host")
	}
}

func TestAssemblerReordersAndRejects(t *testing.T) {
	now := time.Now()
	c := newConnection(config{now: func() time.Time { return now }}, nil)
	parts := []byte("hello world")
	third := len(parts) / 3
	out, ok := c.assemble("m1", 3, 2, parts[2*third:])
	if ok || out != nil {
		t.Fatal("incomplete parts must not assemble")
	}
	if _, ok = c.assemble("m1", 3, 0, parts[:third]); ok {
		t.Fatal("still incomplete")
	}
	out, ok = c.assemble("m1", 3, 1, parts[third:2*third])
	if !ok || string(out) != string(parts) {
		t.Fatalf("assembly mismatch: %q ok=%v", out, ok)
	}
	if _, ok = c.assemble("m2", 2, 1, []byte("x")); ok {
		t.Fatal("first part with seq 1 cannot complete")
	}
	if out, ok = c.assemble("m2", 3, 0, []byte("y")); ok || out != nil {
		t.Fatal("changed total must restart collection without assembling")
	}
}

func TestRateLimitBackoff(t *testing.T) {
	srv := newWSServer(t, &wsServer{failCode: 429, resetHdr: "1"})
	var waits []time.Duration
	client := larkauth.NewClient(http.DefaultClient, time.Now, larkauth.App{
		AppID: "cli_test_app", AppSecret: "secret", Open: srv.server.URL,
	}, nil)
	c := newConnection(config{
		appID: testAppID, domain: srv.server.URL, platform: client,
		now: time.Now,
		wait: func(_ context.Context, d time.Duration) error {
			waits = append(waits, d)
			srv.mu.Lock()
			srv.failCode = 0
			srv.mu.Unlock()
			return nil
		},
		pingInterval: time.Hour, logf: func(string, ...any) {},
	}, func(context.Context, []byte) ([]byte, error) { return nil, nil })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	waitFor(t, func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.conns) == 1
	}, "ws never connected after rate limit")

	srv.mu.Lock()
	calls := srv.endpointCalls
	srv.mu.Unlock()
	if calls < 2 {
		t.Fatalf("endpoint calls = %d, want retry", calls)
	}
	if len(waits) == 0 || waits[0] < 900*time.Millisecond {
		t.Fatalf("rate limit wait = %v, want ~1s", waits)
	}
}

var errHostDown = fmt.Errorf("host down")

func bytesRepeated(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}
