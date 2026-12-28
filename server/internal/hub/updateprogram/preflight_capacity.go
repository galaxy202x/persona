package updateprogram

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// warnPoolCapacity is advisory. The running Hub knows its own limits and the
// server's current occupancy, but a candidate can have different pool sizes.
func warnPoolCapacity(ctx context.Context, cfg *DatabaseConfig, read func(context.Context) (db.PoolCapacity, error), logf func(string, ...any)) {
	if ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	c, err := read(ctx)
	if err != nil || c.MaxConnections <= 0 {
		return // A driver error can include connection details.
	}

	// Other clients may already include every Manager connection. Compare
	// the two estimates independently so those slots never count twice.
	child := sharedChildBudget(cfg)
	if c.Headroom() > 0 && int64(c.MaxConnections-c.Reserved-c.Wanted) > child {
		return
	}
	logf("update: PostgreSQL may have no spare ordinary connection for upgrade work at full pool usage "+
		"(max_connections=%d, reserved=%d, open=%d, Hub open=%d, Hub limit=%d, child Manager budget counted=%d). "+
		"Check pool limits and server capacity before switching.", c.MaxConnections, c.Reserved, c.InUse, c.Ours, c.Wanted, child)
}

// Only a child inherits our settings. A named, moved database derives its
// address from the Hub. Do not guess the location of a separate URL.
func sharedChildBudget(cfg *DatabaseConfig) int64 {
	if cfg == nil || cfg.Dir == "" || !cfg.AssistantStartsBuiltin || cfg.AssistantExternal || cfg.AssistantServiceBound {
		return 0
	}
	own := managerconf.ReadOwnDatabase(cfg.Dir)
	if own.Moved.IsZero() || own.Name == "" {
		return 0
	}
	limits, err := db.ManagerPoolLimitsFromLookup(identity.Getenv)
	if err != nil {
		return 0
	}
	var total int64
	for _, limit := range limits {
		total += int64(limit)
	}
	return total
}
