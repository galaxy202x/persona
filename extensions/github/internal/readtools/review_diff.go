package readtools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

type reviewOutcome string

const (
	noSubmission          reviewOutcome = "no_submitted_review"
	historyLimited        reviewOutcome = "incomplete_review_history"
	sameHead              reviewOutcome = "unchanged"
	forwardChanges        reviewOutcome = "changes"
	rewrittenHistory      reviewOutcome = "rewritten_history"
	comparisonUnavailable reviewOutcome = "comparison_unavailable"
)

type reviewResult struct {
	ID             string            `json:"id"`
	Repo           string            `json:"repo"`
	Number         int               `json:"number"`
	Head           string            `json:"head"`
	Outcome        reviewOutcome     `json:"outcome"`
	Scanned        int               `json:"reviews_scanned"`
	ReviewCoverage bool              `json:"reviews_complete"`
	Review         *reviewAnchor     `json:"review,omitempty"`
	Comparison     *reviewComparison `json:"comparison,omitempty"`
}

type reviewComparison struct {
	Relation string       `json:"relation"`
	Common   string       `json:"merge_base"`
	Ahead    int          `json:"ahead"`
	Behind   int          `json:"behind"`
	Changes  *reviewFiles `json:"changes,omitempty"`
}

// The counts cover the set returned by GitHub, including rows outside
// this answer's offset. At the REST ceiling they are lower bounds.
type reviewFiles struct {
	Complete  bool         `json:"complete"`
	Observed  int          `json:"observed_files"`
	Additions int64        `json:"observed_additions"`
	Deletions int64        `json:"observed_deletions"`
	Offset    int          `json:"offset"`
	Next      int          `json:"next_offset,omitempty"`
	Selection string       `json:"selection"`
	Files     []reviewFile `json:"files"`
}

type reviewFile struct {
	Path       string `json:"path"`
	Previous   string `json:"previous_path,omitempty"`
	Status     string `json:"status"`
	Additions  int    `json:"additions"`
	Deletions  int    `json:"deletions"`
	PatchState string `json:"patch_state,omitempty"`
	Patch      string `json:"patch,omitempty"`
}

func (r reviewResult) data() any { return r }

// Use the same JSON for both consumers. In particular a newline or quote
// in repository content cannot add a field to the comparison envelope.
func (r reviewResult) text() string {
	encoded, _ := json.Marshal(r)
	return string(encoded)
}

type comparisonWire struct {
	Status string           `json:"status"`
	Base   reviewCommit     `json:"base_commit"`
	Common reviewCommit     `json:"merge_base_commit"`
	Ahead  *int             `json:"ahead_by"`
	Behind *int             `json:"behind_by"`
	Files  []reviewFileWire `json:"files"`
}

type reviewFileWire struct {
	Name      string `json:"filename"`
	Previous  string `json:"previous_filename"`
	Status    string `json:"status"`
	Additions *int   `json:"additions"`
	Deletions *int   `json:"deletions"`
	Patch     string `json:"patch"`
}

func (c Request) compareReview(ctx context.Context, q reviewQuery, r *reviewResult) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// GitHub includes the changed files on page one regardless of the
	// commit page size. Avoid pulling the full commit messages.
	path := fmt.Sprintf("/repos/%s/compare/%s...%s?per_page=1&page=1", q.repo, r.Review.Commit, r.Head)
	var result comparisonWire
	code, _, err := c(ctx, http.MethodGet, path, nil, &result)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if code == http.StatusNotFound || code == http.StatusUnprocessableEntity {
		r.Outcome = comparisonUnavailable
		return nil
	}
	if err != nil || code != http.StatusOK {
		return errReviewRead
	}
	return result.project(q, r)
}

func (cmp comparisonWire) project(q reviewQuery, r *reviewResult) error {
	if cmp.Base.SHA != r.Review.Commit || !fullCommit(cmp.Common.SHA) || cmp.Ahead == nil || cmp.Behind == nil ||
		*cmp.Ahead < 0 || *cmp.Behind < 0 {
		return errReviewData
	}
	relation := reviewComparison{Relation: cmp.Status, Common: cmp.Common.SHA, Ahead: *cmp.Ahead, Behind: *cmp.Behind}
	// The three-dot API compares against the common ancestor. Only a
	// forward comparison shows the delta from the owner's reviewed tree.
	switch cmp.Status {
	case "ahead":
		if relation.Common != cmp.Base.SHA || relation.Ahead == 0 || relation.Behind != 0 {
			return errReviewData
		}
		files, err := projectReviewFiles(q, cmp.Files)
		if err != nil {
			return err
		}
		relation.Changes = &files
		r.Outcome = forwardChanges
	case "behind":
		if relation.Common != r.Head || relation.Ahead != 0 || relation.Behind == 0 {
			return errReviewData
		}
		r.Outcome = rewrittenHistory
	case "diverged":
		if relation.Common == r.Head || relation.Common == cmp.Base.SHA || relation.Ahead == 0 || relation.Behind == 0 {
			return errReviewData
		}
		r.Outcome = rewrittenHistory
	default:
		// Equal IDs returned earlier without a compare call.
		return errReviewData
	}
	r.Comparison = &relation
	return nil
}

func (f reviewFileWire) file() (reviewFile, error) {
	if !safeFileName(f.Name) || f.Additions == nil || f.Deletions == nil || *f.Additions < 0 || *f.Deletions < 0 ||
		*f.Additions > 2147483647 || *f.Deletions > 2147483647 {
		return reviewFile{}, errReviewData
	}
	switch f.Status {
	case "renamed", "copied":
		if !safeFileName(f.Previous) || f.Previous == f.Name {
			return reviewFile{}, errReviewData
		}
	case "added", "removed", "modified", "changed", "unchanged":
		if f.Previous != "" {
			return reviewFile{}, errReviewData
		}
	default:
		return reviewFile{}, errReviewData
	}
	return reviewFile{Path: f.Name, Previous: f.Previous, Status: f.Status, Additions: *f.Additions, Deletions: *f.Deletions}, nil
}

// Reserve space for the typed envelope, account-independent identifiers,
// pagination and counts. Budget by JSON bytes because control characters,
// quotes and HTML delimiters can expand when encoded.
const reviewContentBytes = maxReviewAnswerBytes - 4096

func (f *reviewFile) withPatch(patch string) {
	if patch == "" {
		f.PatchState = "unavailable"
		return
	}
	f.PatchState = "provided"
	f.Patch = patch
	if len(patch) > PatchCap {
		f.trimPatch(PatchCap)
	}
	// Reduce the prefix only when escaping would overflow the answer.
	for {
		b, _ := json.Marshal(f)
		if len(b) <= reviewContentBytes {
			return
		}
		f.trimPatch(len(f.Patch) * 3 / 4)
	}
}

func (f *reviewFile) trimPatch(n int) {
	f.PatchState = "truncated"
	for n > 0 && !utf8.RuneStart(f.Patch[n]) {
		n--
	}
	f.Patch = f.Patch[:n]
}

func projectReviewFiles(q reviewQuery, items []reviewFileWire) (reviewFiles, error) {
	if items == nil || len(items) > compareFileLimit {
		return reviewFiles{}, errReviewData
	}
	if q.offset > 0 && q.offset >= len(items) {
		return reviewFiles{}, errReviewArgs
	}
	out := reviewFiles{Complete: len(items) < compareFileLimit, Observed: len(items), Offset: q.offset, Files: []reviewFile{}}
	files := make([]reviewFile, 0, len(items))
	seen := map[string]bool{}
	selected := -1
	for i, item := range items {
		file, err := item.file()
		if err != nil || seen[file.Path] {
			return reviewFiles{}, errReviewData
		}
		seen[file.Path] = true
		out.Additions += int64(file.Additions)
		out.Deletions += int64(file.Deletions)
		files = append(files, file)
		if q.path != "" && (file.Path == q.path || file.Previous == q.path) {
			if selected != -1 {
				selected = -2
			} else {
				selected = i
			}
		}
	}
	if q.path != "" {
		switch selected {
		case -2:
			out.Selection = "ambiguous_path"
		case -1:
			out.Selection = "absent"
			if !out.Complete {
				out.Selection = "not_in_returned_files"
			}
		default:
			out.Selection = "path"
			file := files[selected]
			file.withPatch(items[selected].Patch)
			out.Files = append(out.Files, file)
		}
		return out, nil
	}
	out.Selection = "list"
	slices.SortFunc(files, func(a, b reviewFile) int { return strings.Compare(a.Path, b.Path) })
	bytesLeft := reviewContentBytes
	for i := q.offset; i < len(files); i++ {
		raw, _ := json.Marshal(files[i])
		if len(out.Files) == filesPerAnswer || len(raw)+1 > bytesLeft {
			out.Next = i
			break
		}
		out.Files = append(out.Files, files[i])
		bytesLeft -= len(raw) + 1
	}
	return out, nil
}
