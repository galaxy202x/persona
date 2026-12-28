//go:build unix

package nodecmd

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/node"
)

func TestStdioRelayRefusedSocketOwnership(t *testing.T) {
	shortResidentHome(t)
	path := node.AttachSocketPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	release, err := link.LockFile(path+".run", false)
	if err != nil {
		t.Fatal(err)
	}
	// While the owner holds the lock, startup must keep waiting, even on refusal.
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	ok, err := node.Relay(ctx, strings.NewReader(""), io.Discard)
	cancel()
	release()
	if !ok || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held lock: relay = %v, %v", ok, err)
	}

	// The identical socket without an owner must fall back before the restart budget.
	ctx, cancel = context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if ok, err := node.Relay(ctx, strings.NewReader(""), io.Discard); ok || err != nil {
		t.Fatalf("free lock: relay = %v, %v", ok, err)
	}
	if after, err := os.Lstat(path); err != nil || !os.SameFile(before, after) {
		t.Fatalf("relay changed the socket: %v", err)
	}
}
