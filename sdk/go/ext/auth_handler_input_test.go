package ext

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type recordingAuth struct {
	mu          sync.Mutex
	steps       []wire.AuthStepParams
	callbacks   []string
	statusCalls int
	logoutCalls int
}

func (a *recordingAuth) Status(context.Context) (wire.AuthStatus, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.statusCalls++
	return wire.AuthStatus{State: "signed_out"}, nil
}

func (a *recordingAuth) Step(ctx context.Context, step string, values map[string]string) (wire.AuthPrompt, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.steps = append(a.steps, wire.AuthStepParams{Step: step, Values: values})
	a.callbacks = append(a.callbacks, AuthCallbackURL(ctx))
	return wire.AuthPrompt{Step: step}, nil
}

func (a *recordingAuth) Logout(ctx context.Context) (wire.AuthStatus, error) {
	a.mu.Lock()
	a.logoutCalls++
	a.mu.Unlock()
	return a.Status(ctx)
}

func (a *recordingAuth) stepCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.steps)
}

func (a *recordingAuth) last() (wire.AuthStepParams, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.steps) == 0 {
		return wire.AuthStepParams{}, ""
	}
	return a.steps[len(a.steps)-1], a.callbacks[len(a.callbacks)-1]
}

type recordingParamsAuth struct {
	recordingAuth
	mu        sync.Mutex
	paramList []wire.AuthStepParams
	paramCB   []string
}

func (a *recordingParamsAuth) StepParams(ctx context.Context, p wire.AuthStepParams) (wire.AuthPrompt, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.paramList = append(a.paramList, p)
	a.paramCB = append(a.paramCB, AuthCallbackURL(ctx))
	return wire.AuthPrompt{Step: p.Step}, nil
}

func (a *recordingParamsAuth) paramsCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.paramList)
}

func (a *recordingParamsAuth) lastParams() (wire.AuthStepParams, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.paramList) == 0 {
		return wire.AuthStepParams{}, ""
	}
	return a.paramList[len(a.paramList)-1], a.paramCB[len(a.paramCB)-1]
}

// Malformed auth.step params are refused with the "invalid" code before any handler runs.
func TestAuthHandlerRejectsMalformedStepParams(t *testing.T) {
	malformed := []string{
		`{"step":`,
		`{"step":1}`,
		`{"values":"x"}`,
		`{"values":{"k":1}}`,
		`{"callback_url":123}`,
		`{"step":"code"} trailing`,
		`["step"]`,
		`"step"`,
		`123`,
		`true`,
		`   `,
	}
	for _, raw := range malformed {
		auth := &recordingAuth{}
		h := AuthHandler(auth)
		_, err := h(context.Background(), "step", json.RawMessage(raw))
		var remote *Error
		if !errors.As(err, &remote) || remote.Code != "invalid" || remote.Message == "" {
			t.Fatalf("params %s: err = %#v, want invalid *Error", raw, err)
		}
		if auth.stepCount() != 0 {
			t.Fatalf("params %s: handler ran %d times", raw, auth.stepCount())
		}
	}
}

// Absent, empty and null params decode to the zero step request; whitespace-only
// params are malformed JSON, not an empty request.
func TestAuthHandlerEmptyAndNullParams(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(``), json.RawMessage(`null`), json.RawMessage(`{}`)} {
		auth := &recordingAuth{}
		h := AuthHandler(auth)
		out, err := h(context.Background(), "step", raw)
		if err != nil {
			t.Fatalf("params %q: %v", raw, err)
		}
		if p, ok := out.(wire.AuthPrompt); !ok || p.Step != "" {
			t.Fatalf("params %q: result = %#v", raw, out)
		}
		got, cb := auth.last()
		if got.Step != "" || len(got.Values) != 0 || cb != "" {
			t.Fatalf("params %q: handler got %+v callback %q", raw, got, cb)
		}
	}
}

// The callback URL travels on the derived call context only, never leaks to the
// caller's context, and is ignored when the stored value has the wrong type.
func TestAuthHandlerCallbackURLScoping(t *testing.T) {
	auth := &recordingAuth{}
	h := AuthHandler(auth)
	parent := context.Background()
	const cb = "http://127.0.0.1:43210/callback"
	if _, err := h(parent, "step", json.RawMessage(`{"step":"","callback_url":"`+cb+`"}`)); err != nil {
		t.Fatal(err)
	}
	got, seen := auth.last()
	if got.Step != "" || seen != cb {
		t.Fatalf("handler saw callback %q, step %q", seen, got.Step)
	}
	if AuthCallbackURL(parent) != "" {
		t.Fatalf("parent context carries callback %q", AuthCallbackURL(parent))
	}

	if _, err := h(parent, "step", json.RawMessage(`{"callback_url":""}`)); err != nil {
		t.Fatal(err)
	}
	if _, seen := auth.last(); seen != "" {
		t.Fatalf("empty callback_url reached handler as %q", seen)
	}

	wrongType := context.WithValue(context.Background(), authCallbackURLKey{}, 12345)
	if AuthCallbackURL(wrongType) != "" {
		t.Fatalf("non-string callback value = %q, want empty", AuthCallbackURL(wrongType))
	}
}

// AuthWithParams receives the full decoded params, while plain Auth gets step and
// values; both see the callback URL on their context.
func TestAuthHandlerWithParamsReceivesFullRequest(t *testing.T) {
	auth := &recordingParamsAuth{}
	h := AuthHandler(auth)
	raw := json.RawMessage(`{"step":"code","values":{"code":"42","empty":""},"callback_url":"https://example.com/cb"}`)
	out, err := h(context.Background(), "step", raw)
	if err != nil {
		t.Fatal(err)
	}
	if p := out.(wire.AuthPrompt); p.Step != "code" {
		t.Fatalf("prompt = %+v", p)
	}
	if auth.stepCount() != 0 {
		t.Fatal("Step was called even though StepParams is implemented")
	}
	if auth.paramsCount() != 1 {
		t.Fatalf("StepParams calls = %d, want 1", auth.paramsCount())
	}
	got, cb := auth.lastParams()
	want := wire.AuthStepParams{
		Step:        "code",
		Values:      map[string]string{"code": "42", "empty": ""},
		CallbackURL: "https://example.com/cb",
	}
	if !reflect.DeepEqual(got, want) || cb != want.CallbackURL {
		t.Fatalf("StepParams got %+v callback %q, want %+v", got, cb, want)
	}

	// Null params still reach StepParams with the zero request.
	if _, err := h(context.Background(), "step", json.RawMessage(`null`)); err != nil {
		t.Fatal(err)
	}
	if got, cb := auth.lastParams(); !reflect.DeepEqual(got, wire.AuthStepParams{}) || cb != "" {
		t.Fatalf("null params reached StepParams as %+v callback %q", got, cb)
	}
}

// status and logout ignore params, unknown methods carry unknown_method, and
// AuthChanged emits auth.changed.
func TestAuthHandlerStatusLogoutUnknownAndChanged(t *testing.T) {
	auth := &recordingAuth{}
	h := AuthHandler(auth)
	if out, err := h(context.Background(), "status", json.RawMessage(`{bad`)); err != nil || out.(wire.AuthStatus).State != "signed_out" {
		t.Fatalf("status with malformed params: %#v, %v", out, err)
	}
	if out, err := h(context.Background(), "logout", json.RawMessage(`[1,2]`)); err != nil || out.(wire.AuthStatus).State != "signed_out" {
		t.Fatalf("logout with malformed params: %#v, %v", out, err)
	}
	if auth.logoutCalls != 1 || auth.statusCalls != 2 {
		t.Fatalf("status calls = %d, logout calls = %d", auth.statusCalls, auth.logoutCalls)
	}
	for _, method := range []string{"nope", "step.more", ""} {
		_, err := h(context.Background(), method, nil)
		var remote *Error
		if !errors.As(err, &remote) || remote.Code != wire.ErrorCodeUnknownMethod || remote.Message != "unknown method auth."+method {
			t.Fatalf("method %q: err = %#v", method, err)
		}
	}

	hubHost, hub := startWithHub(t, Program{ID: "example", Version: "1.0.0"})
	if err := hub.AuthChanged(); err != nil {
		t.Fatal(err)
	}
	f := hubHost.next()
	if f.Event != "auth.changed" || string(f.Params) != `{}` {
		t.Fatalf("AuthChanged frame = %+v", f)
	}
}

// TestAuthHandlerBoundedInputsProperty feeds generated valid and malformed step
// params through both AuthHandler shapes across many seeds.
func TestAuthHandlerBoundedInputsProperty(t *testing.T) {
	const seeds = 16
	const iterations = 40
	steps := []string{"", "code", "oauth", "step with space", "x.y"}
	callbacks := []string{"", "http://127.0.0.1:43210/cb", "https://example.com/cb?x=1&y=2", " ", "https://example.com/a\"b"}
	malformed := []string{
		`{"step":`, `{"step":1}`, `{"values":[1]}`, `{"callback_url":true}`,
		`["step"]`, `"x"`, `123`, `{"step":"x"}junk`, `{"values":{"k":1}}`,
	}
	var validCount, malformedCount, callbackSet, callbackEmpty, valuesNonEmpty, paramsCalls int
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		for iter := 0; iter < iterations; iter++ {
			if rng.Intn(3) == 0 {
				raw := json.RawMessage(malformed[rng.Intn(len(malformed))])
				plain := &recordingAuth{}
				params := &recordingParamsAuth{}
				for _, h := range []Handler{AuthHandler(plain), AuthHandler(params)} {
					_, err := h(context.Background(), "step", raw)
					var remote *Error
					if !errors.As(err, &remote) || remote.Code != "invalid" {
						t.Fatalf("seed %d iter %d: malformed %s err = %#v", seed, iter, raw, err)
					}
				}
				if plain.stepCount() != 0 || params.paramsCount() != 0 {
					t.Fatalf("seed %d iter %d: malformed %s reached a handler", seed, iter, raw)
				}
				malformedCount++
				continue
			}
			want := wire.AuthStepParams{
				Step:        steps[rng.Intn(len(steps))],
				CallbackURL: callbacks[rng.Intn(len(callbacks))],
			}
			if rng.Intn(2) == 1 {
				want.Values = map[string]string{}
				for range 1 + rng.Intn(3) {
					key := []string{"code", "token", "k"}[rng.Intn(3)]
					want.Values[key] = []string{"", "42", "a\"b", "line\nbreak"}[rng.Intn(4)]
				}
			}
			raw, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			plain := &recordingAuth{}
			if _, err := AuthHandler(plain)(context.Background(), "step", raw); err != nil {
				t.Fatalf("seed %d iter %d: valid %s: %v", seed, iter, raw, err)
			}
			got, cb := plain.last()
			wantCB := want.CallbackURL
			if got.Step != want.Step || len(got.Values) != len(want.Values) || cb != wantCB {
				t.Fatalf("seed %d iter %d: plain got %+v cb %q, want %+v", seed, iter, got, cb, want)
			}
			for k, v := range want.Values {
				if got.Values[k] != v {
					t.Fatalf("seed %d iter %d: value %q = %q, want %q", seed, iter, k, got.Values[k], v)
				}
			}
			params := &recordingParamsAuth{}
			if _, err := AuthHandler(params)(context.Background(), "step", raw); err != nil {
				t.Fatalf("seed %d iter %d: valid params %s: %v", seed, iter, raw, err)
			}
			gotParams, cbParams := params.lastParams()
			if !reflect.DeepEqual(gotParams, want) || cbParams != wantCB {
				t.Fatalf("seed %d iter %d: params got %+v cb %q, want %+v", seed, iter, gotParams, cbParams, want)
			}
			validCount++
			paramsCalls++
			if want.CallbackURL == "" {
				callbackEmpty++
			} else {
				callbackSet++
			}
			if len(want.Values) > 0 {
				valuesNonEmpty++
			}
		}
	}
	for name, count := range map[string]int{
		"valid params":       validCount,
		"malformed params":   malformedCount,
		"callback set":       callbackSet,
		"callback empty":     callbackEmpty,
		"non-empty values":   valuesNonEmpty,
		"StepParams handler": paramsCalls,
	} {
		if count == 0 {
			t.Fatalf("property test did not exercise %s", name)
		}
	}
}
