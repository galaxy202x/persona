package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestFileCopyOperationReportsCompletion(t *testing.T) {
	n, home := testNode(t)
	makeFile(t, filepath.Join(home, "proj", "a.txt"), "abcd")
	if err := os.Mkdir(filepath.Join(home, "dest"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := makeCall(t, n, "file.copy", map[string]any{"operation_id": "op-copy-1", "paths": []string{"~/proj/a.txt"}, "dir": "~/dest"}); err != nil {
		t.Fatal(err)
	}
	raw, err := n.handle(context.Background(), "file.operation", json.RawMessage(`{"operation_id":"op-copy-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(raw)
	var op proto.FileOperation
	if err := json.Unmarshal(b, &op); err != nil {
		t.Fatal(err)
	}
	if op.ID != "op-copy-1" || op.Kind != "copy" || op.State != "done" || op.FilesDone != 1 || op.FilesTotal != 1 || op.BytesDone != 4 || op.BytesTotal != 4 {
		t.Fatalf("operation = %+v", op)
	}
}

// startHeld starts a file operation and returns once its first write waits for unblock.
func (f *uploadRPCFixture) startHeld(t *testing.T, method string, args map[string]any) (context.CancelFunc, chan error, func()) {
	t.Helper()
	f.peer.Cancels = map[string]bool{method: true}
	started, release := make(chan struct{}), make(chan struct{})
	var startedOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	f.n.fileOps.afterWrite = func() {
		startedOnce.Do(func() { close(started) })
		<-release
	}
	t.Cleanup(func() { f.n.fileOps.afterWrite = nil; unblock() })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.peer.Call(ctx, method, args, nil) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("%s ended before its first write: %v", method, err)
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not reach its first write", method)
	}
	return cancel, done, unblock
}

func TestFileCopyOperationCancelRemovesPartialFile(t *testing.T) {
	f := newUploadRPCFixture(t)
	home := f.n.home
	data := bytes.Repeat([]byte("x"), 4<<20)
	makeFile(t, filepath.Join(home, "a.txt"), string(data))
	if err := os.Mkdir(filepath.Join(home, "dest"), 0o755); err != nil {
		t.Fatal(err)
	}
	cancel, done, unblock := f.startHeld(t, "file.copy", map[string]any{"operation_id": "op-copy-cancel", "paths": []string{"~/a.txt"}, "dir": "~/dest"})
	var op proto.FileOperation
	statusCtx, statusCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer statusCancel()
	statusArgs := map[string]any{"operation_id": "op-copy-cancel"}
	if err := f.peer.Call(statusCtx, "file.operation", statusArgs, &op); err != nil {
		t.Fatal(err)
	}
	if op.State != proto.FileOperationRunning || op.BytesDone == 0 || op.BytesTotal != int64(len(data)) || op.FilesTotal != 1 {
		t.Fatalf("running operation = %+v", op)
	}
	cancel()
	if err := awaitUpload(t, done); err == nil {
		t.Fatal("cancelled copy succeeded")
	}
	// This request follows the cancel frame on the same connection. Wait for its reply before letting the copy finish.
	if err := f.peer.Call(statusCtx, "file.operation", statusArgs, &op); err != nil {
		t.Fatal(err)
	}
	unblock()
	waitFor(t, "cancelled file operation", func() bool {
		return f.peer.Call(statusCtx, "file.operation", statusArgs, &op) == nil && op.State == proto.FileOperationCancelled
	})
	if op.State != proto.FileOperationCancelled {
		t.Fatalf("settled operation = %+v", op)
	}
	if _, err := os.Stat(filepath.Join(home, "dest", "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("partial output remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "a.txt")); err != nil {
		t.Fatalf("source was changed: %v", err)
	}
}

func TestFileCopyOperationCancelRestoresReplacedFile(t *testing.T) {
	skipOnRecycleBin(t)
	f := newUploadRPCFixture(t)
	home := f.n.home
	data := bytes.Repeat([]byte("x"), 4<<20)
	makeFile(t, filepath.Join(home, "a.txt"), string(data))
	if err := os.Mkdir(filepath.Join(home, "dest"), 0o755); err != nil {
		t.Fatal(err)
	}
	makeFile(t, filepath.Join(home, "dest", "a.txt"), "original")
	cancel, done, unblock := f.startHeld(t, "file.copy", map[string]any{"operation_id": "op-copy-replace-cancel", "paths": []string{"~/a.txt"}, "dir": "~/dest", "conflict": "replace"})
	cancel()
	if err := awaitUpload(t, done); err == nil {
		t.Fatal("cancelled replacement succeeded")
	}
	var op proto.FileOperation
	statusCtx, statusCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer statusCancel()
	statusArgs := map[string]any{"operation_id": "op-copy-replace-cancel"}
	// This request follows the cancel frame on the same connection. Wait for its reply before letting the copy finish.
	if err := f.peer.Call(statusCtx, "file.operation", statusArgs, &op); err != nil {
		t.Fatal(err)
	}
	unblock()
	waitFor(t, "cancelled replacement operation", func() bool {
		return f.peer.Call(statusCtx, "file.operation", statusArgs, &op) == nil && op.State == proto.FileOperationCancelled
	})
	got, err := os.ReadFile(filepath.Join(home, "dest", "a.txt"))
	if err != nil {
		t.Fatalf("replaced destination was not restored: %v", err)
	}
	if string(got) != "original" {
		t.Fatalf("replaced destination was not restored: got %d bytes, want the 8 original bytes", len(got))
	}
}

func TestFileZipOperationReportsCompletion(t *testing.T) {
	n, home := testNode(t)
	makeFile(t, filepath.Join(home, "proj", "a.txt"), "abcd")
	if _, err := makeCall(t, n, "file.zip", map[string]any{"operation_id": "op-zip-1", "paths": []string{"~/proj/a.txt"}, "dir": "~/proj", "name": "out"}); err != nil {
		t.Fatal(err)
	}
	raw, err := n.handle(context.Background(), "file.operation", json.RawMessage(`{"operation_id":"op-zip-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(raw)
	var op proto.FileOperation
	if err := json.Unmarshal(b, &op); err != nil {
		t.Fatal(err)
	}
	if op.ID != "op-zip-1" || op.Kind != "zip" || op.State != "done" || op.FilesDone != 1 || op.FilesTotal != 1 || op.BytesDone != 4 || op.BytesTotal != 4 {
		t.Fatalf("operation = %+v", op)
	}
}

func TestFileZipOperationCancelRemovesPartialFile(t *testing.T) {
	f := newUploadRPCFixture(t)
	home := f.n.home
	data := bytes.Repeat([]byte("z"), 4<<20)
	makeFile(t, filepath.Join(home, "a.txt"), string(data))
	cancel, done, unblock := f.startHeld(t, "file.zip", map[string]any{"operation_id": "op-zip-cancel", "paths": []string{"~/a.txt"}, "dir": "~", "name": "out.zip"})
	var op proto.FileOperation
	statusCtx, statusCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer statusCancel()
	statusArgs := map[string]any{"operation_id": "op-zip-cancel"}
	if err := f.peer.Call(statusCtx, "file.operation", statusArgs, &op); err != nil {
		t.Fatal(err)
	}
	if op.State != proto.FileOperationRunning || op.BytesDone == 0 || op.BytesTotal != int64(len(data)) || op.FilesTotal != 1 {
		t.Fatalf("running operation = %+v", op)
	}
	cancel()
	if err := awaitUpload(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("zip call returned %v, want cancellation", err)
	}
	// This request follows the cancel frame on the same connection. Wait for its reply before letting the zip finish.
	if err := f.peer.Call(statusCtx, "file.operation", statusArgs, &op); err != nil {
		t.Fatal(err)
	}
	unblock()
	waitFor(t, "cancelled zip operation", func() bool {
		return f.peer.Call(statusCtx, "file.operation", statusArgs, &op) == nil && op.State == proto.FileOperationCancelled
	})
	if _, err := os.Stat(filepath.Join(home, "out.zip")); !os.IsNotExist(err) {
		t.Fatalf("partial zip remains: %v", err)
	}
	parts, err := filepath.Glob(filepath.Join(home, ".persona-zip-*"))
	if err != nil || len(parts) != 0 {
		t.Fatalf("temporary zip files remain: %v, %v", parts, err)
	}
}
