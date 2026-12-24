package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
)

const deferredPath = "/api/v1/assistant/conversations?defer_start=" + op

type admissionStore struct {
	platformtest.MemStore
	platformtest.InteractiveQueue
}

func admissionManager(st assistant.Store, send func()) *assistant.Service {
	h := peer{Node: grouptest.Inventory("first"), respond: func(p assistant.DeviceCall) (string, error) {
		if p.Method == assistantwire.DeviceAssistantSend {
			send()
			return `{"session_id":"started"}`, nil
		}
		return `{"ok":false}`, nil
	}}
	return assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
}

func turnRequest(t *testing.T, s *assistant.Service, method, path, body string, want int) string {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body)))
	if w.Code != want {
		t.Fatalf("%s: %d want %d: %s", path, w.Code, want, w.Body)
	}
	return w.Body.String()
}

func TestInteractiveTurnLegacyStartWaitsForRuntime(t *testing.T) {
	const delay = 200 * time.Millisecond
	s := admissionManager(new(admissionStore), func() { <-time.After(delay) })
	start := time.Now()
	turnRequest(t, s, http.MethodPost, "/api/v1/assistant/conversations", prompt, http.StatusOK)
	elapsed := time.Since(start)
	t.Logf("simulated launcher delay %v, synchronous response in %v", delay, elapsed)
	if elapsed < delay {
		t.Fatalf("legacy start answered after %v", elapsed)
	}
}

func TestInteractiveTurnAdmissionAndReplayWhileStarting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	st := new(admissionStore)
	entered, release := make(chan struct{}), make(chan struct{})
	var sends atomic.Int32
	s := admissionManager(st, func() {
		if sends.Add(1) == 1 {
			close(entered)
		}
		<-release
	})
	admit := func() string {
		t.Helper()
		body := turnRequest(t, s, http.MethodPost, deferredPath, prompt, http.StatusAccepted)
		if !strings.Contains(body, `"operation_id":"`+op+`"`) {
			t.Fatalf("receipt %s", body)
		}
		return body
	}
	start := time.Now()
	receipt := admit()
	admitted := time.Since(start)
	if !strings.Contains(receipt, `"state":"queued"`) || strings.Contains(receipt, `"session":`) {
		t.Fatalf("receipt %s", receipt)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	defer func() { cancel(); <-done }()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("accepted turn did not reach runtime")
	}
	if body := admit(); !strings.Contains(body, `"state":"running"`) {
		t.Fatalf("in flight: %s", body)
	}
	if another, err := st.ClaimAssistantTurn(ctx); err != nil || another != nil {
		t.Fatalf("duplicate claim %+v %v", another, err)
	}
	turnRequest(t, s, http.MethodPost, deferredPath, `{"prompt":"Other words"}`, http.StatusConflict)
	unblock()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for {
		body := turnRequest(t, s, http.MethodGet, "/api/v1/assistant/turns/"+op, "", http.StatusOK)
		if strings.Contains(body, `"state":"done"`) && strings.Contains(body, `"session_id":"started"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not settled: %s", body)
		}
		<-poll.C
	}
	if sends.Load() != 1 {
		t.Fatalf("sends=%d", sends.Load())
	}
	t.Logf("admitted in %v, completed after release in %v total", admitted, time.Since(start))
}

func TestInteractiveTurnStoreFailureDoesNotStart(t *testing.T) {
	st := new(admissionStore)
	st.Reject = true
	var sends atomic.Int32
	s := admissionManager(st, func() { sends.Add(1) })
	turnRequest(t, s, http.MethodPost, deferredPath, prompt, http.StatusServiceUnavailable)
	if sends.Load() != 0 {
		t.Fatal("uncommitted admission started")
	}
}

type namedTurnFleet struct{ assistant.Devices }

func (f namedTurnFleet) Summary(id string) (devices.Summary, bool) {
	machine, ok := f.Devices.Summary(id)
	if ok {
		machine.Name = "Studio"
	}
	return machine, ok
}

func TestInteractiveTurnReceiptKeepsRequestLanguageAndComputer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name, state string
		lang        i18n.Lang
		err         error
		code, key   string
		mainChanged bool
	}{
		{"failed", "failed", i18n.En, apierr.ErrOffline, "node_unreachable", "apierr-apierr.computer_offline", false},
		{"unknown", "unknown", i18n.ZhHans, &rpc.Error{Code: "internal", Message: "runtime did not answer"}, "internal", "apierr-apierr.computer_failed", false},
		{"main changed", "failed", i18n.Ja, nil, "conflict", "assistant-start.main_changed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := new(admissionStore)
			h := peer{Node: grouptest.Inventory("first"), respond: func(p assistant.DeviceCall) (string, error) {
				if p.Method == assistantwire.DeviceAssistantSend {
					if tc.mainChanged {
						t.Error("stale Main selection reached the runtime")
					}
					if p.Device != "second" {
						t.Errorf("sent to %q instead of the requested computer", p.Device)
					}
					return "", tc.err
				}
				return `{"ok":false}`, nil
			}}
			fleet := namedTurnFleet{grouptest.Inventory("second").Fleet()}
			opts := assistant.Options{Hub: h, Devices: fleet, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}}
			s := assistant.New(opts)
			input := `{"prompt":"hello","machine_id":"second"}`
			if tc.mainChanged {
				input = `{"prompt":"hello","main":true}`
			}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, deferredPath, strings.NewReader(input))
			r.Header.Set("Accept-Language", string(tc.lang))
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != http.StatusAccepted {
				t.Fatalf("admission = %d %s", w.Code, w.Body)
			}
			if tc.mainChanged {
				grouptest.Put(t, st, settings.ProfileKey, assistant.Settings{MainSelection: "new-selection", PinnedDirectionsMigrated: true})
				s = assistant.New(opts) // the worker picks up the queued turn with the new profile
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); s.Run(ctx) }()
			defer func() { cancel(); <-done }()
			poll := time.NewTicker(10 * time.Millisecond)
			defer poll.Stop()
			deadline := time.Now().Add(5 * time.Second)
			for {
				body := turnRequest(t, s, http.MethodGet, "/api/v1/assistant/turns/"+op, "", http.StatusOK)
				var receipt struct {
					State string         `json:"state"`
					Error map[string]any `json:"error"`
				}
				if err := json.Unmarshal([]byte(body), &receipt); err != nil {
					t.Fatal(err)
				}
				if receipt.State == "queued" || receipt.State == "running" {
					if time.Now().After(deadline) {
						t.Fatalf("not settled: %s", body)
					}
					<-poll.C
					continue
				}
				if receipt.State != tc.state || receipt.Error["code"] != tc.code {
					t.Fatalf("receipt = %s, want state %q and code %q", body, tc.state, tc.code)
				}
				if tc.mainChanged {
					want := i18n.T(tc.lang, tc.key)
					if receipt.Error["error"] != want || receipt.Error["user_message"] != nil || receipt.Error["machine_name"] != nil {
						t.Fatalf("receipt = %s, want localized conflict %q", body, want)
					}
				} else {
					want := i18n.T(tc.lang, tc.key, i18n.Args{"machine": "Studio"})
					if receipt.Error["machine_name"] != "Studio" || receipt.Error["user_message"] != want {
						t.Fatalf("receipt = %s, want machine_name Studio and user_message %q", body, want)
					}
				}
				break
			}
		})
	}
}

func TestDeferredStartRequiresQueue(t *testing.T) {
	s := admissionManager(new(platformtest.MemStore), func() { t.Error("deferred start ran synchronously") })
	turnRequest(t, s, http.MethodPost, deferredPath, prompt, http.StatusServiceUnavailable)
}
