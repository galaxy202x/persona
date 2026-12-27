package healthstatus

import (
	"context"
	"sync"
	"time"
)

// featureWait is how long an answer waits for a new feature list when it has a good one, firstWait when it has none.
const (
	featureWait = 250 * time.Millisecond
	firstWait   = 750 * time.Millisecond
)

// ownerWithin is the limit of one read of the default manager.
const ownerWithin = 3 * time.Second

// FeatureList is the Hub's feature list as an answer about liveness needs it: at once. Working it out reads the default
// manager from the database, and one that hangs would hold up the answer until callers take the Hub for gone: the
// updater goes back to the version before, managers and computers reconnect. The zero FeatureList is ready to use.
type FeatureList struct {
	mu      sync.Mutex
	last    []string      // the last good list; nil: none yet
	reading chan struct{} // closed when the read under way ends; nil: none is
}

// Soon asks for the list at once: the one features works out now or, when that takes too long or fails, the last good
// one, nil when there is none. features cannot say that it failed: it takes another manager for the default one, or
// leaves flags out. So a list counts as good when owner, the read of the default manager, says the same before and
// after it; a failure only in between passes, and the next list corrects it. One read runs at a time: while it hangs,
// the answers that come meanwhile wait for the same one.
func (l *FeatureList) Soon(owner func(context.Context) (string, error), features func() []string) func(context.Context) []string {
	return func(ctx context.Context) []string { return l.soon(ctx, owner, features) }
}

func (l *FeatureList) soon(ctx context.Context, owner func(context.Context) (string, error), features func() []string) []string {
	l.mu.Lock()
	done := l.reading
	if done == nil {
		done = make(chan struct{})
		l.reading = done
		go func() {
			list := GoodList(owner, features)
			l.mu.Lock()
			if list != nil {
				l.last = list
			}
			l.reading = nil
			l.mu.Unlock()
			close(done)
		}()
	}
	wait := featureWait
	if l.last == nil {
		wait = firstWait
	}
	l.mu.Unlock()
	late := time.NewTimer(wait)
	defer late.Stop()
	select {
	case <-done:
	case <-late.C:
	case <-ctx.Done():
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}

// GoodList is the list features works out now, or nil when it cannot be trusted (Soon says when it counts as good).
func GoodList(owner func(context.Context) (string, error), features func() []string) []string {
	read := func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), ownerWithin)
		defer cancel()
		return owner(ctx)
	}
	before, err := read()
	if err != nil {
		return nil
	}
	list := features()
	if after, err := read(); err != nil || after != before {
		return nil
	}
	return list
}
