package agents

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"
)

// KV is the hub's settings store (one JSON value per key); nil keeps the outbox in memory only.
type KV interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

const outboxKey = "agents.outbox"
const outboxMax = 500

// Outbox states.
const (
	OutSending = "sending" // handed to the source, no answer yet (a retry reuses the clientId)
	OutSent    = "sent"    // the source accepted it
	OutFailed  = "failed"  // the source refused or was unreachable; retrying with the same clientId is safe
	OutDeleted = "deleted"
)

// OutboxEntry is the audit row of one send: what went where, from whom, and how it ended. Only a preview of the
// text is kept.
type OutboxEntry struct {
	ClientID   string    `json:"clientId"`
	SessionID  string    `json:"sessionId"`
	Preview    string    `json:"preview"`
	Length     int       `json:"length"`
	TextSHA256 string    `json:"textSha256,omitempty"` // exact payload fingerprint, never the text itself
	Origin     string    `json:"origin,omitempty"`     // app, assistant, …
	Status     string    `json:"status"`
	Error      string    `json:"error,omitempty"`
	Attempts   int       `json:"attempts"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

type outbox struct {
	mu     sync.Mutex
	kv     KV
	rows   map[string]*OutboxEntry
	loaded bool
}

// load reads the stored rows once. A failed read leaves the outbox unread, so the next look reads again and put
// writes nothing: what it would write then (only the rows since) would replace the stored ones.
func (o *outbox) load(ctx context.Context) error {
	if o.loaded {
		return nil
	}
	if o.rows == nil {
		o.rows = map[string]*OutboxEntry{}
	}
	if o.kv == nil {
		o.loaded = true
		return nil
	}
	var list []*OutboxEntry
	ok, err := o.kv.Setting(ctx, outboxKey, &list)
	if err != nil {
		return err
	}
	if ok {
		for _, e := range list {
			o.rows[e.ClientID] = e
		}
	}
	o.loaded = true
	return nil
}

func (o *outbox) get(ctx context.Context, clientID string) (OutboxEntry, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	_ = o.load(ctx) // unread: nothing known of clientID (a retry goes to the source, which deduplicates it too)
	e, ok := o.rows[clientID]
	if !ok {
		return OutboxEntry{}, false
	}
	return *e, true
}

func (o *outbox) putLocked(ctx context.Context, e OutboxEntry) error {
	row := e
	o.rows[e.ClientID] = &row
	list := o.listLocked()
	if len(list) > outboxMax {
		for _, old := range list[outboxMax:] {
			delete(o.rows, old.ClientID)
		}
		list = list[:outboxMax]
	}
	if o.kv == nil {
		return nil
	}
	return o.kv.PutSetting(ctx, outboxKey, list)
}

func (o *outbox) put(ctx context.Context, e OutboxEntry) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.load(ctx); err != nil {
		return err
	}
	return o.putLocked(ctx, e)
}

// beginSend atomically checks session/payload conflicts and terminal duplicate state before recording a new send
// attempt. If the backing KV store cannot be read yet, it returns a synthetic attempt entry and the load error without
// mutating stored state.
func (o *outbox) beginSend(ctx context.Context, sessionID, clientID, text, sum, origin string, now time.Time) (entry OutboxEntry, duplicate bool, conflict error, persistErr error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	fallback := OutboxEntry{
		ClientID:   clientID,
		SessionID:  sessionID,
		Preview:    preview(text),
		Length:     TextLen(text),
		TextSHA256: sum,
		Origin:     origin,
		Status:     OutSending,
		Attempts:   1,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := o.load(ctx); err != nil {
		return fallback, false, nil, err
	}
	if cur, seen := o.rows[clientID]; seen {
		if cur.SessionID != sessionID {
			return OutboxEntry{}, false, fail(http.StatusConflict, "agents: clientId %s was used for another session", clientID), nil
		}
		if cur.TextSHA256 != "" && cur.TextSHA256 != sum {
			return OutboxEntry{}, false, fail(http.StatusConflict, "agents: clientId %s was used for a different payload", clientID), nil
		}
		if cur.Status == OutSent || cur.Status == OutDeleted {
			return *cur, true, nil, nil
		}
		e := *cur
		if e.TextSHA256 == "" {
			e.TextSHA256 = sum
		}
		e.Status, e.Error, e.UpdatedAt = OutSending, "", now
		e.Attempts++
		return e, false, nil, o.putLocked(ctx, e)
	}
	return fallback, false, nil, o.putLocked(ctx, fallback)
}

// finishSend atomically records the result of an in-flight send attempt without regressing terminal states (OutSent or
// OutDeleted), overwriting a newer attempt with an older attempt's failure, or decreasing Attempts.
func (o *outbox) finishSend(ctx context.Context, attempt OutboxEntry, sendErr error, now time.Time) (OutboxEntry, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	fallback := attempt
	fallback.UpdatedAt = now
	if sendErr != nil {
		fallback.Status, fallback.Error = OutFailed, sendErr.Error()
	} else {
		fallback.Status, fallback.Error = OutSent, ""
	}
	if err := o.load(ctx); err != nil {
		return fallback, err
	}
	cur, seen := o.rows[attempt.ClientID]
	if !seen {
		return fallback, o.putLocked(ctx, fallback)
	}
	if cur.SessionID != attempt.SessionID || (cur.TextSHA256 != "" && attempt.TextSHA256 != "" && cur.TextSHA256 != attempt.TextSHA256) {
		return *cur, nil
	}
	if cur.Status == OutDeleted || cur.Status == OutSent {
		return *cur, nil
	}
	if sendErr != nil {
		if attempt.Attempts < cur.Attempts {
			return *cur, nil
		}
		next := *cur
		next.Status, next.Error, next.UpdatedAt = OutFailed, sendErr.Error(), now
		if attempt.Attempts > next.Attempts {
			next.Attempts = attempt.Attempts
		}
		return next, o.putLocked(ctx, next)
	}
	next := *cur
	next.Status, next.Error, next.UpdatedAt = OutSent, "", now
	if attempt.Attempts > next.Attempts {
		next.Attempts = attempt.Attempts
	}
	return next, o.putLocked(ctx, next)
}

// markDeleted atomically marks clientID as OutDeleted for sessionID without losing attempt metadata.
func (o *outbox) markDeleted(ctx context.Context, sessionID, clientID string, now time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.load(ctx); err != nil {
		return err
	}
	cur, seen := o.rows[clientID]
	if !seen || (cur.SessionID != "" && cur.SessionID != sessionID) {
		return nil
	}
	next := *cur
	next.Status, next.Error, next.UpdatedAt = OutDeleted, "", now
	return o.putLocked(ctx, next)
}

// listLocked is newest first.
func (o *outbox) listLocked() []*OutboxEntry {
	list := make([]*OutboxEntry, 0, len(o.rows))
	for _, e := range o.rows {
		list = append(list, e)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.After(list[j].CreatedAt) })
	return list
}

func (o *outbox) list(ctx context.Context, sessionID string, limit int) []OutboxEntry {
	o.mu.Lock()
	defer o.mu.Unlock()
	_ = o.load(ctx)
	out := []OutboxEntry{}
	for _, e := range o.listLocked() {
		if sessionID == "" || e.SessionID == sessionID {
			out = append(out, *e)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out
}
