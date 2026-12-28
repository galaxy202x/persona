package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

const (
	referenceLimit     = 20
	referenceLifetime  = 15 * time.Minute
	maxReferenceSets   = 4
	maxReferenceResult = 48 << 10
)

var (
	errReferenceArgs      = errors.New("supply 1 to 20 arXiv IDs or original abstract links")
	errReferenceSelection = errors.New("choose distinct ready positions from one active reference check")
	errReferenceExpired   = errors.New("check the paper list again before exporting")
	errReferenceSize      = errors.New("the complete bibliography is too long, select fewer references")
)

type referenceRow struct {
	Position    int    `json:"position"`
	Status      string `json:"status"`
	Requested   string `json:"requested,omitempty"`
	DuplicateOf int    `json:"duplicate_of,omitempty"`
	Resolved    string `json:"resolved,omitempty"`
	Title       string `json:"title,omitempty"`
	FirstAuthor string `json:"first_author,omitempty"`
	Clipped     bool   `json:"preview_clipped,omitempty"`
	Authors     int    `json:"author_count,omitempty"`
	FirstDate   string `json:"first_submission,omitempty"`
	VersionDate string `json:"version_date,omitempty"`
	Category    string `json:"primary_category,omitempty"`
	URL         string `json:"abstract_url,omitempty"`
}

type referenceReport struct {
	Requested int            `json:"requested"`
	Queried   int            `json:"distinct_lookups"`
	Ready     int            `json:"ready"`
	Rows      []referenceRow `json:"references"`
	Preview   string         `json:"preview,omitempty"`
	Expires   *time.Time     `json:"expires_at,omitzero"`
}

type referenceSet struct {
	token   string
	expires time.Time
	timer   *time.Timer
	records map[int]referenceRecord
}

// Mixed version requests for one work cannot be safely resolved by
// response position. Exclude the whole group until the owner chooses.
func planReferences(input []string) (referenceReport, []string) {
	out := referenceReport{Requested: len(input), Rows: make([]referenceRow, len(input))}
	groups := make(map[string][]int)
	for i, raw := range input {
		row := &out.Rows[i]
		row.Position = i + 1
		id, ok := normalizeReference(raw)
		if !ok {
			row.Status = "invalid_id"
			continue
		}
		row.Requested = id.String()
		groups[id.base] = append(groups[id.base], i)
	}
	for _, group := range groups {
		first := group[0]
		conflict := slices.ContainsFunc(group, func(i int) bool { return out.Rows[i].Requested != out.Rows[first].Requested })
		for _, i := range group {
			switch {
			case conflict:
				out.Rows[i].Status = "version_conflict"
			case i != first:
				out.Rows[i].Status = "duplicate"
				out.Rows[i].DuplicateOf = first + 1
			default:
				out.Rows[i].Status = "missing"
			}
		}
	}
	var ids []string
	for _, row := range out.Rows {
		if row.Status == "missing" {
			ids = append(ids, row.Requested)
		}
	}
	out.Queried = len(ids)
	return out, ids
}

func (r *referenceReport) reconcile(received []referenceRecord) (map[int]referenceRecord, error) {
	positions := map[string]int{}
	for i, row := range r.Rows {
		if row.Status == "missing" {
			id, _ := splitReference(row.Requested)
			positions[id.base] = i
		}
	}
	ready := map[int]referenceRecord{}
	for _, record := range received {
		i, ok := positions[record.id.base]
		if !ok {
			return nil, errReferenceIdentity
		}
		delete(positions, record.id.base)
		row := &r.Rows[i]
		row.Resolved = record.id.String()
		switch {
		case record.id.version == 0:
			row.Status = "version_missing"
		case !sameReference(row.Requested, row.Resolved):
			row.Status = "version_mismatch"
		case record.issue != "":
			row.Status = record.issue
		default:
			row.Status = "ready"
			row.Title = clipText(record.title, 180)
			row.FirstAuthor = clipText(record.authors[0], 80)
			row.Clipped = row.Title != record.title || row.FirstAuthor != record.authors[0]
			row.Authors = len(record.authors)
			row.FirstDate = record.published.Format(time.DateOnly)
			row.VersionDate = record.updated.Format(time.DateOnly)
			row.Category = record.category
			row.URL = record.url()
			ready[row.Position] = record
		}
	}
	r.Ready = len(ready)
	return ready, nil
}

func (a *app) referenceTime() time.Time {
	if a.referenceClock != nil {
		return a.referenceClock().UTC()
	}
	return time.Now().UTC()
}

func (a *app) removeReferencesLocked(drop func(referenceSet) bool) {
	a.references = slices.DeleteFunc(a.references, func(set referenceSet) bool {
		if !drop(set) {
			return false
		}
		set.timer.Stop()
		return true
	})
}

func (a *app) clearReferences() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.removeReferencesLocked(func(referenceSet) bool { return true })
}

func (a *app) purgeReferencesLocked(now time.Time) {
	a.removeReferencesLocked(func(set referenceSet) bool {
		return !now.Before(set.expires) || now.Before(set.expires.Add(-referenceLifetime))
	})
}

func (a *app) holdReferences(ctx context.Context, out *referenceReport, records map[int]referenceRecord) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return errReferenceExpired
	}
	token := hex.EncodeToString(nonce[:])
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	now := a.referenceTime()
	a.purgeReferencesLocked(now)
	if len(a.references) >= maxReferenceSets {
		a.references[0].timer.Stop()
		a.references = slices.Delete(a.references, 0, 1)
	}
	expires := now.Add(referenceLifetime)
	timer := time.AfterFunc(referenceLifetime, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.removeReferencesLocked(func(set referenceSet) bool { return set.token == token })
	})
	a.references = append(a.references, referenceSet{token: token, expires: expires, timer: timer, records: records})
	out.Preview, out.Expires = token, &expires
	return nil
}

func (a *app) checkReferences(ctx context.Context, raw json.RawMessage) (string, error) {
	input, err := referenceInputs(raw)
	if err != nil {
		return "", err
	}
	report, ids := planReferences(input)
	if len(ids) > 0 {
		records, err := a.client.references(ctx, ids)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil {
			return "", err
		}
		ready, err := report.reconcile(records)
		if err != nil {
			return "", err
		}
		if len(ready) > 0 {
			if err := a.holdReferences(ctx, &report, ready); err != nil {
				return "", err
			}
		}
		a.record(nil)
	}
	data, err := json.Marshal(report)
	if err != nil || len(data) > maxReferenceResult {
		return "", errReferenceSize
	}
	return string(data), nil
}
