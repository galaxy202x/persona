//go:build unix

package hubedge

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestSlotReleaseRequiresHeldEdge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s := &Slot{Name: "a", released: make(chan struct{})}
	if s.ReleasingPID(path) != 0 {
		t.Fatal("control EOF authorized a transfer")
	}
	s.receive(Msg{T: MsgRelease})
	for _, held := range []bool{false, true} {
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			var req Msg
			if json.NewDecoder(c).Decode(&req) == nil && req.T == MsgStatus {
				_ = json.NewEncoder(c).Encode(Msg{T: MsgStatus, Proto: Proto, Slot: "a", PID: os.Getpid(), Held: held})
			}
		}()
		if got := s.ReleasingPID(path); (got == os.Getpid()) != held {
			t.Fatalf("held %v, outgoing PID %d", held, got)
		}
	}
	ln.Close()
	if s.ReleasingPID(path) != 0 {
		t.Fatal("service stop authorized a transfer")
	}
}
