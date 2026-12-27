// Package modelname says a model id the way people read it (#26534, docs/assistant/model-config.md "Model names"):
// "seed-ultrafast[1m]" is "Seed Ultrafast", "claude-opus-5-5" is "Opus 5.5", "passthrough/<route>/gpt-6.2-sol" is
// "GPT-6.2 Sol". Where a model runs (a gateway's route, Bedrock's region and vendor, Vertex's "@date", a snapshot's
// date stamp) and how large its context window is ("[1m]") are not part of its name. It formats; it never guesses a
// model from a catalog, and a name with capitals of its own ("GLM-4.6") is kept as written.
//
// The web's twin is web/src/lib/model-display.ts. Both are pinned by spec/fixtures/model-names/names.json, which the
// other clients check too, so every screen names a model alike. Requests always carry the raw id; a name is display
// only and never flows back.
//
//persona:layer library
package modelname

import "strings"

// Display is id as people read it; "" for an empty id or a placeholder such as "<synthetic>". A name a confirmation
// or a list gave instead of an id ("`Opus 5.5`", "seed Lite") is read the same way, without its wrapping (Clean).
func Display(id string) string {
	s := Clean(id)
	if s == "" || placeholder(s) {
		return ""
	}
	base := core(s)
	if base == "" {
		// nothing after the route's last "/" ("vendor/"): the route itself, else nothing
		if t := strings.Trim(s, "/"); t != "" && t != s {
			return Display(t)
		}
		return ""
	}
	if name, ok := claude(base); ok {
		return name
	}
	if name, ok := gpt(base); ok {
		return name
	}
	if strings.ContainsAny(base, " \t") {
		// a name, not an id (ids have no spaces): its lower-case words as a name's ("seed Lite" → "Seed Lite"), the
		// others as written
		words := strings.Fields(base)
		for i, w := range words {
			if lowerWord(w) {
				words[i] = word(w)
			}
		}
		return strings.Join(words, " ")
	}
	if strings.ToLower(base) != base {
		return base // its own capitals: written the way its maker writes it
	}
	words := strings.FieldsFunc(base, func(r rune) bool { return r == '-' || r == '_' || r == ':' })
	for i, w := range words {
		words[i] = word(w)
	}
	return strings.Join(words, " ")
}

// ContextSize is the context window a trailing size marker names, in capitals ("[1m]" → "1M", "[200k]" → "200K",
// a name's "(1M context)" → "1M"); "" when id has none.
func ContextSize(id string) string {
	_, size := cutWindow(Clean(id))
	return size
}

// CompactDisplay returns a deterministic, display-only shortened model name for narrow mobile surfaces that cannot fit
// the full Display name ("Gemini 4 Neon" → "Neon", "Gemini 3.8 Flash" → "3.8 Flash", "GPT-6.2 Sol" → "6.2 Sol",
// "DeepSeek V4" → "DS V4", "Opus 5.5 (1M context)" → "Opus 5.5 1M"). Unmatched names fall back to their full display
// name. Display only: never feed back into wire IDs, requests, tooltips or accessibility text.
func CompactDisplay(id string) string {
	cleaned := Clean(id)
	if cleaned == "" || placeholder(cleaned) {
		return ""
	}
	base, size := cutWindow(cleaned)
	var name string
	if strings.ContainsAny(base, " \t") {
		parts := strings.Fields(base)
		for i, w := range parts {
			if lowerWord(w) {
				parts[i] = word(w)
			}
		}
		name = strings.Join(parts, " ")
	} else {
		name = Display(base)
	}
	if name == "" {
		return ""
	}
	name, qSize := cutBracketedQualifier(name)
	if size == "" {
		size = qSize
	}
	words := strings.Fields(name)
	if size == "" && len(words) > 1 && isContextSizeToken(words[len(words)-1]) {
		size = strings.ToUpper(words[len(words)-1])
		words = words[:len(words)-1]
	}
	short := compactCore(words)
	if size != "" && short != "" {
		return short + " " + size
	}
	return short
}

func compactCore(words []string) string {
	if len(words) == 0 {
		return ""
	}
	if len(words) == 1 {
		// MiniMax-M2 (kept hyphenated when capitalized) → M2
		if strings.HasPrefix(strings.ToLower(words[0]), "minimax-") && len(words[0]) > len("minimax-") {
			return words[0][len("minimax-"):]
		}
		return words[0]
	}
	first := strings.ToLower(words[0])
	switch first {
	case "claude":
		if tier(strings.ToLower(words[1])) {
			return strings.Join(words[1:], " ")
		}
	case "gemini":
		rest := words[1:]
		if len(rest) >= 2 && strings.EqualFold(rest[0], "pro") && strings.EqualFold(rest[1], "orchestrator") {
			return strings.Join(rest[1:], " ")
		}
		if strings.EqualFold(rest[0], "orchestrator") {
			return strings.Join(rest, " ")
		}
		if len(rest) >= 2 && version(rest[0]) {
			if len(rest) == 2 && isGeminiCodename(rest[1]) {
				return rest[1]
			}
			return strings.Join(rest, " ")
		}
	case "doubao":
		if strings.EqualFold(words[1], "seed") {
			rest := words[1:]
			if len(rest) >= 3 && strings.EqualFold(rest[len(rest)-1], "thinking") {
				rest = rest[:len(rest)-1]
			}
			return strings.Join(rest, " ")
		}
	case "deepseek":
		return "DS " + strings.Join(words[1:], " ")
	case "kimi":
		rest := words[1:]
		if len(rest) >= 2 && strings.EqualFold(rest[len(rest)-1], "thinking") {
			rest = rest[:len(rest)-1]
		}
		return strings.Join(rest, " ")
	case "minimax":
		rest := words[1:]
		if len(rest) >= 2 && strings.EqualFold(rest[len(rest)-1], "highspeed") {
			rest = rest[:len(rest)-1]
		}
		return strings.Join(rest, " ")
	case "qwen":
		if len(words) >= 3 && hasAlphabetic(words[1:]) {
			return strings.Join(words[1:], " ")
		}
	}
	if strings.HasPrefix(first, "gpt-") && len(words[0]) > 4 {
		rest := words[1:]
		if hasAlphabetic(rest) {
			return words[0][4:] + " " + strings.Join(rest, " ")
		}
	}
	return strings.Join(words, " ")
}

func isGeminiCodename(w string) bool {
	if !letters(w) {
		return false
	}
	switch strings.ToLower(w) {
	case "flash", "pro", "ultra", "nano", "lite", "thinking", "exp", "preview", "experimental":
		return false
	}
	return true
}

func cutBracketedQualifier(name string) (string, string) {
	runes := []rune(name)
	n := len(runes)
	if n < 3 {
		return name, ""
	}
	closeRune := runes[n-1]
	var openRune rune
	switch closeRune {
	case ')':
		openRune = '('
	case '）':
		openRune = '（'
	case ']':
		openRune = '['
	default:
		return name, ""
	}
	openIdx := -1
	for i := n - 2; i >= 0; i-- {
		if runes[i] == openRune {
			openIdx = i
			break
		}
		if runes[i] == ')' || runes[i] == '）' || runes[i] == ']' {
			return name, ""
		}
	}
	if openIdx <= 0 {
		return name, ""
	}
	head := strings.TrimSpace(string(runes[:openIdx]))
	if head == "" {
		return name, ""
	}
	inner := strings.TrimSpace(string(runes[openIdx+1 : n-1]))
	if size, ok := parseQualifierContextSize(inner); ok {
		return head, size
	}
	return head, ""
}

func parseQualifierContextSize(s string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(s))
	for _, suf := range []string{" context", " ctx", " tokens", " token", " 上下文", "上下文", " コンテキスト", "コンテキスト"} {
		if trimmed, ok := strings.CutSuffix(lower, suf); ok {
			lower = strings.TrimSpace(trimmed)
			break
		}
	}
	if len(lower) < 2 {
		return "", false
	}
	unit := lower[len(lower)-1]
	num := strings.TrimSpace(lower[:len(lower)-1])
	if (unit != 'k' && unit != 'm') || !number(num) {
		return "", false
	}
	return num + strings.ToUpper(string(unit)), true
}

func isContextSizeToken(s string) bool {
	if len(s) < 2 {
		return false
	}
	u := s[len(s)-1]
	if u != 'k' && u != 'K' && u != 'm' && u != 'M' {
		return false
	}
	return number(s[:len(s)-1])
}

func hasAlphabetic(words []string) bool {
	for _, w := range words {
		if letters(w) {
			return true
		}
	}
	return false
}

// Clean is a model as a confirmation or a list wrote it, without what wraps it: terminal styling, Markdown code or bold
// marks and quotes around it, and what Claude Code says after it ("Set model to `Opus 5.5` and saved as your default
// for new sessions"). A plain id comes back trimmed.
func Clean(s string) string {
	s = withoutANSI(s)
	if i := strings.Index(strings.ToLower(s), " and saved as "); i > 0 {
		s = s[:i]
	}
	for {
		t := strings.TrimSpace(strings.Trim(strings.TrimSpace(s), "`*\"'"))
		if t == s {
			return s
		}
		s = t
	}
}

// withoutANSI is s without terminal styling sequences ("\x1b[1m").
func withoutANSI(s string) string {
	if !strings.Contains(s, "\x1b[") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] >= '0' && s[j] <= '9' || s[j] == ';') {
				j++
			}
			if j < len(s) && s[j] >= '@' && s[j] <= '~' {
				i = j
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// Same says whether answered (what a transcript or gateway reports wrote a reply) is the model picked: the same model
// once where it runs, its window and its snapshot date are left out, in any case and with any separators ("seed Lite"
// for "seed-lite"), by id or by the name an id reads as ("Opus 5.5" for "claude-opus-5-5"), a Claude tier alias
// ("opus") and that tier's model, or a gateway's longer spelling of the same model ("auto-claude-opus-5-5" for
// "claude-opus-5-5"). Each side is read without its wrapping first (Clean). false when either says no model.
func Same(picked, answered string) bool {
	p, a := key(picked), key(answered)
	if p == "" || a == "" {
		return false
	}
	if n := named(picked); p == a || tierOf(p, a) || tierOf(a, p) || n != "" && n == named(answered) {
		return true
	}
	return longer(p, a) || longer(a, p)
}

// key is the comparable form of id: core, in lower case, a run of spaces or underscores as one "-".
func key(id string) string {
	s := Clean(id)
	if s == "" || placeholder(s) {
		return ""
	}
	return joined(strings.ToLower(core(s)), " \t_")
}

// named is the comparable form of the name id reads as (Display): in lower case, its words joined by "-".
func named(id string) string {
	return joined(strings.ToLower(Display(id)), " \t_-")
}

// joined is s with every run of the separators seps as one "-".
func joined(s, seps string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(seps, r) }), "-")
}

// core is id without what only says where or how it runs: the window marker, a route ("vendor/model"), a gateway's
// "latest" tilde, Bedrock's "us.anthropic." and "-v1:0", Vertex's "@date", a trailing date stamp ("-20250929",
// "-261118", with an optional build counter "-20261124-1" or "-261124-1").
func core(s string) string {
	s, _ = cutWindow(s)
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimPrefix(s, "~")
	if i := strings.Index(strings.ToLower(s), "anthropic."); i == 0 || i > 1 && i <= 9 && s[i-1] == '.' && letters(s[:i-1]) {
		s = s[i+len("anthropic."):]
	}
	if i := strings.LastIndexByte(s, '@'); i > 0 {
		s = s[:i]
	}
	s = cutBedrockVersion(s)
	return cutDate(s)
}

// cutWindow splits a trailing "[<number>k]" or "[<number>m]" off id, or a name's "(<number>M context)", and says it in
// capitals.
func cutWindow(s string) (string, string) {
	if base, size, ok := cutContextQualifier(s); ok {
		return base, size
	}
	if !strings.HasSuffix(s, "]") {
		return s, ""
	}
	open := strings.LastIndexByte(s, '[')
	if open <= 0 {
		return s, ""
	}
	inner := strings.ToLower(s[open+1 : len(s)-1])
	if len(inner) < 2 {
		return s, ""
	}
	unit := inner[len(inner)-1]
	num := inner[:len(inner)-1]
	if unit != 'k' && unit != 'm' || !number(num) {
		return s, ""
	}
	return strings.TrimSpace(s[:open]), num + strings.ToUpper(string(unit))
}

// cutContextQualifier splits a trailing "(<number>k context)" or "(<number>m context)" off a name ("Opus (1M
// context)", how Claude Code names a tier alias with a 1M window).
func cutContextQualifier(s string) (string, string, bool) {
	rest, ok := strings.CutSuffix(s, ")")
	if !ok {
		return "", "", false
	}
	open := strings.LastIndexByte(rest, '(')
	if open <= 0 {
		return "", "", false
	}
	size, ok := strings.CutSuffix(strings.ToLower(strings.TrimSpace(rest[open+1:])), " context")
	if size = strings.TrimSpace(size); !ok || len(size) < 2 {
		return "", "", false
	}
	unit, num := size[len(size)-1], size[:len(size)-1]
	if unit != 'k' && unit != 'm' || !number(num) {
		return "", "", false
	}
	base := strings.TrimSpace(rest[:open])
	if base == "" {
		return "", "", false
	}
	return base, num + strings.ToUpper(string(unit)), true
}

// cutBedrockVersion drops Bedrock's "-v<digits>:<digits>" at the end ("deepseek-v3" keeps its "v3": no colon).
func cutBedrockVersion(s string) string {
	colon := strings.LastIndexByte(s, ':')
	if colon < 0 || !digits(s[colon+1:]) {
		return s
	}
	v := strings.LastIndex(s[:colon], "-v")
	if v < 0 || !digits(s[v+2:colon]) {
		return s
	}
	return s[:v]
}

// cutDate drops a trailing "-YYYYMMDD" or valid "-YYMMDD" (MM in 01..12, DD in 01..31), optionally followed by a
// one- or two-digit "-N" build counter, when something is left before it.
func cutDate(s string) string {
	t := s
	if i := strings.LastIndexByte(t, '-'); i > 0 && len(t)-i-1 <= 2 && digits(t[i+1:]) {
		if j := strings.LastIndexByte(t[:i], '-'); j > 0 && isSnapshotDate(t[j+1:i]) {
			return t[:j]
		}
	}
	if i := strings.LastIndexByte(t, '-'); i > 0 && isSnapshotDate(t[i+1:]) {
		return t[:i]
	}
	return s
}

func isSnapshotDate(s string) bool {
	if !digits(s) {
		return false
	}
	if len(s) == 8 {
		return true
	}
	if len(s) != 6 {
		return false
	}
	month := int(s[2]-'0')*10 + int(s[3]-'0')
	day := int(s[4]-'0')*10 + int(s[5]-'0')
	return month >= 1 && month <= 12 && day >= 1 && day <= 31
}

// claude names Claude's ids: "claude-opus-5-5" → "Opus 5.5", "claude-3-5-sonnet" → "Sonnet 3.5", a tier alias
// ("opus") → "Opus".
func claude(s string) (string, bool) {
	l := strings.ToLower(s)
	if tier(l) {
		return title(l), true
	}
	rest, ok := strings.CutPrefix(l, "claude-")
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, "-")
	if tier(parts[0]) && allVersion(parts[1:]) {
		return strings.TrimSpace(title(parts[0]) + " " + strings.Join(parts[1:], ".")), true
	}
	last := parts[len(parts)-1]
	if len(parts) > 1 && tier(last) && allVersion(parts[:len(parts)-1]) {
		return title(last) + " " + strings.Join(parts[:len(parts)-1], "."), true
	}
	return "", false
}

// gpt names GPT ids: "gpt-6.2-sol" → "GPT-6.2 Sol", "gpt-4o-mini" → "GPT-4o Mini".
func gpt(s string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.ToLower(s), "gpt-")
	if !ok || rest == "" {
		return "", false
	}
	parts := strings.Split(rest, "-")
	for _, p := range parts {
		if p == "" {
			return "", false
		}
	}
	for i := 1; i < len(parts); i++ {
		parts[i] = title(parts[i])
	}
	return "GPT-" + strings.Join(parts, " "), true
}

// brands are the makers' own spellings of words that title case gets wrong.
var brands = map[string]string{"deepseek": "DeepSeek", "minimax": "MiniMax", "openai": "OpenAI"}

// word is one lower-case word of an id as a name: numbers and OpenAI's "o3" as they are, a maker's spelling, a short
// word without vowels in capitals ("glm", "vl"), a size in capitals ("32b"), else its first letter in capitals.
func word(w string) string {
	switch {
	case w == "":
		return w
	case brands[w] != "":
		return brands[w]
	case version(w):
		return w
	case len(w) >= 2 && w[0] == 'o' && digits(w[1:]):
		return w
	case len(w) <= 4 && letters(w) && !strings.ContainsAny(w, "aeiouy"):
		return strings.ToUpper(w)
	case len(w) >= 2 && digits(w[:len(w)-1]) && strings.ContainsRune("bkm", rune(w[len(w)-1])):
		return strings.ToUpper(w)
	}
	return title(w)
}

// tierOf: tier is a Claude tier alias and model is that tier's Claude model.
func tierOf(tierID, model string) bool {
	if !tier(tierID) {
		return false
	}
	name, ok := claude(model)
	return ok && strings.HasPrefix(strings.ToLower(name), tierID)
}

// longer: long is short with a gateway's word or words before it ("auto-claude-opus-5-5" for "claude-opus-5-5"); short
// has more than one word, so "x-pro" never stands for "pro".
func longer(long, short string) bool {
	return strings.Contains(short, "-") && strings.HasSuffix(long, "-"+short)
}

func tier(s string) bool { return s == "opus" || s == "sonnet" || s == "haiku" || s == "fable" }

func placeholder(s string) bool { return strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">") }

func title(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// allVersion: every part is a one- or two-digit number.
func allVersion(parts []string) bool {
	for _, p := range parts {
		if len(p) == 0 || len(p) > 2 || !digits(p) {
			return false
		}
	}
	return true
}

// version: digits and dots, starting with a digit ("3.2", "20").
func version(s string) bool {
	if s == "" || s[0] < '0' || s[0] > '9' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < '0' || s[i] > '9') && s[i] != '.' {
			return false
		}
	}
	return true
}

func number(s string) bool {
	if s == "" {
		return false
	}
	dot := false
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] >= '0' && s[i] <= '9':
		case s[i] == '.' && !dot && i > 0 && i < len(s)-1:
			dot = true
		default:
			return false
		}
	}
	return true
}

// lowerWord: a word of a name in lower-case letters, digits and dots only, which word may write as a name's.
func lowerWord(s string) bool {
	for i := 0; i < len(s); i++ {
		if (s[i] < 'a' || s[i] > 'z') && (s[i] < '0' || s[i] > '9') && s[i] != '.' {
			return false
		}
	}
	return s != ""
}

func digits(s string) bool {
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

func letters(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < 'a' || s[i] > 'z') && (s[i] < 'A' || s[i] > 'Z') {
			return false
		}
	}
	return true
}
