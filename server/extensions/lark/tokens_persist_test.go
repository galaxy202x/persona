package larkext

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestTokenSourcePersistenceRecoveryRefusalAndNullSecret(t *testing.T) {
	t.Run("transient secrets.put failure after Identify is retried on next settle and survives restart", func(t *testing.T) {
		p := newPlatform(t)
		p.refresh["r-1"] = "ou_a"
		clock := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

		v := &vault{}
		var failPut atomic.Bool
		failPut.Store(true)

		src := newTokenSource()
		src.now = func() time.Time { return clock }
		h := exttest.StartWith(t, Manifest, exttest.Serve(t, program(src)), func(ip *wire.InitializeParams) {
			ip.Config = json.RawMessage(`{"app_id":"cli_a"}`)
			ip.Secrets = map[string]string{appSecretName: "synthetic-app-secret"}
		})
		stamp := "2026-12-28T00:00:00Z"
		h.Answer("secrets.get", func(json.RawMessage) (any, error) {
			v.mu.Lock()
			defer v.mu.Unlock()
			if v.value == "" {
				return map[string]any{"exists": false}, nil
			}
			return map[string]any{"exists": true, "value": v.value, "updated_at": stamp}, nil
		})
		h.Answer("secrets.put", func(raw json.RawMessage) (any, error) {
			if failPut.Load() {
				return nil, errors.New("hub vault temporarily unavailable")
			}
			var put wire.SecretsPutParams
			if err := json.Unmarshal(raw, &put); err != nil || put.Key != userTokensKey {
				return nil, fmt.Errorf("put %q: %v", put.Key, err)
			}
			v.mu.Lock()
			defer v.mu.Unlock()
			v.value = put.Value
			v.puts = append(v.puts, put.Value)
			return map[string]any{"created": true, "updated_at": stamp}, nil
		})

		var out wire.LarkUserTokenResult
		if err := h.Call("lark_tokens.user", refreshCall(p, "r-1"), &out); err != nil {
			t.Fatal(err)
		}

		// First settle identifies the token into s.accounts, then fails secrets.put.
		tok, err := src.UserToken(t.Context(), "feishu:t1:ou_a")
		if err != nil || tok != out.AccessToken {
			t.Fatalf("first UserToken = (%q, %v), want %q", tok, err, out.AccessToken)
		}

		// Vault recovers; a subsequent settle/UserToken must persist the dirty s.accounts.
		failPut.Store(false)
		tok, err = src.UserToken(t.Context(), "feishu:t1:ou_a")
		if err != nil || tok != out.AccessToken {
			t.Fatalf("second UserToken = (%q, %v), want %q", tok, err, out.AccessToken)
		}

		// Restarting into a fresh tokenSource must reload the persisted token.
		restarted := newTokenSource()
		restarted.now = func() time.Time { return clock }
		startTokens(t, v, restarted, "cli_a")
		got, err := restarted.UserToken(t.Context(), "feishu:t1:ou_a")
		if err != nil || got != out.AccessToken {
			t.Fatalf("after restart UserToken = (%q, %v), want %q (persistence was lost after failed Put)", got, err, out.AccessToken)
		}
	})

	t.Run("Refused token deletion is persisted on settle and does not resurrect after restart", func(t *testing.T) {
		p, v := newPlatform(t), &vault{}
		p.refresh["r-refuse"] = "ou_refuse"
		clock := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)

		src := newTokenSource()
		src.now = func() time.Time { return clock }
		h := startTokens(t, v, src, "cli_a")

		var out wire.LarkUserTokenResult
		if err := h.Call("lark_tokens.user", refreshCall(p, "r-refuse"), &out); err != nil {
			t.Fatal(err)
		}
		if tok, err := src.UserToken(t.Context(), "feishu:t1:ou_refuse"); err != nil || tok != out.AccessToken {
			t.Fatalf("UserToken = (%q, %v)", tok, err)
		}

		// Platform refuses the token; next settle/UserToken must persist its removal.
		_ = src.Refused("feishu:t1:ou_refuse", out.AccessToken)
		if tok, err := src.UserToken(t.Context(), "feishu:t1:ou_refuse"); !errors.Is(err, errNoUserToken) {
			t.Fatalf("expected errNoUserToken after Refused, got (%q, %v)", tok, err)
		}

		// Restart must NOT resurrect the refused token from the sealed secret.
		restarted := newTokenSource()
		restarted.now = func() time.Time { return clock }
		startTokens(t, v, restarted, "cli_a")
		if tok, err := restarted.UserToken(t.Context(), "feishu:t1:ou_refuse"); !errors.Is(err, errNoUserToken) {
			t.Fatalf("refused token resurrected across restart: (%q, %v)", tok, err)
		}
	})

	t.Run("null JSON stored in user_tokens secret does not panic on settle", func(t *testing.T) {
		p := newPlatform(t)
		p.refresh["r-null"] = "ou_null"
		v := &vault{value: "null"}
		clock := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

		src := newTokenSource()
		src.now = func() time.Time { return clock }
		h := startTokens(t, v, src, "cli_a")

		var out wire.LarkUserTokenResult
		if err := h.Call("lark_tokens.user", refreshCall(p, "r-null"), &out); err != nil {
			t.Fatal(err)
		}
		tok, err := src.UserToken(t.Context(), "feishu:t1:ou_null")
		if err != nil || tok != out.AccessToken {
			t.Fatalf("UserToken after null secret = (%q, %v), want %q", tok, err, out.AccessToken)
		}
	})
}

func TestRapidTokenSourcePersistenceInvariants(t *testing.T) {
	p := newPlatform(t)
	v := &vault{}
	var failPut atomic.Bool
	var clockMu sync.Mutex
	clock := time.Date(2026, 12, 28, 14, 0, 0, 0, time.UTC)

	src := newTokenSource()
	src.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}
	h := exttest.StartWith(t, Manifest, exttest.Serve(t, program(src)), func(ip *wire.InitializeParams) {
		ip.Config = json.RawMessage(`{"app_id":"cli_a"}`)
		ip.Secrets = map[string]string{appSecretName: "synthetic-app-secret"}
	})
	stamp := "2026-12-28T00:00:00Z"
	h.Answer("secrets.get", func(json.RawMessage) (any, error) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.value == "" {
			return map[string]any{"exists": false}, nil
		}
		return map[string]any{"exists": true, "value": v.value, "updated_at": stamp}, nil
	})
	h.Answer("secrets.put", func(raw json.RawMessage) (any, error) {
		if failPut.Load() {
			return nil, errors.New("put failed")
		}
		var put wire.SecretsPutParams
		if err := json.Unmarshal(raw, &put); err != nil || put.Key != userTokensKey {
			return nil, fmt.Errorf("put %q: %v", put.Key, err)
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		v.value = put.Value
		v.puts = append(v.puts, put.Value)
		return map[string]any{"created": true, "updated_at": stamp}, nil
	})

	var seq int
	rapid.Check(t, func(rt *rapid.T) {
		users := []string{"ou_a", "ou_b"}
		steps := rapid.IntRange(4, 15).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // issue a token for a user with secrets.put possibly failing
				failPut.Store(rapid.Bool().Draw(rt, "fail_put"))
				who := rapid.SampledFrom(users).Draw(rt, "who")
				seq++
				ref := fmt.Sprintf("ref-%d", seq)
				p.mu.Lock()
				p.refresh[ref] = who
				p.mu.Unlock()
				var out wire.LarkUserTokenResult
				if err := h.Call("lark_tokens.user", refreshCall(p, ref), &out); err != nil {
					rt.Fatalf("user call failed: %v", err)
				}
				_ = src.settle(t.Context())
			case 1: // refuse current token for a user
				who := rapid.SampledFrom(users).Draw(rt, "refuse_who")
				acct := "feishu:t1:" + who
				src.mu.Lock()
				tok := src.accounts[acct].Token
				src.mu.Unlock()
				if tok != "" {
					_ = src.Refused(acct, tok)
				}
			case 2: // toggle vault health and settle
				failPut.Store(rapid.Bool().Draw(rt, "toggle_fail"))
				_ = src.settle(t.Context())
			case 3: // advance clock slightly
				clockMu.Lock()
				clock = clock.Add(time.Duration(rapid.IntRange(1, 30).Draw(rt, "mins")) * time.Minute)
				clockMu.Unlock()
			}
		}

		// Once vault is healthy and settle succeeds, durable vault JSON must match live in-memory accounts.
		failPut.Store(false)
		if err := src.settle(t.Context()); err != nil {
			rt.Fatalf("final settle: %v", err)
		}
		v.mu.Lock()
		savedRaw := v.value
		v.mu.Unlock()
		saved := map[string]accessToken{}
		if savedRaw != "" {
			if err := json.Unmarshal([]byte(savedRaw), &saved); err != nil {
				rt.Fatalf("unmarshal vault %q: %v", savedRaw, err)
			}
		}
		src.mu.Lock()
		mem := map[string]accessToken{}
		for k, val := range src.accounts {
			mem[k] = val
		}
		src.mu.Unlock()
		if len(saved) != len(mem) {
			rt.Fatalf("durable vault accounts (%d) != memory accounts (%d): vault=%+v mem=%+v", len(saved), len(mem), saved, mem)
		}
		for k, mv := range mem {
			if sv, ok := saved[k]; !ok || sv.Token != mv.Token {
				rt.Fatalf("account %s mismatch: vault=%+v mem=%+v", k, sv, mv)
			}
		}
	})
}
