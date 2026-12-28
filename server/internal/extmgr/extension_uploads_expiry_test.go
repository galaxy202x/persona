package extmgr

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func installUploadTestExtension(t *testing.T) (*Manager, http.Handler, string, string) {
	t.Helper()
	h, _ := extensionTestHub(t)
	mux := h.routes()
	master := h.cfg.Token
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", master, `{"source":"dir:`+uploadPackage(t)+`"}`)
	if code != http.StatusOK {
		t.Fatalf("preview: %d %v", code, pv)
	}
	if code, out := call(t, mux, "POST", "/api/v1/extensions/-/install", master,
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"])); code != http.StatusOK {
		t.Fatalf("install: %d %v", code, out)
	}
	waitLong(t, "the extension up", func() bool {
		hp := h.extensions.get("example-ui")
		return hp != nil && hp.proc != nil && hp.proc.Ready()
	})
	dir := filepath.Join(h.extensions.reg.DataDir("example-ui"), uploadDir)
	return h, mux, master, dir
}

type blockingChunkReader struct {
	prefix  string
	suffix  string
	sentPre bool
	sentSuf bool
	started chan struct{}
	release chan struct{}
}

func (r *blockingChunkReader) Read(p []byte) (int, error) {
	if !r.sentPre {
		r.sentPre = true
		n := copy(p, r.prefix)
		close(r.started)
		return n, nil
	}
	<-r.release
	if !r.sentSuf {
		r.sentSuf = true
		n := copy(p, r.suffix)
		return n, io.EOF
	}
	return 0, io.EOF
}

func TestExtensionUploadsEnforceExpiryWithoutNewStart(t *testing.T) {
	h, mux, master, dir := installUploadTestExtension(t)
	var nowNano atomic.Int64
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	nowNano.Store(base.UnixNano())
	h.uploads.now = func() time.Time { return time.Unix(0, nowNano.Load()).UTC() }

	start := func(name string, size int) string {
		t.Helper()
		code, out := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/list/uploads", master,
			fmt.Sprintf(`{"name":%q,"size":%d}`, name, size))
		if code != http.StatusOK {
			t.Fatalf("start %s: %d %v", name, code, out)
		}
		return out["id"].(string)
	}

	t.Run("put_chunk_rejects_expired_upload_without_new_start", func(t *testing.T) {
		nowNano.Store(base.UnixNano())
		uid := start("stale-chunk.txt", 5)

		// Advance clock past uploadExpiry without calling startUpload again.
		nowNano.Store(base.Add(uploadExpiry + time.Minute).UnixNano())
		code, out, _ := putChunk(t, mux, master, "/api/v1/extensions/example-ui/-/uploads/"+uid+"?offset=0", "hello")
		if code != http.StatusNotFound {
			t.Fatalf("PUT chunk on expired upload = %d (%v), want 404", code, out)
		}
		if _, err := os.Stat(filepath.Join(dir, uid+".part")); !os.IsNotExist(err) {
			t.Fatalf("expired upload part file still exists: %v", err)
		}
	})

	t.Run("claim_rejects_expired_finished_upload_without_new_start", func(t *testing.T) {
		nowNano.Store(base.UnixNano())
		uid := start("stale-claim.txt", 5)
		if code, out, _ := putChunk(t, mux, master, "/api/v1/extensions/example-ui/-/uploads/"+uid+"?offset=0", "hello"); code != http.StatusOK {
			t.Fatalf("PUT chunk before expiry: %d %v", code, out)
		}

		// Advance clock past uploadExpiry without calling startUpload again.
		nowNano.Store(base.Add(uploadExpiry + time.Minute).UnixNano())
		code, out := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/list", master,
			fmt.Sprintf(`{"action":"import","uploads":[%q]}`, uid))
		if code != http.StatusNotFound {
			t.Fatalf("claim expired finished upload = %d (%v), want 404", code, out)
		}
		if _, err := os.Stat(filepath.Join(dir, uid+".part")); !os.IsNotExist(err) {
			t.Fatalf("expired finished upload part file still exists: %v", err)
		}
	})

	t.Run("exact_expiry_boundary_rejected", func(t *testing.T) {
		nowNano.Store(base.UnixNano())
		uid := start("boundary.txt", 3)

		nowNano.Store(base.Add(uploadExpiry).UnixNano())
		code, out, _ := putChunk(t, mux, master, "/api/v1/extensions/example-ui/-/uploads/"+uid+"?offset=0", "abc")
		if code != http.StatusNotFound {
			t.Fatalf("PUT chunk at exact ExpiresAt = %d (%v), want 404", code, out)
		}
	})
}

func TestExtensionUploadCancelWhileChunkWriting(t *testing.T) {
	h, mux, master, dir := installUploadTestExtension(t)
	code, started := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/list/uploads", master, `{"name":"inflight.txt","size":6}`)
	if code != http.StatusOK {
		t.Fatalf("start: %d %v", code, started)
	}
	uid := started["id"].(string)

	reader := &blockingChunkReader{
		prefix:  "hel",
		suffix:  "lo!",
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	putErrCh := make(chan error, 1)
	go func() {
		_, err := h.putChunk("example-ui", uid, 0, reader)
		putErrCh <- err
	}()

	<-reader.started

	// Cancel the upload while the chunk write is in flight.
	delCode, delOut := call(t, mux, "DELETE", "/api/v1/extensions/example-ui/-/uploads/"+uid, master, "")
	if delCode != http.StatusNoContent {
		close(reader.release)
		<-putErrCh
		t.Fatalf("DELETE during in-flight chunk = %d (%v), want 204", delCode, delOut)
	}

	close(reader.release)
	putErr := <-putErrCh
	if putErr == nil {
		t.Fatal("in-flight putChunk succeeded after upload was canceled, want error")
	}
	if _, err := os.Stat(filepath.Join(dir, uid+".part")); !os.IsNotExist(err) {
		t.Fatalf("canceled upload part file still exists after chunk finished: %v", err)
	}
	actCode, actOut := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/list", master,
		fmt.Sprintf(`{"action":"import","uploads":[%q]}`, uid))
	if actCode != http.StatusNotFound {
		t.Fatalf("claiming canceled upload = %d (%v), want 404", actCode, actOut)
	}
}

func TestRapidExtensionUploadLifecycleExpiryAndCancel(t *testing.T) {
	h, _, _, dir := installUploadTestExtension(t)
	_, item, err := h.uploadPage("example-ui", "list")
	if err != nil {
		t.Fatalf("uploadPage: %v", err)
	}

	var nowNano atomic.Int64
	h.uploads.now = func() time.Time { return time.Unix(0, nowNano.Load()).UTC() }

	type modelUpload struct {
		created  time.Time
		size     int64
		received int64
		live     bool
	}

	rapid.Check(t, func(rt *rapid.T) {
		// Reset pending uploads between rapid traces.
		h.uploads.mu.Lock()
		for id, u := range h.uploads.m {
			_ = os.Remove(u.part())
			delete(h.uploads.m, id)
		}
		h.uploads.mu.Unlock()

		curTime := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
		nowNano.Store(curTime.UnixNano())
		model := map[string]*modelUpload{}
		var ids []string

		steps := rapid.IntRange(4, 16).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			// 0=start, 1=advance_clock, 2=put_chunk, 3=cancel, 4=claim
			op := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("op_%d", step))
			if len(ids) == 0 && op >= 2 {
				op = 0
			}
			switch op {
			case 0:
				size := int64(rapid.IntRange(0, 12).Draw(rt, fmt.Sprintf("size_%d", step)))
				u, err := h.startUpload("example-ui", "list", fmt.Sprintf("f%d.txt", step), size)
				if err != nil {
					rt.Fatalf("step %d startUpload: %v", step, err)
				}
				model[u.id] = &modelUpload{created: curTime, size: size, live: true}
				ids = append(ids, u.id)
			case 1:
				mins := rapid.IntRange(1, 90).Draw(rt, fmt.Sprintf("advance_min_%d", step))
				curTime = curTime.Add(time.Duration(mins) * time.Minute)
				nowNano.Store(curTime.UnixNano())
			case 2:
				uid := rapid.SampledFrom(ids).Draw(rt, fmt.Sprintf("put_uid_%d", step))
				m := model[uid]
				expired := !m.created.After(curTime.Add(-uploadExpiry))
				chunkLen := int64(rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("chunk_len_%d", step)))
				if m.live && !expired && m.received+chunkLen > m.size {
					chunkLen = m.size - m.received
				}
				got, err := h.putChunk("example-ui", uid, m.received, strings.NewReader(strings.Repeat("a", int(chunkLen))))
				if !m.live || expired {
					if err == nil {
						rt.Fatalf("step %d putChunk on dead/expired upload %s succeeded (got=%d, live=%v, expired=%v)",
							step, uid, got, m.live, expired)
					}
					m.live = false
					if _, statErr := os.Stat(filepath.Join(dir, uid+".part")); !os.IsNotExist(statErr) {
						rt.Fatalf("step %d expired/dead upload %s kept part file: %v", step, uid, statErr)
					}
				} else {
					if err != nil {
						rt.Fatalf("step %d putChunk on live upload %s failed: %v", step, uid, err)
					}
					m.received += chunkLen
					if got != m.received {
						rt.Fatalf("step %d putChunk received=%d want %d", step, got, m.received)
					}
				}
			case 3:
				uid := rapid.SampledFrom(ids).Draw(rt, fmt.Sprintf("cancel_uid_%d", step))
				m := model[uid]
				expired := !m.created.After(curTime.Add(-uploadExpiry))
				ok := h.cancelUpload("example-ui", uid)
				wantOK := m.live && !expired
				if ok != wantOK {
					rt.Fatalf("step %d cancelUpload(%s) = %v, want %v (live=%v expired=%v)", step, uid, ok, wantOK, m.live, expired)
				}
				m.live = false
				if _, statErr := os.Stat(filepath.Join(dir, uid+".part")); !os.IsNotExist(statErr) {
					rt.Fatalf("step %d canceled/expired upload %s kept part file: %v", step, uid, statErr)
				}
			case 4:
				uid := rapid.SampledFrom(ids).Draw(rt, fmt.Sprintf("claim_uid_%d", step))
				m := model[uid]
				expired := !m.created.After(curTime.Add(-uploadExpiry))
				files, done, err := h.claimUploads("example-ui", item, []string{uid})
				switch {
				case !m.live || expired:
					if err == nil {
						done()
						rt.Fatalf("step %d claimUploads on dead/expired upload %s succeeded (live=%v expired=%v)", step, uid, m.live, expired)
					}
					m.live = false
					if _, statErr := os.Stat(filepath.Join(dir, uid+".part")); !os.IsNotExist(statErr) {
						rt.Fatalf("step %d expired upload %s kept part file after claim: %v", step, uid, statErr)
					}
				case m.received != m.size:
					if err == nil {
						done()
						rt.Fatalf("step %d claimUploads on unfinished upload %s succeeded (%d/%d)", step, uid, m.received, m.size)
					}
				default:
					if err != nil {
						rt.Fatalf("step %d claimUploads on finished live upload %s failed: %v", step, uid, err)
					}
					if len(files) != 1 || int64(files[0].Size) != m.size {
						done()
						rt.Fatalf("step %d claimed files=%+v want size %d", step, files, m.size)
					}
					done()
					m.live = false
				}
			}
		}
	})
}
