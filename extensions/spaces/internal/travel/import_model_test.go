package travel

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// A single provider reservation, independently modeled as three pieces of
// state: its latest provider version, the owner's editable record, and the
// active/canceled partition. The oracle never reads the importer's link,
// change planner, merge function or fingerprints.
type bookingModel struct {
	id            string
	version       int
	providerPlace string
	place         string
	title         string
	price         int
	note          string
	canceled      bool
}

func (m bookingModel) assert(t *testing.T, f *fixture, step int) {
	t.Helper()
	_, item, err := f.b.Find(m.id)
	if err != nil {
		t.Fatalf("step %d: missing original plan %v", step, err)
	}
	if len(f.sp.Entities) != 2 || item.Title != m.title || item.Values["place"] != m.place ||
		item.Values["cost"] != float64(m.price) || item.Values["note"] != m.note {
		t.Fatalf("step %d: lost or duplicated owner data, expected %+v, got %v", step, m, item)
	}
	tr := f.open(t)
	r := tr.Report()
	canceled, err := tr.CanceledBookings()
	if err != nil {
		t.Fatalf("step %d: %v", step, err)
	}
	if len(canceled)+len(r.Plans) != 1 || r.Totals.Plans != len(r.Plans) {
		t.Fatalf("step %d: active %v, canceled %v", step, r.Plans, canceled)
	}
	if m.canceled {
		if len(canceled) != 1 || canceled[0].PlanID != m.id || canceled[0].Cost != strconv.Itoa(m.price) || r.Spending.Recorded != "0" {
			t.Fatalf("step %d: canceled booking leaked into active costs", step)
		}
	} else if len(r.Plans) != 1 || r.Plans[0].ID != m.id || r.Spending.Recorded != strconv.Itoa(m.price) {
		t.Fatalf("step %d: active plan or budget mismatch %+v", step, r)
	}
}

func reopenBooking(t *testing.T, f *fixture) {
	t.Helper()
	var base kernel.Base
	if err := json.Unmarshal([]byte(snapshot(t, f)), &base); err != nil {
		t.Fatal(err)
	}
	if err := base.Check(); err != nil {
		t.Fatal(err)
	}
	f.b, f.sp = &base, base.Spaces[0]
}

func (m *bookingModel) edit(t *testing.T, f *fixture, step int, location bool) {
	t.Helper()
	m.price += step + 1
	m.note = fmt.Sprintf("Owner note %d", step)
	fields := map[string]any{"cost": m.price, "note": m.note}
	if location {
		m.place = fmt.Sprintf("Local meeting point %d", step)
		fields["place"] = m.place
	}
	if _, err := f.sp.PutEntity(f.b, kernel.EntityInput{ID: m.id, Values: fields}, fixed.Add(time.Duration(step)*time.Minute)); err != nil {
		t.Fatal(err)
	}
}

func (m *bookingModel) transition(t *testing.T, f *fixture, step int, decision Decision, cancel bool, coverage map[string]int) {
	t.Helper()
	seq := m.version + 1
	location := fmt.Sprintf("Platform %d", seq)
	title := fmt.Sprintf("Express %d", seq)
	payload := trainTimes + "\nLOCATION:" + location
	if cancel {
		payload = "STATUS:CANCELLED"
	}
	in := invitation(meeting("line", title, seq, payload))
	p := previewFile(t, f, in)
	want := Update
	pick := Accept
	switch {
	case cancel && m.canceled:
		want = Refresh
	case cancel:
		want = Cancel
	case m.providerPlace != m.place:
		want = Conflict
		pick = decision
	case m.canceled:
		want = Restore
	}
	if len(p.Rows) != 1 || p.Rows[0].Kind != want {
		t.Fatalf("step %d: expected %s, got %+v", step, want, p.Rows)
	}
	now := fixed.Add(time.Duration(step) * time.Minute)
	if want == Conflict {
		before := snapshot(t, f)
		if _, err := f.open(t).ApplyImport(f.b, now, in, p.Token, []Selection{{1, Accept}}); !errors.Is(err, ErrSelection) || snapshot(t, f) != before {
			t.Fatalf("step %d: implicit conflict resolution wrote data: %v", step, err)
		}
		coverage[string(pick)]++
	}
	applied, err := f.open(t).ApplyImport(f.b, now, in, p.Token, []Selection{{1, pick}})
	if err != nil || len(applied.Changed) != 1 || applied.Changed[0].PlanID != m.id {
		t.Fatalf("step %d: %+v, %v", step, applied, err)
	}
	m.version, m.canceled = seq, cancel
	if !cancel {
		m.providerPlace, m.title = location, title
		if pick != KeepLocal {
			m.place = location
		}
	}
	coverage[string(want)]++
	// Simulate redelivery after a process restart. A stale approval has
	// no authority even if the provider repeats the exact same event.
	reopenBooking(t, f)
	saved := snapshot(t, f)
	if _, err := f.open(t).ApplyImport(f.b, now, in, p.Token, []Selection{{1, pick}}); !errors.Is(err, ErrStale) || snapshot(t, f) != saved {
		t.Fatalf("step %d: stale apply mutated the record: %v", step, err)
	}
	if next := previewFile(t, f, in); next.Rows[0].Kind != Unchanged {
		t.Fatalf("step %d: applied revision not recognized %+v", step, next)
	}
	coverage["replay"]++
}

func (m *bookingModel) recovery(t *testing.T, f *fixture, step int, editBeforeRestore bool, coverage map[string]int) {
	t.Helper()
	if !m.canceled {
		m.transition(t, f, step, Accept, true, coverage)
		return
	}
	list, err := f.open(t).CanceledBookings()
	if err != nil || len(list) != 1 {
		t.Fatalf("step %d: canceled list %+v %v", step, list, err)
	}
	token := list[0].RestoreToken
	if editBeforeRestore {
		m.edit(t, f, step, false)
	}
	reopenBooking(t, f)
	before := snapshot(t, f)
	now := fixed.Add(time.Duration(step) * time.Minute)
	_, err = f.open(t).RestoreBooking(now, m.id, token)
	if editBeforeRestore {
		if !errors.Is(err, ErrStale) || snapshot(t, f) != before {
			t.Fatalf("step %d: stale restore succeeded: %v", step, err)
		}
		coverage["stale_restore"]++
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	m.canceled = false
	saved := snapshot(t, f)
	if _, err := f.open(t).RestoreBooking(now, m.id, token); !errors.Is(err, ErrRestore) || saved != snapshot(t, f) {
		t.Fatalf("step %d: repeated restore: %v", step, err)
	}
	// Restoring a plan is an explicit owner choice. The old cancellation
	// must not become an ordinary accepted change after this operation.
	in := invitation(meeting("line", "Canceled", m.version, "STATUS:CANCELLED"))
	p := previewFile(t, f, in)
	if p.Rows[0].Kind != Conflict {
		t.Fatalf("step %d: old cancellation silently revived", step)
	}
	coverage["manual_restore"]++
}

func TestBookingReconciliationModel(t *testing.T) {
	// Fixed seeds make every failure reproducible. Check the model after
	// every step and require positive coverage of every important edge.
	for _, seed := range []uint64{1, 13, 23, 42, 97, 241, 2026, 42377, 777, 4096, 31337, 65537} {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, seed+1))
			f := makeTrip(t, "UTC")
			initial := invitation(meeting("line", "Express 1", 1, trainTimes+"\nLOCATION:Platform 1"))
			m := bookingModel{version: 1, id: importFile(t, f, initial).Changed[0].PlanID,
				title: "Express 1", providerPlace: "Platform 1", place: "Platform 1"}
			m.edit(t, f, 0, false)
			coverage := map[string]int{}
			// Exercise both resolutions and both restoration routes in
			// every seed, then explore arbitrary orderings of all commands.
			// Resolve the outstanding local edit before canceling again.
			// The next newer live invitation then exercises a clean provider
			// restoration as well as the earlier conflicting restoration.
			prefix := []int{1, 3, 1, 2, 4, 5, 6, 3, 4, 4, 3, 3, 7, 8}
			for i := range 72 {
				step := i + 1
				event := r.IntN(10)
				if i < len(prefix) {
					event = prefix[i]
				}
				switch event {
				case 0:
					m.edit(t, f, step, false)
				case 1:
					m.edit(t, f, step, true)
				case 2:
					m.transition(t, f, step, KeepLocal, false, coverage)
				case 3:
					m.transition(t, f, step, UseCalendar, false, coverage)
				case 4:
					m.transition(t, f, step, Accept, true, coverage)
				case 5:
					m.recovery(t, f, step, true, coverage)
				case 6:
					m.recovery(t, f, step, false, coverage)
				case 7:
					next := invitation(meeting("line", "Later", m.version+1, trainTimes+"\nLOCATION:Later"))
					old := previewFile(t, f, next)
					m.edit(t, f, step, false)
					before := snapshot(t, f)
					_, err := f.open(t).ApplyImport(f.b, fixed, next, old.Token, []Selection{{1, Accept}})
					if !errors.Is(err, ErrStale) || snapshot(t, f) != before {
						t.Fatalf("step %d: interleaved edit lost: %v", step, err)
					}
					coverage["interleaved_edit"]++
				case 8:
					old := invitation(meeting("line", "Earlier", m.version-1, trainTimes))
					stale := previewFile(t, f, old)
					if stale.Rows[0].Kind != Stale || len(stale.Rows[0].Decisions) != 0 {
						t.Fatalf("step %d: revision went backwards", step)
					}
					coverage["stale"]++
				case 9:
					reopenBooking(t, f)
				}
				m.assert(t, f, step)
			}
			for _, key := range []string{"cancel", "restore", "manual_restore", "stale_restore", "conflict", "keep_local", "use_calendar", "replay", "interleaved_edit", "stale", "revision_only", "update"} {
				if coverage[key] == 0 {
					t.Errorf("unexercised transition %s in %v", key, coverage)
				}
			}
		})
	}
}
