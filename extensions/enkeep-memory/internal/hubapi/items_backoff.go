package hubapi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	itemsBackoffFile = "session-read-refusals.json"
	ownershipRetry   = 24 * time.Hour
)

// ItemsOrigin identifies the source without activity times or revisions, which
// can advance while the address still belongs to the same conversation.
type ItemsOrigin struct {
	Manager          string `json:"manager,omitempty"`
	ExecutionMachine string `json:"execution_machine_id,omitempty"`
	SourceKind       string `json:"source_kind,omitempty"`
	Runtime          string `json:"runtime,omitempty"`
}

type itemsOriginKey struct{}

// WithItemsOrigin adds the listed source for the HTTP client's refusal check.
func WithItemsOrigin(ctx context.Context, origin ItemsOrigin) context.Context {
	return context.WithValue(ctx, itemsOriginKey{}, origin)
}

// changed ignores fields a historical or remembered row does not report.
func (from ItemsOrigin) changed(to ItemsOrigin) bool {
	return to.Manager != "" && from.Manager != to.Manager ||
		to.ExecutionMachine != "" && from.ExecutionMachine != to.ExecutionMachine ||
		to.SourceKind != "" && from.SourceKind != to.SourceKind ||
		to.Runtime != "" && from.Runtime != to.Runtime
}

// ErrItemsDeferred is a known ownership refusal whose retry window is open.
var ErrItemsDeferred = errors.New("session items read deferred")

func HasItemsBackoff(h Hub) bool {
	client, ok := h.(*HTTP)
	return ok && client.ItemsBackoff != nil
}

// ItemsRetry tells a cache to revalidate an address after a refusal. While the
// backoff applies, the error defers both cached and fresh reads.
func ItemsRetry(h Hub, machine, session string, origin ItemsOrigin) (bool, error) {
	if client, ok := h.(*HTTP); ok {
		r, err := client.ItemsBackoff.check(machine+"/"+session, origin)
		return r.Reason != "", err
	}
	return false, nil
}

type deferredItems struct{ reason string }

func (e deferredItems) Error() string { return ErrItemsDeferred.Error() + ": " + e.reason }
func (e deferredItems) Unwrap() error { return ErrItemsDeferred }

type itemsRefusal struct {
	Origin  ItemsOrigin `json:"origin"`
	Reason  string      `json:"reason"`
	RetryAt time.Time   `json:"retry_at"`
}

// ItemsBackoff shares deterministic ownership refusals across readers and
// process restarts. It carries only source metadata and a retry deadline.
type ItemsBackoff struct {
	mu       sync.Mutex
	refusals map[string]itemsRefusal
	path     string
	now      func() time.Time
	logf     func(string, ...any)
}

func OpenItemsBackoff(dir string, logf func(string, ...any)) *ItemsBackoff {
	b := &ItemsBackoff{now: time.Now, logf: logf}
	if dir != "" {
		b.path = filepath.Join(dir, itemsBackoffFile)
		raw, err := os.ReadFile(b.path)
		if err == nil {
			err = json.Unmarshal(raw, &b.refusals)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			b.refusals = nil
			if logf != nil {
				logf("session read backoff could not be loaded")
			}
		}
	}
	if b.refusals == nil {
		b.refusals = make(map[string]itemsRefusal)
	}
	return b
}

func (b *ItemsBackoff) check(ref string, origin ItemsOrigin) (itemsRefusal, error) {
	if b == nil {
		return itemsRefusal{}, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.refusals[ref]
	if b.now().Before(r.RetryAt) && !r.Origin.changed(origin) {
		return r, deferredItems{r.Reason}
	}
	return r, nil
}

func (b *ItemsBackoff) record(ref string, origin ItemsOrigin, before itemsRefusal, err error) error {
	if b == nil {
		return err
	}
	reason, _ := ItemsFailure(err)
	if err != nil && !IsItemsOwnershipRefusal(reason) {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	prev, existed := b.refusals[ref]
	if err == nil {
		if existed && prev == before {
			delete(b.refusals, ref)
			b.save()
		}
		return nil
	}
	now := b.now()
	if existed && prev != before {
		// Another request recorded a refusal while this one was in flight.
		return deferredItems{prev.Reason}
	}
	for key, r := range b.refusals {
		if !now.Before(r.RetryAt) {
			delete(b.refusals, key)
		}
	}
	b.refusals[ref] = itemsRefusal{Origin: origin, Reason: reason, RetryAt: now.Add(ownershipRetry)}
	b.save()
	return err
}

func (b *ItemsBackoff) save() {
	if b.path != "" {
		if err := store.WriteJSONAtomic(b.path, b.refusals); err != nil && b.logf != nil {
			b.logf("session read backoff could not be saved")
		}
	}
}
