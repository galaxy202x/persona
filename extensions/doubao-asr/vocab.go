package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// vocabEntry is one parsed glossary rule. Input is the normalized recognition
// form, Output the canonical spelling.
type vocabEntry struct {
	input  string // normalized key (lowercased, punctuation/space folded)
	output string // replacement spelling, preserved as authored
	learn  bool   // from vocabulary.json: wins over static config on conflict
}

// Vocabulary applies local post-processing to ASR text. The Doubao endpoint
// ignores hot-word fields, so correction happens only here. Apply is a pure
// single-pass rewrite of the full cumulative text, which keeps interim
// captions deterministic and free of back-and-forth jumps.
type Vocabulary struct {
	mu      sync.RWMutex
	entries map[string]vocabEntry
	pattern *regexp.Regexp
}

type learnedFile struct {
	Version int           `json:"version"`
	Entries []learnedItem `json:"entries"`
}

type learnedItem struct {
	Input     string `json:"input"`
	Output    string `json:"output"`
	Count     int    `json:"count"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

const (
	vocabFileName = "vocabulary.json"
	vocabVersion  = 1
	maxLearnInput = 500
	maxLearnOut   = 500
	maxLearned    = 2000
)

// LoadVocabulary merges static configuration lines with the learned file.
// Static rules are added first; learned rules override same-key conflicts.
// A missing or unreadable learned file yields a static-only vocabulary; a
// corrupt file is reported to the caller so transcription can still proceed.
func LoadVocabulary(dataDir string, staticLines []string) (*Vocabulary, error) {
	v := NewVocabulary(nil)
	for _, line := range staticLines {
		if e, ok := parseVocabLine(line); ok {
			v.add(e)
		}
	}
	if dataDir == "" {
		v.rebuild()
		return v, nil
	}
	data, err := os.ReadFile(filepath.Join(dataDir, vocabFileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			v.rebuild()
			return v, nil
		}
		return v, err
	}
	var f learnedFile
	if err := json.Unmarshal(data, &f); err != nil {
		return v, fmt.Errorf("解析 %s: %w", vocabFileName, err)
	}
	for _, item := range f.Entries {
		input := normalizeVocabKey(item.Input)
		output := strings.TrimSpace(item.Output)
		if input == "" || output == "" {
			continue
		}
		v.add(vocabEntry{input: input, output: output, learn: true})
	}
	v.rebuild()
	return v, nil
}

func NewVocabulary(entries []vocabEntry) *Vocabulary {
	v := &Vocabulary{entries: make(map[string]vocabEntry)}
	for _, e := range entries {
		v.add(e)
	}
	v.rebuild()
	return v
}

func (v *Vocabulary) add(e vocabEntry) {
	if e.input == "" || e.output == "" {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	old, exists := v.entries[e.input]
	if exists && old.learn && !e.learn {
		// Learned entries always win over static configuration.
		return
	}
	v.entries[e.input] = e
}

// withGlossary returns a fresh vocabulary that adds job-scoped glossary lines
// on top of the current base (learned and static entries already present).
// Glossary rules are non-learned, so existing learned entries keep winning and
// same-key static rules are overridden. The receiver is never modified, which
// keeps concurrent jobs isolated.
func (v *Vocabulary) withGlossary(lines []string) *Vocabulary {
	base := map[string]vocabEntry{}
	if v != nil {
		v.mu.RLock()
		for k, e := range v.entries {
			base[k] = e
		}
		v.mu.RUnlock()
	}
	merged := &Vocabulary{entries: base}
	for _, line := range lines {
		if e, ok := parseVocabLine(line); ok {
			merged.add(e)
		}
	}
	merged.rebuild()
	return merged
}

// parseVocabLine accepts:
//
//	# comment / blank lines
//	canonical target only      -> whole-token match, target spelling
//	recognized=>canonical      -> exact mapping (=> or = separator)
//
// A lone "->" or an "=" that is part of normal prose is only treated as a
// separator when the line contains "=>" or "="; "->" is not a separator.
func parseVocabLine(line string) (vocabEntry, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return vocabEntry{}, false
	}
	input, output := line, ""
	hasSeparator := false
	if idx := strings.Index(line, "=>"); idx >= 0 {
		hasSeparator = true
		input = strings.TrimSpace(line[:idx])
		output = strings.TrimSpace(line[idx+2:])
	} else if idx := strings.Index(line, "="); idx >= 0 {
		// A single "=" (but not "=>", handled above) is the legacy separator.
		hasSeparator = true
		input = strings.TrimSpace(line[:idx])
		output = strings.TrimSpace(line[idx+1:])
	}
	if hasSeparator {
		if input == "" || output == "" {
			return vocabEntry{}, false
		}
		input = normalizeVocabKey(input)
	} else {
		// Canonical-only entry: the recognized form is the normalized target.
		output = strings.TrimSpace(line)
		input = normalizeVocabKey(output)
	}
	if input == "" || output == "" {
		return vocabEntry{}, false
	}
	return vocabEntry{input: input, output: output}, true
}

// normalizeVocabKey lowercases and folds punctuation/whitespace runs into a
// single space. The result is the canonical lookup key, never displayed.
func normalizeVocabKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevSpace := true
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
			(r >= 0xAC00 && r <= 0xD7AF) {
			return true
		}
	}
	return false
}

// rebuild compiles one alternation ordered longest-first so the longest rule
// wins at a match position. Matching scans the original text once; replacement
// text is never re-scanned, which prevents rule chains and instability.
func (v *Vocabulary) rebuild() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.entries) == 0 {
		v.pattern = nil
		return
	}
	keys := make([]string, 0, len(v.entries))
	for k := range v.entries {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	alts := make([]string, 0, len(keys))
	for _, key := range keys {
		tokens := strings.Fields(key)
		if len(tokens) == 0 {
			continue
		}
		parts := make([]string, 0, len(tokens))
		for _, tok := range tokens {
			parts = append(parts, regexp.QuoteMeta(tok))
		}
		// Punctuation/whitespace between tokens is tolerated so "acme.billing_api"
		// and "acme billing api" share one rule. Require at least one separator
		// so concatenated words ("acme billing" vs "acmebilling") do not collapse.
		body := strings.Join(parts, `[\s\p{P}]+`)
		if !hasCJK(key) {
			// English/latin entries: word boundaries prevent app matching apple.
			body = `\b` + body + `\b`
		}
		alts = append(alts, body)
	}
	re, err := regexp.Compile(`(?i)(?:` + strings.Join(alts, "|") + `)`)
	if err != nil {
		// Keys are normalized word characters, so this cannot fail; keep the
		// vocabulary non-functional rather than panicking.
		v.pattern = nil
		return
	}
	v.pattern = re
}

// Apply rewrites a full transcript. It is safe to call on every cumulative
// interim frame because the input is re-evaluated from scratch each time.
func (v *Vocabulary) Apply(text string) string {
	if v == nil || text == "" {
		return text
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.pattern == nil {
		return text
	}
	return v.pattern.ReplaceAllStringFunc(text, func(match string) string {
		key := normalizeVocabKey(match)
		if e, ok := v.entries[key]; ok {
			return e.output
		}
		return match
	})
}

var vocabWriteMu sync.Mutex

// Learn upserts one learned rule into vocabulary.json. A repeated input keeps
// the newest output and increments its frequency count. Returns the total
// number of stored entries and whether an existing rule was updated.
func LearnVocabulary(dataDir, input, output string) (total int, updated bool, err error) {
	input = strings.TrimSpace(input)
	output = strings.TrimSpace(output)
	if input == "" || output == "" {
		return 0, false, errors.New("input 和 output 都不能为空")
	}
	if len([]rune(input)) > maxLearnInput || len([]rune(output)) > maxLearnOut {
		return 0, false, fmt.Errorf("input/output 长度不能超过 %d 字", maxLearnInput)
	}
	if dataDir == "" {
		return 0, false, errors.New("扩展数据目录未初始化")
	}
	vocabWriteMu.Lock()
	defer vocabWriteMu.Unlock()
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return 0, false, fmt.Errorf("创建数据目录: %w", err)
	}
	path := filepath.Join(dataDir, vocabFileName)

	var f learnedFile
	f.Version = vocabVersion
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &f); err != nil {
			return 0, false, fmt.Errorf("解析已有 %s 失败: %w", vocabFileName, err)
		}
	case errors.Is(err, os.ErrNotExist):
		// first entry
	default:
		return 0, false, fmt.Errorf("读取词表: %w", err)
	}

	key := normalizeVocabKey(input)
	now := time.Now().UTC().Format(time.RFC3339)
	found := false
	for i := range f.Entries {
		if normalizeVocabKey(f.Entries[i].Input) == key {
			f.Entries[i].Output = output
			f.Entries[i].Count++
			f.Entries[i].UpdatedAt = now
			found = true
			break
		}
	}
	if !found {
		if len(f.Entries) >= maxLearned {
			return 0, false, fmt.Errorf("学习词表最多 %d 条", maxLearned)
		}
		f.Entries = append(f.Entries, learnedItem{Input: input, Output: output, Count: 1, UpdatedAt: now})
	}
	if f.Version == 0 {
		f.Version = vocabVersion
	}

	encoded, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return 0, false, err
	}
	tmp, err := os.CreateTemp(dataDir, ".vocabulary-*.json")
	if err != nil {
		return 0, false, fmt.Errorf("创建词表临时文件: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(encoded); err != nil {
		tmp.Close()
		return 0, false, err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return 0, false, err
	}
	if err := tmp.Close(); err != nil {
		return 0, false, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return 0, false, fmt.Errorf("保存词表: %w", err)
	}
	return len(f.Entries), found, nil
}
