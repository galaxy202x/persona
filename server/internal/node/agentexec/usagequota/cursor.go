// Cursor CLI subscription usage parsing and probe debounce state machine.
// Subprocess execution (cursor-agent about and headless PTY /usage) stays in internal/node/agentexec/cursor.

package usagequota

import (
	"encoding/json"
	"maps"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modelretry/httpstatus"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// CursorUsagePrefix is the reporting source prefix for local cursor-agent CLI probes.
	CursorUsagePrefix = "cursor-cli:"
	// CursorMinInterval is the minimum interval between scheduled Cursor CLI probes.
	CursorMinInterval = 5 * time.Minute
	// CursorIdleBackoff is the retry interval after a probe fails or returns no subscription windows.
	CursorIdleBackoff = 30 * time.Minute
	// CursorMonthlyWindowMinutes is the nominal 30-day span for Cursor's monthly plan allowance.
	CursorMonthlyWindowMinutes = 30 * 24 * 60
)

var (
	cursorAboutTextRE   = lazyre.New(`(?i)^(subscription tier|user email|cli version)(?:[ \t]*:[ \t]*|[ \t]+|$)(.*)$`)
	cursorPanelHeaderRE = lazyre.New(`(?i)\bUsage\s*[•·|-]\s*([A-Za-z0-9][A-Za-z0-9 +._-]{0,31})`)
	cursorPanelResetsRE = lazyre.New(`(?i)\bResets\s+([A-Za-z]{3,9}\s+\d{1,2}(?:,\s*\d{4})?|\d{4}-\d{2}-\d{2}(?:T[0-9:.+-]+Z?)?)`)
	cursorPanelRowRE    = lazyre.New(`(?i)(?:^|[\s│┃|])(Included|Auto|API)\s*:?\s+([0-9]+(?:\.[0-9]+)?)%\s*(used|remaining)\b`)
	cursorPanelSpendRE  = lazyre.New(`(?i)\b(current|previous)\s+billing\s+period[\s:│┃|]*(?:personal\s+spend[\s:│┃|]*)?\$\s*[0-9]+(?:,[0-9]{3})*\.[0-9]{2}\b`)
	cursorAuthPromptRE  = lazyre.New(`(?i)\b(?:press any key|signing in with (?:the |your )?browser|` +
		`please (?:log|sign) in|not (?:logged in|signed in|authenticated)|signed out|cursor-agent login|` +
		`(?:authentication|login|sign-in) (?:failed|required)|unauthorized|(?:log|sign) in to cursor)\b`)
	cursorAuthPrefix = lazyre.New(`(?i)\b(?:http(?: error)?|status(?: code)?)\s*:?\s*$|"(?:status(?:_?code)?|http_?status|code)"\s*:\s*"?$`)
	cursorComposerRE = lazyre.New(`(?i)\bplan,\s+search,\s+build\s+anything\b`)
	cursorOSCESCRE   = lazyre.New(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	cursorSGRRE      = lazyre.New(`\x1b\[[0-9;:?]*m`)
	cursorCSIPosRE   = lazyre.New(`\x1b\[(?:\d*(?:;\d*)*[Hf]|\d*E)`)
	cursorCSIESCRE   = lazyre.New(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
)

// WithoutCursorCLIUsage removes probe samples without modifying the original accounts.
func WithoutCursorCLIUsage(accounts map[string]proto.UsageNodeAccount) map[string]proto.UsageNodeAccount {
	for source := range accounts {
		if strings.HasPrefix(source, CursorUsagePrefix) {
			filtered := maps.Clone(accounts)
			maps.DeleteFunc(filtered, func(key string, _ proto.UsageNodeAccount) bool {
				return strings.HasPrefix(key, CursorUsagePrefix)
			})
			return filtered
		}
	}
	return accounts
}

// CursorUsagePanelStatus describes the outcome of interpreting Cursor's usage output.
type CursorUsagePanelStatus struct {
	code string
}

var (
	CursorUsagePanelIncomplete         = CursorUsagePanelStatus{code: "incomplete"}
	CursorUsagePanelParsed             = CursorUsagePanelStatus{code: "parsed"}
	CursorUsagePanelAuthRequired       = CursorUsagePanelStatus{code: "auth_required"}
	CursorUsagePanelNoSupportedWindows = CursorUsagePanelStatus{code: "no_supported_windows"}
)

// String returns the status code.
func (s CursorUsagePanelStatus) String() string { return s.code }

// Valid reports whether s is a known Cursor usage panel status.
func (s CursorUsagePanelStatus) Valid() bool {
	switch s {
	case CursorUsagePanelIncomplete, CursorUsagePanelParsed, CursorUsagePanelAuthRequired, CursorUsagePanelNoSupportedWindows:
		return true
	default:
		return false
	}
}

// CursorAbout holds non-secret identity and plan metadata returned by `cursor-agent about`.
type CursorAbout struct {
	tier        string
	email       string
	cliVersion  string
	hasIdentity bool
}

// Tier returns the parsed Cursor subscription tier.
func (a CursorAbout) Tier() string { return a.tier }

// Email returns the parsed signed-in user email.
func (a CursorAbout) Email() string { return a.email }

// CLIVersion returns the parsed cursor-agent CLI version.
func (a CursorAbout) CLIVersion() string { return a.cliVersion }

// CleanCursorTerminalOutput strips ANSI/OSC escape sequences and non-printable control characters
// while preserving line breaks so parsers see deterministic text.
func CleanCursorTerminalOutput(raw []byte) string {
	return cleanCursorTerminalOutput(raw, " ")
}

func cleanCursorTerminalOutput(raw []byte, positionSeparator string) string {
	s := string(raw)
	s = cursorOSCESCRE.ReplaceAllString(s, " ")
	// SGR can style a single character inside a word, such as the cursor on the composer's first letter.
	s = cursorSGRRE.ReplaceAllString(s, "")
	// Keep text separated when Ink TUI positions the cursor instead of emitting newlines.
	s = cursorCSIPosRE.ReplaceAllString(s, positionSeparator)
	s = cursorCSIESCRE.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' || r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hasCursorAuthPrompt(cleaned string) bool {
	text := strings.Join(strings.Fields(cleaned), " ")
	for i, code := range httpstatus.Codes(text) {
		if (code == "401" || code == "403") && cursorAuthPrefix.MatchString(text[:i]) ||
			code == "403" && strings.HasPrefix(strings.ToLower(text[i+3:]), " forbidden") {
			return true
		}
	}
	return cursorAuthPromptRE.MatchString(text)
}

// HasCursorAuthPromptOutput reports whether Cursor is asking for sign-in or has denied authentication.
func HasCursorAuthPromptOutput(raw []byte) bool {
	return hasCursorAuthPrompt(CleanCursorTerminalOutput(raw))
}

// HasCursorInteractiveReadyOutput reports whether Cursor has drawn its interactive composer.
func HasCursorInteractiveReadyOutput(raw []byte) bool {
	cleaned := cleanCursorTerminalOutput(raw, "\n")
	return cursorComposerRE.MatchString(cleaned) && !hasCursorAuthPrompt(cleaned) && !hasCursorLoginPromptPrefix(cleaned)
}

func hasCursorLoginPromptPrefix(cleaned string) bool {
	const prompt = "press any key"
	const borders = " \t│┃|"
	tail := strings.TrimRight(cleaned, borders+"\n")
	lastLine := strings.TrimLeft(tail[strings.LastIndexByte(tail, '\n')+1:], borders)
	if lastLine != "" && strings.HasPrefix(prompt, strings.ToLower(lastLine)) {
		return true
	}

	// "press any key" contains only one 'p', so its unfinished prefix can only start at the last one.
	text := strings.ToLower(strings.Join(strings.Fields(cleaned), " "))
	start := strings.LastIndexByte(text, 'p')
	if start < 0 {
		return false
	}
	suffix := text[start:]
	if len(suffix) < len("press") || !strings.HasPrefix(prompt, suffix) {
		return false
	}
	previous, _ := utf8.DecodeLastRuneInString(text[:start])
	return !unicode.IsLetter(previous) && !unicode.IsNumber(previous) && previous != '_'
}

// HasCursorAboutUnauthenticated reports whether about explicitly lacks a signed-in account.
func HasCursorAboutUnauthenticated(raw []byte) bool {
	about, ok := ParseCursorAbout(raw)
	if ok && (about.email != "" || about.tier != "") {
		return false
	}
	return (ok && about.hasIdentity) || HasCursorAuthPromptOutput(raw)
}

// ParseCursorAbout parses either `cursor-agent about --format json` or plain-text `cursor-agent about`
// output, extracting subscription tier and user email without reading any credential files.
func ParseCursorAbout(data []byte) (CursorAbout, bool) {
	cleaned := strings.TrimSpace(CleanCursorTerminalOutput(data))
	if cleaned == "" {
		return CursorAbout{}, false
	}
	// JSON format (`cursor-agent about --format json`).
	if start := strings.IndexByte(cleaned, '{'); start >= 0 {
		if end := strings.LastIndexByte(cleaned, '}'); end > start {
			if about, ok := decodeCursorAboutJSON([]byte(cleaned[start : end+1])); ok {
				return about, true
			}
		}
	}
	// Plain-text fallback (`cursor-agent about`).
	var out CursorAbout
	var hasTier, hasEmail bool
	for _, line := range strings.Split(cleaned, "\n") {
		field := cursorAboutTextRE.FindStringSubmatch(strings.TrimSpace(line))
		if field == nil {
			continue
		}
		switch strings.ToLower(field[1]) {
		case "subscription tier":
			hasTier = true
			out.tier = CleanText(field[2], 64)
		case "user email":
			hasEmail = true
			out.email = CleanText(field[2], 128)
		case "cli version":
			out.cliVersion = CleanText(field[2], 64)
		}
	}
	if strings.EqualFold(out.tier, "null") {
		out.tier = ""
	}
	if strings.EqualFold(out.email, "null") {
		out.email = ""
	}
	out.hasIdentity = hasTier && hasEmail
	return out, out != (CursorAbout{})
}

func decodeCursorAboutJSON(body []byte) (CursorAbout, bool) {
	var doc struct {
		CLIVersion       string          `json:"cliVersion"`
		SubscriptionTier json.RawMessage `json:"subscriptionTier"`
		UserEmail        json.RawMessage `json:"userEmail"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return CursorAbout{}, false
	}
	var tier, email string
	if doc.SubscriptionTier != nil && json.Unmarshal(doc.SubscriptionTier, &tier) != nil ||
		doc.UserEmail != nil && json.Unmarshal(doc.UserEmail, &email) != nil {
		return CursorAbout{}, false
	}
	about := CursorAbout{
		tier:        CleanText(tier, 64),
		email:       CleanText(email, 128),
		cliVersion:  CleanText(doc.CLIVersion, 64),
		hasIdentity: doc.SubscriptionTier != nil && doc.UserEmail != nil,
	}
	return about, about != (CursorAbout{})
}

// CursorAccountName formats the display title for a Cursor subscription plan (for example "Cursor Ultra").
func CursorAccountName(plan string) string {
	plan = CleanText(plan, 64)
	if plan == "" {
		return "Cursor"
	}
	words := strings.FieldsFunc(plan, func(r rune) bool { return unicode.IsSpace(r) || r == '_' })
	if len(words) == 0 {
		return "Cursor"
	}
	if !strings.EqualFold(words[0], "cursor") {
		words = append([]string{"Cursor"}, words...)
	}
	for i, w := range words {
		r, size := utf8.DecodeRuneInString(w)
		words[i] = string(unicode.ToUpper(r)) + w[size:]
	}
	return strings.Join(words, " ")
}

// CursorAccountKey returns an opaque SHA-256 hex digest for a Cursor account email so raw emails
// never serve as cross-machine grouping keys. Returns "" when email is empty.
func CursorAccountKey(email string) string {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" {
		return ""
	}
	return HashKey("cursor:" + norm)
}

func normalizeUsageDateSpaces(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.ReplaceAll(s, " ,", ",")
	s = strings.ReplaceAll(s, ",", ", ")
	return strings.Join(strings.Fields(s), " ")
}

// ParseCursorResetDate parses the reset date printed by Cursor's `/usage` panel (for example
// "Jan 11", "January 11", "Jan 11, 2027", or RFC3339) relative to now.
func ParseCursorResetDate(s string, now time.Time) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), true
	}
	s = normalizeUsageDateSpaces(s)
	loc := now.Location()
	if loc == nil {
		loc = time.UTC
	}
	ref := now.In(loc)
	for _, layout := range []string{"2006-01-02", "Jan 2, 2006", "January 2, 2006"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, loc).UTC(), true
		}
	}
	for _, layout := range []string{"Jan 2", "January 2"} {
		t, err := time.ParseInLocation(layout, s, loc)
		if err != nil {
			continue
		}
		// Pick the earliest valid candidate year whose date is not more than 24h in the past
		// (handles Dec -> Jan rollover in both directions across year boundaries).
		for y := ref.Year() - 1; y <= ref.Year()+1; y++ {
			cand := time.Date(y, t.Month(), t.Day(), 23, 59, 59, 0, loc)
			if cand.Month() != t.Month() || cand.Day() != t.Day() {
				continue
			}
			if !cand.Before(ref.Add(-24 * time.Hour)) {
				return cand.UTC(), true
			}
		}
	}
	return time.Time{}, false
}

// HasCursorUsagePanelOutput reports whether raw PTY output contains a rendered Cursor `/usage`
// panel with percentage rows or billing-period spend.
func HasCursorUsagePanelOutput(raw []byte) bool {
	cleaned := CleanCursorTerminalOutput(raw)
	if !cursorPanelRowRE.MatchString(cleaned) {
		return !hasCursorAuthPrompt(cleaned) && hasCursorSpendPanel(cleaned)
	}
	lower := strings.ToLower(cleaned)
	return strings.Contains(lower, "esc to close") ||
		strings.Contains(lower, "view in dashboard") ||
		strings.Contains(lower, "on-demand") ||
		cursorPanelResetsRE.MatchString(cleaned)
}

func hasCursorSpendPanel(cleaned string) bool {
	lower := strings.ToLower(strings.Join(strings.Fields(cleaned), " "))
	if !strings.Contains(lower, "personal spend") ||
		!(strings.Contains(lower, "esc to close") || strings.Contains(lower, "view in dashboard")) {
		return false
	}
	var current, previous bool
	for _, row := range cursorPanelSpendRE.FindAllStringSubmatch(cleaned, -1) {
		current = current || strings.EqualFold(row[1], "current")
		previous = previous || strings.EqualFold(row[1], "previous")
	}
	// If both periods are shown, wait for both amounts, even if the footer is already visible.
	return (current || previous) &&
		(current || !strings.Contains(lower, "current billing period")) &&
		(previous || !strings.Contains(lower, "previous billing period"))
}

// ParseCursorUsagePanel parses the rendered output of Cursor CLI's interactive `/usage` panel
// into a Persona UsageAccount. It returns false when auth failed or no live usage windows exist.
func ParseCursorUsagePanel(raw []byte, about CursorAbout, now time.Time) (proto.UsageAccount, bool) {
	acct, status := ClassifyCursorUsagePanel(raw, about, now)
	return acct, status == CursorUsagePanelParsed
}

// ClassifyCursorUsagePanel distinguishes quota windows, sign-in prompts, and spend-only panels.
func ClassifyCursorUsagePanel(raw []byte, about CursorAbout, now time.Time) (proto.UsageAccount, CursorUsagePanelStatus) {
	cleaned := CleanCursorTerminalOutput(raw)
	rows := cursorPanelRowRE.FindAllStringSubmatch(cleaned, -1)
	if len(rows) == 0 {
		switch {
		case hasCursorAuthPrompt(cleaned):
			return proto.UsageAccount{}, CursorUsagePanelAuthRequired
		case hasCursorSpendPanel(cleaned):
			return proto.UsageAccount{}, CursorUsagePanelNoSupportedWindows
		default:
			return proto.UsageAccount{}, CursorUsagePanelIncomplete
		}
	}

	plan := CleanText(about.tier, 64)
	if plan == "" {
		if m := cursorPanelHeaderRE.FindStringSubmatch(cleaned); m != nil {
			plan = CleanText(m[1], 64)
		}
	}

	var resetsAt *time.Time
	if m := cursorPanelResetsRE.FindStringSubmatch(cleaned); m != nil {
		if t, ok := ParseCursorResetDate(m[1], now); ok {
			resetsAt = &t
		}
	}

	type bucket struct {
		model string
		used  float64
	}
	seen := map[string]bool{}
	var buckets []bucket
	for _, m := range rows {
		pct, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			continue
		}
		if strings.EqualFold(m[3], "remaining") {
			pct = 100 - pct
		}
		used := ClampPercent(pct)
		cat := strings.ToLower(strings.TrimSpace(m[1]))
		var model string
		switch cat {
		case "included":
			model = ""
		case "auto":
			model = "Auto"
		case "api":
			model = "API"
		default:
			continue
		}
		if seen[cat] {
			continue
		}
		seen[cat] = true
		buckets = append(buckets, bucket{model: model, used: used})
	}
	if len(buckets) == 0 {
		return proto.UsageAccount{}, CursorUsagePanelIncomplete
	}

	wins := make([]proto.UsageWindow, 0, len(buckets))
	for _, b := range buckets {
		w := proto.UsageWindow{
			Label:         proto.WindowLabel(CursorMonthlyWindowMinutes),
			WindowMinutes: CursorMonthlyWindowMinutes,
			UsedPercent:   b.used,
			Model:         b.model,
		}
		if resetsAt != nil {
			t := *resetsAt
			w.ResetsAt = &t
		}
		wins = append(wins, w)
	}
	wins = LiveWindows(wins, now)
	if len(wins) == 0 {
		return proto.UsageAccount{}, CursorUsagePanelIncomplete
	}
	sort.SliceStable(wins, func(i, j int) bool {
		if wins[i].WindowMinutes != wins[j].WindowMinutes {
			return wins[i].WindowMinutes < wins[j].WindowMinutes
		}
		return wins[i].Model < wins[j].Model
	})

	return proto.UsageAccount{
		Provider:     "cursor",
		Name:         CursorAccountName(plan),
		Plan:         plan,
		AccountLabel: CleanText(about.email, 128),
		Windows:      wins,
		SampledAt:    now.UTC(),
	}, CursorUsagePanelParsed
}

// ShouldProbeCursor is the refresh debounce state machine for the local Cursor CLI probe:
// manual refreshes run immediately; unseen installations run once; otherwise CursorMinInterval (5m)
// gates all scheduled probes, active sessions or elapsed resets trigger a re-read, and failed or
// windowless probes back off to CursorIdleBackoff (30m) even while active.
func ShouldProbeCursor(now, prevAt time.Time, hasWindows bool, nextReset time.Time, seen, active, manual bool) bool {
	if manual {
		return true
	}
	if !seen {
		return true
	}
	if now.Sub(prevAt) < CursorMinInterval {
		return false
	}
	if active && hasWindows {
		return true
	}
	if !nextReset.IsZero() && !now.Before(nextReset) {
		return true
	}
	if !hasWindows && now.Sub(prevAt) >= CursorIdleBackoff {
		return true
	}
	return false
}
