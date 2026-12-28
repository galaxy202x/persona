package conversationhistory

import (
	"fmt"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

type holdModel struct {
	active        int
	writeCount    int
	notedValid    bool
	noted         int
	possibleReach bool
	kept          bool
}

func (m *holdModel) reset() { *m = holdModel{} }

// Random operation sequences check OriginHolds' safety rules: a note is taken back only when every start ended
// without a possible reach, the book was readable and the hold's own first fresh write is still there; a note is
// never taken from a conversation that may have started, and holds drain to zero.
func TestOriginHoldsStateMachineProperties(t *testing.T) {
	sawBeginEnded, sawRemoved, sawKeptReach, sawKeptUnreadable, sawKeptSecondWrite, sawShared, sawFresh, sawNotFresh := false, false, false, false, false, false, false, false
	{
		var h OriginHolds[int]
		bookA := map[string]*int{}
		h.Begin("a")
		if h.Fresh("a") {
			t.Fatal("Fresh before a note was written")
		}
		sawNotFresh = true
		n := 1
		bookA["a"] = &n
		h.Noted("a", true, 1)
		if !h.Fresh("a") {
			t.Fatal("Fresh after the first note was written")
		}
		sawFresh = true
		if !h.End(bookA, "a", true) {
			t.Fatal("End did not remove the fresh unsent note")
		}
		if _, still := bookA["a"]; still {
			t.Fatal("End left the fresh note behind")
		}
		sawRemoved = true
		sawBeginEnded = true

		bookB := map[string]*int{}
		h.Begin("b")
		n = 2
		bookB["b"] = &n
		h.Noted("b", true, 2)
		h.Answered("b", false)
		if h.End(bookB, "b", true) {
			t.Fatal("End removed a note after a possible reach")
		}
		sawKeptReach = true

		bookC := map[string]*int{}
		h.Begin("c")
		n = 3
		bookC["c"] = &n
		h.Noted("c", true, 3)
		if h.End(bookC, "c", false) {
			t.Fatal("End removed a note while the book was unreadable")
		}
		sawKeptUnreadable = true

		bookD := map[string]*int{}
		h.Begin("d")
		n = 4
		bookD["d"] = &n
		h.Noted("d", true, 4)
		h.Noted("d", false, 4)
		if h.End(bookD, "d", true) {
			t.Fatal("End removed a note written twice")
		}
		sawKeptSecondWrite = true

		bookE := map[string]*int{}
		h.Begin("e")
		h.Begin("e")
		sawShared = true
		n = 5
		bookE["e"] = &n
		h.Noted("e", true, 5)
		if h.End(bookE, "e", true) {
			t.Fatal("End removed a note while another start still held it")
		}
		if !h.End(bookE, "e", true) {
			t.Fatal("last End did not remove the fresh unsent note")
		}
		if len(h.held) != 0 {
			t.Fatalf("deterministic holds left behind: %d", len(h.held))
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		var holds OriginHolds[int]
		book := map[string]*int{}
		models := map[string]*holdModel{"a": {}, "b": {}}
		ids := []string{"a", "b"}
		steps := rapid.IntRange(1, 30).Draw(rt, "steps")
		for step := range steps {
			id := rapid.SampledFrom(ids).Draw(rt, fmt.Sprintf("id_%d", step))
			op := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("op_%d", step))
			m := models[id]
			switch op {
			case 0:
				holds.Begin(id)
				m.active++
				sawShared = sawShared || m.active > 1
			case 1:
				if m.active == 0 {
					continue
				}
				n := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("n_%d", step))
				fresh := book[id] == nil
				v := n
				book[id] = &v
				holds.Noted(id, fresh, n)
				if m.writeCount == 0 && fresh {
					m.notedValid = true
					m.noted = n
				} else {
					m.notedValid = false
				}
				m.writeCount++
			case 2:
				unsent := rapid.Bool().Draw(rt, fmt.Sprintf("unsent_%d", step))
				holds.Answered(id, unsent)
				if m.active > 0 && !unsent {
					m.possibleReach = true
					m.kept = true
				}
			case 3:
				readable := rapid.Bool().Draw(rt, fmt.Sprintf("readable_%d", step))
				had := m.active > 0
				hadNote := book[id] != nil
				got := holds.End(book, id, readable)
				if !had {
					if got {
						rt.Fatalf("End(%q) removed a note without a hold", id)
					}
					continue
				}
				m.kept = m.kept || !readable
				m.active--
				if m.active > 0 {
					if got {
						rt.Fatalf("End(%q) removed a note while another start still holds it", id)
					}
				} else {
					wantGone := !m.kept && m.notedValid && m.writeCount == 1
					if got != wantGone {
						rt.Fatalf("End(%q) = %v, want %v (model %+v)", id, got, wantGone, *m)
					}
					if got {
						if _, still := book[id]; still {
							rt.Fatalf("End(%q) reported removed but book still holds it", id)
						}
						sawRemoved = true
					} else if hadNote {
						if _, exists := book[id]; !exists {
							rt.Fatalf("End(%q) returned false but the note is gone", id)
						}
					}
					if m.possibleReach {
						sawKeptReach = true
					}
					if m.kept && !m.possibleReach {
						sawKeptUnreadable = true
					}
					if m.writeCount > 1 {
						sawKeptSecondWrite = true
					}
					m.reset()
				}
			case 4:
				wantFresh := m.active == 1 && m.notedValid && m.writeCount == 1 && !m.kept
				if got := holds.Fresh(id); got != wantFresh {
					rt.Fatalf("Fresh(%q) = %v, want %v (model %+v)", id, got, wantFresh, *m)
				}
				if wantFresh {
					sawFresh = true
				} else if m.active > 0 {
					sawNotFresh = true
				}
			}
			if m.active > 0 {
				sawBeginEnded = true
			}
			expectedHeld := 0
			for _, k := range ids {
				if models[k].active > 0 {
					expectedHeld++
				}
			}
			if len(holds.held) != expectedHeld {
				rt.Fatalf("step %d: held ids = %d, want %d", step, len(holds.held), expectedHeld)
			}
		}
		// Drain every open hold with an unsent answer; the tracker must end empty.
		for _, id := range ids {
			for models[id].active > 0 {
				holds.Answered(id, true)
				holds.End(book, id, true)
				models[id].active--
			}
		}
		if len(holds.held) != 0 {
			rt.Fatalf("holds left behind: %d", len(holds.held))
		}
	})
	if !sawBeginEnded || !sawRemoved || !sawKeptReach || !sawKeptUnreadable || !sawKeptSecondWrite || !sawShared || !sawFresh || !sawNotFresh {
		t.Fatalf("coverage missing: active=%v removed=%v keptReach=%v keptUnreadable=%v keptSecondWrite=%v shared=%v fresh=%v notFresh=%v",
			sawBeginEnded, sawRemoved, sawKeptReach, sawKeptUnreadable, sawKeptSecondWrite, sawShared, sawFresh, sawNotFresh)
	}
}

func TestOriginHoldsConcurrentLifecycleIsRaceFree(t *testing.T) {
	var holds OriginHolds[int]
	const workers = 8

	// Distinct ids: every worker's start is fresh, unsent, and removes its own note.
	var wg sync.WaitGroup
	removed := make(chan bool, workers)
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			id := fmt.Sprintf("solo-%d", w)
			book := map[string]*int{}
			holds.Begin(id)
			n := w
			book[id] = &n
			holds.Noted(id, true, n)
			holds.Answered(id, true)
			removed <- holds.End(book, id, true)
			_, still := book[id]
			if still {
				t.Errorf("worker %d: note still present after End", w)
			}
		}(w)
	}
	wg.Wait()
	close(removed)
	for got := range removed {
		if !got {
			t.Fatal("a fresh unsent start did not remove its note")
		}
	}
	if len(holds.held) != 0 {
		t.Fatalf("distinct workers left %d holds", len(holds.held))
	}

	// Shared id: several starts race to end; only the last one may take the note back.
	const sharedStarts = 6
	note := 42
	for range sharedStarts {
		holds.Begin("shared")
	}
	holds.Noted("shared", true, note)
	books := make([]map[string]*int, sharedStarts)
	for i := range books {
		books[i] = map[string]*int{"shared": &note}
	}
	results := make([]bool, sharedStarts)
	for i := range sharedStarts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = holds.End(books[i], "shared", true)
		}(i)
	}
	wg.Wait()
	trueCount, stillCount := 0, 0
	for i, got := range results {
		if got {
			trueCount++
			if _, still := books[i]["shared"]; still {
				t.Errorf("book %d still has the note after End returned true", i)
			}
		} else if _, still := books[i]["shared"]; still {
			stillCount++
		}
	}
	if trueCount != 1 || stillCount != sharedStarts-1 {
		t.Fatalf("shared ends: %d removed, %d kept; want 1 removed and %d kept", trueCount, stillCount, sharedStarts-1)
	}
	if len(holds.held) != 0 {
		t.Fatalf("shared id left %d holds", len(holds.held))
	}
}
