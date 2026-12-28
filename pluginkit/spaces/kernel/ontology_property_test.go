package kernel

import (
	"bytes"
	"math/rand/v2"
	"testing"
	"time"
)

type attStats struct {
	calls          int
	due            int
	aheadNotDue    int
	pastOnly       int
	noDate         int
	skippedPhase   int
	readOnlyChecks int
}

// attReference recomputes needs_attention independently from the entity's date properties.
func attReference(w *World, e *Entity, now time.Time) (Attention, bool) {
	ph := w.Phase(e)
	if ph != Todo && ph != Doing {
		return Attention{}, false
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	var ahead, past Attention
	t := w.typeOf(e)
	for _, p := range t.Props {
		if p.Kind != KindDate {
			continue
		}
		s, _ := w.Value(e, p.Key).(string)
		d, err := time.Parse(time.DateOnly, s)
		if err != nil {
			continue
		}
		days := int((d.Unix() - today.Unix()) / 86400)
		switch {
		case days >= 0 && (ahead.Day == "" || days < ahead.DaysLeft):
			ahead = Attention{Prop: p, Day: s, DaysLeft: days}
		case days < 0 && (past.Day == "" || days > past.DaysLeft):
			past = Attention{Prop: p, Day: s, DaysLeft: days}
		}
	}
	if ahead.Day != "" {
		return ahead, ahead.DaysLeft <= AttentionDays
	}
	return past, past.Day != ""
}

// TestAttentionReferenceModelProperty checks needs_attention against a direct calendar reference over sixteen
// generated date sets, and verifies that reading never changes the stored space.
func TestAttentionReferenceModelProperty(t *testing.T) {
	const seeds = 16
	var stats attStats
	typ := &Type{Key: "trip", Name: "行程",
		Flow: []Stage{{Name: "计划", Phase: Todo}, {Name: "进行", Phase: Doing}, {Name: "完成", Phase: Done}, {Name: "取消", Phase: Dropped}},
		Props: []Prop{
			{Key: "start", Name: "开始", Kind: KindDate},
			{Key: "end", Name: "结束", Kind: KindDate},
			{Key: "check", Name: "检查", Kind: KindDate},
			{Key: "note", Name: "备注", Kind: KindText},
		}}
	today := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	day := func(offset int) string { return today.AddDate(0, 0, offset).Format(time.DateOnly) }
	statuses := []string{"计划", "进行", "完成", "取消"}
	dateKeys := []string{"start", "end", "check"}

	for seed := uint64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewPCG(seed, seed*43+19))
		s := &Space{ID: "s", Name: "空间", Types: []*Type{typ}}
		patterns := []map[string]string{
			{"start": day(0)},                                  // due today
			{"end": day(AttentionDays)},                        // exactly on the horizon
			{"start": day(AttentionDays + 1)},                  // ahead, not due
			{"start": day(-3), "end": day(-1)},                 // all in the past
			{"start": day(-5), "end": day(2), "check": day(1)}, // picks the earliest ahead
			{}, // no dates
		}
		i := 0
		for _, vals := range patterns {
			e := &Entity{ID: "e" + string(rune('a'+i)), Type: "trip", Title: "行程" + string(rune('a'+i)),
				Status: statuses[i%len(statuses)]}
			if len(vals) > 0 {
				e.Values = map[string]any{}
				for k, v := range vals {
					e.Values[k] = v
				}
			}
			s.Entities = append(s.Entities, e)
			i++
		}
		for j := 0; j < 4; j++ {
			e := &Entity{ID: "r" + string(rune('a'+j)), Type: "trip", Title: "随机" + string(rune('a'+j)),
				Status: statuses[r.IntN(len(statuses))]}
			vals := map[string]any{}
			for _, key := range dateKeys {
				switch r.IntN(4) {
				case 0:
					vals[key] = day(r.IntN(30) - 15)
				}
			}
			if len(vals) > 0 {
				e.Values = vals
			}
			s.Entities = append(s.Entities, e)
		}
		base := &Base{Format: 1, Spaces: []*Space{s}}
		if err := base.Check(); err != nil {
			t.Fatalf("seed %d: attention fixture invalid: %v", seed, err)
		}
		before := propJSON(t, base)
		w := Open(s)
		for _, offset := range []int{-5, 0, 3, 8, 20} {
			now := today.AddDate(0, 0, offset).Add(13 * time.Hour)
			for _, e := range s.Entities {
				got, gotOK := w.Attention(e, now)
				want, wantOK := attReference(w, e, now)
				stats.calls++
				if gotOK != wantOK || got.Prop.Key != want.Prop.Key || got.Day != want.Day || got.DaysLeft != want.DaysLeft {
					t.Fatalf("seed %d entity %s offset %d: Attention = %+v, %v; want %+v, %v",
						seed, e.ID, offset, got, gotOK, want, wantOK)
				}
				if wantOK {
					stats.due++
				} else if want.Day != "" {
					stats.aheadNotDue++
				}
				if want.Day == "" && want.Prop.Key == "" {
					if ph := w.Phase(e); ph != Todo && ph != Doing {
						stats.skippedPhase++
					} else {
						stats.noDate++
					}
				} else if want.DaysLeft < 0 && wantOK {
					stats.pastOnly++
				}
			}
		}
		if got := propJSON(t, base); !bytes.Equal(before, got) {
			t.Fatalf("seed %d: Attention changed the stored space", seed)
		}
		stats.readOnlyChecks++
	}

	if stats.calls < seeds*5*10 || stats.due < 20 || stats.aheadNotDue < 10 || stats.pastOnly < 10 ||
		stats.noDate < 10 || stats.skippedPhase < 10 || stats.readOnlyChecks != seeds {
		t.Fatalf("anti-vacuity gate failed: %+v", stats)
	}
}
