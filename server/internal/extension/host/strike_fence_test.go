package host

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// makePipeSession constructs a real rpc.Peer backed by in-memory pipes and returns the session,
// a channel carrying each incoming raw JSON request line from the host, and a writer to send responses.
func makePipeSession(t *testing.T) (*session, <-chan string, io.Writer, func()) {
	t.Helper()
	hostToPluginR, hostToPluginW := io.Pipe()
	pluginToHostR, pluginToHostW := io.Pipe()

	peer := rpc.New("h", hostToPluginW)
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = peer.Serve(context.Background(), pluginToHostR)
	}()

	reqs := make(chan string, 16)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		sc := bufio.NewScanner(hostToPluginR)
		for sc.Scan() {
			reqs <- sc.Text()
		}
	}()

	lifeCtx, cancelLife := context.WithCancel(context.Background())
	s := &session{peer: peer, run: "run-" + t.Name(), lifetime: lifeCtx}
	cleanup := func() {
		cancelLife()
		_ = hostToPluginW.Close()
		_ = pluginToHostW.Close()
		_ = hostToPluginR.Close()
		_ = pluginToHostR.Close()
		<-serveDone
		<-readDone
	}
	return s, reqs, pluginToHostW, cleanup
}

func newTestProc(callTimeout time.Duration) *Proc {
	return &Proc{
		spec: Spec{
			ID:          "demo",
			Name:        "demo",
			RPC:         true,
			CallTimeout: callTimeout,
			Logf:        func(string, ...any) {},
		},
		done:    make(chan struct{}),
		kick:    make(chan struct{}, 1),
		resetCh: make(chan struct{}, 1),
		change:  make(chan struct{}),
	}
}

// Stale RPC timeouts from a superseded session must not record strikes against or kill a newly started replacement session.
func TestCallTimeoutFromSupersededSessionDoesNotStrikeOrKillReplacement(t *testing.T) {
	p := newTestProc(60 * time.Millisecond)

	s1, reqs1, _, cleanup1 := makePipeSession(t)
	defer cleanup1()
	s2, _, _, cleanup2 := makePipeSession(t)
	defer cleanup2()

	var s1Killed, s2Killed atomic.Int32
	p.mu.Lock()
	p.sess = s1
	p.ready = true
	p.state = StateRunning
	p.kill = func() { s1Killed.Add(1) }
	p.mu.Unlock()

	// Start StrikesToKill concurrent calls against s1 that will block until their per-call timeout.
	var wg sync.WaitGroup
	errs := make([]error, StrikesToKill)
	for i := 0; i < StrikesToKill; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = p.Call(context.Background(), "slow.op", nil, nil)
		}(i)
	}

	// Wait until all calls have been written to s1's pipe (so they have already captured s1).
	for i := 0; i < StrikesToKill; i++ {
		select {
		case <-reqs1:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for call %d on s1", i)
		}
	}

	// Simulate a restart replacing s1 with healthy s2 while s1's calls are still awaiting timeout.
	p.mu.Lock()
	p.sess = s2
	p.ready = true
	p.strikes.Reset()
	p.kill = func() { s2Killed.Add(1) }
	p.mu.Unlock()

	wg.Wait()
	for i, err := range errs {
		if err == nil {
			t.Fatalf("call %d unexpectedly succeeded", i)
		}
	}

	if got := s2Killed.Load(); got != 0 {
		t.Fatalf("stale timeouts from superseded session s1 killed replacement session s2 (%d times)", got)
	}
	p.mu.Lock()
	s2Strikes := p.strikes.Count()
	p.mu.Unlock()
	if s2Strikes != 0 {
		t.Fatalf("stale timeouts from superseded session s1 polluted s2 strikes: got %d, want 0", s2Strikes)
	}
}

// A late successful RPC reply from a superseded session must not reset consecutive timeout strikes accumulated on the active session.
func TestCallSuccessFromSupersededSessionDoesNotResetReplacementStrikes(t *testing.T) {
	p := newTestProc(500 * time.Millisecond)

	s1, reqs1, resp1W, cleanup1 := makePipeSession(t)
	defer cleanup1()
	s2, _, _, cleanup2 := makePipeSession(t)
	defer cleanup2()

	p.mu.Lock()
	p.sess = s1
	p.ready = true
	p.state = StateRunning
	p.kill = func() {}
	p.mu.Unlock()

	callDone := make(chan error, 1)
	go func() {
		callDone <- p.Call(context.Background(), "late.ok", nil, nil)
	}()

	var req struct {
		ID string `json:"id"`
	}
	select {
	case line := <-reqs1:
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			t.Fatalf("unmarshal request: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for request on s1")
	}

	// Replace s1 with s2 and record genuine timeout strikes on s2.
	p.mu.Lock()
	p.sess = s2
	p.ready = true
	p.strikes.Reset()
	p.strikes.RecordFailure(StrikesToKill)
	p.strikes.RecordFailure(StrikesToKill)
	before := p.strikes.Count()
	p.mu.Unlock()

	// Now let s1's stale call succeed.
	reply, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{}})
	if _, err := resp1W.Write(append(reply, '\n')); err != nil {
		t.Fatalf("write reply: %v", err)
	}
	if err := <-callDone; err != nil {
		t.Fatalf("s1 call failed: %v", err)
	}

	p.mu.Lock()
	after := p.strikes.Count()
	p.mu.Unlock()
	if after != before {
		t.Fatalf("late success from superseded session s1 wiped active session s2 strikes: before=%d after=%d", before, after)
	}
}

func TestStrikeFencingAcrossSessionsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := newTestProc(50 * time.Millisecond)

		var (
			sessions     []*session
			activeIdx    = -1
			killsByIdx   []int
			modelStrikes int
		)

		rotate := func() {
			idx := len(sessions)
			s := &session{run: "r"}
			sessions = append(sessions, s)
			killsByIdx = append(killsByIdx, 0)
			activeIdx = idx
			modelStrikes = 0
			p.mu.Lock()
			p.sess = s
			p.strikes.Reset()
			p.kill = func() { killsByIdx[idx]++ }
			p.mu.Unlock()
		}

		rotate()
		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // rotate to a new session
				rotate()
			case 1: // strike against any prior or active session
				target := rapid.IntRange(0, len(sessions)-1).Draw(rt, "target")
				killsBefore := killsByIdx[activeIdx]
				p.strike(sessions[target], "timeout")
				if target == activeIdx {
					modelStrikes++
					if modelStrikes >= StrikesToKill {
						modelStrikes = 0
						if killsByIdx[activeIdx] != killsBefore+1 {
							rt.Fatalf("active session strike threshold did not kill: before=%d after=%d", killsBefore, killsByIdx[activeIdx])
						}
					} else if killsByIdx[activeIdx] != killsBefore {
						rt.Fatalf("active session killed prematurely at %d strikes", modelStrikes)
					}
				} else if killsByIdx[activeIdx] != killsBefore {
					rt.Fatalf("stale session %d strike killed active session %d", target, activeIdx)
				}
			case 2: // clearStrikes from any prior or active session
				target := rapid.IntRange(0, len(sessions)-1).Draw(rt, "target")
				p.clearStrikes(sessions[target])
				if target == activeIdx {
					modelStrikes = 0
				}
			case 3: // teardown active session (p.sess = nil) and verify late strikes are ignored
				p.mu.Lock()
				p.sess = nil
				p.kill = nil
				p.strikes.Reset()
				p.mu.Unlock()
				target := rapid.IntRange(0, len(sessions)-1).Draw(rt, "target")
				p.strike(sessions[target], "after teardown")
				p.clearStrikes(sessions[target])
				rotate()
			}

			p.mu.Lock()
			got := p.strikes.Count()
			p.mu.Unlock()
			if got != modelStrikes {
				rt.Fatalf("step %d: strikes=%d, want %d (active=%d)", step, got, modelStrikes, activeIdx)
			}
		}
	})
}
