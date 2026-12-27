package db

import (
	"context"
	"fmt"
	"testing"
)

// Paging by position reaches every capture once, also when several share an instant and when new ones arrive meanwhile.
func TestCapturesPageBeforeAPosition(t *testing.T) {
	d, ctx := open(t), context.Background() // the cleanup runs after t.Context ends
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := d.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM assistant_captures`)
	t.Cleanup(func() { exec(`DELETE FROM assistant_captures`) })
	const total = 205
	exec(`INSERT INTO assistant_captures (id, client_id, source, kind, text, created_at)
		SELECT 'cap_page' || lpad(i::text, 4, '0'), 'page-client-' || i, 'web', 'text', 'note',
			timestamptz '2026-12-01 08:00:00.123456Z' + (i / 4) * interval '1 microsecond' FROM generate_series(1, $1) i`, total)

	seen := map[string]bool{}
	var last Capture
	for page := 0; ; page++ {
		rows, err := d.Captures(ctx, CaptureFilter{Limit: 10, BeforeAt: last.CreatedAt, BeforeID: last.ID})
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if seen[row.ID] {
				t.Fatalf("page %d repeats %s", page, row.ID)
			}
			seen[row.ID] = true
			last = row
		}
		if len(rows) < 10 {
			break
		}
		exec(`INSERT INTO assistant_captures (id, client_id, source, kind, text) VALUES ($1, $1, 'web', 'text', 'newer')`,
			fmt.Sprintf("cap_newer%04d", page))
	}
	if len(seen) != total {
		t.Fatalf("read %d captures, want %d", len(seen), total)
	}
}
