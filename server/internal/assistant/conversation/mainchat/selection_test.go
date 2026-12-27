package mainchat

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var (
	at      = time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC)
	rotated = &assistantwire.SessionRef{MachineID: box, SessionID: "older"}
	current = RestoreSelection("main", box, "rev", rotated, []Former{NewFormer(box, "older", at)})
	started = assistantwire.SessionRef{MachineID: "other", SessionID: "new"}
)

// Receipts and queued turns already stored hold these digests.
func TestVersionIsStable(t *testing.T) {
	if got := RestoreSelection("main", "server", "seed", nil, nil).Version(); got != "e04a966f52dbae7b6a84dde7c860ad0c1b95f99cfda700a299f9811f08603b80" {
		t.Errorf("version = %s", got)
	}
}

// Every change since a start began supersedes it, with a reservation or without one.
func TestACommitNeedsTheSelectionItStartedFrom(t *testing.T) {
	reserved, err := current.Reserved(current.Version(), "op")
	must(t, err)
	if reserved.main != "main" || reserved.Version() == current.Version() {
		t.Fatalf("a reservation moved the route or kept the version: %+v", reserved)
	}
	for _, tc := range []struct {
		name string
		next func(Selection) Selection
		ok   bool
	}{
		{"nothing changed", func(s Selection) Selection { return s }, true},
		{"another choice", func(s Selection) Selection { return s.Chosen("chosen", box) }, false},
		{"the same one again", func(s Selection) Selection { return s.Renewed(s, true, "again") }, false},
		{"cleared", Selection.Cleared, false},
		{"put away", func(s Selection) Selection { return s.PutAway(NewFormer(box, "main", at)) }, false},
		{"rotated", func(s Selection) Selection { return s.Rotated(NewFormer(box, "main", at)) }, false},
		{"another reservation", func(s Selection) Selection { s, _ = s.Reserved(s.Version(), "later"); return s }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, commit := range map[string]func() (Selection, error){
				"version": func() (Selection, error) { return tc.next(current).Committed(started, "", current.Version(), false) },
				"op":      func() (Selection, error) { return tc.next(reserved).Committed(started, "op", "", false) },
			} {
				got, err := commit()
				if tc.ok && (err != nil || got.main != "new" || got.machine != "other" || got.rotatedFrom != nil) {
					t.Errorf("%s: %+v %v", name, got, err)
				}
				if !tc.ok && (!errors.Is(err, settings.ErrProfileConflict) || got.main == "new") {
					t.Errorf("%s: a superseded start was committed: %+v %v", name, got, err)
				}
			}
			if _, err := tc.next(current).Reserved(current.Version(), "op"); (err == nil) != tc.ok {
				t.Errorf("reservation: %v", err)
			}
		})
	}
	if got, err := current.Committed(started, "", current.Version(), true); err == nil || got.main != "main" {
		t.Errorf("an external start replaced the main conversation: %+v %v", got, err)
	}
	if got, err := current.Cleared().Committed(started, "", current.Cleared().Version(), true); err != nil || got.main != "new" {
		t.Errorf("an external start of a cleared one: %+v %v", got, err)
	}
	fresh := RestoreSelection("", "", "", rotated, nil)
	if got, err := fresh.Committed(started, "", fresh.Version(), false); err != nil || got.rotatedFrom != rotated {
		t.Errorf("the next conversation lost its link to the rotated one: %+v %v", got, err)
	}
}

func TestSelectionChanges(t *testing.T) {
	if got := current.Cleared(); got.main != "" || got.machine != "" || got.rotatedFrom != nil || len(got.former) != 1 {
		t.Errorf("cleared: %+v", got)
	}
	if got := current.Forgotten("next"); got.rotatedFrom != nil || got.revision != "next" || got.main != "main" {
		t.Errorf("forgotten: %+v", got)
	}
	if got := current.Bound("main", "other"); got.machine != box {
		t.Errorf("a confirmed machine was replaced: %+v", got)
	}
	legacy := RestoreSelection("main", "", "", nil, nil)
	if legacy.Bound("main", box).machine != box || legacy.Bound("another", box).machine != "" {
		t.Error("a legacy binding is filled in only for its own conversation")
	}
	if got := current.Renewed(current, false, "next"); got.revision != "rev" {
		t.Errorf("an unrelated edit renewed the revision: %+v", got)
	}
	if got := current.Chosen("main", "other").Renewed(current, false, "next"); got.revision != "next" {
		t.Errorf("another machine kept the revision: %+v", got)
	}
}

func TestPutAwayListsFormerOnesNewestFirst(t *testing.T) {
	s := Selection{}
	for i := range maxFormer + 2 {
		s = s.PutAway(NewFormer(box, fmt.Sprint("m", i), at))
	}
	if len(s.former) != maxFormer || s.former[0].session != "m11" || s.former[maxFormer-1].session != "m2" {
		t.Fatalf("former: %+v", s.former)
	}
	kept := slices.Clone(s.former)
	again := s.Rotated(NewFormer(box, "m5", at.Add(time.Hour)))
	if len(again.former) != maxFormer || again.former[0].session != "m5" || slices.ContainsFunc(again.former[1:], func(f Former) bool { return f.session == "m5" }) {
		t.Errorf("one put away again is listed once, first: %+v", again.former)
	}
	if again.rotatedFrom == nil || again.rotatedFrom.SessionID != "m5" || !slices.Equal(s.former, kept) {
		t.Errorf("rotated: %+v, before %+v", again.rotatedFrom, s.former)
	}
}
