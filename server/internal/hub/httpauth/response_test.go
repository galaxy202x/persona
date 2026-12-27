package httpauth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

type flushCaptureWriter struct {
	header          http.Header
	flushed         bool
	cacheAtFlush    string
	flushErr        error
	statusAtCapture int
}

func newFlushCaptureWriter() *flushCaptureWriter {
	return &flushCaptureWriter{header: make(http.Header)}
}

func (w *flushCaptureWriter) Header() http.Header         { return w.header }
func (w *flushCaptureWriter) WriteHeader(code int)        { w.statusAtCapture = code }
func (w *flushCaptureWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *flushCaptureWriter) FlushError() error {
	w.flushed = true
	w.cacheAtFlush = w.header.Get("Cache-Control")
	return w.flushErr
}

type nonFlushableWriter struct {
	header http.Header
}

func (w *nonFlushableWriter) Header() http.Header         { return w.header }
func (w *nonFlushableWriter) WriteHeader(int)             {}
func (w *nonFlushableWriter) Write(p []byte) (int, error) { return len(p), nil }

func TestSignedNoStoreWriterFlushEnforcesCacheControl(t *testing.T) {
	t.Run("http.Flusher before write or WriteHeader", func(t *testing.T) {
		raw := newFlushCaptureWriter()
		w := AuthenticatedWriter(raw, true)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("signed writer does not implement http.Flusher")
		}
		flusher.Flush()
		if !raw.flushed {
			t.Fatal("underlying writer was not flushed")
		}
		if raw.cacheAtFlush != SignedNoStoreHeader {
			t.Fatalf("Cache-Control at flush = %q, want %q", raw.cacheAtFlush, SignedNoStoreHeader)
		}
	})

	t.Run("ResponseController.Flush after deleting Cache-Control", func(t *testing.T) {
		raw := newFlushCaptureWriter()
		w := AuthenticatedWriter(raw, true)
		w.Header().Del("Cache-Control")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Fatalf("Flush() error = %v", err)
		}
		if !raw.flushed {
			t.Fatal("underlying writer was not flushed")
		}
		if raw.cacheAtFlush != SignedNoStoreHeader {
			t.Fatalf("Cache-Control at flush = %q, want %q", raw.cacheAtFlush, SignedNoStoreHeader)
		}
	})

	t.Run("ResponseController.Flush after 103 Early Hints", func(t *testing.T) {
		raw := newFlushCaptureWriter()
		w := AuthenticatedWriter(raw, true)
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Cache-Control", "public, max-age=60")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Fatalf("Flush() error = %v", err)
		}
		if raw.cacheAtFlush != SignedNoStoreHeader {
			t.Fatalf("Cache-Control at flush after 103 = %q, want %q", raw.cacheAtFlush, SignedNoStoreHeader)
		}
	})

	t.Run("ResponseController.Flush propagates ErrNotSupported", func(t *testing.T) {
		raw := &nonFlushableWriter{header: make(http.Header)}
		w := AuthenticatedWriter(raw, true)
		err := http.NewResponseController(w).Flush()
		if !errors.Is(err, http.ErrNotSupported) {
			t.Fatalf("Flush() error = %v, want %v", err, http.ErrNotSupported)
		}
	})

	t.Run("ResponseController.Flush propagates underlying flush error", func(t *testing.T) {
		wantErr := errors.New("broken pipe")
		raw := newFlushCaptureWriter()
		raw.flushErr = wantErr
		w := AuthenticatedWriter(raw, true)
		err := http.NewResponseController(w).Flush()
		if !errors.Is(err, wantErr) {
			t.Fatalf("Flush() error = %v, want %v", err, wantErr)
		}
	})
}

func TestAuthMarksStripsForgedHeaderOnImplicitEmpty200(t *testing.T) {
	t.Run("forged header without Write or WriteHeader", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h := AuthMarks(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(extwire.HeaderAuthRefused, "forged")
		}))
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/test", nil))
		if got := rec.Header().Get(extwire.HeaderAuthRefused); got != "" {
			t.Fatalf("forged %s leaked on implicit 200: %q", extwire.HeaderAuthRefused, got)
		}
	})

	t.Run("forged header after 103 Early Hints without final write", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h := AuthMarks(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusEarlyHints)
			w.Header().Set(extwire.HeaderAuthRefused, "forged")
		}))
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/test", nil))
		if got := rec.Header().Get(extwire.HeaderAuthRefused); got != "" {
			t.Fatalf("forged %s leaked after 103 + implicit 200: %q", extwire.HeaderAuthRefused, got)
		}
	})

	t.Run("legitimate MarkRefused preserved on implicit empty 200", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h := AuthMarks(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			MarkRefused(w, r, "revoked")
		}))
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/test", nil))
		if got := rec.Header().Get(extwire.HeaderAuthRefused); got != "revoked" {
			t.Fatalf("%s = %q, want %q", extwire.HeaderAuthRefused, got, "revoked")
		}
	})

	t.Run("101 Switching Protocols marks headers sent", func(t *testing.T) {
		rec := httptest.NewRecorder()
		sentAfter101 := false
		h := AuthMarks(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mw := w.(*markedWriter)
			w.Header().Set(extwire.HeaderAuthRefused, "forged")
			w.WriteHeader(http.StatusSwitchingProtocols)
			sentAfter101 = mw.sent
		}))
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/ws", nil))
		if got := rec.Header().Get(extwire.HeaderAuthRefused); got != "" {
			t.Fatalf("forged %s leaked on 101: %q", extwire.HeaderAuthRefused, got)
		}
		if !sentAfter101 {
			t.Fatal("markedWriter did not treat 101 Switching Protocols as final headers")
		}
	})
}
