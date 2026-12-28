package feishubot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/internal/botcard"
)

// newTestConn returns a connection with a controllable clock and no network.
func newTestConn() (*Conn, *time.Time) {
	c := NewConn(nil, nil, nil)
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	return c, &now
}

func partsLen(c *Conn) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.parts)
}

func assertPartialBytes(t *testing.T, c *Conn, want int) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	actual := 0
	for id, p := range c.parts {
		payload := 0
		for _, b := range p.bufs {
			if b != nil {
				payload += len(b)
			}
		}
		if p.bytes != payload {
			t.Fatalf("partial %q counts %d bytes, buffers hold %d", id, p.bytes, payload)
		}
		actual += len(id) + payload
	}
	if c.partialBytes != want || c.partialBytes != actual {
		t.Fatalf("partialBytes=%d, want %d and actual %d", c.partialBytes, want, actual)
	}
	if c.partialBytes < 0 || c.partialBytes > maxPartialTotalBytes || len(c.parts) > maxPartialMessages {
		t.Fatalf("partial budget broken: %d bytes in %d messages", c.partialBytes, len(c.parts))
	}
}

func TestCombineAssemblesPartsInTime(t *testing.T) {
	c, now := newTestConn()
	if got := c.combine(t.Context(), "m", 2, 0, []byte("a")); got != nil {
		t.Fatalf("the first part assembled a message early: %q", got)
	}
	*now = now.Add(time.Second)
	if got := c.combine(t.Context(), "m", 2, 1, []byte("b")); string(got) != "ab" {
		t.Fatalf("got %q, want ab", got)
	}
	if partsLen(c) != 0 {
		t.Fatal("a completed message stays in the parts map")
	}
}

// A slow link can deliver the parts more than partsLifetime apart; each arriving part proves the
// sender is still sending this message, so it must still assemble.
func TestCombineAssemblesPartsAfterSlowLinkGap(t *testing.T) {
	c, now := newTestConn()
	if got := c.combine(t.Context(), "m", 2, 0, []byte("a")); got != nil {
		t.Fatalf("first part = %q, want nil", got)
	}
	*now = now.Add(partsLifetime + time.Second)
	if got := c.combine(t.Context(), "m", 2, 1, []byte("b")); string(got) != "ab" {
		t.Fatalf("parts arriving %s apart assembled to %q, want ab", partsLifetime+time.Second, got)
	}
}

func TestCombineAssemblesOutOfOrderParts(t *testing.T) {
	c, _ := newTestConn()
	if got := c.combine(t.Context(), "m", 2, 1, []byte("b")); got != nil {
		t.Fatalf("second part = %q, want nil", got)
	}
	assertPartialBytes(t, c, len("m")+1)
	if got := c.combine(t.Context(), "m", 2, 0, []byte("a")); !bytes.Equal(got, []byte("ab")) {
		t.Fatalf("assembled %q, want ab", got)
	}
	assertPartialBytes(t, c, 0)
}

func TestCombineReplacementAccounting(t *testing.T) {
	c, now := newTestConn()
	c.combine(t.Context(), "m", 3, 0, []byte("old"))
	c.combine(t.Context(), "m", 3, 2, []byte("!"))
	assertPartialBytes(t, c, len("m")+4)
	c.mu.Lock()
	created := c.parts["m"].createdAt
	c.mu.Unlock()

	*now = now.Add(time.Second)
	c.combine(t.Context(), "m", 2, 0, []byte("xy"))
	assertPartialBytes(t, c, len("m")+2)
	c.mu.Lock()
	createdUnchanged := c.parts["m"].createdAt.Equal(created)
	c.mu.Unlock()
	if !createdUnchanged {
		t.Fatal("a changed sum reset the absolute-age clock")
	}
	c.combine(t.Context(), "m", 2, 0, []byte("z"))
	assertPartialBytes(t, c, len("m")+1)
	if got := c.combine(t.Context(), "m", 2, 1, []byte("tail")); string(got) != "ztail" {
		t.Fatalf("assembled %q, want ztail", got)
	}
	assertPartialBytes(t, c, 0)
}

func TestCombineDropsMessageOverCombinedLimit(t *testing.T) {
	c, _ := newTestConn()
	c.combine(t.Context(), "m", 2, 0, bytes.Repeat([]byte{'x'}, maxCombinedBytes))
	assertPartialBytes(t, c, len("m")+maxCombinedBytes)
	if got := c.combine(t.Context(), "m", 2, 1, []byte{'x'}); got != nil {
		t.Fatalf("over-limit message returned %d bytes", len(got))
	}
	if partsLen(c) != 0 {
		t.Fatal("an over-limit message retained a partial")
	}
	assertPartialBytes(t, c, 0)
}

func TestCombineAggregateByteBudget(t *testing.T) {
	c, now := newTestConn()
	c.combine(t.Context(), "a", 2, 0, bytes.Repeat([]byte{'a'}, maxCombinedBytes))
	secondLen := maxPartialTotalBytes - maxCombinedBytes - len("a") - len("b")
	c.combine(t.Context(), "b", 2, 0, bytes.Repeat([]byte{'b'}, secondLen))
	assertPartialBytes(t, c, maxPartialTotalBytes)
	if got := c.combine(t.Context(), "c", 2, 0, []byte("c")); got != nil {
		t.Fatalf("over-budget new message returned %q", got)
	}
	if partsLen(c) != 2 {
		t.Fatalf("over-budget admission changed message count to %d", partsLen(c))
	}
	assertPartialBytes(t, c, maxPartialTotalBytes)

	c.mu.Lock()
	lastAccepted := c.parts["b"].at
	c.mu.Unlock()
	*now = now.Add(time.Second)
	if got := c.combine(t.Context(), "b", 2, 0, bytes.Repeat([]byte{'z'}, secondLen+1)); got != nil {
		t.Fatalf("over-budget replacement returned %d bytes", len(got))
	}
	assertPartialBytes(t, c, maxPartialTotalBytes)
	c.mu.Lock()
	unchanged := c.parts["b"].at.Equal(lastAccepted) && len(c.parts["b"].bufs[0]) == secondLen
	c.mu.Unlock()
	if !unchanged {
		t.Fatal("a rejected replacement changed the cached part or refreshed its idle clock")
	}

	*now = lastAccepted.Add(partsLifetime + time.Nanosecond)
	c.sweepParts()
	assertPartialBytes(t, c, 0)
	c.combine(t.Context(), "c", 2, 0, []byte("c"))
	assertPartialBytes(t, c, len("c")+1)
}

func TestCombineConcurrentMessageBudget(t *testing.T) {
	c, _ := newTestConn()
	want := 0
	for i := range maxPartialMessages {
		id := fmt.Sprintf("m%d", i)
		c.combine(t.Context(), id, 2, 0, []byte{1})
		want += len(id) + 1
	}
	assertPartialBytes(t, c, want)
	if got := c.combine(t.Context(), "overflow", 2, 0, nil); got != nil {
		t.Fatalf("message past the key limit returned %q", got)
	}
	assertPartialBytes(t, c, want)
	c.combine(t.Context(), "m0", 2, 0, []byte{1, 2})
	assertPartialBytes(t, c, want+1)
}

func TestCombineAbsoluteAgeCannotBeRenewed(t *testing.T) {
	for _, useSweep := range []bool{false, true} {
		t.Run(fmt.Sprintf("sweep=%t", useSweep), func(t *testing.T) {
			c, now := newTestConn()
			created := *now
			c.combine(t.Context(), "m", 2, 0, []byte("a"))
			for elapsed := partsLifetime + time.Second; elapsed < maxPartialAge; elapsed += partsLifetime + time.Second {
				*now = created.Add(elapsed)
				if got := c.combine(t.Context(), "m", 2, 0, []byte("a")); got != nil {
					t.Fatalf("duplicate returned %q", got)
				}
				assertPartialBytes(t, c, len("m")+1)
			}
			*now = created.Add(maxPartialAge + time.Nanosecond)
			if useSweep {
				c.sweepParts()
			} else if got := c.combine(t.Context(), "m", 2, 1, []byte("b")); got != nil {
				t.Fatalf("message past its absolute age assembled %q", got)
			}
			if partsLen(c) != 0 {
				t.Fatal("an absolute-age partial remains cached")
			}
			assertPartialBytes(t, c, 0)
		})
	}
}

func TestCombineSlowLinkWithinAbsoluteAge(t *testing.T) {
	c, now := newTestConn()
	c.combine(t.Context(), "m", 2, 0, []byte("a"))
	*now = now.Add(maxPartialAge - time.Nanosecond)
	if got := c.combine(t.Context(), "m", 2, 1, []byte("b")); string(got) != "ab" {
		t.Fatalf("slow but valid message assembled %q, want ab", got)
	}
	assertPartialBytes(t, c, 0)
}

func TestCombineConcurrentAccounting(t *testing.T) {
	c, _ := newTestConn()
	const count = 16
	start := make(chan struct{})
	results := make(chan error, count)
	var wg sync.WaitGroup
	for i := range count {
		id := fmt.Sprintf("concurrent-%d", i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if got := c.combine(t.Context(), id, 2, 0, []byte("a")); got != nil {
				results <- fmt.Errorf("%s first part = %q", id, got)
				return
			}
			if got := c.combine(t.Context(), id, 2, 1, []byte("b")); string(got) != "ab" {
				results <- fmt.Errorf("%s assembled %q", id, got)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	for err := range results {
		t.Error(err)
	}
	if partsLen(c) != 0 {
		t.Fatalf("%d partials remain after every message completed", partsLen(c))
	}
	assertPartialBytes(t, c, 0)
}

// Parts of one message keep arriving just under the lifetime apart; an unrelated split frame must
// not sweep the message, because a part of it arrived recently.
func TestCombineKeepsPartialAliveWhilePartsKeepArriving(t *testing.T) {
	c, now := newTestConn()
	c.combine(t.Context(), "m", 3, 0, []byte("a"))
	*now = now.Add(8 * time.Second)
	c.combine(t.Context(), "m", 3, 1, []byte("b"))
	*now = now.Add(8 * time.Second)
	c.combine(t.Context(), "n", 2, 0, []byte("x")) // triggers the expiry sweep inside combine
	*now = now.Add(8 * time.Second)
	if got := c.combine(t.Context(), "m", 3, 2, []byte("c")); string(got) != "abc" {
		t.Fatalf("got %q, want abc", got)
	}
}

func TestCombineRejectsBadSeq(t *testing.T) {
	c, _ := newTestConn()
	if got := c.combine(t.Context(), "m", 2, -1, []byte("a")); got != nil {
		t.Fatalf("seq -1 returned %q", got)
	}
	if got := c.combine(t.Context(), "m", 2, 2, []byte("a")); got != nil {
		t.Fatalf("seq 2 returned %q", got)
	}
	if partsLen(c) != 0 {
		t.Fatalf("a bad seq left %d partial(s) behind", partsLen(c))
	}
	assertPartialBytes(t, c, 0)
}

func TestCombineRejectsInvalidSum(t *testing.T) {
	c, _ := newTestConn()
	for _, sum := range []int{-1, 0, 1, maxParts + 1} {
		if got := c.combine(t.Context(), "m", sum, 0, []byte("a")); got != nil {
			t.Fatalf("sum %d returned %q", sum, got)
		}
	}
	if partsLen(c) != 0 {
		t.Fatalf("invalid sums left %d partial(s)", partsLen(c))
	}
	assertPartialBytes(t, c, 0)
}

func TestCombineAndDataSplitFrameValidation(t *testing.T) {
	t.Run("empty message_id rejected", func(t *testing.T) {
		c, _ := newTestConn()
		if got := c.combine(t.Context(), "", 2, 0, []byte("a")); got != nil {
			t.Fatalf("empty id returned %q", got)
		}
		if partsLen(c) != 0 {
			t.Fatalf("empty id left %d partial(s)", partsLen(c))
		}
	})

	t.Run("excessive sum rejected", func(t *testing.T) {
		c, _ := newTestConn()
		if got := c.combine(t.Context(), "huge", 10000, 0, []byte("a")); got != nil {
			t.Fatalf("excessive sum returned %q", got)
		}
		if partsLen(c) != 0 {
			t.Fatalf("excessive sum left %d partial(s)", partsLen(c))
		}
	})

	t.Run("nil payload part still completes", func(t *testing.T) {
		c, _ := newTestConn()
		if got := c.combine(t.Context(), "m1", 2, 0, []byte("hello")); got != nil {
			t.Fatalf("first part returned %q", got)
		}
		if got := c.combine(t.Context(), "m1", 2, 1, nil); got == nil || string(got) != "hello" {
			t.Fatalf("got %#v, want []byte(\"hello\")", got)
		}
		if partsLen(c) != 0 {
			t.Fatalf("completed partial remained: %d", partsLen(c))
		}
	})

	t.Run("all-nil payload parts return non-nil empty slice", func(t *testing.T) {
		c, _ := newTestConn()
		if got := c.combine(t.Context(), "m2", 2, 0, nil); got != nil {
			t.Fatalf("first part returned %#v", got)
		}
		got := c.combine(t.Context(), "m2", 2, 1, nil)
		if got == nil || len(got) != 0 {
			t.Fatalf("got %#v, want non-nil empty slice", got)
		}
		if partsLen(c) != 0 {
			t.Fatalf("completed partial remained: %d", partsLen(c))
		}
	})

	t.Run("data rejects missing or invalid seq without corrupting part 0", func(t *testing.T) {
		var delivered []string
		c, _ := newTestConn()
		c.logf = t.Logf
		c.handler = func(_ context.Context, payload []byte) (any, error) {
			delivered = append(delivered, string(payload))
			return nil, nil
		}
		noopWrite := func(*Frame) error { return nil }

		// Valid part 0 arrives.
		c.data(t.Context(), &Frame{Method: frameData, Payload: []byte("good"),
			Headers: []Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: "e1"}, {Key: "sum", Value: "2"}, {Key: "seq", Value: "0"}}}, noopWrite)
		// Malformed split frames with missing or non-numeric seq must be ignored, not overwrite seq 0.
		c.data(t.Context(), &Frame{Method: frameData, Payload: []byte("BAD1"),
			Headers: []Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: "e1"}, {Key: "sum", Value: "2"}}}, noopWrite)
		c.data(t.Context(), &Frame{Method: frameData, Payload: []byte("BAD2"),
			Headers: []Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: "e1"}, {Key: "sum", Value: "2"}, {Key: "seq", Value: "abc"}}}, noopWrite)
		// Valid part 1 arrives and assembles with the original part 0.
		c.data(t.Context(), &Frame{Method: frameData, Payload: []byte("-tail"),
			Headers: []Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: "e1"}, {Key: "sum", Value: "2"}, {Key: "seq", Value: "1"}}}, noopWrite)

		if len(delivered) != 1 || delivered[0] != "good-tail" {
			t.Fatalf("delivered = %v, want [good-tail]", delivered)
		}
	})

	t.Run("data rejects malformed sum and unknown frame types", func(t *testing.T) {
		var delivered []string
		c, _ := newTestConn()
		c.logf = t.Logf
		c.handler = func(_ context.Context, payload []byte) (any, error) {
			delivered = append(delivered, string(payload))
			return nil, nil
		}
		noopWrite := func(*Frame) error { return nil }

		for _, sum := range []string{"abc", "0", "-1"} {
			c.data(t.Context(), &Frame{Method: frameData, Payload: []byte("bad"),
				Headers: []Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: "m"}, {Key: "sum", Value: sum}, {Key: "seq", Value: "0"}}}, noopWrite)
		}
		c.data(t.Context(), &Frame{Method: frameData, Payload: []byte("ignored"),
			Headers: []Header{{Key: "type", Value: "other"}, {Key: "message_id", Value: "u1"}, {Key: "sum", Value: "2"}, {Key: "seq", Value: "0"}}}, noopWrite)

		if len(delivered) != 0 {
			t.Fatalf("unexpected deliveries: %v", delivered)
		}
		if partsLen(c) != 0 {
			t.Fatalf("malformed or unknown frames left %d partial(s)", partsLen(c))
		}
	})
}

// The rest of a split message never arrives: once it is older than partsLifetime the periodic
// sweep reclaims it (each frame can be up to 16 MiB).
func TestAbandonedPartialIsReapedAfterTheLifetime(t *testing.T) {
	c, now := newTestConn()
	c.combine(t.Context(), "m", 2, 0, []byte("first half that never gets a second"))
	*now = now.Add(partsLifetime)
	c.sweepParts()
	if partsLen(c) != 1 {
		t.Fatalf("a partial exactly at the lifetime was swept")
	}
	*now = now.Add(time.Second)
	c.sweepParts()
	if partsLen(c) != 0 {
		t.Fatalf("an expired abandoned partial is still held: %d partial(s)", partsLen(c))
	}
}

func TestSweepPartsKeepsFreshPartials(t *testing.T) {
	c, now := newTestConn()
	c.combine(t.Context(), "old", 2, 0, []byte("a"))
	*now = now.Add(partsLifetime / 2)
	c.combine(t.Context(), "recent", 2, 0, []byte("x"))
	*now = now.Add(partsLifetime/2 + time.Second) // old is 11s old, recent is 6s old
	c.sweepParts()
	c.mu.Lock()
	_, old := c.parts["old"]
	_, recent := c.parts["recent"]
	c.mu.Unlock()
	if old || !recent {
		t.Fatalf("sweep kept old=%v recent=%v, want old=false recent=true", old, recent)
	}
}

func TestEndpointRejectsOversizedResponse(t *testing.T) {
	body := &countingBody{r: strings.NewReader(`{"code":0,"data":{"URL":"wss://socket.example.com/ws"}}` + strings.Repeat(" ", controlResponseLimit))}
	client := New("cli_x", "secret", "https://feishu.example.com").WithHTTP(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: body, Request: req}, nil
	})})
	conn := NewConn(client, nil, nil)
	raw, cfg, official, err := conn.endpoint(context.Background())
	if err == nil || !strings.Contains(err.Error(), "endpoint") || raw != "" || cfg != nil || official {
		t.Fatalf("URL=%q config=%v official=%t err=%v, want a closed empty result", raw, cfg, official, err)
	}
	if body.n > controlResponseLimit+1 {
		t.Fatalf("read %d bytes, want at most %d", body.n, controlResponseLimit+1)
	}
}

func TestCardCallbackTransportProof(t *testing.T) {
	for _, tc := range []struct {
		name, domain string
		plainSocket  bool
		redirect     bool
		want         bool
	}{
		{name: "official Feishu", domain: DomainFeishu, want: true},
		{name: "official Lark", domain: DomainLark, want: true},
		{name: "custom TLS"},
		{name: "custom plaintext", plainSocket: true},
		{name: "official plaintext socket", domain: DomainFeishu, plainSocket: true},
		{name: "official endpoint redirected to custom TLS", domain: DomainFeishu, redirect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			mux := http.NewServeMux()
			var socketURL string
			var customEndpoint string
			mux.HandleFunc("POST /callback/ws/endpoint", func(w http.ResponseWriter, r *http.Request) {
				if tc.redirect && r.Host == strings.TrimPrefix(tc.domain, "https://") {
					http.Redirect(w, r, customEndpoint+r.URL.Path, http.StatusTemporaryRedirect)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"URL": socketURL}})
			})
			mux.HandleFunc("GET /socket", func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer ws.CloseNow()
				frame := Frame{Service: 9, Method: frameData, Headers: []Header{{Key: "type", Value: "card"}}, Payload: []byte("{}")}
				if err := ws.Write(ctx, websocket.MessageBinary, frame.Marshal()); err != nil {
					t.Error(err)
					return
				}
				for ctx.Err() == nil {
					if _, _, err := ws.Read(ctx); err != nil {
						return
					}
				}
			})
			tlsServer := httptest.NewTLSServer(mux)
			defer tlsServer.Close()
			customEndpoint = tlsServer.URL
			domain := tc.domain
			if domain == "" {
				domain = tlsServer.URL
			}
			socketURL = "wss" + strings.TrimPrefix(tlsServer.URL, "https") + "/socket"
			if tc.plainSocket {
				plain := httptest.NewServer(mux)
				defer plain.Close()
				socketURL = "ws" + strings.TrimPrefix(plain.URL, "http") + "/socket"
				if tc.domain == "" {
					domain = plain.URL
				}
			}
			client := tlsServer.Client()
			transport := client.Transport.(*http.Transport)
			transport.Proxy = nil
			// Route the official endpoint to the local certificate without disabling TLS verification.
			transport.TLSClientConfig.ServerName = "127.0.0.1"
			transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				if address == strings.TrimPrefix(tc.domain, "https://")+":443" {
					address = tlsServer.Listener.Addr().String()
				}
				return (&net.Dialer{}).DialContext(ctx, network, address)
			}
			got := make(chan bool, 1)
			conn := NewConn(New("cli_fixture", "secret", domain).WithHTTP(client), func(ctx context.Context, _ []byte) (any, error) {
				got <- botcard.FromOfficialConnection(ctx)
				return nil, nil
			}, t.Logf)
			old, stopOld := context.WithCancel(ctx)
			conn.combine(old, "card", 2, 0, []byte("old connection"))
			stopOld()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = conn.once(ctx)
			}()
			defer func() { cancel(); <-done }()
			select {
			case verified := <-got:
				if verified != tc.want {
					t.Fatalf("transport proof = %v, want %v", verified, tc.want)
				}
				if partsLen(conn) != 0 || conn.combine(old, "card", 2, 0, []byte("late part")) != nil || partsLen(conn) != 0 {
					t.Fatal("a partial from the old connection reached the current one")
				}
				assertPartialBytes(t, conn, 0)
			case <-ctx.Done():
				t.Fatal("no callback reached the event handler")
			}
		})
	}
}

// End to end: the ping tick reaps a partial whose rest never arrives, without any new data frame.
func TestConnPingTickSweepsAbandonedParts(t *testing.T) {
	f := newFakeFeishu(t)
	conn := NewConn(New("cli_x", "secret", f.srv.URL),
		func(context.Context, []byte) (any, error) { return nil, nil }, t.Logf)
	var clockMu sync.Mutex
	base := time.Now()
	conn.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return base
	}
	pingTick := make(chan time.Time)
	pingWaits := make(chan time.Duration, 8)
	conn.pingAfter = func(d time.Duration) <-chan time.Time {
		pingWaits <- d
		return pingTick
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go conn.Run(ctx)
	ws := <-f.conns

	// Wait for the initial connect ping to finish and block on the clamped interval.
	select {
	case d := <-pingWaits:
		if d != minPingSec*time.Second {
			t.Fatalf("initial ping wait = %s, want %s", d, minPingSec*time.Second)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial ping")
	}

	// One half of a split event; the other half is never sent.
	f.send(ws, &Frame{SeqID: 1, Service: 9, Method: frameData, Payload: []byte("first"),
		Headers: []Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: "z"}, {Key: "sum", Value: "2"}, {Key: "seq", Value: "0"}}})
	waitFor(t, func() bool { return partsLen(conn) == 1 }, "the first part to be stored")

	// A ping tick that happens strictly AFTER the partial was stored spares it while the clock is
	// still frozen.
	pings := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.pings
	}
	pingsAtStore := pings()
	pingTick <- time.Now()
	select {
	case <-pingWaits:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for post-store ping tick")
	}
	waitFor(t, func() bool { return pings() > pingsAtStore && partsLen(conn) == 1 },
		"a post-store ping to spare the fresh partial")

	// After the lifetime, a later ping tick reaps it even though no data frame arrived.
	clockMu.Lock()
	base = base.Add(partsLifetime + time.Second)
	clockMu.Unlock()
	pingTick <- time.Now()
	select {
	case <-pingWaits:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for expiry ping tick")
	}
	waitFor(t, func() bool { return partsLen(conn) == 0 }, "the ping tick to reap the expired partial")
}

func TestClampPingIntervalAndConfigure(t *testing.T) {
	for _, tc := range []struct {
		sec    int
		want   time.Duration
		wantOK bool
	}{
		{math.MinInt, 0, false},
		{-60, 0, false},
		{-1, 0, false},
		{0, 0, false},
		{1, 10 * time.Second, true},
		{9, 10 * time.Second, true},
		{10, 10 * time.Second, true},
		{90, 90 * time.Second, true},
		{600, 10 * time.Minute, true},
		{601, 10 * time.Minute, true},
		{86400, 10 * time.Minute, true},
		{math.MaxInt32, 10 * time.Minute, true},
		{math.MaxInt, 10 * time.Minute, true},
	} {
		got, ok := clampPingInterval(tc.sec)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("clampPingInterval(%d) = (%s, %v), want (%s, %v)", tc.sec, got, ok, tc.want, tc.wantOK)
		}
		if ok && 2*got+pongGrace <= 0 {
			t.Errorf("clampPingInterval(%d) read deadline overflowed: %s", tc.sec, 2*got+pongGrace)
		}
	}

	c, _ := newTestConn()
	if got := c.pingEvery(); got != defaultPing {
		t.Fatalf("initial ping = %s, want %s", got, defaultPing)
	}
	c.configure(nil)
	c.configure(&clientConfig{PingInterval: 0})
	c.configure(&clientConfig{PingInterval: -5})
	c.configure(&clientConfig{PingInterval: math.MinInt})
	if got := c.pingEvery(); got != defaultPing {
		t.Fatalf("non-positive intervals changed ping to %s, want %s", got, defaultPing)
	}
	c.configure(&clientConfig{PingInterval: 45})
	if got := c.pingEvery(); got != 45*time.Second {
		t.Fatalf("valid interval = %s, want 45s", got)
	}
	c.configure(&clientConfig{PingInterval: 0})
	c.configure(&clientConfig{PingInterval: -1})
	if got := c.pingEvery(); got != 45*time.Second {
		t.Fatalf("non-positive update overwrote active interval to %s, want 45s", got)
	}
	c.configure(&clientConfig{PingInterval: 1})
	if got := c.pingEvery(); got != 10*time.Second {
		t.Fatalf("too-small interval = %s, want 10s", got)
	}
	c.configure(&clientConfig{PingInterval: math.MaxInt})
	if got := c.pingEvery(); got != 10*time.Minute {
		t.Fatalf("math.MaxInt interval = %s, want 10m", got)
	}
}

func TestSanitizeDialError(t *testing.T) {
	t.Run("nil returns nil", func(t *testing.T) {
		if got := sanitizeDialError(nil, nil); got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})

	t.Run("strips signed url.Error and preserves errors.Is and network cause", func(t *testing.T) {
		netErr := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		rawURL := "https://alice:pw@msg-frontier.feishu.cn/ws/v2?ticket=secret-tok&access_key=k123&service_id=9#frag"
		orig := fmt.Errorf("failed to WebSocket dial: %w", &url.Error{Op: "Get", URL: rawURL, Err: netErr})

		got := sanitizeDialError(orig, nil)
		msg := got.Error()
		for _, forbidden := range []string{"secret-tok", "k123", "ticket=", "access_key=", "service_id=", "alice", "pw", "#frag", "?"} {
			if strings.Contains(msg, forbidden) {
				t.Errorf("sanitized error %q leaked %q", msg, forbidden)
			}
		}
		for _, want := range []string{"dial:", "https://msg-frontier.feishu.cn/ws/v2", "dial tcp"} {
			if !strings.Contains(msg, want) {
				t.Errorf("sanitized error %q missing %q", msg, want)
			}
		}
		if !errors.Is(got, syscall.ECONNREFUSED) {
			t.Fatal("lost errors.Is(ECONNREFUSED)")
		}
		var opErr *net.OpError
		if !errors.As(got, &opErr) {
			t.Fatal("lost errors.As(*net.OpError)")
		}
		var ue *url.Error
		if !errors.As(got, &ue) {
			t.Fatal("lost errors.As(*url.Error)")
		}
		if ue.URL != "https://msg-frontier.feishu.cn/ws/v2" {
			t.Fatalf("unwrapped url.Error.URL = %q, want clean URL", ue.URL)
		}
	})

	t.Run("preserves context.Canceled and DeadlineExceeded", func(t *testing.T) {
		for _, sentinel := range []error{context.Canceled, context.DeadlineExceeded} {
			orig := fmt.Errorf("failed to WebSocket dial: %w", &url.Error{
				Op:  "Get",
				URL: "wss://msg-frontier.feishu.cn/ws?ticket=secret-tok&access_key=k123",
				Err: sentinel,
			})
			got := sanitizeDialError(orig, nil)
			if !errors.Is(got, sentinel) {
				t.Fatalf("errors.Is(%v, %v) = false", got, sentinel)
			}
			if strings.Contains(got.Error(), "secret-tok") || strings.Contains(got.Error(), "k123") {
				t.Fatalf("leaked secret: %q", got.Error())
			}
		}
	})

	t.Run("sanitizes IPv6, multiple URLs, malformed escapes and preserves HTTP status", func(t *testing.T) {
		orig := errors.New(`redirect from "http://[::1]:8080/ws?ticket=secret-tok&access_key=k123#f" to wss://user:%ZZ@frontier.feishu.cn/v2?ticket=%ZZsecret&access_key=k123`)
		resp := &http.Response{StatusCode: http.StatusBadGateway}
		got := sanitizeDialError(orig, resp)
		msg := got.Error()
		for _, forbidden := range []string{"secret-tok", "k123", "ticket=", "access_key=", "%ZZ", "user", "#f", "?"} {
			if strings.Contains(msg, forbidden) {
				t.Errorf("sanitized error %q leaked %q", msg, forbidden)
			}
		}
		for _, want := range []string{"HTTP 502", "http://[::1]:8080/ws", "wss://frontier.feishu.cn/v2"} {
			if !strings.Contains(msg, want) {
				t.Errorf("sanitized error %q missing %q", msg, want)
			}
		}
	})

	t.Run("sanitizes Handshake-Status and Handshake-Msg headers", func(t *testing.T) {
		resp := &http.Response{
			StatusCode: http.StatusForbidden,
			Header: http.Header{
				"Handshake-Status": []string{"514\r\nInjected"},
				"Handshake-Msg":    []string{"retry\x00 wss://u:p@frontier.feishu.cn/ws?ticket=secret-tok&access_key=k123 /path?ticket=secret-tok " + strings.Repeat("中", 60)},
			},
		}
		got := sanitizeDialError(errors.New("expected status 101 but got 403"), resp)
		msg := got.Error()
		if !strings.HasPrefix(msg, "handshake: ") {
			t.Fatalf("got %q, want handshake prefix", msg)
		}
		detail := strings.TrimPrefix(msg, "handshake: ")
		if len(detail) > maxHandshakeHeaderBytes {
			t.Fatalf("handshake detail length = %d, want <= %d: %q", len(detail), maxHandshakeHeaderBytes, detail)
		}
		if !utf8.ValidString(detail) {
			t.Fatalf("handshake detail split UTF-8 rune: %q", detail)
		}
		for _, r := range msg {
			if unicode.IsControl(r) {
				t.Fatalf("handshake error contains control rune %U: %q", r, msg)
			}
		}
		for _, forbidden := range []string{"secret-tok", "k123", "ticket=", "access_key=", "u:p", "?"} {
			if strings.Contains(msg, forbidden) {
				t.Errorf("handshake error %q leaked %q", msg, forbidden)
			}
		}
		if !strings.Contains(msg, "514") || !strings.Contains(msg, "wss://frontier.feishu.cn/ws") {
			t.Errorf("handshake error %q lost status or sanitized URL", msg)
		}
		canceled := sanitizeDialError(fmt.Errorf("failed to WebSocket dial: %w", context.Canceled), resp)
		if !errors.Is(canceled, context.Canceled) {
			t.Fatal("handshake error lost errors.Is(context.Canceled)")
		}
	})

	t.Run("control-only Handshake-Status falls back to dial error and errors.Join stays clean", func(t *testing.T) {
		dirtyLeaf := errors.New("upstream wss://u:p@frontier.feishu.cn/ws?ticket=secret-tok rejected")
		joined := errors.Join(
			&url.Error{Op: "Get", URL: "https://u:p@frontier.feishu.cn/ws?access_key=k123", Err: dirtyLeaf},
			context.DeadlineExceeded,
		)
		resp := &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     http.Header{"Handshake-Status": []string{"\r\n\t\x00"}},
		}
		got := sanitizeDialError(joined, resp)
		msg := got.Error()
		if !strings.HasPrefix(msg, "dial: HTTP 503:") {
			t.Fatalf("got %q, want dial: HTTP 503: prefix", msg)
		}
		for _, forbidden := range []string{"secret-tok", "k123", "ticket=", "access_key=", "u:p", "?"} {
			if strings.Contains(msg, forbidden) {
				t.Errorf("sanitized joined error %q leaked %q", msg, forbidden)
			}
		}
		if !errors.Is(got, context.DeadlineExceeded) {
			t.Fatal("lost errors.Is(context.DeadlineExceeded)")
		}
		var ue *url.Error
		if !errors.As(got, &ue) || ue.URL != "https://frontier.feishu.cn/ws" {
			t.Fatalf("unwrapped url.Error = %+v", ue)
		}
	})
}

func TestConnDialFailureSanitizesStateAndLogs(t *testing.T) {
	for _, tc := range []struct {
		name            string
		handshakeHeader bool
		transportFail   bool
		wantSubstrs     []string
	}{
		{
			name:          "transport url.Error",
			transportFail: true,
			wantSubstrs:   []string{"dial:", "/ws/v2"},
		},
		{
			name:        "non-101 HTTP rejection",
			wantSubstrs: []string{"dial:", "502"},
		},
		{
			name:            "handshake headers with query and newlines",
			handshakeHeader: true,
			wantSubstrs:     []string{"handshake:", "514", "wss://frontier.example.com/ws"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var srv *httptest.Server
			mux := http.NewServeMux()
			mux.HandleFunc("POST /callback/ws/endpoint", func(w http.ResponseWriter, r *http.Request) {
				wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/v2?ticket=secret-tok&access_key=k123&service_id=9#frag"
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"URL": wsURL}})
			})
			mux.HandleFunc("GET /ws/v2", func(w http.ResponseWriter, r *http.Request) {
				if tc.handshakeHeader {
					w.Header().Set("Handshake-Status", "514")
					w.Header().Set("Handshake-Msg", "busy wss://user:pw@frontier.example.com/ws?ticket=secret-tok&access_key=k123 /retry?ticket=secret-tok")
				}
				w.WriteHeader(http.StatusBadGateway)
			})
			srv = httptest.NewServer(mux)
			defer srv.Close()

			httpClient := srv.Client()
			if tc.transportFail {
				baseRT := httpClient.Transport
				httpClient = &http.Client{
					Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						if req.URL.Path == "/ws/v2" {
							return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
						}
						return baseRT.RoundTrip(req)
					}),
				}
			}

			var logsMu sync.Mutex
			var logs []string
			logged := make(chan struct{}, 1)
			conn := NewConn(New("cli_x", "secret", srv.URL).WithHTTP(httpClient), nil, func(format string, args ...any) {
				logsMu.Lock()
				logs = append(logs, fmt.Sprintf(format, args...))
				logsMu.Unlock()
				select {
				case logged <- struct{}{}:
				default:
				}
			})

			onceErr := conn.once(t.Context())
			if onceErr == nil {
				t.Fatal("expected dial failure")
			}

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				conn.Run(ctx)
			}()
			select {
			case <-logged:
			case <-time.After(5 * time.Second):
				cancel()
				<-done
				t.Fatal("timed out waiting for Run to log dial failure")
			}
			cancel()
			<-done

			stateErr := conn.State().Error
			logsMu.Lock()
			logText := strings.Join(logs, "\n")
			logsMu.Unlock()

			for label, text := range map[string]string{
				"once error":  onceErr.Error(),
				"state error": stateErr,
				"log output":  logText,
			} {
				if text == "" {
					t.Errorf("%s was empty", label)
				}
				for _, forbidden := range []string{"secret-tok", "k123", "ticket=", "access_key=", "service_id=", "user:pw", "#frag"} {
					if strings.Contains(text, forbidden) {
						t.Errorf("%s leaked %q: %q", label, forbidden, text)
					}
				}
				for _, want := range tc.wantSubstrs {
					if !strings.Contains(text, want) {
						t.Errorf("%s missing %q: %q", label, want, text)
					}
				}
			}
		})
	}
}

func waitFor(t *testing.T, ok func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

type fakeConnClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeConnClock(start time.Time) *fakeConnClock {
	return &fakeConnClock{now: start}
}

func (c *fakeConnClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeConnClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestConnEndpointQuotaPauseSuppressesPolling(t *testing.T) {
	clk := newFakeConnClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	var endpointCalls atomic.Int32
	connected := make(chan struct{}, 1)
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("POST /callback/ws/endpoint", func(w http.ResponseWriter, r *http.Request) {
		n := endpointCalls.Add(1)
		if n <= 2 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": botcodec.CodeMonthlyQuotaExceeded,
				"msg":  "monthly quota exceeded",
			})
			return
		}
		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?service_id=9"
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"URL": wsURL},
		})
	})
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		select {
		case connected <- struct{}{}:
		default:
		}
		_, _, _ = ws.Read(r.Context())
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	client := New("cli_quota", "secret", srv.URL).WithHTTP(srv.Client()).WithNow(clk.Now).WithLogf(t.Logf)
	conn := NewConn(client, nil, t.Logf)
	conn.now = clk.Now
	conn.randInt64N = func(int64) int64 { return 0 }
	waits := make(chan time.Duration, 8)
	resume := make(chan time.Time)
	conn.reconnectAfter = func(d time.Duration) <-chan time.Time {
		waits <- d
		return resume
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// First 99991403 opens the 1h quota pause window.
	select {
	case d := <-waits:
		if d != time.Hour {
			t.Fatalf("first quota wait = %s, want 1h", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first quota pause")
	}
	if got := endpointCalls.Load(); got != 1 {
		t.Fatalf("endpoint calls after first refusal = %d, want 1", got)
	}

	// Premature wake while still inside the pause window must NOT make a wasted HTTP call.
	clk.Advance(30 * time.Minute)
	resume <- clk.Now()
	select {
	case d := <-waits:
		if d != 30*time.Minute {
			t.Fatalf("mid-window quota wait = %s, want 30m", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for mid-window quota wait")
	}
	if got := endpointCalls.Load(); got != 1 {
		t.Fatalf("endpoint calls during active quota pause = %d, want 1", got)
	}

	// Advancing past 1h lets one probe through; a second 99991403 escalates to 2h.
	clk.Advance(30 * time.Minute)
	resume <- clk.Now()
	select {
	case d := <-waits:
		if d != 2*time.Hour {
			t.Fatalf("second quota wait = %s, want 2h", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for second quota pause")
	}
	if got := endpointCalls.Load(); got != 2 {
		t.Fatalf("endpoint calls after second refusal = %d, want 2", got)
	}

	// Advancing past 2h allows the third probe to succeed, connect, and reset the quota ladder.
	clk.Advance(2 * time.Hour)
	resume <- clk.Now()
	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for recovery connection after quota pause")
	}
	if got := endpointCalls.Load(); got != 3 {
		t.Fatalf("endpoint calls after recovery = %d, want 3", got)
	}
	// Verify quota ladder reset back to 1h on recovery.
	client.recordQuotaRefusal()
	if rem := client.quota().Remaining(); rem != time.Hour {
		t.Fatalf("quota pause after recovery = %s, want 1h (ladder reset)", rem)
	}
}

func TestConnPreExistingQuotaPauseCancelsCleanly(t *testing.T) {
	clk := newFakeConnClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	var endpointCalls atomic.Int32
	client := New("cli_pre", "secret", "https://feishu.example.com").WithNow(clk.Now).WithLogf(t.Logf).WithHTTP(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			endpointCalls.Add(1)
			return nil, errors.New("unexpected network call")
		}),
	})
	client.recordQuotaRefusal()

	conn := NewConn(client, nil, t.Logf)
	conn.now = clk.Now
	waits := make(chan time.Duration, 1)
	conn.reconnectAfter = func(d time.Duration) <-chan time.Time {
		waits <- d
		return make(chan time.Time)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.Run(ctx)
	}()

	select {
	case d := <-waits:
		if d != time.Hour {
			t.Fatalf("pre-paused wait = %s, want 1h", d)
		}
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("timed out waiting for pre-paused quota wait")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not exit on ctx cancellation during quota wait")
	}
	if got := endpointCalls.Load(); got != 0 {
		t.Fatalf("endpoint calls while pre-paused = %d, want 0", got)
	}
}

func TestConnEndpointAuthRejectionCooldown(t *testing.T) {
	for _, code := range []int{1000040345, 10003, 10014, 99991660, 99991665} {
		t.Run(fmt.Sprintf("code_%d", code), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": "auth rejected"})
			}))
			defer srv.Close()

			conn := NewConn(New("cli_auth", "bad", srv.URL).WithHTTP(srv.Client()), nil, t.Logf)
			conn.randInt64N = func(int64) int64 { return 0 }
			waits := make(chan time.Duration, 4)
			conn.reconnectAfter = func(d time.Duration) <-chan time.Time {
				waits <- d
				return make(chan time.Time)
			}

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				conn.Run(ctx)
			}()

			select {
			case d := <-waits:
				if d != botcodec.WSAuthRejectionCooldown {
					t.Fatalf("auth rejection wait = %s, want %s", d, botcodec.WSAuthRejectionCooldown)
				}
			case <-time.After(5 * time.Second):
				cancel()
				<-done
				t.Fatal("timed out waiting for auth rejection cooldown")
			}
			cancel()
			<-done
			if got := calls.Load(); got != 1 {
				t.Fatalf("endpoint calls = %d, want 1", got)
			}
		})
	}
}

func TestConnEndpoint429RetryAfterAndReset(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		body    string
		want    time.Duration
	}{
		{
			name:    "Retry-After delta seconds on non-JSON 429",
			headers: map[string]string{"Retry-After": "45"},
			body:    "<html>too many requests</html>",
			want:    45 * time.Second,
		},
		{
			name:    "X-Ogw-Ratelimit-Reset on JSON 429",
			headers: map[string]string{"X-Ogw-Ratelimit-Reset": "35"},
			body:    `{"code":99991400,"msg":"rate limited"}`,
			want:    35 * time.Second,
		},
		{
			name:    "longer Retry-After beats X-Ogw-Ratelimit-Reset",
			headers: map[string]string{"Retry-After": "90", "X-Ogw-Ratelimit-Reset": "15"},
			body:    `{}`,
			want:    90 * time.Second,
		},
		{
			name:    "huge Retry-After is capped without overflow",
			headers: map[string]string{"Retry-After": "9999999999999999999999"},
			body:    `{"code":99991400,"msg":"rate limited"}`,
			want:    botcodec.WSMaxRetryAfterWait,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			conn := NewConn(New("cli_429", "secret", srv.URL).WithHTTP(srv.Client()), nil, t.Logf)
			conn.randInt64N = func(int64) int64 { return 0 }
			waits := make(chan time.Duration, 2)
			conn.reconnectAfter = func(d time.Duration) <-chan time.Time {
				waits <- d
				return make(chan time.Time)
			}

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				conn.Run(ctx)
			}()

			select {
			case d := <-waits:
				if d != tc.want {
					t.Fatalf("429 reconnect wait = %s, want %s", d, tc.want)
				}
			case <-time.After(5 * time.Second):
				cancel()
				<-done
				t.Fatal("timed out waiting for 429 reconnect delay")
			}
			cancel()
			<-done
		})
	}
}

func TestConnServerReconnectPolicyAppliedOnReconnect(t *testing.T) {
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("POST /callback/ws/endpoint", func(w http.ResponseWriter, r *http.Request) {
		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?service_id=9"
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"URL": wsURL,
				"ClientConfig": map[string]any{
					"PingInterval":      30,
					"ReconnectInterval": 25,
					"ReconnectNonce":    12,
				},
			},
		})
	})
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		// Immediately close so Conn.Run enters the reconnect wait path.
		_ = ws.Close(websocket.StatusGoingAway, "restart")
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	conn := NewConn(New("cli_policy", "secret", srv.URL).WithHTTP(srv.Client()), nil, t.Logf)
	var gotNonceWindow atomic.Int64
	conn.randInt64N = func(n int64) int64 {
		gotNonceWindow.Store(n)
		return n / 2
	}
	waits := make(chan time.Duration, 2)
	conn.reconnectAfter = func(d time.Duration) <-chan time.Time {
		waits <- d
		return make(chan time.Time)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.Run(ctx)
	}()

	select {
	case d := <-waits:
		want := 25*time.Second + 6*time.Second
		if d != want {
			t.Fatalf("reconnect wait = %s, want %s (25s interval + 6s half-nonce)", d, want)
		}
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("timed out waiting for reconnect wait")
	}
	cancel()
	<-done

	if got := time.Duration(gotNonceWindow.Load()); got != 12*time.Second {
		t.Fatalf("nonce window passed to RNG = %s, want 12s", got)
	}
	// A pong carrying only PingInterval must preserve the configured reconnect policy.
	conn.configure(&clientConfig{PingInterval: 60})
	gotInterval, gotNonce := conn.reconnectPolicy()
	if gotInterval != 25*time.Second || gotNonce != 12*time.Second {
		t.Fatalf("reconnect policy after ping-only update = (%s, %s), want (25s, 12s)", gotInterval, gotNonce)
	}
}

func TestConnEndpointTransportErrorSanitized(t *testing.T) {
	netErr := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	dirtyURL := "https://alice:pw@open.example.com/callback/ws/endpoint?ticket=secret-tok&access_key=k123#frag"
	client := New("cli_san", "secret", "https://open.example.com").WithHTTP(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, &url.Error{Op: "Post", URL: dirtyURL, Err: netErr}
		}),
	})

	var logsMu sync.Mutex
	var logs []string
	waits := make(chan time.Duration, 2)
	conn := NewConn(client, nil, func(format string, args ...any) {
		logsMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logsMu.Unlock()
	})
	conn.randInt64N = func(int64) int64 { return 0 }
	conn.reconnectAfter = func(d time.Duration) <-chan time.Time {
		waits <- d
		return make(chan time.Time)
	}

	_, _, _, err := conn.endpoint(t.Context())
	if err == nil {
		t.Fatal("expected transport error from endpoint()")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("endpoint() error lost errors.Is(ECONNREFUSED): %v", err)
	}
	var opErr *net.OpError
	if !errors.As(err, &opErr) {
		t.Fatalf("endpoint() error lost errors.As(*net.OpError): %v", err)
	}
	var ue *url.Error
	if !errors.As(err, &ue) || ue.URL != "https://open.example.com/callback/ws/endpoint" {
		t.Fatalf("endpoint() unwrapped url.Error = %+v", ue)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.Run(ctx)
	}()
	select {
	case <-waits:
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("timed out waiting for Run reconnect wait")
	}
	cancel()
	<-done

	logsMu.Lock()
	logText := strings.Join(logs, "\n")
	logsMu.Unlock()
	for label, text := range map[string]string{
		"endpoint error": err.Error(),
		"state error":    conn.State().Error,
		"log output":     logText,
	} {
		for _, forbidden := range []string{"secret-tok", "k123", "ticket=", "access_key=", "alice", "pw", "#frag", "?"} {
			if strings.Contains(text, forbidden) {
				t.Errorf("%s leaked %q: %q", label, forbidden, text)
			}
		}
		if !strings.Contains(text, "https://open.example.com/callback/ws/endpoint") {
			t.Errorf("%s lost sanitized URL: %q", label, text)
		}
	}
}

type rotatingEndpointSource struct {
	mu    sync.Mutex
	calls int
	fn    func(call int) (string, time.Duration, error)
}

func (s *rotatingEndpointSource) TenantToken(context.Context) (string, time.Duration, error) {
	return "tok", time.Hour, nil
}

func (s *rotatingEndpointSource) Endpoint(context.Context) (string, time.Duration, error) {
	s.mu.Lock()
	s.calls++
	n := s.calls
	s.mu.Unlock()
	return s.fn(n)
}

func TestConnTokenSourceQuotaAndAuthCooldownRecovery(t *testing.T) {
	clk := newFakeConnClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	connected := make(chan struct{}, 1)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		select {
		case connected <- struct{}{}:
		default:
		}
		_, _, _ = ws.Read(r.Context())
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?service_id=9"
	src := &rotatingEndpointSource{
		fn: func(call int) (string, time.Duration, error) {
			switch call {
			case 1:
				return "", 0, &APIError{Op: "endpoint", Code: 1000040345, Msg: "rotated secret rejected"}
			case 2:
				return "", 0, &APIError{Op: "endpoint", Code: botcodec.CodeMonthlyQuotaExceeded, Msg: "quota"}
			default:
				return wsURL, 30 * time.Second, nil
			}
		},
	}

	client := NewWithTokens("cli_ts", src, srv.URL).WithHTTP(srv.Client()).WithNow(clk.Now).WithLogf(t.Logf)
	conn := NewConn(client, nil, t.Logf)
	conn.now = clk.Now
	conn.randInt64N = func(int64) int64 { return 0 }
	waits := make(chan time.Duration, 4)
	resume := make(chan time.Time)
	conn.reconnectAfter = func(d time.Duration) <-chan time.Time {
		waits <- d
		return resume
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Call 1: auth rejection -> bounded 10m cooldown (not permanent stop, so rotation can recover).
	select {
	case d := <-waits:
		if d != botcodec.WSAuthRejectionCooldown {
			t.Fatalf("tokenSource auth wait = %s, want %s", d, botcodec.WSAuthRejectionCooldown)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auth cooldown")
	}

	// Call 2: 99991403 -> opens 1h quota pause.
	clk.Advance(botcodec.WSAuthRejectionCooldown)
	resume <- clk.Now()
	select {
	case d := <-waits:
		if d != time.Hour {
			t.Fatalf("tokenSource quota wait = %s, want 1h", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for quota pause")
	}

	// Call 3: after quota pause clears, dynamic tokenSource recovers and connects.
	clk.Advance(time.Hour)
	resume <- clk.Now()
	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for tokenSource recovery connection")
	}
}
