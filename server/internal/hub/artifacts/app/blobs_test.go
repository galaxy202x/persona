package artifactapp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestUploadsPutChunkPrematureDonePreservesState(t *testing.T) {
	now := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
	payload := []byte("0123456789")
	sha := sha256Hex(payload)

	t.Run("mid_stream_premature_done_allows_retry", func(t *testing.T) {
		var blobs Blobs
		var uploads Uploads

		res, err := uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr1", assistantwire.ArtifactBlobPutParams{
			SHA256:     sha,
			Offset:     0,
			TotalBytes: int64(len(payload)),
			Data:       payload[:4],
		}, 1024, 4096, now)
		if err != nil || res.Complete || res.SizeBytes != 4 {
			t.Fatalf("first chunk = (%+v, %v), want SizeBytes=4 Complete=false", res, err)
		}

		// Premature Done at offset 4 with only 2 of the remaining 6 bytes must fail
		// without mutating the in-flight upload's offset, buffer, or updatedAt.
		_, err = uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr1", assistantwire.ArtifactBlobPutParams{
			SHA256:     sha,
			Offset:     4,
			TotalBytes: int64(len(payload)),
			Data:       payload[4:6],
			Done:       true,
		}, 1024, 4096, now.Add(time.Minute))
		var rpcErr *rpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != "invalid_request" || rpcErr.Message != "incomplete blob upload" {
			t.Fatalf("premature Done err = %v, want invalid_request/incomplete blob upload", err)
		}

		// Retrying offset 4 without premature Done must succeed and complete cleanly.
		res, err = uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr1", assistantwire.ArtifactBlobPutParams{
			SHA256:     sha,
			Offset:     4,
			TotalBytes: int64(len(payload)),
			Data:       payload[4:6],
		}, 1024, 4096, now.Add(2*time.Minute))
		if err != nil || res.Complete || res.SizeBytes != 6 {
			t.Fatalf("retry chunk = (%+v, %v), want SizeBytes=6 Complete=false", res, err)
		}

		res, err = uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr1", assistantwire.ArtifactBlobPutParams{
			SHA256:     sha,
			Offset:     6,
			TotalBytes: int64(len(payload)),
			Data:       payload[6:],
			Done:       true,
		}, 1024, 4096, now.Add(3*time.Minute))
		if err != nil || !res.Complete || res.SizeBytes != int64(len(payload)) {
			t.Fatalf("final chunk = (%+v, %v), want Complete=true SizeBytes=%d", res, err, len(payload))
		}
		got, err := blobs.Read("", sha)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("stored blob = (%q, %v), want %q", got, err, payload)
		}
	})

	t.Run("offset_zero_premature_done_does_not_create_or_clobber_upload", func(t *testing.T) {
		var blobs Blobs
		var uploads Uploads

		// Premature Done at offset 0 with no prior upload must leave uploads map empty.
		_, err := uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr1", assistantwire.ArtifactBlobPutParams{
			SHA256:     sha,
			Offset:     0,
			TotalBytes: int64(len(payload)),
			Data:       payload[:4],
			Done:       true,
		}, 1024, 4096, now)
		if err == nil {
			t.Fatal("expected premature Done at offset 0 to fail")
		}
		uploads.mu.Lock()
		n := len(uploads.m)
		uploads.mu.Unlock()
		if n != 0 {
			t.Fatalf("premature Done at offset 0 left %d stale upload entries", n)
		}

		// Existing valid in-flight upload must not be clobbered by a rejected offset-0 premature Done.
		if _, err := uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr1", assistantwire.ArtifactBlobPutParams{
			SHA256:     sha,
			Offset:     0,
			TotalBytes: int64(len(payload)),
			Data:       payload[:4],
		}, 1024, 4096, now); err != nil {
			t.Fatalf("valid chunk 0: %v", err)
		}
		if _, err := uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr1", assistantwire.ArtifactBlobPutParams{
			SHA256:     sha,
			Offset:     0,
			TotalBytes: int64(len(payload)),
			Data:       []byte("x"),
			Done:       true,
		}, 1024, 4096, now.Add(time.Second)); err == nil {
			t.Fatal("expected rejected offset-0 premature Done to fail")
		}
		res, err := uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr1", assistantwire.ArtifactBlobPutParams{
			SHA256:     sha,
			Offset:     4,
			TotalBytes: int64(len(payload)),
			Data:       payload[4:],
			Done:       true,
		}, 1024, 4096, now.Add(2*time.Second))
		if err != nil || !res.Complete {
			t.Fatalf("existing upload was clobbered: (%+v, %v)", res, err)
		}
	})
}

func TestUploadsPutChunkOffsetOverflowRejected(t *testing.T) {
	now := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
	sha := sha256Hex([]byte("hello"))
	var blobs Blobs
	var uploads Uploads

	_, err := uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr1", assistantwire.ArtifactBlobPutParams{
		SHA256:     sha,
		Offset:     math.MaxInt64,
		TotalBytes: 5,
		Data:       []byte("hello"),
	}, 1024, 4096, now)
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != "invalid_request" || rpcErr.Message != "chunk exceeds declared total_bytes" {
		t.Fatalf("overflow offset err = %v, want invalid_request/chunk exceeds declared total_bytes", err)
	}
}

func TestBlobsReadMemoryReturnsDefensiveCopy(t *testing.T) {
	now := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
	orig := []byte("immutable content")
	var blobs Blobs
	sha, err := blobs.Put(context.Background(), "", nil, orig, 4096, now)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	first, err := blobs.Read("", sha)
	if err != nil {
		t.Fatalf("Read 1: %v", err)
	}
	first[0] = 'X'

	second, err := blobs.Read("", sha)
	if err != nil {
		t.Fatalf("Read 2: %v", err)
	}
	if !bytes.Equal(second, orig) {
		t.Fatalf("mutating Read slice corrupted stored blob: got %q, want %q", second, orig)
	}
}

func TestUploadsPutChunkStateMachineRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
		payload := rapid.SliceOfN(rapid.Byte(), 0, 128).Draw(rt, "payload")
		sha := sha256Hex(payload)
		total := int64(len(payload))
		var blobs Blobs
		var uploads Uploads

		var received int64
		var started bool
		completed := false
		steps := rapid.IntRange(1, 25).Draw(rt, "steps")
		for step := 0; step < steps && !completed; step++ {
			action := rapid.IntRange(0, 4).Draw(rt, "action")
			switch action {
			case 0, 1: // valid next chunk (possibly premature Done or final)
				rem := total - received
				chunkLen := int64(0)
				if rem > 0 {
					chunkLen = rapid.Int64Range(1, rem).Draw(rt, "chunkLen")
				}
				done := rapid.Bool().Draw(rt, "done")
				res, err := uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr", assistantwire.ArtifactBlobPutParams{
					SHA256:     sha,
					Offset:     received,
					TotalBytes: total,
					Data:       payload[received : received+chunkLen],
					Done:       done,
				}, 1024, 4096, now.Add(time.Duration(step)*time.Second))
				next := received + chunkLen
				if done && next != total {
					if err == nil {
						rt.Fatalf("premature Done succeeded at received=%d chunkLen=%d total=%d", received, chunkLen, total)
					}
					continue
				}
				if err != nil {
					rt.Fatalf("valid chunk failed: %v (received=%d chunkLen=%d total=%d done=%v)", err, received, chunkLen, total, done)
				}
				received = next
				if received == total {
					if !res.Complete || res.SizeBytes != total {
						rt.Fatalf("final result = %+v, want Complete=true SizeBytes=%d", res, total)
					}
					completed = true
					started = false
				} else {
					if res.Complete || res.SizeBytes != received {
						rt.Fatalf("partial result = %+v, want Complete=false SizeBytes=%d", res, received)
					}
					started = true
				}
			case 2: // out-of-order offset must be rejected without mutating state
				badOff := rapid.Int64Range(1, total+5).Draw(rt, "badOff")
				if started && badOff == received {
					badOff++
				}
				_, err := uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr", assistantwire.ArtifactBlobPutParams{
					SHA256:     sha,
					Offset:     badOff,
					TotalBytes: total,
					Data:       []byte("z"),
				}, 1024, 4096, now.Add(time.Duration(step)*time.Second))
				if err == nil {
					rt.Fatalf("out-of-order chunk at %d (received=%d started=%v) succeeded", badOff, received, started)
				}
			case 3: // premature Done at offset 0 must not disturb existing progress
				if total > 0 {
					chunkLen := rapid.Int64Range(0, total-1).Draw(rt, "short0")
					_, err := uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr", assistantwire.ArtifactBlobPutParams{
						SHA256:     sha,
						Offset:     0,
						TotalBytes: total,
						Data:       payload[:chunkLen],
						Done:       true,
					}, 1024, 4096, now.Add(time.Duration(step)*time.Second))
					if err == nil {
						rt.Fatalf("offset-0 premature Done succeeded with %d/%d bytes", chunkLen, total)
					}
				}
			case 4: // valid restart at offset 0
				chunkLen := int64(0)
				if total > 0 {
					chunkLen = rapid.Int64Range(0, total).Draw(rt, "restartLen")
				}
				res, err := uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr", assistantwire.ArtifactBlobPutParams{
					SHA256:     sha,
					Offset:     0,
					TotalBytes: total,
					Data:       payload[:chunkLen],
				}, 1024, 4096, now.Add(time.Duration(step)*time.Second))
				if err != nil {
					rt.Fatalf("restart chunk failed: %v", err)
				}
				received = chunkLen
				if received == total {
					if !res.Complete {
						rt.Fatalf("full restart did not complete")
					}
					completed = true
					started = false
				} else {
					started = true
				}
			}
		}

		// Finish remaining bytes and assert stored content equals payload verbatim.
		if !completed {
			res, err := uploads.PutChunk(context.Background(), &blobs, "", nil, "mgr", assistantwire.ArtifactBlobPutParams{
				SHA256:     sha,
				Offset:     received,
				TotalBytes: total,
				Data:       payload[received:],
				Done:       true,
			}, 1024, 4096, now.Add(time.Minute))
			if err != nil || !res.Complete || res.SizeBytes != total {
				rt.Fatalf("finalizing remaining bytes failed: res=%+v err=%v (received=%d total=%d)", res, err, received, total)
			}
		}
		got, err := blobs.Read("", sha)
		if err != nil || !bytes.Equal(got, payload) {
			rt.Fatalf("stored blob mismatch: got %x err=%v want %x", got, err, payload)
		}
		uploads.mu.Lock()
		remaining := len(uploads.m)
		uploads.mu.Unlock()
		if remaining != 0 {
			rt.Fatalf("uploads map still has %d entries after completion", remaining)
		}
	})
}
