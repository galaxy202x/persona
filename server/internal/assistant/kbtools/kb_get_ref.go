package kbtools

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
)

// kbGetKinds are kb_get's kinds; kbGetSingular maps singular names onto them (#36517).
var kbGetKinds = []string{kb.KindProject, kb.KindChat, kb.KindPerson, kb.KindDoc, kb.KindMeeting, kb.KindEvent, kb.KindRecording, kb.KindTopic}

var kbGetSingular = map[string]string{
	"project": kb.KindProject, "chat": kb.KindChat, "person": kb.KindPerson, "doc": kb.KindDoc, "document": kb.KindDoc,
	"meeting": kb.KindMeeting, "event": kb.KindEvent, "recording": kb.KindRecording, "topic": kb.KindTopic,
}

// kbGetFileSections are the entity files whose name says which kb_get section the model wanted.
var kbGetFileSections = map[string]string{"summary.md": "summary", "meta.json": "meta", "log.md": "log", "memory.jsonl": "memory"}

var errKBGetKind = errors.New(`kind is required: one of ` + strings.Join(kbGetKinds, ", ") +
	`. For a kb_search path such as chats/<id>/summary.md send kind "chats" and id "<id>" (section "summary")`)

// kbGetRef reads a kb_get reference the way the model sends it (#36517): kb_search prints entities as paths, so a
// kind/id[/file] path in id (or in path) with no kind names the kind, the id and, through the file, the section
// (and for chats/<id>/messages/YYYY-MM-DD.md, the day and messages section); a singular kind is its plural.
// Explicit section or day arguments always win over values inferred from the path. A kind that is still empty is
// refused with the kinds and an example. Any other kind passes through, so the engine keeps refusing an unknown one
// as before.
func kbGetRef(kind, id, path, section, day string) (string, string, string, string, error) {
	kind = strings.TrimSpace(kind)
	if plural, ok := kbGetSingular[strings.ToLower(kind)]; ok {
		kind = plural
	}
	day = strings.TrimSpace(day)
	ref := strings.TrimSpace(id)
	if ref == "" {
		ref = strings.TrimSpace(path)
	}
	if strings.HasPrefix(ref, "[") {
		if _, rest, ok := strings.Cut(ref, "] "); ok { // kb_search's "[original] chats/<id>/summary.md"
			ref = strings.TrimSpace(rest)
		}
	}
	if strings.Contains(ref, "/") {
		parts := strings.Split(strings.Trim(ref, "/"), "/")
		for i := 0; i+1 < len(parts); i++ {
			k := parts[i]
			if plural, ok := kbGetSingular[k]; ok {
				k = plural
			}
			if !slices.Contains(kbGetKinds, k) || kind != "" && kind != k || parts[i+1] == "" {
				continue
			}
			kind, ref = k, parts[i+1]
			if k == kb.KindChat && i+3 == len(parts)-1 && parts[i+2] == "messages" {
				file := stripLineAnchor(parts[i+3])
				if pathDay, ok := strings.CutSuffix(file, ".md"); ok && isStrictChatDay(pathDay) {
					if day == "" {
						day = pathDay
					}
					if section == "" {
						section = "messages"
					}
					break
				}
			}
			if section == "" && i+2 < len(parts) {
				section = kbGetFileSections[stripLineAnchor(parts[len(parts)-1])]
			}
			break
		}
	}
	if kind == "" {
		return "", "", "", "", errKBGetKind
	}
	return kind, ref, section, day, nil
}

// stripLineAnchor removes a trailing line anchor such as ":42", ":42-50", "#L42" or "#L42-L50" from a file name.
func stripLineAnchor(name string) string {
	if base, anchor, ok := strings.Cut(name, "#"); ok && isHashLineAnchor(anchor) {
		return base
	}
	if idx := strings.LastIndexByte(name, ':'); idx > 0 && isColonLineAnchor(name[idx+1:]) {
		return name[:idx]
	}
	return name
}

func isColonLineAnchor(s string) bool {
	if a, b, ok := strings.Cut(s, "-"); ok {
		return isAllDigits(a) && isAllDigits(b)
	}
	return isAllDigits(s)
}

func isHashLineAnchor(s string) bool {
	if a, b, ok := strings.Cut(s, "-"); ok {
		return isLineNumToken(a) && isLineNumToken(b)
	}
	return isLineNumToken(s)
}

func isLineNumToken(s string) bool {
	if len(s) < 2 || (s[0] != 'L' && s[0] != 'l') {
		return false
	}
	return isAllDigits(s[1:])
}

func isAllDigits(s string) bool {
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

func isStrictChatDay(s string) bool {
	if len(s) != len("2006-01-02") {
		return false
	}
	t, err := time.Parse("2006-01-02", s)
	return err == nil && t.Format("2006-01-02") == s
}
