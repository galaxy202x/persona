package tuisubmit

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/screen"
)

// CompactWait bounds a local command, including submission and upstream retries.
const CompactWait = 15 * time.Minute

var (
	errCompactTimeout = errors.New("compaction timed out")
	errCompactRetired = errors.New("the terminal closed after compaction timed out")
)

type compactAttemptKey struct{}
type preserveDraftKey struct{}

type compactWait struct {
	entered atomic.Pointer[time.Time]
	ready   chan struct{}
	command bool // only the serial translator reads or writes this
}

// Arm on the first Enter, before tmux can synchronously produce a row.
// A retry of the same key must not advance the lower bound.
func (w *compactWait) arm() {
	now := time.Now()
	w.entered.CompareAndSwap(nil, &now)
}

func (w *compactWait) accepts(stamp string) bool {
	start := w.entered.Load()
	if start == nil {
		return false
	}
	// Claude writes millisecond timestamps. A fast boundary can share the
	// Enter millisecond. Older rows without a clock still need that Enter.
	at, err := time.Parse(time.RFC3339Nano, stamp)
	return err != nil || !at.Before(*start) || at.Equal(start.Truncate(time.Millisecond))
}

// Only the observer of this generation may release it.
func (t *Translator) finishCompact(w *compactWait) bool {
	if !t.compact.CompareAndSwap(w, nil) {
		return false
	}
	close(w.ready)
	return true
}

// WithCompactRecovery retires an unsafe pane so the journal can replay
// untyped owner inputs on a fresh process.
func (s *Submitter) WithCompactRecovery(pane Pane, target string, read screenReader, retire context.CancelFunc) *Submitter {
	s.expire = func(ctx context.Context) {
		if !resumeAfterCompact(ctx, pane, target, read) {
			s.retiring = true
			retire()
		}
	}
	return s
}

// Keep the serial writer behind the command even when the box cleared.
// Register before typing so a fast boundary cannot race the confirmation.
// An untracked maintenance command never owns the messages behind it.
func (s *Submitter) compact(ctx context.Context, text string, inputs <-chan []byte, queued *[][]byte) error {
	w := &compactWait{ready: make(chan struct{})}
	s.tr.compact.Store(w)
	defer s.tr.compact.CompareAndSwap(w, nil)
	wait, cancel := context.WithTimeout(ctx, CompactWait)
	defer cancel()
	err := s.typeText(context.WithValue(wait, compactAttemptKey{}, w), text)
	if err != nil && !errors.Is(err, errMismatch) && !errors.Is(err, errUnreadable) && wait.Err() == nil {
		if !s.tr.compact.CompareAndSwap(w, nil) && w.entered.Load() != nil {
			return nil // a boundary after Enter beat the screen confirmation
		}
		s.preserveDraft = true
		return s.compactFailed(ctx, err)
	}
	// A custom typer may provide confirmation without driving bridge.Enter.
	w.arm()
	for {
		select {
		case <-w.ready:
			return nil // the translator reports the actual outcome
		case <-wait.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !s.tr.compact.CompareAndSwap(w, nil) {
				return nil
			}
			if err := s.compactFailed(ctx, errCompactTimeout); err != nil {
				return err
			}
			if s.expire != nil {
				s.expire(ctx)
			}
			return nil
		case line, ok := <-inputs:
			if !ok {
				inputs = nil
				continue
			}
			*queued = append(*queued, line)
		}
	}
}

func (s *Submitter) compactFailed(ctx context.Context, err error) error {
	if ctx.Err() != nil || s.undelivered == nil {
		return err
	}
	s.undelivered(err, 1)
	return nil
}

var compactSpinner = lazyre.New(`(?mi)^\s*[·✢✳✶✻✽*]\s+compacting[^\n]*…`)

// resumeAfterCompact interrupts only a visible compaction spinner. Never
// type into a pane still running the command or holding another draft.
func resumeAfterCompact(ctx context.Context, pane Pane, target string, read screenReader) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	interrupted := false
	for {
		plain, ansi, err := read(ctx)
		if err != nil {
			return false
		}
		if !screen.ClaudeSpinnerRunning.MatchString(plain) {
			code, in := screen.CheckClaude(ansi)
			return code == "" && in.Box
		}
		if !interrupted {
			if !compactSpinner.MatchString(plain) || pane.Keys(ctx, target, "escape") != nil {
				return false
			}
			interrupted = true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(250 * time.Millisecond):
		}
	}
}
