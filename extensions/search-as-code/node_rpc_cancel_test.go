package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestNodeWorkerRPCPropagatesCancellation(t *testing.T) {
	dir := t.TempDir()
	writePlainSession(t, dir, "s-a", "/work/alpha", "database timeout", t0)
	w := newNodeWorker(t.TempDir(), configSpec{SessionDirs: dir})

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	searchParams := mcpJSON(t, nodeSearchParams{Program: SearchProgram{Steps: []StepSpec{{Op: "scan_sessions"}}}})
	if _, err := w.rpc(canceled, "search", searchParams); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled search err = %v, want context.Canceled", err)
	}
	if _, err := w.rpc(canceled, "index", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled index err = %v, want context.Canceled", err)
	}
	if _, err := w.rpc(canceled, "projects", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled projects err = %v, want context.Canceled", err)
	}

	oldHook := sessionParseHook
	t.Cleanup(func() { sessionParseHook = oldHook })
	entered := make(chan struct{})
	var once sync.Once
	sessionParseHook = func(ctx context.Context) error {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() {
		_, err := w.rpc(ctx, "search", searchParams)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("node search did not reach the parse hook")
	}
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("mid-scan cancel err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("node search ignored mid-scan cancellation")
	}
}
