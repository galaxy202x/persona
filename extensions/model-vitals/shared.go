package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// UID hashes structured identity parts into a stable SHA-256 hex key.
func UID(parts ...any) string {
	b, err := json.Marshal(parts)
	if err != nil {
		b = []byte("fallback")
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ParseTS converts an ISO-8601 timestamp string or numeric epoch (seconds or milliseconds) to Unix milliseconds.
func ParseTS(value any) int64 {
	switch v := value.(type) {
	case nil:
		return 0
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0
		}
		if !isAllASCIIDigits(s) {
			if t, ok := parseISO8601(s); ok {
				ms := t.UnixMilli()
				if ms > 0 {
					return ms
				}
				return 0
			}
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0
		}
		return floatToMillis(f)
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0
		}
		return floatToMillis(f)
	case float64:
		return floatToMillis(v)
	case float32:
		return floatToMillis(float64(v))
	case int:
		return floatToMillis(float64(v))
	case int64:
		return floatToMillis(float64(v))
	case uint64:
		return floatToMillis(float64(v))
	default:
		return 0
	}
}

const maxTimestampMs = 253402300799999 // 9999-12-31T23:59:59.999Z

func floatToMillis(n float64) int64 {
	if math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 || n >= 0x1p63 || n > float64(maxTimestampMs) {
		return 0
	}
	if n >= 1e11 {
		return int64(n)
	}
	return int64(n * 1000)
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseISO8601(s string) (time.Time, bool) {
	// Support RFC3339Nano, RFC3339, and fractional timestamps with Z or numeric offset.
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02T15:04:05-0700",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05Z07:00",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// StrictInt extracts an integer value from a JSON-decoded number, rejecting booleans and non-integral floats.
func StrictInt(value any) (int64, bool) {
	switch v := value.(type) {
	case bool:
		return 0, false
	case int:
		return int64(v), true
	case int64:
		return v, true
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i, true
		}
		if !strings.ContainsAny(string(v), ".eE") {
			return 0, false
		}
		f, err := v.Float64()
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= -0x1p53 && f <= 0x1p53 && math.Trunc(f) == f {
			return int64(f), true
		}
		return 0, false
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v < -0x1p63 || v >= 0x1p63 || math.Trunc(v) != v {
			return 0, false
		}
		return int64(v), true
	default:
		return 0, false
	}
}

// StrictNumber extracts a finite numeric value from a JSON-decoded value, rejecting booleans.
func StrictNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case bool:
		return 0, false
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return v, true
	default:
		return 0, false
	}
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func boolToInt64(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func validCounter(v int64) bool {
	return v >= 0 && v <= MaxCounterVal
}

func isValidYMD(s string) bool {
	if len(s) != 10 {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

var (
	validEfforts = map[string]bool{
		"none": true, "off": true, "minimal": true, "low": true,
		"medium": true, "high": true, "xhigh": true, "max": true,
		"ultra": true, "auto": true, "default": true, "adaptive": true,
		"unknown": true,
	}
	modelLabelRe  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:+@-]{0,95}$`)
	hex24Re       = regexp.MustCompile(`[a-fA-F0-9]{24}`)
	secretTokenRe = regexp.MustCompile(`(?i)(?:^|/)(?:sk-|key-|token-)`)
)

// SafeLabel sanitizes a model identifier or reasoning effort value, rejecting secrets,
// email addresses, long hex hashes, and control characters.
func SafeLabel(value string, isEffort bool) string {
	if isEffort {
		low := strings.ToLower(strings.TrimSpace(value))
		if validEfforts[low] {
			return low
		}
		return UnknownLabel
	}
	if !modelLabelRe.MatchString(value) {
		return UnknownLabel
	}
	if idx := strings.IndexByte(value, '@'); idx >= 0 {
		rest := value[idx+1:]
		if len(rest) < 6 || len(rest) > 10 || !isAllASCIIDigits(rest) {
			return UnknownLabel
		}
	}
	if hex24Re.MatchString(value) || secretTokenRe.MatchString(value) {
		return UnknownLabel
	}
	return value
}

// ResolveLocation resolves an optional IANA timezone name (or a canonical fixed offset such as
// "UTC+08:00" / "+08:00"), falling back to a concrete location derived from the host's local zone.
// The returned name is always explicit and can be sent to nodes so Hub and nodes bucket days in
// the same basis even when the Hub's timezone setting is empty.
func ResolveLocation(tz string) (*time.Location, string) {
	return resolveLocationAt(tz, time.Now())
}

// resolveLocationAt is ResolveLocation with an explicit clock for deterministic fallback offsets.
func resolveLocationAt(tz string, now time.Time) (*time.Location, string) {
	tz = strings.TrimSpace(tz)
	if tz != "" && !strings.EqualFold(tz, "auto") && !strings.EqualFold(tz, "local") {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc, loc.String()
		}
		if loc, name, ok := offsetLocation(tz); ok {
			return loc, name
		}
	}
	if name := detectLocalIANAName(); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc, name
		}
	}
	_, offset := now.In(time.Local).Zone()
	name := canonicalOffsetName(offset)
	return time.FixedZone(name, offset), name
}

// offsetLocation parses fixed-offset zone names in the forms "UTC+08:00", "UTC+0800",
// "+08:00", "+0800", and "+08". Go's time.LoadLocation only accepts IANA names and "UTC".
func offsetLocation(s string) (*time.Location, string, bool) {
	raw := strings.ToUpper(strings.TrimSpace(s))
	if raw == "UTC" {
		return time.UTC, "UTC", true
	}
	raw = strings.TrimPrefix(raw, "UTC")
	if raw == "" || (raw[0] != '+' && raw[0] != '-') {
		return nil, "", false
	}
	sign := 1
	if raw[0] == '-' {
		sign = -1
	}
	digits := raw[1:]
	hours, minutes := 0, 0
	switch len(digits) {
	case 2: // HH
		if !isAllASCIIDigits(digits) {
			return nil, "", false
		}
		h, err := strconv.Atoi(digits)
		if err != nil {
			return nil, "", false
		}
		hours = h
	case 4: // HHMM
		if !isAllASCIIDigits(digits) {
			return nil, "", false
		}
		h, err1 := strconv.Atoi(digits[:2])
		m, err2 := strconv.Atoi(digits[2:])
		if err1 != nil || err2 != nil {
			return nil, "", false
		}
		hours, minutes = h, m
	case 5: // HH:MM
		if digits[2] != ':' || !isAllASCIIDigits(digits[:2]) || !isAllASCIIDigits(digits[3:]) {
			return nil, "", false
		}
		h, err1 := strconv.Atoi(digits[:2])
		m, err2 := strconv.Atoi(digits[3:])
		if err1 != nil || err2 != nil {
			return nil, "", false
		}
		hours, minutes = h, m
	default:
		return nil, "", false
	}
	if hours < 0 || hours > 23 || minutes < 0 || minutes > 59 {
		return nil, "", false
	}
	offset := sign * (hours*3600 + minutes*60)
	name := canonicalOffsetName(offset)
	return time.FixedZone(name, offset), name, true
}

func canonicalOffsetName(offsetSeconds int) string {
	sign := "+"
	if offsetSeconds < 0 {
		sign = "-"
		offsetSeconds = -offsetSeconds
	}
	return fmt.Sprintf("UTC%s%02d:%02d", sign, offsetSeconds/3600, (offsetSeconds%3600)/60)
}

func detectLocalIANAName() string {
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" {
		candidate := tz
		if strings.HasPrefix(tz, ":") {
			candidate = tz[1:]
			if _, after, ok := strings.Cut(candidate, "zoneinfo/"); ok {
				candidate = after
			}
		}
		if candidate != "" && !strings.EqualFold(candidate, "Local") {
			if _, err := time.LoadLocation(candidate); err == nil {
				return candidate
			}
		}
		return ""
	}
	if name := time.Local.String(); name != "" && name != "Local" {
		return name
	}
	if target, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, after, ok := strings.Cut(target, "zoneinfo/"); ok && after != "" && !strings.EqualFold(after, "Local") {
			if _, err := time.LoadLocation(after); err == nil {
				return after
			}
		}
	}
	return ""
}
