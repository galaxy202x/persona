package modelrunreg_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/modelrunreg"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type recordedCall struct {
	family     string
	model      string
	prompt     string
	dir        string
	timeout    error
	agyBacked  bool
	dirPresent bool
}

type fakeHost struct {
	mu    sync.Mutex
	calls []recordedCall
}

func (h *fakeHost) record(c recordedCall) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, c)
}

func (h *fakeHost) snapshot() []recordedCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]recordedCall(nil), h.calls...)
}

func (h *fakeHost) RunClaudeModel(_ context.Context, params proto.ModelRunParams, dir string, timeout error) (proto.ModelRunAnswer, error) {
	_, statErr := os.Stat(dir)
	h.record(recordedCall{family: "claude", model: params.Model, prompt: params.Prompt, dir: dir, timeout: timeout, dirPresent: statErr == nil})
	return proto.ModelRunAnswer{Model: params.Model, Text: "claude:" + params.Prompt}, nil
}

func (h *fakeHost) RunCodexModel(_ context.Context, params proto.ModelRunParams, dir string, timeout error) (proto.ModelRunAnswer, error) {
	_, statErr := os.Stat(dir)
	h.record(recordedCall{family: "codex", model: params.Model, prompt: params.Prompt, dir: dir, timeout: timeout, dirPresent: statErr == nil})
	return proto.ModelRunAnswer{Model: params.Model, Text: "codex:" + params.Prompt}, nil
}

func (h *fakeHost) RunAgyModel(_ context.Context, params proto.ModelRunParams, agyBacked bool, timeout error) (proto.ModelRunAnswer, error) {
	h.record(recordedCall{family: "agy", model: params.Model, prompt: params.Prompt, timeout: timeout, agyBacked: agyBacked})
	return proto.ModelRunAnswer{Model: params.Model, Text: "agy:" + params.Prompt}, nil
}

func TestNewRegistryResolvesAndRoutesThreeFamilies(t *testing.T) {
	registry := modelrunreg.NewRegistry()
	deadlineErr := errors.New("deadline")

	for _, family := range []agentexec.Family{agentexec.FamilyClaude, agentexec.FamilyCodex, agentexec.FamilyAgy} {
		t.Run(string(family), func(t *testing.T) {
			key := modelrunreg.KeyForFamily(family)
			invoker, err := agentexec.LookupModelInvoker(registry, key)
			if err != nil {
				t.Fatalf("LookupModelInvoker(%s): %v", family, err)
			}
			host := &fakeHost{}
			params := proto.ModelRunParams{Model: string(family) + "-model", Prompt: "hello"}
			answer, err := modelrunreg.Call(context.Background(), invoker, key, host, params, deadlineErr, family == agentexec.FamilyAgy)
			if err != nil {
				t.Fatalf("invoke %s: %v", family, err)
			}
			if want := string(family) + ":hello"; answer.Text != want {
				t.Fatalf("answer text = %q, want %q", answer.Text, want)
			}
			calls := host.snapshot()
			if len(calls) != 1 {
				t.Fatalf("host calls = %d, want 1", len(calls))
			}
			call := calls[0]
			if call.family != string(family) || call.model != params.Model || call.prompt != "hello" {
				t.Fatalf("captured call = %+v, want family %s and typed params", call, family)
			}
			if !errors.Is(call.timeout, deadlineErr) {
				t.Fatalf("timeout = %v, want the typed deadline error", call.timeout)
			}
			switch family {
			case agentexec.FamilyAgy:
				if call.dir != "" {
					t.Fatalf("agy must not create a shared temp dir, got %q", call.dir)
				}
				if !call.agyBacked {
					t.Fatal("agyBacked was not forwarded")
				}
			default:
				if !call.dirPresent {
					t.Fatalf("%s adapter did not provide an existing isolated dir", family)
				}
				if call.dir == "" || !strings.HasPrefix(filepath.Base(call.dir), modelrunreg.TempDirPrefix) {
					t.Fatalf("dir = %q, want base with %s prefix", call.dir, modelrunreg.TempDirPrefix)
				}
				if _, err := os.Stat(call.dir); !os.IsNotExist(err) {
					t.Fatalf("dir %q still present after invoke (err=%v), want removed", call.dir, err)
				}
			}
		})
	}
}

func TestRegistryRejectsUnknownFamilyAndProtocol(t *testing.T) {
	registry := modelrunreg.NewRegistry()
	cases := []struct {
		name string
		key  agentexec.AdapterKey
	}{
		{"unknown family", agentexec.AdapterKey{Family: "omp", Protocol: agentexec.ProtocolHeadlessCLI}},
		{"unknown protocol", agentexec.AdapterKey{Family: agentexec.FamilyClaude, Protocol: "terminal"}},
		{"empty key", agentexec.AdapterKey{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			invoker, err := agentexec.LookupModelInvoker(registry, tc.key)
			if invoker != nil {
				t.Fatalf("invoker = %v, want nil", invoker)
			}
			if !errors.Is(err, agentexec.ErrModelInvokerNotFound) {
				t.Fatalf("err = %v, want ErrModelInvokerNotFound", err)
			}
			var notFound *agentexec.ModelInvokerNotFoundError
			if !errors.As(err, &notFound) || notFound.Key != tc.key {
				t.Fatalf("typed miss = %#v, want key %+v", err, tc.key)
			}
		})
	}
}

func TestDefaultRegistryExposesExactlyTheThreeCLIKeys(t *testing.T) {
	keys := modelrunreg.Default().ModelInvokers.Keys()
	want := []agentexec.AdapterKey{
		modelrunreg.KeyForFamily(agentexec.FamilyAgy),
		modelrunreg.KeyForFamily(agentexec.FamilyClaude),
		modelrunreg.KeyForFamily(agentexec.FamilyCodex),
	}
	if len(keys) != len(want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keys = %v, want %v", keys, want)
		}
	}
}

func TestConcurrentDefaultRegistryInvokeIsRaceFree(t *testing.T) {
	host := &fakeHost{}
	key := modelrunreg.KeyForFamily(agentexec.FamilyClaude)
	invoker, err := agentexec.LookupModelInvoker(modelrunreg.Default(), key)
	if err != nil {
		t.Fatal(err)
	}
	const goroutines = 16
	var wg sync.WaitGroup
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				_, err := modelrunreg.Call(context.Background(), invoker, key, host,
					proto.ModelRunParams{Model: "m", Prompt: "p"}, nil, false)
				if err != nil {
					t.Errorf("concurrent invoke: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if got := len(host.snapshot()); got != goroutines*25 {
		t.Fatalf("host calls = %d, want %d", got, goroutines*25)
	}
}

type stubDynamicInvoker struct {
	mu       sync.Mutex
	lastCtx  context.Context
	lastReq  agentexec.ModelInvokeRequest
	calls    int
	response proto.ModelRunAnswer
}

func (s *stubDynamicInvoker) Invoke(ctx context.Context, req agentexec.ModelInvokeRequest) (proto.ModelRunAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.lastCtx = ctx
	s.lastReq = req
	return s.response, nil
}

func registerDynamicTestDriver(t testing.TB, r *agentexec.Registry, runtimeID string, inv agentexec.ModelInvoker) {
	t.Helper()
	key := agentexec.AdapterKey{Family: agentexec.Family(runtimeID), Protocol: agentexec.ProtocolCLI}
	desc := agentexec.DriverDescriptor{
		Identity: agentexec.Identity{
			Family:    agentexec.Family(runtimeID),
			RuntimeID: agentexec.RuntimeID(runtimeID),
		},
		Vocabulary: agentexec.Vocabulary{
			EffortLevels:    []agentexec.EffortLevel{agentexec.EffortLevelHigh},
			AllowAutoEffort: true,
		},
		Uses:      agentexec.Uses{ModelInvocation: true},
		Behaviors: agentexec.SessionBehaviors{ModelRun: true},
	}
	if _, err := r.Descriptors.RegisterDynamic(key, desc); err != nil {
		t.Fatalf("RegisterDynamic descriptor: %v", err)
	}
	if _, err := r.ModelInvokers.RegisterDynamic(key, inv); err != nil {
		t.Fatalf("RegisterDynamic invoker: %v", err)
	}
}

func TestBuiltinInvokersAndCallNilGuards(t *testing.T) {
	registry := modelrunreg.NewRegistry()

	t.Run("nil_invoker_in_Call", func(t *testing.T) {
		if _, err := modelrunreg.Call(context.Background(), nil, modelrunreg.KeyForFamily(agentexec.FamilyClaude), &fakeHost{}, proto.ModelRunParams{}, nil, false); err == nil {
			t.Fatal("Call(nil invoker) = nil error, want error")
		}
	})

	for _, family := range []agentexec.Family{agentexec.FamilyClaude, agentexec.FamilyCodex, agentexec.FamilyAgy} {
		t.Run("nil_host_"+string(family), func(t *testing.T) {
			key := modelrunreg.KeyForFamily(family)
			invoker, err := agentexec.LookupModelInvoker(registry, key)
			if err != nil {
				t.Fatalf("LookupModelInvoker(%s): %v", family, err)
			}
			tmpDir := t.TempDir()
			t.Setenv("TMPDIR", tmpDir)
			t.Setenv("TMP", tmpDir)
			t.Setenv("TEMP", tmpDir)

			if _, err := modelrunreg.Call(context.Background(), invoker, key, nil, proto.ModelRunParams{Model: "m", Prompt: "p"}, nil, false); err == nil {
				t.Fatalf("Call(%s, nil host) = nil error, want error", family)
			}
			entries, err := os.ReadDir(tmpDir)
			if err != nil {
				t.Fatalf("ReadDir(tmpDir): %v", err)
			}
			if len(entries) != 0 {
				t.Fatalf("nil host %s created temp entries: %v", family, entries)
			}
		})
	}

	t.Run("nil_ctx_in_CallDynamic", func(t *testing.T) {
		var r agentexec.Registry
		inv := &stubDynamicInvoker{response: proto.ModelRunAnswer{Model: "dyn", Text: "ok"}}
		registerDynamicTestDriver(t, &r, "ext.test.dyn", inv)

		ans, handled, err := modelrunreg.CallDynamic(nil, &r, "ext.test.dyn", "dyn", &fakeHost{}, proto.ModelRunParams{
			Launcher: "dyn",
			Model:    "dyn",
			Prompt:   "hi",
			Effort:   "high",
		}, nil)
		if err != nil || !handled || ans.Text != "ok" {
			t.Fatalf("CallDynamic(nil ctx) = (%+v, handled=%v, err=%v), want (ok, true, nil)", ans, handled, err)
		}
		if inv.lastCtx == nil {
			t.Fatal("CallDynamic(nil ctx) forwarded nil ctx to invoker")
		}
	})
}

func TestRapidCallDynamicDispatchInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var r agentexec.Registry
		inv := &stubDynamicInvoker{response: proto.ModelRunAnswer{Model: "dyn", Text: "ok"}}
		registered := rapid.Bool().Draw(rt, "registered")
		if registered {
			registerDynamicTestDriver(t, &r, "ext.test.dyn", inv)
		}

		useNilCtx := rapid.Bool().Draw(rt, "useNilCtx")
		withDeadline := !useNilCtx && rapid.Bool().Draw(rt, "withDeadline")
		var ctx context.Context
		var cancel context.CancelFunc
		if !useNilCtx {
			ctx = context.Background()
			if withDeadline {
				ms := rapid.IntRange(-50, 5000).Draw(rt, "deadlineMS")
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(time.Duration(ms)*time.Millisecond))
				defer cancel()
			}
		}

		effort := rapid.SampledFrom([]string{"", "auto", "high", "low", "invalid"}).Draw(rt, "effort")
		hasOrch := rapid.Bool().Draw(rt, "hasOrch")
		params := proto.ModelRunParams{
			Launcher: "dyn",
			Model:    "dyn-m",
			Prompt:   "hello",
			Effort:   effort,
		}
		if hasOrch {
			params.Orchestrator = &proto.OrchestratorConfig{Planner: "gemini-pro"}
		}

		ans, handled, err := modelrunreg.CallDynamic(ctx, &r, "ext.test.dyn", "dyn", &fakeHost{}, params, nil)
		if !registered {
			if handled || err != nil {
				rt.Fatalf("unregistered CallDynamic = (handled=%v, err=%v), want (false, nil)", handled, err)
			}
			return
		}
		if !handled {
			rt.Fatal("registered CallDynamic returned handled=false")
		}
		validEffort := effort == "" || effort == "auto" || effort == "high"
		wantErr := hasOrch || !validEffort
		if (err != nil) != wantErr {
			rt.Fatalf("CallDynamic(hasOrch=%v effort=%q) err=%v, wantErr=%v", hasOrch, effort, err, wantErr)
		}
		if !wantErr {
			if ans.Text != "ok" || inv.calls != 1 || inv.lastCtx == nil {
				rt.Fatalf("successful CallDynamic got ans=%+v calls=%d ctx=%v", ans, inv.calls, inv.lastCtx)
			}
			if withDeadline && inv.lastReq.Params.TimeoutMS < 1 {
				rt.Fatalf("deadline TimeoutMS = %d, want >= 1", inv.lastReq.Params.TimeoutMS)
			}
		} else if inv.calls != 0 {
			rt.Fatalf("rejected CallDynamic still invoked driver (%d calls)", inv.calls)
		}
	})
}
