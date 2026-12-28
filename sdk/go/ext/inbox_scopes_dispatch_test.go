package ext

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type inboxScopeTestKey struct{}

// Empty, absent and null params and unknown contributions are rejected with the
// documented codes before any provider callback runs.
func TestInboxScopeRejectsEmptyNullAndUnknownInputs(t *testing.T) {
	var calls atomic.Int32
	s := &server{prog: Program{ID: "example", Version: "1.0.0", InboxScopes: map[string]InboxScopes{
		"agents": {
			List: func(context.Context, wire.InboxScopeListParams) (wire.InboxScopeListResult, error) {
				calls.Add(1)
				return wire.InboxScopeListResult{}, nil
			},
			Channels: func(context.Context, wire.InboxScopeChannelsParams) (wire.InboxScopeChannelsResult, error) {
				calls.Add(1)
				return wire.InboxScopeChannelsResult{}, nil
			},
		},
	}}}
	s.initialized.Store(true)
	ctx := context.Background()

	expectCode := func(method string, raw json.RawMessage, code, message string) {
		t.Helper()
		_, err := s.handle(ctx, method, raw)
		var remote *Error
		if !errors.As(err, &remote) || remote.Code != code {
			t.Fatalf("%s params %q: err = %#v, want code %q", method, raw, err, code)
		}
		if message != "" && remote.Message != message {
			t.Fatalf("%s params %q: message = %q, want %q", method, raw, remote.Message, message)
		}
	}

	for _, raw := range []json.RawMessage{nil, json.RawMessage(``), json.RawMessage(`{`), json.RawMessage(`[]`), json.RawMessage(`"x"`), json.RawMessage(`{"contribution":123}`)} {
		expectCode("inbox_scope.list", raw, "invalid", "")
	}
	for _, raw := range []json.RawMessage{nil, json.RawMessage(``), json.RawMessage(`{`), json.RawMessage(`{"scope":1}`)} {
		expectCode("inbox_scope.channels", raw, "invalid", "")
	}
	for _, method := range []string{"inbox_scope.list", "inbox_scope.channels"} {
		expectCode(method, json.RawMessage(`null`), wire.ErrorCodeNoContribution, "no contribution ")
		expectCode(method, json.RawMessage(`{}`), wire.ErrorCodeNoContribution, "no contribution ")
		expectCode(method, json.RawMessage(`{"contribution":null}`), wire.ErrorCodeNoContribution, "no contribution ")
		expectCode(method, json.RawMessage(`{"contribution":""}`), wire.ErrorCodeNoContribution, "no contribution ")
		expectCode(method, json.RawMessage(`{"contribution":" agents "}`), wire.ErrorCodeNoContribution, "no contribution  agents ")
		expectCode(method, json.RawMessage(`{"contribution":"AGENTS"}`), wire.ErrorCodeNoContribution, "no contribution AGENTS")
	}
	expectCode("inbox_scope.items", json.RawMessage(`{"contribution":"agents"}`), wire.ErrorCodeUnknownMethod, "unknown method inbox_scope.items")
	expectCode("inbox_scope.", json.RawMessage(`{"contribution":"agents"}`), wire.ErrorCodeUnknownMethod, "unknown method inbox_scope.")
	if calls.Load() != 0 {
		t.Fatalf("provider callbacks ran %d times for rejected requests", calls.Load())
	}
}

// The handler context reaches providers unchanged and cancellation propagates
// while List and Channels are blocked.
func TestInboxScopeContextCancellationPropagates(t *testing.T) {
	entered := make(chan string, 2)
	checkMarker := func(ctx context.Context) error {
		if got, _ := ctx.Value(inboxScopeTestKey{}).(string); got != "marker" {
			return errors.New("context value lost")
		}
		return nil
	}
	s := &server{prog: Program{ID: "example", Version: "1.0.0", InboxScopes: map[string]InboxScopes{
		"agents": {
			List: func(ctx context.Context, _ wire.InboxScopeListParams) (wire.InboxScopeListResult, error) {
				if err := checkMarker(ctx); err != nil {
					return wire.InboxScopeListResult{}, err
				}
				entered <- "list"
				<-ctx.Done()
				return wire.InboxScopeListResult{}, ctx.Err()
			},
			Channels: func(ctx context.Context, _ wire.InboxScopeChannelsParams) (wire.InboxScopeChannelsResult, error) {
				if err := checkMarker(ctx); err != nil {
					return wire.InboxScopeChannelsResult{}, err
				}
				entered <- "channels"
				<-ctx.Done()
				return wire.InboxScopeChannelsResult{}, ctx.Err()
			},
		},
	}}}
	s.initialized.Store(true)

	for _, tc := range []struct {
		name   string
		method string
		params json.RawMessage
	}{
		{"list", "inbox_scope.list", json.RawMessage(`{"contribution":"agents"}`)},
		{"channels", "inbox_scope.channels", json.RawMessage(`{"contribution":"agents","scope":"s1"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), inboxScopeTestKey{}, "marker"))
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, err := s.handle(ctx, tc.method, tc.params)
				result <- err
			}()
			if got := awaitTestValue(t, entered, "provider entry"); got != tc.name {
				t.Fatalf("provider entry = %q", got)
			}
			cancel()
			err := awaitTestValue(t, result, "cancelled handler result")
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled %s err = %#v, want context.Canceled", tc.name, err)
			}
		})
	}
}

// Two blocked providers are released in reverse arrival order; each caller gets
// its own answer, and concurrent callers never mix up results.
func TestInboxScopeConcurrentOrderedRelease(t *testing.T) {
	arrivals := make(chan string, 2)
	listRelease := make(chan struct{})
	channelsRelease := make(chan struct{})
	closeList := onceClose(listRelease)
	closeChannels := onceClose(channelsRelease)
	t.Cleanup(closeList)
	t.Cleanup(closeChannels)

	s := &server{prog: Program{ID: "example", Version: "1.0.0", InboxScopes: map[string]InboxScopes{
		"agents": {
			List: func(context.Context, wire.InboxScopeListParams) (wire.InboxScopeListResult, error) {
				arrivals <- "list"
				<-listRelease
				return wire.InboxScopeListResult{Scopes: []wire.InboxScope{{ID: "list-scope", Name: "List"}}}, nil
			},
			Channels: func(_ context.Context, req wire.InboxScopeChannelsParams) (wire.InboxScopeChannelsResult, error) {
				arrivals <- "channels"
				<-channelsRelease
				return wire.InboxScopeChannelsResult{Channels: []wire.InboxScopeChannel{{Source: "mail", ID: wire.InboxScopeChannelID(req.Scope)}}}, nil
			},
		},
	}}}
	s.initialized.Store(true)

	type outcome struct {
		kind string
		val  any
		err  error
	}
	results := make(chan outcome, 2)
	go func() {
		res, err := s.handle(context.Background(), "inbox_scope.list", json.RawMessage(`{"contribution":"agents"}`))
		results <- outcome{"list", res, err}
	}()
	go func() {
		res, err := s.handle(context.Background(), "inbox_scope.channels", json.RawMessage(`{"contribution":"agents","scope":"s1"}`))
		results <- outcome{"channels", res, err}
	}()
	first := awaitTestValue(t, arrivals, "first arrival")
	second := awaitTestValue(t, arrivals, "second arrival")
	if first == second {
		t.Fatalf("duplicate arrival %q", first)
	}
	// Release the provider that arrived last first, then the first one.
	releaseOrder := []string{second, first}
	for _, who := range releaseOrder {
		if who == "list" {
			closeList()
		} else {
			closeChannels()
		}
	}
	for range 2 {
		got := awaitTestValue(t, results, "provider result")
		if got.err != nil {
			t.Fatalf("%s failed: %v", got.kind, got.err)
		}
		switch got.kind {
		case "list":
			res, ok := got.val.(wire.InboxScopeListResult)
			if !ok || len(res.Scopes) != 1 || res.Scopes[0].ID != "list-scope" {
				t.Fatalf("list result = %#v", got.val)
			}
		case "channels":
			res, ok := got.val.(wire.InboxScopeChannelsResult)
			if !ok || len(res.Channels) != 1 || res.Channels[0].ID != "s1" {
				t.Fatalf("channels result = %#v", got.val)
			}
		default:
			t.Fatalf("unexpected kind %q", got.kind)
		}
	}

	// Fan out concurrent calls through a stateless echo server and verify each answer
	// echoes the request's own scope.
	echo := &server{prog: Program{ID: "example", Version: "1.0.0", InboxScopes: map[string]InboxScopes{
		"agents": {
			Channels: func(_ context.Context, req wire.InboxScopeChannelsParams) (wire.InboxScopeChannelsResult, error) {
				return wire.InboxScopeChannelsResult{Channels: []wire.InboxScopeChannel{{Source: "mail", ID: wire.InboxScopeChannelID(req.Scope)}}}, nil
			},
		},
	}}}
	echo.initialized.Store(true)
	const workers = 20
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			scope := "scope-" + string(rune('a'+i%26)) + string(rune('0'+i/26))
			res, err := echo.handle(context.Background(), "inbox_scope.channels", json.RawMessage(`{"contribution":"agents","scope":"`+scope+`"}`))
			if err != nil {
				errs <- err
				return
			}
			out, ok := res.(wire.InboxScopeChannelsResult)
			if !ok || len(out.Channels) != 1 || string(out.Channels[0].ID) != scope {
				errs <- errors.New("channel result did not echo request scope " + scope)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// TestInboxScopeBoundedDispatchProperty compares inbox_scope dispatch against a
// small model over random methods, contributions, scopes and malformed params.
func TestInboxScopeBoundedDispatchProperty(t *testing.T) {
	handlers := map[string]InboxScopes{
		"agents": {
			List: func(context.Context, wire.InboxScopeListParams) (wire.InboxScopeListResult, error) {
				return wire.InboxScopeListResult{Scopes: []wire.InboxScope{{ID: "agents", Name: "list"}}}, nil
			},
			Channels: func(_ context.Context, req wire.InboxScopeChannelsParams) (wire.InboxScopeChannelsResult, error) {
				return wire.InboxScopeChannelsResult{Channels: []wire.InboxScopeChannel{{Source: "mail", ID: wire.InboxScopeChannelID(req.Scope)}}}, nil
			},
		},
		"list_only": {
			List: func(context.Context, wire.InboxScopeListParams) (wire.InboxScopeListResult, error) {
				return wire.InboxScopeListResult{Scopes: []wire.InboxScope{{ID: "list_only", Name: "only"}}}, nil
			},
		},
		"channels_only": {
			Channels: func(_ context.Context, req wire.InboxScopeChannelsParams) (wire.InboxScopeChannelsResult, error) {
				return wire.InboxScopeChannelsResult{Channels: []wire.InboxScopeChannel{{Source: "chat", ID: wire.InboxScopeChannelID(req.Scope)}}}, nil
			},
		},
		"zero": {},
	}
	s := &server{prog: Program{ID: "example", Version: "1.0.0", InboxScopes: handlers}}
	s.initialized.Store(true)

	methods := []string{"list", "channels", "other", ""}
	contributions := []string{"agents", "list_only", "channels_only", "zero", "missing", "", " agents", "AGENTS"}
	scopes := []string{"", "s1", "s/2", "unknown"}
	malformed := []string{`{`, `[]`, `"x"`, `{"contribution":123}`, `{"scope":`}

	const seeds = 16
	const iterations = 50
	var listOK, channelsOK, noContribution, invalid, unknownMethod int
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		for iter := 0; iter < iterations; iter++ {
			method := methods[rng.Intn(len(methods))]
			fullMethod := "inbox_scope." + method
			ctx := context.Background()
			if method != "list" && method != "channels" {
				raw, err := json.Marshal(map[string]string{"contribution": "agents", "scope": "s1"})
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.handle(ctx, fullMethod, raw)
				var remote *Error
				if !errors.As(err, &remote) || remote.Code != wire.ErrorCodeUnknownMethod {
					t.Fatalf("seed %d iter %d: %s err = %#v, want unknown_method", seed, iter, fullMethod, err)
				}
				unknownMethod++
				continue
			}
			if rng.Intn(6) == 0 {
				raw := json.RawMessage(malformed[rng.Intn(len(malformed))])
				_, err := s.handle(ctx, fullMethod, raw)
				var remote *Error
				if !errors.As(err, &remote) || remote.Code != "invalid" {
					t.Fatalf("seed %d iter %d: %s %s err = %#v, want invalid", seed, iter, fullMethod, raw, err)
				}
				invalid++
				continue
			}
			contribution := contributions[rng.Intn(len(contributions))]
			scope := scopes[rng.Intn(len(scopes))]
			raw, err := json.Marshal(map[string]string{"contribution": contribution, "scope": scope})
			if err != nil {
				t.Fatal(err)
			}
			res, err := s.handle(ctx, fullMethod, raw)
			entry, known := handlers[contribution]
			switch method {
			case "list":
				if known && entry.List != nil {
					out, ok := res.(wire.InboxScopeListResult)
					if err != nil || !ok || len(out.Scopes) == 0 {
						t.Fatalf("seed %d iter %d: list %q = %#v, %v", seed, iter, contribution, res, err)
					}
					listOK++
				} else {
					var remote *Error
					if !errors.As(err, &remote) || remote.Code != wire.ErrorCodeNoContribution {
						t.Fatalf("seed %d iter %d: list %q err = %#v, want no_contribution", seed, iter, contribution, err)
					}
					noContribution++
				}
			case "channels":
				if known && entry.Channels != nil {
					out, ok := res.(wire.InboxScopeChannelsResult)
					if err != nil || !ok || len(out.Channels) != 1 || string(out.Channels[0].ID) != scope {
						t.Fatalf("seed %d iter %d: channels %q/%q = %#v, %v", seed, iter, contribution, scope, res, err)
					}
					channelsOK++
				} else {
					var remote *Error
					if !errors.As(err, &remote) || remote.Code != wire.ErrorCodeNoContribution {
						t.Fatalf("seed %d iter %d: channels %q err = %#v, want no_contribution", seed, iter, contribution, err)
					}
					noContribution++
				}
			}
		}
	}
	for name, count := range map[string]int{
		"list success":     listOK,
		"channels success": channelsOK,
		"no_contribution":  noContribution,
		"invalid params":   invalid,
		"unknown method":   unknownMethod,
	} {
		if count == 0 {
			t.Fatalf("property test did not exercise %s", name)
		}
	}
}
