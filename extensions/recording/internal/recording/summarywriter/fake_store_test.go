package summarywriter_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// fakeDomain is one in-memory record.
type fakeDomain struct {
	rev   int64
	parts map[kbdoc.DocKind][]byte
	books map[kbdoc.BookName][]byte
}

// fakeStore is a deterministic, race-safe kbport.Store covering the subset the
// summarywriter exercises. It reproduces BaseRevision CAS and DeleteDocs.
type fakeStore struct {
	mu        sync.Mutex
	domains   map[kbdoc.DomainID]*fakeDomain
	listOrder []kbdoc.DomainID
	// commitCount counts Commit calls.
	commitCount int
	// aux holds the files beside a recording's documents (recap_notes.json), as the host's AuxRead and AuxWrite.
	aux map[string][]byte
	// refuse, when set, is asked before a commit is applied: its error is the store's answer.
	refuse func(kbdoc.Commit) error
	// calendar is what the knowledge base's calendar holds, calendarErr the answer instead of it.
	calendar      []kbport.CalendarEntry
	calendarErr   error
	calendarReads int
}

func (s *fakeStore) CalendarEntries(context.Context, time.Time, time.Time) ([]kbport.CalendarEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calendarReads++
	return s.calendar, s.calendarErr
}

func newFakeStore() *fakeStore {
	return &fakeStore{domains: map[kbdoc.DomainID]*fakeDomain{}}
}

var _ kbport.Store = (*fakeStore)(nil)

func auxSHA(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func (s *fakeStore) AuxRead(_ context.Context, id, file string) (bool, []byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.aux[id+"/"+file]
	if !ok {
		return false, nil, "", nil
	}
	return true, append([]byte(nil), data...), auxSHA(data), nil
}

func (s *fakeStore) AuxWrite(_ context.Context, id, file string, data []byte, expectedSHA string, createOnly bool) (string, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse != nil {
		if err := s.refuse(kbdoc.Commit{DomainID: kbdoc.DomainID(id)}); err != nil {
			return "", 0, err
		}
	}
	old, ok := s.aux[id+"/"+file]
	if createOnly && ok || !createOnly && (!ok || auxSHA(old) != expectedSHA) {
		return "", 0, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "expected_sha256", Message: "stale"}
	}
	if s.aux == nil {
		s.aux = map[string][]byte{}
	}
	s.aux[id+"/"+file] = append([]byte(nil), data...)
	return auxSHA(data), len(data), nil
}

// meetingToken is the number a save of meeting.json is based on: the sum of its parts' revisions, as the host's.
func meetingToken(raw []byte) (token int64) {
	var m struct {
		Revs map[string]int64 `json:"revs"`
	}
	_ = json.Unmarshal(raw, &m)
	for _, rev := range m.Revs {
		token += rev
	}
	return token
}

func (s *fakeStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	return s.CommitWithAux(ctx, c, nil)
}

func (s *fakeStore) CommitWithAux(_ context.Context, c kbdoc.Commit, aux []kbport.AuxChange) (kbdoc.CommitReceipt, error) {
	if err := kbdoc.ValidateCommit(c); err != nil {
		return kbdoc.CommitReceipt{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commitCount++
	if s.refuse != nil {
		if err := s.refuse(c); err != nil {
			return kbdoc.CommitReceipt{}, err
		}
	}
	d, exists := s.domains[c.DomainID]
	if !exists {
		if c.BaseRevision != 0 {
			return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision", Message: "missing"}
		}
		d = &fakeDomain{parts: map[kbdoc.DocKind][]byte{}, books: map[kbdoc.BookName][]byte{}}
		s.domains[c.DomainID] = d
		s.listOrder = append(s.listOrder, c.DomainID)
	} else if c.BaseRevision > 0 && d.rev != c.BaseRevision {
		return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision", Message: "stale"}
	}
	for _, p := range c.Docs {
		if p.Kind == kbdoc.DocMeeting && p.Revision != meetingToken(d.parts[p.Kind]) {
			return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "revision", Message: "stale"}
		}
	}
	for _, change := range aux {
		if s.aux == nil {
			s.aux = map[string][]byte{}
		}
		file := string(c.DomainID) + "/" + change.Kind + ".json"
		if change.Mode == kbport.AuxModeRemove {
			delete(s.aux, file)
		} else {
			s.aux[file] = append([]byte(nil), change.Bytes...)
		}
	}
	coreChanged := false
	for _, p := range c.Docs {
		if p.Kind == kbdoc.DocMeta || p.Kind == kbdoc.DocSegments {
			coreChanged = true
		}
		d.parts[p.Kind] = append([]byte(nil), p.Content...)
	}
	for _, k := range c.DeleteDocs {
		delete(d.parts, k)
	}
	for _, b := range c.ReplaceBooks {
		if d.books == nil {
			d.books = map[kbdoc.BookName][]byte{}
		}
		d.books[b.Book] = append([]byte(nil), b.Data...)
	}
	if coreChanged || !exists {
		d.rev++
	}
	return kbdoc.CommitReceipt{DomainID: c.DomainID, Revision: d.rev, Created: !exists}, nil
}

func (s *fakeStore) UpdateBook(ctx context.Context, id kbdoc.DomainID, p kbdoc.BookPatch) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domains[id]
	if !ok {
		return 0, &kbdoc.Error{Code: kbdoc.CodeNotFound}
	}
	d.books[p.Book] = append([]byte(nil), p.Data...)
	return 1, nil
}

func (s *fakeStore) PutAsset(ctx context.Context, id kbdoc.DomainID, a kbdoc.AssetPut) (kbdoc.AssetRef, error) {
	return kbdoc.AssetRef{ID: a.ID}, nil
}

func (s *fakeStore) GetAsset(ctx context.Context, id kbdoc.DomainID, assetID kbdoc.AssetID, offset, max int64) (kbdoc.AssetChunk, error) {
	return kbdoc.AssetChunk{}, &kbdoc.Error{Code: kbdoc.CodeNotFound}
}

func (s *fakeStore) ReadSnapshot(ctx context.Context, id kbdoc.DomainID, parts ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domains[id]
	if !ok {
		return kbdoc.Snapshot{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "domain_id"}
	}
	snap := kbdoc.Snapshot{DomainID: id, Revision: d.rev}
	want := map[kbdoc.DocKind]bool{}
	for _, k := range parts {
		want[k] = true
	}
	for k, v := range d.parts {
		if len(want) > 0 && !want[k] {
			continue
		}
		part := kbdoc.DocPart{Kind: k, Content: append([]byte(nil), v...)}
		if k == kbdoc.DocMeeting {
			part.Revision = meetingToken(v)
		}
		snap.Parts = append(snap.Parts, part)
	}
	return snap, nil
}

func (s *fakeStore) ReadPart(ctx context.Context, id kbdoc.DomainID, kind kbdoc.DocKind) (kbdoc.DocPart, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domains[id]
	if !ok {
		return kbdoc.DocPart{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "domain_id"}
	}
	v, ok := d.parts[kind]
	if !ok {
		return kbdoc.DocPart{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "kind"}
	}
	return kbdoc.DocPart{Kind: kind, Content: append([]byte(nil), v...)}, nil
}

func (s *fakeStore) ReadBook(ctx context.Context, id kbdoc.DomainID, book kbdoc.BookName) (kbdoc.BookPatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.domains[id]
	if !ok {
		return kbdoc.BookPatch{}, &kbdoc.Error{Code: kbdoc.CodeNotFound}
	}
	v, ok := d.books[book]
	if !ok {
		return kbdoc.BookPatch{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "book"}
	}
	return kbdoc.BookPatch{Book: book, Revision: 1, Data: append([]byte(nil), v...)}, nil
}

func (s *fakeStore) List(ctx context.Context, q kbdoc.ListQuery) (kbdoc.ListPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := append([]kbdoc.DomainID(nil), s.listOrder...)
	// Deterministic newest-first by record revision desc.
	for i := 0; i < len(ids); i++ {
		for j := i + 1; j < len(ids); j++ {
			if s.domains[ids[j]].rev > s.domains[ids[i]].rev {
				ids[i], ids[j] = ids[j], ids[i]
			}
		}
	}
	limit := q.Limit
	if limit <= 0 {
		limit = kbdoc.DefaultListLimit
	}
	page := kbdoc.ListPage{}
	for _, id := range ids {
		page.Items = append(page.Items, kbdoc.Snapshot{DomainID: id, Revision: s.domains[id].rev})
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.More = true
	}
	return page, nil
}

// --- inspection helpers ---

func (s *fakeStore) partBytes(id kbdoc.DomainID, kind kbdoc.DocKind) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.domains[id]
	if d == nil {
		return nil
	}
	return append([]byte(nil), d.parts[kind]...)
}

func (s *fakeStore) meta(id kbdoc.DomainID) map[string]any {
	raw := s.partBytes(id, kbdoc.DocMeta)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

func (s *fakeStore) revision(id kbdoc.DomainID) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.domains[id]; ok {
		return d.rev
	}
	return 0
}
