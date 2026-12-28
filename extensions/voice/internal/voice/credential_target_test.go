package voice

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

// credentialServer accepts one WebSocket and records the credential header it received.
func credentialServer(t *testing.T, headerName string) (*httptest.Server, func() string) {
	t.Helper()
	var got string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get(headerName)
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		_, _, _ = c.Read(context.Background())
		_ = c.CloseNow()
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, func() string { return got }
}

func wsURL(srv *httptest.Server) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

// Each entry's key is presented only to its own address, as Bearer for the live dialect and X-Api-Key for volc.
func TestDialSendsEachKeyOnlyToItsService(t *testing.T) {
	one, gotOne := credentialServer(t, "Authorization")
	two, gotTwo := credentialServer(t, "Authorization")
	volcSrv, gotVolc := credentialServer(t, "X-Api-Key")

	raw := json.RawMessage(`{"services":[
		{"_id":"a","kind":"live","url":"` + wsURL(one) + `/v1/live"},
		{"_id":"b","kind":"live","url":"` + wsURL(two) + `/v1/live"},
		{"_id":"v","kind":"volc","url":"` + wsURL(volcSrv) + `/api/v3/duplex/realtime/dialogue"}]}`)
	cfg, err := parseSettings(raw, map[string]string{"a": "key-a", "b": "key-b", "v": "volc-key"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range cfg.Providers {
		w := newWire(p.Dialect)
		ctx, cancel := context.WithCancel(context.Background())
		up, err := dialUpstream(ctx, &p, w, p.defaultModel())
		if err != nil {
			t.Fatalf("dial %s: %v", p.ID, err)
		}
		cancel()
		_ = up.CloseNow()
	}
	if gotOne() != "Bearer key-a" {
		t.Fatalf("service a got %q", gotOne())
	}
	if gotTwo() != "Bearer key-b" {
		t.Fatalf("service b got %q", gotTwo())
	}
	if gotVolc() != "volc-key" || strings.Contains(gotVolc(), "Bearer") {
		t.Fatalf("volc got %q, want X-Api-Key only", gotVolc())
	}
}
