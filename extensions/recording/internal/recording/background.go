package recordingext

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
)

const (
	backgroundMinutes = 2
	backgroundTitles  = 2
	backgroundRecaps  = 1
	backgroundPoll    = 2 * time.Minute
)

// backgroundWriters is the durable work. Every operation derives its
// queue from committed recording state, so a process restart is just another
// scan and does not need an in-memory job journal.
type backgroundWriters interface {
	WriteMinutes(ctx context.Context, max int) (int, error)
	TitleRecordings(ctx context.Context, max int) (int, error)
	WriteDayRecaps(ctx context.Context, max int) (int, error)
	PushDayRecaps(ctx context.Context, max int) (int, error)
}

// backgroundRunner does it in two lanes, each one round at a time: live titles, a short call each, never wait for a long
// meeting's minutes, which can take the model most of an hour.
type backgroundRunner struct {
	writers    backgroundWriters
	before     func(context.Context) // what every round starts with, when set
	wake       chan struct{}
	wakeTitles chan struct{}
	ticks      <-chan time.Time

	mu     sync.Mutex
	paused bool
	active int
	idle   chan struct{}
}

func newBackgroundRunner(writers backgroundWriters, ticks <-chan time.Time) *backgroundRunner {
	return &backgroundRunner{
		writers:    writers,
		wake:       make(chan struct{}, 1),
		wakeTitles: make(chan struct{}, 1),
		ticks:      ticks,
		idle:       closedIdle(),
	}
}

func closedIdle() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// wake coalesces any number of KB change notifications into at most one
// additional scan of each lane.
func (r *backgroundRunner) wakeUp() {
	for _, wake := range []chan struct{}{r.wake, r.wakeTitles} {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (r *backgroundRunner) start(ctx context.Context) {
	r.wakeUp()
	go r.loop(ctx, r.wake, r.run)
	go r.loop(ctx, r.wakeTitles, r.runTitles)
	go r.poll(ctx)
}

func (r *backgroundRunner) loop(ctx context.Context, wake <-chan struct{}, run func(context.Context)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			run(ctx)
		}
	}
}

func (r *backgroundRunner) poll(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.ticks:
			r.wakeUp()
		}
	}
}

// run is one round of the minutes and recaps.
func (r *backgroundRunner) run(ctx context.Context) {
	r.round(ctx, func() {
		// Each has its own bounded batch. One model/KB failure does not stop
		// the other durable queues; the next wake or two-minute poll retries it.
		_, _ = r.writers.WriteMinutes(ctx, backgroundMinutes)
		_, _ = r.writers.WriteDayRecaps(ctx, backgroundRecaps)
		_, _ = r.writers.PushDayRecaps(ctx, backgroundRecaps)
	})
}

// runTitles is one round of the live titles.
func (r *backgroundRunner) runTitles(ctx context.Context) {
	r.round(ctx, func() { _, _ = r.writers.TitleRecordings(ctx, backgroundTitles) })
}

func (r *backgroundRunner) round(ctx context.Context, work func()) {
	r.mu.Lock()
	if r.paused || ctx.Err() != nil {
		r.mu.Unlock()
		return
	}
	r.active++
	if r.active == 1 {
		r.idle = make(chan struct{})
	}
	r.mu.Unlock()
	defer r.finish()
	if r.before != nil {
		r.before(ctx)
	}
	work()
}

func (r *backgroundRunner) finish() {
	r.mu.Lock()
	r.active--
	if r.active == 0 {
		close(r.idle)
	}
	r.mu.Unlock()
}

// drain prevents new rounds and waits for the current bounded round of each lane.
func (r *backgroundRunner) drain(ctx context.Context) error {
	r.mu.Lock()
	r.paused = true
	idle := r.idle
	r.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *backgroundRunner) resume() {
	r.mu.Lock()
	r.paused = false
	r.mu.Unlock()
	// Re-scan after a canceled drain so a wake consumed while paused is not
	// lost. This remains a coalesced notification.
	r.wakeUp()
}

func (r *backgroundRunner) status() (paused bool, active int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paused, r.active
}

var _ backgroundWriters = (*summarywriter.Service)(nil)
