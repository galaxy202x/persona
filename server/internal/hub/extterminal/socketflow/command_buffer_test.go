package socketflow

import (
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestCommandBufferOversizedSingleCommandDoesNotDeadlockSend(t *testing.T) {
	var (
		mu       sync.Mutex
		q        CommandBuffer[string]
		done     = make(chan struct{})
		admitted = make(chan int, 1)
		finished = make(chan struct{})
	)
	go func() {
		defer close(finished)
		mu.Lock()
		defer mu.Unlock()
		q.Send(&mu, func() bool { return true }, "oversized", 256, 4, 64, done, func() {
			admitted <- q.Len()
		})
	}()

	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	select {
	case n := <-admitted:
		if n != 1 {
			t.Fatalf("admitted queue len = %d, want 1", n)
		}
	case <-timer.C:
		close(done)
		<-finished
		t.Fatal("Send deadlocked on an oversized single command into an empty CommandBuffer")
	}
	<-finished

	mu.Lock()
	defer mu.Unlock()
	if q.Push("second", 1, 4, 64) {
		t.Fatal("second command was admitted while oversized command occupied buffer")
	}
	got, ok := q.Pop()
	if !ok || got != "oversized" {
		t.Fatalf("Pop() = %q, %v; want %q, true", got, ok, "oversized")
	}
	if q.Len() != 0 || q.bytes != 0 {
		t.Fatalf("after Pop: len=%d bytes=%d, want 0, 0", q.Len(), q.bytes)
	}
}

func TestCommandBufferPopReleasesBackingArray(t *testing.T) {
	var q CommandBuffer[int]
	for i := range 32 {
		if !q.Push(i, 4, 64, 1024) {
			t.Fatalf("Push(%d) returned false", i)
		}
	}
	for i := range 32 {
		got, ok := q.Pop()
		if !ok || got != i {
			t.Fatalf("Pop() #%d = %d, %v; want %d, true", i, got, ok, i)
		}
	}
	if q.pending != nil || cap(q.pending) != 0 {
		t.Fatalf("drained buffer retained backing array: len=%d cap=%d", len(q.pending), cap(q.pending))
	}
	if q.bytes != 0 {
		t.Fatalf("drained buffer bytes = %d, want 0", q.bytes)
	}
}

func TestCommandBufferPushGuardsBounds(t *testing.T) {
	var q CommandBuffer[string]
	if q.Push("x", 1, 0, 64) {
		t.Fatal("Push admitted command with maxFrames=0")
	}
	if q.Push("x", 1, -1, 64) {
		t.Fatal("Push admitted command with negative maxFrames")
	}
	if !q.Push("neg", -10, 4, 64) {
		t.Fatal("Push rejected negative size on empty buffer")
	}
	if q.bytes != 0 {
		t.Fatalf("negative size corrupted bytes = %d, want 0", q.bytes)
	}
	if _, ok := q.Pop(); !ok {
		t.Fatal("Pop failed")
	}
}

func TestRapidCommandBufferModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxFrames := rapid.IntRange(1, 8).Draw(rt, "maxFrames")
		maxBytes := rapid.IntRange(0, 64).Draw(rt, "maxBytes")
		var q CommandBuffer[int]
		type item struct {
			val  int
			size int
		}
		var model []item
		modelBytes := 0
		seq := 0

		for range rapid.IntRange(1, 100).Draw(rt, "ops") {
			switch rapid.IntRange(0, 2).Draw(rt, "op") {
			case 0:
				seq++
				rawSize := rapid.IntRange(-4, 96).Draw(rt, "size")
				effSize := max(rawSize, 0)
				got := q.Push(seq, rawSize, maxFrames, maxBytes)
				want := len(model) == 0 || (len(model) < maxFrames && modelBytes+effSize <= maxBytes)
				if got != want {
					rt.Fatalf("Push(size=%d, maxFrames=%d, maxBytes=%d, len=%d, bytes=%d) = %v, want %v",
						rawSize, maxFrames, maxBytes, len(model), modelBytes, got, want)
				}
				if want {
					model = append(model, item{val: seq, size: effSize})
					modelBytes += effSize
				}
			case 1:
				got, ok := q.Peek()
				if len(model) == 0 {
					if ok {
						rt.Fatalf("Peek on empty buffer returned %d", got)
					}
				} else if !ok || got != model[0].val {
					rt.Fatalf("Peek = %d, %v; want %d, true", got, ok, model[0].val)
				}
			case 2:
				got, ok := q.Pop()
				if len(model) == 0 {
					if ok {
						rt.Fatalf("Pop on empty buffer returned %d", got)
					}
				} else {
					if !ok || got != model[0].val {
						rt.Fatalf("Pop = %d, %v; want %d, true", got, ok, model[0].val)
					}
					modelBytes -= model[0].size
					model = model[1:]
				}
			}

			if q.Len() != len(model) || q.bytes != modelBytes {
				rt.Fatalf("state len=%d bytes=%d, want len=%d bytes=%d", q.Len(), q.bytes, len(model), modelBytes)
			}
			if len(model) == 0 && (q.pending != nil || cap(q.pending) != 0) {
				rt.Fatalf("drained buffer retained backing array: cap=%d", cap(q.pending))
			}
		}
	})
}
