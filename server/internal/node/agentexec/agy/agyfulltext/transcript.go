package agytext

import (
	"net/url"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/filelinks"
)

var (
	fenceRe    = lazyre.New(`^((?:[ \t]*>[ \t]?)*)[ \t]*(?:(?:[-*+]|\d{1,9}[.)])[ \t]+)?[ \t]*(` + "`{3,}" + `|~{3,})(.*)$`)
	listItemRe = lazyre.New(`^(?:[ \t]*>)*[ \t]*(?:[-*+]|\d{1,9}[.)])[ \t]`)
	quotePreRe = lazyre.New(`^(?:[ \t]*>[ \t]?)+`)
)

const swarmHint = "Run /swarm board (default shortcut alt+s) to open the live board."

func isSwarmHintLine(line string) bool {
	s := strings.TrimLeft(line, " \t")
	s = strings.TrimSuffix(s, "\r")
	s = strings.TrimRight(s, " \t")
	return s == swarmHint
}

// AssistantText normalizes local file links and strips leaked standalone Swarm TUI hints
// outside code while preserving fences, lists and indented code.
func AssistantText(raw string) string {
	hasFile := filelinks.ContainsFileScheme(raw)
	hasHint := strings.Contains(raw, swarmHint)
	if !hasFile && !hasHint {
		return raw
	}
	lines := strings.Split(raw, "\n")
	var fenceCh byte
	fenceLen := 0
	blank, inList, inIndented := true, false, false
	removedHere, hasGap := false, false
	gap := ""
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		indented := strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t")
		if fenceLen > 0 {
			out = append(out, line)
			rest := strings.TrimSpace(quotePreRe.ReplaceAllString(line, ""))
			if len(rest) >= fenceLen && rest[0] == fenceCh && strings.Trim(rest, string(fenceCh)) == "" {
				fenceLen = 0
			}
			blank = false
			continue
		}
		if inIndented && trimmed != "" && !indented {
			inIndented = false
		}
		if !inIndented && isSwarmHintLine(line) {
			for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
				prev := out[len(out)-1]
				out = out[:len(out)-1]
				if !hasGap {
					hasGap = true
					if strings.HasSuffix(prev, "\r") {
						gap = "\r"
					} else {
						gap = ""
					}
				}
			}
			if len(out) == 0 {
				hasGap = false
				gap = ""
			}
			removedHere = true
			continue
		}
		if removedHere {
			if trimmed == "" {
				if len(out) > 0 && !hasGap {
					hasGap = true
					if strings.HasSuffix(line, "\r") {
						gap = "\r"
					} else {
						gap = ""
					}
				}
				continue
			}
			if len(out) > 0 && hasGap {
				out = append(out, gap)
			}
			blank = len(out) == 0 || hasGap
			removedHere = false
			hasGap = false
			gap = ""
		}
		if inIndented {
			out = append(out, line)
			continue
		}
		if trimmed != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			inList = listItemRe.MatchString(line) || (inList && !blank)
		}
		if open := fenceRe.FindStringSubmatch(line); open != nil && !(open[2][0] == '`' && strings.ContainsRune(open[3], '`')) {
			fenceCh, fenceLen = open[2][0], len(open[2])
			out = append(out, line)
			blank = false
			continue
		}
		if blank && !inList && trimmed != "" && indented {
			inIndented = true
			out = append(out, line)
			continue
		}
		blank = trimmed == ""
		if hasFile {
			out = append(out, filelinks.RewriteFileLinksLine(line))
		} else {
			out = append(out, line)
		}
	}
	if removedHere && len(out) > 0 && strings.HasSuffix(out[len(out)-1], "\r") {
		out[len(out)-1] = strings.TrimSuffix(out[len(out)-1], "\r")
	}
	return strings.Join(out, "\n")
}

// ImagePath returns the local path for an Antigravity media reference, or "" when it is not a safe local path.
func ImagePath(ref string) string {
	name := ref
	if strings.HasPrefix(strings.ToLower(ref), "file://") {
		parsed, err := url.Parse(ref)
		if err != nil || parsed.User != nil || (parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost")) ||
			strings.ContainsAny(ref, "?#\\") || strings.Contains(strings.ToLower(parsed.EscapedPath()), "%2f") {
			return ""
		}
		name = parsed.Path
		if runtime.GOOS == "windows" {
			if strings.Contains(strings.ToLower(parsed.EscapedPath()), "%5c") {
				return ""
			}
			name = strings.TrimPrefix(name, "/")
		}
		if !filepath.IsAbs(name) {
			return ""
		}
	}
	name = filepath.FromSlash(name)
	if name == "" || strings.ContainsRune(name, 0) || strings.HasPrefix(filepath.ToSlash(name), "//") || strings.HasPrefix(name, `\\`) ||
		(!filepath.IsAbs(name) && !filepath.IsLocal(name)) {
		return ""
	}
	if runtime.GOOS == "windows" {
		if volume := filepath.VolumeName(name); volume != "" && !filepath.IsLocal(strings.TrimLeft(name[len(volume):], `\`)) {
			return ""
		}
	} else if first, _, _ := strings.Cut(name, "/"); strings.ContainsRune(first, ':') {
		if parsed, err := url.Parse(first); err == nil && parsed.Scheme != "" {
			return ""
		}
	}
	return filepath.Clean(name)
}

// AttachedImagePaths returns the safe local paths listed in a prompt's attached images block.
func AttachedImagePaths(text string) map[string]bool {
	var paths map[string]bool
	for {
		_, rest, open := strings.Cut(text, "<attached_images>")
		block, tail, closed := strings.Cut(rest, "</attached_images>")
		if !open || !closed {
			return paths
		}
		for line := range strings.SplitSeq(block, "\n") {
			if path := ImagePath(strings.TrimSpace(line)); path != "" {
				if paths == nil {
					paths = make(map[string]bool)
				}
				paths[path] = true
			}
		}
		text = tail
	}
}
