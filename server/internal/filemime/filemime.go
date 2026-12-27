// Package filemime resolves the fixed preview MIME type of a file from its name and leading bytes.
//
// The extension table is deliberately fixed rather than read from the machine's MIME database so
// every client sees the same type. It is a pure local helper with no session or node state.
//
//persona:layer library
package filemime

import (
	"bytes"
	"encoding/binary"
	"mime"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// SniffBytes is how much of a file's start decides its type (what http.DetectContentType looks at).
const SniffBytes = 512

// previewMimes are the types the apps' viewers switch on (docs/protocol/protocol.md "File preview").
// Go's own extension table is read from the machine (/etc/mime.types, the registry) and differs
// between machines, so these are fixed here.
var previewMimes = map[string]string{
	".md": "text/markdown", ".markdown": "text/markdown", ".txt": "text/plain", ".log": "text/plain",
	".csv": "text/csv", ".tsv": "text/tab-separated-values", ".json": "application/json",
	".ipynb": "application/x-ipynb+json", ".html": "text/html", ".htm": "text/html",
	".pdf": "application/pdf", ".rtf": "application/rtf",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".doc":  "application/msword", ".xls": "application/vnd.ms-excel", ".ppt": "application/vnd.ms-powerpoint",
	".odt": "application/vnd.oasis.opendocument.text", ".ods": "application/vnd.oasis.opendocument.spreadsheet",
	".odp":   "application/vnd.oasis.opendocument.presentation",
	".pages": "application/vnd.apple.pages", ".numbers": "application/vnd.apple.numbers", ".key": "application/vnd.apple.keynote",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".heic": "image/heic", ".heif": "image/heif", ".avif": "image/avif", ".svg": "image/svg+xml", ".bmp": "image/bmp",
	".tif": "image/tiff", ".tiff": "image/tiff", ".ico": "image/x-icon",
	".mp4": "video/mp4", ".m4v": "video/x-m4v", ".mov": "video/quicktime", ".webm": "video/webm", ".mkv": "video/x-matroska",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".wav": "audio/wav", ".flac": "audio/flac",
	".ogg": "audio/ogg", ".oga": "audio/ogg", ".opus": "audio/ogg", ".caf": "audio/x-caf",
	".zip": "application/zip",
	".tar": "application/x-tar", ".tgz": "application/gzip", ".gz": "application/gzip",
	".bz2": "application/x-bzip2", ".tbz2": "application/x-bzip2", ".tbz": "application/x-bzip2",
	".xz": "application/x-xz", ".txz": "application/x-xz",
	".zst": "application/zstd", ".tzst": "application/zstd",
	".7z": "application/x-7z-compressed", ".rar": "application/vnd.rar",
}

// Mime is a file's type from its name, else from its first bytes (head; may be empty).
func Mime(name string, head []byte) string {
	ext := strings.ToLower(filepath.Ext(name))
	if proto.ScriptOrStreamExt(ext) { // TypeScript or video: only the bytes tell (#7974)
		if m := proto.ScriptOrStream(head); m != "" {
			return m
		}
		return Sniff(head)
	}
	if m, ok := previewMimes[ext]; ok {
		// .key is also a PEM key: a Keynote document is a zip.
		if ext == ".key" && len(head) > 0 && !bytes.HasPrefix(head, []byte("PK\x03\x04")) {
			return "text/plain; charset=utf-8"
		}
		return m
	}
	if m := mime.TypeByExtension(ext); m != "" {
		return m
	}
	return Sniff(head)
}

// Sniff is a type from a file's first bytes; "" for none.
func Sniff(head []byte) string {
	if len(head) == 0 {
		return ""
	}
	if m := SniffMore(head); m != "" {
		return m
	}
	return http.DetectContentType(head)
}

const maxFTYPBoxSize = 4096

// SniffMore knows ISO media (HEIC, AVIF, MP4 / MOV, M4A), which http.DetectContentType mostly calls octet-stream.
func SniffMore(head []byte) string {
	if len(head) < 12 || string(head[4:8]) != "ftyp" {
		return ""
	}
	boxSize := binary.BigEndian.Uint32(head[:4])
	if boxSize < 16 || boxSize > maxFTYPBoxSize || boxSize%4 != 0 {
		return ""
	}
	major := head[8:12]
	if !isISOBrand(major) {
		return ""
	}
	switch string(major) {
	case "avif", "avis":
		return "image/avif"
	case "heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs":
		return "image/heic"
	case "qt  ":
		return "video/quicktime"
	case "M4A ", "M4B ":
		return "audio/mp4"
	}
	limit := min(len(head), int(boxSize))
	hasHEIC := false
	for off := 16; off+4 <= limit; off += 4 {
		switch string(head[off : off+4]) {
		case "avif", "avis":
			return "image/avif"
		case "heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs":
			hasHEIC = true
		}
	}
	if hasHEIC || string(major) == "mif1" || string(major) == "msf1" {
		return "image/heic"
	}
	return "video/mp4"
}

func isISOBrand(b []byte) bool {
	if len(b) != 4 {
		return false
	}
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}
