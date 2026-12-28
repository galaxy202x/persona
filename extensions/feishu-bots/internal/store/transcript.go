package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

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

	maxTranscriptSpeakerRunes = 256
	maxTranscriptIDRunes      = 256
	maxTranscriptMentions     = 64
	maxTranscriptMentionRunes = 128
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

func clipTranscriptRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if maxRunes == 1 {
		return string(r[:1])
	}
	return string(r[:maxRunes-1]) + "…"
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

// openMeetingsRoot opens the meetings directory through an os.Root anchored at
// the data directory, so directory replacement or symlink swaps cannot redirect
// transcript reads, writes or compaction outside the data directory.
func (s *Store) openMeetingsRoot(create bool) (*os.Root, error) {
	dataRoot, err := os.OpenRoot(filepath.Dir(s.path))
	if err != nil {
		return nil, err
	}
	defer dataRoot.Close()
	if fi, lerr := dataRoot.Lstat("meetings"); lerr == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return nil, fmt.Errorf("%w: meetings directory is not a regular directory", pluginkit.ErrPathEscape)
		}
	} else if errors.Is(lerr, fs.ErrNotExist) {
		if !create {
			return nil, fs.ErrNotExist
		}
		if err := dataRoot.Mkdir("meetings", 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if fi, lerr := dataRoot.Lstat("meetings"); lerr != nil {
			return nil, lerr
		} else if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return nil, fmt.Errorf("%w: meetings directory is not a regular directory", pluginkit.ErrPathEscape)
		}
	} else {
		return nil, lerr
	}
	return dataRoot.OpenRoot("meetings")
}

func (s *Store) transcriptPath(recordID string) (string, error) {
	safeID, err := ValidateMeetingRecordID(recordID)
	if err != nil {
		return "", err
	}
	meetings := s.meetingsDir()
	if fi, lerr := os.Lstat(meetings); lerr == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return "", fmt.Errorf("%w: meetings directory is not a regular directory", pluginkit.ErrPathEscape)
		}
	} else if !errors.Is(lerr, fs.ErrNotExist) {
		return "", wrapStorePathError("stat meetings directory", lerr)
	}
	// JoinUnder keeps the file below the meetings directory even if the stem
	// ever carries a separator, ".." segment, or an escaping symlink.
	full, err := pluginkit.JoinUnder(meetings, safeID+".jsonl")
	if err != nil {
		return "", fmt.Errorf("%w: unsafe transcript path", pluginkit.ErrPathEscape)
	}
	if fi, lerr := os.Lstat(full); lerr == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return "", fmt.Errorf("%w: transcript path is not a regular file", pluginkit.ErrPathEscape)
		}
	} else if !errors.Is(lerr, fs.ErrNotExist) {
		return "", wrapStorePathError("stat transcript", lerr)
	}
	return full, nil
}

// AppendMeetingTranscript appends one transcript entry to <dataDir>/meetings/<recordID>.jsonl
// using 0700 directory and 0600 file permissions. When the file exceeds either
// MaxTranscriptEntriesPerMeeting or MaxTranscriptBytesPerMeeting, the oldest entries are
// trimmed atomically so disk usage stays strictly bounded.
func (s *Store) AppendMeetingTranscript(recordID string, entry TranscriptEntry) error {
	entry.Speaker = clipTranscriptRunes(strings.TrimSpace(entry.Speaker), maxTranscriptSpeakerRunes)
	entry.SpeakerOpenID = clipTranscriptRunes(strings.TrimSpace(entry.SpeakerOpenID), maxTranscriptMentionRunes)
	entry.Text = strings.TrimSpace(entry.Text)
	entry.EventID = clipTranscriptRunes(strings.TrimSpace(entry.EventID), maxTranscriptIDRunes)
	if len(entry.Mentions) > 0 {
		cleaned := make([]TranscriptMention, 0, min(len(entry.Mentions), maxTranscriptMentions))
		for _, m := range entry.Mentions {
			if len(cleaned) >= maxTranscriptMentions {
				break
			}
			name := clipTranscriptRunes(strings.TrimSpace(m.Name), maxTranscriptMentionRunes)
			oid := clipTranscriptRunes(strings.TrimSpace(m.OpenID), maxTranscriptMentionRunes)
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
	if len(line) > maxTranscriptLineBytes && len(entry.Mentions) > 0 {
		entry.Mentions = nil
		line, err = json.Marshal(entry)
		if err != nil {
			return err
		}
		line = append(line, '\n')
	}

	s.transcriptMu.Lock()
	defer s.transcriptMu.Unlock()

	path, err := s.transcriptPath(recordID)
	if err != nil {
		return err
	}
	root, err := s.openMeetingsRoot(true)
	if err != nil {
		if errors.Is(err, pluginkit.ErrPathEscape) {
			return err
		}
		return wrapStorePathError("open meetings directory", err)
	}
	defer root.Close()
	name := filepath.Base(path)
	f, err := openAppendRegularInRoot(root, name)
	if err != nil {
		return wrapStorePathError("open transcript", err)
	}
	_, werr := f.Write(line)
	cerr := f.Close()
	if werr != nil {
		return wrapStorePathError("append transcript", werr)
	}
	if cerr != nil {
		return wrapStorePathError("close transcript", cerr)
	}
	return s.trackAndEnforceTranscriptBoundsLocked(root, name, path, int64(len(line)))
}

func (s *Store) trackAndEnforceTranscriptBoundsLocked(root *os.Root, name, path string, appendedBytes int64) error {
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
		st, err := root.Lstat(name)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return wrapStorePathError("stat transcript", err)
		}
		if !isRegularFileInfo(st) {
			return wrapStorePathError("stat transcript", notRegularPathError(name))
		}
		if st.Size() == appendedBytes {
			stats = transcriptFileStats{lines: 1, bytes: appendedBytes}
		} else {
			// Initialize counter once from disk on first append after restart.
			rawLines, rerr := readRawJSONLLinesInRoot(root, name, maxTranscriptLineBytes, int64(maxBytes+maxBytes/10+maxTranscriptLineBytes))
			if rerr != nil {
				return wrapStorePathError("read transcript", rerr)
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

	rawLines, err := readRawJSONLLinesInRoot(root, name, maxTranscriptLineBytes, int64(maxBytes+maxBytes/10+maxTranscriptLineBytes))
	if err != nil {
		return wrapStorePathError("read transcript", err)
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

	f, tmpName, err := openRootTempFile(root, name+".tmp", os.O_WRONLY, 0o600)
	if err != nil {
		return wrapStorePathError("create transcript temp", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmpName)
		}
	}()
	bw := bufio.NewWriter(f)
	for _, l := range kept {
		if _, err := bw.Write(l); err != nil {
			_ = f.Close()
			return wrapStorePathError("write transcript temp", err)
		}
		if err := bw.WriteByte('\n'); err != nil {
			_ = f.Close()
			return wrapStorePathError("write transcript temp", err)
		}
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return wrapStorePathError("write transcript temp", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return wrapStorePathError("sync transcript temp", err)
	}
	if err := f.Close(); err != nil {
		return wrapStorePathError("close transcript temp", err)
	}
	if err := root.Rename(tmpName, name); err != nil {
		return wrapStorePathError("replace transcript", err)
	}
	cleanup = false
	syncDirectory(s.meetingsDir())
	s.transcriptStats[path] = transcriptFileStats{lines: len(kept), bytes: keptBytes}
	return nil
}

func readBoundedJSONLLines(r io.Reader, maxLineBytes int, maxTotalBytes int64) ([][]byte, error) {
	br := bufio.NewReaderSize(r, maxLineBytes+1)
	var lines [][]byte
	var total int64
	for {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			return nil, fmt.Errorf("transcript line exceeds %d bytes", maxLineBytes)
		}
		total += int64(len(line))
		if maxTotalBytes > 0 && total > maxTotalBytes {
			return nil, fmt.Errorf("transcript file exceeds %d bytes", maxTotalBytes)
		}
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

func readRawJSONLLinesInRoot(root *os.Root, name string, maxLineBytes int, maxTotalBytes int64) ([][]byte, error) {
	f, err := openRegularInRoot(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readBoundedJSONLLines(f, maxLineBytes, maxTotalBytes)
}

// ReadMeetingTranscript loads persisted transcript entries for recordID with optional
// pagination (Offset/Limit) or tail slicing (Tail=true returns the latest Limit entries).
// Missing transcript files return an empty page with no error.
func (s *Store) ReadMeetingTranscript(recordID string, q TranscriptQuery) (TranscriptPage, error) {
	path, err := s.transcriptPath(recordID)
	if err != nil {
		return TranscriptPage{}, err
	}

	root, err := s.openMeetingsRoot(false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return TranscriptPage{}, nil
		}
		if errors.Is(err, pluginkit.ErrPathEscape) {
			return TranscriptPage{}, err
		}
		return TranscriptPage{}, wrapStorePathError("open meetings directory", err)
	}
	defer root.Close()
	s.transcriptMu.Lock()
	all, err := s.readTranscriptFileLocked(root, filepath.Base(path))
	s.transcriptMu.Unlock()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return TranscriptPage{}, nil
		}
		return TranscriptPage{}, wrapStorePathError("read transcript", err)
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
	s.transcriptMu.Lock()
	defer s.transcriptMu.Unlock()
	path, err := s.transcriptPath(recordID)
	if err != nil {
		return err
	}
	root, err := s.openMeetingsRoot(false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			delete(s.transcriptStats, path)
			return nil
		}
		if errors.Is(err, pluginkit.ErrPathEscape) {
			return err
		}
		return wrapStorePathError("open meetings directory", err)
	}
	defer root.Close()
	delete(s.transcriptStats, path)
	if err := root.Remove(filepath.Base(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return wrapStorePathError("delete transcript", err)
	}
	return nil
}

func (s *Store) readTranscriptFileLocked(root *os.Root, name string) ([]TranscriptEntry, error) {
	f, err := openRegularInRoot(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	maxBytes := s.maxTranscriptBytes
	if maxBytes <= 0 {
		maxBytes = MaxTranscriptBytesPerMeeting
	}
	rawLines, err := readBoundedJSONLLines(f, maxTranscriptLineBytes, int64(maxBytes+maxBytes/10+maxTranscriptLineBytes))
	if err != nil {
		return nil, err
	}
	entries := make([]TranscriptEntry, 0, len(rawLines))
	for _, line := range rawLines {
		var e TranscriptEntry
		if jerr := json.Unmarshal(line, &e); jerr == nil && strings.TrimSpace(e.Text) != "" {
			entries = append(entries, e)
		}
	}
	return entries, nil
}
