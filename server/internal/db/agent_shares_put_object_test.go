package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"pgregory.net/rapid"
)

type fakeShareObjectRow struct {
	id        string
	kind      string
	actor     string
	expiresAt time.Time
	body      []byte
}

type fakeShareObjTx struct {
	pgx.Tx
	now     time.Time
	objects map[string]fakeShareObjectRow
}

type fakeScalarRow struct {
	val any
	err error
}

func (r fakeScalarRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	switch d := dest[0].(type) {
	case *int64:
		*d = r.val.(int64)
	case *int:
		*d = r.val.(int)
	case *[]byte:
		*d = append([]byte(nil), r.val.([]byte)...)
	default:
		return fmt.Errorf("unexpected scan dest %T", dest[0])
	}
	return nil
}

func (f *fakeShareObjTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "SELECT COALESCE(sum(octet_length(body::text)),0) FROM agent_share_objects"):
		actor, excludeID := args[0].(string), args[1].(string)
		var total int64
		for _, o := range f.objects {
			if o.actor == actor && o.id != excludeID {
				total += int64(len(o.body))
			}
		}
		return fakeScalarRow{val: total}
	case strings.Contains(sql, "SELECT count(*) FROM agent_share_objects"):
		actor, kind, excludeID := args[0].(string), args[1].(string), args[2].(string)
		count := 0
		for _, o := range f.objects {
			if o.actor == actor && o.kind == kind && o.id != excludeID {
				count++
			}
		}
		return fakeScalarRow{val: count}
	case strings.Contains(sql, "SELECT body FROM agent_share_objects"):
		id, kind, actor := args[0].(string), args[1].(string), args[2].(string)
		o, ok := f.objects[id]
		if !ok || o.kind != kind || o.actor != actor || !o.expiresAt.After(f.now) {
			return fakeScalarRow{err: pgx.ErrNoRows}
		}
		return fakeScalarRow{val: o.body}
	default:
		return fakeScalarRow{err: fmt.Errorf("unexpected QueryRow SQL: %s", sql)}
	}
}

func (f *fakeShareObjTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "DELETE FROM agent_share_objects WHERE expires_at<=now()"):
		var deleted int64
		for id, o := range f.objects {
			if !o.expiresAt.After(f.now) {
				delete(f.objects, id)
				deleted++
			}
		}
		return pgconn.NewCommandTag(fmt.Sprintf("DELETE %d", deleted)), nil
	case strings.Contains(sql, "INSERT INTO agent_share_objects"):
		id := args[0].(string)
		kind := args[1].(string)
		actor := args[2].(string)
		expires := args[3].(time.Time)
		body := append([]byte(nil), args[4].([]byte)...)
		existing, exists := f.objects[id]
		if exists {
			// Enforce WHERE clause if the SQL checks actor and kind on conflict update.
			checksOwner := strings.Contains(sql, "agent_share_objects.actor") && strings.Contains(sql, "agent_share_objects.kind")
			if checksOwner && (existing.actor != actor || existing.kind != kind) {
				return pgconn.NewCommandTag("INSERT 0 0"), nil
			}
			existing.expiresAt = expires
			existing.body = body
			f.objects[id] = existing
			return pgconn.NewCommandTag("INSERT 0 1"), nil
		}
		f.objects[id] = fakeShareObjectRow{
			id:        id,
			kind:      kind,
			actor:     actor,
			expiresAt: expires,
			body:      body,
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec SQL: %s", sql)
	}
}

func TestShareTxPutObjectPrunesExpiredBeforeByteQuota(t *testing.T) {
	now := time.Now().UTC()
	ftx := &fakeShareObjTx{
		now:     now,
		objects: map[string]fakeShareObjectRow{},
	}
	// Seed 68 MB (> 64 MiB per-actor byte quota) of already-expired objects for actor-a.
	pad := make([]byte, 17_000_000)
	for i := 1; i <= 4; i++ {
		id := fmt.Sprintf("expired-%d", i)
		ftx.objects[id] = fakeShareObjectRow{
			id:        id,
			kind:      "snapshot",
			actor:     "actor-a",
			expiresAt: now.Add(-time.Minute),
			body:      pad,
		}
	}

	tx := &ShareTx{ctx: context.Background(), tx: ftx}
	if err := tx.PutObject("fresh-obj", "snapshot", "actor-a", now.Add(10*time.Minute), map[string]string{"v": "ok"}); err != nil {
		t.Fatalf("PutObject blocked by expired objects: %v", err)
	}

	var got map[string]string
	if err := tx.Object("fresh-obj", "snapshot", "actor-a", &got); err != nil {
		t.Fatalf("Object(fresh-obj): %v", err)
	}
	if got["v"] != "ok" {
		t.Fatalf("stored value = %q, want ok", got["v"])
	}
	if len(ftx.objects) != 1 {
		t.Fatalf("remaining objects = %d, want 1 (expired rows pruned)", len(ftx.objects))
	}
}

func TestShareTxPutObjectRejectsCrossActorAndKindOverwrite(t *testing.T) {
	now := time.Now().UTC()
	ftx := &fakeShareObjTx{
		now:     now,
		objects: map[string]fakeShareObjectRow{},
	}
	tx := &ShareTx{ctx: context.Background(), tx: ftx}

	expires := now.Add(10 * time.Minute)
	if err := tx.PutObject("shared-id", "snapshot", "actor-a", expires, map[string]string{"owner": "a"}); err != nil {
		t.Fatalf("initial PutObject: %v", err)
	}

	// Another actor reusing the same object ID must fail closed and leave actor-a's live object intact.
	if err := tx.PutObject("shared-id", "snapshot", "actor-b", expires.Add(time.Minute), map[string]string{"owner": "b"}); err == nil {
		t.Fatal("PutObject from actor-b overwrote actor-a's live object, want error")
	}

	// Same actor with a different kind reusing the same object ID must also fail closed.
	if err := tx.PutObject("shared-id", "preview", "actor-a", expires.Add(time.Minute), map[string]string{"owner": "wrong-kind"}); err == nil {
		t.Fatal("PutObject with mismatched kind overwrote live snapshot object, want error")
	}

	var got map[string]string
	if err := tx.Object("shared-id", "snapshot", "actor-a", &got); err != nil {
		t.Fatalf("Object after rejected overwrites: %v", err)
	}
	if got["owner"] != "a" {
		t.Fatalf("actor-a object mutated to %+v, want owner=a", got)
	}

	// Same actor and kind updating its own live object must still succeed.
	if err := tx.PutObject("shared-id", "snapshot", "actor-a", expires.Add(2*time.Minute), map[string]string{"owner": "a-v2"}); err != nil {
		t.Fatalf("same-actor/kind PutObject update: %v", err)
	}
	if err := tx.Object("shared-id", "snapshot", "actor-a", &got); err != nil {
		t.Fatalf("Object after same-actor update: %v", err)
	}
	if got["owner"] != "a-v2" {
		t.Fatalf("updated object = %+v, want owner=a-v2", got)
	}
}

func TestShareTxPutObjectOwnershipAndExpiryRapid(t *testing.T) {
	actors := []string{"actor-1", "actor-2"}
	kinds := []string{"snapshot", "preview", "cursor", "inspection"}
	ids := []string{"obj-1", "obj-2", "obj-3"}

	type modelRow struct {
		actor string
		kind  string
		val   string
		live  bool
	}

	rapid.Check(t, func(rt *rapid.T) {
		now := time.Now().UTC()
		ftx := &fakeShareObjTx{
			now:     now,
			objects: map[string]fakeShareObjectRow{},
		}
		tx := &ShareTx{ctx: context.Background(), tx: ftx}
		model := map[string]modelRow{}

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			id := rapid.SampledFrom(ids).Draw(rt, fmt.Sprintf("id_%d", step))
			actor := rapid.SampledFrom(actors).Draw(rt, fmt.Sprintf("actor_%d", step))
			kind := rapid.SampledFrom(kinds).Draw(rt, fmt.Sprintf("kind_%d", step))
			live := rapid.Bool().Draw(rt, fmt.Sprintf("live_%d", step))
			val := fmt.Sprintf("v-%d", step)

			expires := now.Add(10 * time.Minute)
			if !live {
				expires = now.Add(-10 * time.Minute)
			}

			for k, m := range model {
				if !m.live {
					delete(model, k)
				}
			}

			existing, exists := model[id]
			wantErr := exists && (existing.actor != actor || existing.kind != kind)

			err := tx.PutObject(id, kind, actor, expires, map[string]string{"v": val})
			if wantErr {
				if err == nil {
					rt.Fatalf("step %d: PutObject(%s,%s,%s) succeeded over existing (%s,%s)", step, id, kind, actor, existing.kind, existing.actor)
				}
				continue
			}
			if err != nil {
				rt.Fatalf("step %d: PutObject(%s,%s,%s) unexpected error: %v", step, id, kind, actor, err)
			}
			model[id] = modelRow{actor: actor, kind: kind, val: val, live: live}

			for mid, mr := range model {
				if !mr.live {
					continue
				}
				var got map[string]string
				if err := tx.Object(mid, mr.kind, mr.actor, &got); err != nil {
					rt.Fatalf("step %d: Object(%s,%s,%s): %v", step, mid, mr.kind, mr.actor, err)
				}
				if got["v"] != mr.val {
					rt.Fatalf("step %d: Object(%s) = %q, want %q", step, mid, got["v"], mr.val)
				}
				raw := ftx.objects[mid].body
				var parsed map[string]string
				if err := json.Unmarshal(raw, &parsed); err != nil || parsed["v"] != mr.val {
					rt.Fatalf("step %d: raw body mismatch for %s", step, mid)
				}
			}
		}
	})
}

func TestShareTxPutObjectRealPostgres(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Seed 68 MB (> 64 MiB per-actor byte quota) of already-expired objects for actor-a.
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO agent_share_objects(id, kind, actor, expires_at, body)
		SELECT 'expired-' || g, 'snapshot', 'actor-a', now() - interval '1 minute',
		       jsonb_build_object('pad', repeat('x', 17000000))
		FROM generate_series(1, 4) AS g`); err != nil {
		t.Fatalf("seed expired objects: %v", err)
	}

	expires := time.Now().UTC().Add(10 * time.Minute)
	if err := d.ShareTransaction(ctx, func(tx *ShareTx) error {
		return tx.PutObject("fresh-obj", "snapshot", "actor-a", expires, map[string]string{"v": "ok"})
	}); err != nil {
		t.Fatalf("PutObject blocked by expired objects: %v", err)
	}

	if err := d.ShareTransaction(ctx, func(tx *ShareTx) error {
		return tx.PutObject("fresh-obj", "snapshot", "actor-b", expires.Add(time.Minute), map[string]string{"v": "hijack"})
	}); err == nil {
		t.Fatal("cross-actor PutObject succeeded over actor-a's live object")
	}

	if err := d.ShareTransaction(ctx, func(tx *ShareTx) error {
		return tx.PutObject("fresh-obj", "preview", "actor-a", expires.Add(time.Minute), map[string]string{"v": "wrong-kind"})
	}); err == nil {
		t.Fatal("cross-kind PutObject succeeded over live snapshot object")
	}

	var got map[string]string
	if err := d.ShareTransaction(ctx, func(tx *ShareTx) error {
		return tx.Object("fresh-obj", "snapshot", "actor-a", &got)
	}); err != nil {
		t.Fatalf("Object(fresh-obj): %v", err)
	}
	if got["v"] != "ok" {
		t.Fatalf("stored value = %q, want ok", got["v"])
	}
}
