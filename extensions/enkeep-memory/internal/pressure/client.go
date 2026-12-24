// Package pressure makes background work give way to the host's foreground: it reads the hub's advised pressure
// tier through the typed Hub.HostPressure (docs/extensions/extensions.md, "Host pressure: host.pressure") and, at
// the safe points of a pass, slows it down or parks it until the host has room again. A wait too long to sit out in
// place suspends the pass, to be run again later.
//
// Reading fails open: a hub without the method, a failed or slow call and a tier this build does not know all read
// as L0, so a pass never stops because the pressure could not be read.
package pressure

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// Tier is the hub's advised level; the hub debounces it, so it is taken as it comes.
type Tier int

const (
	L0 Tier = iota // normal
	L1             // light pressure: fewer model calls at once, longer gaps
	L2             // high pressure: batch reading, new model calls and batch writes wait
)

func (t Tier) String() string {
	switch t {
	case L1:
		return "L1"
	case L2:
		return "L2"
	}
	return "L0"
}

// Reading is what a pass acts on. The zero value is L0.
type Reading struct {
	Tier       Tier
	Reasons    []string
	RetryAfter time.Duration // the hub's hint; 0: none
}

// Source gives the current reading. It never fails: what cannot be read is L0.
type Source interface {
	Read(ctx context.Context) Reading
}

// PressureFunc reads the hub's current pressure grade: ext.Hub.HostPressure, which already fails open (an older
// hub without host.pressure and a tier this SDK does not know read as L0 with no error).
type PressureFunc func(ctx context.Context) (ext.Pressure, error)

// Defaults of a Client.
const (
	DefaultTTL      = 1500 * time.Millisecond // a reading is reused this long
	DefaultTimeout  = time.Second             // a slower answer reads as L0
	DefaultCooldown = 5 * time.Minute         // a hub without the method is asked again only after this
)

// Bounds on what is kept of an answer.
const (
	maxReasons      = 8
	maxReasonBytes  = 32
	maxRetryAfterMS = int64(time.Hour / time.Millisecond)
)

// Client reads host pressure with a short cache; concurrent readers share one call. Safe for concurrent use.
type Client struct {
	HostPressure PressureFunc
	Logf         func(format string, args ...any)
	Now          func() time.Time
	TTL          time.Duration // ≤0: DefaultTTL
	Timeout      time.Duration // ≤0: DefaultTimeout
	Cooldown     time.Duration // ≤0: DefaultCooldown

	mu          sync.Mutex
	last        Reading
	lastAt      time.Time
	unsupported time.Time // no call before this: the hub does not have the method
	quiet       time.Time // no failure log before this
	inflight    *flight
}

type flight struct {
	done    chan struct{}
	reading Reading
}

// NewClient is a client over the hub's typed pressure call (ext.Hub.HostPressure) with the defaults.
func NewClient(hostPressure PressureFunc, logf func(format string, args ...any)) *Client {
	return &Client{HostPressure: hostPressure, Logf: logf}
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func orDefault(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Peek is the cached reading without a call; fresh is false when Read would have to ask the hub.
func (c *Client) Peek() (r Reading, fresh bool) {
	if c == nil || c.HostPressure == nil {
		return Reading{}, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if now.Before(c.unsupported) {
		return Reading{}, true
	}
	if !c.lastAt.IsZero() && now.Sub(c.lastAt) < orDefault(c.TTL, DefaultTTL) {
		return c.last, true
	}
	return Reading{}, false
}

// Read answers from the cache or asks the hub once for everyone waiting. A done ctx returns L0 at once.
func (c *Client) Read(ctx context.Context) Reading {
	if c == nil || c.HostPressure == nil || ctx.Err() != nil {
		return Reading{}
	}
	c.mu.Lock()
	now := c.now()
	if now.Before(c.unsupported) {
		c.mu.Unlock()
		return Reading{}
	}
	if !c.lastAt.IsZero() && now.Sub(c.lastAt) < orDefault(c.TTL, DefaultTTL) {
		r := c.last
		c.mu.Unlock()
		return r
	}
	f := c.inflight
	if f == nil {
		f = &flight{done: make(chan struct{})}
		c.inflight = f
		// Detached from the asking context: one caller giving up must not spoil the answer for the others.
		go c.fetch(context.WithoutCancel(ctx), f)
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.reading
	case <-ctx.Done():
		return Reading{}
	}
}

func (c *Client) fetch(ctx context.Context, f *flight) {
	ctx, cancel := context.WithTimeout(ctx, orDefault(c.Timeout, DefaultTimeout))
	defer cancel()
	p, err := c.ask(ctx)

	var r Reading
	problem, absent := "", false
	switch {
	case err != nil && unsupported(err):
		problem, absent = "the hub has no "+ext.MethodHostPressure+": "+err.Error(), true
	case err != nil:
		problem = ext.MethodHostPressure + " failed: " + err.Error()
	case slices.Contains(p.Reasons, ext.PressureReasonUnsupported):
		// Hub.HostPressure reads a hub without host.pressure as L0 with reason "unsupported" and no error.
		problem, absent = "the hub has no "+ext.MethodHostPressure+": "+ext.PressureReasonUnsupported, true
	case slices.Contains(p.Reasons, ext.PressureReasonUnknownTier):
		// The typed call already read the unknown tier as L0 and cleared RetryAfterMS; act on that L0.
		problem = ext.MethodHostPressure + " answered an unknown tier: " + ext.PressureReasonUnknownTier
		r, _ = reading(p)
	default:
		var known bool
		if r, known = reading(p); !known {
			problem = ext.MethodHostPressure + " answered a tier this build does not know"
		}
	}

	c.mu.Lock()
	now := c.now()
	c.last, c.lastAt = r, now
	if absent {
		c.unsupported = now.Add(orDefault(c.Cooldown, DefaultCooldown))
	}
	logIt := problem != "" && !now.Before(c.quiet)
	if logIt {
		c.quiet = now.Add(orDefault(c.Cooldown, DefaultCooldown))
	}
	f.reading = r
	c.inflight = nil
	c.mu.Unlock()
	close(f.done)

	if logIt && c.Logf != nil {
		c.Logf("host pressure unavailable, running as L0: %s", problem)
	}
}

// ask makes the typed call (Hub.HostPressure). A panic in the transport is an error like any other: reading
// pressure must never take the process down.
func (c *Client) ask(ctx context.Context) (p ext.Pressure, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("call panicked: %v", r)
		}
	}()
	return c.HostPressure(ctx)
}

// unsupported says whether err means this hub does not serve the method (or does not serve it to extensions), so
// asking again soon is pointless.
func unsupported(err error) bool {
	var coded *ext.Error
	if errors.As(err, &coded) {
		switch coded.Code {
		case "unknown_method", "method_not_found", "unimplemented", "unsupported", "permission_denied":
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	for _, m := range []string{"unknown_method", "unknown method", "method not found", "method_not_found", "unimplemented",
		"not implemented", "permission_denied", "permission denied"} {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}

// reading keeps what a pass acts on; known is false for a tier this build does not know (read as L0). The SDK's
// own sentinel reasons ("unsupported", "unknown_tier") are not host signals and are left out.
func reading(p ext.Pressure) (r Reading, known bool) {
	switch p.Tier {
	case ext.PressureL0:
		r.Tier = L0
	case ext.PressureL1:
		r.Tier = L1
	case ext.PressureL2:
		r.Tier = L2
	default:
		return Reading{}, false
	}
	for _, reason := range p.Reasons {
		if reason == ext.PressureReasonUnsupported || reason == ext.PressureReasonUnknownTier {
			continue
		}
		if reason = clip(reason); reason != "" && !slices.Contains(r.Reasons, reason) && len(r.Reasons) < maxReasons {
			r.Reasons = append(r.Reasons, reason)
		}
	}
	if p.RetryAfterMS > 0 {
		r.RetryAfter = time.Duration(min(p.RetryAfterMS, maxRetryAfterMS)) * time.Millisecond
	}
	return r, true
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxReasonBytes {
		s = strings.ToValidUTF8(s[:maxReasonBytes], "")
	}
	return s
}
