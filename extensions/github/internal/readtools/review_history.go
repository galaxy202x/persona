package readtools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Only the numeric account ID can identify the person who submitted a
// review. Names can change or be reused. Ignore review prose entirely.
type reviewAuthor struct {
	ID int64 `json:"id"`
}

type reviewRecord struct {
	ID        int64         `json:"id"`
	User      *reviewAuthor `json:"user"`
	State     string        `json:"state"`
	Commit    string        `json:"commit_id"`
	Submitted *time.Time    `json:"submitted_at"`
}

type reviewAnchor struct {
	ID        int64     `json:"review_id"`
	Commit    string    `json:"reviewed_commit"`
	State     string    `json:"review_state"`
	Submitted time.Time `json:"submitted_at"`
}

type reviewHistory struct {
	// Fingerprint just the fields that can affect selection. A new pending
	// review, a dismissal or a changed page boundary invalidates the scan.
	records  []reviewStamp
	latest   reviewAnchor
	complete bool
}

type reviewStamp struct {
	id, author    int64
	state, commit string
	submitted     time.Time
}

func (h reviewHistory) same(other reviewHistory) bool {
	return h.complete == other.complete && h.latest == other.latest && slices.Equal(h.records, other.records)
}

func (h *reviewHistory) include(row reviewRecord, account int64, seen map[int64]bool) error {
	if row.ID <= 0 || seen[row.ID] || row.State == "" {
		return errReviewData
	}
	seen[row.ID] = true
	stamp := reviewStamp{id: row.ID, state: row.State, commit: row.Commit}
	if row.User != nil {
		if row.User.ID <= 0 {
			return errReviewData
		}
		stamp.author = row.User.ID
	}
	if row.Submitted != nil {
		stamp.submitted = row.Submitted.UTC()
	}
	h.records = append(h.records, stamp)
	if stamp.author != account || row.State == "PENDING" {
		return nil
	}
	switch row.State {
	case "COMMENTED", "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
	default:
		return errReviewData
	}
	if stamp.submitted.IsZero() || !fullCommit(row.Commit) {
		return errReviewData
	}
	// GitHub can submit a saved draft after a later-created review. The
	// submission instant wins. For a tie use the higher review ID.
	if h.latest.ID == 0 || stamp.submitted.After(h.latest.Submitted) ||
		stamp.submitted.Equal(h.latest.Submitted) && row.ID > h.latest.ID {
		h.latest = reviewAnchor{ID: row.ID, Commit: row.Commit, State: row.State, Submitted: stamp.submitted}
	}
	return nil
}

// An authenticated read returns a bounded projection. Never relay upstream
// diagnostics, review bodies, logins or authorization details to the caller.
func (c Request) reviewGET(ctx context.Context, path string, out any) (http.Header, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	code, head, err := c(ctx, http.MethodGet, path, nil, out)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || code != http.StatusOK {
		return nil, errReviewRead
	}
	return head, nil
}

func (c Request) reviewer(ctx context.Context) (int64, error) {
	var me reviewAuthor
	if _, err := c.reviewGET(ctx, "/user", &me); err != nil {
		return 0, err
	}
	if me.ID <= 0 {
		return 0, errReviewData
	}
	return me.ID, nil
}

type reviewPull struct {
	ID     int64        `json:"id"`
	Number int          `json:"number"`
	Head   reviewCommit `json:"head"`
	Base   struct {
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

type reviewCommit struct {
	SHA string `json:"sha"`
}

func (q reviewQuery) pullPath() string { return fmt.Sprintf("/repos/%s/pulls/%d", q.repo, q.number) }

func (c Request) pullForReview(ctx context.Context, q reviewQuery) (reviewPull, error) {
	var pull reviewPull
	if _, err := c.reviewGET(ctx, q.pullPath(), &pull); err != nil {
		return reviewPull{}, err
	}
	if pull.ID <= 0 || pull.Number != q.number || !strings.EqualFold(pull.Base.Repo.FullName, q.repo) || !fullCommit(pull.Head.SHA) {
		return reviewPull{}, errReviewData
	}
	return pull, nil
}

// Review lists are in creation order. Looking only at the newest page can
// miss a late submission. Follow page numbers on the original endpoint,
// never remote Link URLs. Require the same last page throughout the walk.
func (c Request) submittedReviews(ctx context.Context, q reviewQuery, account int64) (reviewHistory, error) {
	var h reviewHistory
	seen := make(map[int64]bool)
	last := 0
	for page := 1; page <= maxReviewPages; page++ {
		path := fmt.Sprintf("%s/reviews?per_page=%d&page=%d", q.pullPath(), reviewPageSize, page)
		var batch []reviewRecord
		headers, err := c.reviewGET(ctx, path, &batch)
		if err != nil {
			return reviewHistory{}, err
		}
		if batch == nil || len(batch) > reviewPageSize || page > 1 && len(batch) == 0 {
			return reviewHistory{}, errReviewData
		}
		pages, err := ListLastPage(strings.Join(headers.Values("Link"), ","))
		if err != nil {
			return reviewHistory{}, errReviewData
		}
		if page == 1 {
			last = pages
		} else if pages > 1 && pages != last {
			return reviewHistory{}, errReviewChanged
		}
		if page < last && (len(batch) != reviewPageSize || pages == 1) {
			return reviewHistory{}, errReviewData
		}
		for _, item := range batch {
			if err := h.include(item, account, seen); err != nil {
				return reviewHistory{}, err
			}
		}
		if last > maxReviewPages {
			// The entire history cannot be verified. Do not promote the best
			// match on the first page to the user's most recent submission.
			h.latest = reviewAnchor{}
			return h, nil
		}
		if page == last {
			h.complete = true
			return h, nil
		}
	}
	return reviewHistory{}, errReviewData
}

// Read both sides of the comparison from immutable IDs. Verify the account,
// review list and PR again before publishing even a negative answer.
func (c Request) reviewChanges(ctx context.Context, raw json.RawMessage, validRepo func(string) bool) (answer, error) {
	q, err := parseReviewQuery(raw, validRepo)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	account, err := c.reviewer(ctx)
	if err != nil {
		return nil, err
	}
	pr, err := c.pullForReview(ctx, q)
	if err != nil {
		return nil, err
	}
	if q.head != "" && q.head != pr.Head.SHA {
		return nil, errReviewPin
	}
	history, err := c.submittedReviews(ctx, q, account)
	if err != nil {
		return nil, err
	}
	if q.reviewID != 0 && q.reviewID != history.latest.ID {
		return nil, errReviewPin
	}

	view := reviewResult{ID: ThreadID(q.repo, q.number), Repo: q.repo, Number: q.number, Head: pr.Head.SHA,
		Scanned: len(history.records), ReviewCoverage: history.complete}
	switch {
	case !history.complete:
		view.Outcome = historyLimited
	case history.latest.ID == 0:
		view.Outcome = noSubmission
	default:
		view.Review = &history.latest
		if pr.Head.SHA == history.latest.Commit {
			view.Outcome = sameHead
		} else if err := c.compareReview(ctx, q, &view); err != nil {
			return nil, err
		}
	}

	after, err := c.submittedReviews(ctx, q, account)
	if err != nil {
		return nil, err
	}
	if !history.same(after) {
		return nil, errReviewChanged
	}
	latest, err := c.pullForReview(ctx, q)
	if err != nil {
		return nil, err
	}
	if pr != latest {
		return nil, errReviewChanged
	}
	owner, err := c.reviewer(ctx)
	if err != nil {
		return nil, err
	}
	if owner != account {
		return nil, errReviewChanged
	}
	return view, nil
}
