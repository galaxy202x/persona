package summarywriter_test

import (
	"encoding/json"
	"testing"
	"time"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// cutoffDay is an all-day recording of 2026-11-11 in Shanghai the phone never completed, on a clock the test moves.
// Its cutoff is 06:00 the next morning there, 22:00 UTC.
type cutoffDay struct {
	t   *testing.T
	st  *fakeStore
	svc *sw.Service
	now time.Time
}

func utc(clock string) time.Time {
	at, err := time.Parse(time.DateTime, "2026-11-11 "+clock)
	if err != nil {
		panic(err)
	}
	return at
}

func newCutoffDay(t *testing.T, lastUpload string, complete bool) *cutoffDay {
	d := &cutoffDay{t: t, st: newFakeStore(), now: utc(lastUpload)}
	d.svc = newTestService(t, d.st, &partsModel{}, nil, sw.WithClock(func() time.Time { return d.now }))
	seedDay(t, d.st, testDayID, []map[string]any{{"start": 0, "end": 60, "text": "Ada said the cap stays", "n": 1}}, complete)
	d.change(func(m map[string]any) { m["updated"] = d.now })
	return d
}

func (d *cutoffDay) change(change func(map[string]any)) {
	d.t.Helper()
	meta := d.st.meta(testDayID)
	change(meta)
	if _, err := d.st.Commit(d.t.Context(), kbdoc.Commit{DomainID: testDayID, BaseRevision: d.st.revision(testDayID),
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: mustJSON(d.t, meta)}}}); err != nil {
		d.t.Fatal(err)
	}
}

// recap is why the recap there is after a round at clock is the final one ("": it is not, or there is none), and how
// many recaps were written so far.
func (d *cutoffDay) recap(clock string) (reason string, version int) {
	d.t.Helper()
	d.now = utc(clock)
	if _, err := d.svc.WriteDayRecaps(d.t.Context(), 5); err != nil {
		d.t.Fatal(err)
	}
	if raw := d.st.partBytes(testDayID, kbdoc.DocRecap); len(raw) > 0 {
		var doc struct {
			Reason string `json:"final_reason"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			d.t.Fatal(err)
		}
		reason = doc.Reason
	}
	return reason, storedDayMeta(d.t, d.st, testDayID).RecapVersion
}

// A day the phone never completed gets its final recap once: from 06:00 the next morning in its own time zone, and only
// once no upload came for thirty minutes.
func TestAnUnfinishedDayGetsItsFinalRecapTheNextMorning(t *testing.T) {
	type look struct {
		clock, reason string
		version       int
	}
	for name, tc := range map[string]struct {
		upload string
		looks  []look
	}{
		"quiet since the evening": {"15:00:00", []look{{"21:59:59", "", 0}, {"22:00:00", "cutoff", 1}, {"23:30:00", "cutoff", 1}}},
		"quiet by six":            {"21:30:00", []look{{"21:59:59", "", 0}, {"22:00:00", "cutoff", 1}}},
		"still uploading at six":  {"21:45:00", []look{{"22:00:00", "", 0}, {"22:14:59", "", 0}, {"22:15:00", "cutoff", 1}, {"23:30:00", "cutoff", 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newCutoffDay(t, tc.upload, false)
			// The evening's recap is not what this is about.
			d.change(func(m map[string]any) { m["recap_evening"] = "2026-11-11" })
			for _, l := range tc.looks {
				if reason, version := d.recap(l.clock); reason != l.reason || version != l.version {
					t.Fatalf("at %s: final by %q, version %d; want %q, %d", l.clock, reason, version, l.reason, l.version)
				}
			}
		})
	}
}

// New text after six puts the final recap off again; a save without new text (a notice, the writer's own) does not.
func TestOnlyAnUploadPutsTheFinalRecapOff(t *testing.T) {
	for name, tc := range map[string]struct {
		text   float64
		reason string
	}{"new text": {2, ""}, "another save": {1, "cutoff"}} {
		d := newCutoffDay(t, "21:45:00", false)
		d.change(func(m map[string]any) { m["recap_evening"] = "2026-11-11" })
		if reason, _ := d.recap("22:10:00"); reason != "" {
			t.Fatalf("%s: final by %q 25 minutes after an upload", name, reason)
		}
		d.change(func(m map[string]any) { m["updated"], m["text_rev"] = utc("22:12:00"), tc.text })
		if reason, _ := d.recap("22:20:00"); reason != tc.reason {
			t.Errorf("%s: at 22:20 final by %q, want %q", name, reason, tc.reason)
		}
		if reason, _ := d.recap("22:42:00"); reason != "cutoff" {
			t.Errorf("%s: at 22:42 final by %q, want the cutoff", name, reason)
		}
	}
}
