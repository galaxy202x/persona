package agytest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/nwverse/persona/server/internal/sessionhost"
)

// PaneHost is a pty host holding one terminal Agent session, standing for herdr beside the stdio host.
type PaneHost = paneHost
type paneHost struct {
	mu       sync.Mutex
	attached int
}

var paneStubPID = os.Getpid()

func (h *paneHost) Entry() sessionhost.Hosted {
	return sessionhost.Hosted{Conv: "pane-session-1", Runtime: "terminal:claude", HostImpl: sessionhost.ImplHerdr,
		HostPID: paneStubPID, HostStart: "host-start", ChildPID: paneStubPID, ChildStart: "child-start", Phase: sessionhost.PhaseRunning}
}

func (h *paneHost) Kind() sessionhost.Kind { return sessionhost.KindPTY }
func (h *paneHost) Launch(context.Context, sessionhost.LaunchSpec) (sessionhost.Ref, error) {
	return sessionhost.Ref{}, errors.New("not launched here")
}
func (h *paneHost) List(context.Context) ([]sessionhost.Hosted, error) {
	return []sessionhost.Hosted{h.Entry()}, nil
}
func (h *paneHost) Attach(_ context.Context, ref sessionhost.Ref, _ sessionhost.Cursor) (sessionhost.Stream, error) {
	if ref != h.Entry().Ref() {
		return nil, fmt.Errorf("no pane %s", ref.Conv)
	}
	h.mu.Lock()
	h.attached++
	h.mu.Unlock()
	return stubPaneStream{}, nil
}
func (h *paneHost) Detach(sessionhost.Ref) (sessionhost.Cursor, error) {
	return sessionhost.Cursor{}, nil
}
func (h *paneHost) Probe(_ context.Context, ref sessionhost.Ref) (sessionhost.Health, error) {
	if ref != h.Entry().Ref() {
		return sessionhost.Health{}, nil
	}
	e := h.Entry()
	return sessionhost.Health{Alive: true, ChildPID: e.ChildPID, ChildStart: e.ChildStart}, nil
}
func (h *paneHost) Release(context.Context, sessionhost.Ref, string) error { return nil }

type stubPaneStream struct{}

func (stubPaneStream) Next(ctx context.Context) (sessionhost.Frame, error) {
	<-ctx.Done()
	return sessionhost.Frame{}, ctx.Err()
}
func (stubPaneStream) Write(context.Context, sessionhost.Input) error { return nil }
func (stubPaneStream) Close() error                                   { return nil }
