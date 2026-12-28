package ext

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type callsTestKey struct{}

// Method decoding boundaries: null and whitespace-padded objects decode, while
// malformed JSON is refused with the "params: " message before the handler runs.
func TestMethodAndContributionBoundaries(t *testing.T) {
	type params struct {
		Contribution string `json:"contribution"`
		Limit        int    `json:"limit"`
	}
	type result struct{ Limit int }
	t.Run("null and padded params", func(t *testing.T) {
		var seen []params
		fn := Method(func(_ context.Context, p params) (result, error) {
			seen = append(seen, p)
			return result{Limit: p.Limit}, nil
		})
		if res, err := fn(context.Background(), json.RawMessage(`null`)); err != nil || res != (result{}) {
			t.Fatalf("null params: %+v, %v", res, err)
		}
		if res, err := fn(context.Background(), json.RawMessage("  {\"limit\": 7}  ")); err != nil || res != (result{Limit: 7}) {
			t.Fatalf("padded params: %+v, %v", res, err)
		}
		if !reflect.DeepEqual(seen, []params{{}, {Limit: 7}}) {
			t.Fatalf("handler saw %+v", seen)
		}
	})
	t.Run("malformed params refused", func(t *testing.T) {
		called := false
		fn := Method(func(_ context.Context, _ params) (result, error) {
			called = true
			return result{}, nil
		})
		for _, raw := range []string{`{`, `[]`, `"str"`, `{"limit":"bad"}`} {
			_, err := fn(context.Background(), json.RawMessage(raw))
			var remote *Error
			if !errors.As(err, &remote) || !strings.HasPrefix(remote.Message, "params: ") || remote.Code != "" {
				t.Fatalf("raw %s: err = %#v, want params *Error with empty code", raw, err)
			}
		}
		if called {
			t.Fatal("handler ran for malformed params")
		}
	})

	t.Run("Contribution extraction", func(t *testing.T) {
		cases := map[string]string{
			``:                           "",
			`{`:                          "",
			`{}`:                         "",
			`{"contribution":"x"}`:       "x",
			`{"contribution":""}`:        "",
			`{"contribution":123}`:       "",
			`{"contribution":null}`:      "",
			`["x"]`:                      "",
			`{"contribution":"a","x":1}`: "a",
		}
		for raw, want := range cases {
			if got := Contribution(json.RawMessage(raw)); got != want {
				t.Fatalf("Contribution(%q) = %q, want %q", raw, got, want)
			}
		}
	})

	t.Run("For guards and context propagation", func(t *testing.T) {
		methods := Methods{
			"echo": Method(func(ctx context.Context, p params) (result, error) {
				marker, _ := ctx.Value(callsTestKey{}).(string)
				if marker != "ctx" {
					return result{}, errors.New("context value lost")
				}
				return result{Limit: p.Limit}, nil
			}),
		}
		ctx := context.WithValue(context.Background(), callsTestKey{}, "ctx")
		for _, tc := range []struct {
			name          string
			contributions []string
			contribution  string
			wantErr       string
		}{
			{"empty filter allows all", nil, "anything", ""},
			{"empty contribution skips filter", []string{"alpha"}, "", ""},
			{"empty contribution in list", []string{""}, "", ""},
			{"listed contribution allowed", []string{"alpha", "beta"}, "beta", ""},
			{"unlisted contribution rejected", []string{"alpha"}, "gamma", wire.ErrorCodeNoContribution},
			{"unlisted empty contribution", []string{""}, "x", wire.ErrorCodeNoContribution},
		} {
			h := methods.For(tc.contributions...)
			res, err := h(ctx, "echo", json.RawMessage(`{"contribution":"`+tc.contribution+`","limit":3}`))
			if tc.wantErr != "" {
				var remote *Error
				if !errors.As(err, &remote) || remote.Code != tc.wantErr {
					t.Fatalf("%s: err = %#v, want %s", tc.name, err, tc.wantErr)
				}
				continue
			}
			if err != nil || res != (result{Limit: 3}) {
				t.Fatalf("%s: result = %+v, %v", tc.name, res, err)
			}
		}
		var nilMethods Methods
		if _, err := nilMethods.For("alpha")(ctx, "echo", nil); !isUnknownMethod(err) {
			t.Fatalf("nil Methods.For err = %v, want unknown_method", err)
		}
	})
}

// Concurrent dispatch through one Methods.For handler must stay race-free and
// return the same outcome for every call.
func TestMethodsForConcurrentDispatch(t *testing.T) {
	methods := Methods{
		"echo": Method(func(_ context.Context, p wire.ConnectorParams) (wire.ConnectorStatus, error) {
			return wire.ConnectorStatus{State: wire.ConnectorStateOk, Account: p.Contribution}, nil
		}),
	}
	handler := methods.For("alpha", "beta")
	const workers = 16
	const iterations = 30
	contributions := []string{"alpha", "beta", "gamma", ""}
	start := make(chan struct{})
	closeStart := onceClose(start)
	t.Cleanup(closeStart)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			rng := rand.New(rand.NewSource(int64(i + 1)))
			for j := 0; j < iterations; j++ {
				contribution := contributions[rng.Intn(len(contributions))]
				method := "echo"
				if rng.Intn(5) == 0 {
					method = "missing"
				}
				res, err := handler(context.Background(), method, json.RawMessage(`{"contribution":"`+contribution+`"}`))
				unlisted := contribution != "" && contribution != "alpha" && contribution != "beta"
				switch {
				case unlisted:
					var remote *Error
					if !errors.As(err, &remote) || remote.Code != wire.ErrorCodeNoContribution {
						errs <- errors.New("unlisted contribution was not rejected")
						return
					}
				case method == "missing":
					if !isUnknownMethod(err) {
						errs <- errors.New("missing method did not return unknown_method")
						return
					}
				default:
					if err != nil {
						errs <- err
						return
					}
					st, ok := res.(wire.ConnectorStatus)
					if !ok || st.Account != contribution || st.State != wire.ConnectorStateOk {
						errs <- errors.New("unexpected status for contribution " + contribution)
						return
					}
				}
			}
		}(i)
	}
	closeStart()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// APIBroadcast ignores a canceled context, rejects blank event names and
// non-object payloads, and writes nothing for those failures.
func TestAPIBroadcastCanceledContextAndPayloadShapes(t *testing.T) {
	h, hub := startWithHub(t, Program{ID: "example", Version: "1.0.0"})
	expectProbe := func(label string) {
		t.Helper()
		if err := hub.Notify("probe", struct{}{}); err != nil {
			t.Fatalf("%s: probe notify: %v", label, err)
		}
		f := h.next()
		if f.Event != "probe" {
			t.Fatalf("%s: next frame = %+v, want probe (no broadcast should have been sent)", label, f)
		}
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := hub.APIBroadcast(canceled, "ev", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx err = %v, want context.Canceled", err)
	}
	expectProbe("canceled ctx")

	for _, event := range []string{"", "   ", "\t\n"} {
		if err := hub.APIBroadcast(context.Background(), event, map[string]any{"a": 1}); err == nil {
			t.Fatalf("blank event %q was accepted", event)
		}
		expectProbe("blank event " + event)
	}
	if err := hub.APIBroadcast(canceled, "", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx with blank event = %v, want context.Canceled", err)
	}
	expectProbe("canceled blank event")

	for _, payload := range []any{[]int{1, 2}, "text", true, 42} {
		if err := hub.APIBroadcast(context.Background(), "ev.bad", payload); err == nil {
			t.Fatalf("non-object payload %#v was accepted", payload)
		}
		expectProbe("non-object payload")
	}

	nested := map[string]any{"k": "v"}
	orig := map[string]any{"type": "spoofed", "n": 1, "nested": nested}
	if err := hub.APIBroadcast(context.Background(), "  ev.map  ", orig); err != nil {
		t.Fatal(err)
	}
	assertJSONRawEqual(t, h.next().Params, `{"type":"ev.map","n":1,"nested":{"k":"v"}}`)
	if orig["type"] != "spoofed" || len(orig) != 3 || !reflect.DeepEqual(orig["nested"], nested) {
		t.Fatalf("caller map was mutated: %#v", orig)
	}

	type typed struct {
		X    int    `json:"x"`
		Type string `json:"type"`
	}
	if err := hub.APIBroadcast(context.Background(), "ev.struct", typed{X: 5, Type: "old"}); err != nil {
		t.Fatal(err)
	}
	assertJSONRawEqual(t, h.next().Params, `{"type":"ev.struct","x":5}`)

	if err := hub.APIBroadcast(context.Background(), "ev.raw", json.RawMessage(`{"x":1,"type":"old"}`)); err != nil {
		t.Fatal(err)
	}
	assertJSONRawEqual(t, h.next().Params, `{"type":"ev.raw","x":1}`)

	var nilSlice []int
	if err := hub.APIBroadcast(context.Background(), "ev.nilslice", nilSlice); err != nil {
		t.Fatal(err)
	}
	assertJSONRawEqual(t, h.next().Params, `{"type":"ev.nilslice"}`)

	var nilMap map[string]any
	if err := hub.APIBroadcast(context.Background(), "ev.nilmap", nilMap); err != nil {
		t.Fatal(err)
	}
	assertJSONRawEqual(t, h.next().Params, `{"type":"ev.nilmap"}`)
}

// Concurrent APIBroadcast calls on one hub must emit whole, distinct frames
// without corrupting each other's payloads.
func TestAPIBroadcastConcurrentFrames(t *testing.T) {
	h, hub := startWithHub(t, Program{ID: "example", Version: "1.0.0"})
	const workers = 16
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			event := "ev." + string(rune('a'+i))
			if err := hub.APIBroadcast(context.Background(), event, map[string]any{"i": i, "event": event}); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for range workers {
		f := h.next()
		if f.Event != "api.broadcast" {
			t.Fatalf("unexpected event frame %+v", f)
		}
		var body map[string]any
		if err := json.Unmarshal(f.Params, &body); err != nil {
			t.Fatalf("broadcast params do not decode: %s: %v", f.Params, err)
		}
		event, _ := body["type"].(string)
		if event == "" || seen[event] {
			t.Fatalf("duplicate or empty event type %q in %s", event, f.Params)
		}
		seen[event] = true
		if body["event"] != event {
			t.Fatalf("payload event %v does not match type %q", body["event"], event)
		}
		if idx, ok := body["i"].(float64); !ok || int(idx) != int(event[len(event)-1]-'a') {
			t.Fatalf("payload index %v does not match event %q", body["i"], event)
		}
	}
}

// TestAPIBroadcastPayloadBoundedProperty checks apiBroadcastBody over random
// payload shapes across many seeds: the type is always the event, caller maps
// are never mutated, null-like payloads become an empty object, and scalars or
// arrays are rejected.
func TestAPIBroadcastPayloadBoundedProperty(t *testing.T) {
	type structPayload struct {
		X    int    `json:"x"`
		Type string `json:"type"`
	}
	type ptrPayload struct{ X int }
	var nilPtr *ptrPayload
	var nilSlice []int
	var nilMap map[string]any

	const seeds = 16
	const iterations = 30
	keys := []string{"a", "b", "nested", "type", "event"}
	var nilPayload, mapPayload, objectPayload, nullMarshal, nonObjectErr, marshalErr, rawObject int
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		for iter := 0; iter < iterations; iter++ {
			event := "ev." + string(rune('a'+rng.Intn(26)))
			switch kind := rng.Intn(11); kind {
			case 0:
				got, err := apiBroadcastBody(event, nil)
				if err != nil || !reflect.DeepEqual(got, map[string]any{"type": event}) {
					t.Fatalf("seed %d iter %d: nil payload = %#v, %v", seed, iter, got, err)
				}
				nilPayload++
			case 1:
				orig := map[string]any{}
				for range rng.Intn(4) {
					key := keys[rng.Intn(len(keys))]
					orig[key] = []any{"s", 1, true, nil}[rng.Intn(4)]
				}
				snapshot := map[string]any{}
				for k, v := range orig {
					snapshot[k] = v
				}
				want := map[string]any{}
				for k, v := range snapshot {
					want[k] = v
				}
				want["type"] = event
				got, err := apiBroadcastBody(event, orig)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("seed %d iter %d: map payload %#v = %#v, %v; want %#v", seed, iter, snapshot, got, err, want)
				}
				if !reflect.DeepEqual(orig, snapshot) {
					t.Fatalf("seed %d iter %d: caller map mutated from %#v to %#v", seed, iter, snapshot, orig)
				}
				mapPayload++
			case 2:
				x := rng.Intn(100)
				got, err := apiBroadcastBody(event, structPayload{X: x, Type: "old"})
				want := map[string]any{"x": float64(x), "type": event}
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("seed %d iter %d: struct payload = %#v, %v; want %#v", seed, iter, got, err, want)
				}
				objectPayload++
			case 3:
				got, err := apiBroadcastBody(event, json.RawMessage(`{"x":1,"type":"old"}`))
				want := map[string]any{"x": float64(1), "type": event}
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("seed %d iter %d: raw object = %#v, %v; want %#v", seed, iter, got, err, want)
				}
				rawObject++
			case 4, 5, 6:
				var payload any
				switch kind {
				case 4:
					payload = nilPtr
				case 5:
					payload = nilSlice
				case 6:
					payload = nilMap
				}
				got, err := apiBroadcastBody(event, payload)
				if err != nil || !reflect.DeepEqual(got, map[string]any{"type": event}) {
					t.Fatalf("seed %d iter %d: null payload %T = %#v, %v", seed, iter, payload, got, err)
				}
				nullMarshal++
			case 7:
				if _, err := apiBroadcastBody(event, []int{1, 2}); err == nil {
					t.Fatalf("seed %d iter %d: array payload accepted", seed, iter)
				}
				nonObjectErr++
			case 8:
				if _, err := apiBroadcastBody(event, "text"); err == nil {
					t.Fatalf("seed %d iter %d: string payload accepted", seed, iter)
				}
				nonObjectErr++
			case 9:
				if _, err := apiBroadcastBody(event, true); err == nil {
					t.Fatalf("seed %d iter %d: bool payload accepted", seed, iter)
				}
				nonObjectErr++
			case 10:
				if _, err := apiBroadcastBody(event, make(chan int)); err == nil {
					t.Fatalf("seed %d iter %d: channel payload accepted", seed, iter)
				}
				marshalErr++
			}
		}
	}
	for name, count := range map[string]int{
		"nil payload":      nilPayload,
		"map payload":      mapPayload,
		"struct payload":   objectPayload,
		"raw object":       rawObject,
		"null marshal":     nullMarshal,
		"non-object error": nonObjectErr,
		"marshal error":    marshalErr,
	} {
		if count == 0 {
			t.Fatalf("property test did not exercise %s", name)
		}
	}
}
