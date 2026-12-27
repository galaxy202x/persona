package db

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// SupervisorCandidateTx reads in one statement what decides whether session id may supervise: its registered space, its
// origin, and whether another role, an archive, an open to-do or a pending deletion blocks it.
func SupervisorCandidateTx(ctx context.Context, tx pgx.Tx, id string) (space, origin string, blocked bool, err error) {
	err = tx.QueryRow(ctx, `WITH registrations AS MATERIALIZED (
 SELECT space FROM assistant_conversation_spaces WHERE session_id=$1 FOR SHARE
 ), profile AS (SELECT value FROM settings WHERE key='assistant')
 SELECT coalesce((SELECT min(nullif(space,'')) FROM registrations),''),
 coalesce((SELECT value->($1::text)->>'origin' FROM settings WHERE key='assistant.origins'),''),
 EXISTS(SELECT FROM profile WHERE value->>'main'=$1 OR value->>'background_supervisor'=$1)
 OR EXISTS(SELECT FROM settings WHERE key IN ('assistant.archived','assistant.guests') AND nullif(value->($1::text),'null'::jsonb) IS NOT NULL)
 OR EXISTS(SELECT FROM settings s CROSS JOIN LATERAL jsonb_each(s.value) e
           WHERE s.key='assistant.external_agent_origins' AND (e.value->>'session_id'=$1 OR e.key=$1))
 OR EXISTS(SELECT FROM todo_agents a JOIN `+todosTable+` t ON t.id=a.todo_id WHERE a.session_id=$1 AND a.released_at IS NULL AND t.done_at IS NULL)
 OR EXISTS(SELECT FROM settings CROSS JOIN LATERAL jsonb_each(settings.value) e WHERE settings.key=$2 AND e.value->>'session_id'=$1)`, id, ConversationDeletionsKey).Scan(&space, &origin, &blocked)
	return space, origin, blocked, err
}
