package db

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// The summary orders both sources by the same to-do timestamps. The repository identity filter
// can use the GIN index before expanding individual links. An empty stored role means delivery.
// The to-do projection mirrors Todo.closedForGood. The stored cancellation marker and the legacy review state
// are also the sources for cancelled_at in formatTodo.
const externalSourceSummaryRows = `
	WITH todo_targets AS NOT MATERIALIZED (
		SELECT td.id, td.title, td.updated_at,
			CASE
				WHEN td.done_at IS NULL THEN 'open'
				WHEN td.done_by = 'cancelled' OR (td.done_by = 'review' AND EXISTS (
					SELECT 1 FROM todo_supervision ts WHERE ts.todo_id = td.id AND ts.state = 'cancelled'
				)) THEN 'cancelled'
				WHEN td.start_error <> '' THEN 'open'
				ELSE 'completed'
			END AS target_status
		FROM ` + todosTable + ` td
	), github_filter AS (
		SELECT jsonb_strip_nulls(jsonb_build_object('provider', 'github',
			'instance_url', CASE WHEN $2::text = '' THEN 'https://github.com' ELSE $2 END)) AS identity
		WHERE $1 IN ('', 'github')
	), repository_matches AS (
		SELECT DISTINCT ON (t.todo_id, instance, path, kind, number)
			t.todo_id, repo #>> '{source_snapshot,identity,instance_url}' AS instance,
			repo #>> '{source_snapshot,identity,path}' AS path, link->>'kind' AS kind, link->>'number' AS number,
			COALESCE(link->>'role', '') AS role, td.title, td.target_status, td.updated_at
		FROM github_filter f
		JOIN todo_repository_sets t ON t.repositories @> jsonb_build_array(
			jsonb_build_object('source_snapshot', jsonb_build_object('identity', f.identity)))
		JOIN todo_targets td ON td.id = t.todo_id
		CROSS JOIN LATERAL jsonb_array_elements(t.repositories) AS repos(repo)
		CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(repo->'links') = 'array' THEN repo->'links' ELSE '[]'::jsonb END) AS links(link)
		WHERE repo #> '{source_snapshot,identity}' @> f.identity
		  AND link->>'kind' IN ('issue', 'pull_request')
		ORDER BY t.todo_id, instance, path, kind, number, (COALESCE(link->>'role', '') IN ('', 'delivery')) DESC, role
	), matches AS (
		SELECT b.external_ref, b.target_kind, b.target_id, b.id AS binding_id,
			COALESCE(td.title, ew.title, '') AS target_title,
			COALESCE(td.target_status, CASE ew.status WHEN 'active' THEN 'open' WHEN 'completed' THEN 'completed' WHEN 'paused' THEN 'cancelled' END, '') AS target_status,
			COALESCE(td.updated_at, ew.updated_at, to_timestamp(0)) AS updated_at,
			''::text AS instance, ''::text AS path, ''::text AS kind, ''::text AS number, ''::text AS role
		FROM assistant_external_bindings b
		LEFT JOIN todo_targets td ON b.target_kind = 'todo' AND td.id = b.target_id
		LEFT JOIN assistant_external_watches ew ON b.target_kind = 'watch' AND ew.id = b.target_id
		WHERE ($1 = '' OR b.external_ref->>'provider' = $1)
		  AND ($2::text IS NULL OR COALESCE(b.external_ref->>'channel', '') = $2)
		UNION ALL
		SELECT NULL, 'todo', todo_id, '', title, target_status, updated_at,
			COALESCE(instance, ''), COALESCE(path, ''), kind, COALESCE(number, ''), role
		FROM repository_matches
	), summary_rows AS (
		SELECT *, target_status IN ('completed', 'cancelled') AS target_done FROM matches
	)
`

const externalSourceSummaryOrder = `
	ORDER BY (target_kind = 'direction') DESC, target_done, updated_at DESC, external_ref NULLS LAST, target_kind,
		CASE WHEN external_ref IS NOT NULL THEN target_id END, target_id DESC, instance, path, kind, number
`

const externalSourceSummaryQuery = externalSourceSummaryRows + `
	SELECT external_ref, target_kind, target_id, binding_id, target_title, target_status, target_done, instance, path, kind, number, role
	FROM summary_rows
	WHERE NOT $3 OR target_done
` + externalSourceSummaryOrder

// The counts still have a row when the window is empty. The final order keeps the page stable after the join.
const externalSourceSummaryPageQuery = externalSourceSummaryRows + `,
	page_scope AS MATERIALIZED (
		SELECT *, (NOT $3::boolean OR target_done) AND (NOT $4::boolean OR NOT target_done) AS visible
		FROM summary_rows
	), counts AS (
		SELECT count(*) FILTER (WHERE visible) AS total,
			count(*) FILTER (WHERE $4::boolean AND target_done) AS omitted_done_count
		FROM page_scope
	), page AS (
		SELECT * FROM page_scope
		WHERE visible
` + externalSourceSummaryOrder + `
		LIMIT $5 OFFSET $6
	)
	SELECT external_ref, COALESCE(target_kind, ''), COALESCE(target_id, ''), COALESCE(binding_id, ''),
		COALESCE(target_title, ''), COALESCE(target_status, ''), COALESCE(target_done, false),
		COALESCE(instance, ''), COALESCE(path, ''), COALESCE(kind, ''), COALESCE(number, ''), COALESCE(role, ''),
		total, omitted_done_count, target_kind IS NOT NULL
	FROM counts LEFT JOIN page ON true
` + externalSourceSummaryOrder

// ExternalSourceSummaryRowsTx reads every saved target of the provider's items. An empty provider is any provider and a
// nil channel any channel.
func ExternalSourceSummaryRowsTx(ctx context.Context, tx pgx.Tx, provider string, channel *string, doneOnly bool) (pgx.Rows, error) {
	return tx.Query(ctx, externalSourceSummaryQuery, provider, channel, doneOnly)
}

// ExternalSourceSummaryPageRowsTx reads one window of ExternalSourceSummaryRowsTx. Each row also carries the counts and
// whether it is a target at all: an empty window still has one row.
func ExternalSourceSummaryPageRowsTx(ctx context.Context, tx pgx.Tx, provider string, channel *string, doneOnly, openOnly bool, limit, offset int) (pgx.Rows, error) {
	return tx.Query(ctx, externalSourceSummaryPageQuery, provider, channel, doneOnly, openOnly, limit, offset)
}
