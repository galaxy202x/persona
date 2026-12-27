package relayrows

// Randomized rapid property tests for per-conversation relay rows: canonical
// JSON hashing, split/join round trips (including legacy head sections), the
// revision compare-and-set book under randomized multi-conversation mutations,
// whole-state snapshot equivalence, conflict retries, reloads (ErrReloaded),
// in-flight merges and the structural clone/slice-delta helpers.
//
// Every expected value comes from an independent declarative oracle in this
// file (it does not call the production helpers it checks). Deterministic
// witnesses reach every branch first; rapid.Check then explores bounded random
// inputs and hit counters fail closed if a branch was never exercised.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

const rapidRRHeadKey = "assistant.relay"

type rapidRRTB interface {
	Helper()
	Fatalf(string, ...any)
	Fatal(...any)
}

type rapidRRHits map[string]int

func (h rapidRRHits) hit(name string) { h[name]++ }

func (h rapidRRHits) require(tb rapidRRTB, names ...string) {
	tb.Helper()
	for _, name := range names {
		if h[name] == 0 {
			tb.Fatalf("branch %q was never reached (hits=%v)", name, map[string]int(h))
		}
	}
}

// rapidRRDoc is the relay document used by the property tests: one
// cross-conversation head field and four per-conversation sections.
type rapidRRDoc struct {
	Pending map[string]testMsg     `json:"supervise_pending,omitempty"`
	Queue   map[string][]testMsg   `json:"queue,omitempty"`
	Hops    map[string]testHop     `json:"hops,omitempty"`
	Spawned map[string]testSpawned `json:"spawned,omitempty"`
	Spoke   map[string]time.Time   `json:"spoke,omitempty"`
}

// rapidRRClone is an independent JSON round-trip clone.
func rapidRRClone(in rapidRRDoc) rapidRRDoc {
	raw, err := json.Marshal(in)
	if err != nil {
		panic(err)
	}
	var out rapidRRDoc
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(err)
	}
	return out
}

// rapidRRSection is the declarative per-conversation row for conv.
func rapidRRSection(doc *rapidRRDoc, conv string) json.RawMessage {
	m := map[string]any{}
	if v, ok := doc.Queue[conv]; ok {
		m["queue"] = v
	}
	if v, ok := doc.Hops[conv]; ok {
		m["hops"] = v
	}
	if v, ok := doc.Spawned[conv]; ok {
		m["spawned"] = v
	}
	if v, ok := doc.Spoke[conv]; ok {
		m["spoke"] = v
	}
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return raw
}

// rapidRRHead is the declarative cross-conversation head row.
func rapidRRHead(doc *rapidRRDoc) json.RawMessage {
	m := map[string]any{}
	if len(doc.Pending) > 0 {
		m["supervise_pending"] = doc.Pending
	}
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return raw
}

func rapidRRCopyConv(dst, src *rapidRRDoc, conv string) {
	if v, ok := src.Queue[conv]; ok {
		if dst.Queue == nil {
			dst.Queue = map[string][]testMsg{}
		}
		dst.Queue[conv] = slices.Clone(v)
	} else if dst.Queue != nil {
		delete(dst.Queue, conv)
	}
	if v, ok := src.Hops[conv]; ok {
		if dst.Hops == nil {
			dst.Hops = map[string]testHop{}
		}
		dst.Hops[conv] = v
	} else if dst.Hops != nil {
		delete(dst.Hops, conv)
	}
	if v, ok := src.Spawned[conv]; ok {
		if dst.Spawned == nil {
			dst.Spawned = map[string]testSpawned{}
		}
		dst.Spawned[conv] = v
	} else if dst.Spawned != nil {
		delete(dst.Spawned, conv)
	}
	if v, ok := src.Spoke[conv]; ok {
		if dst.Spoke == nil {
			dst.Spoke = map[string]time.Time{}
		}
		dst.Spoke[conv] = v
	} else if dst.Spoke != nil {
		delete(dst.Spoke, conv)
	}
}

func rapidRRMergeMap[V comparable](out *map[string]V, base, target map[string]V) {
	keys := map[string]bool{}
	for k := range base {
		keys[k] = true
	}
	for k := range target {
		keys[k] = true
	}
	for k := range keys {
		bv, bok := base[k]
		tv, tok := target[k]
		if bok == tok && bv == tv {
			continue
		}
		if !tok {
			delete(*out, k)
			continue
		}
		if *out == nil {
			*out = map[string]V{}
		}
		(*out)[k] = tv
	}
}

func rapidRRMsgEqual(a, b testMsg) bool {
	if a.OnceID != "" && b.OnceID != "" {
		return a.OnceID == b.OnceID
	}
	return a == b
}

func rapidRRQueueHas(list []testMsg, m testMsg) bool {
	return slices.ContainsFunc(list, func(o testMsg) bool { return rapidRRMsgEqual(o, m) })
}

func rapidRRMergeQueue(base, target, fresh []testMsg) []testMsg {
	if string(canonicalMust(base)) == string(canonicalMust(target)) {
		return slices.Clone(fresh)
	}
	res := slices.Clone(fresh)
	for _, m := range base {
		if !rapidRRQueueHas(target, m) {
			res = slices.DeleteFunc(res, func(o testMsg) bool { return o == m })
		}
	}
	for _, m := range target {
		if !rapidRRQueueHas(base, m) && !rapidRRQueueHas(res, m) {
			res = append(res, m)
		}
	}
	return res
}

// rapidRRMerge restates the caller's merge(base, target, fresh): replay the
// local per-conversation (and head) delta onto fresh.
func rapidRRMerge(base, target, fresh rapidRRDoc) rapidRRDoc {
	out := rapidRRClone(fresh)
	queueConvs := map[string]bool{}
	for c := range base.Queue {
		queueConvs[c] = true
	}
	for c := range target.Queue {
		queueConvs[c] = true
	}
	for c := range queueConvs {
		merged := rapidRRMergeQueue(base.Queue[c], target.Queue[c], out.Queue[c])
		if len(merged) == 0 {
			delete(out.Queue, c)
			continue
		}
		if out.Queue == nil {
			out.Queue = map[string][]testMsg{}
		}
		out.Queue[c] = merged
	}
	rapidRRMergeMap(&out.Hops, base.Hops, target.Hops)
	rapidRRMergeMap(&out.Spawned, base.Spawned, target.Spawned)
	rapidRRMergeMap(&out.Spoke, base.Spoke, target.Spoke)
	rapidRRMergeMap(&out.Pending, base.Pending, target.Pending)
	return out
}

// rapidRRHookStore wraps fakeStore so single-key and multi-key CAS calls can be
// intercepted for conflict/reload scenarios.
type rapidRRHookStore struct {
	*fakeStore
	single func(key string, expected int64, value any) (handled bool, rev int64, saved bool, err error)
	multi  func(expected map[string]int64, values map[string]any) (handled bool, revs map[string]int64, saved bool, err error)
}

func newRapidRRStore() *rapidRRHookStore {
	return &rapidRRHookStore{fakeStore: newFakeStore()}
}

func (s *rapidRRHookStore) CompareSettingRevision(ctx context.Context, key string, expected int64, value any) (int64, bool, error) {
	if s.single != nil {
		if handled, rev, saved, err := s.single(key, expected, value); handled {
			return rev, saved, err
		}
	}
	return s.fakeStore.compare(key, expected, value)
}

func (s *rapidRRHookStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if s.multi != nil {
		if handled, revs, saved, err := s.multi(expected, values); handled {
			return revs, saved, err
		}
	}
	return s.fakeStore.CompareSettingsRevisions(ctx, expected, values)
}

func rapidRROpenReady(t *testing.T, st *rapidRRHookStore, initial rapidRRDoc) (*Book, rapidRRDoc) {
	t.Helper()
	t.Setenv("PERSONA_RELAY_ROW_WRITES", "1")
	st.putDirect(rapidRRHeadKey, initial)
	book := &Book{}
	var doc rapidRRDoc
	rev, engaged, err := book.Open(context.Background(), st, rapidRRHeadKey, &doc)
	if err != nil || !engaged {
		t.Fatalf("Open: engaged=%v err=%v", engaged, err)
	}
	if _, saved, err := book.CompareSettingRevision(context.Background(), rapidRRHeadKey, rev, doc); err != nil || !saved {
		t.Fatalf("migrate CompareSettingRevision: saved=%v err=%v", saved, err)
	}
	if !book.Ready() {
		t.Fatal("expected Book Ready after migration")
	}
	return book, doc
}

func rapidRRVersion(b *Book) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.version
}

// rapidRRCheckSnapshot proves the store and the live state agree: every stored
// row matches the declarative section oracle, and a fresh whole-state Open
// round-trips to live.
func rapidRRCheckSnapshot(tb rapidRRTB, st *rapidRRHookStore, live rapidRRDoc) {
	tb.Helper()
	st.mu.Lock()
	entries := map[string]json.RawMessage{}
	for k, e := range st.entries {
		entries[k] = slices.Clone(e.raw)
	}
	st.mu.Unlock()
	for key, raw := range entries {
		if key == rapidRRHeadKey {
			want := canonical(rapidRRHead(&live))
			if string(canonical(raw)) != string(want) {
				tb.Fatalf("head row = %s, want %s", canonical(raw), want)
			}
			continue
		}
		conv, ok := strings.CutPrefix(key, rapidRRHeadKey+rowInfix)
		if !ok {
			tb.Fatalf("unexpected stored key %q", key)
		}
		want := canonical(rapidRRSection(&live, conv))
		if string(canonical(raw)) != string(want) {
			tb.Fatalf("row %q = %s, want %s (live=%s)", conv, canonical(raw), want, canonicalMust(live))
		}
	}
	fresh := &Book{pruned: true}
	var got rapidRRDoc
	_, engaged, err := fresh.Open(context.Background(), st.fakeStore, rapidRRHeadKey, &got)
	if err != nil || !engaged {
		tb.Fatalf("fresh Open: engaged=%v err=%v", engaged, err)
	}
	if string(canonicalMust(got)) != string(canonicalMust(live)) {
		tb.Fatalf("snapshot round-trip = %s, want %s", canonicalMust(got), canonicalMust(live))
	}
	if !StatesEqual(got, live) {
		tb.Fatalf("StatesEqual(snapshot, live) = false")
	}
}

// TestRapidCanonicalHashAndSplitJoin covers canonical JSON equivalence, row
// hash matching, split/join round trips and legacy head section merging.
func TestRapidCanonicalHashAndSplitJoin(t *testing.T) {
	hits := rapidRRHits{}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	checkDoc := func(tb rapidRRTB, doc rapidRRDoc) {
		tb.Helper()
		raw := canonicalMust(doc)
		head, rows, err := split(raw)
		if err != nil {
			tb.Fatalf("split: %v", err)
		}
		joined, legacy, err := join(head, rows)
		if err != nil {
			tb.Fatalf("join: %v", err)
		}
		if legacy {
			tb.Fatalf("fresh split/join reported legacy")
		}
		if string(canonical(joined)) != string(raw) {
			tb.Fatalf("split/join round trip = %s, want %s", canonical(joined), raw)
		}
		// Per-conversation layout: head holds no conversation field; every row
		// carries exactly its conversation's sections.
		var top map[string]json.RawMessage
		if err := json.Unmarshal(head, &top); err != nil {
			tb.Fatalf("head JSON: %v", err)
		}
		for _, f := range conversationFields {
			if _, ok := top[f]; ok {
				tb.Fatalf("head still carries conversation field %q", f)
			}
		}
		convs := map[string]bool{}
		for c := range doc.Queue {
			convs[c] = true
		}
		for c := range doc.Hops {
			convs[c] = true
		}
		for c := range doc.Spawned {
			convs[c] = true
		}
		for c := range doc.Spoke {
			convs[c] = true
		}
		if len(rows) != len(convs) {
			tb.Fatalf("rows = %d, want %d conversations (%v)", len(rows), len(convs), convs)
		}
		for conv, row := range rows {
			if !convs[conv] {
				tb.Fatalf("row for unknown conversation %q", conv)
			}
			if string(canonical(row)) != string(canonical(rapidRRSection(&doc, conv))) {
				tb.Fatalf("row %q = %s, want %s", conv, canonical(row), canonical(rapidRRSection(&doc, conv)))
			}
		}
		if len(convs) == 0 {
			hits.hit("doc_without_conversations")
		} else {
			hits.hit("doc_with_conversations")
		}
		// Canonical JSON is idempotent and whitespace/key-order independent.
		if string(canonical(canonical(raw))) != string(raw) {
			tb.Fatalf("canonical not idempotent: %s -> %s", raw, canonical(canonical(raw)))
		}
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, raw, "", "  "); err == nil {
			if string(canonical([]byte(pretty.String()))) != string(raw) {
				tb.Fatalf("canonical changed on pretty JSON: %s", raw)
			}
			hits.hit("canonical_whitespace")
		}
		if string(canonical(nil)) != "{}" || string(canonical([]byte{})) != "{}" {
			tb.Fatalf("canonical empty = %q", canonical(nil))
		}
		// Row hash matches the canonical bytes only.
		r := makeRow(7, raw)
		if !r.matches(raw) || !r.matches(canonical(raw)) {
			tb.Fatalf("row hash does not match its canonical bytes")
		}
		other := rapidRRClone(doc)
		other.Pending = map[string]testMsg{"x": {OnceID: "x", Text: "changed"}}
		if r.matches(canonicalMust(other)) {
			tb.Fatalf("row hash matched different content")
		}
		if (row{rev: 7}).matches(raw) {
			tb.Fatalf("row without a hash matched")
		}
		if !rapidRRDocHasHead(doc) {
			hits.hit("empty_head")
		} else {
			hits.hit("nonempty_head")
		}
	}

	// Key order independence on a fixed object.
	a := []byte(`{"b":1,"a":{"z":2,"y":3}}`)
	b := []byte(`{"a":{"y":3,"z":2},"b":1}`)
	if string(canonical(a)) != string(canonical(b)) {
		t.Fatalf("canonical key order differs: %s vs %s", canonical(a), canonical(b))
	}
	hits.hit("canonical_key_order")

	// Deterministic witnesses.
	checkDoc(t, rapidRRDoc{})
	checkDoc(t, rapidRRDoc{
		Pending: map[string]testMsg{"p": {OnceID: "p", Text: "pending"}},
		Queue:   map[string][]testMsg{"a": {{OnceID: "1", Text: "one"}}, "b": nil},
		Hops:    map[string]testHop{"a": {Hop: 1}},
		Spawned: map[string]testSpawned{"b": {By: "a"}},
		Spoke:   map[string]time.Time{"a": base},
	})

	// Legacy join: head section wins on non-queue fields and its queue follows
	// the row's queue with dedupe by once_id.
	legacyHead := []byte(`{"queue":{"a":[{"once_id":"1","text":"edited"},{"once_id":"2","text":"newer"},{"text":"keyless"}]},"spoke":{"a":"2026-12-20T11:00:00Z"}}`)
	legacyRows := map[string]json.RawMessage{"a": json.RawMessage(`{"queue":[{"once_id":"0","text":"oldest"},{"once_id":"1","text":"first"},{"text":"keyless"}],"spoke":"2026-12-20T10:00:00Z"}`)}
	legacyJoined, legacy, err := join(legacyHead, legacyRows)
	if err != nil || !legacy {
		t.Fatalf("legacy join: legacy=%v err=%v", legacy, err)
	}
	// Oracle: row queue items whose key is not in the head queue, then the head queue.
	headQ := []testMsg{{OnceID: "1", Text: "edited"}, {OnceID: "2", Text: "newer"}, {Text: "keyless"}}
	rowQ := []testMsg{{OnceID: "0", Text: "oldest"}, {OnceID: "1", Text: "first"}, {Text: "keyless"}}
	keyOf := func(m testMsg) string {
		if m.OnceID != "" {
			return m.OnceID
		}
		return string(canonicalMust(m))
	}
	seenHead := map[string]bool{}
	for _, m := range headQ {
		seenHead[keyOf(m)] = true
	}
	wantQ := []testMsg{}
	for _, m := range rowQ {
		if !seenHead[keyOf(m)] {
			wantQ = append(wantQ, m)
		}
	}
	wantQ = append(wantQ, headQ...)
	var got struct {
		Queue map[string][]testMsg `json:"queue"`
		Spoke map[string]time.Time `json:"spoke"`
	}
	if err := json.Unmarshal(legacyJoined, &got); err != nil {
		t.Fatal(err)
	}
	if string(canonicalMust(got.Queue["a"])) != string(canonicalMust(wantQ)) {
		t.Fatalf("legacy queue = %s, want %s", canonicalMust(got.Queue["a"]), canonicalMust(wantQ))
	}
	if !got.Spoke["a"].Equal(base.Add(time.Hour)) {
		t.Fatalf("legacy spoke = %v, want head value", got.Spoke["a"])
	}
	hits.hit("legacy_join_merged")
	// An empty legacy section in head is not reported legacy.
	if _, legacy, err := join([]byte(`{"queue":{}}`), nil); err != nil || legacy {
		t.Fatalf("empty legacy section: legacy=%v err=%v", legacy, err)
	}
	hits.hit("legacy_empty_section")

	convPool := []string{"c0", "c1", "c2", "c3"}
	rapid.Check(t, func(rt *rapid.T) {
		var doc rapidRRDoc
		if rapid.Bool().Draw(rt, "hasPending") {
			doc.Pending = map[string]testMsg{}
			n := rapid.IntRange(1, 3).Draw(rt, "nPending")
			for i := range n {
				id := fmt.Sprintf("p%d", i)
				doc.Pending[id] = testMsg{OnceID: id, Text: "pending " + id}
			}
		}
		nConvs := rapid.IntRange(0, 4).Draw(rt, "nConvs")
		for i := range nConvs {
			conv := convPool[rapid.IntRange(0, len(convPool)-1).Draw(rt, fmt.Sprintf("conv%d", i))]
			nItems := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("nItems%d", i))
			q := make([]testMsg, 0, nItems)
			for j := range nItems {
				var once string
				if rapid.Bool().Draw(rt, fmt.Sprintf("hasOnce%d_%d", i, j)) {
					once = fmt.Sprintf("%s-%d-%d", conv, i, j)
				}
				q = append(q, testMsg{OnceID: once, Text: fmt.Sprintf("text %d %d", i, j)})
			}
			if doc.Queue == nil {
				doc.Queue = map[string][]testMsg{}
			}
			doc.Queue[conv] = q
			if rapid.Bool().Draw(rt, fmt.Sprintf("hasHop%d", i)) {
				if doc.Hops == nil {
					doc.Hops = map[string]testHop{}
				}
				doc.Hops[conv] = testHop{Hop: rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("hop%d", i))}
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("hasSpawned%d", i)) {
				if doc.Spawned == nil {
					doc.Spawned = map[string]testSpawned{}
				}
				doc.Spawned[conv] = testSpawned{By: fmt.Sprintf("by-%d", i)}
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("hasSpoke%d", i)) {
				if doc.Spoke == nil {
					doc.Spoke = map[string]time.Time{}
				}
				doc.Spoke[conv] = base.Add(time.Duration(rapid.IntRange(0, 10).Draw(rt, fmt.Sprintf("spoke%d", i))) * time.Minute)
			}
		}
		checkDoc(rt, doc)
	})
	hits.require(t, "doc_without_conversations", "doc_with_conversations", "canonical_whitespace",
		"empty_head", "nonempty_head", "canonical_key_order", "legacy_join_merged", "legacy_empty_section")
}

func rapidRRDocHasHead(doc rapidRRDoc) bool { return len(doc.Pending) > 0 }

// TestRapidMultiConversationMutationsAndSnapshotRoundTrip drives randomized
// multi-conversation mutations through the Book and checks per-conversation
// rows and whole-state snapshot round trips after every step.
func TestRapidMultiConversationMutationsAndSnapshotRoundTrip(t *testing.T) {
	ctx := context.Background()
	hits := rapidRRHits{}
	convPool := []string{"c0", "c1", "c2"}

	initialDoc := rapidRRDoc{
		Pending: map[string]testMsg{"p0": {OnceID: "p0", Text: "pending"}},
		Queue:   map[string][]testMsg{"c0": {{OnceID: "init-0", Text: "init"}}, "c1": {{OnceID: "init-1", Text: "init"}}},
		Hops:    map[string]testHop{"c0": {Hop: 1}},
		Spoke:   map[string]time.Time{"c1": time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)},
	}

	runSequence := func(tb rapidRRTB, ops []int, convs []string) {
		tb.Helper()
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initialDoc)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		rev := rapidRRVersion(book)
		for step, op := range ops {
			conv := convs[step]
			msgID := fmt.Sprintf("m-%d", step)
			switch op {
			case 0: // AdmitUnlocked appends a message.
				mu.Lock()
				err := AdmitUnlocked(ctx, book, &mu, &live, &persisted, &loaded, conv, true, rapidRRClone,
					func(cand *rapidRRDoc) {
						if cand.Queue == nil {
							cand.Queue = map[string][]testMsg{}
						}
						cand.Queue[conv] = append(cand.Queue[conv], testMsg{OnceID: msgID, Text: "admit " + msgID})
					}, rapidRRMerge, nil, nil)
				mu.Unlock()
				if err != nil {
					tb.Fatalf("step %d AdmitUnlocked(%q): %v", step, conv, err)
				}
				hits.hit("op_admit")
			case 1: // CommitScopedUnlocked without head change.
				mu.Lock()
				committed, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, conv, false, true,
					func(cand *rapidRRDoc) bool {
						if cand.Queue == nil {
							cand.Queue = map[string][]testMsg{}
						}
						cand.Queue[conv] = []testMsg{{OnceID: msgID, Text: "scoped " + msgID}}
						if cand.Hops == nil {
							cand.Hops = map[string]testHop{}
						}
						cand.Hops[conv] = testHop{Hop: step}
						return true
					}, rapidRRMerge, nil, nil)
				mu.Unlock()
				if err != nil || !committed {
					tb.Fatalf("step %d CommitScopedUnlocked(%q): committed=%v err=%v", step, conv, committed, err)
				}
				hits.hit("op_scoped")
			case 2: // CommitScopedUnlocked with a head change.
				mu.Lock()
				committed, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, conv, true, true,
					func(cand *rapidRRDoc) bool {
						if cand.Pending == nil {
							cand.Pending = map[string]testMsg{}
						}
						key := fmt.Sprintf("p-%d", step)
						if step%2 == 0 {
							cand.Pending[key] = testMsg{OnceID: key, Text: "head " + key}
						} else {
							for k := range cand.Pending {
								delete(cand.Pending, k)
							}
							cand.Pending[key] = testMsg{OnceID: key, Text: "replaced"}
						}
						if cand.Queue == nil {
							cand.Queue = map[string][]testMsg{}
						}
						cand.Queue[conv] = append(cand.Queue[conv], testMsg{OnceID: msgID, Text: "head-op " + msgID})
						return true
					}, rapidRRMerge, nil, nil)
				mu.Unlock()
				if err != nil || !committed {
					tb.Fatalf("step %d CommitScopedUnlocked head(%q): committed=%v err=%v", step, conv, committed, err)
				}
				hits.hit("op_scoped_head")
			case 3: // Flush a conversation row directly.
				mu.Lock()
				if live.Queue == nil {
					live.Queue = map[string][]testMsg{}
				}
				live.Queue[conv] = []testMsg{{OnceID: msgID, Text: "flush " + msgID}}
				mu.Unlock()
				err := book.Flush(ctx, conv, func() (json.RawMessage, bool) {
					mu.Lock()
					defer mu.Unlock()
					return rapidRRSection(&live, conv), true
				})
				if err != nil {
					tb.Fatalf("step %d Flush(%q): %v", step, conv, err)
				}
				mu.Lock()
				rapidRRCopyConv(&persisted, &live, conv)
				mu.Unlock()
				hits.hit("op_flush")
			case 4: // Whole-state compare-and-set, plus a stale revision probe.
				mu.Lock()
				stale := rev - 1
				if stale < 0 {
					stale = 0
				}
				beforeStale := rapidRRStoreSnapshot(st)
				if _, _, _, ok, err := book.Changes(rapidRRHeadKey, stale, rapidRRClone(live)); err != nil || ok {
					tb.Fatalf("step %d stale Changes: ok=%v err=%v", step, ok, err)
				}
				if string(canonicalMust(rapidRRStoreSnapshot(st))) != string(canonicalMust(beforeStale)) {
					tb.Fatalf("step %d stale Changes mutated the store", step)
				}
				hits.hit("op_stale_cas")
				if live.Queue == nil {
					live.Queue = map[string][]testMsg{}
				}
				live.Queue[conv] = append(live.Queue[conv], testMsg{OnceID: msgID, Text: "whole " + msgID})
				newRev, saved, err := book.CompareSettingRevision(ctx, rapidRRHeadKey, rev, rapidRRClone(live))
				if err != nil || !saved {
					tb.Fatalf("step %d CompareSettingRevision: saved=%v err=%v", step, saved, err)
				}
				rev = newRev
				persisted = rapidRRClone(live)
				mu.Unlock()
				hits.hit("op_whole_cas")
			case 5: // Invalidate cached hashes, then resync the tracked revision.
				book.Invalidate()
				rev = rapidRRVersion(book)
				persisted = rapidRRClone(live)
				hits.hit("op_invalidate")
			case 6: // Whole-state reload.
				var tmp rapidRRDoc
				if _, _, err := book.Open(ctx, st, rapidRRHeadKey, &tmp); err != nil {
					tb.Fatalf("step %d reload: %v", step, err)
				}
				live = rapidRRClone(tmp)
				persisted = rapidRRClone(live)
				loaded = true
				rev = rapidRRVersion(book)
				hits.hit("op_reload")
			case 7: // Delete a field (tombstone / field removal).
				mu.Lock()
				err := AdmitUnlocked(ctx, book, &mu, &live, &persisted, &loaded, conv, true, rapidRRClone,
					func(cand *rapidRRDoc) {
						delete(cand.Hops, conv)
						delete(cand.Spawned, conv)
						delete(cand.Spoke, conv)
						if cand.Queue != nil {
							delete(cand.Queue, conv)
						}
					}, rapidRRMerge, nil, nil)
				mu.Unlock()
				if err != nil {
					tb.Fatalf("step %d delete AdmitUnlocked(%q): %v", step, conv, err)
				}
				hits.hit("op_delete_fields")
			}
			if !book.Ready() || !book.Engaged() {
				tb.Fatalf("step %d book no longer ready/engaged: ready=%v engaged=%v", step, book.Ready(), book.Engaged())
			}
			rapidRRCheckSnapshot(tb, st, live)
		}
		rapidRRCheckSnapshot(tb, st, live)
	}

	// Deterministic witnesses: one sequence exercising every op kind.
	witnessOps := []int{0, 1, 2, 3, 4, 5, 6, 7}
	witnessConvs := []string{"c0", "c1", "c2", "c0", "c1", "c2", "c0", "c1"}
	runSequence(t, witnessOps, witnessConvs)

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 10).Draw(rt, "nOps")
		ops := make([]int, n)
		convs := make([]string, n)
		for i := range n {
			ops[i] = rapid.IntRange(0, 7).Draw(rt, fmt.Sprintf("op%d", i))
			convs[i] = convPool[rapid.IntRange(0, len(convPool)-1).Draw(rt, fmt.Sprintf("conv%d", i))]
		}
		runSequence(rt, ops, convs)
	})
	hits.require(t, "op_admit", "op_scoped", "op_scoped_head", "op_flush", "op_stale_cas", "op_whole_cas", "op_invalidate", "op_reload", "op_delete_fields")
}

func rapidRRStoreSnapshot(st *rapidRRHookStore) map[string]json.RawMessage {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make(map[string]json.RawMessage, len(st.entries))
	for k, e := range st.entries {
		out[k] = slices.Clone(e.raw)
	}
	return out
}

// TestRapidCASConflictsAndReloadErrors covers conflict retry/exhaustion, the
// ErrConflict and ErrReloaded paths, partial Unlocked rollback and durable vs
// best-effort commit semantics.
func TestRapidCASConflictsAndReloadErrors(t *testing.T) {
	ctx := context.Background()
	hits := rapidRRHits{}
	initial := rapidRRDoc{
		Pending: map[string]testMsg{"p0": {OnceID: "p0", Text: "pending"}},
		Queue:   map[string][]testMsg{"c0": {{OnceID: "a0", Text: "base"}}, "c1": {{OnceID: "b0", Text: "base"}}},
	}

	// Conflict retry then success for Flush, parameterized by failures k.
	// A commit on the final allowed attempt returns nil directly, so the
	// largest success count is attempts-1.
	for _, k := range []int{0, 1, 3, attempts - 1} {
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		live.Queue["c0"] = append(live.Queue["c0"], testMsg{OnceID: "new", Text: "retry"})
		attemptsSeen := 0
		st.single = func(string, int64, any) (bool, int64, bool, error) {
			attemptsSeen++
			if attemptsSeen <= k {
				return true, 0, false, nil
			}
			return false, 0, false, nil
		}
		err := book.Flush(ctx, "c0", func() (json.RawMessage, bool) {
			mu.Lock()
			defer mu.Unlock()
			return rapidRRSection(&live, "c0"), true
		})
		if err != nil {
			t.Fatalf("Flush after %d conflicts: %v attempts=%d", k, err, attemptsSeen)
		}
		if attemptsSeen != k+1 {
			t.Fatalf("Flush attempts = %d, want %d", attemptsSeen, k+1)
		}
		rapidRRCopyConv(&persisted, &live, "c0")
		rapidRRCheckSnapshot(t, st, live)
		if k > 0 {
			hits.hit("flush_conflict_retry")
		} else {
			hits.hit("flush_first_try")
		}
	}

	// Exhausted single-row CAS conflict returns ErrConflict and leaves live/store alone.
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		var mu sync.Mutex
		before := rapidRRStoreSnapshot(st)
		live.Queue["c0"] = append(live.Queue["c0"], testMsg{OnceID: "conflict", Text: "never"})
		calls := 0
		st.single = func(string, int64, any) (bool, int64, bool, error) {
			calls++
			return true, 0, false, nil
		}
		err := book.Flush(ctx, "c0", func() (json.RawMessage, bool) {
			mu.Lock()
			defer mu.Unlock()
			return rapidRRSection(&live, "c0"), true
		})
		if !errors.Is(err, ErrConflict) || calls != attempts {
			t.Fatalf("exhausted Flush: err=%v calls=%d want ErrConflict/%d", err, calls, attempts)
		}
		if string(canonicalMust(rapidRRStoreSnapshot(st))) != string(canonicalMust(before)) {
			t.Fatal("exhausted Flush mutated store")
		}
		hits.hit("flush_conflict_exhausted")
	}

	// CommitScopedUnlocked conflict retry then success.
	for _, k := range []int{0, 2, attempts - 1} {
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		calls := 0
		st.single = func(key string, expected int64, value any) (bool, int64, bool, error) {
			calls++
			if calls <= k {
				return true, 0, false, nil
			}
			return false, 0, false, nil
		}
		mu.Lock()
		committed, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, "c0", false, true,
			func(cand *rapidRRDoc) bool {
				if cand.Queue == nil {
					cand.Queue = map[string][]testMsg{}
				}
				cand.Queue["c0"] = append(cand.Queue["c0"], testMsg{OnceID: "scoped", Text: "new"})
				return true
			}, rapidRRMerge, nil, nil)
		mu.Unlock()
		if err != nil || !committed || calls != k+1 {
			t.Fatalf("CommitScopedUnlocked after %d conflicts: committed=%v err=%v calls=%d", k, committed, err, calls)
		}
		if !loaded {
			t.Fatal("successful commit cleared loaded")
		}
		rapidRRCheckSnapshot(t, st, live)
		if k > 0 {
			hits.hit("scoped_conflict_retry")
		} else {
			hits.hit("scoped_first_try")
		}
	}

	// Exhausted multi-row CAS conflict (head change) returns ErrConflict, live unchanged.
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		before := rapidRRClone(live)
		multiCalls := 0
		st.multi = func(map[string]int64, map[string]any) (bool, map[string]int64, bool, error) {
			multiCalls++
			return true, nil, false, nil
		}
		mu.Lock()
		committed, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, "c0", true, true,
			func(cand *rapidRRDoc) bool {
				if cand.Pending == nil {
					cand.Pending = map[string]testMsg{}
				}
				cand.Pending["p1"] = testMsg{OnceID: "p1", Text: "head"}
				return true
			}, rapidRRMerge, nil, nil)
		mu.Unlock()
		if !errors.Is(err, ErrConflict) || committed || multiCalls != attempts {
			t.Fatalf("exhausted multi CAS: committed=%v err=%v calls=%d want false/ErrConflict/%d", committed, err, multiCalls, attempts)
		}
		if string(canonicalMust(live)) != string(canonicalMust(before)) {
			t.Fatal("exhausted multi CAS mutated live")
		}
		hits.hit("scoped_conflict_exhausted")
	}

	// CommitScopedUnlocked apply=false is a clean no-op: no writes, no fallback.
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		before := rapidRRStoreSnapshot(st)
		fallbackCalls := 0
		mu.Lock()
		committed, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, "c0", false, true,
			func(*rapidRRDoc) bool { return false }, rapidRRMerge,
			func(context.Context) (bool, error) { fallbackCalls++; return true, nil }, nil)
		mu.Unlock()
		if err != nil || committed || fallbackCalls != 0 {
			t.Fatalf("apply=false: committed=%v err=%v fallback=%d", committed, err, fallbackCalls)
		}
		if string(canonicalMust(rapidRRStoreSnapshot(st))) != string(canonicalMust(before)) {
			t.Fatal("apply=false wrote to store")
		}
		hits.hit("scoped_apply_false")
	}

	// loaded=false rejects Unlocked and CommitScopedUnlocked with ErrReloaded before any I/O.
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := false
		mu.Lock()
		err := book.Unlocked(ctx, &mu, &live, &persisted, &loaded, "c0")
		mu.Unlock()
		if !errors.Is(err, ErrReloaded) {
			t.Fatalf("Unlocked loaded=false: %v", err)
		}
		fallbackCalls := 0
		mu.Lock()
		committed, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, "c0", false, true,
			func(*rapidRRDoc) bool { return true }, rapidRRMerge,
			func(context.Context) (bool, error) { fallbackCalls++; return false, nil }, nil)
		mu.Unlock()
		if !errors.Is(err, ErrReloaded) || committed || fallbackCalls != 0 {
			t.Fatalf("CommitScopedUnlocked loaded=false: committed=%v err=%v fallback=%d", committed, err, fallbackCalls)
		}
		hits.hit("reloaded_loaded_false")
	}

	// Unlocked: epoch change during Flush turns the result into ErrReloaded.
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		live.Queue["c0"] = append(live.Queue["c0"], testMsg{OnceID: "reload", Text: "mid-write"})
		st.single = func(key string, expected int64, value any) (bool, int64, bool, error) {
			rev, saved, err := st.fakeStore.compare(key, expected, value)
			if err != nil || !saved {
				return true, rev, saved, err
			}
			var tmp rapidRRDoc
			if _, _, err := book.Open(ctx, st, rapidRRHeadKey, &tmp); err != nil {
				return true, rev, false, err
			}
			return true, rev, true, nil
		}
		mu.Lock()
		err := book.Unlocked(ctx, &mu, &live, &persisted, &loaded, "c0")
		mu.Unlock()
		if !errors.Is(err, ErrReloaded) {
			t.Fatalf("Unlocked epoch change: %v, want ErrReloaded", err)
		}
		hits.hit("unlocked_reloaded")
	}

	// CommitScopedUnlocked: epoch change after an actual commit verifies the commit
	// and reports committed=true without touching live (a reload owns live now).
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		beforeLive := rapidRRClone(live)
		st.single = func(key string, expected int64, value any) (bool, int64, bool, error) {
			rev, saved, err := st.fakeStore.compare(key, expected, value)
			if err != nil || !saved {
				return true, rev, saved, err
			}
			var tmp rapidRRDoc
			if _, _, err := book.Open(ctx, st, rapidRRHeadKey, &tmp); err != nil {
				return true, rev, false, err
			}
			return true, rev, true, nil
		}
		mu.Lock()
		committed, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, "c0", false, true,
			func(cand *rapidRRDoc) bool {
				if cand.Queue == nil {
					cand.Queue = map[string][]testMsg{}
				}
				cand.Queue["c0"] = append(cand.Queue["c0"], testMsg{OnceID: "committed", Text: "yes"})
				return true
			}, rapidRRMerge, nil, nil)
		mu.Unlock()
		if err != nil || !committed {
			t.Fatalf("epoch change after commit: committed=%v err=%v", committed, err)
		}
		if string(canonicalMust(live)) != string(canonicalMust(beforeLive)) {
			t.Fatal("epoch change after commit mutated live")
		}
		var stored rapidRRDoc
		if _, _, err := book.Open(ctx, st, rapidRRHeadKey, &stored); err != nil {
			t.Fatal(err)
		}
		if len(stored.Queue["c0"]) != 2 || stored.Queue["c0"][1].OnceID != "committed" {
			t.Fatalf("store did not keep committed row: %+v", stored.Queue["c0"])
		}
		hits.hit("scoped_reloaded_verified_commit")
	}

	// CommitScopedUnlocked: epoch change after a conflict reports ErrReloaded.
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		beforeLive := rapidRRClone(live)
		st.single = func(string, int64, any) (bool, int64, bool, error) {
			var tmp rapidRRDoc
			if _, _, err := book.Open(ctx, st, rapidRRHeadKey, &tmp); err != nil {
				return true, 0, false, err
			}
			return true, 0, false, nil
		}
		mu.Lock()
		committed, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, "c0", false, true,
			func(cand *rapidRRDoc) bool {
				if cand.Queue == nil {
					cand.Queue = map[string][]testMsg{}
				}
				cand.Queue["c0"] = append(cand.Queue["c0"], testMsg{OnceID: "lost", Text: "no"})
				return true
			}, rapidRRMerge, nil, nil)
		mu.Unlock()
		if !errors.Is(err, ErrReloaded) || committed {
			t.Fatalf("epoch change on conflict: committed=%v err=%v", committed, err)
		}
		if string(canonicalMust(live)) != string(canonicalMust(beforeLive)) {
			t.Fatal("epoch change on conflict mutated live")
		}
		hits.hit("scoped_reloaded_conflict")
	}

	// CommitScopedUnlocked: store claims saved without committing and reloads ->
	// verification fails, loaded=false, ErrReloaded.
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		st.single = func(string, int64, any) (bool, int64, bool, error) {
			var tmp rapidRRDoc
			if _, _, err := book.Open(ctx, st, rapidRRHeadKey, &tmp); err != nil {
				return true, 0, false, err
			}
			return true, 99, true, nil
		}
		mu.Lock()
		committed, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, "c0", false, true,
			func(cand *rapidRRDoc) bool {
				if cand.Queue == nil {
					cand.Queue = map[string][]testMsg{}
				}
				cand.Queue["c0"] = append(cand.Queue["c0"], testMsg{OnceID: "phantom", Text: "phantom"})
				return true
			}, rapidRRMerge, nil, nil)
		mu.Unlock()
		if !errors.Is(err, ErrReloaded) || committed || loaded {
			t.Fatalf("phantom commit: committed=%v err=%v loaded=%v", committed, err, loaded)
		}
		hits.hit("scoped_reloaded_phantom_commit")
	}

	// Uncertain write errors invalidate loaded only for durable commits.
	for _, durable := range []bool{true, false} {
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		st.single = func(string, int64, any) (bool, int64, bool, error) {
			return true, 0, false, context.DeadlineExceeded
		}
		mu.Lock()
		committed, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, "c0", false, durable,
			func(cand *rapidRRDoc) bool { return true }, rapidRRMerge, nil, nil)
		mu.Unlock()
		if !errors.Is(err, context.DeadlineExceeded) || committed {
			t.Fatalf("uncertain durable=%v: committed=%v err=%v", durable, committed, err)
		}
		if loaded == durable {
			t.Fatalf("uncertain durable=%v: loaded=%v, want %v", durable, loaded, !durable)
		}
		if durable {
			hits.hit("uncertain_durable_unloaded")
		} else {
			hits.hit("uncertain_besteffort_kept_loaded")
		}
	}

	// Unlocked partial failure: first conversation committed, second conflicts;
	// persisted is restored only for conversations not yet written.
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		beforePersisted := rapidRRClone(persisted)
		var mu sync.Mutex
		loaded := true
		live.Queue["c0"] = append(live.Queue["c0"], testMsg{OnceID: "u0", Text: "first"})
		live.Queue["c1"] = append(live.Queue["c1"], testMsg{OnceID: "u1", Text: "second"})
		st.single = func(key string, expected int64, value any) (bool, int64, bool, error) {
			if strings.HasSuffix(key, rowInfix+"c1") {
				return true, 0, false, nil
			}
			return false, 0, false, nil
		}
		mu.Lock()
		err := book.Unlocked(ctx, &mu, &live, &persisted, &loaded, "c0", "c1")
		mu.Unlock()
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("Unlocked partial failure: %v, want ErrConflict", err)
		}
		if string(canonicalMust(persisted.Queue["c0"])) != string(canonicalMust(live.Queue["c0"])) {
			t.Fatalf("persisted c0 = %+v, want live %+v", persisted.Queue["c0"], live.Queue["c0"])
		}
		if string(canonicalMust(persisted.Queue["c1"])) != string(canonicalMust(beforePersisted.Queue["c1"])) {
			t.Fatalf("persisted c1 = %+v, want restored %+v", persisted.Queue["c1"], beforePersisted.Queue["c1"])
		}
		hits.hit("unlocked_partial_restore")
	}

	// Zero Book and fallback paths return ErrNotReady.
	{
		var zero Book
		var live, persisted rapidRRDoc
		var mu sync.Mutex
		loaded := true
		if _, _, err := zero.CompareSettingRevision(ctx, rapidRRHeadKey, 0, live); !errors.Is(err, ErrNotReady) {
			t.Fatalf("zero CompareSettingRevision: %v", err)
		}
		if err := zero.Flush(ctx, "c0", func() (json.RawMessage, bool) { return json.RawMessage("{}"), true }); !errors.Is(err, ErrNotReady) {
			t.Fatalf("zero Flush: %v", err)
		}
		mu.Lock()
		if err := zero.Unlocked(ctx, &mu, &live, &persisted, &loaded, "c0"); !errors.Is(err, ErrNotReady) {
			t.Fatalf("zero Unlocked: %v", err)
		}
		fallbackCalls := 0
		committed, err := CommitScopedUnlocked(ctx, &zero, &mu, &live, &persisted, &loaded, "c0", false, true,
			func(*rapidRRDoc) bool { return true }, rapidRRMerge,
			func(context.Context) (bool, error) { fallbackCalls++; return true, nil }, nil)
		mu.Unlock()
		if err != nil || !committed || fallbackCalls != 1 {
			t.Fatalf("zero CommitScopedUnlocked: committed=%v err=%v fallback=%d", committed, err, fallbackCalls)
		}
		hits.hit("not_ready")
	}

	// CommitOrFallback chooses the whole fallback when not Ready and the scoped
	// path when Ready; RunAdmit best-effort applies live on failure.
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		fallbackUsed := 0
		mu.Lock()
		committed, usedFallback, err := CommitOrFallback(ctx, book, &mu, &live, &persisted, &loaded, "c0", false, true,
			func(*rapidRRDoc) bool { return false }, rapidRRMerge,
			func(context.Context) (bool, error) { fallbackUsed++; return true, nil }, nil)
		mu.Unlock()
		if err != nil || committed || usedFallback || fallbackUsed != 0 {
			t.Fatalf("CommitOrFallback ready apply=false: committed=%v used=%v fallback=%d err=%v", committed, usedFallback, fallbackUsed, err)
		}
		var zero Book
		fallbackUsed = 0
		mu.Lock()
		committed, usedFallback, err = CommitOrFallback(ctx, &zero, &mu, &live, &persisted, &loaded, "c0", false, true,
			func(*rapidRRDoc) bool { return true }, rapidRRMerge,
			func(context.Context) (bool, error) { fallbackUsed++; return true, nil }, nil)
		mu.Unlock()
		if err != nil || !committed || !usedFallback || fallbackUsed != 1 {
			t.Fatalf("CommitOrFallback zero: committed=%v used=%v fallback=%d err=%v", committed, usedFallback, fallbackUsed, err)
		}
		hits.hit("commit_or_fallback")
	}

	// RunAdmit best-effort: failure applies live and notifies retry; durable
	// failure returns the error and leaves live untouched.
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		st.single = func(string, int64, any) (bool, int64, bool, error) {
			return true, 0, false, errors.New("permanent write failure")
		}
		onErrCalls, onRetryCalls := 0, 0
		mu.Lock()
		committed, usedFallback, err := RunAdmit(ctx, book, &mu, &live, &persisted, &loaded, "c0", false, false,
			func(cand *rapidRRDoc) bool { return true },
			func(live *rapidRRDoc) {
				if live.Queue == nil {
					live.Queue = map[string][]testMsg{}
				}
				live.Queue["c0"] = append(live.Queue["c0"], testMsg{OnceID: "best-effort", Text: "live only"})
			}, rapidRRMerge,
			func(context.Context) error { return errors.New("whole failed") },
			func(bool, error) { onErrCalls++ },
			func(error) { onRetryCalls++ })
		mu.Unlock()
		if err != nil || committed || usedFallback || onErrCalls != 1 || onRetryCalls != 1 {
			t.Fatalf("RunAdmit best-effort: committed=%v used=%v err=%v onErr=%d onRetry=%d", committed, usedFallback, err, onErrCalls, onRetryCalls)
		}
		if len(live.Queue["c0"]) != 2 || live.Queue["c0"][1].OnceID != "best-effort" {
			t.Fatalf("best-effort live not applied: %+v", live.Queue["c0"])
		}
		hits.hit("run_admit_besteffort")
		// Durable failure returns the error.
		live2 := rapidRRClone(initial)
		persisted2 := rapidRRClone(live2)
		loaded2 := true
		st.single = func(string, int64, any) (bool, int64, bool, error) {
			return true, 0, false, errors.New("permanent write failure")
		}
		mu.Lock()
		committed, usedFallback, err = RunAdmit(ctx, book, &mu, &live2, &persisted2, &loaded2, "c0", false, true,
			func(*rapidRRDoc) bool { return true },
			func(*rapidRRDoc) {}, rapidRRMerge,
			func(context.Context) error { return errors.New("whole failed") },
			nil, nil)
		mu.Unlock()
		if err == nil || committed || usedFallback {
			t.Fatalf("RunAdmit durable failure: committed=%v used=%v err=%v", committed, usedFallback, err)
		}
		if string(canonicalMust(live2)) != string(canonicalMust(initial)) {
			t.Fatal("durable RunAdmit failure mutated live")
		}
		hits.hit("run_admit_durable_error")
	}

	// RetireOrFallback: ready success, apply=false, and error marking loaded=false.
	{
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		mu.Lock()
		taken, err := RetireOrFallback(ctx, book, &mu, &live, &persisted, &loaded, "c0", false,
			func(cand *rapidRRDoc) bool {
				q := cand.Queue["c0"]
				if len(q) == 0 {
					return false
				}
				if len(q) == 1 {
					delete(cand.Queue, "c0")
				} else {
					cand.Queue["c0"] = slices.Clone(q[1:])
				}
				return true
			}, rapidRRMerge, nil, nil, nil, nil)
		mu.Unlock()
		if err != nil || !taken {
			t.Fatalf("RetireOrFallback success: taken=%v err=%v", taken, err)
		}
		rapidRRCheckSnapshot(t, st, live)
		hits.hit("retire_success")
		mu.Lock()
		taken, err = RetireOrFallback(ctx, book, &mu, &live, &persisted, &loaded, "c0", false,
			func(*rapidRRDoc) bool { return false }, rapidRRMerge, nil, nil, nil, nil)
		mu.Unlock()
		if err != nil || taken {
			t.Fatalf("RetireOrFallback no-op: taken=%v err=%v", taken, err)
		}
		hits.hit("retire_noop")
		st.single = func(string, int64, any) (bool, int64, bool, error) {
			return true, 0, false, nil
		}
		onRowErr := 0
		mu.Lock()
		taken, err = RetireOrFallback(ctx, book, &mu, &live, &persisted, &loaded, "c0", false,
			func(*rapidRRDoc) bool { return true }, rapidRRMerge, nil, nil,
			func(error) { onRowErr++ }, nil)
		mu.Unlock()
		if !errors.Is(err, ErrConflict) || taken || onRowErr != 1 || loaded {
			t.Fatalf("RetireOrFallback conflict: taken=%v err=%v onRowErr=%d loaded=%v", taken, err, onRowErr, loaded)
		}
		hits.hit("retire_error")
	}

	rapid.Check(t, func(rt *rapid.T) {
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		persisted := rapidRRClone(live)
		var mu sync.Mutex
		loaded := true
		fails := rapid.IntRange(0, attempts-1).Draw(rt, "fails")
		calls := 0
		st.single = func(key string, expected int64, value any) (bool, int64, bool, error) {
			calls++
			if calls <= fails {
				return true, 0, false, nil
			}
			return false, 0, false, nil
		}
		conv := []string{"c0", "c1"}[rapid.IntRange(0, 1).Draw(rt, "conv")]
		includeHead := rapid.Bool().Draw(rt, "includeHead")
		if includeHead {
			st.single = nil
		}
		mu.Lock()
		committed, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, conv, includeHead, true,
			func(cand *rapidRRDoc) bool {
				if cand.Queue == nil {
					cand.Queue = map[string][]testMsg{}
				}
				cand.Queue[conv] = append(cand.Queue[conv], testMsg{OnceID: "rand", Text: "rand"})
				if includeHead {
					if cand.Pending == nil {
						cand.Pending = map[string]testMsg{}
					}
					cand.Pending["pr"] = testMsg{OnceID: "pr", Text: "rand"}
				}
				return true
			}, rapidRRMerge, nil, nil)
		mu.Unlock()
		if err != nil || !committed {
			rt.Fatalf("CommitScopedUnlocked: committed=%v err=%v", committed, err)
		}
		rapidRRCheckSnapshot(rt, st, live)
	})
	hits.require(t, "flush_conflict_retry", "flush_first_try", "flush_conflict_exhausted",
		"scoped_conflict_retry", "scoped_first_try", "scoped_conflict_exhausted", "scoped_apply_false",
		"reloaded_loaded_false", "unlocked_reloaded", "scoped_reloaded_verified_commit", "scoped_reloaded_conflict",
		"scoped_reloaded_phantom_commit", "uncertain_durable_unloaded", "uncertain_besteffort_kept_loaded",
		"unlocked_partial_restore", "not_ready", "commit_or_fallback", "run_admit_besteffort",
		"run_admit_durable_error", "retire_success", "retire_noop", "retire_error")
}

// TestRapidKeepInFlightAndSyncInFlight covers the in-flight delta merge used by
// concurrent writers and whole-state saves.
func TestRapidKeepInFlightAndSyncInFlight(t *testing.T) {
	hits := rapidRRHits{}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	check := func(tb rapidRRTB, before, live, fresh rapidRRDoc, withHead bool) {
		tb.Helper()
		b := &Book{flying: map[string]*inFlight{}, excludeHead: nil}
		b.flying["c0"] = &inFlight{count: 1, before: rapidRRSection(&before, "c0")}
		if withHead {
			b.flyingHead = &inFlight{count: 1, before: rapidRRHead(&before)}
		}
		got := KeepInFlight(b, fresh, live, rapidRRMerge)
		// Oracle: base holds the recorded before section(s), target holds live's
		// matching section(s), fresh is replayed through the merge.
		mergeBase := rapidRRDoc{}
		_ = applySection(&mergeBase, "c0", rapidRRSection(&before, "c0"))
		mergeTarget := rapidRRDoc{}
		rapidRRCopyConv(&mergeTarget, &live, "c0")
		if withHead {
			mergeBase.Pending = before.Pending
			mergeTarget.Pending = live.Pending
		}
		want := rapidRRMerge(mergeBase, mergeTarget, fresh)
		if string(canonicalMust(got)) != string(canonicalMust(want)) {
			tb.Fatalf("KeepInFlight = %s, want %s", canonicalMust(got), canonicalMust(want))
		}
		if withHead {
			hits.hit("keep_with_head")
		} else {
			hits.hit("keep_conv_only")
		}
		// SyncInFlight refreshes the recorded before snapshots from persisted.
		b2 := &Book{flying: map[string]*inFlight{"c0": {count: 1, before: json.RawMessage("{}")}}}
		if withHead {
			b2.flyingHead = &inFlight{count: 1, before: json.RawMessage("{}")}
		}
		b2.SyncInFlight(&live)
		if string(canonical(b2.flying["c0"].before)) != string(canonical(rapidRRSection(&live, "c0"))) {
			tb.Fatalf("SyncInFlight before = %s, want %s", b2.flying["c0"].before, rapidRRSection(&live, "c0"))
		}
		if withHead && string(canonical(b2.flyingHead.before)) != string(canonical(rapidRRHead(&live))) {
			tb.Fatalf("SyncInFlight head before = %s, want %s", b2.flyingHead.before, rapidRRHead(&live))
		}
		// No in-flight state returns fresh untouched.
		if got := KeepInFlight(&Book{}, fresh, live, rapidRRMerge); string(canonicalMust(got)) != string(canonicalMust(fresh)) {
			tb.Fatalf("KeepInFlight without flying changed fresh: %s", canonicalMust(got))
		}
		hits.hit("keep_no_flying")
	}

	before := rapidRRDoc{
		Pending: map[string]testMsg{"p": {OnceID: "p", Text: "pending"}},
		Queue:   map[string][]testMsg{"c0": {{OnceID: "m0", Text: "base"}}, "c1": {{OnceID: "other", Text: "other"}}},
		Hops:    map[string]testHop{"c0": {Hop: 1}},
		Spoke:   map[string]time.Time{"c0": base},
	}
	live := rapidRRClone(before)
	live.Queue["c0"] = append(live.Queue["c0"], testMsg{OnceID: "m1", Text: "local"})
	live.Hops["c0"] = testHop{Hop: 2}
	live.Pending["p2"] = testMsg{OnceID: "p2", Text: "new"}
	fresh := rapidRRClone(before)
	fresh.Queue["c0"] = []testMsg{{OnceID: "remote", Text: "remote"}}
	fresh.Queue["c1"] = []testMsg{{OnceID: "remote-c1", Text: "keep"}}
	fresh.Spoke["c0"] = base.Add(time.Hour)
	check(t, before, live, fresh, false)
	check(t, before, live, fresh, true)

	rapid.Check(t, func(rt *rapid.T) {
		mk := func(prefix string) rapidRRDoc {
			doc := rapidRRDoc{Queue: map[string][]testMsg{}, Hops: map[string]testHop{}, Spoke: map[string]time.Time{}}
			if rapid.Bool().Draw(rt, prefix+"Head") {
				doc.Pending = map[string]testMsg{"p": {OnceID: "p", Text: prefix}}
			}
			for _, conv := range []string{"c0", "c1"} {
				n := rapid.IntRange(0, 3).Draw(rt, prefix+"n"+conv)
				q := make([]testMsg, 0, n)
				for i := range n {
					q = append(q, testMsg{OnceID: fmt.Sprintf("%s-%s-%d", prefix, conv, i), Text: "t"})
				}
				doc.Queue[conv] = q
				if rapid.Bool().Draw(rt, prefix+"hop"+conv) {
					doc.Hops[conv] = testHop{Hop: rapid.IntRange(0, 3).Draw(rt, prefix+"hopv"+conv)}
				}
				if rapid.Bool().Draw(rt, prefix+"spoke"+conv) {
					doc.Spoke[conv] = base.Add(time.Duration(rapid.IntRange(0, 5).Draw(rt, prefix+"spokev"+conv)) * time.Minute)
				}
			}
			return doc
		}
		b := mk("before")
		l := mk("live")
		f := mk("fresh")
		check(rt, b, l, f, rapid.Bool().Draw(rt, "withHead"))
	})
	hits.require(t, "keep_with_head", "keep_conv_only", "keep_no_flying")
}

// TestRapidCloneAndMergeHelpers covers structural clones, scoped copies, state
// equality, fanout deltas and slice delta merging.
func TestRapidCloneAndMergeHelpers(t *testing.T) {
	hits := rapidRRHits{}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	// Deep clone, scoped clones and copies.
	doc := rapidRRDoc{
		Pending: map[string]testMsg{"p": {OnceID: "p", Text: "pending"}},
		Queue: map[string][]testMsg{
			"a": {{OnceID: "1", Text: "one"}},
			"b": {{OnceID: "2", Text: "two"}},
		},
		Hops:    map[string]testHop{"a": {Hop: 1}},
		Spawned: map[string]testSpawned{"b": {By: "a"}},
		Spoke:   map[string]time.Time{"a": base},
	}
	orig := canonicalMust(doc)
	clone := CloneState(doc)
	if string(canonicalMust(clone)) != string(orig) || !StatesEqual(doc, clone) {
		t.Fatalf("CloneState differs: %s", canonicalMust(clone))
	}
	clone.Queue["a"][0].Text = "mutated"
	clone.Hops["a"] = testHop{Hop: 9}
	clone.Pending["p"] = testMsg{Text: "mutated"}
	if string(canonicalMust(doc)) != string(orig) {
		t.Fatal("CloneState is shallow")
	}
	hits.hit("clone_state_deep")

	convClone := CloneConversation(&doc, "a")
	if string(canonicalMust(convClone.Queue)) != string(canonicalMust(map[string][]testMsg{"a": doc.Queue["a"]})) ||
		len(convClone.Hops) != 1 || convClone.Hops["a"].Hop != 1 || convClone.Pending != nil ||
		convClone.Spawned == nil || len(convClone.Spawned) != 0 || len(convClone.Spoke) != 1 || !convClone.Spoke["a"].Equal(base) {
		t.Fatalf("CloneConversation(a) = %+v", convClone)
	}
	// A source conv map that is nil stays nil; a non-nil map yields a non-nil
	// empty map so the caller can assign to the conversation.
	onlyQueue := rapidRRDoc{Queue: map[string][]testMsg{"a": {{OnceID: "1", Text: "one"}}}}
	partial := CloneConversation(&onlyQueue, "a")
	if partial.Queue == nil || partial.Hops != nil || partial.Spawned != nil || partial.Spoke != nil {
		t.Fatalf("CloneConversation on partial doc = %+v", partial)
	}
	missing := CloneConversation(&doc, "z")
	if len(missing.Queue) != 0 || missing.Queue == nil || missing.Hops == nil || missing.Spawned == nil || missing.Spoke == nil {
		t.Fatalf("CloneConversation(z) maps = %+v, want non-nil empty maps for non-nil source maps", missing)
	}
	hits.hit("clone_conversation")

	headClone := CloneHead(&doc)
	if headClone.Pending["p"].Text != "pending" || headClone.Queue != nil || headClone.Hops != nil {
		t.Fatalf("CloneHead = %+v", headClone)
	}
	scoped := CloneScoped(&doc, "b", true)
	if scoped.Pending["p"].Text != "pending" || len(scoped.Queue) != 1 || scoped.Queue["b"][0].Text != "two" || scoped.Queue["a"] != nil {
		t.Fatalf("CloneScoped = %+v", scoped)
	}
	noHead := CloneScoped(&doc, "b", false)
	if noHead.Pending != nil || len(noHead.Queue) != 1 {
		t.Fatalf("CloneScoped(no head) = %+v", noHead)
	}
	hits.hit("clone_head_scoped")

	dst := rapidRRDoc{
		Pending: map[string]testMsg{"keep": {OnceID: "keep", Text: "keep"}},
		Queue:   map[string][]testMsg{"a": {{OnceID: "old", Text: "old"}}, "c": {{OnceID: "c", Text: "c"}}},
		Hops:    map[string]testHop{"a": {Hop: 7}},
	}
	CopyConversation(&dst, &doc, "a")
	if dst.Queue["a"][0].Text != "one" || dst.Queue["c"][0].Text != "c" || dst.Hops["a"].Hop != 1 || dst.Pending["keep"].Text != "keep" {
		t.Fatalf("CopyConversation = %+v", dst)
	}
	CopyConversation(&dst, &doc, "b")
	if dst.Hops["b"].Hop != 0 {
		t.Fatal("CopyConversation copied absent Hops entry")
	}
	CopyConversation(&dst, &doc, "c")
	if _, still := dst.Queue["c"]; still {
		t.Fatal("CopyConversation kept conv absent from source")
	}
	hits.hit("copy_conversation")

	headDst := rapidRRDoc{Queue: map[string][]testMsg{"x": {{OnceID: "x", Text: "x"}}}, Pending: map[string]testMsg{"old": {}}}
	CopyHead(&headDst, &doc)
	if headDst.Pending["p"].Text != "pending" || len(headDst.Pending) != 1 || headDst.Queue["x"][0].Text != "x" {
		t.Fatalf("CopyHead = %+v", headDst)
	}
	hits.hit("copy_head")

	// EqualHead ignores conversation maps; StatesEqual detects both head and conv changes.
	sameHead := rapidRRClone(doc)
	sameHead.Queue = map[string][]testMsg{"z": {{OnceID: "z", Text: "z"}}}
	if !EqualHead(&doc, &sameHead) {
		t.Fatal("EqualHead reported different heads")
	}
	if StatesEqual(doc, sameHead) {
		t.Fatal("StatesEqual ignored conversation difference")
	}
	diffHead := rapidRRClone(doc)
	diffHead.Pending = map[string]testMsg{"other": {OnceID: "other", Text: "other"}}
	if EqualHead(&doc, &diffHead) || StatesEqual(doc, diffHead) {
		t.Fatal("EqualHead/StatesEqual ignored head difference")
	}
	nilVsEmpty := rapidRRDoc{}
	emptyMaps := rapidRRDoc{Queue: map[string][]testMsg{}, Hops: map[string]testHop{}}
	if !StatesEqual(nilVsEmpty, emptyMaps) {
		t.Fatal("StatesEqual treated nil and empty maps as different")
	}
	hits.hit("state_equality")

	// SyncSenderFanout oracle.
	mergeMapOracle := func(base, target, fresh map[string]time.Time) map[string]time.Time {
		if len(base) == 0 && len(target) == 0 && len(fresh) == 0 {
			return nil
		}
		out := maps.Clone(fresh)
		if out == nil {
			out = map[string]time.Time{}
		}
		for k := range base {
			if _, ok := target[k]; !ok {
				delete(out, k)
			}
		}
		for k, tv := range target {
			if bv, existed := base[k]; !existed || !bv.Equal(tv) {
				out[k] = tv
			}
		}
		return out
	}
	checkFanout := func(tb rapidRRTB, dst *map[string]map[string]time.Time, persisted map[string]map[string]time.Time, sender string, window map[string]time.Time) {
		tb.Helper()
		before := rapidRRCloneTimeMap(*dst)
		if sender == "" {
			SyncSenderFanout(dst, persisted, "", window)
			if string(canonicalMust(*dst)) != string(canonicalMust(before)) {
				tb.Fatal("empty sender mutated dst")
			}
			hits.hit("fanout_empty_sender")
			return
		}
		otherBefore := rapidRRCloneTimeMap(*dst)
		if otherBefore != nil {
			delete(otherBefore, sender)
		}
		curBefore := maps.Clone((*dst)[sender])
		SyncSenderFanout(dst, persisted, sender, window)
		var baseMap map[string]time.Time
		if persisted != nil {
			baseMap = persisted[sender]
		}
		want := mergeMapOracle(baseMap, window, curBefore)
		if len(want) == 0 {
			want = nil
		}
		got := (*dst)[sender]
		if len(want) == 0 && got != nil {
			tb.Fatalf("sender %q = %v, want absent/empty", sender, got)
		}
		if string(canonicalMust(got)) != string(canonicalMust(want)) {
			tb.Fatalf("sender %q = %v, want %v", sender, got, want)
		}
		for s, v := range otherBefore {
			if string(canonicalMust((*dst)[s])) != string(canonicalMust(v)) {
				tb.Fatalf("other sender %q changed: %v -> %v", s, v, (*dst)[s])
			}
		}
		if len(want) == 0 {
			hits.hit("fanout_empty_result")
		} else {
			hits.hit("fanout_merged")
		}
	}
	t0 := base
	t1 := base.Add(time.Minute)
	t2 := base.Add(2 * time.Minute)
	// Deterministic witnesses.
	dstNil := map[string]map[string]time.Time(nil)
	checkFanout(t, &dstNil, nil, "s", map[string]time.Time{"k": t0})
	if dstNil["s"]["k"] != t0 {
		t.Fatal("nil dst did not allocate sender map")
	}
	dst1 := map[string]map[string]time.Time{"s": {"a": t0, "b": t1}, "other": {"x": t0}}
	persisted1 := map[string]map[string]time.Time{"s": {"a": t0}}
	checkFanout(t, &dst1, persisted1, "s", map[string]time.Time{"b": t2, "c": t1})
	dst2 := map[string]map[string]time.Time{"s": {"a": t0}}
	checkFanout(t, &dst2, map[string]map[string]time.Time{"s": {"a": t0}}, "s", map[string]time.Time{})
	dst3 := map[string]map[string]time.Time{"s": {"a": t0}}
	checkFanout(t, &dst3, nil, "", map[string]time.Time{"x": t0})

	rapid.Check(t, func(rt *rapid.T) {
		mk := func(name string) map[string]time.Time {
			n := rapid.IntRange(0, 3).Draw(rt, name+"N")
			out := map[string]time.Time{}
			for i := range n {
				out[fmt.Sprintf("k%d", i)] = base.Add(time.Duration(rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("%sT%d", name, i))) * time.Minute)
			}
			return out
		}
		var dst map[string]map[string]time.Time
		if rapid.Bool().Draw(rt, "hasDst") {
			dst = map[string]map[string]time.Time{"s": mk("cur"), "other": mk("other")}
		}
		var persisted map[string]map[string]time.Time
		if rapid.Bool().Draw(rt, "hasPersisted") {
			persisted = map[string]map[string]time.Time{"s": mk("base")}
		}
		sender := []string{"s", ""}[rapid.IntRange(0, 1).Draw(rt, "sender")]
		window := mk("window")
		checkFanout(rt, &dst, persisted, sender, window)
	})
	hits.require(t, "fanout_empty_sender", "fanout_merged", "fanout_empty_result")

	// MergeSliceDelta oracle.
	mergeSliceOracle := func(base, target, fresh []rapidRRItem) []rapidRRItem {
		if len(base) == 0 && len(target) == 0 {
			if len(fresh) == 0 {
				return nil
			}
			return rapidRRCloneItems(fresh)
		}
		baseKeys := rapidRRItemKeys(base)
		targetKeys := rapidRRItemKeys(target)
		freshKeys := rapidRRItemKeys(fresh)
		if slices.Equal(baseKeys, targetKeys) {
			if len(fresh) == 0 {
				return nil
			}
			return rapidRRCloneItems(fresh)
		}
		if slices.Equal(baseKeys, freshKeys) {
			if len(target) == 0 {
				return nil
			}
			return rapidRRCloneItems(target)
		}
		baseCounts, targetCounts, freshCounts := map[string]int{}, map[string]int{}, map[string]int{}
		for _, k := range baseKeys {
			baseCounts[k]++
		}
		for _, k := range targetKeys {
			targetCounts[k]++
		}
		for _, k := range freshKeys {
			freshCounts[k]++
		}
		removed := map[string]int{}
		for k, bc := range baseCounts {
			localRemoved := bc - targetCounts[k]
			if localRemoved <= 0 {
				continue
			}
			remoteRemoved := max(0, bc-freshCounts[k])
			if net := localRemoved - remoteRemoved; net > 0 {
				removed[k] = net
			}
		}
		freshAdded := map[string]int{}
		for k, fc := range freshCounts {
			if bc := baseCounts[k]; fc > bc {
				freshAdded[k] = fc - bc
			}
		}
		out := make([]rapidRRItem, 0, len(fresh)+len(target))
		for i, k := range freshKeys {
			if removed[k] > 0 {
				removed[k]--
				continue
			}
			out = append(out, rapidRRCloneItem(fresh[i]))
		}
		seenBase := map[string]int{}
		for i, k := range targetKeys {
			if seenBase[k] < baseCounts[k] {
				seenBase[k]++
				continue
			}
			if freshAdded[k] > 0 {
				freshAdded[k]--
				continue
			}
			out = append(out, rapidRRCloneItem(target[i]))
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	checkSlice := func(tb rapidRRTB, baseS, targetS, freshS []rapidRRItem) {
		tb.Helper()
		baseCopy := rapidRRCloneItems(baseS)
		targetCopy := rapidRRCloneItems(targetS)
		freshCopy := rapidRRCloneItems(freshS)
		got := MergeSliceDelta(baseS, targetS, freshS)
		want := mergeSliceOracle(baseS, targetS, freshS)
		if string(canonicalMust(got)) != string(canonicalMust(want)) {
			tb.Fatalf("MergeSliceDelta = %s, want %s (base=%s target=%s fresh=%s)",
				canonicalMust(got), canonicalMust(want), canonicalMust(baseS), canonicalMust(targetS), canonicalMust(freshS))
		}
		if string(canonicalMust(baseS)) != string(canonicalMust(baseCopy)) ||
			string(canonicalMust(targetS)) != string(canonicalMust(targetCopy)) ||
			string(canonicalMust(freshS)) != string(canonicalMust(freshCopy)) {
			tb.Fatal("MergeSliceDelta mutated its inputs")
		}
		if len(got) > 0 {
			// Deep copy: mutating the result must not change inputs.
			got[0].Tags = append(got[0].Tags, "mutated")
			if string(canonicalMust(freshS)) != string(canonicalMust(freshCopy)) || string(canonicalMust(targetS)) != string(canonicalMust(targetCopy)) {
				tb.Fatal("MergeSliceDelta result shares memory with inputs")
			}
			hits.hit("slice_nonempty")
		} else {
			hits.hit("slice_empty")
		}
		switch {
		case len(baseS) == 0 && len(targetS) == 0:
			hits.hit("slice_both_empty")
		case slices.Equal(rapidRRItemKeys(baseS), rapidRRItemKeys(targetS)):
			hits.hit("slice_target_equals_base")
		case slices.Equal(rapidRRItemKeys(baseS), rapidRRItemKeys(freshS)):
			hits.hit("slice_fresh_equals_base")
		default:
			hits.hit("slice_general")
		}
	}
	a0 := rapidRRItem{OnceID: "a", Text: "a", Tags: []string{"t0"}}
	a1 := rapidRRItem{OnceID: "b", Text: "b"}
	a2 := rapidRRItem{OnceID: "c", Text: "c", Tags: []string{"t2"}}
	a3 := rapidRRItem{OnceID: "d", Text: "d"}
	// Deterministic witnesses.
	checkSlice(t, nil, nil, nil)
	checkSlice(t, nil, nil, []rapidRRItem{a0})
	checkSlice(t, []rapidRRItem{a0}, []rapidRRItem{a0}, []rapidRRItem{a1})
	checkSlice(t, []rapidRRItem{a0}, []rapidRRItem{a1}, []rapidRRItem{a0})
	checkSlice(t, []rapidRRItem{a0, a1}, []rapidRRItem{a1}, []rapidRRItem{a0, a1, a2})
	checkSlice(t, []rapidRRItem{a0, a1}, []rapidRRItem{a1, a2}, []rapidRRItem{a1, a3})
	checkSlice(t, []rapidRRItem{a0}, []rapidRRItem{a0, a0}, []rapidRRItem{a0})
	checkSlice(t, []rapidRRItem{a0}, nil, []rapidRRItem{a0})
	checkSlice(t, []rapidRRItem{a0, a1}, []rapidRRItem{a2}, []rapidRRItem{a1})
	checkSlice(t, []rapidRRItem{a0, a1}, []rapidRRItem{a1}, []rapidRRItem{a0})

	rapid.Check(t, func(rt *rapid.T) {
		mk := func(name string) []rapidRRItem {
			n := rapid.IntRange(0, 4).Draw(rt, name+"N")
			out := make([]rapidRRItem, 0, n)
			for i := range n {
				choice := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("%sC%d", name, i))
				it := rapidRRItem{Text: fmt.Sprintf("t%d", choice)}
				if choice < 3 {
					it.OnceID = fmt.Sprintf("id%d", choice)
				}
				if rapid.Bool().Draw(rt, fmt.Sprintf("%sTags%d", name, i)) {
					it.Tags = []string{fmt.Sprintf("tag%d", choice)}
				}
				out = append(out, it)
			}
			return out
		}
		checkSlice(rt, mk("base"), mk("target"), mk("fresh"))
	})
	hits.require(t, "clone_state_deep", "clone_conversation", "clone_head_scoped", "copy_conversation", "copy_head",
		"state_equality", "slice_nonempty", "slice_empty", "slice_both_empty", "slice_target_equals_base",
		"slice_fresh_equals_base", "slice_general")
}

// rapidRRItem is a comparable-by-JSON item with a reference field used to
// prove deep-copy independence.
type rapidRRItem struct {
	OnceID string   `json:"once_id,omitempty"`
	Text   string   `json:"text"`
	Tags   []string `json:"tags,omitempty"`
}

func rapidRRCloneItem(v rapidRRItem) rapidRRItem {
	return rapidRRItem{OnceID: v.OnceID, Text: v.Text, Tags: slices.Clone(v.Tags)}
}

func rapidRRCloneItems(in []rapidRRItem) []rapidRRItem {
	if in == nil {
		return nil
	}
	out := make([]rapidRRItem, len(in))
	for i := range in {
		out[i] = rapidRRCloneItem(in[i])
	}
	return out
}

func rapidRRItemKeys(in []rapidRRItem) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = string(canonicalMust(v))
	}
	return out
}

func rapidRRCloneTimeMap(in map[string]map[string]time.Time) map[string]map[string]time.Time {
	if in == nil {
		return nil
	}
	out := make(map[string]map[string]time.Time, len(in))
	for k, v := range in {
		out[k] = maps.Clone(v)
	}
	return out
}

type rapidRRLocker struct{ try bool }

func (l *rapidRRLocker) TryLock() bool { return l.try }
func (l *rapidRRLocker) Unlock()       {}

// TestRapidRetrySchedulePaths covers the synchronous policy gates of Retry.Schedule
// and the background retry loop's completion paths without any sleeps.
func TestRapidRetrySchedulePaths(t *testing.T) {
	ctx := context.Background()
	noStart := func(t *testing.T, started chan struct{}) {
		t.Helper()
		select {
		case <-started:
			t.Fatal("retry started when the policy should have declined")
		default:
		}
	}
	// Non-retryable errors and missing prerequisites decline synchronously.
	for _, tc := range []struct {
		name    string
		err     error
		bound   *db.ManagerWriterLease
		current *db.ManagerWriterLease
		pending context.Context
		run     context.Context
	}{
		{"nil error", nil, nil, nil, nil, ctx},
		{"non-transient", errors.New("boom"), nil, nil, nil, ctx},
		{"lease lost without bound", db.ErrWriterLeaseLost, nil, &db.ManagerWriterLease{Holder: "h", Token: "t"}, nil, ctx},
		{"lease lost rebound", db.ErrWriterLeaseLost, &db.ManagerWriterLease{Holder: "h", Token: "t1"}, &db.ManagerWriterLease{Holder: "h", Token: "t2"}, nil, ctx},
		{"run canceled", context.DeadlineExceeded, nil, nil, nil, func() context.Context {
			c, cancel := context.WithCancel(ctx)
			cancel()
			return c
		}()},
		{"already pending", context.DeadlineExceeded, nil, nil, ctx, ctx},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r Retry
			r.pending = tc.pending
			started := make(chan struct{}, 1)
			r.Schedule(tc.run, tc.bound, tc.err, time.Millisecond, &rapidRRLocker{try: true},
				func() *db.ManagerWriterLease { return tc.current },
				func() bool { return true },
				func() { started <- struct{}{} },
				func() {},
				func(context.Context) error { t.Error("write called"); return nil })
			noStart(t, started)
		})
	}
	// Best-effort transient failure runs once and completes.
	t.Run("transient write succeeds", func(t *testing.T) {
		var r Retry
		started := make(chan struct{}, 1)
		done := make(chan struct{})
		writes := 0
		r.Schedule(ctx, nil, context.DeadlineExceeded, time.Millisecond, &rapidRRLocker{try: true},
			func() *db.ManagerWriterLease { return nil },
			func() bool { return true },
			func() { started <- struct{}{} },
			func() { close(done) },
			func(context.Context) error { writes++; return nil })
		<-started
		<-done
		if writes != 1 {
			t.Fatalf("writes = %d, want 1", writes)
		}
		if r.pending == nil {
			t.Fatal("pending context missing")
		}
		r.Clear()
		if r.pending != nil {
			t.Fatal("Clear did not drop pending retry")
		}
	})
	// A retry whose state is no longer loaded exits without writing.
	t.Run("unloaded state skips write", func(t *testing.T) {
		var r Retry
		started := make(chan struct{}, 1)
		done := make(chan struct{})
		writes := 0
		r.Schedule(ctx, nil, context.DeadlineExceeded, time.Millisecond, &rapidRRLocker{try: true},
			func() *db.ManagerWriterLease { return nil },
			func() bool { return false },
			func() { started <- struct{}{} },
			func() { close(done) },
			func(context.Context) error { writes++; return nil })
		<-started
		<-done
		if writes != 0 {
			t.Fatalf("writes = %d, want 0", writes)
		}
	})
	// Lock contention waits for cancellation and exits without writing.
	t.Run("locked owner exits on cancel", func(t *testing.T) {
		var r Retry
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		started := make(chan struct{}, 1)
		done := make(chan struct{})
		writes := 0
		r.Schedule(run, nil, context.DeadlineExceeded, time.Millisecond, &rapidRRLocker{try: false},
			func() *db.ManagerWriterLease { return nil },
			func() bool { return true },
			func() { started <- struct{}{} },
			func() { close(done) },
			func(context.Context) error { writes++; return nil })
		<-started
		cancel()
		<-done
		if writes != 0 {
			t.Fatalf("writes = %d, want 0", writes)
		}
	})
	// A lease-bound retry with a reclaimed lease writes and completes.
	t.Run("lease-bound retry succeeds", func(t *testing.T) {
		var r Retry
		lease := &db.ManagerWriterLease{Holder: "h", Token: "t", Epoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
		started := make(chan struct{}, 1)
		done := make(chan struct{})
		writes := 0
		r.Schedule(ctx, lease, db.ErrWriterLeaseLost, time.Millisecond, &rapidRRLocker{try: true},
			func() *db.ManagerWriterLease { return lease },
			func() bool { return true },
			func() { started <- struct{}{} },
			func() { close(done) },
			func(context.Context) error { writes++; return nil })
		<-started
		<-done
		if writes != 1 {
			t.Fatalf("writes = %d, want 1", writes)
		}
	})
	// A lease lost during the write binds the retry to that lease and tries again.
	t.Run("lease lost during write rebinds", func(t *testing.T) {
		var r Retry
		lease := &db.ManagerWriterLease{Holder: "h", Token: "t", Epoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
		started := make(chan struct{}, 1)
		done := make(chan struct{})
		writes := 0
		r.Schedule(ctx, nil, context.DeadlineExceeded, time.Millisecond, &rapidRRLocker{try: true},
			func() *db.ManagerWriterLease { return lease },
			func() bool { return true },
			func() { started <- struct{}{} },
			func() { close(done) },
			func(context.Context) error {
				writes++
				if writes == 1 {
					return db.ErrWriterLeaseLost
				}
				return nil
			})
		<-started
		<-done
		if writes != 2 {
			t.Fatalf("writes = %d, want 2", writes)
		}
	})
	// A lease lost during the write with a rebound lease stops without another attempt.
	t.Run("lease rebound during write stops", func(t *testing.T) {
		var r Retry
		lease := &db.ManagerWriterLease{Holder: "h", Token: "t", Epoch: 1, ExpiresAt: time.Now().Add(time.Hour)}
		other := &db.ManagerWriterLease{Holder: "h", Token: "other", Epoch: 2, ExpiresAt: time.Now().Add(time.Hour)}
		started := make(chan struct{}, 1)
		done := make(chan struct{})
		writes, currentCalls := 0, 0
		r.Schedule(ctx, nil, context.DeadlineExceeded, time.Millisecond, &rapidRRLocker{try: true},
			func() *db.ManagerWriterLease {
				currentCalls++
				if currentCalls == 1 {
					return lease
				}
				return other
			},
			func() bool { return true },
			func() { started <- struct{}{} },
			func() { close(done) },
			func(context.Context) error { writes++; return db.ErrWriterLeaseLost })
		<-started
		<-done
		if writes != 1 {
			t.Fatalf("writes = %d, want 1", writes)
		}
	})
	// sameLease requires non-nil equal holder, token and epoch.
	a := &db.ManagerWriterLease{Holder: "h", Token: "t", Epoch: 1}
	if sameLease(nil, a) || sameLease(a, nil) || !sameLease(a, &db.ManagerWriterLease{Holder: "h", Token: "t", Epoch: 1}) {
		t.Fatal("sameLease basic identity failed")
	}
	for _, b := range []*db.ManagerWriterLease{
		{Holder: "x", Token: "t", Epoch: 1}, {Holder: "h", Token: "x", Epoch: 1}, {Holder: "h", Token: "t", Epoch: 2},
	} {
		if sameLease(a, b) {
			t.Fatalf("sameLease(%+v, %+v) = true", a, b)
		}
	}
}

// TestRapidFlushFinalAttemptCommitRegression covers the off-by-one in
// flushLocked and flushScopedLocked: a compare-and-set that commits on the
// final allowed attempt (attempt 16 of 16) must update the store and cached
// rows and return nil, while conflicts on every attempt must return
// ErrConflict without mutating the store or cached rows.
func TestRapidFlushFinalAttemptCommitRegression(t *testing.T) {
	ctx := context.Background()
	initial := rapidRRDoc{
		Pending: map[string]testMsg{"p0": {OnceID: "p0", Text: "pending"}},
		Queue:   map[string][]testMsg{"c0": {{OnceID: "a0", Text: "base"}}},
	}
	headKey := rapidRRHeadKey
	convKey := headKey + rowInfix + "c0"

	t.Run("flushLocked/commit_on_final_attempt", func(t *testing.T) {
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		live.Queue["c0"] = append(live.Queue["c0"], testMsg{OnceID: "final", Text: "committed on attempt 16"})
		want := canonical(rapidRRSection(&live, "c0"))
		calls := 0
		st.single = func(string, int64, any) (bool, int64, bool, error) {
			calls++
			if calls <= attempts-1 {
				return true, 0, false, nil
			}
			return false, 0, false, nil
		}
		err := book.Flush(ctx, "c0", func() (json.RawMessage, bool) {
			return rapidRRSection(&live, "c0"), true
		})
		if err != nil {
			t.Fatalf("Flush committed on the final attempt: err = %v, want nil", err)
		}
		if calls != attempts {
			t.Fatalf("compare attempts = %d, want %d", calls, attempts)
		}
		st.mu.Lock()
		raw := slices.Clone(st.entries[convKey].raw)
		storeRev := st.entries[convKey].rev
		st.mu.Unlock()
		if string(canonical(raw)) != string(want) {
			t.Fatalf("final attempt did not commit: row = %s, want %s", canonical(raw), want)
		}
		book.mu.Lock()
		cached, cachedOK := book.rows[convKey]
		book.mu.Unlock()
		if !cachedOK {
			t.Fatal("final attempt did not cache the committed conversation row")
		}
		if !cached.matches(want) {
			t.Fatalf("cached conversation row hash does not match the committed value %s", want)
		}
		if cached.rev != storeRev {
			t.Fatalf("cached conversation row rev = %d, want committed rev %d", cached.rev, storeRev)
		}
	})

	t.Run("flushLocked/exhausted_conflicts", func(t *testing.T) {
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		live.Queue["c0"] = append(live.Queue["c0"], testMsg{OnceID: "conflict", Text: "never"})
		beforeStore := rapidRRStoreSnapshot(st)
		book.mu.Lock()
		beforeCached := book.rows[convKey]
		book.mu.Unlock()
		calls := 0
		st.single = func(string, int64, any) (bool, int64, bool, error) {
			calls++
			return true, 0, false, nil
		}
		err := book.Flush(ctx, "c0", func() (json.RawMessage, bool) {
			return rapidRRSection(&live, "c0"), true
		})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("exhausted Flush error = %v, want ErrConflict", err)
		}
		if calls != attempts {
			t.Fatalf("compare attempts = %d, want %d", calls, attempts)
		}
		if string(canonicalMust(rapidRRStoreSnapshot(st))) != string(canonicalMust(beforeStore)) {
			t.Fatal("exhausted Flush mutated store")
		}
		book.mu.Lock()
		cached, cachedOK := book.rows[convKey]
		book.mu.Unlock()
		if !cachedOK || cached != beforeCached {
			t.Fatalf("exhausted Flush mutated cached row: cached=%+v ok=%v before=%+v", cached, cachedOK, beforeCached)
		}
	})

	t.Run("flushScopedLocked/commit_on_final_attempt", func(t *testing.T) {
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		live.Pending["p1"] = testMsg{OnceID: "p1", Text: "head final"}
		live.Queue["c0"] = append(live.Queue["c0"], testMsg{OnceID: "final", Text: "scoped final"})
		wantHead := canonical(rapidRRHead(&live))
		wantConv := canonical(rapidRRSection(&live, "c0"))
		multiCalls := 0
		st.multi = func(expected map[string]int64, values map[string]any) (bool, map[string]int64, bool, error) {
			multiCalls++
			if multiCalls <= attempts-1 {
				return true, nil, false, nil
			}
			return false, nil, false, nil
		}
		err := book.flushScopedLocked(ctx, headKey, convKey, nil, func() (json.RawMessage, json.RawMessage, bool) {
			return rapidRRHead(&live), rapidRRSection(&live, "c0"), true
		})
		if err != nil {
			t.Fatalf("flushScopedLocked committed on the final attempt: err = %v, want nil", err)
		}
		if multiCalls != attempts {
			t.Fatalf("multi compare attempts = %d, want %d", multiCalls, attempts)
		}
		st.mu.Lock()
		rawHead := slices.Clone(st.entries[headKey].raw)
		rawConv := slices.Clone(st.entries[convKey].raw)
		headStoreRev := st.entries[headKey].rev
		convStoreRev := st.entries[convKey].rev
		st.mu.Unlock()
		if string(canonical(rawHead)) != string(wantHead) || string(canonical(rawConv)) != string(wantConv) {
			t.Fatalf("final attempt did not commit both rows: head=%s conv=%s", canonical(rawHead), canonical(rawConv))
		}
		book.mu.Lock()
		cachedHead, cachedHeadOK := book.rows[headKey]
		cachedConv, cachedConvOK := book.rows[convKey]
		book.mu.Unlock()
		if !cachedHeadOK || !cachedConvOK {
			t.Fatalf("final attempt did not cache both rows: head=%v conv=%v", cachedHeadOK, cachedConvOK)
		}
		if !cachedHead.matches(wantHead) || !cachedConv.matches(wantConv) {
			t.Fatal("cached scoped rows do not match the committed values")
		}
		if cachedHead.rev != headStoreRev || cachedConv.rev != convStoreRev {
			t.Fatalf("cached scoped revs = %d/%d, want committed %d/%d", cachedHead.rev, cachedConv.rev, headStoreRev, convStoreRev)
		}
	})

	t.Run("flushScopedLocked/exhausted_conflicts", func(t *testing.T) {
		st := newRapidRRStore()
		book, live := rapidRROpenReady(t, st, initial)
		live.Pending["p1"] = testMsg{OnceID: "p1", Text: "head conflict"}
		live.Queue["c0"] = append(live.Queue["c0"], testMsg{OnceID: "conflict", Text: "never"})
		beforeStore := rapidRRStoreSnapshot(st)
		book.mu.Lock()
		beforeHead := book.rows[headKey]
		beforeConv := book.rows[convKey]
		book.mu.Unlock()
		multiCalls := 0
		st.multi = func(map[string]int64, map[string]any) (bool, map[string]int64, bool, error) {
			multiCalls++
			return true, nil, false, nil
		}
		err := book.flushScopedLocked(ctx, headKey, convKey, nil, func() (json.RawMessage, json.RawMessage, bool) {
			return rapidRRHead(&live), rapidRRSection(&live, "c0"), true
		})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("exhausted flushScopedLocked error = %v, want ErrConflict", err)
		}
		if multiCalls != attempts {
			t.Fatalf("multi compare attempts = %d, want %d", multiCalls, attempts)
		}
		if string(canonicalMust(rapidRRStoreSnapshot(st))) != string(canonicalMust(beforeStore)) {
			t.Fatal("exhausted flushScopedLocked mutated store")
		}
		book.mu.Lock()
		cachedHead, cachedHeadOK := book.rows[headKey]
		cachedConv, cachedConvOK := book.rows[convKey]
		book.mu.Unlock()
		if !cachedHeadOK || !cachedConvOK || cachedHead != beforeHead || cachedConv != beforeConv {
			t.Fatalf("exhausted flushScopedLocked mutated cached rows: head=%+v/%v conv=%+v/%v",
				cachedHead, cachedHeadOK, cachedConv, cachedConvOK)
		}
	})
}
