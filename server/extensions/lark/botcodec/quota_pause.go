package botcodec

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"
)

const (
	// CodeMonthlyQuotaExceeded is Feishu/Lark's monthly API call quota exceeded business error code.
	CodeMonthlyQuotaExceeded = 99991403
	// DefaultWriteQPS is the default outbound write token bucket refill rate per app client.
	DefaultWriteQPS = 15.0
	// DefaultWriteBurst is the default outbound write token bucket capacity per app client.
	DefaultWriteBurst = 15
)

var quotaPauseLadder = [...]time.Duration{
	time.Hour,
	2 * time.Hour,
	4 * time.Hour,
	6 * time.Hour,
}

// QuotaPausedError reports that outbound calls are paused after Feishu/Lark reported monthly API quota exhaustion.
// All fields stay unexported to satisfy domain layer guards.
type QuotaPausedError struct {
	code     int
	resumeAt time.Time
}

// Code returns Feishu/Lark's monthly quota business code (99991403).
func (e *QuotaPausedError) Code() int { return e.code }

// ResumeAt returns when the current pause window ends and the next probe call is allowed.
func (e *QuotaPausedError) ResumeAt() time.Time { return e.resumeAt }

func (e *QuotaPausedError) Error() string {
	return fmt.Sprintf("feishu api: %d monthly API quota paused until %s", e.code, e.resumeAt.UTC().Format(time.RFC3339))
}

// QuotaPause pauses outbound Feishu/Lark API calls on monthly quota exhaustion (99991403) with an exponential ladder
// (1h -> 2h -> 4h -> 6h cap). A generation counter ensures an older in-flight success cannot clear a newer pause window.
type QuotaPause struct {
	mu          sync.Mutex
	now         func() time.Time
	pausedUntil time.Time
	attempts    int
	generation  uint64
}

// NewQuotaPause creates a QuotaPause using now (defaults to time.Now when nil).
func NewQuotaPause(now func() time.Time) *QuotaPause {
	return &QuotaPause{now: now}
}

func (p *QuotaPause) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

// Allow checks whether an API call may proceed now. While paused it returns *QuotaPausedError.
// Otherwise it returns the current generation token to pass back to RecordSuccess.
func (p *QuotaPause) Allow() (uint64, error) {
	if p == nil {
		return 0, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.clock().Before(p.pausedUntil) {
		return 0, &QuotaPausedError{code: CodeMonthlyQuotaExceeded, resumeAt: p.pausedUntil}
	}
	return p.generation, nil
}

// RecordSuccess resets the backoff ladder when gen still matches the current generation.
func (p *QuotaPause) RecordSuccess(gen uint64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.generation == gen {
		p.attempts = 0
		p.pausedUntil = time.Time{}
	}
}

// RecordRefusal records a 99991403 refusal and opens the next pause window if none is active.
// opened is true only for the call that opens a new pause window, so callers can log once per window.
func (p *QuotaPause) RecordRefusal() (resumeAt time.Time, opened bool) {
	if p == nil {
		return time.Time{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock()
	if now.Before(p.pausedUntil) {
		return p.pausedUntil, false
	}
	idx := min(p.attempts, len(quotaPauseLadder)-1)
	resumeAt = now.Add(quotaPauseLadder[idx])
	p.attempts++
	p.pausedUntil = resumeAt
	p.generation++
	return resumeAt, true
}

// Remaining returns how long the current pause window has left, or 0 if not paused.
func (p *QuotaPause) Remaining() time.Duration {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if rem := p.pausedUntil.Sub(p.clock()); rem > 0 {
		return rem
	}
	return 0
}

// WritePacer smooths concurrent outbound write calls with a per-client token bucket.
// A non-positive qps disables pacing.
type WritePacer struct {
	mu     sync.Mutex
	qps    float64
	burst  int
	tokens float64
	last   time.Time
	now    func() time.Time
	waitFn func(context.Context, time.Duration) error
}

// NewWritePacer constructs a WritePacer refilling at qps tokens/second up to burst tokens.
// When qps <= 0, pacing is disabled. When qps > 0 and burst <= 0, burst defaults to max(1, int(qps)).
func NewWritePacer(qps float64, burst int, now func() time.Time) *WritePacer {
	if qps <= 0 {
		return &WritePacer{now: now}
	}
	if burst <= 0 {
		burst = max(1, int(qps))
	}
	return &WritePacer{
		qps:   qps,
		burst: burst,
		now:   now,
	}
}

// WithWait overrides the sleep function used when waiting for a token (tests).
func (p *WritePacer) WithWait(waitFn func(context.Context, time.Duration) error) *WritePacer {
	p.mu.Lock()
	p.waitFn = waitFn
	p.mu.Unlock()
	return p
}

func (p *WritePacer) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *WritePacer) refillLocked(now time.Time) {
	if p.last.IsZero() {
		p.last = now
		p.tokens = float64(p.burst)
		return
	}
	if elapsed := now.Sub(p.last).Seconds(); elapsed > 0 {
		p.tokens = min(float64(p.burst), p.tokens+elapsed*p.qps)
		p.last = now
	}
}

// Wait acquires one write token, waiting up to the computed delay while honoring ctx cancellation.
// If ctx ends while waiting, the reserved token is returned to the bucket.
func (p *WritePacer) Wait(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p == nil || p.qps <= 0 {
		return nil
	}
	p.mu.Lock()
	p.refillLocked(p.clock())
	p.tokens--
	if p.tokens >= 0 {
		p.mu.Unlock()
		return nil
	}
	delay := time.Duration(math.Ceil((-p.tokens / p.qps) * float64(time.Second)))
	if delay <= 0 {
		delay = time.Nanosecond
	}
	waitFn := p.waitFn
	p.mu.Unlock()

	if waitFn == nil {
		waitFn = waitTimer
	}
	if err := waitFn(ctx, delay); err != nil {
		p.mu.Lock()
		p.refillLocked(p.clock())
		p.tokens = min(float64(p.burst), p.tokens+1)
		p.mu.Unlock()
		return err
	}
	return nil
}

func waitTimer(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// IsWriteMethod reports whether an HTTP method mutates Feishu/Lark state and should be write-paced.
func IsWriteMethod(method string) bool {
	return method == http.MethodPost || method == http.MethodPatch || method == http.MethodPut || method == http.MethodDelete
}
