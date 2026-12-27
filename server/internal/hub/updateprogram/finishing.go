package updateprogram

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// finishDeps are the Hub's own parts of finishing a confirmed update.
type finishDeps struct {
	Dir   string
	Build int64
	Logf  func(string, ...any)
	Text  func(name string) string // a hub-selfupdate text in the owner's language
	// Active reports an update or a confirmation under way: that goroutine finishes its own update.
	Active        func() bool
	Load          func(context.Context) error // reads the settings, which say whether packages are wanted
	EdgeConfirmed func()                      // nil without an Edge
	Publish       func(context.Context, update.Pending) error
	Record        func(context.Context, HistoryRecord) error
	Status        func(why string)
	// Done runs once the record is gone; packagesErr is why the downloads have to stay, if they do.
	Done func(ctx context.Context, p update.Pending, why string, packagesErr error)
}

// FinishDeps configures a Finisher call.
type FinishDeps = finishDeps

// Finisher does the work left after a confirmation: packages, history and cleanup. It works on one update at a time;
// the zero Finisher is ready to use.
type Finisher struct{ mu sync.Mutex }

// FinishingUpdate returns the record of a confirmed update whose packages, history or cleanup are not done yet.
func FinishingUpdate(dir string, status installupgrade.InstallStatus) (update.Pending, bool) {
	f, _ := readRecoveryFacts(dir, status)
	return f.adoption, finishing(f)
}

// Finish does what is left once p is confirmed.
func (f *Finisher) Finish(ctx context.Context, d FinishDeps, p update.Pending) {
	f.mu.Lock()
	defer f.mu.Unlock()
	finish(ctx, d, p)
}

// Resume takes up a confirmed update that a stop or a failure left unfinished. It returns what to tell the owner when
// it is still not done, "" otherwise. The record is read under the lock, so work that has just been completed is not
// done again from an old copy.
func (f *Finisher) Resume(ctx context.Context, d FinishDeps) string {
	if !f.mu.TryLock() {
		return ""
	}
	defer f.mu.Unlock()
	if d.Active() {
		return ""
	}
	status, err := InstallState(d.Dir).Inspect()
	if err != nil {
		return ""
	}
	p, ok := FinishingUpdate(d.Dir, status)
	if !ok || p.ToBuild != d.Build {
		return ""
	}
	return finish(ctx, d, p)
}

// finish can run again for the same update: the adoption record, when p has one, stays until the packages, the
// history and the Web cleanup are done, and the downloads stay with it.
func finish(ctx context.Context, d FinishDeps, p update.Pending) string {
	recorded := update.OwnsAdoption(d.Dir, p)
	var retained error
	if recorded {
		// Unread settings count as "node updates are off", which would skip the packages for good.
		retained = d.Load(ctx)
	}
	if d.EdgeConfirmed != nil {
		d.EdgeConfirmed()
	}
	packagesErr, why := d.Publish(ctx, p), ""
	if packagesErr != nil {
		why = d.Text("err_computer_packages")
		d.Logf("update: Hub confirmed, computer packages retained for recovery: %v", packagesErr)
	}
	err := d.Record(ctx, HistoryRecord{FromVersion: p.FromVersion, ToVersion: p.ToVersion, ToBuild: p.ToBuild, Started: p.Started,
		Ended: time.Now(), Result: "updated", Reason: why, Auto: p.Auto, Source: p.HistorySource(), Commit: p.HistoryCommit(), Backup: p.Backup})
	if recorded {
		retained = errors.Join(retained, err)
		if p.Development == nil { // the next development build brings its own packages
			retained = errors.Join(retained, packagesErr)
		}
	}
	if retained == nil && p.WebPrev != "" && filepath.Dir(p.WebPrev) == filepath.Join(d.Dir, "development") && strings.HasPrefix(filepath.Base(p.WebPrev), "web-previous-") {
		retained = os.RemoveAll(p.WebPrev)
	}
	if retained == nil {
		retained = update.ClearAdoption(d.Dir, p)
	}
	if retained != nil {
		d.Logf("update: %s is confirmed but not finished, its record and downloads are kept for another try: %v", p.ToVersion, retained)
		if why == "" {
			why = d.Text("err_finishing")
		}
		d.Status(why)
		return why
	}
	d.Done(ctx, p, why, packagesErr)
	return ""
}
