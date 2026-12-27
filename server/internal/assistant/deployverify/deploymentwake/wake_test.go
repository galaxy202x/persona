package deploymentwake

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestValidTarget(t *testing.T) {
	if !ValidTarget("") || !ValidTarget(TargetMain) {
		t.Fatal("empty and main must be valid")
	}
	if ValidTarget("some-conversation-id") {
		t.Fatal("arbitrary target must be invalid")
	}
}

func baseReport() assistantwire.DeploymentFailure {
	return assistantwire.DeploymentFailure{
		Batch: "b", Stage: "s", Log: "/tmp/l.log", Fingerprint: "fp", Summary: "boom",
	}
}

func TestValidateBounds(t *testing.T) {
	if err := Validate(baseReport()); err != nil {
		t.Fatalf("valid report: %v", err)
	}
	cases := map[string]func(*assistantwire.DeploymentFailure){
		"empty batch":       func(f *assistantwire.DeploymentFailure) { f.Batch = "" },
		"empty stage":       func(f *assistantwire.DeploymentFailure) { f.Stage = "" },
		"empty log":         func(f *assistantwire.DeploymentFailure) { f.Log = "" },
		"empty fingerprint": func(f *assistantwire.DeploymentFailure) { f.Fingerprint = "" },
		"empty summary":     func(f *assistantwire.DeploymentFailure) { f.Summary = "" },
		"long batch":        func(f *assistantwire.DeploymentFailure) { f.Batch = strings.Repeat("a", 201) },
		"long summary":      func(f *assistantwire.DeploymentFailure) { f.Summary = strings.Repeat("a", 4001) },
		"too many prs": func(f *assistantwire.DeploymentFailure) {
			for i := 0; i < 51; i++ {
				f.PRs = append(f.PRs, "#1")
			}
		},
		"long pr": func(f *assistantwire.DeploymentFailure) {
			f.PRs = []string{strings.Repeat("x", 501)}
		},
	}
	for name, mutate := range cases {
		f := baseReport()
		mutate(&f)
		if err := Validate(f); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
}

func TestResolveMainMachineGate(t *testing.T) {
	same := func(a, b string) bool { return a == b }
	if to, ok := ResolveMain("main-1", "box", "box", same); !ok || to != "main-1" {
		t.Fatalf("routing machine should resolve main, got %q %v", to, ok)
	}
	if _, ok := ResolveMain("main-1", "box", "other", same); ok {
		t.Fatal("non-routing machine must not address main")
	}
	if _, ok := ResolveMain("", "box", "box", same); ok {
		t.Fatal("empty main must be refused")
	}
	if _, ok := ResolveMain("main-1", "box", "box", nil); ok {
		t.Fatal("nil machine comparator must be refused")
	}
}

func TestKeySeparatesMachineRouteAndFingerprint(t *testing.T) {
	// The stored form: a saved fingerprint must still match after an upgrade.
	if got, want := Key("box", TargetMain, "fp"), "cccae4eff055c06d4680429f1d706061086a79983d35a28a9704c781f873579c"; got != want {
		t.Fatalf("Key = %s, want %s", got, want)
	}
	keys := map[string]bool{}
	for _, parts := range [][3]string{{"box", TargetMain, "fp"}, {"box", "todo_1", "fp"}, {"other", TargetMain, "fp"}, {"box", TargetMain, "fp2"}} {
		keys[Key(parts[0], parts[1], parts[2])] = true
	}
	if len(keys) != 4 {
		t.Fatalf("%d keys for 4 failures", len(keys))
	}
}

func TestAdmit(t *testing.T) {
	now := time.Date(2026, 12, 27, 9, 0, 0, 1, time.UTC)
	live, expired := now.Add(-24*time.Hour+time.Nanosecond), now.Add(-24*time.Hour)
	for _, tc := range []struct {
		name       string
		seen, want map[string]time.Time // want nil: refused
	}{
		{"first ever", nil, map[string]time.Time{"key": now}},
		{"repeated at once", map[string]time.Time{"key": now}, nil},
		{"repeated just inside the window", map[string]time.Time{"key": live, "old": expired}, nil},
		{"repeated once the window has passed", map[string]time.Time{"key": expired}, map[string]time.Time{"key": now}},
		{"others kept and expired", map[string]time.Time{"live": live, "old": expired}, map[string]time.Time{"live": live, "key": now}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := maps.Clone(tc.seen)
			next, id, admitted := Admit(tc.seen, "key", now)
			if admitted != (tc.want != nil) || !maps.Equal(next, tc.want) {
				t.Errorf("admitted %v with %v, want %v", admitted, next, tc.want)
			}
			if want := "deployment-key-20261227T090000.000000001"; admitted && id != want || !admitted && id != "" {
				t.Errorf("delivery ID %q, want %q only when admitted", id, want)
			}
			if !maps.Equal(tc.seen, before) {
				t.Errorf("the table handed in became %v", tc.seen)
			}
		})
	}
}

func TestAdmitGivesEachOccurrenceItsOwnDelivery(t *testing.T) {
	at := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	seen, first, _ := Admit(nil, "key", at)
	if _, second, admitted := Admit(seen, "key", at.Add(24*time.Hour)); !admitted || second == first {
		t.Fatalf("the later occurrence: admitted %v, delivery %q after %q", admitted, second, first)
	}
}
