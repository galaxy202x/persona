package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	// MaxTranscriptEntriesPerMeeting caps persisted JSONL transcript lines per meeting
	// to protect disk space during unusually long or noisy meetings.
	MaxTranscriptEntriesPerMeeting = 10000

	// MaxTranscriptBytesPerMeeting caps persisted JSONL bytes per meeting (~8 MiB).
	MaxTranscriptBytesPerMeeting = 8 * 1024 * 1024

	// maxTranscriptLineBytes caps a single JSONL line during scan (256 KiB).
	maxTranscriptLineBytes = 256 * 1024
)

type transcriptFileStats struct {
	lines int
	bytes int64
}

var validMeetingRecordID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// TranscriptMention persists an explicit @mention (name -> open_id) observed in an
// in-meeting chat message so participant mappings survive process restarts.
type TranscriptMention struct {
	Name   string `json:"name,omitempty"`
	OpenID string `json:"open_id,omitempty"`
}

// TranscriptEntry is a single persisted speech caption or in-meeting chat line.
type TranscriptEntry struct {
	Speaker       string              `json:"speaker,omitempty"`
	SpeakerOpenID string              `json:"speaker_open_id,omitempty"`
	Mentions      []TranscriptMention `json:"mentions,omitempty"`
	Text          string              `json:"text"`
	IsChat        bool                `json:"is_chat,omitempty"`
	At            time.Time           `json:"at"`
	EventID       string              `json:"event_id,omitempty"`
}

// TranscriptQuery configures paginated or tail reading of a meeting transcript.
type TranscriptQuery struct {
	Limit  int
	Offset int
	Tail   bool
}

// TranscriptPage is the result of reading persisted transcript entries.
type TranscriptPage struct {
	Total     int
	Entries   []TranscriptEntry
	Truncated bool
}

// ValidateMeetingRecordID ensures recordID is a safe filename stem with no path traversal.
func ValidateMeetingRecordID(recordID string) (string, error) {
	id := strings.TrimSpace(recordID)
	if id == "" || !validMeetingRecordID.MatchString(id) {
		return "", fmt.Errorf("store: invalid meeting record_id %q", recordID)
	}
	return id, nil
}

func (s *Store) meetingsDir() string {
	return filepath.Join(filepath.Dir(s.path), "meetings")
}

func (s *Store) transcriptPath(recordID string) (string, error) {
	safeID, err := ValidateMeetingRecordID(recordID)
	if err != nil {
		return "", err
	}
	// JoinUnder keeps the file below the meetings directory even if the stem
	// ever carries a separator, ".." segment, or an escaping symlink.
	full, err := pluginkit.JoinUnder(s.meetingsDir(), safeID+".jsonl")
	if err != nil {
		return "", fmt.Errorf("store: unsafe transcript path for %q: %w", recordID, err)
	}
	return full, nil
}

// AppendMeetingTranscript appends one transcript entry to <dataDir>/meetings/<recordID>.jsonl
// using 0700 directory and 0600 file permissions. When the file exceeds either
// MaxTranscriptEntriesPerMeeting or MaxTranscriptBytesPerMeeting, the oldest entries are
// trimmed atomically so disk usage stays strictly bounded.
func (s *Store) AppendMeetingTranscript(recordID string, entry TranscriptEntry) error {
	path, err := s.transcriptPath(recordID)
	if err != nil {
		return err
	}
	entry.Speaker = strings.TrimSpace(entry.Speaker)
	entry.SpeakerOpenID = strings.TrimSpace(entry.SpeakerOpenID)
	entry.Text = strings.TrimSpace(entry.Text)
	entry.EventID = strings.TrimSpace(entry.EventID)
	if len(entry.Mentions) > 0 {
		cleaned := make([]TranscriptMention, 0, len(entry.Mentions))
		for _, m := range entry.Mentions {
			name := strings.TrimSpace(m.Name)
			oid := strings.TrimSpace(m.OpenID)
			if name == "" || oid == "" {
				continue
			}
			cleaned = append(cleaned, TranscriptMention{Name: name, OpenID: oid})
		}
		entry.Mentions = cleaned
	}
	if entry.Text == "" {
		return nil
	}
	if entry.At.IsZero() {
		entry.At = time.Now().UTC()
	} else {
		entry.At = entry.At.UTC()
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if len(line) > maxTranscriptLineBytes {
		// Truncate excessively long text safely on rune boundary so one line never breaks scanning.
		runes := []rune(entry.Text)
		if len(runes) > 16000 {
			entry.Text = string(runes[:16000]) + "…"
		}
		line, err = json.Marshal(entry)
		if err != nil {
			return err
		}
		line = append(line, '\n')
	}

	s.transcriptMu.Lock()
	defer s.transcriptMu.Unlock()

	if err := os.MkdirAll(s.meetingsDir(), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(line)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
	}
	return s.trackAndEnforceTranscriptBoundsLocked(path, int64(len(line)))
}

func (s *Store) trackAndEnforceTranscriptBoundsLocked(path string, appendedBytes int64) error {
	maxLines := s.maxTranscriptLines
	if maxLines <= 0 {
		maxLines = MaxTranscriptEntriesPerMeeting
	}
	maxBytes := s.maxTranscriptBytes
	if maxBytes <= 0 {
		maxBytes = MaxTranscriptBytesPerMeeting
	}
	if s.transcriptStats == nil {
		s.transcriptStats = map[string]transcriptFileStats{}
	}

	stats, ok := s.transcriptStats[path]
	if !ok {
		st, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if st.Size() == appendedBytes {
			stats = transcriptFileStats{lines: 1, bytes: appendedBytes}
		} else {
			// Initialize counter once from disk on first append after restart.
			rawLines, rerr := readRawJSONLLines(path)
			if rerr != nil {
				return rerr
			}
			var total int64
			for _, l := range rawLines {
				total += int64(len(l) + 1)
			}
			stats = transcriptFileStats{lines: len(rawLines), bytes: total}
		}
		s.transcriptStats[path] = stats
	} else {
		stats.lines++
		stats.bytes += appendedBytes
		s.transcriptStats[path] = stats
	}

	// Amortize compaction: only rewrite when slack past the cap is exceeded, and trim
	// down to targetLines / targetBytes (strictly <= cap, with ~10% headroom for large caps)
	// so steady-state appends are O(1) rather than quadratic full-file rewrites.
	lineSlack := maxLines / 10
	byteSlack := maxBytes / 10
	if stats.lines <= maxLines+lineSlack && stats.bytes <= int64(maxBytes+byteSlack) {
		return nil
	}

	rawLines, err := readRawJSONLLines(path)
	if err != nil {
		return err
	}
	totalBytes := int64(0)
	for _, l := range rawLines {
		totalBytes += int64(len(l) + 1)
	}
	if len(rawLines) <= maxLines && totalBytes <= int64(maxBytes) {
		s.transcriptStats[path] = transcriptFileStats{lines: len(rawLines), bytes: totalBytes}
		return nil
	}

	targetLines := maxLines
	if lineSlack > 0 && maxLines-lineSlack >= 1 {
		targetLines = maxLines - lineSlack
	}
	targetBytes := int64(maxBytes)
	if byteSlack > 0 && maxBytes-byteSlack >= 1024 {
		targetBytes = int64(maxBytes - byteSlack)
	}

	// Trim from the oldest end until both line count and byte budget fit.
	start := 0
	if len(rawLines) > targetLines {
		start = len(rawLines) - targetLines
	}
	kept := rawLines[start:]
	var keptBytes int64
	for _, l := range kept {
		keptBytes += int64(len(l) + 1)
	}
	for len(kept) > 1 && keptBytes > targetBytes {
		keptBytes -= int64(len(kept[0]) + 1)
		kept = kept[1:]
	}

	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(f)
	for _, l := range kept {
		if _, err := bw.Write(l); err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	s.transcriptStats[path] = transcriptFileStats{lines: len(kept), bytes: keptBytes}
	return nil
}

func readRawJSONLLines(path string) ([][]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var lines [][]byte
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			lines = append(lines, []byte(trimmed))
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}
	return lines, nil
}

// ReadMeetingTranscript loads persisted transcript entries for recordID with optional
// pagination (Offset/Limit) or tail slicing (Tail=true returns the latest Limit entries).
// Missing transcript files return an empty page with no error.
func (s *Store) ReadMeetingTranscript(recordID string, q TranscriptQuery) (TranscriptPage, error) {
	path, err := s.transcriptPath(recordID)
	if err != nil {
		return TranscriptPage{}, err
	}

	s.transcriptMu.Lock()
	all, err := readTranscriptFileLocked(path)
	s.transcriptMu.Unlock()
	if err != nil {
		if os.IsNotExist(err) {
			return TranscriptPage{}, nil
		}
		return TranscriptPage{}, err
	}

	total := len(all)
	if total == 0 {
		return TranscriptPage{Total: 0}, nil
	}

	limit := q.Limit
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}

	var start, end int
	if q.Tail {
		if limit <= 0 || limit >= total {
			start = 0
			end = total
		} else {
			start = total - limit
			end = total
		}
	} else {
		if offset >= total {
			return TranscriptPage{
				Total:     total,
				Entries:   nil,
				Truncated: total > 0,
			}, nil
		}
		start = offset
		if limit <= 0 || start+limit > total {
			end = total
		} else {
			end = start + limit
		}
	}

	sliced := append([]TranscriptEntry(nil), all[start:end]...)
	truncated := start > 0 || end < total
	return TranscriptPage{
		Total:     total,
		Entries:   sliced,
		Truncated: truncated,
	}, nil
}

// LoadAllMeetingTranscript loads all persisted entries for recordID in chronological order.
func (s *Store) LoadAllMeetingTranscript(recordID string) ([]TranscriptEntry, error) {
	page, err := s.ReadMeetingTranscript(recordID, TranscriptQuery{})
	if err != nil {
		return nil, err
	}
	return page.Entries, nil
}

// DeleteMeetingTranscript removes the transcript file for recordID if present.
func (s *Store) DeleteMeetingTranscript(recordID string) error {
	path, err := s.transcriptPath(recordID)
	if err != nil {
		return err
	}
	s.transcriptMu.Lock()
	defer s.transcriptMu.Unlock()
	delete(s.transcriptStats, path)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func readTranscriptFileLocked(path string) ([]TranscriptEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var entries []TranscriptEntry
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			var e TranscriptEntry
			if jerr := json.Unmarshal([]byte(trimmed), &e); jerr == nil && strings.TrimSpace(e.Text) != "" {
				entries = append(entries, e)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}
	return entries, nil
}
