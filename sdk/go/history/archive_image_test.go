package history

import (
	"strings"
	"testing"
)

// TestHistoryImageAllowedStrictMIME pins the media-type contract shared by the
// resume cache and archive writer: a non-empty image subtype, RFC token
// syntax, no control/whitespace/over-long values, and optional well-formed
// parameters. Byte bounds are covered together with the MIME cases.
func TestHistoryImageAllowedStrictMIME(t *testing.T) {
	valid := []string{
		"image/png",
		"image/jpeg",
		"image/webp",
		"image/heic",
		"image/svg+xml",
		"IMAGE/JPEG",
		"Image/WebP; charset=binary",
		"image/jpeg; charset=utf-8",
		"image/x-icon",
	}
	for _, mime := range valid {
		if !HistoryImageAllowed(Media{Mime: mime, Data: []byte{1}}) {
			t.Errorf("HistoryImageAllowed(%q) = false, want true", mime)
		}
	}

	invalid := []string{
		"",
		"/",
		"image/",
		"/png",
		"image//png",
		"image/png/extra",
		"image",
		"image/png ",
		" image/png",
		"image/png\t",
		"image/png\n",
		"image/png\r",
		"image/png\x00",
		"image/png\x1f",
		"image/png\x7f",
		"image/é",
		"image/png; badparam",
		"image/png; charset=",
		"application/pdf",
		"video/mp4",
		"text/plain; charset=utf-8",
		// 256 bytes exceeds the 255-byte MIME cap (see maxImageMIMELen).
		"image/" + strings.Repeat("a", 250),
	}
	for _, mime := range invalid {
		if HistoryImageAllowed(Media{Mime: mime, Data: []byte{1}}) {
			t.Errorf("HistoryImageAllowed(%q) = true, want false", mime)
		}
	}
}

// TestHistoryImageAllowedSizeBoundary checks the inclusive ArchiveMediaMost
// ceiling, the one-byte-over rejection, and empty payload rejection for a
// valid MIME.
func TestHistoryImageAllowedSizeBoundary(t *testing.T) {
	atLimit := make([]byte, ArchiveMediaMost)
	overLimit := make([]byte, ArchiveMediaMost+1)

	if !HistoryImageAllowed(Media{Mime: "image/png", Data: atLimit}) {
		t.Error("ArchiveMediaMost bytes should be accepted")
	}
	if HistoryImageAllowed(Media{Mime: "image/png", Data: overLimit}) {
		t.Error("ArchiveMediaMost+1 bytes should be rejected")
	}
	if HistoryImageAllowed(Media{Mime: "image/png", Data: nil}) {
		t.Error("nil data should be rejected")
	}
	if HistoryImageAllowed(Media{Mime: "image/png", Data: []byte{}}) {
		t.Error("empty data should be rejected")
	}
}

// TestHistoryImageAllowedMIMEAndSizeIndependent proves a good MIME cannot
// rescue an oversized payload and vice versa.
func TestHistoryImageAllowedMIMEAndSizeIndependent(t *testing.T) {
	oversized := make([]byte, ArchiveMediaMost+1)
	if HistoryImageAllowed(Media{Mime: "image/png", Data: oversized}) {
		t.Error("oversized payload with valid MIME accepted")
	}
	if HistoryImageAllowed(Media{Mime: "image/png/extra", Data: []byte{1}}) {
		t.Error("malformed MIME with non-empty data accepted")
	}
}
