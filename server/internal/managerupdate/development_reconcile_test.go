package managerupdate

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/update"
	"pgregory.net/rapid"
)

func genDevelopmentImage(t *rapid.T, label string) *DevelopmentImage {
	if !rapid.Bool().Draw(t, label+"_present") {
		return nil
	}
	letter := rapid.SampledFrom([]string{"a", "b", "c"}).Draw(t, label+"_letter")
	return &DevelopmentImage{
		Target: devicewire.DevelopmentBuild(
			strings.Repeat(letter, 40),
			"web-dev-"+strings.Repeat(letter, 12)+"-202611230907",
			202611230907,
		),
		SHA256: strings.Repeat(letter, 64),
	}
}

func TestReconcileDevelopmentStateProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		found := rapid.Bool().Draw(t, "found")
		launcher := rapid.SampledFrom([]string{"v1/1/aaa", "v2/2/bbb", "v3/3/ccc"}).Draw(t, "launcher")
		savedLauncher := rapid.SampledFrom([]string{"", "v1/1/aaa", "v2/2/bbb", "v3/3/ccc"}).Draw(t, "saved_launcher")
		saved := developmentState{
			Launcher:        savedLauncher,
			Current:         genDevelopmentImage(t, "current"),
			Previous:        genDevelopmentImage(t, "previous"),
			Tried:           rapid.SampledFrom([]string{"", "web-dev-deadbeef-1"}).Draw(t, "tried"),
			RequiresCurrent: rapid.Bool().Draw(t, "requires_current"),
		}

		next, persist := reconcileDevelopmentState(found, saved, launcher)

		if next.Launcher != launcher {
			t.Fatalf("next.Launcher = %q, want %q", next.Launcher, launcher)
		}
		if !found || (saved.Launcher != launcher && !saved.RequiresCurrent) {
			if next != (developmentState{Launcher: launcher}) || persist {
				t.Fatalf("reset case returned (%+v, persist=%v), want clean launcher state", next, persist)
			}
		} else {
			if next.RequiresCurrent != saved.RequiresCurrent || next.Current != saved.Current || next.Previous != saved.Previous || next.Tried != saved.Tried {
				t.Fatalf("preserved case mutated worker fields: got %+v, saved %+v", next, saved)
			}
			wantPersist := saved.Launcher != launcher && saved.Current != nil
			if persist != wantPersist {
				t.Fatalf("persist = %v, want %v (saved=%+v, launcher=%q)", persist, wantPersist, saved, launcher)
			}
		}

		// Reconciling an already-reconciled state is idempotent and never requests persistence again.
		again, persistAgain := reconcileDevelopmentState(true, next, launcher)
		if again != next || persistAgain {
			t.Fatalf("second reconcile = (%+v, persist=%v), want (%+v, false)", again, persistAgain, next)
		}
	})
}

func TestLoadDevelopmentStateClearsOmittedFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	full := developmentState{
		Launcher:        "v1/1/aaa",
		Current:         &DevelopmentImage{Target: devicewire.DevelopmentBuild(strings.Repeat("a", 40), "web-dev-aaaaaaaaaaaa-202611230907", 202611230907), SHA256: strings.Repeat("a", 64)},
		Previous:        &DevelopmentImage{Target: devicewire.DevelopmentBuild(strings.Repeat("b", 40), "web-dev-bbbbbbbbbbbb-202611230907", 202611230907), SHA256: strings.Repeat("b", 64)},
		Tried:           "web-dev-cccccccccccc-202611230907",
		RequiresCurrent: true,
	}
	if err := update.Save(path, full); err != nil {
		t.Fatal(err)
	}
	got, found, err := loadDevelopmentState(path)
	if !found || err != nil || !got.RequiresCurrent || got.Previous == nil || got.Tried == "" {
		t.Fatalf("first load = (%+v, %v, %v)", got, found, err)
	}
	minimal := developmentState{Launcher: "v2/2/bbb"}
	if err := update.Save(path, minimal); err != nil {
		t.Fatal(err)
	}
	got, found, err = loadDevelopmentState(path)
	if !found || err != nil {
		t.Fatalf("second load = (%+v, %v, %v)", got, found, err)
	}
	if got != minimal {
		t.Fatalf("second load retained stale omitted fields: got %+v, want %+v", got, minimal)
	}
}
