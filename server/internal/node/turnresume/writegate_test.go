package turnresume

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type fakePeer struct {
	allowed bool
	calls   int
	err     error
}

func (p *fakePeer) Call(_ context.Context, _ string, _ any, out any) error {
	p.calls++
	if p.err != nil {
		return p.err
	}
	if o, ok := out.(*struct {
		Allowed bool `json:"allowed"`
	}); ok {
		o.Allowed = p.allowed
	}
	return nil
}

type gateDeps struct {
	cause   proto.StopCause
	peer    *fakePeer
	refused bool
}

func (d *gateDeps) StopCause(string) proto.StopCause { return d.cause }
func (d *gateDeps) PeerCall() PeerCall               { return d.peer }
func (d *gateDeps) Refusal(string, string) error {
	d.refused = true
	return errors.New("refused")
}

func TestBeforeWriteChecksManagerOnce(t *testing.T) {
	req := &Request{ownerID: "o", claimToken: "tok"}
	d := &gateDeps{peer: &fakePeer{allowed: true}}
	gate := BeforeWrite(context.Background(), d, "s", req)
	if err := gate(); err != nil {
		t.Fatalf("allowed fence: %v", err)
	}
	if err := gate(); err == nil {
		t.Fatal("second write must be refused")
	}
	if d.peer.calls != 1 {
		t.Fatalf("manager check calls=%d, want exactly 1", d.peer.calls)
	}
}

func TestBeforeWriteRejectsStopAndDenied(t *testing.T) {
	req := &Request{ownerID: "o", claimToken: "tok"}
	d := &gateDeps{cause: proto.StopUser, peer: &fakePeer{allowed: true}}
	if err := BeforeWrite(context.Background(), d, "s", req)(); err == nil || !d.refused {
		t.Fatal("user stop must refuse")
	}
	d = &gateDeps{peer: &fakePeer{allowed: false}}
	if err := BeforeWrite(context.Background(), d, "s", req)(); err == nil {
		t.Fatal("manager denial must refuse")
	}
	d = &gateDeps{peer: &fakePeer{err: errors.New("unavailable")}}
	if err := BeforeWrite(context.Background(), d, "s", req)(); err == nil {
		t.Fatal("manager error must fail closed")
	}
}

func TestBeforeWriteNilAndIncompleteFence(t *testing.T) {
	if err := BeforeWrite(nil, nil, "s", nil)(); err == nil {
		t.Fatal("nil deps must refuse")
	}
	for _, tc := range []struct {
		name string
		req  *Request
	}{
		{"nil req", nil},
		{"empty owner", &Request{claimToken: "tok"}},
		{"empty token", &Request{ownerID: "o"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := &fakePeer{allowed: true}
			d := &gateDeps{peer: peer}
			if err := BeforeWrite(context.Background(), d, "s", tc.req)(); err == nil || !d.refused {
				t.Fatalf("incomplete fence must refuse, err=%v refused=%v", err, d.refused)
			}
			if peer.calls != 0 {
				t.Fatalf("peer.calls = %d, want 0 for incomplete fence", peer.calls)
			}
		})
	}
	// Nil ctx must not panic when fence and peer are valid.
	peer := &fakePeer{allowed: true}
	d := &gateDeps{peer: peer}
	if err := BeforeWrite(nil, d, "s", &Request{ownerID: "o", claimToken: "tok"})(); err != nil {
		t.Fatalf("BeforeWrite(nil ctx) failed: %v", err)
	}
}

func TestRapidBeforeWriteAndRequestInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		owner := rapid.SampledFrom([]string{"", "o1"}).Draw(rt, "owner")
		token := rapid.SampledFrom([]string{"", "tok1"}).Draw(rt, "token")
		stopped := rapid.Bool().Draw(rt, "stopped")
		allowed := rapid.Bool().Draw(rt, "allowed")
		nilReq := rapid.Bool().Draw(rt, "nilReq")
		nilCtx := rapid.Bool().Draw(rt, "nilCtx")

		var req *Request
		if !nilReq {
			hash := rapid.SliceOfN(rapid.Byte(), 0, 8).Draw(rt, "hash")
			req = &Request{ownerID: owner, claimToken: token, ownerHash: append([]byte(nil), hash...)}
			cloned := req.OwnerHash()
			if len(cloned) > 0 {
				cloned[0] ^= 0xff
			}
			if !bytes.Equal(req.OwnerHash(), hash) {
				rt.Fatal("OwnerHash mutation leaked into Request")
			}
		}
		peer := &fakePeer{allowed: allowed}
		cause := proto.StopRestart
		if stopped {
			cause = proto.StopUser
		}
		d := &gateDeps{cause: cause, peer: peer}
		var ctx context.Context
		if !nilCtx {
			ctx = context.Background()
		}
		gate := BeforeWrite(ctx, d, "s", req)
		err1 := gate()
		err2 := gate()
		if err2 == nil {
			rt.Fatal("second write must always be refused")
		}
		wantAllow := !nilReq && owner != "" && token != "" && !stopped && allowed
		if (err1 == nil) != wantAllow {
			rt.Fatalf("first err=%v wantAllow=%v (nilReq=%v owner=%q token=%q stopped=%v allowed=%v)",
				err1, wantAllow, nilReq, owner, token, stopped, allowed)
		}
		if peer.calls > 1 {
			rt.Fatalf("peer called %d times, want <= 1", peer.calls)
		}
		if (nilReq || owner == "" || token == "" || stopped) && peer.calls != 0 {
			rt.Fatalf("peer called %d times when fence/stop should have rejected early", peer.calls)
		}
	})
}
