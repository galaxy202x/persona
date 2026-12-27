package nodekit

import (
	"context"
	"os"
	"time"
)

// FollowFile calls changed each time a look at path, every poll until ctx ends, finds another size or time than before.
func FollowFile(ctx context.Context, path string, size int64, mod time.Time, poll time.Duration, changed func()) {
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			st, err := os.Stat(path)
			if err == nil && (st.Size() != size || !st.ModTime().Equal(mod)) {
				size, mod = st.Size(), st.ModTime()
				changed()
			}
		}
	}
}
