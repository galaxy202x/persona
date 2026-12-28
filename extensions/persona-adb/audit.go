package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

const (
	defaultMaxAuditBytes  int64 = 2 << 20   // 2 MiB per active log file (<= 4 MiB with .1 backup)
	maxAuditTailReadBytes int64 = 256 << 10 // bounded suffix read per file in tail()
	maxAuditArgBytes            = 512
	maxAuditErrorBytes          = 512
	maxAuditFieldBytes          = 256
	maxAuditArgItems            = 64
)

// auditEntry is one append-only JSONL audit record. The hub data directory is
// supplied by the SDK at Init; the file lives under it and never leaves the
// machine. Command output is not recorded in full by default: only byte count
// and sha256 are kept, matching the privacy default.
type auditEntry struct {
	Time        string   `json:"time"`
	Tool        string   `json:"tool"`
	Op          string   `json:"op"`
	Serial      string   `json:"serial,omitempty"`
	Machine     string   `json:"machine,omitempty"`
	Argv        []string `json:"argv,omitempty"`
	Confirmed   bool     `json:"confirmed"`
	ConfirmMode string   `json:"confirm_mode,omitempty"`
	OK          bool     `json:"ok"`
	ExitCode    int      `json:"exit_code,omitempty"`
	OutBytes    int      `json:"out_bytes,omitempty"`
	OutSHA256   string   `json:"out_sha256,omitempty"`
	DurationMS  int64    `json:"duration_ms"`
	Error       string   `json:"error,omitempty"`
	SessionID   string   `json:"session_id,omitempty"`
}

type auditLog struct {
	mu       sync.Mutex
	dir      string
	path     string
	maxBytes int64
}

func newAuditLog(dataDir string) *auditLog {
	if dataDir == "" {
		return &auditLog{}
	}
	dir := filepath.Join(dataDir, "audit")
	if err := ensureSafeDir(dir); err != nil {
		return &auditLog{}
	}
	return &auditLog{
		dir:      dir,
		path:     filepath.Join(dir, "persona-adb.jsonl"),
		maxBytes: defaultMaxAuditBytes,
	}
}

func (a *auditLog) maxSize() int64 {
	if a != nil && a.maxBytes > 0 {
		return a.maxBytes
	}
	return defaultMaxAuditBytes
}

func ensureSafeDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.New("directory cannot be created or accessed")
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return errors.New("directory cannot be inspected")
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return errors.New("directory must be a non-symlink directory")
	}
	return nil
}

func rejectSymlink(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return errors.New("refused path that cannot be inspected")
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return errors.New("refused symlink or non-regular file")
	}
	return nil
}

func (a *auditLog) append(e auditEntry) {
	if a == nil || a.path == "" {
		return
	}
	e = sanitizeAuditEntry(e)
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	b = append(b, '\n')

	a.mu.Lock()
	defer a.mu.Unlock()

	dir := a.dir
	if dir == "" {
		dir = filepath.Dir(a.path)
	}
	if err := ensureSafeDir(dir); err != nil {
		return
	}
	if err := rejectSymlink(a.path); err != nil {
		return
	}
	if fi, statErr := os.Lstat(a.path); statErr == nil && fi.Size()+int64(len(b)) > a.maxSize() {
		backup := a.path + ".1"
		if err := rejectSymlink(backup); err != nil {
			return
		}
		if err := os.Rename(a.path, backup); err != nil && !os.IsNotExist(err) {
			return
		}
	}
	f, err := openFileNoFollow(a.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	if fi, statErr := f.Stat(); statErr != nil || !fi.Mode().IsRegular() {
		return
	}
	_, _ = f.Write(b)
}

func (a *auditLog) tail(limit int) []auditEntry {
	if a == nil || a.path == "" {
		return nil
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	cur := readTailEntries(a.path, maxAuditTailReadBytes, limit)
	if len(cur) >= limit {
		return cur[len(cur)-limit:]
	}
	need := limit - len(cur)
	prev := readTailEntries(a.path+".1", maxAuditTailReadBytes, need)
	if len(prev) == 0 {
		return cur
	}
	combined := make([]auditEntry, 0, len(prev)+len(cur))
	combined = append(combined, prev...)
	combined = append(combined, cur...)
	if len(combined) > limit {
		combined = combined[len(combined)-limit:]
	}
	return combined
}

func readTailEntries(path string, maxBytes int64, limit int) []auditEntry {
	if err := rejectSymlink(path); err != nil {
		return nil
	}
	f, err := openFileNoFollow(path, os.O_RDONLY, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	size := fi.Size()
	if size == 0 {
		return nil
	}
	offset := int64(0)
	truncatedHead := false
	if size > maxBytes {
		offset = size - maxBytes
		truncatedHead = true
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil
	}
	lines := splitLines(raw)
	if truncatedHead && len(lines) > 0 {
		// Drop partial leading line when seek landed mid-record.
		lines = lines[1:]
	}
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	out := make([]auditEntry, 0, len(lines))
	for _, ln := range lines {
		var e auditEntry
		if json.Unmarshal(ln, &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

func splitLines(b []byte) [][]byte {
	var out [][]byte
	start := 0
	for i, c := range b {
		if c == '\n' {
			if i > start {
				out = append(out, b[start:i])
			}
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

var (
	rePEMBlock      = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reURLUserInfo   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)([^/\s@]+)(@)`)
	reAuthScheme    = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{4,}`)
	reSensitiveHdr  = regexp.MustCompile(`(?i)\b(Authorization|Proxy-Authorization|X-Api-Key|Cookie|Set-Cookie)(\s*:\s*)([^\r\n'"]+)`)
	reSensitiveKV   = regexp.MustCompile(`(?i)(--?(?:password|passwd|pwd|secret|token|api[-_]?key|access[-_]?key|private[-_]?key|auth(?:orization)?|cookie|otp|pin)|\b(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|auth[_-]?token|cookie|session[_-]?id|otp|pin))(\s*[:=]\s*|\s+)('[^']*'|"[^"]*"|[^\s'"]+)`)
	rePwdAssign     = regexp.MustCompile(`(?i)(\bpwd)(\s*[:=]\s*)('[^']*'|"[^"]*"|[^\s'"]+)`)
	reKnownTokenLit = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{8,}|github_pat_[A-Za-z0-9_]{8,}|sk-[A-Za-z0-9_-]{8,}|AKIA[0-9A-Z]{16})\b`)
)

func redactSensitive(s string) string {
	if s == "" {
		return ""
	}
	out := rePEMBlock.ReplaceAllString(s, "[REDACTED_PRIVATE_KEY]")
	out = reURLUserInfo.ReplaceAllString(out, "${1}[REDACTED]${3}")
	out = reAuthScheme.ReplaceAllString(out, "${1} [REDACTED]")
	out = reSensitiveHdr.ReplaceAllString(out, "${1}${2}[REDACTED]")
	out = reSensitiveKV.ReplaceAllString(out, "${1}${2}[REDACTED]")
	out = rePwdAssign.ReplaceAllString(out, "${1}${2}[REDACTED]")
	out = reKnownTokenLit.ReplaceAllString(out, "[REDACTED]")
	return out
}

func clipAuditField(s string) string {
	return adbwire.ClipUTF8(redactSensitive(s), maxAuditFieldBytes, "…")
}

func sanitizeAuditEntry(e auditEntry) auditEntry {
	e.Tool = clipAuditField(e.Tool)
	e.Op = clipAuditField(e.Op)
	e.Serial = clipAuditField(e.Serial)
	e.Machine = clipAuditField(e.Machine)
	e.ConfirmMode = clipAuditField(e.ConfirmMode)
	e.SessionID = clipAuditField(e.SessionID)
	if len(e.Argv) > 0 {
		n := len(e.Argv)
		if n > maxAuditArgItems {
			n = maxAuditArgItems
		}
		clean := make([]string, n)
		for i := 0; i < n; i++ {
			clean[i] = adbwire.ClipUTF8(redactSensitive(e.Argv[i]), maxAuditArgBytes, "…")
		}
		e.Argv = clean
	}
	if e.Error != "" {
		e.Error = adbwire.ClipUTF8(redactSensitive(e.Error), maxAuditErrorBytes, "…")
	}
	return e
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }
