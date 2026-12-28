package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"sync"
	"testing"
	"time"

	op "github.com/1password/onepassword-sdk-go"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type blockingAPI struct {
	fakeOP
	onListVaults func(context.Context) ([]op.VaultOverview, error)
}

func (b *blockingAPI) listVaults(ctx context.Context) ([]op.VaultOverview, error) {
	if b.onListVaults != nil {
		return b.onListVaults(ctx)
	}
	return b.fakeOP.listVaults(ctx)
}

func TestRecordCancelPreservesAuthAndLockedStatus(t *testing.T) {
	t.Run("cancel_preserves_not_signed_in_status", func(t *testing.T) {
		a := newApp(func(context.Context, string) (opAPI, error) {
			return &blockingAPI{
				onListVaults: func(ctx context.Context) ([]op.VaultOverview, error) {
					return nil, ctx.Err()
				},
			}, nil
		})
		a.token = testToken
		a.record(errors.New("401 unauthorized: invalid service account token"))
		if st := a.status(); st["state"] != "not_signed_in" {
			t.Fatalf("seed status = %+v, want not_signed_in", st)
		}

		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := a.listVaults(cctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled listVaults err = %v, want context.Canceled", err)
		}
		if st := a.status(); st["state"] != "not_signed_in" {
			t.Fatalf("canceled call wiped out not_signed_in status: %+v", st)
		}
	})

	t.Run("cancel_preserves_locked_state_and_returns_context_canceled", func(t *testing.T) {
		a := newApp(fakeConnect(&fakeOP{}))
		a.machine = "m1"
		a.record(&ext.Error{Code: codeLocked, Message: "1Password is locked"})
		if !a.lockedNow() {
			t.Fatal("expected lockedNow() == true")
		}
		got := a.record(context.Canceled)
		if !errors.Is(got, context.Canceled) {
			t.Fatalf("record(context.Canceled) = %v, want context.Canceled", got)
		}
		if !a.lockedNow() {
			t.Fatal("record(context.Canceled) wiped out lockedNow()")
		}
	})
}

func TestInitFencesStaleInFlightAuthAndRateErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		staleErr error
	}{
		{name: "stale_auth_error", staleErr: errors.New("401 unauthorized: invalid token")},
		{name: "stale_rate_limit", staleErr: &op.RateLimitExceededError{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()

			a := newApp(func(_ context.Context, tok string) (opAPI, error) {
				if tok == "ops_old_token" {
					return &blockingAPI{
						onListVaults: func(context.Context) ([]op.VaultOverview, error) {
							once.Do(func() { close(entered) })
							<-release
							return nil, tc.staleErr
						},
					}, nil
				}
				return &fakeOP{}, nil
			})

			in1 := &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{}`),
				Secrets: map[string]string{tokenSecret: "ops_old_token"},
			}}
			if _, err := a.init(context.Background(), in1, nil); err != nil {
				t.Fatal(err)
			}

			errCh := make(chan error, 1)
			go func() {
				_, err := a.listVaults(context.Background())
				errCh <- err
			}()
			<-entered

			in2 := &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{}`),
				Secrets: map[string]string{tokenSecret: "ops_new_token"},
			}}
			if _, err := a.init(context.Background(), in2, nil); err != nil {
				t.Fatal(err)
			}
			close(release)
			<-errCh

			if st := a.status(); st["state"] != "ok" {
				t.Fatalf("stale error from old config poisoned new status: %+v", st)
			}
			if lim, _ := a.limited(); lim {
				t.Fatal("stale rate limit from old config poisoned new config")
			}
		})
	}
}

func TestNodeStatusClearsAbsentStateAfterOpInstalled(t *testing.T) {
	cli := newFakeCLI()
	cli.fail["--version"] = &ext.Error{Code: codeMissing, Message: "op is not installed"}
	n := &nodeApp{run: cli.run}

	st1 := n.status(context.Background())
	if st1.Installed || st1.Code != codeMissing || st1.State != authStateAbsent {
		t.Fatalf("before install status = %+v, want Installed=false Code=op_missing State=absent", st1)
	}

	// Simulate user installing op CLI.
	delete(cli.fail, "--version")
	st2 := n.status(context.Background())
	if !st2.Installed || st2.Version != "2.30.3" || st2.State != authStateCold {
		t.Fatalf("after install status = %+v, want Installed=true Version=2.30.3 State=cold", st2)
	}

	// Once authorized, op.status must preserve authStateAuthorized.
	if _, err := n.handle(context.Background(), "authorize", nil); err != nil {
		t.Fatal(err)
	}
	st3 := n.status(context.Background())
	if !st3.Installed || st3.State != authStateAuthorized {
		t.Fatalf("after authorize status = %+v, want Installed=true State=authorized", st3)
	}
}

func TestOnePasswordStatusAndNodeAbsentStateMachineProperty(t *testing.T) {
	t.Run("app_status_cancel_and_reinit_state_machine", func(t *testing.T) {
		const (
			opOK = iota
			opAuth
			opRate
			opLocked
			opCancel
			opReinit
		)

		rapid.Check(t, func(rt *rapid.T) {
			now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
			var mu sync.Mutex
			var nextErr error
			a := newApp(func(context.Context, string) (opAPI, error) {
				return &blockingAPI{
					onListVaults: func(ctx context.Context) ([]op.VaultOverview, error) {
						if err := ctx.Err(); err != nil {
							return nil, err
						}
						mu.Lock()
						e := nextErr
						mu.Unlock()
						if e != nil {
							return nil, e
						}
						return []op.VaultOverview{{ID: fixVault, Title: "Dev"}}, nil
					},
				}, nil
			})
			a.now = func() time.Time { return now }
			a.token = testToken

			wantState := "ok"
			wantLocked := false
			wantLimited := false
			steps := rapid.IntRange(8, 25).Draw(rt, "steps")

			for s := range steps {
				act := rapid.IntRange(opOK, opReinit).Draw(rt, "act")
				switch act {
				case opOK:
					mu.Lock()
					nextErr = nil
					mu.Unlock()
					if !wantLimited {
						if _, err := a.readVaults(context.Background(), true); err != nil {
							rt.Fatalf("step %d ok readVaults failed: %v", s, err)
						}
						wantState = "ok"
						wantLocked = false
						wantLimited = false
					}
				case opAuth:
					_ = a.record(errors.New("401 unauthorized: bad token"))
					wantState = "not_signed_in"
					wantLocked = false
				case opRate:
					_ = a.record(&op.RateLimitExceededError{})
					wantState = "rate_limited"
					wantLocked = false
					wantLimited = true
				case opLocked:
					_ = a.record(&ext.Error{Code: codeLocked, Message: "locked"})
					wantLocked = true
					if wantLimited {
						wantState = "rate_limited"
					} else {
						wantState = "ok"
					}
				case opCancel:
					got := a.record(context.Canceled)
					if !errors.Is(got, context.Canceled) {
						rt.Fatalf("step %d cancel returned %v, want context.Canceled", s, got)
					}
				case opReinit:
					in := &ext.Init{InitializeParams: wire.InitializeParams{
						Config:  json.RawMessage(`{}`),
						Secrets: map[string]string{tokenSecret: testToken},
					}}
					if _, err := a.init(context.Background(), in, nil); err != nil {
						rt.Fatalf("step %d reinit failed: %v", s, err)
					}
					wantState = "ok"
					wantLocked = false
					wantLimited = false
				}

				if st := a.status(); st["state"] != wantState {
					rt.Fatalf("step %d act=%d status state = %v, want %s (status=%+v)", s, act, st["state"], wantState, st)
				}
				if gotLocked := a.lockedNow(); gotLocked != wantLocked {
					rt.Fatalf("step %d act=%d lockedNow = %v, want %v", s, act, gotLocked, wantLocked)
				}
				if gotLim, _ := a.limited(); gotLim != wantLimited {
					rt.Fatalf("step %d act=%d limited = %v, want %v", s, act, gotLim, wantLimited)
				}
			}
		})
	})

	t.Run("node_status_installed_never_reports_absent", func(t *testing.T) {
		oldLog := log.Writer()
		log.SetOutput(io.Discard)
		defer log.SetOutput(oldLog)
		rapid.Check(t, func(rt *rapid.T) {
			cli := newFakeCLI()
			now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
			n := &nodeApp{run: cli.run, now: func() time.Time { return now }}
			installed := true
			locked := false
			steps := rapid.IntRange(6, 20).Draw(rt, "steps")

			syncCLI := func() {
				cli.mu.Lock()
				defer cli.mu.Unlock()
				clear(cli.fail)
				if !installed {
					miss := &ext.Error{Code: codeMissing, Message: "op not installed"}
					cli.fail["--version"] = miss
					cli.fail["whoami --format json"] = miss
					cli.fail["vault list --format json"] = miss
					return
				}
				if locked {
					lk := opError("[ERROR] 2026/01/02 03:04:05 1Password is locked")
					cli.fail["whoami --format json"] = lk
					cli.fail["vault list --format json"] = lk
				}
			}

			for s := range steps {
				switch rapid.IntRange(0, 3).Draw(rt, "node_op") {
				case 0:
					installed = !installed
					syncCLI()
				case 1:
					locked = !locked
					syncCLI()
				case 2:
					_, _ = n.handle(context.Background(), "authorize", nil)
				case 3:
					st := n.status(context.Background())
					if st.Installed && st.State == authStateAbsent {
						rt.Fatalf("step %d installed op reported contradictory State=absent: %+v", s, st)
					}
					if !st.Installed && st.Code == codeMissing && st.State != authStateAbsent {
						rt.Fatalf("step %d missing op reported State=%q, want absent", s, st.State)
					}
				}
			}
		})
	})
}
