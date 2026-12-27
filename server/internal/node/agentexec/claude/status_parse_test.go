package claude

import (
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func statusBoxed(rows ...string) string {
	rule := strings.Repeat("─", 60)
	return strings.Join(rows, "\n") + "\n" + rule + "\n❯ \n" + rule + "\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
}

// none is the zero live state, used for "no status line".
var statusNone proto.SessionLive

func TestParseClaudeStatus(t *testing.T) {
	cases := []struct {
		name   string
		screen string
		want   proto.SessionLive
	}{
		{"thinking", statusBoxed("✻ Frosting… (16m 15s · ↓ 22.8k tokens · thinking with xhigh effort)"),
			proto.SessionLive{Verb: "Frosting", ElapsedS: 975, TokensDown: 22800, Thinking: true}},
		{"thought", statusBoxed("✽ Frosting… (16m 17s · ↓ 23.1k tokens · thought for 1s)"),
			proto.SessionLive{Verb: "Frosting", ElapsedS: 977, TokensDown: 23100, ThoughtS: 1}},
		{"plain", statusBoxed("✢ Frosting… (16m 20s · ↓ 23.1k tokens)"),
			proto.SessionLive{Verb: "Frosting", ElapsedS: 980, TokensDown: 23100}},
		{"input tokens are not output", statusBoxed("· Frosting… (2s · ↑ 1.2k tokens)"), proto.SessionLive{Verb: "Frosting", ElapsedS: 2}},
		{"spinner ✳", statusBoxed("✳ Cogitating… (1m 5s · ↓ 900 tokens)"),
			proto.SessionLive{Verb: "Cogitating", ElapsedS: 65, TokensDown: 900}},
		{"spinner ✶, hours, M", statusBoxed("✶ Baking… (1h 2m 3s · ↓ 1.5M tokens)"),
			proto.SessionLive{Verb: "Baking", ElapsedS: 3723, TokensDown: 1500000}},
		{"spinner *, comma count", statusBoxed("* Brewing… (5s · ↓ 1,234 tokens)"),
			proto.SessionLive{Verb: "Brewing", ElapsedS: 5, TokensDown: 1234}},
		{"order changed, esc hint", statusBoxed("✻ Herding… (↓ 3.2k tokens · esc to interrupt · 12s)"),
			proto.SessionLive{Verb: "Herding", ElapsedS: 12, TokensDown: 3200}},
		{"only the hint", statusBoxed("✻ Herding… (esc to interrupt)"), proto.SessionLive{Verb: "Herding"}},
		{"no parenthesis yet", statusBoxed("✻ Herding…"), proto.SessionLive{Verb: "Herding"}},
		{"three dots", statusBoxed("✻ Herding... (3s)"), proto.SessionLive{Verb: "Herding", ElapsedS: 3}},
		{"tip and todos under it", statusBoxed("✻ Herding… (4s)", "  ⎿  Tip: something", "     ☐ a task", "",
			strings.Repeat(" ", 40)+"◎ /goal active (1h)"), proto.SessionLive{Verb: "Herding", ElapsedS: 4}},
		{"no status line", statusBoxed("⏺ Done.", "", "✻ Worked for 27m 30s"), statusNone},
		{"reply right above the box", statusBoxed("✻ Herding… (4s)", "", "⏺ All done."), statusNone},
		{"quoted in the reply", statusBoxed("⏺ It reads:", "", "  ✻ Frosting… (16m 15s · ↓ 22.8k tokens)", ""), statusNone},
		{"quoted in the prompt", statusBoxed("❯ ✻ Frosting… (16m 15s · ↓ 22.8k tokens)"), statusNone},
		{"one in the box is not above it", strings.Repeat("─", 60) + "\n✻ Frosting… (3s)\n" + strings.Repeat("─", 60) + "\n", statusNone},
		{"not a parenthesis after the verb", statusBoxed("✻ Herding… and more"), statusNone},
		{"empty", "", statusNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := ParseStatus(c.screen)
			if ok != (c.want != statusNone) || got != c.want {
				t.Fatalf("got %+v %v, want %+v", got, ok, c.want)
			}
		})
	}
}

func TestParseClaudeStatusRealScreens(t *testing.T) {
	for name, want := range map[string]proto.SessionLive{
		"working.txt":       {Verb: "Frosting", ElapsedS: 27*60 + 16, TokensDown: 41500},
		"todos.txt":         {Verb: "Frosting", ElapsedS: 3723, ThoughtS: 3},
		"done_quoted.txt":   statusNone,
		"retry_429.txt":     {RetryError: "429 Synthetic rate limit for retry capture", RetryAttempt: 5, RetryMax: 10},
		"retry_500.txt":     {RetryError: "500 Synthetic upstream failure for retry capture", RetryAttempt: 4, RetryMax: 10},
		"retry_generic.txt": {RetryError: "API Error", RetryAttempt: 1, RetryMax: 10},
	} {
		b, err := os.ReadFile(filepath.Join("testdata", "claudestatus", name))
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := ParseStatus(string(b)); ok != (want != statusNone) || got != want {
			t.Errorf("%s: got %+v %v, want %+v", name, got, ok, want)
		}
	}
}

func TestSameLiveIgnoresWhenItWasRead(t *testing.T) {
	a := &proto.SessionLive{Verb: "Frosting", ElapsedS: 3, At: "2026-01-02T03:04:05Z"}
	b := &proto.SessionLive{Verb: "Frosting", ElapsedS: 3, At: "2026-01-02T03:04:06Z"}
	c := &proto.SessionLive{Verb: "Frosting", ElapsedS: 4, At: "2026-01-02T03:04:06Z"}
	if !SameLive(a, b) || SameLive(a, c) || SameLive(a, nil) || !SameLive(nil, nil) {
		t.Fatal("sameLive")
	}
}

func TestParseStatusOverflowGuards(t *testing.T) {
	maxInt := big.NewInt(math.MaxInt)
	overSec := new(big.Int).Add(maxInt, big.NewInt(1)).String()
	overHours := new(big.Int).Add(new(big.Int).Quo(maxInt, big.NewInt(3600)), big.NewInt(1)).String()
	maxHours := new(big.Int).Quo(maxInt, big.NewInt(3600)).String()
	remAfterMaxHours := new(big.Int).Rem(maxInt, big.NewInt(3600))
	overRemSec := new(big.Int).Add(remAfterMaxHours, big.NewInt(1)).String()

	for _, tc := range []struct {
		name string
		in   string
		want int
		ok   bool
	}{
		{"maxInt seconds", strconv.Itoa(math.MaxInt) + "s", math.MaxInt, true},
		{"maxInt+1 seconds", overSec + "s", 0, false},
		{"huge seconds", "999999999999999999999999s", 0, false},
		{"hours overflow mul", overHours + "h", 0, false},
		{"hours+sec overflow add", maxHours + "h " + overRemSec + "s", 0, false},
		{"huge minutes", "9999999999999999999m", 0, false},
		{"huge hours", "9999999999999999999h", 0, false},
	} {
		t.Run("duration/"+tc.name, func(t *testing.T) {
			got, ok := parseDuration(tc.in)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("parseDuration(%q) = (%d, %v), want (%d, %v)", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}

	// Token count overflow cases must return 0 rather than wrapping negative or overflowing int.
	for _, tc := range []struct {
		name string
		num  string
		unit string
		want int
	}{
		{"valid plain", "1,234", "", 1234},
		{"valid k", "22.8", "k", 22800},
		{"valid M", "1.5", "M", 1500000},
		{"overflow 20 digits", "10000000000000000000", "", 0},
		{"overflow k scaling", "10000000000000000", "k", 0},
		{"overflow M scaling", "10000000000000", "M", 0},
		{"overflow to +Inf via M", strings.Repeat("9", 305), "M", 0},
		{"overflow ParseFloat range", strings.Repeat("9", 400), "", 0},
		{"boundary exact 2^63", "9223372036854775808", "", 0},
	} {
		t.Run("count/"+tc.name, func(t *testing.T) {
			if got := parseCount(tc.num, tc.unit); got != tc.want {
				t.Fatalf("parseCount(%q, %q) = %d, want %d", tc.num, tc.unit, got, tc.want)
			}
		})
	}

	// End-to-end status line with overflowing duration and token count must never populate negative metrics.
	screen := statusBoxed("✻ Frosting… (" + overHours + "h · ↓ 10000000000000000000 tokens · thought for " + overSec + "s)")
	got, ok := ParseStatus(screen)
	if !ok {
		t.Fatal("expected status line verb to still parse")
	}
	if got.Verb != "Frosting" || got.ElapsedS != 0 || got.TokensDown != 0 || got.ThoughtS != 0 {
		t.Fatalf("overflowed status metrics leaked: %+v", got)
	}
}

func TestParseDurationAndCountRapid(t *testing.T) {
	maxInt := big.NewInt(math.MaxInt)
	maxIntPlusOne := float64(uint64(math.MaxInt) + 1)

	rapid.Check(t, func(t *rapid.T) {
		hStr := rapid.StringMatching(`([0-9]{1,22})?`).Draw(t, "h")
		mStr := rapid.StringMatching(`([0-9]{1,22})?`).Draw(t, "m")
		sStr := rapid.StringMatching(`([0-9]{1,22})?`).Draw(t, "s")
		var parts []string
		if hStr != "" {
			parts = append(parts, hStr+"h")
		}
		if mStr != "" {
			parts = append(parts, mStr+"m")
		}
		if sStr != "" {
			parts = append(parts, sStr+"s")
		}
		in := strings.Join(parts, " ")
		got, ok := parseDuration(in)
		if got < 0 {
			t.Fatalf("parseDuration(%q) returned negative %d", in, got)
		}
		if len(parts) == 0 {
			if ok || got != 0 {
				t.Fatalf("parseDuration(%q) = (%d, %v), want (0, false)", in, got, ok)
			}
		} else {
			total := new(big.Int)
			if hStr != "" {
				v, _ := new(big.Int).SetString(hStr, 10)
				total.Add(total, new(big.Int).Mul(v, big.NewInt(3600)))
			}
			if mStr != "" {
				v, _ := new(big.Int).SetString(mStr, 10)
				total.Add(total, new(big.Int).Mul(v, big.NewInt(60)))
			}
			if sStr != "" {
				v, _ := new(big.Int).SetString(sStr, 10)
				total.Add(total, v)
			}
			if total.Cmp(maxInt) > 0 {
				if ok || got != 0 {
					t.Fatalf("parseDuration(%q) = (%d, %v), want overflow (0, false)", in, got, ok)
				}
			} else {
				want := int(total.Int64())
				if !ok || got != want {
					t.Fatalf("parseDuration(%q) = (%d, %v), want (%d, true)", in, got, ok, want)
				}
			}
		}

		num := rapid.StringMatching(`[0-9]{1,25}(\.[0-9]{1,4})?`).Draw(t, "num")
		unit := rapid.SampledFrom([]string{"", "k", "K", "m", "M"}).Draw(t, "unit")
		c := parseCount(num, unit)
		if c < 0 {
			t.Fatalf("parseCount(%q, %q) returned negative %d", num, unit, c)
		}
		f, err := strconv.ParseFloat(num, 64)
		if err == nil {
			switch unit {
			case "k", "K":
				f *= 1e3
			case "m", "M":
				f *= 1e6
			}
			r := math.Round(f)
			if math.IsInf(r, 0) || math.IsNaN(r) || r < 0 || r >= maxIntPlusOne {
				if c != 0 {
					t.Fatalf("parseCount(%q, %q) = %d, want 0 on overflow", num, unit, c)
				}
			} else if want := int(r); c != want {
				t.Fatalf("parseCount(%q, %q) = %d, want %d", num, unit, c, want)
			}
		}
	})
}
