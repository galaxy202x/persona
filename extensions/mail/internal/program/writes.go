package program

import (
	"errors"
	"strings"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
)

// ErrActionConflict reports that an actions.do request_id was reused with a
// different action name or different canonicalized parameters.
var ErrActionConflict = errors.New("actions.do: request_id already used with a different action or arguments")

// ActionConflictError carries the wire conflict code for mismatched request_id reuse.
type ActionConflictError struct{}

func (*ActionConflictError) Error() string { return ErrActionConflict.Error() }
func (*ActionConflictError) Unwrap() error { return ErrActionConflict }
func (*ActionConflictError) Code() string  { return "conflict" }

type writeEntry[T any] struct {
	action      string
	fingerprint string
	run         func() (T, error)
}

type finishedWrite[T any] struct {
	id    string
	entry *writeEntry[T]
}

// The host owns approval and the durable sent ledger. During a single
// session, concurrent deliveries of a request share even an unknown outcome.
// Each request_id is bound to its action name and canonicalized parameter
// fingerprint; reusing a request_id with a different action or parameters
// fails with ActionConflictError instead of silently replaying the old result.
// Keep the last 256 finished requests, as in the connector protocol server.
type writes[T any] struct {
	mu       sync.Mutex
	requests map[string]*writeEntry[T]
	finished []finishedWrite[T]
}

func (w *writes[T]) do(id, action, fingerprint string, run func() (T, error)) (T, error) {
	if strings.TrimSpace(id) == "" {
		var empty T
		return empty, ext.Unsupported("request_id required")
	}
	w.mu.Lock()
	if w.requests == nil {
		w.requests = make(map[string]*writeEntry[T])
	}
	entry := w.requests[id]
	if entry != nil {
		if entry.action != action || entry.fingerprint != fingerprint {
			w.mu.Unlock()
			var empty T
			return empty, &ActionConflictError{}
		}
		f := entry.run
		w.mu.Unlock()
		return f()
	}
	entry = &writeEntry[T]{action: action, fingerprint: fingerprint}
	entry.run = sync.OnceValues(func() (T, error) {
		completed := false
		defer func() {
			if completed {
				return
			}
			w.mu.Lock()
			if w.requests[id] == entry {
				delete(w.requests, id)
			}
			w.mu.Unlock()
		}()
		result, err := run()
		completed = true
		w.mu.Lock()
		defer w.mu.Unlock()
		w.finished = append(w.finished, finishedWrite[T]{id: id, entry: entry})
		if len(w.finished) > 256 {
			oldest := w.finished[0]
			w.finished[0] = finishedWrite[T]{}
			w.finished = w.finished[1:]
			if w.requests[oldest.id] == oldest.entry {
				delete(w.requests, oldest.id)
			}
			if cap(w.finished) > 512 && len(w.finished) <= 256 {
				w.finished = append([]finishedWrite[T](nil), w.finished...)
			}
		}
		return result, err
	})
	w.requests[id] = entry
	f := entry.run
	w.mu.Unlock()
	return f()
}
