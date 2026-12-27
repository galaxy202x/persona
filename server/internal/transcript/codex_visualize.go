package transcript

import (
	"encoding/json"
	"strings"
)

// Codex's bundled visualize plugin references a self-contained HTML fragment in its final reply with a private-use
// marker:
//
//	<U+E200>visualize<U+E202>{"path":"/abs/title.html","mode":"wide"}<U+E201>
//
// The Codex client reads the file and draws it inline (736 px, or 1024 px in wide mode). Persona parses it into a
// visualization item so every client can do the same; without this the marker is invisible and only the bare path
// shows. The bytes stay on the node and are served through the session visualization route after path checks.
const (
	vizStart            = '\ue200'
	vizSep              = '\ue202'
	vizEnd              = '\ue201'
	vizStartOrEnd       = string(vizStart) + string(vizEnd)
	vizTag              = "visualize"
	personaVisualPrefix = "::persona-visual{"
)

// VisualizationModeWide is the marker's wide mode (up to 1024 px); any other mode or "" is the regular surface.
const VisualizationModeWide = "wide"

// VisualizationRef is one marker worth rendering, in the order it appeared in the message.
type VisualizationRef struct {
	Path  string
	Mode  string
	Title string
}

// SplitVisualizations removes well-formed inline visualization directives (both Codex private-use markers and
// standalone `::persona-visual{file="..." title="..." mode="wide"}` lines outside Markdown code fences) from
// text and returns the remaining prose plus the references in order. Malformed markers or fenced examples are
// kept verbatim in the prose.
func SplitVisualizations(text string) (string, []VisualizationRef) {
	return splitVisualizations(text, false)
}

type positionedVisualizationRef struct {
	pos int
	ref VisualizationRef
}

// splitVisualizations removes the well-formed visualize markers from text and returns the prose that remains plus
// the references in order; orca takes Orca's directive too (orca_visual.go). A malformed marker (bad JSON, a missing or
// relative path, an unknown mode) is kept in the text verbatim, so nothing the model wrote is silently dropped.
func splitVisualizations(text string, orca bool) (string, []VisualizationRef) {
	clean := text
	var codexRefs []positionedVisualizationRef
	if strings.ContainsRune(text, vizStart) {
		if cur, found := splitCodexVisualizations(text); len(found) > 0 {
			clean, codexRefs = cur, found
		}
	}
	var dirRefs []positionedVisualizationRef
	if strings.Contains(clean, personaVisualPrefix) || orca && strings.Contains(clean, orcaVisualPrefix) {
		if cur, found := splitVisualDirectivesPos(clean, true, orca); len(found) > 0 {
			clean, dirRefs = cur, found
		}
	}
	if len(codexRefs) == 0 && len(dirRefs) == 0 {
		return text, nil
	}
	if len(codexRefs) > 0 {
		clean = cleanCodexProse(clean)
	}
	return clean, mergePositionedRefs(codexRefs, dirRefs)
}

func cleanCodexProse(clean string) string {
	// A marker sits on its own line; removing it leaves blank lines behind. Collapse runs of them, never paragraphs.
	for strings.Contains(clean, "\r\n\r\n\r\n") {
		clean = strings.ReplaceAll(clean, "\r\n\r\n\r\n", "\r\n\r\n")
	}
	for strings.Contains(clean, "\n\n\n") {
		clean = strings.ReplaceAll(clean, "\n\n\n", "\n\n")
	}
	return strings.TrimRight(trimLeadingBlankLines(clean), " \t\r\n")
}

func trimLeadingBlankLines(s string) string {
	for {
		nl := strings.IndexByte(s, '\n')
		if nl < 0 {
			if strings.TrimSpace(s) == "" {
				return ""
			}
			return s
		}
		if strings.TrimSpace(s[:nl]) != "" {
			return s
		}
		s = s[nl+1:]
	}
}

func mergePositionedRefs(codexRefs, dirRefs []positionedVisualizationRef) []VisualizationRef {
	refs := make([]VisualizationRef, 0, len(codexRefs)+len(dirRefs))
	ci, di := 0, 0
	for ci < len(codexRefs) && di < len(dirRefs) {
		if codexRefs[ci].pos <= dirRefs[di].pos {
			refs = append(refs, codexRefs[ci].ref)
			ci++
		} else {
			refs = append(refs, dirRefs[di].ref)
			di++
		}
	}
	for ; ci < len(codexRefs); ci++ {
		refs = append(refs, codexRefs[ci].ref)
	}
	for ; di < len(dirRefs); di++ {
		refs = append(refs, dirRefs[di].ref)
	}
	return refs
}

// name is what a reader of plain words is told of the page: its title, else its file.
func (r VisualizationRef) name() string {
	if r.Title != "" {
		return r.Title
	}
	return r.Path[strings.LastIndexAny(r.Path, `/\`)+1:]
}

// visualizationNames is what previews and notifications quote of a reply that is pages alone.
func visualizationNames(refs []VisualizationRef) string {
	names := make([]string, len(refs))
	for i, ref := range refs {
		names[i] = ref.name()
	}
	return strings.Join(names, ", ")
}

func splitCodexVisualizations(text string) (string, []positionedVisualizationRef) {
	var refs []positionedVisualizationRef
	var b strings.Builder
	b.Grow(len(text))
	for {
		i := strings.IndexRune(text, vizStart)
		if i < 0 {
			b.WriteString(text)
			break
		}
		b.WriteString(text[:i])
		text = text[i+len(string(vizStart)):] // skip the start rune (IndexRune returns a byte index)
		if !strings.HasPrefix(text, vizTag) {
			b.WriteRune(vizStart)
			continue
		}
		rest := text[len(vizTag):]
		if !strings.HasPrefix(rest, string(vizSep)) {
			b.WriteRune(vizStart)
			b.WriteString(vizTag)
			text = rest
			continue
		}
		rest = rest[len(string(vizSep)):] // skip the separator rune
		j := strings.IndexAny(rest, vizStartOrEnd)
		if j < 0 { // never closed: no later marker can close either
			b.WriteRune(vizStart)
			b.WriteString(vizTag)
			b.WriteRune(vizSep)
			b.WriteString(rest)
			break
		}
		if strings.HasPrefix(rest[j:], string(vizStart)) {
			// Another start sentinel precedes any closing sentinel: keep this unclosed prefix verbatim and retry there.
			b.WriteRune(vizStart)
			b.WriteString(vizTag)
			b.WriteRune(vizSep)
			b.WriteString(rest[:j])
			text = rest[j:]
			continue
		}
		raw, after := rest[:j], rest[j+len(string(vizEnd)):]
		ref, ok := parseVisualizationRef(raw)
		if !ok {
			b.WriteRune(vizStart)
			b.WriteString(vizTag)
			b.WriteRune(vizSep)
			b.WriteString(raw)
			b.WriteRune(vizEnd)
			text = after
			continue
		}
		refs = append(refs, positionedVisualizationRef{pos: b.Len(), ref: ref})
		text = after
	}
	return b.String(), refs
}

// splitVisualDirectives takes the standalone directive lines out of text, outside Markdown fenced code blocks: with
// persona `::persona-visual{file="..." title="..." mode="wide"}`, with orca Orca's (orcaVisualOf). A line goes with the
// blank line it leaves behind. Malformed directives and fenced code examples stay verbatim.
func splitVisualDirectives(text string, persona, orca bool) (string, []VisualizationRef) {
	clean, positioned := splitVisualDirectivesPos(text, persona, orca)
	if len(positioned) == 0 {
		return clean, nil
	}
	refs := make([]VisualizationRef, len(positioned))
	for i, p := range positioned {
		refs[i] = p.ref
	}
	return clean, refs
}

func splitVisualDirectivesPos(text string, persona, orca bool) (string, []positionedVisualizationRef) {
	lines := strings.Split(text, "\n")
	var (
		out        []string
		refs       []positionedVisualizationRef
		fenceChar  byte
		fenceLen   int
		orcaVisual int
		gap        bool // a directive just went from between two blank lines: the second goes too
		offset     int
	)
	blank := func(line string) bool { return strings.TrimSpace(line) == "" }
	for _, line := range lines {
		lineOffset := offset
		offset += len(line) + 1
		if gap && blank(line) {
			gap = false
			continue
		}
		gap = false
		cleanLine := strings.TrimSuffix(line, "\r")
		if ch, n := markdownFenceMarker(cleanLine); n >= 3 {
			if fenceLen == 0 {
				fenceChar, fenceLen = ch, n
			} else if ch == fenceChar && n >= fenceLen && isClosingFence(cleanLine, ch, n) {
				fenceChar, fenceLen = 0, 0
			}
			out = append(out, line)
			continue
		}
		if fenceLen == 0 {
			var ref VisualizationRef
			ok := false
			if persona {
				ref, ok = personaVisualOf(cleanLine)
			}
			if !ok && orca && orcaVisual < orcaVisualsMost {
				if ref, ok = orcaVisualOf(cleanLine); ok {
					orcaVisual++
				}
			}
			if ok {
				refs, gap = append(refs, positionedVisualizationRef{pos: lineOffset, ref: ref}), len(out) == 0 || blank(out[len(out)-1])
				continue
			}
		}
		out = append(out, line)
	}
	if len(refs) == 0 {
		return text, nil
	}
	for len(out) > 0 && blank(out[0]) {
		out = out[1:]
	}
	return strings.TrimRight(strings.Join(out, "\n"), " \t\r\n"), refs
}

// personaVisualOf is the page a `::persona-visual{...}` line names: at most three leading spaces (4+ spaces or a tab
// starts a Markdown indented code block).
func personaVisualOf(line string) (VisualizationRef, bool) {
	rest, ok := strings.CutPrefix(strings.TrimLeft(line, " "), personaVisualPrefix)
	if !ok || len(line)-len(rest)-len(personaVisualPrefix) > 3 {
		return VisualizationRef{}, false
	}
	inner, ok := strings.CutSuffix(strings.TrimRight(rest, " \t"), "}")
	if !ok {
		return VisualizationRef{}, false
	}
	return parsePersonaVisualDirective(inner)
}

func markdownFenceMarker(line string) (byte, int) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0
	}
	ch := line[i]
	n := 0
	for i+n < len(line) && line[i+n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0
	}
	if ch == '`' && strings.IndexByte(line[i+n:], '`') >= 0 {
		return 0, 0
	}
	return ch, n
}

func isClosingFence(line string, ch byte, n int) bool {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < n {
		return false
	}
	for i := range len(trimmed) {
		if trimmed[i] != ch {
			return false
		}
	}
	return true
}

func hasVisualExt(p string) bool {
	low := strings.ToLower(p)
	return strings.HasSuffix(low, ".html") || strings.HasSuffix(low, ".htm") || strings.HasSuffix(low, ".svg")
}

func parsePersonaVisualDirective(inner string) (VisualizationRef, bool) {
	var (
		ref      VisualizationRef
		seenFile bool
		seenMode bool
		seenName bool
	)
	i := 0
	for i < len(inner) {
		for i < len(inner) && (inner[i] == ' ' || inner[i] == '\t') {
			i++
		}
		if i >= len(inner) {
			break
		}
		keyStart := i
		for i < len(inner) && inner[i] >= 'a' && inner[i] <= 'z' {
			i++
		}
		key := inner[keyStart:i]
		if key == "" || i >= len(inner) || inner[i] != '=' {
			return VisualizationRef{}, false
		}
		i++ // '='
		if i >= len(inner) || inner[i] != '"' {
			return VisualizationRef{}, false
		}
		i++ // opening '"'
		var val strings.Builder
		closed := false
		for i < len(inner) {
			c := inner[i]
			if c == '"' {
				i++
				closed = true
				break
			}
			if c == '\\' {
				i++
				if i >= len(inner) || (inner[i] != '"' && inner[i] != '\\') {
					return VisualizationRef{}, false
				}
				val.WriteByte(inner[i])
				i++
				continue
			}
			if c < 0x20 || c == 0x7f {
				return VisualizationRef{}, false
			}
			val.WriteByte(c)
			i++
		}
		if !closed {
			return VisualizationRef{}, false
		}
		if i < len(inner) && inner[i] != ' ' && inner[i] != '\t' {
			return VisualizationRef{}, false
		}
		s := val.String()
		switch key {
		case "file":
			if seenFile {
				return VisualizationRef{}, false
			}
			seenFile = true
			ref.Path = s
		case "mode":
			if seenMode {
				return VisualizationRef{}, false
			}
			seenMode = true
			ref.Mode = s
		case "title":
			if seenName {
				return VisualizationRef{}, false
			}
			seenName = true
			ref.Title = s
		default:
			return VisualizationRef{}, false
		}
	}
	if ref.Path == "" || !isAbsVisualizationPath(ref.Path) || !hasVisualExt(ref.Path) {
		return VisualizationRef{}, false
	}
	if ref.Mode != "" && ref.Mode != VisualizationModeWide {
		return VisualizationRef{}, false
	}
	if len(ref.Title) > 256 {
		return VisualizationRef{}, false
	}
	return ref, true
}

// isAbsVisualizationPath reports whether p is an absolute path on either Unix (/...) or Windows (drive C:\... / C:/...
// or UNC \\server\share\...), independent of the host OS parsing the transcript.
func isAbsVisualizationPath(p string) bool {
	if strings.HasPrefix(p, "/") {
		return true
	}
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		c := p[0] | 0x20
		return 'a' <= c && c <= 'z'
	}
	tail, ok := strings.CutPrefix(p, `\\`)
	if !ok {
		return false
	}
	parts := strings.FieldsFunc(tail, func(r rune) bool { return r == '\\' || r == '/' })
	return len(parts) >= 2 && !strings.ContainsAny(tail[:1], `\/`)
}

// parseVisualizationRef decodes one marker's JSON object. It accepts only an absolute path and the known modes.
func parseVisualizationRef(raw string) (VisualizationRef, bool) {
	var v struct {
		Path  string `json:"path"`
		Mode  string `json:"mode"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return VisualizationRef{}, false
	}
	if v.Path == "" || !isAbsVisualizationPath(v.Path) {
		return VisualizationRef{}, false
	}
	if v.Mode != "" && v.Mode != VisualizationModeWide {
		return VisualizationRef{}, false
	}
	if v.Title != "" && len(v.Title) > 256 {
		return VisualizationRef{}, false
	}
	return VisualizationRef{Path: v.Path, Mode: v.Mode, Title: v.Title}, true
}
