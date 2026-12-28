package dbtest

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// CheckStartedSessionSettings compares raw rows before the caller collapses duplicate IDs.
func CheckStartedSessionSettings(t *testing.T, parent pgx.Tx, recent, all, projection string) {
	t.Helper()
	ctx := t.Context()
	tx, err := parent.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		INSERT INTO node_sessions(machine_id, session_id, launcher, started_at, updated_at) VALUES
			('box','overlap','default',now(),now()),
			('box','missing','',now(),now()),
			('box','partial','',now(),now()),
			('box','external','default',now(),now()),
			('box','unknown','',now(),now()),
			('box','updated','default',now()-interval '1 year',now()),
			('box','batch','',now()-interval '1 year',now()-interval '1 year'),
			('box','old','',now()-interval '1 year',now()-interval '1 year');
		INSERT INTO settings(key, value) VALUES
			('node_model.box.overlap','{"launch_transcript":"alias","started_at_unknown":true}'),
			('node_model.box.partial','{"launch_transcript":null}'),
			('node_model.box.external','{"external_resume":true,"launch_transcript":"ignored"}'),
			('node_model.box.unknown','{"started_at_unknown":true}'),
			('nodeXmodel.box.missing',jsonb_build_object('external_resume',true,'pad',repeat('x',8192)))`); err != nil {
		t.Fatal(err)
	}

	const original = `SELECT n.machine_id, origin.id, n.started_at,
			COALESCE((model.value->>'started_at_unknown') = 'true', false)
		FROM candidates n
		LEFT JOIN settings model ON model.key = 'node_model.' || n.machine_id || '.' || n.session_id
		CROSS JOIN LATERAL (VALUES (n.session_id), (model.value->>'launch_transcript')) origin(id)
		WHERE (model.value->>'external_resume') IS DISTINCT FROM 'true'
		AND (n.launcher <> '' OR n.cwd <> '' OR (model.value->>'started_at_unknown') IS DISTINCT FROM 'true')
		AND origin.id <> ''`
	type row struct {
		Machine, ID string
		Started     time.Time
		Unknown     bool
	}
	machines := []string{"box"}
	for _, q := range []struct {
		sql   string
		args  []any
		count int
	}{
		{recent, []any{machines, []string{"overlap", "batch"}, time.Now().Add(-24 * time.Hour)}, 6},
		{all, []any{machines}, 7},
	} {
		read := func(sql string) []row {
			t.Helper()
			rows, err := tx.Query(ctx, sql+" ORDER BY 1,2,3,4", q.args...)
			if err != nil {
				t.Fatal(err)
			}
			out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		want := read(strings.TrimSuffix(q.sql, projection) + original)
		if got := read(q.sql); len(got) != q.count || !slices.Equal(got, want) {
			t.Fatalf("started sessions = %v, original = %v, expected %d rows", got, want, q.count)
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO node_sessions(machine_id,session_id) SELECT 'box', n::text FROM generate_series(1,2000) n;
		INSERT INTO settings(key,value) SELECT 'other.'||n, jsonb_build_object('pad',repeat('x',1200))
			FROM generate_series(1,1000) n;
		ANALYZE node_sessions;
		ANALYZE settings`); err != nil {
		t.Fatal(err)
	}
	type plan struct {
		Relation string  `json:"Relation Name"`
		Rows     float64 `json:"Actual Rows"`
		Width    int     `json:"Plan Width"`
		Output   []string
		Plans    []plan
	}
	settingsScan := func(sql string) plan {
		t.Helper()
		var result []struct{ Plan plan }
		if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, VERBOSE, TIMING OFF, FORMAT JSON) "+sql, machines).Scan(&result); err != nil {
			t.Fatal(err)
		}
		nodes := []plan{result[0].Plan}
		for len(nodes) > 0 {
			node := nodes[0]
			if node.Relation == "settings" {
				return node
			}
			nodes = append(nodes[1:], node.Plans...)
		}
		t.Fatal("missing settings scan")
		return plan{}
	}
	wide := settingsScan(strings.TrimSuffix(all, projection) + original)
	narrow := settingsScan(all)
	t.Logf("settings scan rows/width: %.0f/%d -> %.0f/%d", wide.Rows, wide.Width, narrow.Rows, narrow.Width)
	if narrow.Rows != 4 || narrow.Width >= wide.Width || len(narrow.Output) != 4 {
		t.Fatalf("expected only projected model settings, got %+v", narrow)
	}
	output := strings.Join(narrow.Output, " ")
	for _, field := range []string{"started_at_unknown", "launch_transcript", "external_resume"} {
		if !strings.Contains(output, "'"+field+"'") {
			t.Fatalf("missing %s in settings scan: %v", field, narrow.Output)
		}
	}
}
