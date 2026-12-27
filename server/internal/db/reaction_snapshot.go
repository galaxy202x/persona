package db

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

type ReactionPage struct {
	History  string     `json:"history"`
	Revision int64      `json:"revision"`
	CanWrite bool       `json:"can_write"`
	Items    []Reaction `json:"items"`
	Next     string     `json:"next_cursor,omitempty"`
}
type reactionCursor struct {
	Machine, Session, History, Item, Actor string
	Revision                               int64
}

const reactionPageSize = 100

func (d *DB) Reactions(ctx context.Context, m, s, cursor string, ids []string) (out ReactionPage, err error) {
	var after reactionCursor
	if len(ids) > 200 || len(cursor) > 4096 {
		return out, ErrInvalidReaction
	}
	if cursor != "" {
		data, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || ids != nil || json.Unmarshal(data, &after) != nil {
			return out, ErrInvalidReaction
		}
	}
	err = ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		h, _, err := reactionHistory(ctx, tx, m, s, false)
		if err != nil {
			return err
		}
		out.History = h
		err = tx.QueryRow(ctx, `SELECT revision FROM assistant_message_reaction_ops WHERE machine_id=$1 AND session_id=$2 AND op_id=''`, m, s).Scan(&out.Revision)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if cursor != "" && (after.Machine != m || after.Session != s || after.History != h || after.Revision != out.Revision) {
			return ErrStaleSnapshot
		}
		limit := reactionPageSize
		if ids != nil {
			limit = 2 * len(ids)
		}
		rows, err := tx.Query(ctx, `SELECT item_id,actor,reaction_key,fingerprint,revision FROM assistant_message_reactions WHERE machine_id=$1 AND session_id=$2 AND history=$3 AND history<>''
 AND (item_id,actor)>($4,$5) AND ($6::text[] IS NULL OR item_id=ANY($6)) ORDER BY item_id,actor LIMIT $7`, m, s, h, after.Item, after.Actor, ids, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		out.Items = []Reaction{}
		for rows.Next() {
			if len(out.Items) == limit {
				last := out.Items[limit-1]
				data, _ := json.Marshal(reactionCursor{m, s, h, last.ItemID, last.Actor, out.Revision})
				out.Next = base64.RawURLEncoding.EncodeToString(data)
				break
			}
			var r Reaction
			if err = rows.Scan(&r.ItemID, &r.Actor, &r.Key, &r.Fingerprint, &r.Revision); err != nil {
				return err
			}
			out.Items = append(out.Items, r)
		}
		return rows.Err()
	})
	return
}

// The public watermark survives a generation change. Pending deliveries are
// removed by the owner slot's foreign key; sent turns are never reused.
func invalidateReactionsTx(ctx context.Context, tx pgx.Tx, m, s string, ids []string, drop bool) error {
	tag, err := tx.Exec(ctx, `UPDATE assistant_message_reaction_ops SET revision=revision+1,invalidate=true WHERE machine_id=$1 AND session_id=$2 AND op_id=''`, m, s)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return removeReactionsTx(ctx, tx, m, s, ids, drop)
}

func removeReactionsTx(ctx context.Context, tx pgx.Tx, m, s string, ids []string, drop bool) error {
	if _, err := tx.Exec(ctx, `DELETE FROM assistant_message_reactions WHERE machine_id=$1 AND session_id=$2 AND ($3::text[] IS NULL OR item_id=ANY($3))`, m, s, ids); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM assistant_message_reaction_ops WHERE machine_id=$1 AND session_id=$2 AND ($3::text[] IS NULL OR item_id=ANY($3)) AND ($4 OR op_id<>'')`, m, s, ids, drop); err != nil {
		return err
	}
	var err error
	if drop {
		_, err = tx.Exec(ctx, `DELETE FROM assistant_message_reaction_turns WHERE machine_id=$1 AND session_id=$2`, m, s)
	} else {
		_, err = tx.Exec(ctx, `UPDATE assistant_message_reaction_turns SET promoted=true,confirmed=true WHERE machine_id=$1 AND session_id=$2 AND ($3::text[] IS NULL OR item_id=ANY($3)) AND NOT silent_closed`, m, s, ids)
	}
	return err
}

type reactionPageEdit struct {
	replaced, complete bool
	floor              *int
}

// A nil edit observes a new logical generation without changing any source
// rows. The physical writer and logical observer may commit in either order.
// Lock the public watermark first, then read both histories in a fresh
// statement, without taking the other writer's history lock.
func reconcileReactionsTx(ctx context.Context, tx pgx.Tx, machine, session string, edit *reactionPageEdit) error {
	var m, s string
	err := tx.QueryRow(ctx, `SELECT o.machine_id,o.session_id
 FROM (VALUES ($1::text,$2::text)) src(machine_id,session_id)
 LEFT JOIN conversation_segments g USING(machine_id,session_id)
 JOIN assistant_message_reaction_ops o ON o.machine_id=coalesce(g.logical_machine,$1)
 AND o.session_id=coalesce(g.logical_session,$2) AND o.op_id='' FOR UPDATE OF o`, machine, session).Scan(&m, &s)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	var history, physical, pinned string
	var logical bool
	err = tx.QueryRow(ctx, `SELECT coalesce(c.history,h.history),coalesce(h.history,''),coalesce(g.source_history,''),c.history IS NOT NULL
 FROM (VALUES ($1::text,$2::text)) src(machine_id,session_id)
 LEFT JOIN conversation_histories h USING(machine_id,session_id)
 LEFT JOIN conversation_segments g USING(machine_id,session_id)
 LEFT JOIN logical_conversations c ON c.machine_id=$3 AND c.session_id=$4`, machine, session, m, s).Scan(&history, &physical, &pinned, &logical)
	if err != nil {
		return err
	}

	var invalid []string
	if edit != nil {
		// Receipts include withdrawals with no live slot. Neither table
		// stores a sequence, so absence needs gap-free coverage to the end.
		err = tx.QueryRow(ctx, `WITH sources AS (
 SELECT item_id,source_item,source_digest FROM assistant_message_reactions WHERE source_machine=$1 AND source_session=$2
 UNION SELECT item_id,source_item,source_digest FROM assistant_message_reaction_ops WHERE source_machine=$1 AND source_session=$2)
 SELECT array_agg(DISTINCT r.item_id) FROM sources r
 LEFT JOIN conversation_items i ON i.machine_id=$1 AND i.session_id=$2 AND i.item_id=r.source_item
 WHERE ($3 AND i.payload IS NULL) OR i.seq<=$4 OR md5(i.payload)<>r.source_digest`, machine, session, edit.complete, edit.floor).Scan(&invalid)
		if err != nil {
			return err
		}
		if len(invalid) > 0 {
			if err = removeReactionsTx(ctx, tx, m, s, invalid, false); err != nil {
				return err
			}
		}
	}

	rotate := edit == nil || edit.replaced && !logical
	ready := pinned == "" || EquivalentSourceHistory(pinned, physical)
	// Empty history parks a slot outside both Reactions and ClaimReaction
	// while awaiting its new page or generation. A different segment's
	// pending slots must stay private when the public history rotates.
	// Release leases issued for the old history and move only the exact
	// in-flight turn that ReactionNotSent can return to the queue.
	var moved bool
	err = tx.QueryRow(ctx, `WITH targets AS (
 SELECT r.item_id,r.actor,CASE
 WHEN (r.source_machine,r.source_session)<>($3,$4) THEN $5::text
 WHEN $6 AND EXISTS (SELECT FROM conversation_items i WHERE i.machine_id=$3 AND i.session_id=$4 AND i.item_id=r.source_item) THEN $5
 ELSE '' END AS history
 FROM assistant_message_reactions r WHERE r.machine_id=$1 AND r.session_id=$2
 AND ((r.source_machine,r.source_session)=($3,$4) OR ($7 AND r.history<>''))
 ), moved AS (
 UPDATE assistant_message_reactions r SET history=t.history FROM targets t
 WHERE r.machine_id=$1 AND r.session_id=$2 AND r.item_id=t.item_id AND r.actor=t.actor AND r.history<>t.history
 RETURNING r.item_id,r.revision,r.history
 ), leases AS (
 UPDATE assistant_message_reaction_deliveries d SET claim_token='',claim_until=NULL FROM moved r
 WHERE d.machine_id=$1 AND d.session_id=$2 AND d.item_id=r.item_id AND d.revision=r.revision AND d.claim_until IS NOT NULL
 ), turns AS (
 UPDATE assistant_message_reaction_turns t SET history=r.history FROM moved r
 WHERE t.machine_id=$1 AND t.session_id=$2 AND t.item_id=r.item_id AND t.revision=r.revision
 ) SELECT EXISTS(SELECT FROM moved)`, m, s, machine, session, history, ready, rotate).Scan(&moved)
	if err != nil {
		return err
	}
	if rotate {
		// Responses embed the previous history, including silent operations
		// with no source item. Keep only the monotonic public watermark.
		if _, err = tx.Exec(ctx, `DELETE FROM assistant_message_reaction_ops WHERE machine_id=$1 AND session_id=$2 AND op_id<>''`, m, s); err != nil {
			return err
		}
	}
	if rotate || moved || len(invalid) > 0 {
		_, err = tx.Exec(ctx, `UPDATE assistant_message_reaction_ops SET revision=revision+1,invalidate=true WHERE machine_id=$1 AND session_id=$2 AND op_id=''`, m, s)
	}
	return err
}
