package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeReceiptsFile(t *testing.T, dir string, entries map[string]writeReceipt) {
	t.Helper()
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatalf("marshal receipts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), data, 0600); err != nil {
		t.Fatalf("write receipts file: %v", err)
	}
}

func receiptFixture(count int) map[string]writeReceipt {
	entries := make(map[string]writeReceipt, count)
	for i := 0; i < count; i++ {
		id := "dev_1:req_" + strconv.Itoa(i)
		entries[id] = writeReceipt{Key: "k", Status: "done", Text: "ok"}
	}
	return entries
}

// The on-disk receipt table must obey the same entry cap that commit enforces;
// otherwise a persisted file can load into a permanently full store.
func TestOpenWriteStoreRejectsPersistedEntriesOverCapacity(t *testing.T) {
	dir := t.TempDir()
	writeReceiptsFile(t, dir, receiptFixture(maxReceiptEntries+1))
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("openWriteStore accepted a receipt file over the entry cap")
	} else if !strings.Contains(err.Error(), "invalid Persona Phone write receipt") {
		t.Fatalf("oversized receipt table error = %v, want invalid receipt error", err)
	}

	atCapDir := t.TempDir()
	writeReceiptsFile(t, atCapDir, receiptFixture(maxReceiptEntries))
	store, err := openWriteStore(atCapDir)
	if err != nil {
		t.Fatalf("openWriteStore at capacity: %v", err)
	}
	if text, err := store.commit("dev_1:req_0", "k", func() (string, error) {
		t.Fatal("replay at capacity executed callback")
		return "", nil
	}); err != nil || text != "ok" {
		t.Fatalf("replay at capacity = (%q, %v)", text, err)
	}
	if _, err := store.commit("dev_1:req_new", "k", func() (string, error) {
		t.Fatal("overflow commit executed callback")
		return "", nil
	}); err == nil || !strings.Contains(err.Error(), "history is full") {
		t.Fatalf("overflow commit error = %v, want history is full", err)
	}
}

// Bounded property test for the persisted receipt table cap: files at or under
// the entry cap reopen cleanly and replay/persist according to their status,
// while files above the cap are rejected before a store can become full.
func TestPropertyWriteStorePersistedCapacity(t *testing.T) {
	checked := 0
	boundaries := []int{0, 1, 2, maxReceiptEntries - 1, maxReceiptEntries, maxReceiptEntries + 1}
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		count := boundaries[r.IntN(len(boundaries))]
		if seed%4 == 3 {
			count = maxReceiptEntries + 1 + r.IntN(8)
		}
		dir := t.TempDir()
		entries := make(map[string]writeReceipt, count)
		ids := make([]string, 0, count)
		for i := 0; i < count; i++ {
			id := "dev_1:req_" + strconv.Itoa(i)
			ids = append(ids, id)
			if r.IntN(5) == 0 {
				entries[id] = writeReceipt{Key: "k", Status: "pending"}
			} else {
				entries[id] = writeReceipt{Key: "k", Status: "done", Text: "ok"}
			}
		}
		writeReceiptsFile(t, dir, entries)
		store, err := openWriteStore(dir)
		if count > maxReceiptEntries {
			if err == nil || !strings.Contains(err.Error(), "invalid Persona Phone write receipt") {
				t.Fatalf("seed %d: count=%d open err=%v, want capacity rejection", seed, count, err)
			}
			checked++
			continue
		}
		if err != nil {
			t.Fatalf("seed %d: count=%d open: %v", seed, count, err)
		}
		checked++
		if count > 0 {
			id := ids[r.IntN(count)]
			want := entries[id]
			text, err := store.commit(id, "k", func() (string, error) {
				t.Fatalf("seed %d: replay executed callback", seed)
				return "", nil
			})
			if want.Status == "done" {
				if err != nil || text != want.Text {
					t.Fatalf("seed %d: done replay = (%q, %v), want (%q, nil)", seed, text, err, want.Text)
				}
			} else if err == nil || !strings.Contains(err.Error(), "unknown outcome") {
				t.Fatalf("seed %d: pending replay error = %v, want unknown outcome", seed, err)
			}
			checked++
		}
		_, err = store.commit("dev_1:req_new", "k", func() (string, error) { return "new", nil })
		if count >= maxReceiptEntries {
			if err == nil || !strings.Contains(err.Error(), "history is full") {
				t.Fatalf("seed %d: overflow commit error = %v, want history is full", seed, err)
			}
		} else if err != nil {
			t.Fatalf("seed %d: new commit at count=%d: %v", seed, count, err)
		}
		checked++
		reopened, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: reopen: %v", seed, err)
		}
		text, err := reopened.commit("dev_1:req_new", "k", func() (string, error) {
			t.Fatalf("seed %d: reopened replay executed callback", seed)
			return "", nil
		})
		if count < maxReceiptEntries {
			if err != nil || text != "new" {
				t.Fatalf("seed %d: reopened new receipt = (%q, %v), want new", seed, text, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "history is full") {
			t.Fatalf("seed %d: reopened overflow error = %v, want history is full", seed, err)
		}
		checked++
	}
	if checked < propertySeeds*2 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*2)
	}
}
