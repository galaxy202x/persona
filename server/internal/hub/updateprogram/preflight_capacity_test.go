package updateprogram

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/managerconf"
	"pgregory.net/rapid"
)

func sharedBudgetFixture(t *testing.T) string {
	t.Helper()
	for _, role := range []string{"FOREGROUND", "BACKGROUND", "CONTROL", "LEASE", "EXTENSION", "SEND"} {
		t.Setenv("PERSONA_MANAGER_DB_"+role+"_CONNS", "2")
	}
	dir := t.TempDir()
	if err := managerconf.WriteOwnDatabase(dir, managerconf.OwnDatabase{Name: "fixture", Moved: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPreflightConnectionBudget(t *testing.T) {
	dir := sharedBudgetFixture(t)
	shared := &DatabaseConfig{Dir: dir, AssistantStartsBuiltin: true}
	separate := &DatabaseConfig{Dir: t.TempDir(), AssistantStartsBuiltin: true}
	if err := managerconf.WriteOwnDatabase(separate.Dir, managerconf.OwnDatabase{Container: "fixture", URL: "private", Moved: time.Now()}); err != nil {
		t.Fatal(err)
	}
	service := &DatabaseConfig{Dir: dir, AssistantServiceBound: true}
	for _, tc := range []struct {
		name      string
		cfg       *DatabaseConfig
		max, open int
		want      bool
	}{
		// Three slots reserved, two Hub sessions open, ten allowed.
		{"live exact fit", nil, 30, 19, true},
		{"live one spare", nil, 30, 18, false},
		{"quiet child exact fit", shared, 25, 2, true},
		{"quiet child one spare", shared, 26, 2, false},
		{"child already open", shared, 26, 14, false},
		{"other clients dominate", shared, 30, 20, true},
		{"separate server", separate, 25, 2, false},
		{"independent service environment", service, 25, 2, false},
		{"unknown server limit", shared, 0, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log strings.Builder
			warnPoolCapacity(t.Context(), tc.cfg, func(ctx context.Context) (db.PoolCapacity, error) {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > time.Second {
					t.Fatal("unbounded capacity read")
				}
				return db.PoolCapacity{MaxConnections: tc.max, Reserved: 3, InUse: tc.open, Ours: 2, Wanted: 10}, nil
			}, func(format string, args ...any) { fmt.Fprintf(&log, format, args...) })
			if (log.Len() != 0) != tc.want || strings.Contains(log.String(), "private") {
				t.Fatalf("warning wanted %v, got %q", tc.want, log.String())
			}
			if tc.want && tc.cfg == shared && !strings.Contains(log.String(), "budget counted=12") {
				t.Fatalf("missing overridden child budget in %q", log.String())
			}
		})
	}
	t.Setenv("PERSONA_MANAGER_DB_SEND_CONNS", "invalid")
	if sharedChildBudget(shared) != 0 {
		t.Fatal("used a partial Manager budget")
	}
}

// At the warning boundary, the larger of the two estimates must fit with
// one slot left. Neither open Hub sessions nor the child may be counted twice.
func TestRapidPreflightConnectionBoundary(t *testing.T) {
	dir := sharedBudgetFixture(t)
	rapid.Check(t, func(rt *rapid.T) {
		cfg := &DatabaseConfig{Dir: dir, AssistantStartsBuiltin: rapid.Bool().Draw(rt, "child")}
		child := 0
		if cfg.AssistantStartsBuiltin {
			child = 12
		}
		hub := rapid.IntRange(2, 96).Draw(rt, "hub")
		ours := rapid.IntRange(0, hub-1).Draw(rt, "ours")
		other := rapid.IntRange(0, 128).Draw(rt, "other")
		reserved := rapid.IntRange(0, 10).Draw(rt, "reserved")
		spare := rapid.IntRange(-1, 1).Draw(rt, "spare")
		c := db.PoolCapacity{
			MaxConnections: reserved + hub + max(other, child) + spare,
			Reserved:       reserved, Wanted: hub, Ours: ours, InUse: ours + other,
		}
		warnings := 0
		warnPoolCapacity(t.Context(), cfg, func(context.Context) (db.PoolCapacity, error) {
			return c, nil
		}, func(string, ...any) { warnings++ })
		if (spare > 0 && warnings != 0) || (spare <= 0 && warnings != 1) {
			rt.Fatalf("child=%d spare=%d capacity=%+v: %d warnings", child, spare, c, warnings)
		}
	})
}

func TestPreflightConnectionReadIsOptional(t *testing.T) {
	logf := func(string, ...any) { t.Fatal("unexpected capacity log") }
	warnPoolCapacity(t.Context(), nil, func(context.Context) (db.PoolCapacity, error) {
		return db.PoolCapacity{MaxConnections: 10, Wanted: 12}, errors.New("private driver detail")
	}, logf)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	warnPoolCapacity(ctx, nil, func(context.Context) (db.PoolCapacity, error) {
		t.Fatal("probed after cancellation")
		return db.PoolCapacity{}, nil
	}, logf)
}
