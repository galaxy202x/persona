package tuisubmit

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// Waiting is the owner's messages of this process that no one started typing. Withdraw and take share one lock, so a
// message is withdrawn or typed, never both. Lines without a delivery ID, and replays, are not in it. Without a journal
// it stays empty: nothing could report a cancellation then, and the hub would keep the message unconfirmed.
type Waiting struct {
	mu        sync.Mutex
	journal   *InputJournal
	inputs    []tuiPendingInput
	withdrawn map[string]bool
	changed   func(tokens []string, withdrawn string)
}

// NewWaiting keeps what Withdraw settles in journal, nil in a process that could not open it. changed hears the waiting
// messages' ids, oldest first, after each change and in order, with the one a change withdrew.
func NewWaiting(journal *InputJournal, changed func(tokens []string, withdrawn string)) *Waiting {
	return &Waiting{journal: journal, withdrawn: map[string]bool{}, changed: changed}
}

func (w *Waiting) tellLocked(withdrawn string) {
	tokens := make([]string, 0, len(w.inputs))
	for _, in := range w.inputs {
		tokens = append(tokens, in.Token)
	}
	w.changed(tokens, withdrawn)
}

func (w *Waiting) removeLocked(token string) (in tuiPendingInput, ok bool) {
	i := slices.IndexFunc(w.inputs, func(in tuiPendingInput) bool { return in.Token == token })
	if i < 0 {
		return in, false
	}
	in = w.inputs[i]
	w.inputs = slices.Delete(w.inputs, i, i+1)
	return in, true
}

// Add notes a line the node just wrote.
func (w *Waiting) Add(line []byte) {
	in, ok := ownedInput(line)
	if !ok || w.journal == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.inputs = append(w.inputs, in)
	w.tellLocked("")
}

// Withdraw takes a message back for good: no process types it, now or after a restart. False when its typing began, or
// it is not of this process.
func (w *Waiting) Withdraw(token string) ([]devicewire.ModelInputReport, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := slices.IndexFunc(w.inputs, func(in tuiPendingInput) bool { return in.Token == token })
	if i < 0 {
		return nil, false, nil
	}
	outcomes, ok, err := w.journal.withdraw(w.inputs[i])
	if err != nil || !ok {
		return nil, false, err // it still goes in, or went in already
	}
	w.removeLocked(token)
	w.withdrawn[token] = true
	w.tellLocked(token)
	return outcomes, true, nil
}

// Answer is what the bridge says to a withdrawal: whether it was done, and whether any can be.
func (w *Waiting) Answer(withdrawn bool) map[string]any {
	return map[string]any{"withdrawn": withdrawn, "untracked": w.journal == nil}
}

// take begins the typing of line. False: it was withdrawn.
func (w *Waiting) take(line []byte) bool {
	in, ok := ownedInput(line)
	if w == nil || !ok {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.withdrawn[in.Token] {
		return false
	}
	if _, ok := w.removeLocked(in.Token); ok {
		w.tellLocked("")
	}
	return true
}

// keep leaves line accepted for the next process, unless it was withdrawn.
func (w *Waiting) keep(path string, line []byte) {
	if in, ok := ownedInput(line); w != nil && ok {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.withdrawn[in.Token] {
			return
		}
	}
	_ = AcceptInput(path, line)
}

// giveUp is the lines a failure settles: the withdrawn ones are settled already, and the others can no longer be.
func (w *Waiting) giveUp(lines [][]byte) [][]byte {
	return slices.DeleteFunc(lines, func(line []byte) bool { return !w.take(line) })
}

// removeAccepted deletes the file a later process would replay in from. An error means that it may still be there.
func removeAccepted(path string, in tuiPendingInput) error {
	name := acceptedFile(path, in.ID)
	raw, err := os.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var held tuiPendingInput
	if err == nil {
		err = json.Unmarshal(raw, &held)
	}
	if err != nil || held.Token != in.Token { // another attempt's file is not this one's to delete
		return err
	}
	if err := os.Remove(name); err != nil {
		return err
	}
	return secretkey.SyncDir(acceptedDir(path))
}

// withdraw cancels an input no one typed. False: it was typed, or an attempt before it was read. Its accepted file goes first:
// while that may be left to replay, nothing is withdrawn.
func (j *InputJournal) withdraw(in tuiPendingInput) ([]devicewire.ModelInputReport, bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	line := in.Line
	in.Waiting = true
	next := slices.Clone(j.inputs)
	i := slices.IndexFunc(next, func(p tuiPendingInput) bool { return p.ID == in.ID })
	switch {
	case i < 0:
		next, i = append(next, in), len(next)
	case next[i].Token == in.Token && (!next[i].Waiting || next[i].Status == tuiInputRead):
		return nil, false, nil
	default: // a copy that recovery gave up on, before the line came to this process, is corrected
		next[i] = in.after(next[i])
	}
	next[i].Status, next[i].Line = tuiInputCancelled, nil
	if err := removeAccepted(j.path, in); err != nil {
		return nil, false, errors.Join(err, AcceptInput(j.path, line)) // it still waits, so it stays accepted
	}
	outcomes := inputReports(next[i : i+1])
	if err := j.save(next); err != nil {
		return nil, false, errors.Join(err, AcceptInput(j.path, line))
	}
	return outcomes, true, nil
}
