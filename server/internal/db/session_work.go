package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/proto"
)

// ---- agent work states (docs/assistant/agent-work.md) ----

// SessionWork is where one session stands in its work, about its latest turn (session_work).
type SessionWork struct {
	MachineID, SessionID string
	TurnAt               time.Time
	Work                 proto.WorkState
	WakeAt               *time.Time
	Retries, Wakes       int
	// RateLimitRetries counts consecutive continuations sent after rate limits on RateLimitLauncher.
	RateLimitRetries  int
	RateLimitLauncher string
	InteractionID     string
	UpdatedAt         time.Time
	// SettledTurnAt is the node turn timestamp (Session.UpdatedAt) bound when a
	// to-do is closed/cancelled. It is written only by the close path, so later
	// UserStopped/exit/recovery retirements cannot rewrite the close identity.
	// Manager-only JSON inside the existing work jsonb: no migration, no wire change.
	SettledTurnAt time.Time
	// OwnerContinued records that an owner-initiated turn entered this continuous
	// WaitTransient retry chain on an origin=="inbox" session so attempts #2..N survive
	// SourceAutoContinue overwriting in-memory availLastRound and survive manager restarts.
	// Manager-only JSON inside the existing work jsonb: no migration, no wire change.
	OwnerContinued bool
	// Turn1FailoverDone records that this session (or its predecessor on the same to-do) already
	// consumed the single automatic Turn-1 zero-progress 503/529 failover so retries or manager
	// restarts never trigger a second failover.
	// Manager-only JSON inside the existing work jsonb: no migration, no wire change.
	Turn1FailoverDone bool
}

// sessionWorkJSON keeps manager-only retry metadata beside the existing flat work state.
type sessionWorkJSON struct {
	proto.WorkState
	RateLimitRetries  int       `json:"rate_limit_retries,omitempty"`
	RateLimitLauncher string    `json:"rate_limit_launcher,omitempty"`
	SettledTurnAt     time.Time `json:"settled_turn_at,omitempty"`
	OwnerContinued    bool      `json:"owner_continued,omitempty"`
	Turn1FailoverDone bool      `json:"turn1_failover_done,omitempty"`
}

// UnmarshalJSON decodes both the embedded WorkState and the manager-only retry metadata.
// Without this method, proto.WorkState's promoted UnmarshalJSON drops the outer fields.
func (s *sessionWorkJSON) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(data, &s.WorkState); err != nil {
		return err
	}
	extra := struct {
		RateLimitRetries  int       `json:"rate_limit_retries,omitempty"`
		RateLimitLauncher string    `json:"rate_limit_launcher,omitempty"`
		SettledTurnAt     time.Time `json:"settled_turn_at,omitempty"`
		OwnerContinued    bool      `json:"owner_continued,omitempty"`
		Turn1FailoverDone bool      `json:"turn1_failover_done,omitempty"`
	}{
		RateLimitRetries:  s.RateLimitRetries,
		RateLimitLauncher: s.RateLimitLauncher,
		SettledTurnAt:     s.SettledTurnAt,
		OwnerContinued:    s.OwnerContinued,
		Turn1FailoverDone: s.Turn1FailoverDone,
	}
	if err := json.Unmarshal(data, &extra); err != nil {
		return err
	}
	s.RateLimitRetries = extra.RateLimitRetries
	s.RateLimitLauncher = extra.RateLimitLauncher
	s.SettledTurnAt = extra.SettledTurnAt
	s.OwnerContinued = extra.OwnerContinued
	s.Turn1FailoverDone = extra.Turn1FailoverDone
	return nil
}

// PutSessionWork stores a session's work state, replacing what was there.
func (d *DB) PutSessionWork(ctx context.Context, w SessionWork) error {
	b, err := json.Marshal(sessionWorkJSON{
		WorkState: w.Work, RateLimitRetries: w.RateLimitRetries, RateLimitLauncher: w.RateLimitLauncher,
		SettledTurnAt: w.SettledTurnAt, OwnerContinued: w.OwnerContinued, Turn1FailoverDone: w.Turn1FailoverDone,
	})
	if err != nil {
		return err
	}
	_, err = d.pool.Exec(ctx, `INSERT INTO session_work (machine_id, session_id, turn_at, work, wake_at, retries, wakes,
			interaction_id, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (machine_id, session_id) DO UPDATE SET turn_at = $3, work = $4, wake_at = $5, retries = $6, wakes = $7,
			interaction_id = $8, updated_at = $9`,
		w.MachineID, w.SessionID, w.TurnAt, b, w.WakeAt, w.Retries, w.Wakes, w.InteractionID, w.UpdatedAt)
	return err
}

// PutSessionWorkIfWakeDue updates a session's work state only while the same
// turn still has a pending, active (non-deferred, non-retired) wake. A losing
// retry attempt cannot re-arm a wake another manager or goroutine already settled.
func (d *DB) PutSessionWorkIfWakeDue(ctx context.Context, w SessionWork) (bool, error) {
	b, err := json.Marshal(sessionWorkJSON{
		WorkState: w.Work, RateLimitRetries: w.RateLimitRetries, RateLimitLauncher: w.RateLimitLauncher,
		SettledTurnAt: w.SettledTurnAt, OwnerContinued: w.OwnerContinued, Turn1FailoverDone: w.Turn1FailoverDone,
	})
	if err != nil {
		return false, err
	}
	tag, err := d.pool.Exec(ctx, `UPDATE session_work
		SET work = $4, wake_at = $5, retries = $6, wakes = $7, interaction_id = $8, updated_at = $9
		WHERE machine_id = $1 AND session_id = $2 AND turn_at = $3 AND wake_at IS NOT NULL
			AND NOT COALESCE((work->>'deferred')::boolean, false)
			AND COALESCE(work->>'retired_at', '') = ''`,
		w.MachineID, w.SessionID, w.TurnAt, b, w.WakeAt, w.Retries, w.Wakes, w.InteractionID, w.UpdatedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// SessionWorks are recent states, all pending wakes, and recently retired turns.
// A pending wake or recent retirement of an old turn must survive the manager restarting.
func (d *DB) SessionWorks(ctx context.Context, since time.Time) ([]SessionWork, error) {
	rows, err := d.pool.Query(ctx, `SELECT machine_id, session_id, turn_at, work, wake_at, retries, wakes, interaction_id,
			updated_at FROM session_work WHERE turn_at > $1 OR wake_at IS NOT NULL
			OR (updated_at > $1 AND work ? 'retired_at')`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionWork
	for rows.Next() {
		var w SessionWork
		var b []byte
		if err := rows.Scan(&w.MachineID, &w.SessionID, &w.TurnAt, &b, &w.WakeAt, &w.Retries, &w.Wakes, &w.InteractionID,
			&w.UpdatedAt); err != nil {
			return nil, err
		}
		var stored sessionWorkJSON
		if json.Unmarshal(b, &stored) != nil {
			continue
		}
		w.Work, w.RateLimitRetries, w.RateLimitLauncher = stored.WorkState, stored.RateLimitRetries, stored.RateLimitLauncher
		w.SettledTurnAt = stored.SettledTurnAt
		w.OwnerContinued = stored.OwnerContinued
		w.Turn1FailoverDone = stored.Turn1FailoverDone
		out = append(out, w)
	}
	return out, rows.Err()
}

// PruneSessionWork keeps every pending wake and recent retirement markers.
func (d *DB) PruneSessionWork(ctx context.Context, before time.Time) error {
	if _, err := d.pool.Exec(ctx, `DELETE FROM session_work WHERE turn_at < $1 AND wake_at IS NULL
		AND NOT (updated_at >= $1 AND work ? 'retired_at')`, before); err != nil {
		return err
	}
	_, err := d.pool.Exec(ctx, `DELETE FROM session_work_events WHERE at < $1`, before)
	return err
}

// WorkEvent is one thing that happened about a session's work (session_work_events).
type WorkEvent struct {
	At                   time.Time
	MachineID, SessionID string
	Kind                 string
	Detail               map[string]any
}

// AddWorkEvent records an event.
func (d *DB) AddWorkEvent(ctx context.Context, e WorkEvent) error {
	return d.AddWorkEvents(ctx, []WorkEvent{e})
}

// AddWorkEvents inserts one ordered batch without replaying an uncertain commit.
func (d *DB) AddWorkEvents(ctx context.Context, events []WorkEvent) error {
	if len(events) == 0 {
		return nil
	}
	at := make([]time.Time, len(events))
	machines, sessions := make([]string, len(events)), make([]string, len(events))
	kinds, details := make([]string, len(events)), make([]string, len(events))
	for i, e := range events {
		if e.Detail == nil {
			e.Detail = map[string]any{}
		}
		b, err := json.Marshal(e.Detail)
		if err != nil {
			return err
		}
		at[i], machines[i], sessions[i], kinds[i], details[i] = e.At, e.MachineID, e.SessionID, e.Kind, string(b)
	}
	return d.execNonReplayableWrite(ctx, `INSERT INTO session_work_events (at, machine_id, session_id, kind, detail)
		SELECT at, machine, session, kind, detail::jsonb
		FROM unnest($1::timestamptz[], $2::text[], $3::text[], $4::text[], $5::text[])
		AS e(at, machine, session, kind, detail)`, at, machines, sessions, kinds, details)
}

// WorkEvents are the events since since, oldest first.
func (d *DB) WorkEvents(ctx context.Context, since time.Time) ([]WorkEvent, error) {
	rows, err := d.pool.Query(ctx, `SELECT at, machine_id, session_id, kind, detail FROM session_work_events
		WHERE at > $1 ORDER BY at, id`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkEvent
	for rows.Next() {
		var e WorkEvent
		var b []byte
		if err := rows.Scan(&e.At, &e.MachineID, &e.SessionID, &e.Kind, &b); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(b, &e.Detail)
		out = append(out, e)
	}
	return out, rows.Err()
}

// AddDispatchBinding serializes replays on the same todo, then rechecks the
// run, opt-in and active membership in the transaction that records the fact.
func (d *DB) AddDispatchBinding(ctx context.Context, todo string, run TodoRun, e WorkEvent, key string, build func(TodoAgentRow) map[string]any) error {
	if key == "" || e.Kind != "dispatch_binding" {
		return nil
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		var linked time.Time
		err := tx.QueryRow(ctx, `SELECT a.linked_at FROM `+todosTable+` t JOIN todo_agents a ON a.todo_id=t.id
   JOIN settings s ON s.key='assistant' AND s.value->'usage_task_outcomes'='true'::jsonb
   WHERE t.id=$1 AND t.done_at IS NULL AND t.reopen_epoch=$2 AND t.run_epoch=$3
   AND a.machine_id=$4 AND a.session_id=$5 AND a.released_at IS NULL AND a.dismissed_at IS NULL AND a.start_error=''
   FOR UPDATE OF t,a FOR SHARE OF s`, todo, run.ReopenEpoch, run.RunEpoch, e.MachineID, e.SessionID).Scan(&linked)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := checkDispatchWriter(ctx, tx, todo, e.MachineID, e.SessionID); err != nil {
			return err
		}
		e.Detail = build(TodoAgentRow{TodoID: todo, MachineID: e.MachineID, SessionID: e.SessionID, LinkedAt: linked})
		if e.Detail == nil || e.Detail["action_key"] != key {
			return nil
		}
		body, err := json.Marshal(e.Detail)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO session_work_events(at,machine_id,session_id,kind,detail)
   SELECT now(),$1,$2,'dispatch_binding',$3::jsonb WHERE NOT EXISTS (
   SELECT 1 FROM session_work_events WHERE kind='dispatch_binding' AND detail->>'action_key'=$4)`, e.MachineID, e.SessionID, body, key)
		return err
	})
}
