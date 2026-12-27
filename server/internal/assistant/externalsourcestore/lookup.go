package externalsourcestore

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// LookupExternalBindings returns all matches, starting with the most specific node of a canonical path.
// Existing repository and Lark topic links follow explicit bindings for the same node.
func (s *Store) LookupExternalBindings(ctx context.Context, path []assistantwire.ExternalRef) (assistantwire.ExternalBindingLookup, error) {
	out := assistantwire.ExternalBindingLookup{Path: path}
	if len(path) == 0 {
		return out, errors.New("external reference path is empty")
	}
	err := db.ReadSnapshot(ctx, s.database, func(tx pgx.Tx) error {
		matches, err := lookupMatches(ctx, tx, path)
		out.Matches = matches
		return err
	})
	return out, err
}

// InboxTodoBindings reads the saved task bindings for the distinct refs in a page of Inbox paths.
func (s *Store) InboxTodoBindings(ctx context.Context, refs []assistantwire.ExternalRef) ([]assistantwire.ExternalBindingMatch, error) {
	var matches []assistantwire.ExternalBindingMatch
	err := db.ReadSnapshot(ctx, s.database, func(tx pgx.Tx) error {
		var err error
		matches, err = explicitMatches(ctx, tx, `
			SELECT b.external_ref, b.target_kind, b.target_id, b.id
			FROM jsonb_array_elements($1::jsonb) AS paths(ref)
			JOIN assistant_external_bindings b ON b.external_ref = paths.ref
			WHERE b.target_kind = 'todo'`, refs)
		return err
	})
	return matches, err
}

func lookupMatches(ctx context.Context, tx pgx.Tx, path []assistantwire.ExternalRef) ([]assistantwire.ExternalBindingMatch, error) {
	matches, err := explicitMatches(ctx, tx, `
		SELECT b.external_ref, b.target_kind, b.target_id, b.id
		FROM jsonb_array_elements($1::jsonb) WITH ORDINALITY AS path(ref, rank)
		JOIN assistant_external_bindings b ON b.external_ref = path.ref
		ORDER BY path.rank, b.target_kind, b.target_id`, path)
	if err != nil {
		return nil, err
	}
	item := path[0]
	if item.Item == (assistantwire.ExternalRefNode{}) {
		return matches, nil
	}
	var projected []assistantwire.ExternalBindingMatch
	switch {
	case item.Provider == assistantwire.ExternalProviderGitHub:
		repo, link, err := externalbindingadapt.RepositoryLinkIdentity(item)
		if err != nil {
			return nil, err
		}
		projected, err = projectedMatches(ctx, tx, &repo.InstanceURL, &repo.Path, &link)
		if err != nil {
			return nil, err
		}
	case item.Provider == "lark" && item.Channel == "":
		match, err := legacyLarkTopic(ctx, tx, item)
		if err != nil {
			return nil, err
		}
		if match != nil {
			projected = append(projected, *match)
		}
	}
	if len(projected) == 0 {
		return matches, nil
	}
	afterItem := 0
	for afterItem < len(matches) && matches[afterItem].ExternalRef == item {
		afterItem++
	}
	return slices.Insert(matches, afterItem, projected...), nil
}

// The legacy bot has one pairing and its topic link carries no account selector.
// Only the default Lark channel can use it. The native link remains authoritative.
func legacyLarkTopic(ctx context.Context, tx pgx.Tx, ref assistantwire.ExternalRef) (*assistantwire.ExternalBindingMatch, error) {
	match := assistantwire.ExternalBindingMatch{
		ExternalRef: ref, Source: assistantwire.ExternalBindingLarkTopic, TargetKind: assistantwire.ExternalTargetTodo,
	}
	id, err := db.TodoOfThreadTx(ctx, tx, "feishu", string(ref.Container.ID), string(ref.Item.ID))
	if errors.Is(err, db.ErrTodoNotFound) {
		return nil, nil
	}
	match.TargetID = assistantwire.ExternalTargetID(id)
	return &match, err
}

// ExternalSourceSummary describes saved data flows, including read-only repository projections.
func (s *Store) ExternalSourceSummary(ctx context.Context, provider assistantwire.ExternalProvider, channel *assistantwire.ExternalChannelID, filter assistantwire.ExternalSummaryFilter) (assistantwire.ExternalSourceSummary, error) {
	return s.externalSourceSummary(ctx, provider, channel, filter, nil)
}

// ExternalSourceSummaryPage reads an ordered window and its counts from the same database snapshot.
func (s *Store) ExternalSourceSummaryPage(ctx context.Context, provider assistantwire.ExternalProvider, channel *assistantwire.ExternalChannelID, filter assistantwire.ExternalSummaryFilter, window assistantwire.ExternalSummaryWindow) (assistantwire.ExternalSourceSummary, error) {
	return s.externalSourceSummary(ctx, provider, channel, filter, &window)
}

func (s *Store) externalSourceSummary(ctx context.Context, provider assistantwire.ExternalProvider, channel *assistantwire.ExternalChannelID, filter assistantwire.ExternalSummaryFilter, window *assistantwire.ExternalSummaryWindow) (assistantwire.ExternalSourceSummary, error) {
	out := assistantwire.ExternalSourceSummary{Bindings: []assistantwire.ExternalBindingMatch{}, DoneOnlySupported: true}
	doneOnly := filter == assistantwire.ExternalSummaryDoneOnly
	if window != nil {
		out.Page = &assistantwire.ExternalSummaryPage{Limit: window.Limit, Offset: window.Offset}
	}
	err := db.ReadSnapshot(ctx, s.database, func(tx pgx.Tx) error {
		var rows pgx.Rows
		var err error
		if window == nil {
			rows, err = db.ExternalSourceSummaryRowsTx(ctx, tx, string(provider), (*string)(channel), doneOnly)
		} else {
			rows, err = db.ExternalSourceSummaryPageRowsTx(ctx, tx, string(provider), (*string)(channel), doneOnly,
				filter == assistantwire.ExternalSummaryOpen, window.Limit, window.Offset)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			match := assistantwire.ExternalBindingMatch{Source: assistantwire.ExternalBindingExplicit}
			var explicitRef *assistantwire.ExternalRef
			repo := repositorywire.Identity{Provider: "github"}
			var link repositorywire.TaskLink
			hasBinding := true
			fields := []any{&explicitRef, &match.TargetKind, &match.TargetID, &match.BindingID, &match.TargetTitle, &match.TargetStatus, &match.TargetDone,
				&repo.InstanceURL, &repo.Path, &link.Kind, &link.Number, &link.Role}
			if out.Page != nil {
				fields = append(fields, &out.Page.Total, &out.OmittedDoneCount, &hasBinding)
			}
			if err := rows.Scan(fields...); err != nil {
				return err
			}
			if !hasBinding {
				continue
			}
			if out.Page == nil && match.TargetDone && filter == assistantwire.ExternalSummaryOpen {
				out.OmittedDoneCount++
				continue
			}
			if explicitRef != nil {
				match.ExternalRef = *explicitRef
			} else {
				match.Source = assistantwire.ExternalBindingRepositoryLink
				role, problem := repositorywire.NormalizeLinkRole(link.Role)
				if problem != "" {
					return problem
				}
				match.RepositoryRole = assistantwire.ExternalRepositoryRole(role)
				match.ExternalRef, err = externalbindingadapt.RepositoryLinkRef(repo, link)
				if err != nil {
					return err
				}
			}
			out.Bindings = append(out.Bindings, match)
		}
		return rows.Err()
	})
	out.TotalCount = len(out.Bindings)
	if out.Page != nil {
		out.Page.HasMore = out.Page.Offset < out.Page.Total-out.TotalCount
	}
	return out, err
}

func explicitMatches(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]assistantwire.ExternalBindingMatch, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []assistantwire.ExternalBindingMatch{}
	for rows.Next() {
		match := assistantwire.ExternalBindingMatch{Source: assistantwire.ExternalBindingExplicit}
		if err := rows.Scan(&match.ExternalRef, &match.TargetKind, &match.TargetID, &match.BindingID); err != nil {
			return nil, err
		}
		list = append(list, match)
	}
	return list, rows.Err()
}

func projectedMatches(ctx context.Context, tx pgx.Tx, instance, path *string, link *repositorywire.TaskLink) ([]assistantwire.ExternalBindingMatch, error) {
	var kind, number *string
	if link != nil {
		kind, number = &link.Kind, &link.Number
	}
	// The set predicate uses the GIN index with repository and link in the same JSON object.
	// The lateral scan repeats both predicates on individual rows to read the matching role.
	rows, err := tx.Query(ctx, `
		WITH filters AS (
			SELECT jsonb_strip_nulls(jsonb_build_object('provider', 'github', 'instance_url', $1::text, 'path', $2::text)) AS identity,
				CASE WHEN $3::text IS NOT NULL THEN jsonb_build_object('kind', $3::text, 'number', $4::text) END AS link_filter
		)
		SELECT DISTINCT t.todo_id, repo #>> '{source_snapshot,identity,instance_url}' AS instance,
			repo #>> '{source_snapshot,identity,path}' AS path, link->>'kind' AS kind, link->>'number' AS number,
			COALESCE(link->>'role', '') AS role
		FROM filters f
		CROSS JOIN todo_repository_sets t
		CROSS JOIN LATERAL jsonb_array_elements(t.repositories) AS repos(repo)
		CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(repo->'links') = 'array' THEN repo->'links' ELSE '[]'::jsonb END) AS links(link)
		WHERE t.repositories @> jsonb_build_array(jsonb_strip_nulls(jsonb_build_object(
			'source_snapshot', jsonb_build_object('identity', f.identity),
			'links', CASE WHEN f.link_filter IS NOT NULL THEN jsonb_build_array(f.link_filter) END)))
		  AND repo #> '{source_snapshot,identity}' @> f.identity
		  AND (f.link_filter IS NULL OR link @> f.link_filter)
		  AND link->>'kind' IN ('issue', 'pull_request')
		ORDER BY instance, path, kind, number, t.todo_id, role`, instance, path, kind, number)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []assistantwire.ExternalBindingMatch{}
	for rows.Next() {
		match := assistantwire.ExternalBindingMatch{Source: assistantwire.ExternalBindingRepositoryLink, TargetKind: assistantwire.ExternalTargetTodo}
		repo := repositorywire.Identity{Provider: "github"}
		var link repositorywire.TaskLink
		if err := rows.Scan(&match.TargetID, &repo.InstanceURL, &repo.Path, &link.Kind, &link.Number, &link.Role); err != nil {
			return nil, err
		}
		role, problem := repositorywire.NormalizeLinkRole(link.Role)
		if problem != "" {
			return nil, problem
		}
		match.RepositoryRole = assistantwire.ExternalRepositoryRole(role)
		match.ExternalRef, err = externalbindingadapt.RepositoryLinkRef(repo, link)
		if err != nil {
			return nil, err
		}
		list = append(list, match)
	}
	return slices.Compact(list), rows.Err()
}
