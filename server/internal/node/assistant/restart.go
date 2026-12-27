package assistant

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
)

// The manager can already be gone when the node stops its children. Spool
// just the pending stop, never a copy of the session that could undo a newer
// state.load. Each revision has its own file so acknowledging an earlier stop
// cannot remove a later one. The node spool survives binary replacement.
type restartStop struct {
	Session  string
	Started  int64
	Previous int64
	At       int64
}

const restartPrefix = hooks.SpoolFile + ".restart-"

func (r restartStop) name() string {
	return fmt.Sprintf("%s%x-%d", restartPrefix, sha256.Sum256([]byte(r.Session)), r.At)
}

// QueueRestart records a stop before signalling the child. Postgres stores
// launch timestamps at microsecond precision and stop revisions as nanoseconds.
func QueueRestart(dir, id string, started time.Time, previous, at int64) error {
	if dir == "" {
		return nil
	}
	r := restartStop{id, started.UnixMicro(), previous, at}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, r.name()), data)
}

// ReplayRestarts retains unacknowledged deliveries until a later load confirms
// or supersedes them. Only a matching incarnation and stop revision may change.
func ReplayRestarts(dir string, apply func(string, func(time.Time, *proto.StopCause, *int64) bool), logf func(string, ...any)) {
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		logf("read restart spool: %v", err)
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), restartPrefix) || !e.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		var r restartStop
		if err != nil || json.Unmarshal(data, &r) != nil || r.Session == "" || r.name() != e.Name() || r.At <= r.Previous {
			logf("unreadable assistant restart receipt: %s", e.Name())
			continue
		}
		keep := false
		if time.Since(time.Unix(0, r.At)) < hooks.SpoolMaxAge {
			apply(r.Session, func(started time.Time, cause *proto.StopCause, revision *int64) bool {
				keep = started.UnixMicro() == r.Started && *cause == proto.StopUnknown && *revision == r.Previous
				if keep {
					*cause, *revision = proto.StopRestart, r.At
				}
				return keep
			})
		}
		if !keep {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				logf("acknowledge restart: %v", err)
			}
		}
	}
}
