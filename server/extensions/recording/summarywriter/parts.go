package summarywriter

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"sync"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// partsKeptFor is how many recordings' answers are held at a time: the ones used last.
const partsKeptFor = 8

// keptParts holds the model's answers for the parts of a long recording, by what was asked, until the whole they are
// for is stored: a long meeting's minutes read up to 40 parts, a day's recap an answer for each hour. When a later part fails, or the store
// takes no writes, only what is missing is asked for again. An answer nothing could be read from is not held. It lives
// in memory: a new process asks again. The zero value is ready to use.
type keptParts struct {
	mu     sync.Mutex
	latest []kbdoc.DomainID // the one used last at the end
	parts  map[kbdoc.DomainID]map[[sha256.Size]byte][]byte
}

func (k *keptParts) get(id kbdoc.DomainID, asked [sha256.Size]byte) []byte {
	k.mu.Lock()
	defer k.mu.Unlock()
	if answer, ok := k.parts[id][asked]; ok {
		k.usedLocked(id)
		return answer
	}
	return nil
}

func (k *keptParts) usedLocked(id kbdoc.DomainID) {
	k.latest = append(slices.DeleteFunc(k.latest, func(other kbdoc.DomainID) bool { return other == id }), id)
}

// count is how many answers are held for recording id.
func (k *keptParts) count(id kbdoc.DomainID) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.parts[id])
}

func (k *keptParts) put(id kbdoc.DomainID, asked [sha256.Size]byte, answer []byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.parts[id] == nil {
		if k.parts == nil {
			k.parts = map[kbdoc.DomainID]map[[sha256.Size]byte][]byte{}
		}
		k.parts[id] = map[[sha256.Size]byte][]byte{}
	}
	k.parts[id][asked] = answer
	k.usedLocked(id)
	for len(k.latest) > partsKeptFor {
		delete(k.parts, k.latest[0])
		k.latest = k.latest[1:]
	}
}

// drop forgets the parts of recording id: the whole is stored.
func (k *keptParts) drop(id kbdoc.DomainID) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.dropLocked(id)
}

func (k *keptParts) dropLocked(id kbdoc.DomainID) {
	delete(k.parts, id)
	k.latest = slices.DeleteFunc(k.latest, func(other kbdoc.DomainID) bool { return other == id })
}

// only keeps the parts of recordings that are still there: those of a deleted one go.
func (k *keptParts) only(there []kbdoc.DomainID) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, id := range slices.Clone(k.latest) {
		if !slices.Contains(there, id) {
			k.dropLocked(id)
		}
	}
}

// keepOnly forgets what is held for recordings that are gone or whose text has expired; all are those listed now.
func (s *Service) keepOnly(all []dueItem) {
	there := make([]kbdoc.DomainID, 0, len(all))
	for _, d := range all {
		if !d.m.Trimmed() {
			there = append(there, d.id)
		}
	}
	s.parts.only(there)
	s.notesHeld.only(there)
	s.uploads.only(there)
	s.later.only(there)
}

// tryLater has recording id, as m, tried again after err (laterTries.put).
func (s *Service) tryLater(id kbdoc.DomainID, m *Meta, text string, made *madeMinutes, err error) {
	if errors.Is(err, errDayChanged) {
		s.parts.drop(id) // an answer about text that is gone
		return
	}
	s.later.put(id, m, text, made, err, s.clock(), s.parts.count(id))
}

func partKey(purpose, system, user string) [sha256.Size]byte {
	return sha256.Sum256([]byte(purpose + "\x00" + system + "\x00" + user))
}

// askPart has read take the model's answer for one part of recording id. An answer it could read before, to the same
// question, is not asked for again.
func (s *Service) askPart(ctx context.Context, id kbdoc.DomainID, purpose, system, user string, maxTokens int, read func(answer []byte) error) error {
	asked := partKey(purpose, system, user)
	if answer := s.parts.get(id, asked); answer != nil && read(answer) == nil {
		return nil
	}
	answer, err := s.completeJSON(ctx, purpose, system, user, maxTokens)
	if err != nil {
		return err
	}
	if err := read(answer); err != nil {
		return err
	}
	s.parts.put(id, asked, answer)
	return nil
}
