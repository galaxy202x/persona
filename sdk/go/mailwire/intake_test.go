package mailwire

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"testing"
)

// intakeMsg is the minimal page item used by the intake contract tests.
type intakeMsg struct {
	uid    uint32
	thread string
	id     string
	tag    string
}

func intakeReceipt(m intakeMsg) string { return Receipt(m.id, "", "", "", "") }
func intakeThread(m intakeMsg) string  { return m.thread }
func intakeUID(m intakeMsg) uint32     { return m.uid }

// TestIntakeReceiptContract pins the stable cross-generation identity format:
// a non-empty Message-ID is used verbatim with an "id:" prefix, while an empty
// id falls back to a deterministic NUL-delimited SHA-256 receipt.
func TestIntakeReceiptContract(t *testing.T) {
	if got := Receipt("<abc@example.com>", "from", "date", "subj", "snip"); got != "id:<abc@example.com>" {
		t.Fatalf("Receipt with id = %q, want id:<abc@example.com>", got)
	}
	// The id wins even when the other fields are empty.
	if got := Receipt("m1", "", "", "", ""); got != "id:m1" {
		t.Fatalf("Receipt id precedence = %q, want id:m1", got)
	}

	from, date, subject, snippet := "a@example.com", "2026-01-01T00:00:00Z", "Hello", "Preview"
	sum := sha256.Sum256([]byte(from + "\x00" + date + "\x00" + subject + "\x00" + snippet))
	wantHash := fmt.Sprintf("hash:%x", sum)
	if got := Receipt("", from, date, subject, snippet); got != wantHash {
		t.Fatalf("Receipt fallback = %q, want %q", got, wantHash)
	}
	// Deterministic across calls.
	if Receipt("", from, date, subject, snippet) != wantHash {
		t.Fatal("Receipt fallback is not deterministic")
	}

	// NUL delimiters stop field-boundary concatenation collisions:
	// (a, bc, d, ef) must not equal (ab, c, de, f).
	r1 := Receipt("", "a", "bc", "d", "ef")
	r2 := Receipt("", "ab", "c", "de", "f")
	if r1 == r2 {
		t.Fatalf("NUL-delimited receipts collided: %q", r1)
	}

	// The fallback never uses the "id:" prefix and always hashes.
	if r := Receipt("", "x", "y", "z", "w"); len(r) <= 5 || r[:5] != "hash:" {
		t.Fatalf("empty-id receipt = %q, want hash: prefix", r)
	}
}

// TestIntakeWithoutReplaysContract pins replay filtering without mutating the
// caller's page and the shared-Message-ID behavior inside one generation.
func TestIntakeWithoutReplaysContract(t *testing.T) {
	page := []intakeMsg{
		{uid: 1, id: "m1"},
		{uid: 2, id: "m2"},
		{uid: 3, id: "m2"}, // same Message-ID, distinct UID in the current generation
		{uid: 4, id: "m3"},
	}
	orig := slices.Clone(page)

	// An empty previous set is a fast path that must not call the receipt func.
	called := false
	receipt := func(m intakeMsg) string {
		called = true
		return intakeReceipt(m)
	}
	if got := WithoutReplays(page, nil, receipt); !slices.Equal(got, page) {
		t.Fatalf("nil previous = %+v, want page", got)
	}
	if called {
		t.Fatal("receipt func called for nil previous map")
	}
	if got := WithoutReplays(page, map[string]bool{}, receipt); !slices.Equal(got, page) {
		t.Fatalf("empty previous = %+v, want page", got)
	}
	if called {
		t.Fatal("receipt func called for empty previous map")
	}
	if !slices.Equal(page, orig) {
		t.Fatalf("page mutated by fast path: %+v != %+v", page, orig)
	}

	// Only entries marked true are filtered; false entries survive.
	prev := map[string]bool{"id:m1": true, "id:m3": false}
	got := WithoutReplays(page, prev, intakeReceipt)
	want := []intakeMsg{
		{uid: 2, id: "m2"},
		{uid: 3, id: "m2"},
		{uid: 4, id: "m3"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("WithoutReplays = %+v, want %+v", got, want)
	}
	if !slices.Equal(page, orig) {
		t.Fatalf("caller slice mutated: %+v != %+v", page, orig)
	}

	// The returned slice is independent: editing it must not touch the input.
	got[0] = intakeMsg{uid: 99, id: "changed"}
	if page[1].uid != 2 {
		t.Fatalf("returned slice aliases input: page[1] = %+v", page[1])
	}

	// Two distinct UIDs sharing a Message-ID are both current-generation
	// messages: the replay filter keys on receipt, not UID, so both survive.
	shared := []intakeMsg{{uid: 10, id: "shared"}, {uid: 11, id: "shared"}}
	if out := WithoutReplays(shared, map[string]bool{}, intakeReceipt); len(out) != 2 {
		t.Fatalf("shared Message-ID entries removed: %+v", out)
	}
	// Once that Message-ID is a previous-generation receipt, both are replays.
	if out := WithoutReplays(shared, map[string]bool{"id:shared": true}, intakeReceipt); len(out) != 0 {
		t.Fatalf("shared Message-ID replays not filtered: %+v", out)
	}

	// Nil/empty pages with a non-empty previous map are safe.
	if out := WithoutReplays([]intakeMsg(nil), prev, intakeReceipt); len(out) != 0 {
		t.Fatalf("nil page = %+v", out)
	}
	if out := WithoutReplays([]intakeMsg{}, prev, intakeReceipt); len(out) != 0 {
		t.Fatalf("empty page = %+v", out)
	}
}

// TestIntakeThreadsContract pins first-appearance thread order, UID ascending
// within a thread, UID de-duplication, input non-mutation and early iterator
// cancellation.
func TestIntakeThreadsContract(t *testing.T) {
	page := []intakeMsg{
		{uid: 30, thread: "tB", tag: "b-30"},
		{uid: 20, thread: "tA", tag: "a-20"},
		{uid: 10, thread: "tB", tag: "b-10"},
		{uid: 20, thread: "tB", tag: "dup-uid-ignored"}, // duplicate UID: skipped
		{uid: 5, thread: "tA", tag: "a-5"},
		{uid: 40, thread: "tC", tag: "c-40"},
	}
	orig := slices.Clone(page)

	var keys []string
	groups := map[string][]intakeMsg{}
	for key, list := range Threads(page, intakeThread, intakeUID) {
		keys = append(keys, key)
		groups[key] = list
	}
	if want := []string{"tB", "tA", "tC"}; !slices.Equal(keys, want) {
		t.Fatalf("thread order = %v, want %v", keys, want)
	}
	if got := groups["tB"]; !slices.Equal(got, []intakeMsg{
		{uid: 10, thread: "tB", tag: "b-10"},
		{uid: 30, thread: "tB", tag: "b-30"},
	}) {
		t.Fatalf("tB = %+v, want uid-ascending unique entries", got)
	}
	if got := groups["tA"]; !slices.Equal(got, []intakeMsg{
		{uid: 5, thread: "tA", tag: "a-5"},
		{uid: 20, thread: "tA", tag: "a-20"},
	}) {
		t.Fatalf("tA = %+v", got)
	}
	if got := groups["tC"]; !slices.Equal(got, []intakeMsg{{uid: 40, thread: "tC", tag: "c-40"}}) {
		t.Fatalf("tC = %+v", got)
	}
	if !slices.Equal(page, orig) {
		t.Fatalf("Threads mutated input order: %+v != %+v", page, orig)
	}

	// Empty/nil pages yield nothing.
	for _, p := range [][]intakeMsg{nil, {}} {
		count := 0
		for range Threads(p, intakeThread, intakeUID) {
			count++
		}
		if count != 0 {
			t.Fatalf("expected zero yields for empty page, got %d", count)
		}
	}

	// Calling the iterator directly with a yield that returns false must
	// stop immediately: exactly the first thread is produced.
	seq := Threads(page, intakeThread, intakeUID)
	var produced []string
	seq(func(key string, list []intakeMsg) bool {
		produced = append(produced, key)
		_ = list
		return false
	})
	if want := []string{"tB"}; !slices.Equal(produced, want) {
		t.Fatalf("early-stop produced %v, want %v", produced, want)
	}
}
