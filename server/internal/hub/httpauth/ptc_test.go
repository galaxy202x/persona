package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A ptc_ principal reaches the integration routes only, is relayed only to the manager that vouched for it, and the
// relay headers come only from that verdict (synthetic ids).
func TestPTCRelayBoundary(t *testing.T) {
	for _, r := range assistantwire.ProjectTodoRoutes {
		if !PTCRouteAllowed(r) {
			t.Fatalf("%s not allowed", r)
		}
	}
	for _, r := range []string{"GET /api/v1/todos", "PATCH /api/v1/todos/{id}", "POST /api/v1/assistant/conversations", ""} {
		if PTCRouteAllowed(r) {
			t.Fatalf("%q allowed to a ptc_ credential", r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc(assistantwire.RouteProjectTodoScope, func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /api/v1/todos", func(http.ResponseWriter, *http.Request) {})
	if PTCRouteRefused(mux, httptest.NewRequest("GET", "/api/v1/project-todos/ptb_0000000000000001/scope", nil)) ||
		!PTCRouteRefused(mux, httptest.NewRequest("GET", "/api/v1/todos", nil)) || !PTCRouteRefused(nil, httptest.NewRequest("GET", "/x", nil)) {
		t.Fatal("route refusal")
	}
	got := http.Header{}
	set := func(k, v string) {
		if v != "" {
			got.Set(k, v)
		}
	}
	var none *PTCVerdict
	none.RelayHeaders("mgr-synth", set)
	(&PTCVerdict{OK: false, CredentialID: "x"}).RelayHeaders("mgr-synth", set)
	if len(got) != 0 {
		t.Fatalf("no verdict, headers: %v", got)
	}
	(&PTCVerdict{OK: true, CredentialID: "ptk_0000000000000001", Generation: 3, Role: "writer", BindingID: "ptb_0000000000000001"}).RelayHeaders("mgr-synth", set)
	want := map[string]string{assistantwire.ProjectTodoCredentialHeader: "ptk_0000000000000001", assistantwire.ProjectTodoGenerationHeader: "3",
		assistantwire.ProjectTodoRoleHeader: "writer", assistantwire.ProjectTodoBindingHeader: "ptb_0000000000000001", assistantwire.ProjectTodoManagerHeader: "mgr-synth"}
	for k, v := range want {
		if got.Get(k) != v {
			t.Fatalf("%s = %q, want %q", k, got.Get(k), v)
		}
	}
	if len(got) != len(want) || !IsPTCToken("ptc_00") || IsPTCToken("jd_00") {
		t.Fatalf("headers %v", got)
	}
	// Only a ptc_ principal is relayed, and only to its manager.
	var to string
	h := PTCOnly(func(r *http.Request) (string, bool) { return r.Header.Get("m"), r.Header.Get("m") != "" },
		func(_ http.ResponseWriter, _ *http.Request, id string) { to = id })
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 403 || to != "" {
		t.Fatalf("non-ptc relayed: %d %q", rec.Code, to)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("m", "mgr-synth")
	h(httptest.NewRecorder(), req)
	if to != "mgr-synth" {
		t.Fatalf("relayed to %q", to)
	}
}

// fakeCaller answers project_todo.authorize as a manager would: yes, no, or a call error.
type fakeCaller struct {
	yes bool
	err error
}

func (c *fakeCaller) Call(_ context.Context, method string, params, out any) error {
	if method != assistantwire.MethodProjectTodoAuthorize {
		return errors.New("method " + method)
	}
	if c.err != nil {
		return c.err
	}
	if q := params.(assistantwire.ProjectTodoAuthorize); q.Hash != hashHex("ptc_x") {
		return errors.New("hash " + q.Hash)
	}
	raw, _ := json.Marshal(PTCVerdict{OK: c.yes, CredentialID: "ptk_1"})
	return json.Unmarshal(raw, out)
}

func TestPTCAsk(t *testing.T) {
	ctx := context.Background()
	offline := errors.New("offline")
	managers := func(context.Context) []string { return []string{"a", "b", "c"} }
	isOffline := func(err error) bool { return errors.Is(err, offline) }
	run := func(conns map[string]*fakeCaller) (*PTCVerdict, string, error) {
		return PTCAsk(ctx, "ptc_x", managers, func(id string) *fakeCaller { return conns[id] }, isOffline)
	}
	if v, id, err := run(map[string]*fakeCaller{"b": {yes: true}, "c": {}}); v == nil || id != "b" || err != nil {
		t.Fatalf("yes from b (a not connected): %v %q %v", v, id, err)
	}
	if v, _, err := run(map[string]*fakeCaller{"a": {err: offline}, "b": {}, "c": {}}); v != nil || err != nil {
		t.Fatalf("all no, one offline: %v %v", v, err)
	}
	if v, _, err := run(map[string]*fakeCaller{"a": {err: errors.New("timeout")}, "b": {}}); v != nil || err == nil {
		t.Fatalf("unsure: %v %v", v, err)
	}
}
