package herdr

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProbeInconclusiveAndDialErrors(t *testing.T) {
	// Empty socket is definitively not running.
	if running, known := Probe(context.Background(), "", nil); running || !known {
		t.Fatalf("empty socket: running=%v known=%v, want false, true", running, known)
	}
	// Already expired parent context is inconclusive.
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if running, known := Probe(expired, "/tmp/unused.sock", nil); running || known {
		t.Fatalf("expired ctx: running=%v known=%v, want false, false", running, known)
	}
	// DeadlineExceeded / EAGAIN from dial are inconclusive; ENOENT is definitively absent.
	for _, tc := range []struct {
		name      string
		err       error
		wantKnown bool
	}{
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"eagain", syscall.EAGAIN, false},
		{"enoent", syscall.ENOENT, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			running, known := Probe(context.Background(), "/tmp/probe.sock", func(context.Context, string) (net.Conn, error) {
				return nil, tc.err
			})
			if running || known != tc.wantKnown {
				t.Fatalf("Probe(%s) = (%v, %v), want (false, %v)", tc.name, running, known, tc.wantKnown)
			}
		})
	}
	// A successful dial closes the conn and reports running=true, known=true.
	c1, c2 := net.Pipe()
	defer c2.Close()
	if running, known := Probe(context.Background(), "/tmp/live.sock", func(context.Context, string) (net.Conn, error) {
		return c1, nil
	}); !running || !known {
		t.Fatalf("live dial: running=%v known=%v, want true, true", running, known)
	}
}

func TestServerEnvWithSessionAndNotes(t *testing.T) {
	env := WithSession(ServerEnv([]string{"HOME=/h", "ANTHROPIC_API_KEY=sk-test", "HERDR_CLIENT_SOCKET_PATH=/private/herdr.sock"}, "/bin/sh", []string{"/opt/tools/bin"}), "persona-abc")
	if !slices.Contains(env, "HERDR_SESSION=persona-abc") || slices.Contains(env, "ANTHROPIC_API_KEY=sk-test") {
		t.Fatalf("server env = %q", env)
	}
	if !slices.Contains(env, "HERDR_CLIENT_SOCKET_PATH=/private/herdr.sock") {
		t.Fatal("dropped client socket")
	}
	if !slices.Contains(env, "HOME=/h") {
		t.Fatalf("HOME dropped from server env: %q", env)
	}
	if got := WithSession([]string{"HOME=/h"}, ""); !slices.Equal(got, []string{"HOME=/h"}) {
		t.Fatalf("empty session altered env: %q", got)
	}
	for _, own := range []string{"HERDR_SESSION=mine", "HERDR_SOCKET_PATH=/s/h.sock"} {
		if got := WithSession([]string{own}, "persona-abc"); !slices.Equal(got, []string{own}) {
			t.Fatalf("%s overridden: %q", own, got)
		}
	}
	// Empty HERDR_SESSION / HERDR_SOCKET_PATH entries are treated as unset and replaced.
	if got := WithSession([]string{"HOME=/h", "HERDR_SESSION="}, "persona-abc"); !slices.Equal(got, []string{"HOME=/h", "HERDR_SESSION=persona-abc"}) {
		t.Fatalf("empty HERDR_SESSION not replaced: %q", got)
	}
	if got := SessionNote(""); got != "" {
		t.Fatalf("SessionNote empty = %q", got)
	}
	if got := SessionNote("persona-abc"); !strings.Contains(got, "persona-abc") {
		t.Fatalf("SessionNote = %q", got)
	}
	if got := MissingDetail(errors.New("dial failed"), errors.New("not installed")); !strings.Contains(got, "dial failed") || !strings.Contains(got, "not installed") {
		t.Fatalf("MissingDetail = %q", got)
	}
}

type stubStartDeps struct {
	probe    func(ctx context.Context, sock string) (bool, bool)
	find     func(ctx context.Context, bin string) string
	launch   func(ctx context.Context, bin, sock string) (<-chan error, error)
	wait     func(ctx context.Context, sock string, exited <-chan error) error
	launches int
}

func (d *stubStartDeps) Logf(string, ...any)            {}
func (d *stubStartDeps) MkdirAll(string) error          { return nil }
func (d *stubStartDeps) LockDir(string) (func(), error) { return func() {}, nil }
func (d *stubStartDeps) SessionNote(s string) string    { return SessionNote(s) }
func (d *stubStartDeps) Probe(ctx context.Context, sock string) (bool, bool) {
	return d.probe(ctx, sock)
}
func (d *stubStartDeps) FindBinary(ctx context.Context, bin string) string {
	return d.find(ctx, bin)
}
func (d *stubStartDeps) Launch(ctx context.Context, bin, sock string) (<-chan error, error) {
	d.launches++
	return d.launch(ctx, bin, sock)
}
func (d *stubStartDeps) WaitReady(ctx context.Context, sock string, exited <-chan error) error {
	return d.wait(ctx, sock, exited)
}

func TestStartServerBranches(t *testing.T) {
	t.Run("busy probe returns ErrBusy without launching", func(t *testing.T) {
		var s Starter
		d := &stubStartDeps{
			probe: func(context.Context, string) (bool, bool) { return false, false },
		}
		if err := StartServer(d, context.Background(), &s, "/tmp/h.sock", "herdr", "", "test"); !errors.Is(err, ErrBusy) || d.launches != 0 {
			t.Fatalf("err=%v launches=%d, want ErrBusy and 0 launches", err, d.launches)
		}
	})
	t.Run("missing binary returns ErrNotInstalled", func(t *testing.T) {
		var s Starter
		d := &stubStartDeps{
			probe: func(context.Context, string) (bool, bool) { return false, true },
			find:  func(context.Context, string) string { return "" },
		}
		if err := StartServer(d, context.Background(), &s, "/tmp/h.sock", "herdr", "", "test"); !errors.Is(err, ErrNotInstalled) || d.launches != 0 {
			t.Fatalf("err=%v launches=%d, want ErrNotInstalled and 0 launches", err, d.launches)
		}
	})
	t.Run("successful start records self-started socket", func(t *testing.T) {
		var s Starter
		d := &stubStartDeps{
			probe:  func(context.Context, string) (bool, bool) { return false, true },
			find:   func(context.Context, string) string { return "/opt/bin/herdr" },
			launch: func(context.Context, string, string) (<-chan error, error) { return nil, nil },
			wait:   func(context.Context, string, <-chan error) error { return nil },
		}
		if err := StartServer(d, context.Background(), &s, "/tmp/h.sock", "herdr", "", "test"); err != nil || d.launches != 1 || s.StartedSocket() != "/tmp/h.sock" {
			t.Fatalf("err=%v launches=%d started=%q", err, d.launches, s.StartedSocket())
		}
	})
}
