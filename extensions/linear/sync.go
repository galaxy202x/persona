package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// The to-do sync keeps the owner's to-dos and the issues of one Linear team in step. It is off
// until the owner turns it on, polls (a webhook would need a public address), and decides by
// value: each link remembers what either side held when they last agreed, so a write it made
// itself never reads as a change, whatever happens to clocks, restarts or repeated runs.

const (
	syncJob         = "todo-sync"
	syncRunMost     = 100 * time.Second // the manager gives a scheduled run two minutes
	syncSettle      = 2 * time.Minute   // when a write not found by then certainly did not happen
	syncCreatesMost = 20                // new items a run makes on each side
	syncEventGap    = 30 * time.Second
	// A run steps over an item it cannot write, but takes this many in a row for an outage.
	syncFailuresMost = 3
	syncTriesMost    = 2000 // a week of asking for one to-do

	choicePersona = "persona" // keep Persona's value; followed by ":" and the field
	choiceLinear  = "linear"  // take Linear's value; likewise
	choiceKeep    = "keep"    // leave both as they are; likewise, for places
	choiceUnlink  = "unlink"
	choiceRetry   = "retry"
	choiceAdd     = "add" // make a to-do of this issue
)

var (
	errSyncStopped   = errors.New("the sync settings changed")
	errSyncWorkspace = errors.New("the Linear API key belongs to another workspace")
	errSyncMissing   = errors.New("the Linear API key cannot see the team of some linked issues")
	errSyncFailing   = errors.New("several items in a row could not be written")
	errMoveRefused   = errors.New("a move was refused")
	errSyncFull      = errors.New("the to-do sync holds as many links as it can")
)

type todoSync struct {
	store     *syncStore
	client    func() *client
	teams     func(context.Context) ([]team, error)
	hub       todoHub
	changed   func()
	parentCtx context.Context
	// sent tells the hub's ledger of a write made in the owner's name outside its gate.
	sent func(ctx context.Context, l syncLink, what, text string)
	now  func() time.Time

	running   sync.Mutex
	kickMu    sync.Mutex
	kicked    bool
	kickTimer *time.Timer
	kickAt    time.Time
	kickSeq   uint64
	lastRun   time.Time
}

// configure saves the owner's settings. Turning the sync off makes no request at all.
func (s *todoSync) configure(ctx context.Context, mode, teamID string, notes, checklist bool) error {
	if mode != syncOff && mode != syncManual && mode != syncAuto {
		return errors.New("unknown sync mode")
	}
	name, org := "", ""
	if mode != syncOff {
		teams, err := s.teams(ctx)
		if err != nil {
			return err
		}
		for _, t := range teams {
			if t.ID == teamID {
				name = cmpOr(t.Name, t.Key, t.ID)
			}
		}
		if name == "" {
			return errors.New("choose a Linear team")
		}
		if org, err = s.client().organization(ctx); err != nil {
			return err
		}
	}
	return s.store.settings(func(st *syncState) {
		if mode != syncOff {
			if st.Mode != syncAuto || st.TeamID != teamID || checklist && !st.Checklist {
				st.Since = s.now().UTC().Truncate(time.Second)
				st.Scan = st.Since
			}
			if st.Org != "" && st.Org != org {
				for id, l := range st.Links {
					if !l.Ended {
						l.Ended, l.Notice, l.Pending = true, noticeWorkspace, nil
						st.Links[id] = l
					}
				}
				st.Bindings = nil
			}
			st.TeamID, st.Team, st.Org, st.Notes, st.Checklist = teamID, name, org, notes, checklist
		}
		st.Mode, st.LastErr, st.Fails, st.RetryAt = mode, "", 0, time.Time{}
	})
}

// kick runs the sync soon, once for any number of calls; a shorter delay preempts a slower pending timer.
func (s *todoSync) kick(delay time.Duration) {
	if delay < 0 {
		delay = 0
	}
	s.kickMu.Lock()
	defer s.kickMu.Unlock()
	if s.kicked && s.kickTimer == nil {
		return
	}
	parent := s.parentCtx
	if parent == nil {
		parent = context.Background()
	}
	if parent.Err() != nil {
		return
	}
	want := s.now().Add(delay)
	if s.kicked && !want.Before(s.kickAt) {
		return
	}
	if s.kickTimer != nil {
		s.kickTimer.Stop()
	}
	s.kicked = true
	s.kickAt = want
	s.kickSeq++
	seq := s.kickSeq
	s.kickTimer = time.AfterFunc(delay, func() {
		s.kickMu.Lock()
		if s.kickSeq != seq {
			s.kickMu.Unlock()
			return
		}
		s.kicked = false
		s.kickTimer = nil
		s.kickAt = time.Time{}
		s.kickMu.Unlock()
		if parent.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(parent, syncRunMost)
		defer cancel()
		_ = s.run(ctx)
	})
}

func (s *todoSync) stopKick() {
	s.kickMu.Lock()
	defer s.kickMu.Unlock()
	if s.kickTimer != nil {
		s.kickTimer.Stop()
		s.kickTimer = nil
	}
	s.kicked = false
	s.kickAt = time.Time{}
	s.kickSeq++
}

// heard is a to-do event: only a new to-do or a linked one is worth a run.
func (s *todoSync) heard(todoID, what string) {
	st, broken := s.store.snapshot()
	if broken || st.Mode == syncOff {
		return
	}
	known := what == "created" && st.Mode == syncAuto
	for _, l := range st.Links {
		known = known || l.TodoID == todoID && !l.Ended
	}
	if known {
		s.kickMu.Lock()
		wait := max(3*time.Second, syncEventGap-s.now().Sub(s.lastRun))
		s.kickMu.Unlock()
		s.kick(wait)
	}
}

// run is one pass over both sides. It returns the error that stopped it, already recorded.
func (s *todoSync) run(ctx context.Context) error {
	s.running.Lock()
	defer s.running.Unlock()
	st, broken, gen := s.store.begin()
	if broken {
		return errSyncRecord
	}
	now := s.now()
	if st.Mode == syncOff || now.Before(st.RetryAt) {
		return nil
	}
	s.kickMu.Lock()
	s.lastRun = now
	s.kickMu.Unlock()
	c := &syncRun{s: s, st: st, gen: gen, now: now}
	err := c.pass(ctx)
	if errors.Is(err, errSyncStopped) {
		return nil
	}
	if err == nil {
		err = c.soft
	}
	saved := s.store.updateAt(gen, func(st *syncState) {
		st.LastRun, st.LastErr = now.UTC(), ""
		if err == nil {
			st.Fails, st.RetryAt = 0, time.Time{}
			return
		}
		st.LastErr = syncErrorCode(err)
		if errors.Is(err, errRateLimited) {
			st.RetryAt = now.Add(min(5*time.Minute<<min(st.Fails, 4), time.Hour)).UTC()
			st.Fails++
		}
	})
	if s.changed != nil {
		s.changed()
	}
	if errors.Is(saved, errSyncStopped) {
		return nil
	}
	return cmp.Or(err, saved)
}

func syncErrorCode(err error) string {
	switch {
	case errors.Is(err, errToken):
		return "token"
	case errors.Is(err, errRateLimited):
		return "rate"
	case errors.Is(err, errSyncWorkspace):
		return "workspace"
	case errors.Is(err, errSyncMissing):
		return "missing"
	case errors.Is(err, errSyncFull):
		return "full"
	case errors.Is(err, errSyncRecord):
		return "record"
	case errors.Is(err, errTodoLater), errors.Is(err, errTodoRefused):
		return "persona"
	}
	return "linear"
}

type syncRun struct {
	s      *todoSync
	st     syncState // as the run began; links are saved one by one as they change
	gen    int
	now    time.Time
	soft   error // a problem that did not stop the run
	failed int   // items in a row that could not be written

	places  syncPlaces
	rows    map[string]todoRow
	partial bool // the hub left out to-dos it cannot tell of yet
	issues  map[string]syncIssue
	teams   []team
}

func (c *syncRun) pass(ctx context.Context) error {
	if c.s.hub == nil {
		return errTodoLater
	}
	list, partial, err := c.s.hub.List(ctx)
	if err != nil {
		return err
	}
	c.rows, c.partial = map[string]todoRow{}, partial
	for _, r := range list {
		c.rows[r.ID] = r
	}
	var ids, settled []string
	for id, l := range c.st.Links {
		if !l.Ended && !c.settledLongAgo(l) || c.st.Choices[id] != "" {
			ids = append(ids, id)
		} else if !l.Ended {
			settled = append(settled, id)
		}
	}
	reopened, err := c.reopened(ctx, settled)
	if err != nil {
		return err
	}
	ids = append(ids, reopened...)
	slices.Sort(ids)
	if c.issues, err = c.linked(ctx, ids); err != nil {
		return err
	}
	hidden, err := c.outOfSight(ctx, ids)
	if err != nil {
		return err
	}
	if len(ids) == 0 && c.st.Mode != syncAuto && len(c.st.Picks)+len(c.st.Choices) > 0 {
		org, err := c.s.client().organization(ctx) // nothing read so far says which workspace this is
		if err := cmp.Or(err, c.sameWorkspace(org)); err != nil {
			return err
		}
	}
	var fresh []syncIssue
	if c.st.Mode == syncAuto {
		found, org, err := c.s.client().syncNew(ctx, c.st.TeamID, c.st.Scan)
		if err := cmp.Or(err, c.sameWorkspace(org)); err != nil {
			return err
		}
		for _, it := range found {
			if _, linked := c.st.Links[it.ID]; !linked && !it.Trashed && issueSide(it).Status == statusOpen && syncTitle(it.Title) != "" {
				fresh = append(fresh, it)
			}
		}
		slices.SortFunc(fresh, func(a, b syncIssue) int {
			return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.ID, b.ID))
		})
	}
	if err := c.bind(ctx); err != nil {
		return err
	}
	// A run cut short leaves off somewhere; the next one goes on from there, so items that keep
	// failing cannot shut out those behind them.
	start, _ := slices.BinarySearch(ids, c.st.Next)
	turn := func(i int) string { return ids[(start+i)%len(ids)] }
	next := func(id string) error {
		if id == c.st.Next {
			return nil
		}
		c.st.Next = id
		return c.update(func(st *syncState) { st.Next = id })
	}
	for i := range ids {
		id := turn(i)
		if hidden[id] && c.st.Choices[id] != choiceUnlink {
			continue
		}
		if err := c.stepOver(c.link(ctx, c.st.Links[id])); errors.Is(err, errSyncFailing) {
			if err := next(turn(i + 1)); err != nil {
				return err
			}
			break
		} else if err != nil {
			return cmp.Or(next(id), err)
		}
	}
	c.failed = 0
	if err := c.added(ctx, list, fresh); errors.Is(err, errSyncFailing) {
		return nil // reported as c.soft
	} else if err != nil {
		return err
	}
	if c.st.Mode != syncAuto || slices.ContainsFunc(fresh, func(it syncIssue) bool { _, linked := c.st.Links[it.ID]; return !linked }) {
		return nil
	}
	// Everything created so far is taken in: look back only a little next time.
	return c.update(func(st *syncState) {
		if at := c.now.Add(-time.Hour).UTC().Truncate(time.Second); at.After(st.Scan) {
			st.Scan = at
		}
	})
}

func isCanceled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// stepOver notes a failure that concerns one item and lets the run go on to the next.
func (c *syncRun) stepOver(err error) error {
	if err == nil {
		c.failed = 0
		return nil
	}
	if isCanceled(err) {
		return err
	}
	for _, all := range []error{errSyncStopped, errSyncRecord, errSyncWorkspace, errSyncFull, errRateLimited, errToken} {
		if errors.Is(err, all) {
			return err
		}
	}
	c.soft = err
	if c.failed++; c.failed >= syncFailuresMost {
		return errSyncFailing
	}
	return nil
}

// outOfSight are the linked issues that are missing because the key cannot see their team. They
// are not deleted: their links wait.
func (c *syncRun) outOfSight(ctx context.Context, ids []string) (map[string]bool, error) {
	missing := slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		_, found := c.issues[id]
		return found || c.st.Links[id].Ended || c.st.Links[id].Identifier == ""
	})
	if len(missing) == 0 {
		return nil, nil
	}
	teams, err := c.s.client().teams(ctx) // as it is now, not as it was cached
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, id := range missing {
		if !slices.ContainsFunc(teams, func(t team) bool { return t.ID == c.st.Links[id].TeamID }) {
			hidden[id] = true
			c.soft = errSyncMissing
		}
	}
	return hidden, nil
}

func (c *syncRun) update(change func(*syncState)) error { return c.s.store.updateAt(c.gen, change) }

// settledLongAgo reports a pair closed on both sides whose issue has not changed for a month.
// It is asked for only in its turn; reopening either side brings it back.
func (c *syncRun) settledLongAgo(l syncLink) bool {
	at, err := time.Parse(time.RFC3339, l.Linear.Version)
	return err == nil && l.Pending == nil && l.Notice == "" && len(l.Conflicts)+len(l.Hints) == 0 &&
		l.Persona.Status != statusOpen && l.Linear.Status != statusOpen && c.now.Sub(at) > 30*24*time.Hour &&
		(c.rows[l.TodoID].ID == "" || c.rows[l.TodoID].side().Status != statusOpen)
}

// reopened are those of the pairs settled long ago whose issue is open again. A run asks for one
// page of them and the next run goes on behind it, so any number costs one request a run.
func (c *syncRun) reopened(ctx context.Context, settled []string) ([]string, error) {
	if len(settled) == 0 {
		return nil, nil
	}
	slices.Sort(settled)
	if len(settled) > syncPageSize {
		start, _ := slices.BinarySearch(settled, c.st.Settled)
		settled = slices.Concat(settled[start:], settled[:start])
		next := settled[syncPageSize]
		settled = settled[:syncPageSize]
		if err := c.update(func(st *syncState) { st.Settled = next }); err != nil {
			return nil, err
		}
	}
	issues, err := c.linked(ctx, settled)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(settled, func(id string) bool {
		it, found := issues[id]
		return !found || it.Trashed || issueSide(it).Status != statusOpen
	}), nil
}

func (c *syncRun) linked(ctx context.Context, ids []string) (map[string]syncIssue, error) {
	issues, org, err := c.s.client().syncByID(ctx, ids)
	return issues, cmp.Or(err, c.sameWorkspace(org))
}

// sameWorkspace checks an answer comes from the workspace the links were made in: in another
// one every linked issue would look deleted.
func (c *syncRun) sameWorkspace(org string) error {
	if org != "" && c.st.Org != "" && org != c.st.Org {
		return errSyncWorkspace
	}
	return nil
}

func issueSide(it syncIssue) syncSide {
	s := syncSide{Title: syncTitle(it.Title), Version: it.UpdatedAt}
	switch it.State.Type {
	case "triage", "backlog", "unstarted", "started":
		s.Status = statusOpen
	case "completed":
		s.Status = statusDone
	case "canceled", "duplicate":
		s.Status = statusCancelled
	}
	return s // an unknown kind of state leaves Status empty: no change is read into it
}

func (c *syncRun) end(l syncLink, notice string) error {
	l.Ended, l.Notice, l.Pending, l.Conflicts, l.Hints = true, notice, nil, nil, nil
	return c.save(l)
}

func (c *syncRun) save(l syncLink) error {
	c.st.Links[l.IssueID] = l
	return c.update(func(st *syncState) { st.Links[l.IssueID] = l })
}

// answered drops a choice of the owner's once it is carried out or no longer applies.
func (c *syncRun) answered(id string) error {
	was, ok := c.st.Choices[id]
	if !ok {
		return nil
	}
	return c.update(func(st *syncState) {
		if st.Choices[id] == was {
			delete(st.Choices, id)
		}
	})
}

// send records a write, makes it, and settles what is known of its outcome. done reports that
// it went through; the caller then saves the link with its new values. An unknown outcome keeps
// the record and stops the run: the next one reads before anything is written again.
func (c *syncRun) send(ctx context.Context, l *syncLink, p syncPending, write func() error) (done bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("%w: %w", errUnavailable, err)
	}
	if c.s.store.generation() != c.gen {
		return false, errSyncStopped
	}
	p.At = c.s.now().UTC()
	l.Pending = &p
	if err := c.save(*l); err != nil {
		return false, err
	}
	err = write()
	switch {
	case err == nil:
		l.Pending = nil
		return true, nil
	case errors.Is(err, errTodoGone):
		return false, c.end(*l, noticePersonaDeleted)
	case errors.Is(err, errTodoChanged):
		l.Pending = nil // compared again in the next run
		return false, c.save(*l)
	case errors.Is(err, errRateLimited), errors.Is(err, errToken):
		l.Pending = nil // refused before anything was done: tried again later
		return false, cmp.Or(c.save(*l), err)
	case (notApplied(err) || errors.Is(err, errTodoRefused)) && p.Field == fieldPlace:
		l.Pending = nil // only this move rests: the project may not take the issue's team
		return false, cmp.Or(c.save(*l), errMoveRefused)
	case notApplied(err), errors.Is(err, errTodoRefused):
		l.Pending, l.Notice = nil, noticeRefused
		return false, c.save(*l)
	}
	return false, err
}

// link brings one link up to date.
func (c *syncRun) link(ctx context.Context, l syncLink) error {
	choice := c.st.Choices[l.IssueID]
	switch {
	case choice == choiceUnlink:
		if err := c.end(l, noticeUnlinked); err != nil {
			return err
		}
		return c.answered(l.IssueID)
	case choice == choiceAdd && l.Ended:
		l = relinked(l)
	case l.Ended:
		return c.answered(l.IssueID) // from a page drawn before it ended
	case choice == choiceRetry && l.Notice == noticeRefused:
		l.Notice = ""
	}
	if l.Notice == noticeRefused {
		return nil // waits for the owner
	}
	if l.TodoID == "" {
		row, ok, unsure := c.madeFor(l)
		l.Unsure = unsure
		if ok { // the answer was lost, the to-do is there: nothing to ask again
			l.TodoID, l.Pending, l.Tries = row.ID, nil, nil
			l.Persona = syncSide{Title: l.Linear.Title, Status: statusOpen}
			if err := c.save(l); err != nil {
				return err
			}
			if err := c.answered(l.IssueID); err != nil {
				return err
			}
			return c.note(ctx, l) // what differs is carried over from the next run on
		}
		if err := c.makeTodo(ctx, l); err != nil {
			return err
		}
		return c.answered(l.IssueID) // the hub makes one to-do per issue, however often it is asked
	}

	it, ok := c.issues[l.IssueID]
	if !ok || it.Trashed {
		var err error
		it, err = c.s.client().syncIssue(ctx, l.IssueID)
		creating := l.Pending != nil && l.Pending.Field == ""
		switch {
		case errors.Is(err, errNotFound) && creating && c.now.Sub(l.Pending.At) < syncSettle:
			return nil
		case errors.Is(err, errNotFound) && (creating || l.Identifier == ""):
			return c.makeIssue(ctx, l) // looked up and not there: made under the same ID
		case errors.Is(err, errNotFound):
			if err := c.end(l, noticeLinearDeleted); err != nil {
				return err
			}
			return c.answered(l.IssueID)
		case err != nil:
			return err
		}
	}
	if l.Identifier == "" {
		// The answer to its creation was lost, the issue is there. What was sent is the starting
		// point: an edit made in Linear since then is a change like any other.
		c.adopt(&l, it)
		l.Linear = syncSide{Title: l.Persona.Title, Status: statusOpen}
		if err := c.save(l); err != nil {
			return err
		}
		c.s.record(ctx, l, "create", l.Persona.Title)
	}
	linear := c.linearSide(it)
	if linear.Status == "" {
		linear.Status = l.Linear.Status
	}

	row, ok := c.rows[l.TodoID]
	if !ok {
		quiet := l.Persona.Status != statusOpen && linear.Title == l.Linear.Title && linear.Status == l.Linear.Status
		if quiet && l.Pending == nil && choice == "" {
			return nil // long closed on both sides
		}
		var err error
		row, err = c.s.hub.Get(ctx, l.TodoID)
		switch {
		case errors.Is(err, errTodoGone):
			if err := c.end(l, noticePersonaDeleted); err != nil {
				return err
			}
			return c.answered(l.IssueID)
		case isCanceled(err):
			return err
		case err != nil:
			c.soft = err
			return nil
		}
	}
	persona := c.personaSide(row)
	placed := c.placed(&l, row, it)
	l.Task, l.Working = !row.personal(), false
	l.Identifier, l.URL, l.TeamID = it.Identifier, linearURL(it.URL), it.Team.ID

	if p := l.Pending; p != nil {
		if p.Field == fieldPlace && !placed {
			return nil
		}
		cur, base, source := linear, &l.Linear, &l.Persona
		if p.Side == fromPersona {
			cur, base, source = persona, &l.Persona, &l.Linear
		}
		if cur.get(p.Field) == p.Value {
			base.set(p.Field, p.Value)
			source.set(p.Field, p.Source)
			l.Pending = nil
			if p.Field == fieldPlace {
				c.seen(&l, row, it)
			}
			if err := c.save(l); err != nil {
				return err
			}
			if p.Side == fromLinear {
				c.s.record(ctx, l, p.Field, c.words(p.Field, p.Value))
			}
		} else if c.now.Sub(p.At) < syncSettle {
			return nil
		}
		l.Pending = nil
	}
	fields := []string{fieldTitle, fieldStatus}
	if placed {
		fields = append(fields, fieldPlace)
	}
	for _, field := range fields {
		if err := c.field(ctx, &l, field, persona.get(field), linear.get(field), choice, row, it); err != nil {
			return err
		}
		if l.Ended || l.Notice == noticeRefused {
			return c.answered(l.IssueID)
		}
	}
	if placed {
		c.seen(&l, row, it)
	}
	l.Persona.Version, l.Linear.Version = persona.Version, linear.Version
	if err := c.save(l); err != nil {
		return err
	}
	if err := c.answered(l.IssueID); err != nil {
		return err
	}
	return c.note(ctx, l)
}

// field compares one field with what each side held last and carries a change across.
func (c *syncRun) field(ctx context.Context, l *syncLink, field, persona, linear, choice string, row todoRow, it syncIssue) error {
	settled := func() {
		l.Persona.set(field, persona)
		l.Linear.set(field, linear)
		delete(l.Conflicts, field)
		delete(l.Hints, field)
		if field == fieldTitle && l.Notice == noticeHeld {
			l.Notice = ""
		}
		if field == fieldPlace {
			l.Refused = nil
		}
	}
	mine, theirs := persona != l.Persona.get(field), linear != l.Linear.get(field)
	if persona == linear || !mine && !theirs {
		settled()
		return nil
	}
	outside := field == fieldPlace && (persona == placeOutside || linear == placeOutside)
	if outside && (persona == placeOutside || persona == "") && (linear == placeOutside || linear == "") {
		settled() // neither is in a bound place
		return nil
	}
	now := syncDiffer{Persona: persona, Linear: linear}
	shown, waiting := l.Conflicts[field]
	if !waiting {
		shown, waiting = l.Hints[field]
	}
	keep := ""
	if waiting && shown == now { // the owner answered these very values
		keep, _ = strings.CutSuffix(choice, ":"+field)
	}
	conflict := mine && theirs
	// The hub clears the direction of its to-dos when it ends, and leaves no trace of that once it
	// is current again. So a to-do without one says nothing about the owner's will.
	cleared := field == fieldPlace && mine && !theirs && persona == ""
	refused := field == fieldPlace && l.Refused != nil && *l.Refused == now
	switch {
	case field == fieldPlace && keep == choiceKeep:
		settled()
		return nil
	case outside: // one side has no counterpart to move the other to: only shown
	case keep == "" && (cleared || refused): // waits for the owner
	case keep == choicePersona || keep != choiceLinear && mine && !theirs:
		if err := c.toLinear(ctx, l, field, persona, linear, row, settled); !errors.Is(err, errMoveRefused) {
			return err
		}
		l.Refused = &now
	case keep == choiceLinear && !l.Task || !conflict && !l.Task && !(field == fieldStatus && linear == statusCancelled):
		// Linear's change alone, or the owner's choice of it. A canceled issue is only shown:
		// a checklist has no such state.
		done, err := c.toPersona(ctx, l, field, linear, persona, keep == choiceLinear, it, settled)
		if errors.Is(err, errMoveRefused) {
			l.Refused = &now
		} else if done || err != nil || l.Ended || l.Notice == noticeRefused {
			return err
		}
	}
	into, from := &l.Hints, l.Conflicts
	if conflict {
		into, from = &l.Conflicts, l.Hints
	}
	delete(from, field)
	if *into == nil {
		*into = map[string]syncDiffer{}
	}
	(*into)[field] = now
	return nil
}

func (c *syncRun) toLinear(ctx context.Context, l *syncLink, field, value, linear string, row todoRow, settled func()) error {
	input := map[string]any{}
	if field == fieldTitle {
		if value == "" || !mayLeave(value) {
			l.Notice = noticeHeld
			return nil
		}
		input["title"] = value
	} else if field == fieldPlace {
		input["projectId"] = nullable(value)
	} else {
		id, err := c.stateFor(ctx, l.TeamID, value)
		if err != nil {
			return err
		}
		if id == "" {
			l.Notice = noticeRefused
			return c.save(*l)
		}
		input["stateId"] = id
	}
	// Read again just before writing: Linear has no conditional update, and an edit made since the
	// run began must become a conflict, not disappear.
	it, err := c.s.client().syncIssue(ctx, l.IssueID)
	if errors.Is(err, errNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if side := c.linearSide(it); side.Status != "" && side.get(field) != linear {
		return nil
	}
	var got syncIssue
	done, err := c.send(ctx, l, syncPending{Side: fromLinear, Field: field, Value: value, Source: value}, func() (err error) {
		got, err = c.s.client().syncUpdate(ctx, l.IssueID, input)
		return err
	})
	if !done || err != nil {
		return err
	}
	settled()
	l.Linear.set(field, c.linearSide(got).get(field)) // as Linear keeps it
	if field == fieldPlace {
		c.seen(l, row, got)
	}
	if err := c.save(*l); err != nil {
		return err
	}
	c.s.record(ctx, *l, field, c.words(field, value))
	return nil
}

// toPersona writes to the owner's checklist only. done is false when the to-do turned out to
// have work handed over, or someone else renamed the issue: then the change is shown, not made.
func (c *syncRun) toPersona(ctx context.Context, l *syncLink, field, value, persona string, chosen bool, it syncIssue, settled func()) (bool, error) {
	source := value
	var title *string
	var finished *bool
	if field == fieldTitle {
		if value == "" {
			return false, nil
		}
		title = &value
		// The to-do may carry the hub's mark of the owner's own request, which an Agent that is
		// handed it later trusts. A teammate's words get there only if the owner takes them.
		if !chosen {
			mine, err := c.s.client().renamedByMe(ctx, l.IssueID, value)
			if err != nil || !mine {
				return false, err
			}
		}
	} else if field == fieldPlace {
		if value != "" && c.places.direction[value] == "" {
			return false, nil
		}
	} else {
		finished = ptr(value != statusOpen)
		if *finished {
			value = statusDone
		}
	}
	open, err := c.s.hub.OpenWork(ctx, l.TodoID)
	if err != nil || open {
		l.Working = open
		return false, err
	}
	// As in toLinear: what changed since the run began is looked at in the next one.
	row, err := c.s.hub.Get(ctx, l.TodoID)
	if errors.Is(err, errTodoGone) || err == nil && (c.personaSide(row).get(field) != persona || !row.personal()) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	done, err := c.send(ctx, l, syncPending{Side: fromPersona, Field: field, Value: value, Source: source}, func() error {
		if field == fieldPlace {
			return c.s.hub.File(ctx, row, c.places.direction[value])
		}
		return c.s.hub.UpdatePersonal(ctx, row, title, finished)
	})
	if !done || err != nil {
		return false, err
	}
	settled()
	l.Persona.set(field, value)
	if field == fieldPlace {
		moved := row
		moved.DirectionID = c.places.direction[value]
		c.seen(l, moved, it)
	}
	return true, c.save(*l)
}

// stateFor is the team's first workflow state for a status; "" when it has none.
func (c *syncRun) stateFor(ctx context.Context, teamID, status string) (string, error) {
	if c.teams == nil {
		teams, err := c.s.teams(ctx)
		if err != nil {
			return "", err
		}
		c.teams = teams
	}
	kinds := []string{"unstarted", "backlog", "triage", "started"}
	switch status {
	case statusDone:
		kinds = []string{"completed"}
	case statusCancelled:
		kinds = []string{"canceled"}
	}
	moves := stateMoves(c.teams)[teamID]
	for _, kind := range kinds {
		for _, m := range moves {
			if m.Type == kind {
				return m.ID, nil
			}
		}
	}
	return "", nil
}

func (c *syncRun) adopt(l *syncLink, it syncIssue) {
	l.Identifier, l.URL, l.TeamID, l.Pending = it.Identifier, linearURL(it.URL), it.Team.ID, nil
	l.Linear = issueSide(it)
}

// makeIssue creates the issue of a link that has only its to-do, under the ID the link holds.
func (c *syncRun) makeIssue(ctx context.Context, l syncLink) error {
	row, ok := c.rows[l.TodoID]
	if !ok {
		var err error
		if row, err = c.s.hub.Get(ctx, l.TodoID); errors.Is(err, errTodoGone) {
			return c.end(l, noticePersonaDeleted)
		} else if err != nil {
			c.soft = err
			return nil
		}
	}
	if c.places.held[row.DirectionID] {
		return nil // its project is out of reach for now
	}
	title := row.side().Title
	if title == "" || !mayLeave(row.Title) || !mayLeave(title) {
		l.Notice = noticeHeld
		l.Pending = nil
		return c.save(l)
	}
	// Not there under this ID, so it goes where the settings say now, whatever they said before.
	l.Notice, l.Task, l.TeamID = "", !row.personal(), c.st.TeamID
	text := "Persona: " + todoLink(row.ID)
	if c.st.Notes && !l.Task {
		if note := syncNote(row.Notes); note != "" {
			text = note + "\n\n" + text
		}
	}
	// An issue starts open; a to-do already closed is carried over as a change after this.
	l.Persona = syncSide{Title: title, Status: statusOpen, Version: row.side().Version}
	l.Placed, l.Dir, l.Project = true, row.DirectionID, c.places.project[row.DirectionID]
	var it syncIssue
	done, err := c.send(ctx, &l, syncPending{Side: fromLinear, Value: title}, func() (err error) {
		it, err = c.s.client().syncCreate(ctx, l.IssueID, l.TeamID, l.Project, title, text)
		return err
	})
	if !done || err != nil {
		return err
	}
	c.adopt(&l, it)
	if err := c.save(l); err != nil {
		return err
	}
	c.s.record(ctx, l, "create", title+"\n\n"+text)
	return c.note(ctx, l)
}

// words is a field's value as a person reads it.
func (c *syncRun) words(field, value string) string {
	if field == fieldPlace {
		return c.places.name[value]
	}
	return value
}

// record adds a write to the ledger, after the link's new state is saved: a write is then
// recorded once, and in the worst case, a stop between the two, not at all.
func (s *todoSync) record(ctx context.Context, l syncLink, what, text string) {
	if s.sent != nil {
		s.sent(ctx, l, what, text)
	}
}

// issueNotes are the notes of a to-do made for an issue. They also tell it from the owner's own.
func issueNotes(l syncLink) string { return strings.TrimSpace("Linear " + l.Identifier + "\n" + l.URL) }

// couldBe reports whether a to-do can be the one the hub made for a link: a personal item with
// the notes the sync wrote, made no earlier than the hub was first asked. The rest only looks
// like it.
func (l syncLink) couldBe(row todoRow) bool {
	return l.TodoID == "" && len(l.Tries) > 0 && l.named(row) && row.personal() && !row.OwnerRequested &&
		!row.CreatedAt.Before(l.Tries[0].Add(-5*time.Second))
}

func (l syncLink) named(row todoRow) bool {
	return l.Identifier != "" && strings.TrimSpace(row.Notes) == issueNotes(l)
}

// madeFor finds the to-do the hub made for a link when its answer was lost. It must be the only
// one it can be: linking the wrong one would write its title over the issue's. unsure reports
// that something looks like it; then, and whenever the list is incomplete, the hub, which makes one to-do per issue, is asked again.
func (c *syncRun) madeFor(l syncLink) (found todoRow, ok, unsure bool) {
	n := 0
	for _, row := range c.rows {
		if c.taken(row.ID) || !l.named(row) {
			continue
		}
		unsure = true
		if l.couldBe(row) {
			found, n = row, n+1
		}
	}
	if n != 1 || c.partial { // the one it made may be among those left out
		return todoRow{}, false, unsure
	}
	return found, true, false
}

func (c *syncRun) taken(todoID string) bool {
	for _, l := range c.st.Links {
		if l.TodoID == todoID {
			return true
		}
	}
	return false
}

// waiting reports a link whose to-do the hub has not confirmed.
func (c *syncRun) waiting() bool {
	for _, l := range c.st.Links {
		if l.TodoID == "" && !l.Ended {
			return true
		}
	}
	return false
}

// lookalike reports an item with the notes of some issue's to-do that is not that to-do, or
// cannot be told from it. It is not synced by itself; the tab names it, and it can be picked.
func (c *syncRun) lookalike(row todoRow) bool {
	for _, l := range c.st.Links {
		if l.named(row) {
			return true
		}
	}
	return false
}

// ours reports a to-do this sync made, or may have made, for an issue: it is no new idea. The
// notes say so. While an answer is missing the owner may have rewritten them; then it is taken
// for ours if it still has the title, or if it was edited and appeared just as the hub was
// asked. An item of the owner's that fits waits, too, until the hub answers or the owner takes
// the link apart and picks it: better late than twice.
func (c *syncRun) ours(row todoRow) bool {
	if row.OwnerRequested {
		return false // the hub never marks what an extension made
	}
	for _, l := range c.st.Links {
		if l.couldBe(row) {
			return true
		}
		if l.TodoID != "" || l.Ended && l.Notice != noticeUnlinked {
			continue
		}
		asked := slices.ContainsFunc(l.Tries, func(at time.Time) bool {
			return row.CreatedAt.After(at.Add(-5*time.Second)) && row.CreatedAt.Before(at.Add(time.Minute))
		})
		if asked && row.UpdatedAt.After(row.CreatedAt) || !l.Ended && row.side().Title == l.Linear.Title && !row.CreatedAt.Before(l.CreatedAt.Add(-time.Minute)) {
			return true
		}
	}
	return false
}

// makeTodo creates the to-do of a link that has only its issue. Linear's title is kept as
// plain data; its description and comments are not copied.
func (c *syncRun) makeTodo(ctx context.Context, l syncLink) error {
	id := ""
	if len(l.Tries) >= syncTriesMost { // the first one stays: nothing older can be its to-do
		l.Tries = slices.Delete(l.Tries, 1, 2)
	}
	l.Tries = append(l.Tries, c.s.now().UTC())
	done, err := c.send(ctx, &l, syncPending{Side: fromPersona, Value: l.Linear.Title}, func() (err error) {
		id, err = c.s.hub.CreateFromIssue(ctx, l.IssueID, l.Linear.Title, issueNotes(l))
		return err
	})
	if !done || err != nil {
		return err
	}
	l.TodoID, l.Tries, l.Unsure, l.Persona = id, nil, false, syncSide{Title: l.Linear.Title, Status: statusOpen}
	if err := c.save(l); err != nil {
		return err
	}
	return c.note(ctx, l)
}

// note leaves the link on the other side too. Both calls change nothing when repeated, and the
// link holds without them, so a refusal is not a fault.
func (c *syncRun) note(ctx context.Context, l syncLink) error {
	if l.Noted || l.TodoID == "" || l.Identifier == "" {
		return nil
	}
	if c.s.store.generation() != c.gen {
		return errSyncStopped
	}
	var err error
	if (l.From == fromLinear || l.Paired) && !l.Attached { // an issue made in Linear does not name the to-do yet
		err = c.s.client().syncAttach(ctx, l.IssueID, todoLink(l.TodoID))
		if err == nil || errors.Is(err, errRejected) {
			l.Attached = true // done, or refused for good
			if err := c.save(l); err != nil {
				return err
			}
		}
		if err == nil {
			c.s.record(ctx, l, "link", todoLink(l.TodoID))
		}
	}
	if l.From == fromPersona && (err == nil || errors.Is(err, errRejected)) {
		err = c.s.hub.NoteLink(ctx, l.TodoID, l.IssueID, strings.TrimSpace(l.Identifier+" "+l.URL))
	}
	switch {
	case errors.Is(err, errRateLimited), errors.Is(err, errToken):
		return err
	case err == nil, notApplied(err), errors.Is(err, errTodoRefused):
		l.Noted = true
		return c.save(l)
	}
	c.soft = err
	return nil
}

// relinked opens a link the owner had taken apart. What differs now is theirs to settle.
func relinked(l syncLink) syncLink {
	l.Ended, l.Notice = false, ""
	l.Persona, l.Linear, l.Placed, l.Refused = syncSide{}, syncSide{}, false, nil
	return l
}

// added links what is new: what the owner picked, then, in automatic mode, their new to-dos
// and new issues.
func (c *syncRun) added(ctx context.Context, list []todoRow, fresh []syncIssue) error {
	if err := c.dropHeld(); err != nil {
		return err
	}
	byTodo := map[string]syncLink{}
	for _, l := range c.st.Links {
		if l.TodoID != "" && (!l.Ended || byTodo[l.TodoID].IssueID == "") {
			byTodo[l.TodoID] = l
		}
	}
	if err := c.chosenIssues(ctx); err != nil && !errors.Is(err, errSyncFailing) {
		return err
	}
	c.failed = 0 // what was picked by hand holds up only itself
	if err := c.chosenTodos(ctx, byTodo); err != nil && !errors.Is(err, errSyncFailing) {
		return err
	}
	c.failed = 0
	if c.st.Mode != syncAuto {
		return nil
	}
	alike := map[string]string{}
	var ideas []todoRow
	titles := map[string]int{}
	for _, row := range list {
		if _, linked := byTodo[row.ID]; !linked && row.ownersIdea(c.st.Since, c.st.Checklist) && row.side().Title != "" && !c.ours(row) {
			if row.source == sourceTask && len(c.st.Links) > 0 { // the task list leaves out the notes a lookalike is told by
				full, err := c.s.hub.Get(ctx, row.ID)
				if err != nil {
					titles[row.side().Title]++ // still one of two with this title, whatever it is
					if err := c.stepOver(err); err != nil {
						return err
					}
					continue
				}
				row = full
			}
			if c.lookalike(row) {
				alike[row.ID] = row.side().Title
				continue
			}
			ideas = append(ideas, row)
			titles[row.side().Title]++
		}
	}
	if !maps.Equal(alike, c.st.Alike) {
		if err := c.update(func(st *syncState) { st.Alike = alike }); err != nil {
			return err
		}
	}
	slices.SortFunc(ideas, func(a, b todoRow) int { return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID)) })
	issueTitles := map[string][]syncIssue{}
	for _, it := range fresh {
		if _, linked := c.st.Links[it.ID]; !linked {
			issueTitles[syncTitle(it.Title)] = append(issueTitles[syncTitle(it.Title)], it)
		}
	}
	made := 0
	for _, row := range ideas {
		// The same idea noted on both sides by hand: link the two instead of doubling them.
		if same := issueTitles[row.side().Title]; len(same) == 1 && titles[row.side().Title] == 1 {
			l := syncLink{IssueID: same[0].ID, TodoID: row.ID, From: fromPersona, Paired: true, Placed: true, Task: !row.personal(), Persona: row.side(), CreatedAt: c.now.UTC()}
			c.adopt(&l, same[0])
			if err := c.room(); err != nil {
				return err
			}
			if err := c.save(l); err != nil {
				return err
			}
			if err := c.note(ctx, l); err != nil {
				return err
			}
			continue
		}
		if made == syncCreatesMost {
			break
		}
		sent, err := c.fromTodo(ctx, row)
		if sent {
			made++
		}
		if err := c.stepOver(err); err != nil {
			return err
		}
	}
	made = 0
	for _, it := range fresh {
		if _, linked := c.st.Links[it.ID]; linked {
			continue
		}
		if made == syncCreatesMost {
			break
		}
		made++
		if err := c.stepOver(c.fromIssue(ctx, it)); err != nil {
			return err
		}
	}
	return nil
}

// chosenIssues makes to-dos of the issues the owner chose.
func (c *syncRun) chosenIssues(ctx context.Context) error {
	for _, id := range slices.Sorted(maps.Keys(c.st.Choices)) {
		if _, linked := c.st.Links[id]; linked {
			continue
		}
		if c.st.Choices[id] == choiceAdd {
			it, err := c.s.client().syncIssue(ctx, id)
			if err != nil && !errors.Is(err, errNotFound) {
				if err := c.stepOver(err); err != nil {
					return err
				}
				continue
			}
			if err == nil && syncTitle(it.Title) != "" {
				if err := c.fromIssue(ctx, it); err != nil {
					if err := c.stepOver(err); err != nil {
						return err
					}
					if _, linked := c.st.Links[id]; !linked {
						continue
					}
				}
			}
		}
		if err := c.answered(id); err != nil {
			return err
		}
	}
	return nil
}

// chosenTodos makes issues of the to-dos the owner picked.
func (c *syncRun) chosenTodos(ctx context.Context, byTodo map[string]syncLink) error {
	for _, id := range c.st.Picks {
		done, failure := c.pick(ctx, id, byTodo[id])
		if done {
			if err := c.update(func(st *syncState) {
				st.Picks = slices.DeleteFunc(st.Picks, func(p string) bool { return p == id })
			}); err != nil {
				return err
			}
		}
		byTodo[id] = syncLink{TodoID: id, IssueID: "picked"}
		if errors.Is(failure, errTodoLater) && ctx.Err() == nil {
			c.soft = failure // the hub cannot tell of this one yet; that says nothing of the next
			continue
		}
		if err := c.stepOver(failure); err != nil {
			return err
		}
	}
	return nil
}

// pick links a to-do the owner chose. done is false while the choice still stands: the to-do
// cannot be read yet, or its title is held back until it is reworded.
func (c *syncRun) pick(ctx context.Context, id string, l syncLink) (done bool, err error) {
	if l.IssueID != "" && !l.Ended {
		return true, nil
	}
	row, ok := c.rows[id]
	if !ok {
		if row, err = c.s.hub.Get(ctx, id); errors.Is(err, errTodoGone) {
			return true, nil
		} else if err != nil {
			return false, err
		}
	}
	if l.IssueID == "" {
		for _, old := range c.st.Links { // taken apart before the hub had answered: this is its to-do
			if old.Ended && old.couldBe(row) {
				old = relinked(old)
				old.TodoID, old.Tries, old.Unsure = row.ID, nil, false
				return true, c.save(old)
			}
		}
	}
	if l.IssueID == "" && c.waiting() && c.ours(row) {
		return false, nil // its issue is known, its link is about to be
	}
	if l.IssueID != "" { // linked before: its issue may be there still, or again
		_, err := c.s.client().syncIssue(ctx, l.IssueID)
		if err == nil {
			return true, c.save(relinked(l))
		} else if !errors.Is(err, errNotFound) {
			return false, err
		}
	}
	sent, err := c.fromTodo(ctx, row)
	return sent || row.side().Status != statusOpen, err
}

// dropHeld forgets held titles that no longer wait: reworded, closed, or gone.
func (c *syncRun) dropHeld() error {
	old := slices.DeleteFunc(slices.Collect(maps.Keys(c.st.Held)), func(id string) bool {
		row, ok := c.rows[id]
		return ok && row.side().Status == statusOpen && (!mayLeave(row.Title) || row.side().Title == "")
	})
	if len(old) == 0 {
		return nil
	}
	return c.update(func(st *syncState) {
		for _, id := range old {
			delete(st.Held, id)
		}
	})
}

func (c *syncRun) room() error {
	if len(c.st.Links) >= syncLinksMost {
		return errSyncFull
	}
	return nil
}

// fromTodo makes the issue of a to-do. sent is false when its title is held back, or it waits
// for its project.
func (c *syncRun) fromTodo(ctx context.Context, row todoRow) (sent bool, err error) {
	if c.places.held[row.DirectionID] {
		return false, nil
	}
	title := row.side().Title
	if title == "" || !mayLeave(row.Title) || !mayLeave(title) {
		if c.st.Held[row.ID] == title {
			return false, nil
		}
		return false, c.update(func(st *syncState) {
			if st.Held == nil || len(st.Held) >= 200 {
				st.Held = map[string]string{}
			}
			st.Held[row.ID] = title
		})
	}
	if err := c.room(); err != nil {
		return false, err
	}
	id := newUUID()
	err = c.makeIssue(ctx, syncLink{IssueID: id, TodoID: row.ID, From: fromPersona, CreatedAt: c.now.UTC()})
	_, saved := c.st.Links[id]
	return saved, err
}

func (c *syncRun) fromIssue(ctx context.Context, it syncIssue) error {
	if err := c.room(); err != nil {
		return err
	}
	l := syncLink{IssueID: it.ID, From: fromLinear, CreatedAt: c.now.UTC()}
	c.adopt(&l, it)
	l.Linear.Status = statusOpen // a new to-do is open; an issue closed already is carried over next
	l.Placed = true              // and in no direction: the issue's project is carried over next, too
	return c.makeTodo(ctx, l)
}

func todoLink(id string) string { return "persona://task/" + id }

// linearURL keeps a link only when it is Linear's own.
func linearURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !httpsLink(raw) || u.Hostname() != "linear.app" || len(raw) > 2000 {
		return ""
	}
	return raw
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
