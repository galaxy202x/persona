package nodekit

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// terminalEscapes are OSC (ESC ] … BEL or ESC \\, e.g. iTerm2's shell integration) and CSI (colors) sequences.
var terminalEscapes = lazyre.New(`\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b\[[0-9;?]*[A-Za-z]`)

var claudeVersionLine = lazyre.New(`^\s*v?(\d+\.\d+\.\d+\S*)\s*(\(Claude Code\))?\s*$`)

// ParseClaudeVersion takes the version out of `claude --version` run in an interactive shell.
func ParseClaudeVersion(out string) string {
	lines := strings.Split(strings.TrimSpace(terminalEscapes.ReplaceAllString(out, "")), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if m := claudeVersionLine.FindStringSubmatch(lines[i]); m != nil {
			return m[1]
		}
	}
	return ""
}

// ClaudeProbeResult interprets `claude --version` output, error, and timeout status.
func ClaudeProbeResult(out []byte, err error, timedOut bool, missingFn func(lines []string, exit127 bool) string) (version string, missing bool) {
	if err == nil || errors.Is(err, exec.ErrWaitDelay) { // ErrWaitDelay: the shell ended well, a child kept the output open
		return ParseClaudeVersion(string(out)), false
	}
	var ee *exec.ExitError
	if timedOut || !errors.As(err, &ee) {
		return "", false
	}
	lines := strings.Split(string(out)+"\n"+string(ee.Stderr), "\n")
	return "", missingFn(lines, ee.ExitCode() == 127) == proto.CodeClaudeMissing
}

// IsAmbiguousJSONPayload reports whether raw (which already failed decodeGateJSON) is an ambiguous or non-canonical
// JSON payload rather than ordinary plain text.
func IsAmbiguousJSONPayload(raw []byte) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	if !utf8.Valid(raw) {
		return true
	}
	trimmed := bytes.TrimLeftFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) })
	if len(trimmed) == 0 {
		return false
	}
	if json.Valid(trimmed) {
		return true
	}
	var first any
	return json.NewDecoder(bytes.NewReader(trimmed)).Decode(&first) == nil
}

// IsCleanOwnerText reports whether owner-authored text carries no untrusted external content envelopes.
func IsCleanOwnerText(text string) bool {
	if strings.Contains(text, "<persona-untrusted-inbox-event>") ||
		strings.Contains(text, "<persona_inbox_event>") ||
		strings.Contains(text, "<untrusted_quoted_content>") {
		return false
	}
	return !strings.Contains(strings.ToLower(text), "<untrusted_external_content")
}

// ClearContentTaintExact reports whether params carries an exact top-level "clear_content_taint": true
// entry with no case-variant or duplicate keys that Go's case-insensitive JSON decoder would also match.
func ClearContentTaintExact(params json.RawMessage) bool {
	if len(params) == 0 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := false
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		var val json.RawMessage
		if err != nil || !ok || dec.Decode(&val) != nil {
			return false
		}
		if strings.EqualFold(key, proto.ParamClearContentTaint) {
			if seen || key != proto.ParamClearContentTaint || strings.TrimSpace(string(val)) != "true" {
				return false
			}
			seen = true
		}
	}
	if _, err := dec.Token(); err != nil {
		return false
	}
	_, err := dec.Token()
	return seen && err == io.EOF
}

// AssistantResultSessionID extracts the session_id returned by an assistant.send RPC response map.
func AssistantResultSessionID(res any) string {
	m, ok := res.(map[string]any)
	if !ok {
		return ""
	}
	sid, _ := m["session_id"].(string)
	return strings.TrimSpace(sid)
}
