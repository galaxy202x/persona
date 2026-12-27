package fleetinventory

import (
	"cmp"
	"context"
	"crypto/sha256"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/timelinewire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ToldHost is what a ToldBook asks of the manager. None of it is called with the book's lock held.
type ToldHost interface {
	// Evidence puts into e what each of ids, and every to-do it is hidden with, is judged by now. It reads memory only.
	Evidence(ids []string, e *ToldEvidence)
	// Dirs are the spaces of the directories each of sessions ever ran a to-do in, none for one that ran outside every space. One
	// that is known to have run nowhere is left out. It reads memory only.
	// A windowed host also checks durable bindings and reports incomplete evidence as an error.
	Dirs(sessions map[string]bool) (map[string][]string, error)
	// History are the conversations each of ids was written in.
	History(ctx context.Context, ids []string) (map[string][]string, error)
	// Judge says of each of ids whether extensions are shown it. One that cannot be told now is left out.
	Judge(ctx context.Context, ids []string) map[string]bool
	// ShownSpaces are the spaces whose to-dos extensions are shown, and whether the manager could read which they are. One left out
	// keeps them from extensions.
	ShownSpaces(ctx context.Context) (shown map[string]bool, read bool)
	// Cards are the to-dos the pending cards of machine name.
	Cards(machine string) []string
	// Retell tells the hub what Again says of machine, when it is not what the hub was told last.
	Retell(machine string)
	// Context ends with the manager. Nothing is judged or told after it.
	Context() context.Context
	// Later calls f once d is over.
	Later(d time.Duration, f func())
}

// ToldBook keeps which to-dos extensions may be told of by name on a computer's rows and cards (assistantwire.FleetSessions
// TodosTold, docs/extensions/extensions.md "Never shown to extensions"). A to-do is judged by its evidence: the conversations it
// came from and was written in, its runs and those of the agents that follow it up, and all that of the to-dos it is hidden
// with. The book keeps each verdict with the evidence it was made on, and names the to-do only while the evidence is the same.
// So one whose evidence changed is not named from then on, in the very list that brings the change; the hub is told so first
// (Changed), and the to-do is judged after.
// One that cannot be judged is not named, and tried again, later each time. The zero ToldBook is ready to use.
type ToldBook struct {
	mu     sync.Mutex
	judged map[string]toldVerdict       // by to-do
	rows   map[string][]string          // the to-dos the rows of a computer's last list are on
	kept   map[string]toldKept          // those its archived rows name
	at     int                          // raised with every change that may be of a verdict, and with every verdict
	spaces map[string]map[string]string // the sessions a computer lists, with the space each is in ("" none)
	noted  map[string]map[string]string // by conversation: the space each computer noted it in since the manager started ("" the assistant's own)
	feed   map[string]map[string]bool   // the conversations a to-do was written in, as far as they were read or written since
	said   map[string][]wireids.TodoID  // the to-dos a computer's rows and cards were last told to be named on
	shown  map[string]bool              // the spaces that keep nothing from extensions, as they were read last (nil: not known)
	rules  int                          // raised when the spaces, or what they keep from extensions, may have changed
	read   int                          // rules when they were read last
	unread bool                         // they could not be read, and are read again by themselves
	busy   bool                         // Changed's pass runs
	again  bool                         // and starts over: something changed since it began
}

type toldBasis [sha256.Size]byte

type toldVerdict struct {
	basis toldBasis
	shown bool
	tries int  // how often in a row it could not be told on this evidence: 0 for a verdict
	due   bool // and is to be tried again now
}

// toldKept are the to-dos a computer's archived rows name, which are many and seldom change: named are the ones that may be named,
// as worked out when the book was at at.
type toldKept struct {
	ids   []string
	named []wireids.TodoID
	at    int
}

// open reports whether a to-do with verdict v is to be judged on basis.
func (v toldVerdict) open(basis toldBasis) bool { return v.basis != basis || v.due }

const (
	toldJudgeTimeout = 20 * time.Second
	toldRetryAfter   = 2 * time.Second
	toldRetryMost    = 5 * time.Minute
	toldRulesAgain   = 10 * time.Second
	toldRulesTimeout = 2 * time.Second
)

// ToldEvidence is what to-dos are judged by, as the manager keeps it. ToldHost.Evidence fills it.
type ToldEvidence struct{ todos map[string]*toldTodo }

type toldTodo struct {
	conversations []string
	runs          []toldRun
	open          bool
	kin           []string
}

type toldRun struct {
	machine, session, space string
	placed, active          bool
}

// Todo is to-do id: whether its active runs are read (open), the conversations it names itself, and the to-dos it is hidden
// with, which kin gives. One the manager does not keep is not put in.
func (e *ToldEvidence) Todo(id string, open bool, conversations []string, kin func(id string, each func(string))) {
	if e.todos == nil {
		e.todos = map[string]*toldTodo{}
	}
	t := &toldTodo{conversations: conversations, open: open}
	kin(id, func(k string) { t.kin = append(t.kin, k) })
	e.todos[id] = t
}

// Run is a run to-do id ever had, which Todo put in: whether it keeps the directory it started in (placed), and the space
// that one is in.
func (e *ToldEvidence) Run(id, machine, session, space string, placed, active bool) {
	t := e.todos[id]
	t.runs = append(t.runs, toldRun{machine: machine, session: session, space: space, placed: placed, active: active})
}

// RowTodos are the to-dos lists' rows name (proto.Session TodoIDs), each once.
func RowTodos(lists ...[]proto.Session) []string {
	seen := map[string]bool{}
	for _, list := range lists {
		for i := range list {
			for _, id := range list[i].TodoIDs() {
				seen[id] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// ReadBy are rows as an extension reads them, about no to-do it is not shown: hidden says which of ids it is not. Any other reader
// reads them as they are.
func ReadBy(extension bool, rows []proto.Session, hidden func(ids []string) map[string]bool) []proto.Session {
	ids := RowTodos(rows)
	if !extension || len(ids) == 0 {
		return rows
	}
	not := hidden(ids)
	for i := range rows {
		rows[i], _ = rows[i].WithTodos(func(id string) bool { return !not[id] })
	}
	return rows
}

// Named are the to-dos extensions may be told of by name on the rows of machine's list, which name the to-dos of todos, on its
// archived rows, which name those of archived, and on its pending cards. One not judged on what is known now is left out, and
// judged beside the caller.
func (b *ToldBook) Named(h ToldHost, machine string, todos, archived []string) []wireids.TodoID {
	b.mu.Lock()
	if b.rows == nil {
		b.rows, b.kept = map[string][]string{}, map[string]toldKept{}
	}
	if b.rows[machine] = todos; len(todos) == 0 {
		delete(b.rows, machine)
	}
	if !slices.Equal(b.kept[machine].ids, archived) {
		b.kept[machine] = toldKept{ids: archived, at: -1}
	}
	b.mu.Unlock()
	return b.nameable(h, machine, true)
}

// Again is Named for the list machine had last, worked out now.
func (b *ToldBook) Again(h ToldHost, machine string) []wireids.TodoID {
	return b.nameable(h, machine, false)
}

// nameable is Named and Again. A list that goes out (listed) takes what was last said of the archived rows, which name thousands of
// to-dos on a machine in use for months, when nothing changed since that a verdict goes by, and also while a pass is on its way
// that tells the hub what is no longer so: the hub names it until then in any case. What its other rows and cards name is worked
// out now.
func (b *ToldBook) nameable(h ToldHost, machine string, listed bool) []wireids.TodoID {
	cards := h.Cards(machine)
	b.mu.Lock()
	ids, kept, at := slices.Concat(b.rows[machine], cards), b.kept[machine], b.at
	known := kept.at == at || listed && b.busy && kept.at >= 0
	b.mu.Unlock()
	named, open := b.now(h, ids)
	if !known && len(kept.ids) > 0 {
		var more bool
		kept.named, more = b.now(h, kept.ids)
		kept.at, open = at, open || more
	}
	live := map[wireids.TodoID]bool{}
	for _, id := range ids {
		live[wireids.TodoID(id)] = true
	}
	for _, id := range kept.named {
		if !live[id] {
			named = append(named, id)
		}
	}
	slices.Sort(named)
	b.mu.Lock()
	if !known && len(kept.ids) > 0 && slices.Equal(b.kept[machine].ids, kept.ids) {
		b.kept[machine] = kept
	}
	if b.said == nil {
		b.said = map[string][]wireids.TodoID{}
	}
	if b.said[machine] = named; len(named) == 0 {
		delete(b.said, machine)
	}
	open = open || b.at != at // it may not have been so any more, and a pass that began meanwhile knew nothing of it
	b.mu.Unlock()
	if open {
		b.Changed(h)
	}
	return named
}

// now are those of ids that may be named, and whether one is to be judged.
func (b *ToldBook) now(h ToldHost, ids []string) (named []wireids.TodoID, open bool) {
	bases := b.bases(h, ids)
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, basis := range bases {
		switch v := b.judged[id]; {
		case v.open(basis):
			open = true
		case v.shown:
			named = append(named, wireids.TodoID(id))
		}
	}
	return named, open
}

// Card is called when a card of machine that names the to-dos ids goes to the hub: it tells the hub which of them extensions may be
// told of by name, unless the hub knows, as it does of a to-do on a session's row. The user's apps wait for the card, so nothing
// waits for this: the hub sends the extensions a card again that reads otherwise once it is told.
func (b *ToldBook) Card(h ToldHost, machine string, ids []string) {
	if len(ids) == 0 || h.Context().Err() != nil {
		return
	}
	open, tell := false, false
	bases := b.bases(h, ids)
	b.mu.Lock()
	for _, id := range ids {
		basis, kept := bases[id]
		open = open || kept && b.judged[id].basis != basis
		tell = tell || kept && b.judged[id].basis == basis && b.judged[id].shown && !slices.Contains(b.said[machine], wireids.TodoID(id))
	}
	b.mu.Unlock()
	if open {
		b.Changed(h) // which judges what the pending cards name
	}
	if tell {
		go h.Retell(machine)
	}
}

// Changed is called after anything a to-do is judged by may have changed. The hub is told at once what may no longer be named;
// what changed is judged then, and the hub is told what may be named again.
func (b *ToldBook) Changed(h ToldHost) {
	stopped := h.Context().Err() != nil
	b.mu.Lock()
	defer b.mu.Unlock()
	b.at++
	if b.again = true; !b.busy && !stopped {
		b.busy = true
		go b.settle(h)
	}
}

func (b *ToldBook) settle(h ToldHost) {
	ctx := h.Context()
	for {
		b.mu.Lock()
		if ctx.Err() != nil || !b.again {
			b.busy = false
			b.mu.Unlock()
			return
		}
		b.again = false
		b.mu.Unlock()
		b.pass(ctx, h)
	}
}

// pass tells the hub what may no longer be named, judges what is not judged on what is known now, and tells the hub what of it
// may be named.
func (b *ToldBook) pass(ctx context.Context, h ToldHost) {
	b.readRules(ctx, h)
	if open := b.compare(ctx, h); len(open) > 0 && ctx.Err() == nil {
		b.judge(ctx, h, open)
		b.compare(ctx, h) // with what each computer lists by then
	}
}

// readRules takes which spaces keep nothing from extensions, when that may have changed since it was read. While it cannot be read
// every space may keep something, and it is read again later.
func (b *ToldBook) readRules(ctx context.Context, h ToldHost) {
	b.mu.Lock()
	known, rules := (b.shown != nil || b.unread) && b.read == b.rules, b.rules
	b.mu.Unlock()
	if known { // or not to be read before it is time
		return
	}
	reading, cancel := context.WithTimeout(ctx, toldRulesTimeout)
	shown, read := h.ShownSpaces(reading)
	cancel()
	b.mu.Lock()
	if !read {
		shown = nil
	}
	if b.read = rules; !maps.Equal(b.shown, shown) || read != (b.shown != nil) {
		b.shown = shown
		b.at++ // what archived rows name was worked out by the ones before
	}
	later := !read && !b.unread && ctx.Err() == nil
	b.unread = b.unread || later
	b.mu.Unlock()
	if later {
		h.Later(toldRulesAgain, func() {
			b.mu.Lock()
			b.unread = false
			b.mu.Unlock()
			b.Changed(h)
		})
	}
}

// compare has the hub told of each computer it was told otherwise of than what may be named now: of a to-do that may not be named,
// or not of one on its rows, archived rows or cards that may. It gives those of them that are to be judged on what is known now.
func (b *ToldBook) compare(ctx context.Context, h ToldHost) (open []string) {
	b.mu.Lock()
	at, rows, kept, said := b.at, maps.Clone(b.rows), maps.Clone(b.kept), maps.Clone(b.said)
	b.mu.Unlock()
	asked, on := map[string]bool{}, map[string][]string{} // each to-do, whether something is on it; and those of each computer
	for _, ids := range said {
		for _, id := range ids {
			asked[id.String()] = false
		}
	}
	for _, machine := range b.machines() {
		on[machine] = slices.Concat(rows[machine], h.Cards(machine), kept[machine].ids)
		for _, id := range on[machine] {
			asked[id] = true
		}
	}
	bases := b.bases(h, slices.Sorted(maps.Keys(asked)))
	b.mu.Lock()
	b.dropLocked(asked, bases)
	for id, basis := range bases {
		if asked[id] && b.judged[id].open(basis) {
			open = append(open, id)
		}
	}
	if len(open) == 0 && b.at == at { // all told: what archived rows name is worked out here, and not when a list goes out
		for machine, was := range kept {
			if now := b.kept[machine]; slices.Equal(now.ids, was.ids) {
				now.at, now.named = at, nil
				for _, id := range now.ids {
					if b.judged[id].shown {
						now.named = append(now.named, wireids.TodoID(id))
					}
				}
				b.kept[machine] = now
			}
		}
	}
	var tell []string
	for machine, ids := range on {
		told := map[string]bool{}
		for _, id := range b.said[machine] {
			told[id.String()] = true
		}
		if slices.ContainsFunc(b.said[machine], func(id wireids.TodoID) bool {
			_, known := asked[id.String()] // one named since is of a list that went by what is known now
			return known && !b.judged[id.String()].shown
		}) || slices.ContainsFunc(ids, func(id string) bool { return b.judged[id].shown && !told[id] }) {
			tell = append(tell, machine)
		}
	}
	b.mu.Unlock()
	slices.Sort(tell)
	for _, machine := range tell {
		if ctx.Err() == nil {
			h.Retell(machine)
		}
	}
	slices.Sort(open)
	return open
}

// dropLocked drops the verdicts that are of no use: those on other evidence than bases, which are of the to-dos asked, and those on
// to-dos nothing names by now.
func (b *ToldBook) dropLocked(asked map[string]bool, bases map[string]toldBasis) {
	var named map[string]bool // one may be named since
	for id, v := range b.judged {
		if _, was := asked[id]; was {
			if basis, kept := bases[id]; !kept || v.basis != basis {
				delete(b.judged, id)
			}
			continue
		}
		if named == nil {
			named = map[string]bool{}
			for _, ids := range b.rows {
				for _, id := range ids {
					named[id] = true
				}
			}
			for _, kept := range b.kept {
				for _, id := range kept.ids {
					named[id] = true
				}
			}
			for _, ids := range b.said { // a card's too
				for _, id := range ids {
					named[id.String()] = true
				}
			}
		}
		if !named[id] {
			delete(b.judged, id)
		}
	}
}

func (b *ToldBook) machines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(b.rows)+len(b.kept)+len(b.said)+len(b.spaces))
	out = slices.AppendSeq(slices.AppendSeq(out, maps.Keys(b.rows)), maps.Keys(b.kept))
	out = slices.AppendSeq(slices.AppendSeq(out, maps.Keys(b.said)), maps.Keys(b.spaces))
	slices.Sort(out)
	return slices.Compact(out)
}

// judge judges ids and keeps each verdict with the evidence of before, when it is the same after: evidence that changed
// meanwhile may or may not have been read, and so may the rules. One that could not be told is tried again by itself, later each
// time, however often its computers are listed meanwhile.
func (b *ToldBook) judge(ctx context.Context, h ToldHost, ids []string) {
	b.mu.Lock()
	rules := b.rules
	b.mu.Unlock()
	judging, cancel := context.WithTimeout(ctx, toldJudgeTimeout)
	defer cancel()
	var e ToldEvidence
	h.Evidence(ids, &e) // and the to-dos they are hidden with, whose history counts as well
	history, err := h.History(judging, slices.Sorted(maps.Keys(e.todos)))
	for id, conversations := range history {
		for _, c := range conversations {
			b.wrote(id, c)
		}
	}
	before, after, verdicts := b.bases(h, ids), map[string]toldBasis(nil), map[string]bool(nil)
	if after = before; err == nil {
		verdicts = h.Judge(judging, ids)
		after = b.bases(h, ids)
	}
	if ctx.Err() != nil {
		return
	}
	changed, untold := false, map[int][]string{} // by how often
	b.mu.Lock()
	if b.judged == nil {
		b.judged = map[string]toldVerdict{}
	}
	for _, id := range ids {
		show, told := verdicts[id]
		switch basis, kept := after[id]; {
		case !kept:
		case before[id] != basis || b.rules != rules:
			changed = true
		case !told:
			tries := 1
			if was := b.judged[id]; was.basis == basis {
				tries += was.tries
			}
			b.judged[id] = toldVerdict{basis: basis, tries: tries}
			untold[tries] = append(untold[tries], id)
		default:
			b.judged[id] = toldVerdict{basis: basis, shown: show}
		}
	}
	b.at++
	b.mu.Unlock()
	for tries, ids := range untold {
		h.Later(min(toldRetryAfter<<min(tries-1, 8), toldRetryMost), func() { b.retry(h, tries, ids) })
	}
	if changed {
		b.Changed(h)
	}
}

// retry judges those of ids again that could not be told the tries-th time in a row, and nothing since.
func (b *ToldBook) retry(h ToldHost, tries int, ids []string) {
	due := false
	b.mu.Lock()
	for _, id := range ids {
		if v, kept := b.judged[id]; kept && v.tries == tries {
			v.due, due = true, true
			b.judged[id] = v
		}
	}
	b.mu.Unlock()
	if due {
		b.Changed(h)
	}
}

// Listed takes the sessions machine lists, and the space of each: a run that went into a space, or out of one, since its last
// list changes what its to-dos are judged by, and so does one no longer listed whose directory is not known. It is called
// before Named for the list.
func (b *ToldBook) Listed(h ToldHost, machine string, list []proto.Session) {
	in := map[string]string{}
	for i := range list {
		in[list[i].SessionID] = spacework.RunSpace(list[i])
	}
	b.mu.Lock()
	was := b.spaces[machine]
	if b.spaces == nil {
		b.spaces = map[string]map[string]string{}
	}
	b.spaces[machine] = in
	b.mu.Unlock()
	if !maps.Equal(was, in) {
		b.Changed(h)
	}
}

// Noted: these conversations are noted in their spaces ("" the assistant's own).
func (b *ToldBook) Noted(h ToldHost, rows []db.ConversationSpace) {
	changed := false
	b.mu.Lock()
	if b.noted == nil {
		b.noted = map[string]map[string]string{}
	}
	for _, r := range rows {
		was, noted := b.noted[r.SessionID][r.MachineID]
		if changed = changed || !noted || was != r.Space; b.noted[r.SessionID] == nil {
			b.noted[r.SessionID] = map[string]string{}
		}
		b.noted[r.SessionID][r.MachineID] = r.Space
	}
	b.mu.Unlock()
	if changed {
		b.Changed(h)
	}
}

// Learned: these conversations are listed in their spaces and noted soon. Those in one count from now on.
func (b *ToldBook) Learned(h ToldHost, rows []db.ConversationSpace) {
	b.Noted(h, slices.DeleteFunc(slices.Clone(rows), func(r db.ConversationSpace) bool { return r.Space == "" }))
}

// Wrote: a line of kind about to-do id was written in conversation. Of the kinds a to-do's history has it counts.
func (b *ToldBook) Wrote(h ToldHost, kind, id, conversation string) {
	if slices.Contains(timelinewire.FeedKinds(), kind) && b.wrote(id, conversation) {
		b.Changed(h)
	}
}

// wrote reports whether the book did not know of it.
func (b *ToldBook) wrote(id, conversation string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if conversation == "" || b.feed[id][conversation] {
		return false
	}
	if b.feed == nil {
		b.feed = map[string]map[string]bool{}
	}
	if b.feed[id] == nil {
		b.feed[id] = map[string]bool{}
	}
	b.feed[id][conversation] = true
	return true
}

// RulesChanged: the spaces, or what they keep from extensions, may have changed. They are read again, and a to-do is judged again
// when one it has to do with keeps to-dos from extensions now and did not before, or the other way round.
func (b *ToldBook) RulesChanged(h ToldHost) {
	b.mu.Lock()
	b.rules++
	b.mu.Unlock()
	b.Changed(h)
}

// bases are the digests of what each of ids is judged by now. One the manager does not keep has none.
func (b *ToldBook) bases(h ToldHost, ids []string) map[string]toldBasis {
	if len(ids) == 0 {
		return nil
	}
	var e ToldEvidence
	h.Evidence(ids, &e)
	leaders := map[string]bool{} // the sessions written "machine/session"
	b.mu.Lock()
	for id, t := range e.todos {
		for _, c := range t.conversations {
			leaders[sessionOfRef(c)] = true
		}
		for c := range b.feed[id] {
			leaders[sessionOfRef(c)] = true
		}
	}
	b.mu.Unlock()
	var dirs map[string][]string
	if delete(leaders, ""); len(leaders) > 0 {
		var err error
		dirs, err = h.Dirs(leaders)
		if err != nil {
			return nil
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	own := make(map[string][]byte, len(e.todos)) // each to-do's own, once
	out := make(map[string]toldBasis, len(ids))
	alike := map[string]toldBasis{} // of to-dos hidden with one another, which are judged by the same
	for _, id := range ids {
		if e.todos[id] == nil {
			continue
		}
		if basis, done := alike[id]; done {
			out[id] = basis
			continue
		}
		// The to-dos it is hidden with, by id: the order they are found in says nothing.
		kin, seen := []string{id}, map[string]bool{id: true}
		for i := 0; i < len(kin); i++ {
			if t := e.todos[kin[i]]; t != nil {
				for _, k := range t.kin {
					if !seen[k] {
						seen[k], kin = true, append(kin, k)
					}
				}
			}
		}
		slices.Sort(kin)
		var all []byte
		for _, k := range kin {
			if own[k] == nil {
				own[k] = b.ownLocked(k, e.todos[k], dirs)
			}
			all = append(all, own[k]...)
		}
		out[id] = sha256.Sum256(all)
		for _, k := range e.todos[id].kin {
			if t := e.todos[k]; t != nil && slices.Contains(t.kin, id) {
				alike[k] = out[id]
			}
		}
	}
	return out
}

// ownLocked is what to-do id says for itself, written out. What says nothing against it is left out, so that it changes
// nothing: a conversation of the assistant's own, a run whose directory is in no space and that is listed in none, and a space that
// keeps nothing from extensions. dirs are the spaces leaders' sessions ran in.
func (b *ToldBook) ownLocked(id string, t *toldTodo, dirs map[string][]string) []byte {
	out := strconv.AppendQuote(nil, id)
	if t == nil {
		return out // not kept
	}
	put := func(kind byte, parts ...string) {
		out = append(out, kind)
		for _, p := range parts {
			out = strconv.AppendQuote(out, p)
		}
	}
	conversations := slices.AppendSeq(slices.Clone(t.conversations), maps.Keys(b.feed[id]))
	slices.Sort(conversations)
	for _, c := range slices.Compact(conversations) {
		session := cmp.Or(sessionOfRef(c), c)
		var against []string
		for _, space := range dirs[session] {
			if space = b.keepsLocked(space); space != "" {
				against = append(against, space)
			}
		}
		listed := b.listedIn(session)
		for _, spaces := range []map[string]string{b.noted[session], listed} {
			for machine, space := range spaces {
				if space = b.keepsLocked(space); space != "" {
					against = append(against, machine+" "+space)
				}
			}
		}
		if len(b.noted[session]) == 0 {
			against = append(against, "not noted")
			if _, ran := dirs[session]; !ran && session != c { // an agent whose list alone says where it is
				against = append(against, "ran nowhere")
				for machine := range listed {
					against = append(against, "listed on "+machine)
				}
			}
		}
		if slices.Sort(against); c != "" && len(against) > 0 {
			put('c', append(against, c)...)
		}
	}
	runs := slices.Clone(t.runs)
	slices.SortFunc(runs, func(x, y toldRun) int {
		return cmp.Or(cmp.Compare(x.machine, y.machine), cmp.Compare(x.session, y.session), cmp.Compare(x.space, y.space))
	})
	for _, r := range runs {
		space, listed := b.spaces[r.machine][r.session]
		space, started := b.keepsLocked(space), b.keepsLocked(r.space)
		switch {
		case !r.placed: // its row says all of it
			put('r', r.machine, r.session, space, strconv.FormatBool(listed))
		case started != "" || t.open && r.active && space != "":
			put('d', r.machine, r.session, started, space)
		}
	}
	return out
}

// keepsLocked is space when it may keep its to-dos from extensions, "" when it does not.
func (b *ToldBook) keepsLocked(space string) string {
	if b.shown[space] {
		return ""
	}
	return space
}

// listedIn are the spaces of session on the computers that list it.
func (b *ToldBook) listedIn(session string) map[string]string {
	out := map[string]string{}
	for machine, in := range b.spaces {
		if space, listed := in[session]; listed {
			out[machine] = space
		}
	}
	return out
}

// sessionOfRef is the session of a conversation written as "machine/session", "" for any other.
func sessionOfRef(ref string) string {
	for i := range len(ref) {
		if ref[i] == '/' {
			return ref[i+1:]
		}
	}
	return ""
}

// ShownSpaces are the spaces of tracks whose to-dos extensions are shown, as of says of each.
func ShownSpaces[T any](tracks []T, of func(T) (space string, shown bool)) map[string]bool {
	out := map[string]bool{}
	for _, t := range tracks {
		if space, shown := of(t); shown {
			out[space] = true
		}
	}
	return out
}

// Shown says of each of ids whether its verdict is shown. One without a verdict, or with untold, is left out.
func Shown[V comparable](ids []string, verdicts map[string]V, shown, untold V) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		if v, decided := verdicts[id]; decided && v != untold {
			out[id] = v == shown
		}
	}
	return out
}

// Steps are the to-dos that are steps, by the one they are steps of: those kept, and with one that is gone too those gone. One that is
// kept is judged by the steps it has now.
func Steps[K, G any](kept map[string]K, gone map[string]G, ofKept func(K) string, ofGone func(G) string) map[string][]string {
	steps := map[string][]string{}
	for id, t := range kept {
		if of := ofKept(t); of != "" {
			steps[of] = append(steps[of], id)
		}
	}
	for id, t := range gone {
		of := ofGone(t)
		_, step := kept[id]
		if _, parent := kept[of]; of != "" && !step && !parent {
			steps[of] = append(steps[of], id)
		}
	}
	return steps
}

// HoldGone is held with to-do id of gone, to be judged again. partOf is where a to-do says what it is a step of: when that is not gone
// with it, it was judged without this step, and stays so.
func HoldGone[T any](held, gone map[string]T, id string, partOf func(*T) *string) map[string]T {
	if held == nil {
		held = map[string]T{}
	}
	todo := gone[id]
	if _, too := gone[*partOf(&todo)]; !too {
		*partOf(&todo) = ""
	}
	held[id] = todo
	return held
}

// WithKin are the verdicts on ids, own being each one's, once each has the greatest of its own and of those kin gives for it,
// and theirs in turn. One own does not have is left out.
func WithKin[V cmp.Ordered](ids []string, own map[string]V, kin func(id string, each func(string))) map[string]V {
	out := maps.Clone(own)
	for changed := true; changed; {
		changed = false
		for _, id := range ids {
			v, ok := out[id]
			if !ok {
				continue
			}
			kin(id, func(k string) { v = max(v, out[k]) })
			if v != out[id] {
				out[id], changed = v, true
			}
		}
	}
	return out
}
