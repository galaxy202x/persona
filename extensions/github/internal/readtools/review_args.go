package readtools

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	ReviewChangesTool    = "github_review_changes"
	reviewPageSize       = 100
	maxReviewPages       = 5
	compareFileLimit     = 300
	filesPerAnswer       = 30
	maxPathBytes         = 1024
	maxReviewAnswerBytes = 32 << 10
)

var (
	errReviewArgs    = errors.New("invalid review comparison arguments")
	errReviewPin     = errors.New("the review or pull request changed; request a new comparison")
	errReviewChanged = errors.New("the account, pull request or submitted review changed during comparison")
	errReviewData    = errors.New("GitHub returned inconsistent review comparison data")
	errReviewRead    = errors.New("GitHub could not verify the review comparison")
)

// Review and head are guards, never caller-supplied comparison endpoints.
// An offset has meaning only in the file list that supplied it.
type reviewQuery struct {
	repo     string
	number   int
	reviewID int64
	head     string
	offset   int
	path     string
}

func parseReviewQuery(raw json.RawMessage, validRepo func(string) bool) (reviewQuery, error) {
	if len(raw) == 0 || len(raw) > 8192 || !utf8.Valid(raw) {
		return reviewQuery{}, errReviewArgs
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, err := d.Token(); err != nil || first != json.Delim('{') {
		return reviewQuery{}, errReviewArgs
	}
	var q reviewQuery
	fields := map[string]any{
		"repo": &q.repo, "number": &q.number, "review_id": &q.reviewID,
		"head": &q.head, "path": &q.path, "offset": &q.offset,
	}
	present := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] == nil || present[key] {
			return reviewQuery{}, errReviewArgs
		}
		present[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) || json.Unmarshal(value, fields[key]) != nil {
			return reviewQuery{}, errReviewArgs
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return reviewQuery{}, errReviewArgs
	}
	if _, err := d.Token(); err != io.EOF {
		return reviewQuery{}, errReviewArgs
	}
	switch {
	case !validRepo(q.repo) || len(q.repo) > 256 || q.number <= 0 || q.number > 2147483647:
	case present["head"] != present["review_id"]:
	case present["head"] && (!fullCommit(q.head) || q.reviewID <= 0):
	case present["path"] && (!safeFileName(q.path) || present["offset"]):
	case present["offset"] && (q.offset < 0 || q.offset >= compareFileLimit):
	case (present["path"] || q.offset > 0) && !present["head"]:
	default:
		return q, nil
	}
	return reviewQuery{}, errReviewArgs
}

func fullCommit(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// File names are compared locally and never interpolated into a URL. Refuse
// control or bidi overrides before they can visually relabel another file.
func safeFileName(name string) bool {
	if name == "" || len(name) > maxPathBytes || !utf8.ValidString(name) {
		return false
	}
	if strings.IndexFunc(name, func(r rune) bool { return r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}
