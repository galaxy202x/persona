package agy

import (
	"cmp"
	"container/list"
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Bounds for scraping quota/turn errors AGY renders only on screen (#26936).
const (
	ScreenErrorSettle = 5 * time.Second
	ScreenErrorGap    = 32
	ScreenErrorRows   = 40
	ScreenErrorFew    = 15
	ScreenErrorWrap   = 3
	ScreenErrorTries  = 3
	ScreenErrorsKept  = 8
	ScreenErrorConvs  = 256
)

// ScreenErrorStore is the bounded per-conversation screen-error cache
// implemented by transcriptindex.AgyScreenErrorBook and ScreenErrorBook.
type ScreenErrorStore interface {
	Due(cacheKey string, inputSeq, gap int) bool
	Record(cacheKey string, inputSeq int, readErr bool, found bool, step agytranscript.AgyStep, maxTries, maxKept, maxConvs int) bool
	Steps(cacheKey string) ([]agytranscript.AgyStep, int)
	TurnWithScreenErrors(cacheKey string, turn agytranscript.AgyTurnEvidence) (agytranscript.AgyTurnEvidence, int64)
}

// ParseScreenError strips ANSI styling and extracts an AGY screen-only error
// matching conversation within ScreenErrorGap of inputSeq.
func ParseScreenError(text, conversation string, inputSeq int) (index int, message string, ok bool) {
	return panebind.ParseAgyScreenErrorPlain(
		screen.Plain(strings.ReplaceAll(text, "\r\n", "\n")),
		conversation, inputSeq, ScreenErrorGap, ScreenErrorWrap,
	)
}

// ScreenErrorStep constructs a deterministic ERROR_MESSAGE step from a
// screen-scraped error.
func ScreenErrorStep(conversation string, index int, message string, inputAt time.Time) agytranscript.AgyStep {
	var step agytranscript.AgyStep
	step.SetIndex(&index).SetType("ERROR_MESSAGE").SetStatus("DONE").SetError(message).SetSeq(index + 1)
	if !inputAt.IsZero() {
		step.SetCreatedAt(inputAt.UTC().Format(time.RFC3339Nano))
	}
	step.SetKey(strconv.Itoa(step.Seq()) + "@" + agytranscript.Digest(conversation+"\nscreen error\n"+strconv.Itoa(index)))
	step.SetRendered(step.RenderedHash())
	return step
}

// ScreenErrorDue reports whether pane's silent turn is settled and eligible for
// a screen-error read.
func ScreenErrorDue(
	pane, conversation, status string,
	turn agytranscript.AgyTurnEvidence,
	complete bool,
	now time.Time,
	store ScreenErrorStore,
) bool {
	if pane == "" || !complete || (status != proto.StatusIdle && status != proto.StatusDone) ||
		!bgUUIDRe.MatchString(conversation) || turn.InputSeq() == 0 || turn.LastSeq() != turn.InputSeq() ||
		turn.TurnError() != "" || turn.InputAt().IsZero() || now.Sub(turn.InputAt()) < ScreenErrorSettle || store == nil {
		return false
	}
	return store.Due(conversation, turn.InputSeq(), ScreenErrorGap)
}

// ReadScreenError checks eligibility, reads the pane once (retrying with fewer
// rows on truncation), verifies the pane stayed bound to conversation, and
// records the outcome in store.
func ReadScreenError(
	pane, conversation, status string,
	turn agytranscript.AgyTurnEvidence,
	complete bool,
	now time.Time,
	store ScreenErrorStore,
	bound func() bool,
	readPane func(context.Context, string, int) (string, error),
	isTruncated func(error) bool,
) bool {
	if !ScreenErrorDue(pane, conversation, status, turn, complete, now, store) || bound == nil || !bound() || readPane == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	text, err := readPane(ctx, pane, ScreenErrorRows)
	if err != nil && isTruncated != nil && isTruncated(err) {
		text, err = readPane(ctx, pane, ScreenErrorFew)
	}
	if err == nil && !bound() {
		return false
	}
	var step agytranscript.AgyStep
	found := false
	if err == nil {
		if index, message, ok := ParseScreenError(text, conversation, turn.InputSeq()); ok {
			step, found = ScreenErrorStep(conversation, index, message, turn.InputAt()), true
		}
	}
	return store.Record(conversation, turn.InputSeq(), err != nil, found, step, ScreenErrorTries, ScreenErrorsKept, ScreenErrorConvs)
}

type screenErrorEntry struct {
	steps   []agytranscript.AgyStep
	version int
	input   int
	tries   int
	read    bool
}

type screenErrorLRUItem struct {
	key string
	val *screenErrorEntry
}

// ScreenErrorBook is an in-memory bounded LRU implementing ScreenErrorStore.
type ScreenErrorBook struct {
	mu    sync.Mutex
	cap   int
	order *list.List
	byKey map[string]*list.Element
}

func (b *ScreenErrorBook) initLocked(cap int) {
	if cap <= 0 {
		cap = 1
	}
	if b.order == nil {
		b.cap = cap
		b.order = list.New()
		b.byKey = make(map[string]*list.Element, cap)
	}
}

func (b *ScreenErrorBook) peekLocked(key string) (*screenErrorEntry, bool) {
	if b.byKey == nil {
		return nil, false
	}
	el, ok := b.byKey[key]
	if !ok {
		return nil, false
	}
	return el.Value.(*screenErrorLRUItem).val, true
}

func (b *ScreenErrorBook) getOrCreateLocked(key string, cap int) *screenErrorEntry {
	b.initLocked(cap)
	if el, ok := b.byKey[key]; ok {
		b.order.MoveToFront(el)
		return el.Value.(*screenErrorLRUItem).val
	}
	if b.order.Len() >= b.cap {
		if tail := b.order.Back(); tail != nil {
			b.order.Remove(tail)
			delete(b.byKey, tail.Value.(*screenErrorLRUItem).key)
		}
	}
	e := &screenErrorEntry{}
	b.byKey[key] = b.order.PushFront(&screenErrorLRUItem{key: key, val: e})
	return e
}

// Due reports whether cacheKey has not yet been read for inputSeq and has no recorded error for it.
func (b *ScreenErrorBook) Due(cacheKey string, inputSeq, gap int) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.peekLocked(cacheKey)
	if !ok {
		return true
	}
	if gap > 0 && slices.ContainsFunc(e.steps, func(s agytranscript.AgyStep) bool {
		return s.Seq() > inputSeq && uint64(s.Seq())-uint64(inputSeq) <= uint64(gap)
	}) {
		return false
	}
	return e.input != inputSeq || !e.read
}

// Record updates the screen-read outcome for cacheKey and returns true when a new error step was added.
func (b *ScreenErrorBook) Record(cacheKey string, inputSeq int, readErr bool, found bool, step agytranscript.AgyStep, maxTries, maxKept, maxConvs int) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.getOrCreateLocked(cacheKey, maxConvs)
	if e.input != inputSeq {
		e.input, e.tries, e.read = inputSeq, 0, false
	}
	if readErr {
		e.tries++
		e.read = e.tries >= maxTries
		return false
	}
	e.read = true
	if !found || maxKept <= 0 || slices.ContainsFunc(e.steps, func(s agytranscript.AgyStep) bool { return s.Seq() == step.Seq() }) {
		return false
	}
	e.steps = append(e.steps, step)
	slices.SortFunc(e.steps, func(a, c agytranscript.AgyStep) int { return cmp.Compare(a.Seq(), c.Seq()) })
	if len(e.steps) > maxKept {
		e.steps = slices.Delete(e.steps, 0, len(e.steps)-maxKept)
	}
	e.version++
	return true
}

// Steps returns a copy of recorded screen errors and the monotonic version for cacheKey.
func (b *ScreenErrorBook) Steps(cacheKey string) ([]agytranscript.AgyStep, int) {
	if b == nil {
		return nil, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.peekLocked(cacheKey)
	if !ok {
		return nil, 0
	}
	return slices.Clone(e.steps), e.version
}

// TurnWithScreenErrors merges recorded screen errors for cacheKey into turn.
func (b *ScreenErrorBook) TurnWithScreenErrors(cacheKey string, turn agytranscript.AgyTurnEvidence) (agytranscript.AgyTurnEvidence, int64) {
	errs, version := b.Steps(cacheKey)
	for _, e := range errs {
		turn = turn.WithScreenError(e)
	}
	return turn, int64(version)
}
