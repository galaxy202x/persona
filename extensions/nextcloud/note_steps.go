package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/sdk/go/ext"
)

type noteStep struct {
	Review string `json:"review"`
	Part   int    `json:"part"`
}

// The durable key covers the reviewed bytes as well as the short-lived
// identifiers. A successful retry after restart must supply all of them.
func (s noteSubmission) key(cl *client) (string, string, error) {
	if s.Review == "" {
		return hashNoteReceiptKey(createNoteAction, s.createArgs)
	}
	encoded, err := json.Marshal([]any{"note-review-v2", cl.base, cl.username, s})
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(encoded)
	return createNoteAction + ":review:sha256:" + hex.EncodeToString(sum[:]), "", nil
}

func (a *app) draftLocked(cl *client, id string) *noteDraft {
	a.pruneNotesLocked(a.noteTime())
	for _, d := range a.noteDrafts {
		if d.plan.Review == id && d.generation == cl && a.client == cl {
			return d
		}
	}
	return nil
}

func (a *app) describeConnectorNote(name string, raw json.RawMessage) (actionDescription, error) {
	cl, _, _ := a.snapshot()
	if cl == nil {
		return actionDescription{}, errors.New("Nextcloud is not configured")
	}
	labels := textsFor(cl.locale)
	in, err := parseConnectorNote(name, raw, labels)
	if err != nil {
		return actionDescription{}, err
	}
	if in.Review == "" {
		if !singleCard(in.createArgs) {
			return actionDescription{}, errors.New(labels.noteLong)
		}
		return actionDescription{Action: actionMeta{Name: createNoteAction, Visible: "owner"}, Summary: createSummary(in.createArgs)}, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	d, err := a.reviewedDraftLocked(cl, in)
	if err != nil {
		return actionDescription{}, err
	}
	return d.describe(in.Part)
}

// Only connector confirmations are serialized. Do not hold the app lock
// across network I/O or wait for another operation after cancellation.
func (a *app) noteSlot(ctx context.Context) (func(), error) {
	a.mu.Lock()
	if a.noteGate == nil {
		a.noteGate = make(chan struct{}, 1)
	}
	gate := a.noteGate
	a.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	}
}

// Earlier versions could commit a large note in one call. A completed
// receipt still replays after upgrade. Fresh writes always need every
// character to fit the card or an ordered approval for each part.
func (a *app) commitConnectorNote(ctx context.Context, id, name string, raw json.RawMessage) (actionResult, error) {
	var none actionResult
	if err := validRequestID(id); err != nil {
		return none, err
	}
	cl, hub, store := a.snapshot()
	if cl == nil || store == nil {
		return none, errors.New("Nextcloud is not configured")
	}
	labels := textsFor(cl.locale)
	in, err := parseConnectorNote(name, raw, labels)
	if err != nil {
		return none, err
	}
	key, legacy, err := in.key(cl)
	if err != nil {
		return none, err
	}
	release, err := a.noteSlot(ctx)
	if err != nil {
		return none, err
	}
	defer release()
	if ctx.Err() != nil {
		return none, ctx.Err()
	}
	if current, _, _ := a.snapshot(); current != cl {
		return none, errors.New(labels.noteExpired)
	}
	if text, done, flight, err := store.lookup(id, key, legacy); err != nil || done {
		return actionResult{Text: text}, err
	} else if flight != nil {
		result, _, err := store.waitInFlight(ctx, flight)
		return actionResult{Text: result}, err
	}
	if err := a.takeStep(ctx, cl, id, in); err != nil {
		return none, err
	}
	return a.saveConfirmedNote(ctx, id, cl, hub, store, in.createArgs, key, legacy)
}

// Creation is incomplete until every part has been confirmed. Returning
// a successful action here would record a sent note before any upload.
// The caller can always ask for the local next part without retrying a PUT.
func reviewRequired(message string) error {
	return &ext.Error{Code: notePendingCode, Message: message}
}

// A nil error authorizes just the supplied bytes. Claim the complete
// draft under lock before handing the conditional PUT to the writer.
func (a *app) takeStep(ctx context.Context, cl *client, id string, in noteSubmission) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	labels := textsFor(cl.locale)
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.client != cl {
		return errors.New(labels.noteExpired)
	}
	a.pruneNotesLocked(a.noteTime())
	for _, d := range a.noteDrafts {
		if receipt, ok := d.receipts[id]; ok {
			if d.plan.Review != in.Review || receipt.part != in.Part || d.request != in.createArgs {
				return errors.New(labels.noteOrder)
			}
			return reviewRequired(receipt.text)
		}
	}
	if in.Review == "" {
		if !singleCard(in.createArgs) {
			return errors.New(labels.noteLong)
		}
		return nil
	}
	d, err := a.reviewedDraftLocked(cl, in)
	if err != nil {
		return err
	}
	if _, err := d.describe(in.Part); err != nil {
		return err
	}
	if in.Part == d.plan.Parts {
		a.dropNoteLocked(d.plan.Review)
		return nil
	}
	d.plan.Next = in.Part + 1
	message := fmt.Sprintf("%s next_part=%d", labels.noteNext, d.plan.Next)
	d.receipts[id] = notePartReceipt{part: in.Part, text: message}
	return reviewRequired(message)
}
