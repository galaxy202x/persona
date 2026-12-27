package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// TodoRepositorySet reads the stored repository associations of a to-do: revision 0 and nil when it has none.
func (d *DB) TodoRepositorySet(ctx context.Context, id string) (revision int64, repositories []byte, err error) {
	err = d.QueryRow(ctx, `SELECT COALESCE(r.revision,0), r.repositories FROM `+todosTable+` t LEFT JOIN todo_repository_sets r ON r.todo_id=t.id WHERE t.id=$1`, id).
		Scan(&revision, &repositories)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, ErrTodoNotFound
	}
	return revision, repositories, err
}

// OtherOpenTodoDeliversPRTx reports whether an open to-do other than id has the pull request at canonicalURL as a
// delivery. match is the containment document that finds the link.
func OtherOpenTodoDeliversPRTx(ctx context.Context, tx pgx.Tx, id string, match []byte, canonicalURL string) (bool, error) {
	var claimed bool
	// Use the GIN index for URL candidates, then require the delivery role on the same link.
	// Old records omit role for delivery. Older empty repository rows can have null links.
	err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM todo_repository_sets r JOIN `+todosTable+` t ON t.id=r.todo_id
		WHERE r.todo_id<>$1 AND t.done_at IS NULL AND t.done_by<>$3 AND r.repositories @> $2::jsonb
		AND EXISTS (
			SELECT 1 FROM jsonb_array_elements(r.repositories) AS repo
			CROSS JOIN LATERAL jsonb_array_elements(NULLIF(repo->'links', 'null'::jsonb)) AS link
			WHERE link->>'canonical_url'=$4 AND link->>'kind'='pull_request'
			AND COALESCE(link->>'role', '') IN ('', 'delivery')
		)
	)`, id, match, DoneByCancelled, canonicalURL).Scan(&claimed)
	return claimed, err
}
