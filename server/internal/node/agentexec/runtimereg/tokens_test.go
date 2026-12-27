package runtimereg_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"pgregory.net/rapid"
)

// TestDefaultOriginStartTTLIsSessionStartBudget pins the origin start
// attestation TTL to the five-minute session start budget. The W9-B2a sink
// briefly carried a 30-second placeholder, which expired cold starts and the
// agy cold-start gate before the in-flight attestation finished.
func TestDefaultOriginStartTTLIsSessionStartBudget(t *testing.T) {
	if runtimereg.DefaultOriginStartTTL != 5*time.Minute {
		t.Fatalf("DefaultOriginStartTTL = %v, want 5m", runtimereg.DefaultOriginStartTTL)
	}
	if want := nodeproto.SessionStartSeconds * time.Second; runtimereg.DefaultOriginStartTTL != want {
		t.Fatalf("DefaultOriginStartTTL = %v, want the session start budget %v", runtimereg.DefaultOriginStartTTL, want)
	}
}

func TestBeginDeterministicEvictionTieBreakAndToolsIsolation(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()

	// Tied expiresAt across a full 256-entry book must always evict the lexicographically smallest key.
	for trial := range 20 {
		tokens := map[string]*runtimereg.PendingToken[string]{}
		for i := range 256 {
			key := fmt.Sprintf("tok-%03d", i)
			tokens[key] = runtimereg.NewToken("h1", key, "o", "l", "/w", "k", nil, "", "", false, 1, now, time.Minute)
		}
		incoming := runtimereg.NewToken("h1", "tok-999", "o", "l", "/w", "k", nil, "", "", false, 1, now, time.Minute)
		runtimereg.Begin(tokens, incoming, now)
		if _, still := tokens["tok-000"]; still {
			t.Fatalf("trial %d: expected tok-000 to be evicted deterministically", trial)
		}
		if _, kept := tokens["tok-999"]; !kept || len(tokens) != 256 {
			t.Fatalf("trial %d: incoming token not retained, len=%d", trial, len(tokens))
		}
	}

	// Tools slice must be isolated from caller mutations on both NewToken and Tools().
	inTools := []string{"Read", "Grep"}
	tok := runtimereg.NewToken("h1", "t1", "o", "l", "/w", "k", inTools, "r", "e", true, 7, now, time.Minute)
	inTools[0] = "Bash"
	gotTools := tok.Tools()
	if !slices.Equal(gotTools, []string{"Read", "Grep"}) {
		t.Fatalf("NewToken aliased caller tools slice: got %v", gotTools)
	}
	gotTools[1] = "Write"
	if !slices.Equal(tok.Tools(), []string{"Read", "Grep"}) {
		t.Fatalf("Tools() exposed internal slice: got %v", tok.Tools())
	}

	// Nil PendingToken accessors/mutators and nil hostMatch must not panic.
	var nilTok *runtimereg.PendingToken[string]
	if nilTok.Epoch() != 0 || nilTok.AttestedSession() != "" || nilTok.ExpectedSession() != "" ||
		nilTok.Host() != "" || nilTok.Launcher() != "" || nilTok.Cwd() != "" || nilTok.Kind() != "" ||
		nilTok.Tools() != nil || nilTok.RoomSession() != "" || nilTok.AllowTransition() ||
		nilTok.AbortFlag() != nil || nilTok.ConfirmVisitor("s") != nil || nilTok.KnownBefore("s") {
		t.Fatal("nil PendingToken returned unexpected non-zero value")
	}
	nilTok.SetAborted(true)
	nilTok.SetVisitorBinding(func(string) error { return nil })
	nilTok.SetKnownBefore(map[string]bool{"s": true})

	book := map[string]*runtimereg.PendingToken[string]{"t1": tok}
	runtimereg.RevokeForSession(book, "e", nil)
	if len(book) != 1 {
		t.Fatalf("RevokeForSession(nil hostMatch) modified book: len=%d", len(book))
	}
}

func TestRapidTokenBeginEvictionOrderAndToolsIsolation(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	rapid.Check(t, func(rt *rapid.T) {
		tokens := map[string]*runtimereg.PendingToken[string]{}
		// Seed 256 tokens with a mix of two tied expiry buckets so ties occur on every run.
		minKey := ""
		var minExp time.Time
		for i := range 256 {
			key := fmt.Sprintf("k-%03d", i)
			ttl := time.Duration(rapid.SampledFrom([]int{30, 60}).Draw(rt, fmt.Sprintf("ttl_%d", i))) * time.Second
			rec := runtimereg.NewToken("h1", key, "o", "l", "/w", "k", nil, "", "", false, 1, now, ttl)
			tokens[key] = rec
			exp := now.Add(ttl)
			if minKey == "" || exp.Before(minExp) || (exp.Equal(minExp) && key < minKey) {
				minKey, minExp = key, exp
			}
		}
		incoming := runtimereg.NewToken("h1", "z-new", "o", "l", "/w", "k", nil, "", "", false, 1, now, 2*time.Minute)
		runtimereg.Begin(tokens, incoming, now)
		if _, still := tokens[minKey]; still {
			rt.Fatalf("expected deterministic eviction of %s (exp=%v), but it remained", minKey, minExp)
		}
		if len(tokens) != 256 {
			rt.Fatalf("len(tokens) = %d, want 256", len(tokens))
		}

		// Tools isolation invariant.
		tools := rapid.SliceOfN(rapid.StringMatching(`[a-z]{1,6}`), 1, 5).Draw(rt, "tools")
		want := slices.Clone(tools)
		tok := runtimereg.NewToken("h1", "t", "o", "l", "/w", "k", tools, "", "", false, 1, now, time.Minute)
		tools[0] = "MUTATED"
		got := tok.Tools()
		if !slices.Equal(got, want) {
			rt.Fatalf("NewToken aliased tools: got %v, want %v", got, want)
		}
		got[0] = "MUTATED2"
		if !slices.Equal(tok.Tools(), want) {
			rt.Fatalf("Tools() aliased internal slice: got %v, want %v", tok.Tools(), want)
		}
	})
}
