package upgradetest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CheckManagerReads drives the real HTTP and Link admission paths in a synctest bubble.
func CheckManagerReads(t *testing.T, forward func(http.ResponseWriter, *http.Request, string), link http.HandlerFunc, connect func(*rpc.Peer, int64), report func()) {
	t.Helper()
	const id = assistantwire.AssistantID
	request := func(ctx context.Context, method, owner string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		if owner == "" {
			link(w, httptest.NewRequestWithContext(ctx, method, "/api/v1/link", nil))
		} else {
			forward(w, httptest.NewRequestWithContext(ctx, method, "/api/v1/assistant", nil), owner)
		}
		return w
	}
	offline := func(w *httptest.ResponseRecorder, start time.Time, want time.Duration) {
		t.Helper()
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), assistantwire.CodeAssistantOffline) || time.Since(start) != want {
			t.Fatalf("got %d %s after %s, want assistant_offline after %s", w.Code, w.Body, time.Since(start), want)
		}
	}
	ctx := t.Context()
	start := time.Now()
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		offline(request(ctx, method, id), start, 0)
	}
	offline(request(ctx, "GET", "other"), start, 0)
	const readers = 8
	for epoch, name := range []string{"returning", "replacement"} {
		if epoch > 0 {
			connect(nil, 0)
			synctest.Sleep(time.Second)
		}
		reads := make(chan *httptest.ResponseRecorder, readers)
		for range readers {
			go func() { reads <- request(ctx, "GET", id) }()
		}
		device := make(chan *httptest.ResponseRecorder, 1)
		go func() { device <- request(ctx, "GET", "") }()
		synctest.Wait()
		if len(reads) != 0 || len(device) != 0 {
			t.Fatalf("%s: reads or Link admission finished before reconnect", name)
		}
		var calls atomic.Int32
		peer, _ := TestRPCPair(t, nil, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == assistantwire.MethodHTTP {
				calls.Add(1)
			}
			return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(name)}, nil
		}, nil)
		connect(peer, int64(epoch+1))
		synctest.Wait()
		if len(device) != 0 {
			t.Fatal("Link used a previous connection's inventory")
		}
		for range readers {
			if w := <-reads; w.Code != http.StatusOK || w.Body.String() != name {
				t.Fatalf("read = %d %s, want %s", w.Code, w.Body, name)
			}
		}
		if calls.Load() != readers {
			t.Fatalf("manager received %d requests, want %d", calls.Load(), readers)
		}
		report()
		// No upgrade headers: reaching the WebSocket handshake proves admission succeeded.
		if w := <-device; w.Code != http.StatusUpgradeRequired {
			t.Fatalf("Link after report = %d %s", w.Code, w.Body)
		}
	}
	checkInterruptedWrites(t, request, connect)
	connect(nil, 0)
	synctest.Sleep(time.Second)
	for _, owner := range []string{id, ""} {
		start = time.Now()
		canceled, cancel := context.WithCancel(ctx)
		time.AfterFunc(time.Millisecond, cancel)
		offline(request(canceled, "GET", owner), start, time.Millisecond)
		start = time.Now()
		offline(request(ctx, "GET", owner), start, hubedge.ManagerWait)
	}
	synctest.Sleep(hubedge.DefaultChildHandoverHold)
	start = time.Now()
	offline(request(ctx, "GET", id), start, 0)
	offline(request(ctx, "GET", ""), start, 0)
}

// Lose the reply after dispatch, with a replacement already available for an erroneous retry.
func checkInterruptedWrites(t *testing.T, request func(context.Context, string, string) *httptest.ResponseRecorder, connect func(*rpc.Peer, int64)) {
	t.Helper()
	var calls atomic.Int32
	replacement, _ := TestRPCPair(t, nil, func(context.Context, string, json.RawMessage) (any, error) {
		calls.Add(1)
		return assistantwire.HTTPResponse{Status: http.StatusOK}, nil
	}, nil)
	for i, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		epoch := int64(3 + 2*i)
		entered := make(chan struct{}, 1)
		first, _ := TestRPCPair(t, nil, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			calls.Add(1)
			entered <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		}, nil)
		connect(first, epoch)
		result := make(chan *httptest.ResponseRecorder, 1)
		go func() { result <- request(t.Context(), method, assistantwire.AssistantID) }()
		<-entered
		connect(replacement, epoch+1)
		first.Close(io.EOF)
		if w := <-result; w.Code != http.StatusServiceUnavailable || calls.Load() != int32(i+1) {
			t.Fatalf("%s after a lost reply: status %d, total dispatches %d", method, w.Code, calls.Load())
		}
	}
}
