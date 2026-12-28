package screenlink

import (
	"crypto/rand"
	"encoding/binary"
	"net"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func sendHelloPacket(u *udpPhone, echo uint64) []byte {
	b := make([]byte, 1+udpHelloMin)
	b[0] = udpHello
	binary.BigEndian.PutUint64(b[1:], echo)
	return u.send(b)
}

func requestChallenge(t *testing.T, u *udpPhone) uint64 {
	t.Helper()
	sendHelloPacket(u, 0)
	c := u.next(udpHello)
	if len(c) < 10 || c[9] != 0 {
		t.Fatalf("first hello reply = %v, want unvalidated challenge", c)
	}
	challenge := binary.BigEndian.Uint64(c[1:9])
	if challenge == 0 {
		t.Fatal("challenge nonce was zero")
	}
	return challenge
}

func assertNoUDPControl(t *testing.T, u *udpPhone, d time.Duration, what string) {
	t.Helper()
	select {
	case b := <-u.ctl:
		t.Fatalf("%s: received unexpected UDP control packet kind=%d body=%v", what, b[0], b)
	case <-time.After(d):
	}
}

// A validated hello confirmation must not leave the node until addFlow has
// attached the session transport (f.t != nil). Otherwise, while Session.mu is
// briefly contended, a phone that immediately sends udpUse or udpPing on a
// parallel candidate socket sees its packet silently dropped at f.t == nil.
func TestUDPHelloAttachesTransportBeforeSendingConfirmation(t *testing.T) {
	l := openUDPLink(t, udpLimits())
	challenge := requestChallenge(t, l.up)
	f := l.flow()
	if f == nil {
		t.Fatal("expected live udpFlow")
	}

	// Hold Session.mu to expose any ordering where validated=1 is sent before
	// addFlow finishes attaching f.t.
	l.s.mu.Lock()
	sendHelloPacket(l.up, challenge)

	select {
	case b := <-l.up.ctl:
		l.s.mu.Unlock()
		t.Fatalf("received hello confirmation (kind=%d body=%v) before addFlow could acquire Session.mu and attach f.t", b[0], b)
	case <-time.After(120 * time.Millisecond):
	}
	l.s.mu.Unlock()

	reply := l.up.next(udpHello)
	if len(reply) < 10 || reply[9] != 1 {
		t.Fatalf("hello reply = %v, want validated=1", reply)
	}

	// By the instant validated=1 arrives, f.t must already be attached.
	f.mu.Lock()
	attached := f.t
	f.mu.Unlock()
	if attached == nil {
		t.Fatal("f.t was nil after receiving validated=1 hello confirmation")
	}

	// A single immediate udpUse (no retries) must succeed and produce udpResumed.
	l.up.send(append([]byte{udpUse}, chanOffset(l.id, 0)...))
	resumed := l.up.next(udpResumed)
	if len(resumed) < 1 || resumed[0] != udpResumed {
		t.Fatalf("immediate udpUse after validated=1 got %v, want udpResumed", resumed)
	}
}

// If the session ends or the parent TLS transport dies in the window before
// direct.dropFlows closes the flow, receiving the hello proof must close the
// flow without sending a misleading validated=1 confirmation to the phone.
func TestUDPHelloDoesNotConfirmEndedSessionOrDeadParent(t *testing.T) {
	for _, tc := range []struct {
		name string
		kill func(t *testing.T, s *Session, f *udpFlow)
	}{
		{
			name: "ended_session",
			kill: func(t *testing.T, s *Session, _ *udpFlow) {
				s.mu.Lock()
				s.ended = true
				s.mu.Unlock()
				// Restore s.ended before openUDPLink's LIFO s.End cleanup so watch() stops cleanly.
				t.Cleanup(func() {
					s.mu.Lock()
					s.ended = false
					s.mu.Unlock()
				})
			},
		},
		{
			name: "dead_parent",
			kill: func(_ *testing.T, s *Session, f *udpFlow) {
				s.mu.Lock()
				f.parent.dead = true
				s.mu.Unlock()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openUDPLink(t, udpLimits())
			challenge := requestChallenge(t, l.up)
			f := l.flow()
			if f == nil {
				t.Fatal("expected live udpFlow")
			}

			tc.kill(t, l.s, f)
			sendHelloPacket(l.up, challenge)

			assertNoUDPControl(t, l.up, 150*time.Millisecond, tc.name)

			waitFor(t, "flow closed after rejected addFlow", func() bool {
				f.mu.Lock()
				defer f.mu.Unlock()
				return f.closed && f.t == nil
			})
			if tr := udpFlowTransport(l.s); tr != nil {
				t.Fatalf("%s: leaked UDP flow transport in session", tc.name)
			}
		})
	}
}

func sealHelloBody(sealer *udpSealer, echo uint64) ([]byte, uint64) {
	b := make([]byte, 1+udpHelloMin)
	b[0] = udpHello
	binary.BigEndian.PutUint64(b[1:], echo)
	p, _ := sealer.seal(b)
	_, pn, _ := udpHeader(p)
	return p, pn
}

// Property test over session/parent lifecycle states and concurrent validated
// hellos: a validated=1 confirmation is emitted only once f.t is attached on a
// live flow, follow-up packets immediately after confirmation are never dropped
// for f.t == nil, and dead states emit no confirmation and leak no transport.
func TestRapidUDPHelloConfirmationInvariant(t *testing.T) {
	nodeSock, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer nodeSock.Close()
	phoneSock, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer phoneSock.Close()
	phoneAddr := phoneSock.LocalAddr().(*net.UDPAddr)

	drainPhone := func() {
		buf := make([]byte, 2048)
		for {
			_ = phoneSock.SetReadDeadline(time.Now().Add(2 * time.Millisecond))
			if _, err := phoneSock.Read(buf); err != nil {
				break
			}
		}
		_ = phoneSock.SetReadDeadline(time.Time{})
	}
	readBody := func(keys *udpKeys, wait time.Duration) ([]byte, bool) {
		buf := make([]byte, 2048)
		_ = phoneSock.SetReadDeadline(time.Now().Add(wait))
		n, err := phoneSock.Read(buf)
		_ = phoneSock.SetReadDeadline(time.Time{})
		if err != nil {
			return nil, false
		}
		_, pn, ok := udpHeader(buf[:n])
		if !ok {
			return nil, false
		}
		body, err := openUDP(keys.toPhone, keys.ivPhone, buf[:n], pn)
		if err != nil {
			return nil, false
		}
		return body, true
	}

	rapid.Check(t, func(rt *rapid.T) {
		drainPhone()
		state := rapid.SampledFrom([]string{"live", "ended", "dead_parent", "closed_flow", "race_lose_parent"}).Draw(rt, "state")
		hellos := rapid.IntRange(1, 3).Draw(rt, "hellos")

		var id [8]byte
		_, _ = rand.Read(id[:])
		material := make([]byte, udpKeyMaterial)
		_, _ = rand.Read(material)
		keys, err := newUDPKeys(material)
		if err != nil {
			rt.Fatal(err)
		}

		d := &Direct{flows: map[[8]byte]*udpFlow{}, sessions: map[[32]byte]*Session{}, logf: func(string, ...any) {}}
		s := &Session{
			limits: udpLimits(),
			logf:   func(string, ...any) {},
			now:    time.Now,
			onEnd:  func() {},
			direct: d,
			chans:  map[byte]*channel{},
			ts:     map[*transport]bool{},
			done:   make(chan struct{}),
		}
		s.cond = sync.NewCond(&s.mu)
		parent := &transport{acks: map[byte]uint64{}}
		s.ts[parent] = true
		defer s.End()

		f := &udpFlow{
			id:         id,
			d:          d,
			s:          s,
			parent:     parent,
			keys:       keys,
			challenges: map[string]uint64{},
			out:        &udpSealer{aead: keys.toPhone, iv: keys.ivPhone, flow: id},
		}
		d.flows[id] = f
		phoneSealer := &udpSealer{aead: keys.toNode, iv: keys.ivNode, flow: id}

		// Step 1: initial hello yields a challenge.
		p0, pn0 := sealHelloBody(phoneSealer, 0)
		f.receive(p0, pn0, phoneAddr, nodeSock)
		chalBody, ok := readBody(keys, 200*time.Millisecond)
		if !ok || len(chalBody) < 10 || chalBody[0] != udpHello || chalBody[9] != 0 {
			rt.Fatalf("initial hello reply = %v (ok=%v), want challenge", chalBody, ok)
		}
		challenge := binary.BigEndian.Uint64(chalBody[1:9])

		switch state {
		case "ended":
			s.mu.Lock()
			s.ended = true
			s.mu.Unlock()
		case "dead_parent":
			s.mu.Lock()
			parent.dead = true
			s.mu.Unlock()
		case "closed_flow":
			f.close()
		}

		type pkt struct {
			raw []byte
			pn  uint64
		}
		proofs := make([]pkt, hellos)
		for i := range proofs {
			raw, pn := sealHelloBody(phoneSealer, challenge)
			proofs[i] = pkt{raw: raw, pn: pn}
		}

		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, pf := range proofs {
			wg.Add(1)
			go func(pf pkt) {
				defer wg.Done()
				<-start
				f.receive(pf.raw, pf.pn, phoneAddr, nodeSock)
			}(pf)
		}
		if state == "race_lose_parent" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				s.lose(parent)
			}()
		}
		close(start)
		wg.Wait()

		switch state {
		case "live":
			body, ok := readBody(keys, 200*time.Millisecond)
			if !ok || len(body) < 10 || body[0] != udpHello || body[9] != 1 {
				rt.Fatalf("live validated hello reply = %v (ok=%v), want validated=1", body, ok)
			}
			// Drain any extra confirmations from concurrent hellos.
			for range hellos - 1 {
				_, _ = readBody(keys, 20*time.Millisecond)
			}
			f.mu.Lock()
			attached := f.t
			closed := f.closed
			f.mu.Unlock()
			if attached == nil || closed {
				rt.Fatalf("live flow after confirmation: attached=%v closed=%v", attached != nil, closed)
			}
			s.mu.Lock()
			udpCount := 0
			for tr := range s.ts {
				if tr.flow != nil {
					udpCount++
				}
			}
			s.mu.Unlock()
			if udpCount != 1 {
				rt.Fatalf("live flow left %d UDP transports in session, want 1", udpCount)
			}
			// Immediate ping must succeed without retry.
			pingRaw, _ := phoneSealer.seal(pingBody())
			_, pingPN, _ := udpHeader(pingRaw)
			f.receive(pingRaw, pingPN, phoneAddr, nodeSock)
			pong, ok := readBody(keys, 200*time.Millisecond)
			if !ok || len(pong) != 33 || pong[0] != udpPong {
				rt.Fatalf("immediate ping after validation got %v (ok=%v), want pong", pong, ok)
			}
		case "ended", "dead_parent", "closed_flow":
			if body, ok := readBody(keys, 30*time.Millisecond); ok {
				rt.Fatalf("state=%s emitted unexpected reply %v", state, body)
			}
			f.mu.Lock()
			closed, attached := f.closed, f.t
			f.mu.Unlock()
			if !closed || attached != nil {
				rt.Fatalf("state=%s left flow closed=%v attached=%v", state, closed, attached != nil)
			}
			s.mu.Lock()
			udpCount := 0
			for tr := range s.ts {
				if tr.flow != nil {
					udpCount++
				}
			}
			s.mu.Unlock()
			if udpCount != 0 {
				rt.Fatalf("state=%s leaked %d UDP transport(s)", state, udpCount)
			}
		case "race_lose_parent":
			// After parent loss completes, no live UDP transport may remain.
			s.mu.Lock()
			liveUDP := 0
			for tr := range s.ts {
				if tr.flow != nil && !tr.dead {
					liveUDP++
				}
			}
			s.mu.Unlock()
			if liveUDP != 0 {
				rt.Fatalf("race_lose_parent left %d live UDP transport(s)", liveUDP)
			}
		}
	})
}
