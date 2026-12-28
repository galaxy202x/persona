package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"
)

const (
	// The JSON encoder can expand one ASCII byte such as & to six.
	maxNoteInputBytes = 6*(maxNoteBytes+500) + 1024
	prepareNoteTool   = "nextcloud_prepare_note"
	noteCardLimit     = 16000
	notePartLimit     = 14000
	noteBreakAfter    = 11000
	noteReviewTTL     = 15 * time.Minute
	maxNoteDrafts     = 4
	maxNoteParts      = 3
)

var errFullReview = errors.New("the full note needs more than one confirmation")

type noteReviewPlan struct {
	Characters int         `json:"characters"`
	Bytes      int         `json:"bytes"`
	Parts      int         `json:"parts"`
	Action     string      `json:"action"`
	Review     string      `json:"review,omitempty"`
	Next       int         `json:"next_part,omitempty"`
	Expires    *time.Time  `json:"expires,omitempty"`
	Ranges     []noteRange `json:"ranges,omitempty"`
}

type noteRange struct {
	First int `json:"first_character"`
	Last  int `json:"last_character"`
}

type noteReviewProgress struct {
	Created  bool       `json:"created"`
	Approved int        `json:"approved_parts"`
	Next     int        `json:"next_part"`
	Parts    int        `json:"parts"`
	Expires  *time.Time `json:"expires"`
}

type noteDraft struct {
	request    createArgs
	plan       noteReviewPlan
	parts      []string
	generation *client
	timer      *time.Timer
	receipts   map[string]notePartReceipt
}

type notePartReceipt struct {
	part int
	text string
}

func createSummary(in createArgs) string {
	return "Create a new Nextcloud Markdown note without overwriting\nPath: " + in.Path + "\n\n" + in.Text
}

func singleCard(in createArgs) bool {
	return utf8.RuneCountInString(createSummary(in)) <= noteCardLimit
}

// Prefer a line boundary when the last part would otherwise be split.
// Always cut between complete runes. Keep blank lines and indentation
// verbatim, including the newline belonging to the previous part.
func splitForReview(text string) ([]string, []noteRange) {
	var parts []string
	var ranges []noteRange
	runes := []rune(text)
	for first := 0; first < len(runes); {
		end := min(first+notePartLimit, len(runes))
		if end < len(runes) {
			for i := end; i >= first+noteBreakAfter; i-- {
				if runes[i-1] == '\n' {
					end = i
					break
				}
			}
		}
		ranges = append(ranges, noteRange{First: first + 1, Last: end})
		parts = append(parts, string(runes[first:end]))
		first = end
	}
	return parts, ranges
}

func (a *app) noteTime() time.Time {
	if a.reviewClock != nil {
		return a.reviewClock().UTC()
	}
	return time.Now().UTC()
}

// All draft access and expiration are serialized under the app lock.
// Timers capture only the ticket ID. No draft is written to disk.
func (a *app) dropNoteLocked(id string) {
	a.noteDrafts = slices.DeleteFunc(a.noteDrafts, func(d *noteDraft) bool {
		if id != "" && d.plan.Review != id {
			return false
		}
		d.timer.Stop()
		return true
	})
}

func (a *app) pruneNotesLocked(now time.Time) {
	a.noteDrafts = slices.DeleteFunc(a.noteDrafts, func(d *noteDraft) bool {
		expiry := *d.plan.Expires
		if d.generation == a.client && now.Before(expiry) && !now.Before(expiry.Add(-noteReviewTTL)) {
			return false
		}
		d.timer.Stop()
		return true
	})
}

func (a *app) prepareNote(ctx context.Context, cl *client, raw json.RawMessage) (string, error) {
	if cl == nil || cl.base == "" || !validUsername(cl.username) || !validPassword(cl.password) {
		return "", errors.New("Nextcloud instance URL, username and app password are required")
	}
	request, err := parseNoteLimit(raw, maxNoteInputBytes)
	if err != nil {
		return "", err
	}
	plan := noteReviewPlan{Characters: utf8.RuneCountInString(request.Text), Bytes: len(request.Text), Parts: 1, Action: createNoteAction}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !singleCard(request) {
		parts, ranges := splitForReview(request.Text)
		if len(parts) < 2 || len(parts) > maxNoteParts {
			return "", errors.New(textsFor(cl.locale).noteExpired)
		}
		var bits [16]byte
		if _, err := rand.Read(bits[:]); err != nil {
			return "", errors.New(textsFor(cl.locale).noteExpired)
		}
		id := hex.EncodeToString(bits[:])
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.client != cl {
			return "", errors.New(textsFor(cl.locale).noteExpired)
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		now := a.noteTime()
		a.pruneNotesLocked(now)
		if len(a.noteDrafts) >= maxNoteDrafts {
			a.dropNoteLocked(a.noteDrafts[0].plan.Review)
		}
		until := now.Add(noteReviewTTL)
		plan.Parts, plan.Ranges, plan.Review, plan.Next, plan.Expires = len(parts), ranges, id, 1, &until
		draft := &noteDraft{request: request, plan: plan, parts: parts, generation: cl, receipts: map[string]notePartReceipt{}}
		draft.timer = time.AfterFunc(noteReviewTTL, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.dropNoteLocked(id)
		})
		a.noteDrafts = append(a.noteDrafts, draft)
	}
	data, err := json.Marshal(plan)
	return string(data), err
}

func (d *noteDraft) describe(part int) (actionDescription, error) {
	labels := textsFor(d.generation.locale)
	if part != d.plan.Next || part < 1 || part > len(d.parts) {
		return actionDescription{}, errors.New(labels.noteOrder)
	}
	instruction := labels.noteIntermediate
	if part == len(d.parts) {
		instruction = labels.noteFinal
	}
	span := d.plan.Ranges[part-1]
	header := fmt.Sprintf(labels.noteHeader, part, d.plan.Parts, span.First, span.Last, d.plan.Characters, d.request.Path)
	summary := instruction + "\n" + header + "\n\n" + d.parts[part-1]
	if utf8.RuneCountInString(summary) > noteCardLimit {
		return actionDescription{}, errors.New(labels.noteExpired)
	}
	return actionDescription{Action: actionMeta{Name: createNoteAction, Visible: "owner"}, Summary: summary}, nil
}
