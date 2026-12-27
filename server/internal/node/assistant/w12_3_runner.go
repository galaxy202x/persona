// Wave 12-3 runner process-cache proxy and process-exit wait policy. The node
// root owns runnerProcess state, the process group and the OS command; this
// package keeps the cache keepalive protocol, the local gate-env rewrite and
// the bounded SIGTERM/SIGKILL wait loop behind narrow ports.
package assistant

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// W123RunnerCacheTransport is the runnerProcess state the cache proxy reads and
// mutates. Every method keeps the same locking the root runnerProcess had.
type W123RunnerCacheTransport interface {
	// W123CacheClient returns the control client under r.mu for a protocol send.
	W123CacheClient() *noderunner.Client
	// W123CacheClientUnlocked returns the client for a non-locking close check.
	W123CacheClientUnlocked() *noderunner.Client
	// W123CacheDone closes when the runner event reader has ended.
	W123CacheDone() <-chan struct{}
	// W123CacheHandedOff reports a hot-exit handover that ended this reader.
	W123CacheHandedOff() bool
	// W123CacheBeginRetire marks the runner as stopping.
	W123CacheBeginRetire()
	// W123CacheDiscarded reports the last cache event's discarded flag.
	W123CacheDiscarded() bool
	// W123CacheTripped reports whether the cache trip fired once.
	W123CacheTripped() bool
	// W123CacheTickStart performs the locked nil-client check, sequence bump and
	// pending-token registration as one critical section. ok is false when the
	// client is already gone.
	W123CacheTickStart() (client *noderunner.Client, token string, ch chan struct{}, ok bool)
	// W123CacheTickEnd removes the pending token after the tick wait ends.
	W123CacheTickEnd(token string)
}

// W123RunnerCache is the node-side cache keepalive proxy for a hosted runner.
type W123RunnerCache struct {
	tr   W123RunnerCacheTransport
	base string
}

// NewW123RunnerCache builds the proxy for a runner and its announced cache base.
func NewW123RunnerCache(tr W123RunnerCacheTransport, base string) *W123RunnerCache {
	return &W123RunnerCache{tr: tr, base: base}
}

// BaseURL returns the local cache base address.
func (p *W123RunnerCache) BaseURL() string { return p.base }

func (p *W123RunnerCache) send(c runnerproto.CacheControl) {
	client := p.tr.W123CacheClient()
	if client != nil {
		data, _ := json.Marshal(c)
		_ = client.Send(runnerproto.Request{Type: runnerproto.RequestCache, Data: data})
	}
}

// Input sends an input-cache notification.
func (p *W123RunnerCache) Input() { p.send(runnerproto.CacheControl{Action: "input"}) }

// Confirm sends a cache confirm for a message id.
func (p *W123RunnerCache) Confirm(id string) {
	p.send(runnerproto.CacheControl{Action: "confirm", Message: id})
}

// Forget sends a cache forget notification.
func (p *W123RunnerCache) Forget() { p.send(runnerproto.CacheControl{Action: "forget"}) }

// Close asks the runner to close its cache listener and waits for the reader.
func (p *W123RunnerCache) Close() {
	if p.tr.W123CacheClientUnlocked() == nil || p.tr.W123CacheHandedOff() {
		return
	}
	p.tr.W123CacheBeginRetire()
	p.send(runnerproto.CacheControl{Action: "close"})
	select {
	case <-p.tr.W123CacheDone():
	case <-time.After(10 * time.Second):
	}
}

// CloseListener asks the runner to stop its cache listener.
func (p *W123RunnerCache) CloseListener() {
	p.send(runnerproto.CacheControl{Action: "close-listener"})
}

// Discarded reports whether the runner discarded the cache base.
func (p *W123RunnerCache) Discarded() bool { return p.tr.W123CacheDiscarded() }

// Tripped reports whether the cache circuit tripped.
func (p *W123RunnerCache) Tripped() bool { return p.tr.W123CacheTripped() }

// Tick sends one keepalive tick and waits for its acknowledgement or timeout.
func (p *W123RunnerCache) Tick(ctx context.Context, now time.Time, policy *assistantwire.CacheKeepalive, idle bool) {
	client, token, ch, ok := p.tr.W123CacheTickStart()
	if !ok {
		return
	}
	defer p.tr.W123CacheTickEnd(token)
	data, _ := json.Marshal(runnerproto.CacheControl{Action: "tick", Now: now, Policy: policy, Idle: idle})
	if client.Send(runnerproto.Request{Type: runnerproto.RequestCache, Token: token, Data: data}) != nil {
		return
	}
	timer := time.NewTimer(2*time.Minute + 10*time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-p.tr.W123CacheDone():
	case <-ctx.Done():
	case <-timer.C:
	}
}

// W123RunnerGateEnv rewrites the local gate-proxy base in environment entries
// whose http host equals local; credentials never enter runner resources.
func W123RunnerGateEnv(env []string, base string, local string) []string {
	out := append([]string(nil), env...)
	for i, entry := range out {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		u, err := url.Parse(v)
		if err == nil && u.Scheme == "http" && u.Host == local {
			out[i] = k + "=" + base + u.RequestURI()
		}
	}
	return out
}

// W123WaitProc is the stop-and-wait surface of one assistant process.
type W123WaitProc interface {
	// W123ExitedChan closes after the process is reaped.
	W123ExitedChan() <-chan struct{}
	// W123Alive reports whether the process is still running.
	W123Alive() bool
	// W123KillGroup force-stops the process group (runner signal or OS group).
	W123KillGroup()
}

// W123WaitExited waits up to within for every procs process to exit and returns
// those still running. exited closes only after cmd.Wait reaps it, so a
// still-running process's pid/group cannot have been reused.
func W123WaitExited(procs []W123WaitProc, within time.Duration) (left []W123WaitProc) {
	if len(procs) == 0 {
		return nil
	}
	timer := time.NewTimer(within)
	defer timer.Stop()
	for i, p := range procs {
		select {
		case <-p.W123ExitedChan():
		case <-timer.C:
			for _, q := range procs[i:] {
				if q.W123Alive() {
					left = append(left, q)
				}
			}
			return left
		}
	}
	return nil
}

// W123StopAndWait kills the groups of processes that outlive grace and waits
// again up to killWait, returning the number still running after SIGKILL.
func W123StopAndWait(procs []W123WaitProc, grace, killWait time.Duration) int {
	left := W123WaitExited(procs, grace)
	for _, p := range left {
		p.W123KillGroup()
	}
	return len(W123WaitExited(left, killWait))
}

// W123RunnerAttachSink is the runnerProcess state the attach event loop drives.
type W123RunnerAttachSink interface {
	W123AttachInit(c *noderunner.Client, meta runnerproto.Metadata, base uint64)
	W123HandedOff() bool
	W123BeginRetire()
	W123ForgetInput()
	W123StreamCloseWrite()
	W123WaitPrepared()
	W123FinishChild()
	W123Retire()
	W123Cleanup()
	W123CloseDone()
	W123RecordReadError(err error)
	W123CacheEvent(token string, discarded, tripped bool) (ch chan struct{}, onTrip func())
	W123StreamHand(stderr bool, seq uint64, data []byte) error
	W123SignalForce(force bool) error
	W123RecordExit(code int, message string)
	W123CacheBase() string
	W123RecordProtocolError()
	W123ChildFinished() bool
	W123Done() <-chan struct{}
	W123MarkHandedOff() bool
	W123Client() *noderunner.Client
	W123StreamSettle(deadline time.Time)
	W123StreamHalt()
	W123StreamCursor() uint64
}

// W123RunnerAttach makes c the runner's control connection and reads its
// events, the first one after cursor base. It owns the reader goroutine.
func W123RunnerAttach(sink W123RunnerAttachSink, c *noderunner.Client, meta runnerproto.Metadata, base uint64) {
	sink.W123AttachInit(c, meta, base)
	go func() {
		defer func() {
			if sink.W123HandedOff() {
				// The runner, its CLI and its names belong to the next node process now: no exit, no stop, no cleanup
				// of anything but this process's own gate listener and ownership.
				_ = c.Close()
				sink.W123Cleanup()
				sink.W123CloseDone()
				return
			}
			sink.W123BeginRetire()
			sink.W123ForgetInput()
			sink.W123StreamCloseWrite()
			_ = c.Close()
			sink.W123WaitPrepared()
			sink.W123FinishChild()
			sink.W123Retire() // after finishChild: no record write of this runner follows (handoverCapable)
			// A lost control stream can end before its child. Keep the launch slot through child cleanup.
			sink.W123Cleanup()
			sink.W123CloseDone()
		}()
		heartbeat := time.NewTicker(30 * time.Second)
		defer heartbeat.Stop()
		heartbeatDone := make(chan struct{})
		defer close(heartbeatDone)
		go func() {
			for {
				select {
				case <-heartbeat.C:
					_ = c.Send(runnerproto.Request{Type: runnerproto.RequestHeartbeat})
				case <-heartbeatDone:
					return
				}
			}
		}()
		for {
			event, err := c.Next()
			if sink.W123HandedOff() {
				return
			}
			if err != nil {
				sink.W123RecordReadError(err)
				return
			}
			switch event.Type {
			case runnerproto.EventCache:
				ch, onTrip := sink.W123CacheEvent(event.Token, event.Discarded, event.Tripped)
				if ch != nil {
					close(ch)
				}
				if onTrip != nil {
					onTrip()
				}
			case runnerproto.EventOutput:
				if err = sink.W123StreamHand(event.Stream == "stderr", event.Seq, append(event.Data, '\n')); err != nil {
					if !sink.W123HandedOff() {
						_ = sink.W123SignalForce(true)
					}
					return
				}
			case runnerproto.EventExit:
				sink.W123BeginRetire()
				sink.W123RecordExit(event.ExitCode, event.Message)
				// Let a final result already in the reader win. A confirmed child exit does
				// not depend on runner cleanup, which still owns the launch slot.
				sink.W123StreamSettle(time.Now().Add(time.Second))
				sink.W123FinishChild()
				if sink.W123CacheBase() == "" {
					return
				}
				sink.W123Retire() // only its cache goes on: nothing to hand over any more
			// Keep reading cache acknowledgements after the CLI is released.
			case runnerproto.EventError:
				sink.W123RecordProtocolError()
				return
			}
		}
	}()
}

// W123RunnerHandOff leaves the runner, its CLI and its journal running for the
// next node process and stops this one reading it. It returns the applied
// cursor the next process re-dials with, and false when there is nothing to
// hand over: the CLI already ended, or the control connection is gone.
func W123RunnerHandOff(sink W123RunnerAttachSink, within time.Duration) (uint64, bool) {
	if sink.W123Client() == nil || sink.W123ChildFinished() {
		return 0, false
	}
	select {
	case <-sink.W123Done():
		return 0, false // the event reader had already ended: the runner is gone or failed
	default:
	}
	if sink.W123MarkHandedOff() {
		return 0, false
	}
	deadline := time.Now().Add(within)
	_ = sink.W123Client().Close()
	timer := time.NewTimer(within)
	select {
	case <-sink.W123Done():
	case <-timer.C:
	}
	timer.Stop()
	sink.W123StreamSettle(deadline) // the readers finish the lines they hold, so those count as applied
	sink.W123StreamHalt()
	return sink.W123StreamCursor(), true
}

// SignalStop stops a runner or direct child. An interactive shell in its
// startup files ignores TERM and could launch the assistant after teardown.
func SignalStop(force, runner bool, exited <-chan struct{}, signal func(bool)) {
	signal(force)
	if !force && (runner || exited != nil) {
		go func() {
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			select {
			case <-exited:
			case <-timer.C:
				signal(true)
			}
		}()
	}
}
