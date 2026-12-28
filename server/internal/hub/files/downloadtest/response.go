// Package downloadtest checks file download, thumbnail, and conversion routes through the hub HTTP stack.
//
//persona:layer testkit
package downloadtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// BoundaryForbidden verifies that off-limits RPC boundary errors returned by a node map to
// non-retryable HTTP 403 Forbidden across file/thumb, file/download, and file/convert routes.
func BoundaryForbidden(t *testing.T, handler http.Handler) {
	t.Helper()
	for _, route := range []string{
		"/api/v1/machines/m1/file/thumb?path=~/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/s/a.png&size=256",
		"/api/v1/machines/m1/file/download?path=~/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/s/a.png&inline=1",
		"/api/v1/machines/m1/file/convert?path=~/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/s/a.docx&to=pdf",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403 (body=%s)", route, rec.Code, rec.Body.String())
		}
		var body struct {
			Code      string `json:"code"`
			Retryable *bool  `json:"retryable"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: invalid JSON body %q: %v", route, rec.Body.String(), err)
		}
		if body.Code != proto.CodeMachineFileBoundary {
			t.Fatalf("%s: code = %q, want %q", route, body.Code, proto.CodeMachineFileBoundary)
		}
		if body.Retryable == nil || *body.Retryable {
			t.Fatalf("%s: retryable = %v, want false", route, body.Retryable)
		}
	}
}

// ThumbnailMIMEsAndSandbox verifies that file/thumb rejects unsafe or malformed image MIME types
// without caching them, and sandboxes allowed raster image thumbnails.
func ThumbnailMIMEsAndSandbox(t *testing.T, setup func(t *testing.T, thumbMIME string) http.Handler) {
	t.Helper()
	for _, bad := range []string{"image/svg+xml", "image/png, text/html", "text/html", "image/x-icon", "not-a-mime"} {
		t.Run("reject_"+bad, func(t *testing.T) {
			rec := httptest.NewRecorder()
			setup(t, bad).ServeHTTP(rec,
				httptest.NewRequest(http.MethodGet, "/api/v1/machines/m1/file/thumb?path=a.svg&size=256", nil))
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502 (headers=%v)", rec.Code, rec.Header())
			}
			if got := rec.Header().Get("Cache-Control"); strings.Contains(got, "max-age") {
				t.Fatalf("502 response must not be cached: Cache-Control=%q", got)
			}
			if got := rec.Header().Get("ETag"); got != "" {
				t.Fatalf("502 response must not set ETag: %q", got)
			}
		})
	}
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"image/png", "image/png"},
		{"IMAGE/JPEG; quality=80", "image/jpeg"},
		{"image/webp", "image/webp"},
		{"image/gif", "image/gif"},
		{"image/avif", "image/avif"},
	} {
		t.Run("allow_"+tc.want, func(t *testing.T) {
			rec := httptest.NewRecorder()
			setup(t, tc.raw).ServeHTTP(rec,
				httptest.NewRequest(http.MethodGet, "/api/v1/machines/m1/file/thumb?path=a.png&size=256", nil))
			h := rec.Header()
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if got := h.Get("Content-Type"); got != tc.want {
				t.Fatalf("Content-Type = %q, want %q", got, tc.want)
			}
			if got := h.Get("Content-Security-Policy"); got != "sandbox" {
				t.Fatalf("Content-Security-Policy = %q, want sandbox", got)
			}
			if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
			}
		})
	}
}
