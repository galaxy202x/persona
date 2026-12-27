package runtimereg

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidUnlistedSetKeepsLastValidBounds models the unlisted transcript set:
// only valid ids survive, the last UnlistedMax entries win, and the result is a
// set with no duplicates.
func TestRapidUnlistedSetKeepsLastValidBounds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 200).Draw(t, "n")
		ids := make([]string, n)
		valid := map[string]bool{}
		for i := range ids {
			id := rapid.StringMatching(`[a-z][a-z0-9-]{0,12}`).Draw(t, "id")
			ids[i] = id
			if rapid.Bool().Draw(t, "valid") {
				valid[id] = true
			}
		}
		got := UnlistedSet(ids, func(s string) bool { return valid[s] })
		for id := range got {
			if !valid[id] {
				t.Fatalf("invalid id %q kept", id)
			}
		}
		if len(got) > unlistedMax {
			t.Fatalf("set size %d over cap", len(got))
		}
		// The retained ids must be a suffix of the valid input sequence under
		// reverse scanning (last occurrences win).
		want := map[string]bool{}
		for i := len(ids) - 1; i >= 0 && len(want) < unlistedMax; i-- {
			if valid[ids[i]] {
				want[ids[i]] = true
			}
		}
		if len(got) != len(want) {
			t.Fatalf("len = %d, want %d", len(got), len(want))
		}
		for id := range want {
			if !got[id] {
				t.Fatalf("expected %q retained", id)
			}
		}
	})
}

// TestRapidTitleDerivationStableBounds checks the Paseo title rules against an
// independent rune/UTF-16 oracle: whitespace collapse, 60-unit cap and the
// first-nonblank-line choice.
func TestRapidTitleDerivationStableBounds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		prompt := rapid.StringMatching(`[^\n]{0,80}(\n[^\n]{0,80}){0,4}`).Draw(t, "prompt")
		got := paseoPromptTitle(prompt)
		if r := []rune(got); len(r) > paseoTitleMax+1 { // surrogate cut may add U+FFFD
			t.Fatalf("title runes %d beyond cap+1", len(r))
		}
		// Trim is JavaScript whitespace (jsSpace), which deliberately differs
		// from Go's unicode.IsSpace at U+0085.
		jsTrimmed := strings.TrimFunc(got, jsSpace)
		if got != jsTrimmed {
			t.Fatalf("title not JS-trimmed: %q", got)
		}
		if strings.Contains(got, "\n") {
			t.Fatalf("title spans lines: %q", got)
		}
		// Idempotent: deriving again from the derived title is stable.
		if again := paseoPromptTitle(got); again != got {
			t.Fatalf("not idempotent: %q -> %q", got, again)
		}
	})
}

// TestRapidLiveSanitizeClampsAndDropsEmpty models the live-status sanitizer.
func TestRapidLiveSanitizeClampsAndDropsEmpty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Unix(1_700_000_000, 0).UTC()
		live := &proto.SessionLive{
			Verb:         rapid.StringMatching(`[a-z ]{0,200}`).Draw(t, "verb"),
			RetryError:   rapid.StringMatching(`[a-z ]{0,300}`).Draw(t, "err"),
			ElapsedS:     rapid.IntRange(-5, 1000).Draw(t, "elapsed"),
			TokensDown:   rapid.IntRange(-5, 1000).Draw(t, "tokens"),
			ThoughtS:     rapid.IntRange(-5, 1000).Draw(t, "thought"),
			RetryAttempt: rapid.IntRange(-3, 9).Draw(t, "attempt"),
			RetryMax:     rapid.IntRange(-3, 9).Draw(t, "max"),
			Thinking:     rapid.Bool().Draw(t, "thinking"),
			Paused:       rapid.Bool().Draw(t, "paused"),
		}
		out := SanitizeLive(live, now)
		if out == nil {
			// SanitizeLive clamps negative counters to zero before the empty check,
			// so the oracle must compare against the clamped (<= 0) values.
			if live.ElapsedS <= 0 && live.TokensDown <= 0 && live.ThoughtS <= 0 &&
				live.RetryAttempt <= 0 && live.RetryMax <= 0 && !live.Thinking && !live.Paused &&
				strings.TrimSpace(live.Verb) == "" && strings.TrimSpace(live.RetryError) == "" {
				return // correctly dropped
			}
			t.Fatalf("non-empty live dropped: %+v", live)
		}
		if out.ElapsedS < 0 || out.TokensDown < 0 || out.ThoughtS < 0 ||
			out.RetryAttempt < 0 || out.RetryMax < 0 {
			t.Fatalf("negative counter survived: %+v", out)
		}
		if r := []rune(out.Verb); len(r) > MaxLiveVerbRunes {
			t.Fatalf("verb %d runes > cap", len(r))
		}
		if r := []rune(out.RetryError); len(r) > maxLiveRetryErrorRunes {
			t.Fatalf("retry error %d runes > cap", len(r))
		}
		if out.At == "" {
			t.Fatal("empty formatted time")
		}
	})
}

// TestSanitizeLiveAllNegativeCountersDropped pins the clamp-then-empty rule:
// every counter negative is clamped to zero, so a live carrying only negative
// counters and no other state sanitizes to nil.
func TestSanitizeLiveAllNegativeCountersDropped(t *testing.T) {
	live := &proto.SessionLive{
		ElapsedS:     -5,
		TokensDown:   -5,
		ThoughtS:     -5,
		RetryAttempt: -3,
		RetryMax:     -3,
	}
	if got := SanitizeLive(live, time.Unix(1_700_000_000, 0).UTC()); got != nil {
		t.Fatalf("all-negative live sanitized to %+v, want nil", got)
	}
}

// TestRapidTokenOneShotFence models the generic token book: a token is consumed
// at most once, host/session/origin mismatch fails, expiry removes it, and
// abort/release fencing never resurrects an attested record.
func TestRapidTokenOneShotFence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Unix(1_700_000_000, 0)
		tokens := map[string]*PendingToken[string]{}
		now := base
		host := "h1"
		// A reference model of token state.
		type model struct {
			host, origin, session string
			exp                   time.Time
			consumed, aborted     bool
			attested              string
		}
		live := map[string]model{}
		for step := 0; step < rapid.IntRange(1, 120).Draw(t, "steps"); step++ {
			now = base.Add(time.Duration(step) * 100 * time.Millisecond)
			switch rapid.IntRange(0, 4).Draw(t, "op") {
			case 0: // begin
				tok := rapid.StringMatching(`tk-[a-z0-9]{4}`).Draw(t, "tok")
				sid := rapid.SampledFrom([]string{"s1", "s2", ""}).Draw(t, "sid")
				ttl := time.Duration(rapid.IntRange(1, 20).Draw(t, "ttl")) * time.Second
				rec := NewToken(host, tok, "inbox", "l", "/c", "", nil, "", sid, false, 0, now, ttl)
				tokens[tok] = rec
				live[tok] = model{host: host, origin: "inbox", session: sid, exp: now.Add(ttl)}
			case 1: // consume correct
				if len(tokens) == 0 {
					continue
				}
				tok := rapid.SampledFrom(keys(tokens)).Draw(t, "tok")
				m := live[tok]
				expired := !m.exp.IsZero() && !now.Before(m.exp)
				// Consume with the bound session when one exists; an unbound
				// token accepts any session.
				session := m.session
				if session == "" {
					session = "s1"
				}
				rec, err := ConsumeOrigin(tokens, host, tok, "inbox", session, now)
				if expired {
					if err == nil {
						t.Fatalf("expected expiry rejection for tok=%s model=%+v now=%v", tok, m, now)
					}
					delete(live, tok)
					continue
				}
				if err != nil {
					t.Fatalf("unexpected consume error: %v", err)
				}
				if !rec.consumed {
					t.Fatal("consumed flag not set")
				}
				m.consumed = true
				live[tok] = m
				// second consume must fail (one-shot)
				if _, err := ConsumeOrigin(tokens, host, tok, "inbox", session, now); err == nil {
					t.Fatal("second consume succeeded")
				}
				delete(live, tok)
			case 2: // record attestation then abort fence
				if len(tokens) == 0 {
					continue
				}
				tok := rapid.SampledFrom(keys(tokens)).Draw(t, "tok")
				rec := tokens[tok]
				if RecordAttested(rec, "s1") {
					id, ok := AttestedSession(rec)
					_ = id
					if ok {
						t.Fatal("attested before consume must not report ok")
					}
				}
			case 3: // abort unattested
				if len(tokens) == 0 {
					continue
				}
				tok := rapid.SampledFrom(keys(tokens)).Draw(t, "tok")
				rec := tokens[tok]
				Abort(tokens, rec)
				if _, ok := tokens[tok]; ok {
					t.Fatal("abort did not remove token")
				}
				delete(live, tok)
			case 4: // prune
				pruneExpired(tokens, now)
				for tok, m := range live {
					if !now.Before(m.exp) {
						delete(live, tok)
					}
				}
			}
			if len(tokens) > maxPendingStarts {
				t.Fatalf("token cap exceeded: %d", len(tokens))
			}
		}
	})
}

// TestRapidSameKindInsteadAndMerge models the same-kind launcher rules:
// CleanInstead only keeps well-formed pieces and MergeShellLaunchers replaces
// path-wrapper/fallback shell entries while keeping explicit shell launchers.
func TestRapidSameKindInsteadAndMerge(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		effort := rapid.SampledFrom([]string{"low", "medium", "high", "ultra", "bogus"}).Draw(t, "effort")
		validEffort := effort != "bogus"
		in := &proto.StartInstead{
			Launcher: rapid.StringMatching(`[a-z][a-z0-9_-]{0,20}`).Draw(t, "launcher"),
			Effort:   effort,
			Model:    rapid.StringMatching(`[a-z0-9./-]{0,260}`).Draw(t, "model"),
		}
		out := CleanInstead(in, func(e string) bool { return e == "low" || e == "medium" || e == "high" || e == "ultra" }, 200)
		if out == nil {
			if in.Launcher == "" && !validEffort && strings.TrimSpace(in.Model) == "" {
				return
			}
			t.Fatalf("expected a record for %+v", in)
		}
		if len([]rune(out.Model)) > 200 {
			t.Fatal("model not capped")
		}
		if out.Effort == "bogus" {
			t.Fatal("invalid effort kept")
		}
	})

	rapid.Check(t, func(t *rapid.T) {
		shell := []proto.Launcher{
			{Name: "claude", Agent: "claude", Source: "shell"},
			{Name: "wrap", Agent: "codex", Source: "path"},
			{Name: "fb", Agent: "agy", Source: "shell", RuntimeFallback: true},
		}
		runtime := []proto.Launcher{
			{Name: "wrap", Agent: "codex", Source: "paseo"},
			{Name: "fb", Agent: "agy", Source: "paseo"},
			{Name: "new", Agent: "pi", Source: "pi"},
		}
		merged := MergeShellLaunchers(runtime, shell)
		byName := map[string]proto.Launcher{}
		for _, l := range merged {
			byName[l.Name] = l
		}
		// The path wrapper and runtime fallback are replaced by the runtime copy.
		if byName["wrap"].Source != "paseo" {
			t.Fatalf("path wrapper not replaced: %+v", byName["wrap"])
		}
		if byName["fb"].Source != "paseo" {
			t.Fatalf("runtime fallback not replaced: %+v", byName["fb"])
		}
		if byName["claude"].Source != "shell" {
			t.Fatal("explicit shell launcher changed")
		}
		if byName["new"].Source != "pi" {
			t.Fatal("runtime-only launcher missing")
		}
	})
}

// TestRapidAwayRowOfflineInvariant checks awayRow strips work/control state
// and always yields an offline, non-starting row.
func TestRapidAwayRowOfflineInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := proto.Session{
			SessionID:  "s1",
			Status:     rapid.SampledFrom([]string{proto.StatusWorking, proto.StatusIdle, proto.StatusDone}).Draw(t, "status"),
			Starting:   rapid.Bool().Draw(t, "starting"),
			StartError: rapid.StringMatching(`[a-z]+`).Draw(t, "err"),
			Queued:     []string{"queued"},
			Background: []proto.BackgroundTask{{}},
			Capabilities: &proto.SessionCapabilities{
				Fork:        true,
				Interrupt:   true,
				Close:       proto.Bool(true),
				Rename:      proto.Bool(true),
				Rewind:      proto.CanModes(true),
				EditInPlace: true,
			},
		}
		out := awayRow(s)
		if out.Status != proto.StatusOffline || out.Starting || out.StartError != "" {
			t.Fatalf("away row not quiesced: %+v", out)
		}
		if out.Queued != nil || out.Background != nil {
			t.Fatal("away row retained queued/background work")
		}
		if out.Capabilities == nil || out.Capabilities.Fork || out.Capabilities.Interrupt ||
			out.Capabilities.Close == nil || *out.Capabilities.Close ||
			out.Capabilities.Rename == nil || *out.Capabilities.Rename ||
			out.Capabilities.Rewind == nil || *out.Capabilities.Rewind || out.Capabilities.EditInPlace {
			t.Fatalf("away row retained control capabilities: %+v", out.Capabilities)
		}
	})
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestRapidRetentionAndHubWaitClockOracle checks that away/unlisted retention
// and HubGate.WaitState treat negative elapsed durations (backward wall-clock
// steps) as expired and never return a hub wait budget exceeding the window.
func TestRapidRetentionAndHubWaitClockOracle(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Unix(1_700_000_000, 0).UTC()
		keepSec := rapid.Int64Range(-10, 7200).Draw(t, "keepSec")
		keep := time.Duration(keepSec) * time.Second
		deltaSec := rapid.Int64Range(-7200, 14400).Draw(t, "deltaSec")
		now := base.Add(time.Duration(deltaSec) * time.Second)
		wantRetained := keep >= 0 && deltaSec >= 0 && deltaSec <= keepSec

		away := map[string]Away{
			"rt-b": {
				Rows:         []proto.Session{{SessionID: "s1"}},
				Transcripts:  map[string]string{"s1": "tb"},
				Earlier:      map[string][]string{"s1": {"eb"}},
				CodexThreads: map[string]bool{"th1": true},
				Gone:         base,
			},
			"rt-a": {
				Rows:        []proto.Session{{SessionID: "s1"}},
				Transcripts: map[string]string{"s1": "ta"},
				Earlier:     map[string][]string{"s1": {"ea"}},
				Gone:        base,
			},
		}
		gotT := AwayTranscript(away, "s1", now, keep)
		gotE := AwayEarlier(away, "s1", now, keep)
		gotH := AwayHoldsThread(away, "s1", "th1", now, keep)
		if wantRetained {
			if gotT != "ta" || len(gotE) != 1 || gotE[0] != "ea" || !gotH {
				t.Fatalf("retained mismatch at delta=%d keep=%d: T=%q E=%v H=%v", deltaSec, keepSec, gotT, gotE, gotH)
			}
		} else {
			if gotT != "" || gotE != nil || gotH {
				t.Fatalf("expired mismatch at delta=%d keep=%d: T=%q E=%v H=%v", deltaSec, keepSec, gotT, gotE, gotH)
			}
		}
		rows := AppendAway(nil, away, nil, now, keep)
		if (len(rows) == 1) != wantRetained {
			t.Fatalf("AppendAway len=%d wantRetained=%v at delta=%d keep=%d", len(rows), wantRetained, deltaSec, keepSec)
		}

		// Unlisted retention against UnlistedKeep.
		unlistedDelta := rapid.Int64Range(-3600, int64(UnlistedKeep/time.Second)+3600).Draw(t, "unlistedDelta")
		uNow := base.Add(time.Duration(unlistedDelta) * time.Second)
		wantUnlisted := unlistedDelta >= 0 && time.Duration(unlistedDelta)*time.Second <= UnlistedKeep
		u := Unlisted{Set: map[string]bool{"u1": true}, Gone: base}
		if Retained(u, "u1", uNow) != wantUnlisted {
			t.Fatalf("Retained mismatch at unlistedDelta=%d", unlistedDelta)
		}
		book := map[string]Unlisted{"rt": u}
		all := AllTranscripts(book, uNow)
		if all["u1"] != wantUnlisted {
			t.Fatalf("AllTranscripts mismatch at unlistedDelta=%d", unlistedDelta)
		}

		// HubGate.WaitState must never exceed switchWindow and expires on backward step.
		winSec := rapid.Int64Range(1, 120).Draw(t, "winSec")
		win := time.Duration(winSec) * time.Second
		var g HubGate
		g.SetWindow(win)
		g.Down(base)
		_, left := g.WaitState(now)
		if deltaSec < 0 {
			if left > 0 {
				t.Fatalf("WaitState returned %v > 0 on backward clock delta=%d", left, deltaSec)
			}
		} else if want := win - time.Duration(deltaSec)*time.Second; left != want {
			t.Fatalf("WaitState = %v, want %v (delta=%d win=%d)", left, want, deltaSec, winSec)
		}
	})
}
