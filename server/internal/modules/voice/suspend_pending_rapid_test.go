package voice

import (
	"context"
	"fmt"
	"log"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

// TestSuspendPausePendingTimersProperty exercises randomized delegation, tool-call,
// pause-on-hold, resume, and timer-expiry sequences in a virtual clock bubble and
// verifies that no pending delegation timer survives pause(now).
func TestSuspendPausePendingTimersProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		type opKind int
		const (
			opDelegate opKind = iota
			opPauseHold
			opResumeLive
			opAdvanceShort
			opAdvancePastWait
		)
		nOps := rapid.IntRange(2, 14).Draw(rt, "nOps")
		ops := make([]opKind, nOps)
		for i := range ops {
			ops[i] = opKind(rapid.IntRange(int(opDelegate), int(opAdvancePastWait)).Draw(rt, fmt.Sprintf("op_%d", i)))
		}

		var failMsg string
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var logs syncBuf
			pl := &Plugin{logger: log.New(&logs, "", 0)}
			c := &conversation{
				pl: pl, ctx: ctx, cancel: cancel, version: 2, lang: "en",
				p: &Provider{ID: "rt", Dialect: DialectLive, Tools: new(true)}, w: liveWire{},
				up: &recLink{left: -1}, ready: true, started: true,
				out: make(chan outFrame, 256), wake: make(chan struct{}, 1),
				delegations: map[string]int{}, pending: map[string]*time.Timer{}, unacked: map[string]*sentWords{},
				target: &boundTarget{MachineID: "m", SessionID: "a1", Kind: "agent", Label: "Claude Code"},
			}
			c.runs = newTracker(c, nil)
			c.gate.told(time.Now(), agentSent)

			cancelledIDs := map[string]bool{}
			nextDlg := 0

			for _, op := range ops {
				if failMsg != "" {
					break
				}
				switch op {
				case opDelegate:
					c.mu.Lock()
					if c.ready && c.up != nil && c.sus.state == "" {
						nextDlg++
						id := fmt.Sprintf("dlg-%d", nextDlg)
						c.handleLocked(c.gen, event{kind: evDelegation, id: id, text: "task " + id})
					}
					c.mu.Unlock()
				case opPauseHold:
					c.mu.Lock()
					if c.ready && c.up != nil && c.sus.state == "" {
						for id := range c.pending {
							cancelledIDs[id] = true
						}
						c.sus.onHold = true
						genBefore := c.gen
						c.pause(time.Now())
						if c.gen != genBefore+1 {
							failMsg = fmt.Sprintf("gen did not increment on pause: before=%d after=%d", genBefore, c.gen)
						} else if len(c.pending) != 0 {
							failMsg = fmt.Sprintf("pause left %d pending delegation timer(s)", len(c.pending))
						}
					}
					c.mu.Unlock()
				case opResumeLive:
					c.mu.Lock()
					if c.sus.state == linkPaused {
						c.sus.onHold = false
						c.sus.state = ""
						c.up = &recLink{left: -1}
						c.ready = true
						c.connectedAt = time.Now()
					}
					c.mu.Unlock()
				case opAdvanceShort:
					<-time.After(toolCallWait / 2)
					synctest.Wait()
				case opAdvancePastWait:
					<-time.After(toolCallWait + gateWait + 200*time.Millisecond)
					synctest.Wait()
				}
			}

			// Advance past all remaining timers and shut down cleanly inside the bubble.
			<-time.After(toolCallWait + gateWait + 200*time.Millisecond)
			synctest.Wait()
			c.mu.Lock()
			for id, tm := range c.pending {
				if tm != nil {
					tm.Stop()
				}
				delete(c.pending, id)
			}
			c.closed = true
			c.mu.Unlock()
			synctest.Wait()

			logOut := logs.String()
			for id := range cancelledIDs {
				needle := fmt.Sprintf("delegation %s: no function call came", id)
				if strings.Contains(logOut, needle) && failMsg == "" {
					failMsg = fmt.Sprintf("cancelled delegation %s fired after pause:\n%s", id, logOut)
				}
			}
		})
		if failMsg != "" {
			rt.Fatal(failMsg)
		}
	})
}
