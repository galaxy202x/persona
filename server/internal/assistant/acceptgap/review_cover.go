package acceptgap

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// ReviewCovered reports whether the carrier task's own text (title, notes, done_when criteria) covers every
// substantive line of an independent auto-review's findings, or of its failure text when it produced no findings.
// When a deferred scope is named, it must bind to the same findings too: a scope alone never disposes of a blocking
// or failed review, and neither does an unrelated carrier. Every distinctive token of each finding must appear in the
// carrier and scope, so two different work items that merely share half their words never cover each other.
// An empty carrier id or empty review text fails closed.
func ReviewCovered(scope, carrierID, carrierTitle, carrierNotes string, criteria []string, findings, failureText string) bool {
	if strings.TrimSpace(carrierID) == "" {
		return false
	}
	targets := reviewStatements(findings)
	if len(targets) == 0 {
		targets = reviewStatements(failureText)
	}
	if len(targets) == 0 {
		return false
	}
	parts := FollowUpParts(carrierTitle, carrierNotes, criteria...)
	hasScope := strings.TrimSpace(scope) != ""
	scopeParts := ScopeParts(scope)
	for _, target := range targets {
		// Direction is fixed: the finding/requirement tokens must all be carried by the candidate text.
		// A shorter generic candidate (e.g. "Run smoke tests") can never cover a more specific requirement
		// ("Run production smoke tests"), and a candidate may add context words freely.
		if !anyPartCovers(parts, target) {
			return false
		}
		if hasScope && !anyPartCovers(scopeParts, target) {
			return false
		}
	}
	return true
}

// anyPartCovers reports whether any single candidate part covers the requirement statement.
func anyPartCovers(parts []string, requirement string) bool {
	for _, part := range parts {
		if CoversRequirement(requirement, part) {
			return true
		}
	}
	return false
}

// CoversRequirement reports whether every substantive token of requirement has a conservative match in
// candidate. The relation is strictly one-way: candidate may contain extra words but must not drop or swap any
// requirement token. A requirement with no substantive token fails closed.
func CoversRequirement(requirement, candidate string) bool {
	// Opposite negation polarity is never a cover: "Enable logging" != "Do not enable logging" in either direction.
	if polarityConflict(requirement, candidate) {
		return false
	}
	req := bindingTokens(requirement)
	if len(req) == 0 {
		return false
	}
	have := bindingTokens(candidate)
	for token := range req {
		if !tokenSetMatches(token, have) {
			return false
		}
	}
	return true
}

// bindingTokens returns the substantive identity tokens of one statement. Position and level metadata is removed
// only at the position where it occurs: a spelling such as "acceptance" inside a path chunk
// ("server/acceptance.go:123") is dropped for that chunk alone, while the same word in a body chunk
// ("Add integration tests for task acceptance.") is retained. Pure function words are filtered; action verbs that
// distinguish work (add, fix, delete, migrate, verify) stay.
func bindingTokens(text string) map[string]struct{} {
	tokens := map[string]struct{}{}
	for _, chunk := range metadataChunks(text) {
		if isMetadataChunk(chunk) {
			continue
		}
		for token := range strictWordTokens(chunk) {
			tokens[token] = struct{}{}
		}
	}
	return tokens
}

// metadataChunks splits text into the same whitespace/punctuation chunks used for position classification, keeping
// punctuation attached so "review_cover.go:47-55" stays one chunk while sentence punctuation stays on body words.
func metadataChunks(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",;()[]{}\"'`", r)
	})
}

// isMetadataChunk reports whether one chunk is position/level metadata: a severity marker, a bare number or line
// range, or a genuine file path/name reference. Ordinary words and dotted semantic identifiers stay substantive.
func isMetadataChunk(chunk string) bool {
	s := strings.Trim(chunk, " \t\r\n.\"'`;:!?")
	if s == "" {
		return false
	}
	if isSeverityToken(strings.ToLower(s)) {
		return true
	}
	if isLineRangeChunk(s) {
		return true
	}
	if isNumberToken(s) {
		return true
	}
	return isPositionMetadata(chunk)
}

// lineRangeChunk matches an optional L prefix followed by digits and an optional -end range, e.g. L10-L20 or 12-18.
var lineRangeChunk = lazyre.New(`^[Ll]?\d+(?:[-–]\d+)?$`)

func isLineRangeChunk(s string) bool {
	return lineRangeChunk.MatchString(s)
}

// positionLineSuffix matches an optional :line[-end] or #Lline[-Lend] reference after a file name.
var positionLineSuffix = `(?:(?::\d+(?:-\d+)?)|(?:#L?\d+(?:-L?\d+)?))*$`

// positionFileRef matches a file name carrying a recognized source or document extension,
// optionally followed by line references.
var positionFileRef = lazyre.New(`^[\w.\-@+]+?\.(?:go|ts|tsx|js|jsx|mjs|cjs|py|md|markdown|json|yaml|yml|sql|sh|bash|zsh|rs|java|kt|kts|swift|c|h|cc|cpp|cxx|hpp|hh|rb|php|cs|css|scss|less|html|htm|vue|svelte|toml|xml|proto|graphql|gql|txt|csv|tsv|lock|mod|sum|gradle|properties|env|ini|cfg|conf)` + positionLineSuffix)

// lineRefSuffix matches one or more trailing line references such as ":123", ":10-20", "#L42" or "#L1-L9".
var lineRefSuffix = lazyre.New(`(?:(?::\d+(?:-\d+)?)|(?:#L?\d+(?:-L?\d+)?))+$`)

// pathExtensionRE matches a recognized source/config/doc extension on a path's final segment.
var pathExtensionRE = lazyre.New(`(?i)\.(?:go|ts|tsx|js|jsx|mjs|cjs|py|md|markdown|json|yaml|yml|toml|sql|sh|bash|zsh|rs|java|kt|kts|swift|c|h|cc|cpp|cxx|hpp|hh|rb|php|cs|css|scss|less|html|htm|vue|svelte|proto|txt|csv|tsv|xml|lock|mod|sum|env|ini|cfg|conf)$`)

// isPositionMetadata reports whether chunk is a genuine position reference: a file name with a recognized
// extension/line reference, or a multi-segment path carrying such a suffix. Ordinary slash phrases that are part
// of the work identity ("backup/restore", "login/logout", "read/write", "blocking/failed", "Missing/Waiting") are
// NOT metadata and keep participating in strict binding. Dotted semantic identifiers ("tasks.require_owner_acceptance")
// and sentence-final words ("acceptance.") are likewise substantive.
func isPositionMetadata(chunk string) bool {
	s := strings.Trim(chunk, " \t\r\n.\"'`;:!?")
	if s == "" {
		return false
	}
	if strings.ContainsAny(s, `/\`) {
		hadLineRef := lineRefSuffix.MatchString(s)
		core := lineRefSuffix.ReplaceAllString(s, "")
		if hadLineRef {
			return true
		}
		last := core
		if i := strings.LastIndexAny(core, `/\`); i >= 0 {
			last = core[i+1:]
		}
		if pathExtensionRE.MatchString(last) {
			return true
		}
		// Explicit absolute/relative multi-segment path ("/usr/bin/x", "./a/b", "../a/b").
		if (strings.HasPrefix(core, "./") || strings.HasPrefix(core, "../") || strings.HasPrefix(core, "/")) &&
			strings.ContainsAny(core, `/\`) && len(strings.FieldsFunc(core, func(r rune) bool { return r == '/' || r == '\\' })) >= 2 {
			return true
		}
		return false
	}
	return positionFileRef.MatchString(s)
}

// negationRE matches negation/polarity markers in raw statement text, including contractions whose apostrophe is
// split by tokenization. Polarity is checked on the phrase, not on individual filtered tokens.
var negationRE = lazyre.New(`(?i)(?:^|[\s\-/])(?:not|no|never|without|none|don'?t|dont|cannot|can'?t|cant|won'?t|wont|mustn'?t|shouldn'?t|isn'?t|aren'?t|doesn'?t|didn'?t|wouldn'?t|couldn'?t)(?:$|[\s\-/])`)

// isNegated reports whether text expresses a negative polarity.
func isNegated(text string) bool {
	return negationRE.MatchString(" " + strings.ToLower(text) + " ")
}

// polarityConflict reports whether requirement and candidate carry opposite negation polarity, e.g.
// "Enable logging" vs "Do not enable logging".
func polarityConflict(requirement, candidate string) bool {
	return isNegated(requirement) != isNegated(candidate)
}

// strictStopwords are pure function words that never identify work. Negation and polarity/direction words are
// deliberately retained so "Do not enable logging" stays distinct from "Enable logging". Light framing verbs
// ("run", "complete") are non-identity framing; content verbs such as add/fix/delete/migrate/enable remain required.
var strictStopwords = map[string]struct{}{
	"a": {}, "an": {}, "the": {}, "to": {}, "for": {}, "of": {}, "in": {}, "on": {}, "at": {},
	"by": {}, "with": {}, "and": {}, "or": {}, "is": {}, "are": {}, "was": {}, "were": {}, "been": {},
	"be": {}, "this": {}, "that": {},
	"as": {}, "it": {}, "its": {}, "from": {}, "into": {}, "than": {}, "then": {}, "but": {}, "if": {},
	"when": {}, "while": {}, "via": {}, "per": {}, "up": {}, "out": {}, "off": {}, "about": {},
	"between": {}, "through": {}, "over": {}, "under": {}, "again": {}, "very": {},
	// Light action framing that does not distinguish one work item from another.
	"run": {}, "runs": {}, "ran": {}, "complete": {}, "completes": {}, "completed": {}, "finish": {},
	"finishes": {}, "finished": {}, "make": {}, "makes": {}, "made": {},
}

// strictWordTokens extracts identity tokens from one already-classified body chunk. Latin words keep at least two
// runes (so short content words such as "ui" survive while "a"/"to" do not), numbers are dropped as metadata, and
// CJK text keeps its unigram/bigram segmentation.
func strictWordTokens(text string) map[string]struct{} {
	tokens := map[string]struct{}{}
	var latin strings.Builder
	flushLatin := func() {
		word := strings.ToLower(latin.String())
		latin.Reset()
		if word == "" || isNumberToken(word) {
			return
		}
		if _, stop := strictStopwords[word]; stop {
			return
		}
		if len([]rune(word)) < 2 {
			return
		}
		tokens[word] = struct{}{}
	}
	var cjk []rune
	flushCJK := func() {
		if len(cjk) == 1 {
			tokens[string(cjk)] = struct{}{}
		}
		for i := 0; i+1 < len(cjk); i++ {
			tokens[string(cjk[i:i+2])] = struct{}{}
		}
		cjk = nil
	}
	for _, r := range text {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9':
			flushCJK()
			latin.WriteRune(r)
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			flushLatin()
			cjk = append(cjk, r)
		default:
			flushLatin()
			flushCJK()
		}
	}
	flushLatin()
	flushCJK()
	return tokens
}

// explicitRootEquivalence is the small closed set of morphological root mappings that suffix rules cannot derive
// (verify/verification). Everything else matches only exactly or through the conservative inflection rules.
var explicitRootEquivalence = map[string]string{
	"verify":       "verification",
	"verifies":     "verification",
	"verified":     "verification",
	"verifying":    "verification",
	"verification": "verify",
}

// tokenSetMatches reports whether token has an exact or conservatively inflected match in have.
func tokenSetMatches(token string, have map[string]struct{}) bool {
	for candidate := range have {
		if tokenEquivalent(token, candidate) {
			return true
		}
	}
	return false
}

// tokenEquivalent reports whether two Latin identity tokens name the same word under exact equality, the tiny
// explicit root map, or conservative inflection (regular plural and tense suffixes with an exactly equal stem).
// Arbitrary prefix sharing is deliberately absent: production must not match product, staging must not match
// production, and acceptance must not match cancellation.
func tokenEquivalent(a, b string) bool {
	if a == b {
		return true
	}
	if root, ok := explicitRootEquivalence[a]; ok && root == b {
		return true
	}
	if root, ok := explicitRootEquivalence[b]; ok && root == a {
		return true
	}
	return inflectedForm(a, b) || inflectedForm(b, a)
}

// inflectedForm reports whether long is a regular inflection of short with an exactly equal stem.
func inflectedForm(short, long string) bool {
	if len(short) < 3 || len(long) <= len(short) {
		return false
	}
	// Plural / third-person singular: categories -> category, boxes -> box, tests -> test.
	if strings.HasSuffix(long, "ies") && len(long) > 4 {
		if long[:len(long)-3]+"y" == short { // categories -> category
			return true
		}
	}
	if strings.HasSuffix(long, "es") && len(long) > 3 {
		if long[:len(long)-2] == short { // boxes -> box, classes -> class
			return true
		}
	}
	if strings.HasSuffix(long, "s") && !strings.HasSuffix(long, "ss") && len(long) > 3 {
		if long[:len(long)-1] == short {
			return true
		}
	}
	// Past tense: deployed -> deploy, completed -> complete, tested -> test.
	if strings.HasSuffix(long, "ed") && len(long) > 4 {
		if long[:len(long)-2] == short {
			return true
		}
		if long[:len(long)-1] == short { // e-drop: completed -> complete
			return true
		}
	}
	// Progressive: testing -> test, running -> run (doubled final consonant).
	if strings.HasSuffix(long, "ing") && len(long) > 5 {
		stem := long[:len(long)-3]
		if stem == short {
			return true
		}
		if len(stem) >= 2 && stem[len(stem)-1] == stem[len(stem)-2] && stem[:len(stem)-1] == short {
			return true
		}
	}
	return false
}

// strictAnyPart reports whether any single part covers target as a requirement. It is the directional predicate
// used by disposition checks: the target gap/finding must be fully carried by the candidate part.
func strictAnyPart(parts []string, target string) bool {
	return anyPartCovers(parts, target)
}

// strictSameWork reports whether two statements name the same work item via directional coverage in either
// orientation. It is reserved for correspondence between two descriptive statements (scope vs carrier part);
// disposition-vs-gap checks use CoversRequirement in the fixed requirement->candidate direction.
func strictSameWork(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	return CoversRequirement(a, b) || CoversRequirement(b, a)
}

func isSeverityToken(token string) bool {
	return len(token) == 2 && token[0] == 'p' && token[1] >= '0' && token[1] <= '3'
}

func isNumberToken(token string) bool {
	if token == "" {
		return false
	}
	for _, r := range token {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func reviewStatements(text string) []string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*#0123456789.)、 ")) // i18n-ignore: list markers matched in prose
		if line != "" && NormalizedWords(line) != "" {
			out = append(out, line)
		}
	}
	return out
}
