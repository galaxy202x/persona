package budget

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestBudgetFileSetAlertReloadProperties(t *testing.T) {
	const numSeeds = 16
	var hitSet, hitDelete, hitStatus, hitAlert, hitDedupe, hitReload, hitReadable int
	now := nowAt("2026-11-13 12:00")
	minute := nowAt("2026-11-13 09:00").Unix()
	combos := []Budget{
		{Model: "", Span: Daily}, {Model: "", Span: Weekly},
		{Model: "alpha", Span: Daily}, {Model: "alpha", Span: Weekly},
		{Model: "beta", Span: Daily}, {Model: "beta", Span: Weekly},
	}

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*41+13))
		dir := t.TempDir()
		f := Open(dir)
		oracle := map[string]Budget{}
		var ids []string
		offset := rng.IntN(len(combos))
		for i := 0; i < 3; i++ {
			b := combos[(offset+i)%len(combos)]
			b.Limit = 1 + rng.Int64N(1000)
			if err := f.Set(b); err != nil {
				t.Fatalf("seed=%d set %+v: %v", seed, b, err)
			}
			oracle[b.ID()] = b
			ids = append(ids, b.ID())
			hitSet++
		}
		delID := ids[0]
		del := oracle[delID]
		if deleted, err := f.DeleteIfPresent(del.Span, del.Model); err != nil || !deleted {
			t.Fatalf("seed=%d delete %s: deleted=%t err=%v", seed, delID, deleted, err)
		}
		delete(oracle, delID)
		hitDelete++

		listed, err := Open(dir).List()
		if err != nil {
			t.Fatalf("seed=%d reload list: %v", seed, err)
		}
		if len(listed) != len(oracle) {
			t.Fatalf("seed=%d reloaded %d budgets, want %d", seed, len(listed), len(oracle))
		}
		for _, b := range listed {
			if oracle[b.ID()] != b {
				t.Fatalf("seed=%d reloaded budget %+v, want %+v", seed, b, oracle[b.ID()])
			}
		}
		hitReload++

		raw, err := store.ReadFileBounded(filepath.Join(dir, fileName), maxBudgetBytes)
		if err != nil || int64(len(raw)) > maxBudgetBytes {
			t.Fatalf("seed=%d budget file unreadable: len=%d err=%v", seed, len(raw), err)
		}
		hitReadable++

		target := listed[0]
		bucketModel := target.Model
		if bucketModel == "" {
			bucketModel = "alpha"
		}
		used := target.Limit
		st := &store.State{Format: 2, Days: []store.Day{{
			Date:    "2026-11-13",
			Machine: "m-a",
			Buckets: []store.Bucket{{Minute: minute, Model: bucketModel, Input: used}},
		}}}
		statuses, err := f.Statuses(st, now, loc)
		if err != nil {
			t.Fatalf("seed=%d statuses: %v", seed, err)
		}
		found := false
		for _, s := range statuses {
			if s.Budget.ID() != target.ID() {
				continue
			}
			found = true
			if s.Used != used || s.Balance == nil || s.Remaining != 0 || s.OverBy != 0 {
				t.Fatalf("seed=%d status = %+v, want used=%d balance remaining 0", seed, s, used)
			}
		}
		if !found {
			t.Fatalf("seed=%d status missing budget %s", seed, target.ID())
		}
		hitStatus++

		wantKeys := map[string]bool{}
		for _, b := range listed {
			if b.Model != "" && b.Model != bucketModel {
				continue
			}
			switch {
			case used >= b.Limit:
				wantKeys["budget:"+b.ID()+":100"] = true
			case 5*used >= 4*b.Limit:
				wantKeys["budget:"+b.ID()+":80"] = true
			}
		}
		notes, err := f.Alerts(st, now, loc)
		if err != nil {
			t.Fatalf("seed=%d alerts: %v", seed, err)
		}
		gotKeys := map[string]bool{}
		for _, n := range notes {
			gotKeys[n.Key] = true
		}
		if len(gotKeys) != len(wantKeys) {
			t.Fatalf("seed=%d alert keys %v, want %v", seed, gotKeys, wantKeys)
		}
		for k := range wantKeys {
			if !gotKeys[k] {
				t.Fatalf("seed=%d missing alert %s in %v", seed, k, gotKeys)
			}
		}
		if len(notes) == 0 {
			t.Fatalf("seed=%d expected at least the reached budget alert", seed)
		}
		hitAlert++

		if again, err := f.Alerts(st, now, loc); err != nil || len(again) != 0 {
			t.Fatalf("seed=%d repeat alerts = %+v, %v, want none", seed, again, err)
		}
		hitDedupe++
		if reopened, err := Open(dir).Alerts(st, now, loc); err != nil || len(reopened) != 0 {
			t.Fatalf("seed=%d reopened alerts = %+v, %v, want none", seed, reopened, err)
		}
		hitDedupe++
	}

	if hitSet < numSeeds || hitDelete < numSeeds || hitStatus < numSeeds || hitAlert < numSeeds ||
		hitDedupe < 2*numSeeds || hitReload < numSeeds || hitReadable < numSeeds {
		t.Fatalf("insufficient budget file property coverage: set=%d delete=%d status=%d alert=%d dedupe=%d reload=%d readable=%d",
			hitSet, hitDelete, hitStatus, hitAlert, hitDedupe, hitReload, hitReadable)
	}
}

func TestBudgetFileRefusesSymlinkedFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	const original = `{"format":1,"budgets":[],"sent":[]}`
	if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, fileName)
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symbolic links need privilege on Windows: %v", err)
		}
		t.Fatal(err)
	}
	f := Open(dir)
	if _, err := f.List(); err == nil || !strings.Contains(err.Error(), "不是普通文件") {
		t.Fatalf("List on symlinked budget file = %v, want refusal", err)
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("symlink error leaked host path: %v", err)
	}
	if err := f.Set(Budget{Span: Daily, Limit: 10}); err == nil {
		t.Fatal("Set accepted symlinked budget file")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != original {
		t.Fatalf("symlink target changed: %q, %v", got, err)
	}
}
