package autohandoff_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extmgr/autohandoff"
	"pgregory.net/rapid"
)

// The failed-note rule is a conjunction of "same version is healthy" with the
// version-moved escape. An error always keeps a same-version note; a different
// installed version always clears it; otherwise health is running or a
// program-less on-demand/declarations-only extension without an error.
func TestRapidFailureNoteCleared(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		same := rapid.Bool().Draw(rt, "sameVersion")
		noteTo, installed := "1.0.0", "1.0.1"
		if same {
			installed = noteTo
		}
		f := autohandoff.FailureNoteFacts{
			InstalledVersion: installed,
			Running:          rapid.Bool().Draw(rt, "running"),
			HasProgram:       rapid.Bool().Draw(rt, "hasProgram"),
			ProgramOnDemand:  rapid.Bool().Draw(rt, "onDemand"),
			StartError:       "",
		}
		if rapid.Bool().Draw(rt, "hasError") {
			f.StartError = "start failed"
		}
		got := autohandoff.FailureNoteCleared(noteTo, f)

		switch {
		case !same:
			if !got {
				rt.Fatalf("a different installed version must clear the note: %+v", f)
			}
		case f.StartError != "":
			if got {
				rt.Fatalf("an error must keep the same-version note: %+v", f)
			}
		case f.Running:
			if !got {
				rt.Fatalf("a running program must clear the note: %+v", f)
			}
		default:
			want := !f.HasProgram && f.ProgramOnDemand
			if got != want {
				rt.Fatalf("cleared = %v for %+v, want %v", got, f, want)
			}
		}
	})
}

// Concrete states pin the boundary cases the manager observes.
func TestFailureNoteClearedStates(t *testing.T) {
	note := "9.9.9"
	cases := []struct {
		name string
		to   string
		f    autohandoff.FailureNoteFacts
		want bool
	}{
		{"still the failed version, program error", note,
			autohandoff.FailureNoteFacts{InstalledVersion: note, HasProgram: true, StartError: "no bwrap"}, false},
		{"still the failed version, program stopped without error", note,
			autohandoff.FailureNoteFacts{InstalledVersion: note, HasProgram: true}, false},
		{"still the failed version, running", note,
			autohandoff.FailureNoteFacts{InstalledVersion: note, HasProgram: true, Running: true}, true},
		{"no program, on-demand, no error", note,
			autohandoff.FailureNoteFacts{InstalledVersion: note, ProgramOnDemand: true}, true},
		{"no program, on-demand, error", note,
			autohandoff.FailureNoteFacts{InstalledVersion: note, ProgramOnDemand: true, StartError: "boom"}, false},
		{"no program, resident manifest, no error", note,
			autohandoff.FailureNoteFacts{InstalledVersion: note}, false},
		{"owner moved to another version", note,
			autohandoff.FailureNoteFacts{InstalledVersion: "10.0.0", StartError: "old error"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := autohandoff.FailureNoteCleared(tc.to, tc.f); got != tc.want {
				t.Fatalf("FailureNoteCleared = %v, want %v (%+v)", got, tc.want, tc.f)
			}
		})
	}
}
