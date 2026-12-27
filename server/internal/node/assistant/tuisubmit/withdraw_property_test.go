//go:build unix

package tuisubmit

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"pgregory.net/rapid"
)

// Any messages, some of which recovery had settled as unconfirmed before their line came, any order of withdrawals,
// before the typing starts and while it runs: each message is typed or withdrawn, never both or neither. The typed ones
// go in in order, the hub ends up with "cancelled" for exactly the withdrawn ones, and a restart replays nothing.
func TestWithdrawAndTypingProperty(t *testing.T) {
	root := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(root, "")
		if err != nil {
			rt.Fatal(err)
		}
		f := &inputFixture{t, filepath.Join(dir, "inputs.json"), filepath.Join(dir, "session.jsonl")}
		writeInputFixture(t, f.session, nil)
		j, err := OpenInputJournal(f.journal)
		if err != nil {
			rt.Fatal(err)
		}
		defer j.Close()
		if err := j.save(nil); err != nil {
			rt.Fatal(err)
		}
		w := NewWaiting(j, func([]string, string) {})
		recovered := rapid.SliceOfN(rapid.Bool(), 1, 4).Draw(rt, "recovered")
		inputs := make(chan []byte, len(recovered))
		var ids []string
		for i, settled := range recovered {
			id := fmt.Sprint(i)
			line := withContent(f.accept(id))
			if settled {
				in, _ := ownedInput(line)
				in.Waiting, in.Status, in.Line = true, tuiInputUnconfirmed, nil
				if err := j.save(append(slices.Clone(j.inputs), in)); err != nil {
					rt.Fatal(err)
				}
			}
			ids = append(ids, id)
			w.Add(line)
			inputs <- line
		}
		close(inputs)
		order := rapid.Permutation(ids).Draw(rt, "order")
		order = order[:rapid.IntRange(0, len(ids)).Draw(rt, "withdrawals")]
		early := rapid.IntRange(0, len(order)).Draw(rt, "early")
		var back []string
		var failed error
		withdraw := func(ids []string) {
			for _, id := range ids {
				_, ok, err := w.Withdraw("token-" + id)
				if ok {
					back = append(back, id)
				}
				failed = cmp.Or(failed, err)
			}
		}
		withdraw(order[:early])
		if len(back) != early {
			rt.Fatalf("withdrew %q of %q before any typing", back, order[:early])
		}
		var sent []string
		if rapid.Bool().Draw(rt, "reported before the typing") { // the hub's receipt drops the journal's rows
			sent = f.report()
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			withdraw(order[early:])
		}()
		var typed []string
		NewSubmitter(j, f.journal, InputPane{}).Typing("", func(_ context.Context, text string) error {
			typed = append(typed, text)
			return nil
		}, func() string { return f.session }).Withdrawing(w).Telling(io.Discard, func([]devicewire.ModelInputReport) {},
			func(err error, _ int) { rt.Errorf("undelivered: %v", err) }).Loop(t.Context(), nil, inputs)
		<-done
		if failed != nil {
			rt.Fatal(failed)
		}
		stay := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(back, id) })
		if len(typed) != len(stay) {
			rt.Fatalf("withdrew %q of %q and typed %d", back, ids, len(typed))
		}
		for i, id := range stay {
			if want := tuiDeliveryMarker("token-" + id); typed[i] != "words\n\n"+want {
				rt.Fatalf("typed %q in place %d; want %q", typed[i], i, want)
			}
		}
		final := f.report()
		var cancelled []string
		for _, id := range ids {
			last := "" // what the hub is left with; a recovered copy may have been reported unconfirmed first
			for _, r := range append(slices.Clone(sent), final...) {
				if state, of, _ := strings.Cut(r, " "); of == id {
					last = state
				}
			}
			if last == string(tuiInputCancelled) {
				cancelled = append(cancelled, id)
			}
		}
		slices.Sort(back)
		if left := j.accepted(); !slices.Equal(cancelled, back) || len(left) != 0 {
			rt.Fatalf("withdrew %q, the hub got %q, still accepted %v", back, cancelled, left)
		}
	})
}
