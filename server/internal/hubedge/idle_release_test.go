//go:build unix

package hubedge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func getBody(t *testing.T, rawURL string) string {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Get(rawURL)
	requireNoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	requireNoError(t, err)
	return string(body)
}

// Reproduces #10826 (HI-CE1): if the active slot becomes busy while the standby is starting,
// SwitchIfIdle drops the standby and leaves the active slot serving; once idle again, the
// switch succeeds, and an unconditional Switch ("Update now" / rollback) still proceeds
// even while busy.
func TestSwitchIfIdleAbortsWhenActiveBecomesBusyDuringPreflight(t *testing.T) {
	gate, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	t.Cleanup(func() { _ = gate.Close() })
	t.Setenv("HUBEDGE_TEST_STANDBY_ADDR", gate.Addr().String())

	te := startEdge(t, "v1", nil)
	if got := getBody(t, te.url+"/"); !strings.HasPrefix(got, "v1 a ") {
		t.Fatalf("initial slot = %q, want v1 a", got)
	}

	// Start an idle-checked switch while v1 is idle; the standby pauses on the TCP gate.
	standbyReached := make(chan net.Conn, 1)
	go func() {
		if c, err := gate.Accept(); err == nil {
			standbyReached <- c
		}
	}()
	switchResult := make(chan string, 1)
	go func() {
		u := te.url + "/switch?idle=1&kind=" + KindUpdate + "&to=" + url.QueryEscape(te.binary("gate-standby"))
		switchResult <- getBody(t, u)
	}()

	conn := receiveWithin(t, standbyReached, 5*time.Second, "standby did not reach preflight gate")

	// Mark v1 busy while the standby is starting, then release the gate so preflight finishes.
	if got := getBody(t, te.url+"/busy?on=1"); got != "busy=true" {
		t.Fatalf("toggle busy = %q", got)
	}
	_ = conn.Close()

	if got := receiveWithin(t, switchResult, 5*time.Second, "SwitchIfIdle did not return"); got != "switch: busy" {
		t.Fatalf("SwitchIfIdle while busy = %q, want %q", got, "switch: busy")
	}
	if got := getBody(t, te.url+"/"); !strings.HasPrefix(got, "v1 a ") {
		t.Fatalf("slot after busy abort = %q, want v1 a still serving", got)
	}

	// Once idle again, SwitchIfIdle succeeds and hands over to v2.
	if got := getBody(t, te.url+"/busy?on=0"); got != "busy=false" {
		t.Fatalf("clear busy = %q", got)
	}
	u := te.url + "/switch?idle=1&kind=" + KindUpdate + "&expect=2&to=" + url.QueryEscape(te.binary("v2"))
	if got := getBody(t, u); !strings.HasPrefix(got, "v2 b ") && !strings.Contains(got, "switch: <nil>") {
		// On release the HTTP server may close or return nil; verify v2 is now serving below.
		t.Logf("switch response while releasing: %q", got)
	}
	if got := getBody(t, te.url+"/"); !strings.HasPrefix(got, "v2 b ") {
		t.Fatalf("slot after idle retry = %q, want v2 b", got)
	}

	// Mark v2 busy and verify an unconditional Switch ("Update now") still switches without waiting for idle.
	if got := getBody(t, te.url+"/busy?on=1"); got != "busy=true" {
		t.Fatalf("mark v2 busy = %q", got)
	}
	u = te.url + "/switch?kind=" + KindUpdate + "&expect=3&to=" + url.QueryEscape(te.binary("v3"))
	_ = getBody(t, u)
	if got := getBody(t, te.url+"/"); !strings.HasPrefix(got, "v3 a ") {
		t.Fatalf("slot after Update now = %q, want v3 a", got)
	}
}

// checkIdle ignores replies with a stale sequence number and processes a racing MsgConfirmed.
func TestCheckIdleIgnoresStaleSeqAndHandlesConfirmed(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	e := &edge{
		o:            Options{ReleaseWait: 2 * time.Second, Logf: func(string, ...any) {}},
		ctx:          context.Background(),
		confirmBuild: 2,
		confirmBy:    time.NewTimer(time.Minute),
	}
	defer e.clearConfirm()

	p := &proc{
		name:   "a",
		out:    &lineWriter{w: pw},
		msgs:   make(chan Msg, 4),
		exited: make(chan struct{}),
	}
	p.setHello(Msg{T: MsgHello, Build: 2})

	asked := make(chan Msg, 1)
	go func() {
		var m Msg
		if json.NewDecoder(pr).Decode(&m) == nil {
			asked <- m
		}
	}()

	errCh := make(chan error, 1)
	go func() { errCh <- e.checkIdle(p) }()

	ask := receiveWithin(t, asked, 2*time.Second, "edge did not send ask_idle")
	if ask.T != MsgAskIdle || ask.Seq != 1 {
		t.Fatalf("ask = %+v, want ask_idle seq=1", ask)
	}

	// Send a stale idle reply (wrong seq), a racing confirmed message, and finally the matching busy reply.
	p.msgs <- Msg{T: MsgIdle, Seq: 99, OK: true}
	p.msgs <- Msg{T: MsgConfirmed}
	p.msgs <- Msg{T: MsgIdle, Seq: ask.Seq, OK: false}

	err := receiveWithin(t, errCh, 2*time.Second, "checkIdle did not return")
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("checkIdle err = %v, want ErrBusy", err)
	}
	if e.confirmBy != nil {
		t.Fatal("racing MsgConfirmed was dropped during checkIdle")
	}
}

func TestExplicitDeployIgnoresIdleBlockers(t *testing.T) {
	for _, mode := range []string{"active session", "offline device"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "offline device" {
				t.Setenv("HUBEDGE_TEST_OFFLINE_DEVICE", "1")
			}
			te := startEdge(t, "v1", nil)
			reason := "device_offline"
			if mode == "active session" {
				if got := getBody(t, te.url+"/busy?on=1"); got != "busy=true" {
					t.Fatalf("mark slot busy = %q", got)
				}
				reason = "conversation_turn"
			}
			request := Msg{T: MsgSwitch, Binary: te.binary("v2"), Kind: KindUpdate, Idle: true}
			if got, err := command(te.control, request, 5*time.Second, nil); got.Version != "v1" ||
				err == nil || !strings.Contains(err.Error(), reason) {
				t.Fatalf("planned update = %+v, %v; expected v1 serving and reason %q", got, err, reason)
			}
			if mode == "active session" {
				// A client from before this fix still sends Idle with KindDeploy.
				request.Kind = KindDeploy
				_, err := command(te.control, request, 5*time.Second, nil)
				requireNoError(t, err)
			} else {
				_, err := SwitchDeploy(te.control, request.Binary, "", false, 5*time.Second, nil)
				requireNoError(t, err)
			}
			te.waitFor("v2")
		})
	}
}

func TestSlotNeedsBothLocalAndNativeReleaseChecks(t *testing.T) {
	s := &Slot{}
	if s.idleForRelease() == nil {
		t.Fatal("no idle authority")
	}
	s.SetIdle(func() error { return nil })
	if s.idleForRelease() == nil {
		t.Fatal("missing native check allowed release")
	}
	nativeErr := errors.New("native task is active")
	s.SetReleaseCheck(func() error { return nativeErr })
	if err := s.idleForRelease(); !errors.Is(err, nativeErr) {
		t.Fatalf("native denial = %v, want %v", err, nativeErr)
	}
	s.SetReleaseCheck(func() error { return nil })
	if err := s.idleForRelease(); err != nil {
		t.Fatalf("positive proof denied: %v", err)
	}
	localErr := errors.New("local task is active")
	s.SetIdle(func() error { return localErr })
	s.SetReleaseCheck(func() error { t.Fatal("ran the native check while the local task was active"); return nil })
	if err := s.idleForRelease(); !errors.Is(err, localErr) {
		t.Fatalf("session denial = %v, want %v", err, localErr)
	}
}

func TestControlledSwitchRequiresIdleBeforeRelease(t *testing.T) {
	te := startEdge(t, "v1", nil)
	if got := getBody(t, te.url+"/busy?on=1"); got != "busy=true" {
		t.Fatal(got)
	}
	u := te.url + "/switch?controlled=1&expect=2&to=" + url.QueryEscape(te.binary("v2"))
	if got := getBody(t, u); got != "switch: busy" {
		t.Fatalf("controlled switch did not wait: %q", got)
	}
	if got := getBody(t, te.url+"/"); !strings.HasPrefix(got, "v1 a ") {
		t.Fatalf("lost the serving slot: %q", got)
	}
}

type testMsgSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
	ch  chan Msg
}

func newTestMsgSink(size int) *testMsgSink {
	return &testMsgSink{ch: make(chan Msg, size)}
}

func (s *testMsgSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf.Write(p)
	for {
		b := s.buf.Bytes()
		idx := bytes.IndexByte(b, '\n')
		if idx < 0 {
			break
		}
		line := append([]byte(nil), b[:idx]...)
		s.buf.Next(idx + 1)
		var m Msg
		if json.Unmarshal(line, &m) == nil && m.T != "" {
			s.ch <- m
		}
	}
	return len(p), nil
}

type hookWriteCloser struct {
	io.WriteCloser
	onWrite func([]byte)
}

func (h *hookWriteCloser) Write(p []byte) (int, error) {
	n, err := h.WriteCloser.Write(p)
	if n > 0 && h.onWrite != nil {
		h.onWrite(p[:n])
	}
	return n, err
}

// Reproduces the deadlock where a concurrent MsgSwitch or MsgRefreshEdge from the active
// slot arrives on p.msgs while checkIdle is waiting for MsgIdle: dropping it leaves
// Slot.pending permanently set so every subsequent Switch/RefreshEdge on that slot hangs.
func TestCheckIdlePreservesConcurrentSlotSwitchAndRefresh(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  Msg
	}{
		{
			name: "switch",
			msg:  Msg{T: MsgSwitch, Binary: "/nonexistent/hub-checkidle-race", Kind: KindUpdate},
		},
		{
			name: "refresh_edge",
			msg:  Msg{T: MsgRefreshEdge},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			edgeToSlotR, edgeToSlotW := io.Pipe()
			slotToEdgeR, slotToEdgeW := io.Pipe()

			msgSent := make(chan struct{}, 1)
			hookedW := &hookWriteCloser{
				WriteCloser: slotToEdgeW,
				onWrite: func(p []byte) {
					var m Msg
					if json.Unmarshal(bytes.TrimSpace(p), &m) == nil && m.T == tc.msg.T {
						select {
						case msgSent <- struct{}{}:
						default:
						}
					}
				},
			}

			slot := &Slot{
				Name:     "a",
				activate: make(chan struct{}),
				released: make(chan struct{}),
			}
			slot.connect(edgeToSlotR, hookedW)
			defer func() {
				_ = edgeToSlotW.Close()
				_ = slotToEdgeW.Close()
			}()

			p := &proc{
				name:   "a",
				out:    &lineWriter{w: edgeToSlotW},
				msgs:   make(chan Msg, 16),
				exited: make(chan struct{}),
			}
			p.setHello(Msg{T: MsgHello, Proto: Proto, NativeIdle: true, Build: 1})
			go func() {
				p.readControl(slotToEdgeR, ctx.Done())
				close(p.exited)
			}()

			e := &edge{
				o:     Options{ExternalSlots: true, ReleaseWait: 2 * time.Second, Logf: func(string, ...any) {}},
				ctx:   ctx,
				gate:  make(chan struct{}),
				held:  true,
				reqs:  make(chan switchReq),
				holds: make(chan holdReq),
			}
			e.setActive(p)

			supDone := make(chan error, 1)
			go func() { supDone <- e.supervise() }()

			firstErrCh := make(chan error, 1)
			var once sync.Once
			slot.SetIdle(func() error {
				once.Do(func() {
					// Send the slot's switch/refresh request before returning busy so it is
					// guaranteed to arrive on p.msgs ahead of MsgIdle during checkIdle.
					go func() {
						reqCtx, reqCancel := context.WithTimeout(ctx, 2*time.Second)
						defer reqCancel()
						firstErrCh <- slot.switchRequest(reqCtx, tc.msg)
					}()
					select {
					case <-msgSent:
					case <-time.After(time.Second):
					}
				})
				return errors.New("active_turn")
			})
			slot.SetReleaseCheck(func() error { return nil })

			holdDone := make(chan error, 1)
			e.holds <- holdReq{hold: true, done: holdDone}
			if err := receiveWithin(t, holdDone, 2*time.Second, "hold did not return"); !errors.Is(err, ErrBusy) {
				t.Fatalf("hold err = %v, want ErrBusy", err)
			}

			// The concurrent slot switch/refresh must receive MsgSwitchFailed instead of timing out.
			firstErr := receiveWithin(t, firstErrCh, 2*time.Second, "concurrent slot request hung")
			if firstErr == nil || errors.Is(firstErr, context.DeadlineExceeded) {
				t.Fatalf("concurrent slot request err = %v, want non-timeout rejection from edge", firstErr)
			}

			// Slot.pending must be cleared so a follow-up request does not hang behind an orphaned receipt.
			followCtx, followCancel := context.WithTimeout(ctx, 2*time.Second)
			defer followCancel()
			followErr := slot.Switch(followCtx, "/nonexistent/hub-followup", "", KindUpdate, 0)
			if followErr == nil || errors.Is(followErr, context.DeadlineExceeded) {
				t.Fatalf("follow-up Switch err = %v, want non-timeout rejection from edge", followErr)
			}

			cancel()
			_ = edgeToSlotW.Close()
			_ = slotToEdgeW.Close()
			receiveWithin(t, supDone, 2*time.Second, "supervise did not exit")
		})
	}
}

// Property test: any interleaving of stale MsgIdle, MsgConfirmed, MsgSwitch, and MsgRefreshEdge
// arriving during checkIdle preserves every MsgSwitch/MsgRefreshEdge in FIFO order for supervise(),
// while still confirming updates and rejecting deferred dispatch while the slot is held.
func TestCheckIdleDeferredMessagesRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		n := rapid.IntRange(0, 8).Draw(rt, "frameCount")
		kinds := make([]int, n)
		for i := range n {
			kinds[i] = rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("frame_%d", i))
		}
		idleOK := rapid.Bool().Draw(rt, "idleOK")
		nativeIdle := rapid.Bool().Draw(rt, "nativeIdle")
		busyReason := rapid.SampledFrom([]string{"", "active_turn", "device_offline"}).Draw(rt, "busyReason")

		sink := newTestMsgSink(32)
		p := &proc{
			name:   "a",
			out:    &lineWriter{w: sink},
			msgs:   make(chan Msg, 32),
			exited: make(chan struct{}),
		}
		p.setHello(Msg{T: MsgHello, Proto: Proto, NativeIdle: true, Build: 7})

		e := &edge{
			o:            Options{ExternalSlots: true, ReleaseWait: 2 * time.Second, Logf: func(string, ...any) {}},
			ctx:          ctx,
			gate:         make(chan struct{}),
			held:         true,
			reqs:         make(chan switchReq),
			holds:        make(chan holdReq),
			confirmBuild: 7,
			confirmBy:    time.NewTimer(time.Minute),
		}
		defer e.clearConfirm()
		e.setActive(p)

		supDone := make(chan error, 1)
		go func() { supDone <- e.supervise() }()
		stopped := false
		stopSup := func() {
			if stopped {
				return
			}
			stopped = true
			cancel()
			<-supDone
		}
		defer stopSup()

		holdDone := make(chan error, 1)
		e.holds <- holdReq{hold: true, done: holdDone}

		var ask Msg
		select {
		case ask = <-sink.ch:
		case <-time.After(2 * time.Second):
			rt.Fatal("edge did not send MsgAskIdle")
		}
		if ask.T != MsgAskIdle {
			rt.Fatalf("first edge message = %+v, want MsgAskIdle", ask)
		}

		sawConfirmed := false
		var wantReasons []string
		for i, k := range kinds {
			switch k {
			case 0: // stale MsgIdle with wrong sequence number
				p.msgs <- Msg{T: MsgIdle, Seq: ask.Seq + 100 + int64(i), OK: true, NativeIdle: true}
			case 1: // racing MsgConfirmed
				sawConfirmed = true
				p.msgs <- Msg{T: MsgConfirmed}
			case 2: // racing MsgSwitch (relative path rejected deterministically by validBinary)
				bin := fmt.Sprintf("rel-switch-%d", i)
				wantReasons = append(wantReasons, bin)
				p.msgs <- Msg{T: MsgSwitch, Binary: bin, Kind: KindUpdate}
			case 3: // racing MsgRefreshEdge (rejected deterministically in ExternalSlots mode)
				wantReasons = append(wantReasons, "refresh requires a confirmed local slot")
				p.msgs <- Msg{T: MsgRefreshEdge}
			}
		}
		p.msgs <- Msg{T: MsgIdle, Seq: ask.Seq, OK: idleOK, NativeIdle: nativeIdle, Reason: busyReason}

		var holdErr error
		select {
		case holdErr = <-holdDone:
		case <-time.After(2 * time.Second):
			rt.Fatal("hold did not return")
		}
		wantHoldOK := idleOK && nativeIdle
		if wantHoldOK && holdErr != nil {
			rt.Fatalf("hold err = %v, want nil", holdErr)
		}
		if !wantHoldOK && !errors.Is(holdErr, ErrBusy) {
			rt.Fatalf("hold err = %v, want ErrBusy", holdErr)
		}

		if wantHoldOK {
			// Run one more supervise iteration (deploy hold skips checkIdle) to prove
			// deferred requests do not fire while the slot is held (p.released == true).
			probeDone := make(chan error, 1)
			e.holds <- holdReq{hold: true, kind: KindDeploy, done: probeDone}
			select {
			case err := <-probeDone:
				if err != nil {
					rt.Fatalf("deploy hold probe err = %v", err)
				}
			case <-time.After(2 * time.Second):
				rt.Fatal("deploy hold probe did not return")
			}
			select {
			case early := <-sink.ch:
				rt.Fatalf("deferred request fired while slot was held: %+v", early)
			default:
			}

			// Cancel the hold (Unhold) and ensure deferred requests are now dispatched in FIFO order.
			unholdDone := make(chan error, 1)
			e.holds <- holdReq{hold: false, done: unholdDone}
			select {
			case err := <-unholdDone:
				if err != nil {
					rt.Fatalf("unhold err = %v", err)
				}
			case <-time.After(2 * time.Second):
				rt.Fatal("unhold did not return")
			}
		}

		for idx, wantSubstr := range wantReasons {
			select {
			case reply := <-sink.ch:
				if reply.T != MsgSwitchFailed {
					rt.Fatalf("reply[%d] = %+v, want MsgSwitchFailed", idx, reply)
				}
				if !strings.Contains(reply.Reason, wantSubstr) {
					rt.Fatalf("reply[%d].Reason = %q, want substring %q (FIFO order)", idx, reply.Reason, wantSubstr)
				}
			case <-time.After(2 * time.Second):
				rt.Fatalf("timed out waiting for deferred MsgSwitchFailed[%d] (want %q)", idx, wantSubstr)
			}
		}
		select {
		case extra := <-sink.ch:
			rt.Fatalf("unexpected extra message from edge: %+v", extra)
		default:
		}
		stopSup()
		if sawConfirmed && e.confirmBy != nil {
			rt.Fatal("racing MsgConfirmed was not processed during checkIdle")
		}
		if !sawConfirmed && e.confirmBy == nil {
			rt.Fatal("confirmBy unexpectedly cleared without MsgConfirmed")
		}
	})
}
