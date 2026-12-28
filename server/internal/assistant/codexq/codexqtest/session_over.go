package codexqtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// Manager is the part of a manager a session-over check drives besides its cards: the node's session list, the
// archive ledger, the node's connection, what the hub is told, and the periodic pass. The zero Manager drives
// nothing; build one with NewManager.
type Manager struct {
	sessions func(machine string, rows ...proto.Session)
	archive  func(context.Context, proto.Session, bool) error
	detach   func(machine string)
	snapshot func(context.Context) []proto.Interaction
	told     func(event string) []json.RawMessage
	sweep    func(context.Context)
	run      func(context.Context)
}

// NewManager is a manager's Manager: sessions has a machine's node list its sessions, archive writes a session's
// archive record or its restore, detach ends a machine's node connection, snapshot is the reconnect snapshot the
// hub gets, told the params of one kind of event the hub was told, and sweep the manager's periodic pass, which
// runs until its context ends. run gives the manager the context it runs under, before it does anything: what a
// manager scheduled for later, such as a debounced publish of its session list, does not run once that context
// ended, so a manager a check replaced does not go on acting on the store they share (SkipFleet.Stop).
func NewManager(sessions func(machine string, rows ...proto.Session), archive func(context.Context, proto.Session, bool) error,
	detach func(machine string), snapshot func(context.Context) []proto.Interaction, told func(event string) []json.RawMessage,
	sweep, run func(context.Context)) Manager {
	return Manager{sessions: sessions, archive: archive, detach: detach, snapshot: snapshot, told: told, sweep: sweep, run: run}
}

// The steps of a session-over sequence. A step that does not apply to the card's state is still sent where the
// manager must refuse or ignore it. An "-unsaved" step is its plain step and then the node's next session list,
// both while the store refuses to end a card.
const (
	overAnswer         = "answer"          // the owner picks an answer
	overBusy           = "busy"            // the node refuses the attempt before typing
	overDelivered      = "delivered"       // the node confirms the attempt
	overLost           = "lost"            // the attempt ends without a result
	overGone           = "gone"            // the node says the question is no longer open
	overTick           = "tick"            // the retry delay and the manager's periodic pass go by
	overList           = "list"            // the node lists the question
	overUnlist         = "unlist"          // the node's listing leaves the question out
	overUnlistUnsaved  = "unlist-unsaved"  // as unlist, while the store refuses to end a card
	overUnreadable     = "unreadable"      // the node lists the question, its rollout unreadable
	overReceipt        = "receipt"         // the node reports the question answered on the computer
	overExit           = "exit"            // the node lists the session as ended
	overExitUnsaved    = "exit-unsaved"    // as exit, while the store refuses to end a card
	overVanish         = "vanish"          // the node's session list leaves the session out
	overResume         = "resume"          // the node lists the session as running again
	overArchive        = "archive"         // the session is archived
	overArchiveUnsaved = "archive-unsaved" // as archive, while the store refuses to end a card
	overUnarchive      = "unarchive"       // the session's archive is restored
	overDetach         = "detach"          // the node's connection ends
	overRestart        = "restart"         // the manager restarts on the same store, and the node lists its sessions
	overRestartOffline = "restart-offline" // the manager restarts on the same store while the computer is offline
	// The manager restarts and its node's listing of the question reaches it before it restored its stored cards.
	overRestartListed = "restart-listed-first"
	// As the first step only (elsewhere nothing): another pass archives the session while the first listing is
	// saving the new card, right before the save is written or right after it, before the card is shown.
	overArchiveSaving = "archive-while-saving"
	overArchiveSaved  = "archive-once-saved"
)

// The facts a run of sequences must have reached, or it explored too little to mean anything.
const (
	reachExitEnds        = "an exited session ends its card"
	reachArchiveEnds     = "an archived session ends its listed card"
	reachEndsQueued      = "a session that is over ends a queued answer that waits to retry"
	reachEndsUnconfirmed = "a session that is over ends an unconfirmed answer"
	reachEndWaits        = "the end waits for the attempt at the node"
	reachLateDelivery    = "an answer confirmed after the session was over settles the card"
	reachLateRefusal     = "an attempt refused after the session was over ends the card unsent"
	reachLateLoss        = "an attempt lost after the session was over ends the card"
	reachPartialKeeps    = "a listing that leaves the question out keeps the card while the session is not ended"
	reachListedKeeps     = "an ended session keeps a card the node still lists"
	reachOfflineKeeps    = "an offline node keeps the card"
	reachUnsavedKept     = "an end the store refused keeps the card"
	reachUnsavedRetried  = "an end the store refused is made later"
	reachRelistedStays   = "the node lists the question again after the end"
	reachRestartStays    = "the manager restarts after the end"
	reachRestoredEnds    = "a restart ends the stored card of an archived session"
	reachRestoredKeeps   = "a restart keeps the stored card of a session that is not archived"
	reachOfflineEnds     = "a restart ends the stored card of an archived session whose computer is offline"
	reachUnarchiveStays  = "the archive is restored after the end"
	reachResumeStays     = "the session runs again after the end"
	reachReceiptWins     = "a receipt settles a card whose session is over"
	reachAskingRestores  = "an archived session listed with a card the owner can answer is restored"
	reachSaveEnds        = "an archive during the first save ends the card once the save is written"
	reachListedFirstEnds = "a listing before the restore leaves an earlier archive its say"
)

var overReaches = []string{
	reachExitEnds, reachArchiveEnds, reachEndsQueued, reachEndsUnconfirmed, reachEndWaits, reachLateDelivery,
	reachLateRefusal, reachLateLoss, reachPartialKeeps, reachListedKeeps, reachOfflineKeeps, reachUnsavedKept,
	reachUnsavedRetried, reachRelistedStays, reachRestartStays, reachRestoredEnds, reachRestoredKeeps,
	reachUnarchiveStays, reachResumeStays, reachReceiptWins, reachAskingRestores, reachOfflineEnds,
	reachSaveEnds, reachListedFirstEnds,
}

// overRegressions are fixed sequences: the cases the fix is for, and each shape a generated run first failed on.
var overRegressions = map[string][]string{
	"exit":                                {overExit, overUnlist, overTick, overList, overRestart, overList},
	"exit, listing first":                 {overUnlist, overTick, overExit, overList},
	"archived by a retired task":          {overUnlist, overExit, overArchive, overTick, overRestart, overList},
	"archived while listed":               {overArchive, overList, overTick, overRestart, overList, overTick},
	"archived with a queued answer":       {overAnswer, overBusy, overArchive, overTick, overList},
	"archived during a send, delivered":   {overAnswer, overArchive, overTick, overDelivered, overList, overRestart, overList},
	"archived during a send, lost":        {overAnswer, overArchive, overLost, overReceipt, overList},
	"archived during a send, refused":     {overAnswer, overArchive, overBusy, overTick, overList},
	"exit during a send":                  {overAnswer, overExit, overUnlist, overGone, overList},
	"partial inventory":                   {overUnlist, overTick, overVanish, overTick, overAnswer, overList, overAnswer, overDelivered},
	"unreadable rollout":                  {overExit, overUnreadable, overTick, overAnswer, overResume, overList},
	"offline node":                        {overDetach, overTick, overAnswer, overList, overUnlist, overDetach, overTick},
	"resumed after the end":               {overExit, overUnlist, overResume, overList, overTick, overAnswer},
	"unarchived after the end":            {overArchive, overUnarchive, overList, overTick, overRestart, overList},
	"unarchived before the end":           {overAnswer, overArchive, overUnarchive, overLost, overTick, overList},
	"restart keeps it ended":              {overExit, overUnlist, overRestart, overList, overTick, overRestart, overList},
	"stored card of an archived session":  {overArchiveUnsaved, overRestart, overList, overTick},
	"stored card, computer offline":       {overVanish, overArchiveUnsaved, overRestartOffline, overTick, overRestart, overList},
	"sent answer, computer offline":       {overAnswer, overArchive, overRestartOffline, overAnswer, overTick, overList},
	"stored card of an exited session":    {overUnlist, overExitUnsaved, overRestart, overTick, overUnlist},
	"unsaved end":                         {overUnlist, overExitUnsaved, overAnswer, overTick, overList},
	"receipt":                             {overAnswer, overArchive, overReceipt, overList},
	"unsaved end, then the session list":  {overArchiveUnsaved, overExit, overAnswer, overGone, overUnlist, overTick},
	"unsaved end, then the periodic pass": {overArchiveUnsaved, overTick, overRestart, overArchiveUnsaved, overUnlistUnsaved, overAnswer, overLost, overExit, overUnlist},
	"stored card, node connection ends":   {overUnlistUnsaved, overArchiveUnsaved, overRestartOffline, overDetach, overArchive, overAnswer, overTick},
	// The review of the first two changes: an end between the first save's check and its write, one right after the
	// write, and a listing that reaches a restarted manager before its stored cards do.
	"archived while the first listing saves": {overArchiveSaving, overList, overRestart, overList, overTick},
	"archived once the first listing saved":  {overArchiveSaved, overList, overRestart, overList, overTick},
	"listing before the restore":             {overRestartListed, overList, overTick},
	"listing before the restore, archived":   {overAnswer, overArchive, overTick, overRestartListed, overList},
}

// overOpenings are how a generated sequence starts, before it goes on at random. Each also runs once on its own,
// and between them they reach every fact of overReaches: a missing fact means the model or an opening changed, not
// that the generator was unlucky.
var overOpenings = [][]string{
	nil,
	{overDetach, overList, overUnlist, overExitUnsaved, overTick, overList, overResume, overRestart},
	{overRestart, overExit, overList, overUnlist},
	{overAnswer, overArchive, overDelivered},
	{overAnswer, overArchive, overBusy, overUnarchive},
	{overAnswer, overArchive, overLost},
	{overArchiveUnsaved, overArchive},
	{overAnswer, overArchive, overReceipt},
	{overAnswer, overArchive, overRestart},
	{overVanish, overArchiveUnsaved, overRestartOffline, overTick},
	{overArchiveSaving},
	{overArchiveSaved},
	{overAnswer, overArchive, overTick, overRestartListed},
}

var overStepWeights = []string{
	overAnswer, overAnswer, overAnswer, overBusy, overBusy, overDelivered, overLost, overLost, overGone, overTick, overTick,
	overList, overList, overUnlist, overUnlist, overUnlistUnsaved, overUnreadable, overReceipt, overExit, overExit,
	overExitUnsaved, overVanish, overResume, overArchive, overArchive, overArchiveUnsaved, overUnarchive, overDetach,
	overRestart, overRestart, overRestartOffline, overRestartListed,
}

// CheckSessionOver drives a manager, its node and its store through sequences of a native question's session
// exiting, being archived, restored and resumed, between answers, node results, listings, an offline node and
// restarts, and compares every step with the model below. boot is as in CheckQueuedSkip; its managers carry a
// Manager.
func CheckSessionOver(t *testing.T, boot func(*testing.T) func(*Node) SkipFleet) {
	for _, state := range []string{"open", "unconfirmed", "retrying", "write failure"} {
		t.Run("expiry "+state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				node := NewNode()
				defer node.Close()
				fleet := boot(t)(node)
				defer fleet.Stop()
				stop, err := fleet.Manager.sweeping(t)
				if err != nil {
					t.Fatal(err)
				}
				defer stop()
				ix := overQuestion("cxq_deadline", "call_deadline")
				ix.ExpiresAt = time.Now().Add(500 * time.Millisecond)
				list := proto.CodexInteractions{Interactions: []proto.Interaction{ix}, NativeEvidence: true}
				fleet.List(list)
				if state == "unconfirmed" || state == "retrying" {
					PostQueuedAnswer(t, fleet.HTTP, ix.ID, "Green", "", http.StatusAccepted)
					synctest.Wait()
					if _, waiting := node.Attempts(); waiting != 1 {
						t.Fatal("expected an answer attempt")
					}
					if state == "retrying" {
						node.Settle(&rpc.Error{Code: proto.CodexAnswerBusy, Data: json.RawMessage(`{"reason":"native_unavailable"}`)})
					} else {
						node.Settle(errors.New("connection lost"))
					}
					synctest.Wait()
				}
				if state == "write failure" {
					fleet.FailWrites(errors.New("store unavailable"))
				}
				<-time.After(31 * time.Second)
				synctest.Wait()
				if state == "write failure" {
					if _, ok := fleet.Pending(ix.ID); !ok {
						t.Fatal("failed expiry write lost the pending card")
					}
					fleet.FailWrites(nil)
					<-time.After(30 * time.Second)
					synctest.Wait()
				}
				if status, kept, err := fleet.Outcome(t.Context(), ix.ID); err != nil || status != "expired" || kept != nil {
					t.Fatalf("stored outcome %q with answer %v (%v), want expired without an answer", status, kept, err)
				}
				fleet.List(list)
				if _, ok := fleet.Pending(ix.ID); ok {
					t.Fatal("relisting reopened an expired occurrence")
				}
			})
		})
	}
	// The manager handles each session list as it arrives. With the coalescing of repeated lists on (the default,
	// fleetinventory.SessionPublishGate), a list equal to the last one published within its window is handled by a
	// trailing timer instead, and the pass that follows it comes that much later: the sequences here say what holds
	// right after a step and keep the clock for the retry delay and the periodic pass.
	t.Setenv(fleetinventory.EnvDirectionTreeBGThrottle, "0")
	for name, steps := range overRegressions {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				if err := runOverSequence(t, boot(t), steps, map[string]int{}); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
	for name, behind := range map[string]time.Duration{"asked after the archive": 0, "asked after the archive, node clock behind": time.Minute} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				if err := runAskedAfterArchive(t, boot(t), behind); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
	t.Run("first listed as it is archived", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			if err := runListedAsArchived(t, boot(t)); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("sequences", func(t *testing.T) {
		reached := map[string]int{}
		synctest.Test(t, func(t *testing.T) {
			// Each opening first runs once on its own. The generator does not draw them evenly, and a run that never
			// drew one would report its facts as not reached.
			for _, opening := range overOpenings {
				if err := runOverSequence(t, boot(t), opening, reached); err != nil {
					t.Fatal(err)
				}
			}
			// Keep rapid from reading testing.T.Deadline inside the virtual clock.
			type virtualTB struct{ *testing.T }
			rapid.Check(virtualTB{t}, func(rt *rapid.T) {
				steps := append([]string(nil), rapid.SampledFrom(overOpenings).Draw(rt, "opening")...)
				for _, part := range rapid.SliceOfN(rapid.SliceOfN(rapid.SampledFrom(overStepWeights), 2, 6), 3, 9).Draw(rt, "steps") {
					steps = append(steps, part...)
				}
				if err := runOverSequence(t, boot(t), steps, reached); err != nil {
					rt.Fatal(err)
				}
			})
		})
		t.Logf("the openings and the generated sequences reached: %v", reached)
		for _, want := range overReaches {
			if reached[want] == 0 {
				t.Errorf("no sequence reached: %s", want)
			}
		}
	})
}

const overMachine, overSession = "mac", "s1"

// overQuestion is a native question the session asks now.
func overQuestion(id, call string) proto.Interaction {
	return proto.Interaction{
		ID: id, SessionID: overSession, Kind: proto.IxQuestion, Agent: "codex",
		CanQueueAnswer: true, CanAnswerWorking: true, CanInterruptAnswer: true,
		ToolName: "request_user_input_async", ToolUseID: call, NativeQuestionIndices: []int{0},
		Questions: []proto.Question{{Question: skipQuestion}}, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(24 * time.Hour),
	}
}

// sweeping starts the manager's periodic pass; stop ends it and waits for it.
func (m Manager) sweeping(t *testing.T) (stop func(), err error) {
	if m.sweep == nil {
		return func() {}, errors.New("the fixture's manager has no Manager (NewManager)")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.sweep(ctx)
	}()
	synctest.Wait() // the pass has read what it reads when it starts
	return func() {
		cancel()
		<-done
	}, nil
}

// runListedAsArchived checks a question the manager first hears of at the instant its session is archived. The end
// pass of that very listing ends it, before the listing has saved or shown the new card: the card must stay ended
// in the store, where a late save of the new card would reopen it, and must not reach the apps.
func runListedAsArchived(t *testing.T, start func(*Node) SkipFleet) error {
	node := NewNode()
	defer node.Close()
	fleet := start(node)
	stop, err := fleet.Manager.sweeping(t)
	defer stop()
	if err != nil {
		return err
	}
	row := proto.Session{MachineID: overMachine, SessionID: overSession, Agent: "codex", Status: proto.StatusIdle, PaneID: "p1"}
	fleet.Manager.sessions(overMachine, row)
	synctest.Wait() // the manager's start-up reads are done: see runOverSequence
	if err := fleet.Manager.archive(t.Context(), row, true); err != nil {
		return err
	}
	ix := overQuestion("cxq_tie", "call_tie") // the bubble's clock has not moved since the archive
	for _, pass := range []string{"the listing", "the periodic pass and the next listing"} {
		fleet.List(proto.CodexInteractions{Interactions: []proto.Interaction{ix}, NativeEvidence: true})
		synctest.Wait()
		if _, pending := fleet.Pending(ix.ID); pending {
			return fmt.Errorf("after %s the question of the archived session is pending", pass)
		}
		if status, kept, err := fleet.Outcome(t.Context(), ix.ID); err != nil || status != "cancelled" || kept != nil {
			return fmt.Errorf("after %s the question is stored as %q with %+v (%v), want cancelled with no answer", pass, status, kept, err)
		}
		for _, raw := range fleet.Manager.told(assistantwire.EventFleetInteraction) {
			if strings.Contains(string(raw), ix.ID) {
				return fmt.Errorf("after %s the apps were shown the ended question: %s", pass, raw)
			}
		}
		time.Sleep(31 * time.Second) // sleep-ok: the manager's periodic pass goes by
	}
	return nil
}

// runAskedAfterArchive checks the other side of the ledger's evidence: a question an archived session asks later
// is new activity, so it stays pending through the manager's passes, until the session is archived again. behind
// is how far the node's clock runs behind the manager's: the time it stamps on the question is then older than the
// archive, and the question is new activity all the same, by when the manager first heard of it.
func runAskedAfterArchive(t *testing.T, start func(*Node) SkipFleet, behind time.Duration) error {
	node := NewNode()
	defer node.Close()
	fleet := start(node)
	stop, err := fleet.Manager.sweeping(t)
	defer stop()
	if err != nil {
		return err
	}
	row := proto.Session{MachineID: overMachine, SessionID: overSession, Agent: "codex", Status: proto.StatusIdle, PaneID: "p1"}
	fleet.Manager.sessions(overMachine, row)
	synctest.Wait() // the manager's start-up reads are done: see runOverSequence
	if err := fleet.Manager.archive(t.Context(), row, true); err != nil {
		return err
	}
	time.Sleep(time.Second) // sleep-ok: the bubble's clock moves past the archive before the session asks
	ix := overQuestion("cxq_later", "call_later")
	ix.CreatedAt = ix.CreatedAt.Add(-behind)
	list := func() {
		fleet.List(proto.CodexInteractions{Interactions: []proto.Interaction{ix}, NativeEvidence: true})
		synctest.Wait()
	}
	list()
	if _, pending := fleet.Pending(ix.ID); !pending {
		return errors.New("a question asked after the archive was not shown")
	}
	time.Sleep(31 * time.Second) // sleep-ok: the manager's periodic pass goes by
	list()
	synctest.Wait()
	if status, _, err := fleet.Outcome(t.Context(), ix.ID); err != nil || status != "pending" {
		return fmt.Errorf("a question asked after the archive is stored as %q (%v), want pending", status, err)
	}
	if _, pending := fleet.Pending(ix.ID); !pending {
		return errors.New("a question asked after the archive ended with it")
	}
	for _, archived := range []bool{false, true} { // restored, then archived again: this archive is after the question
		if err := fleet.Manager.archive(t.Context(), row, archived); err != nil {
			return err
		}
	}
	synctest.Wait()
	if status, kept, err := fleet.Outcome(t.Context(), ix.ID); err != nil || status != "cancelled" || kept != nil {
		return fmt.Errorf("after the later archive the question is stored as %q with %+v (%v), want cancelled with no answer", status, kept, err)
	}
	if _, pending := fleet.Pending(ix.ID); pending {
		return errors.New("the later archive left the question pending")
	}
	return nil
}

// The node's row for the question's session, as the manager last heard it.
const (
	rowRunning = "running"
	rowEnded   = "ended"
	rowMissing = "missing"
)

// overModel is what the test expects of one native question, computed from the steps alone.
type overModel struct {
	card     string // "open", "queued", "unconfirmed", or "" once no card is pending
	end      string // the stored outcome: "pending", "cancelled" or "resolved"
	kept     string // the answer stored with a resolved outcome
	answer   string // the answer the queued delivery carries
	atNode   bool   // an attempt is at the node
	recheck  bool   // the listing changed while the attempt was at the node: the worker asks again at once
	calls    int    // the answers this manager's node has received
	unknown  bool   // the manager cannot vouch for the question's source
	unlisted bool   // the latest listing this manager received left the question out
	row      string // the node's row for the session
	unheard  bool   // this manager has not heard the node's session list
	archived bool   // the ledger holds the session archived
	told     bool   // this manager told the hub the card ended
	unsaved  bool   // an end the store refused has not been made yet
	waited   bool   // the end waited for the attempt now at the node
	restored bool   // the card came back from the store after a restart
}

// over is the model's evidence that the session is over: the ledger, or both of the node's reports.
func (m *overModel) over() bool { return m.archived || m.unlisted && !m.unheard && m.row == rowEnded }

// ends is the model of the manager looking at the card again: one whose session is over ends, unless an answer is
// at the node or the store refuses the write (saved false).
func (m *overModel) ends(saved bool, reached map[string]int) {
	if m.card == "" || !m.over() {
		return
	}
	if m.atNode {
		m.waited = true
		reached[reachEndWaits]++
		return
	}
	if !saved {
		m.unsaved = true
		reached[reachUnsavedKept]++
		return
	}
	for fact, holds := range map[string]bool{
		reachRestoredEnds:    m.restored && m.archived,
		reachOfflineEnds:     m.restored && m.archived && m.unheard,
		reachUnsavedRetried:  m.unsaved,
		reachEndsQueued:      m.card == "queued",
		reachEndsUnconfirmed: m.card == "unconfirmed",
		reachArchiveEnds:     m.archived && !m.unlisted,
		reachExitEnds:        !m.archived,
	} {
		if holds {
			reached[fact]++
		}
	}
	m.card, m.end, m.told, m.unsaved, m.recheck = "", "cancelled", true, false, false
}

// runOverSequence runs steps against a new manager and returns the first difference from the model.
func runOverSequence(t *testing.T, start func(*Node) SkipFleet, steps []string, reached map[string]int) error {
	node := NewNode()
	nodes := []*Node{node}
	stopSweep := func() {}
	defer func() {
		stopSweep()
		for _, n := range nodes {
			n.Close()
		}
	}()
	var fleet SkipFleet
	boot := func() (err error) {
		stopSweep()
		if fleet.Stop != nil {
			fleet.Stop() // the manager before the restart is gone, with what it had scheduled
		}
		fleet = start(node)
		stopSweep, err = fleet.Manager.sweeping(t)
		return err
	}
	if err := boot(); err != nil {
		return err
	}
	const machine, session = overMachine, overSession
	ix := overQuestion("cxq_over", "call_over")
	m := overModel{card: "open", end: "pending", row: rowRunning}
	// Another session stays listed throughout: the node's list is never empty, as a computer with other work.
	rows := func() []proto.Session {
		list := []proto.Session{{SessionID: "s2", Agent: "codex", Status: proto.StatusIdle, PaneID: "p2"}}
		switch m.row {
		case rowRunning:
			list = append(list, proto.Session{SessionID: session, Agent: "codex", Status: proto.StatusIdle, PaneID: "p1"})
		case rowEnded:
			list = append(list, proto.Session{SessionID: session, Agent: "codex", Status: proto.StatusOffline})
		}
		return list
	}
	list := func(listed, readable bool, facts ...proto.CodexQuestionFact) {
		payload := proto.CodexInteractions{Interactions: []proto.Interaction{}, NativeEvidence: true, Facts: facts}
		if listed {
			shown := ix
			shown.QuestionSourceUnavailable = !readable
			payload.Interactions = []proto.Interaction{shown}
		}
		fleet.List(payload)
	}
	post := func(r proto.Resolution) (int, string) {
		raw, _ := json.Marshal(r)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+ix.ID+"/resolve", strings.NewReader(string(raw)))
		req.Header.Set("Prefer", "respond-async")
		req.Header.Set(assistantwire.InteractionCreatedAtHeader, ix.CreatedAt.Format(time.RFC3339Nano))
		out := httptest.NewRecorder()
		fleet.HTTP.ServeHTTP(out, req)
		return out.Code, out.Body.String()
	}
	fleet.Manager.sessions(machine, rows()...)
	// The manager's start-up reads are done before the first listing. One of them publishes the session list when it
	// is back, and a published list restores an archived session that has a card the owner can answer: left running,
	// it could restore the archive of the steps below between the archive and the pass that follows it.
	synctest.Wait()
	if len(steps) > 0 && (steps[0] == overArchiveSaving || steps[0] == overArchiveSaved) {
		// The session is archived, and so a pass looks at its cards, at one exact point of the listing's first save
		// of the new card: after the check that the card is still pending and before the write, or after the write
		// and before the card is shown. The store's hook starts the archive there and goes on only once nothing
		// else moves: the pass has ended the card, or it waits for its turn. No clock is involved.
		var archiveErr error
		archived := make(chan struct{})
		archive := func(saved proto.Interaction) {
			if saved.ID != ix.ID || m.archived {
				return
			}
			m.archived = true
			go func() {
				defer close(archived)
				archiveErr = fleet.Manager.archive(t.Context(), proto.Session{MachineID: machine, SessionID: session, Agent: "codex", Status: proto.StatusOffline}, true)
			}()
			synctest.Wait()
		}
		if steps[0] == overArchiveSaving {
			fleet.OnSave(archive, nil)
		} else {
			fleet.OnSave(nil, archive)
		}
		list(true, true)
		synctest.Wait()
		fleet.OnSave(nil, nil)
		select {
		case <-archived:
		default:
			return errors.New("first listing: the archive during its save did not finish")
		}
		if archiveErr != nil || !m.archived {
			return fmt.Errorf("first listing: the archive during its save: archived=%t (%v)", m.archived, archiveErr)
		}
		m.ends(true, reached)
		reached[reachSaveEnds]++
	} else {
		list(true, true)
		synctest.Wait()
	}
	if err := m.compare(t, fleet, node, ix.ID); err != nil {
		return fmt.Errorf("first listing: %w", err)
	}
	for _, raw := range fleet.Manager.told(assistantwire.EventFleetInteraction) {
		if m.card == "" && strings.Contains(string(raw), ix.ID) {
			return fmt.Errorf("first listing: the apps were shown the question that ended during its save: %s", raw)
		}
	}
	answers := 0
	for i, step := range steps {
		where := fmt.Sprintf("step %d (%s) of %v", i, step, steps)
		wantCode, wantBody := 0, ""
		code, body := 0, ""
		// An end the store refuses leaves a queued answer waiting to retry with its session over: the retry and the
		// manager's periodic pass would then race at the next tick. Such a step saves instead.
		saved := !strings.HasSuffix(step, "-unsaved") || m.card == "queued" && !m.atNode
		if !saved {
			fleet.FailWrites(errors.New("could not save the end"))
		}
		switch step {
		case overArchiveSaving, overArchiveSaved:
			continue // took effect with the first listing
		case overAnswer:
			answers++
			text := fmt.Sprintf("answer %d", answers)
			code, body = post(proto.Resolution{Answers: map[string]string{skipQuestion: text}})
			wantCode, wantBody = m.answered(text)
		case overBusy, overDelivered, overLost, overGone:
			if !m.atNode {
				continue
			}
			node.Settle(map[string]error{
				overBusy:      &rpc.Error{Code: proto.CodexAnswerBusy, Data: json.RawMessage(`{"reason":"native_unavailable"}`)},
				overDelivered: nil,
				overLost:      errors.New("connection lost"),
				overGone:      &rpc.Error{Code: proto.CodexAnswerGone},
			}[step])
			m.settled(step, reached)
		case overTick:
			if m.card == "queued" && !m.atNode && m.over() {
				return fmt.Errorf("%s: the model has a queued answer waiting with its session over", where)
			}
			time.Sleep(31 * time.Second) // sleep-ok: the bubble's clock passes the longest retry delay and the periodic pass
			if m.card == "queued" && !m.atNode {
				m.atNode, m.calls = true, m.calls+1
			}
			m.ends(true, reached)
		case overList, overUnlist, overUnlistUnsaved, overUnreadable:
			listed := step == overList || step == overUnreadable
			list(listed, step == overList)
			m.relisted(listed, step == overList, saved, reached)
		case overReceipt:
			typed := "typed on the computer"
			list(false, true, proto.CodexQuestionFact{SessionID: proto.CodexSessionID(ix.SessionID), CallID: proto.CodexCallID(ix.ToolUseID),
				CreatedAt: ix.CreatedAt, Index: 0, Answer: &typed})
			if m.receipt(typed, reached) {
				synctest.Wait()
				node.Settle(nil) // the attempt that was at the node is confirmed after the receipt settled the card
			}
		case overExit, overExitUnsaved, overVanish, overResume:
			m.row = map[string]string{overExit: rowEnded, overExitUnsaved: rowEnded, overVanish: rowMissing, overResume: rowRunning}[step]
			fleet.Manager.sessions(machine, rows()...)
			m.listedSession(saved, reached)
		case overArchive, overArchiveUnsaved, overUnarchive:
			m.archived = step != overUnarchive
			row := proto.Session{MachineID: machine, SessionID: session, Agent: "codex", Status: proto.StatusOffline}
			if err := fleet.Manager.archive(t.Context(), row, m.archived); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
			if m.archived {
				m.ends(saved, reached)
			} else if m.end == "cancelled" {
				reached[reachUnarchiveStays]++
			}
		case overDetach:
			fleet.Manager.detach(machine)
			if m.card != "" && !m.over() {
				reached[reachOfflineKeeps]++
			}
			m.unknown = m.unknown || m.card != ""
			m.ends(true, reached)
		case overRestart, overRestartOffline, overRestartListed:
			node = NewNode()
			nodes = append(nodes, node)
			archivedBefore := m.card != "" && m.archived
			if step == overRestartListed {
				node.ListsFirst(proto.CodexInteractions{Interactions: []proto.Interaction{ix}, NativeEvidence: true})
			}
			if err := boot(); err != nil {
				return err
			}
			m.restarted(reached)
			if step == overRestartOffline {
				break // nothing reaches the new manager: the card waits for the first look at it
			}
			if step == overRestartListed && m.card != "" {
				// The listing brought the card before the store did: the manager has the question and can read it.
				// It weighs nothing yet, since it has not read the archive ledger or heard the node's sessions.
				m.unknown, m.unlisted = false, false
			}
			fleet.Manager.sessions(machine, rows()...) // the node is connected: the new manager hears its sessions
			if m.card != "" && !m.archived {
				reached[reachRestoredKeeps]++
			}
			m.listedSession(true, reached)
			if step == overRestartListed && archivedBefore && m.card == "" {
				reached[reachListedFirstEnds]++
			}
		default:
			return fmt.Errorf("step %d: unknown step %q", i, step)
		}
		synctest.Wait()
		if !saved {
			// The node's next session list arrives while the store still refuses: the ledger weighs it before any
			// later step, so what the refused end left behind does not depend on which step comes next.
			fleet.Manager.sessions(machine, rows()...)
			m.listedSession(false, reached)
			synctest.Wait()
		}
		fleet.FailWrites(nil)
		if wantCode != 0 && (code != wantCode || !strings.Contains(body, wantBody)) {
			return fmt.Errorf("%s: answered %d %s, want %d containing %q", where, code, strings.TrimSpace(body), wantCode, wantBody)
		}
		if err := m.compare(t, fleet, node, ix.ID); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
	}
	return nil
}

// answered is the model's answer to the owner picking text: the response, and the queued delivery it starts.
func (m *overModel) answered(text string) (code int, body string) {
	switch {
	case m.card == "" && m.end == "resolved":
		return http.StatusOK, `"already":true`
	case m.card == "":
		return http.StatusGone, ""
	case m.card == "queued":
		return http.StatusAccepted, `"status":"queued"` // the first answer stays the one in delivery
	case m.card == "unconfirmed":
		return http.StatusConflict, proto.AnswerUnconfirmed
	case m.unknown:
		return http.StatusConflict, "question_source_unavailable"
	}
	m.card, m.answer, m.atNode, m.calls, m.recheck, m.waited = "queued", text, true, m.calls+1, false, false
	return http.StatusAccepted, `"status":"queued"`
}

// settled is the model after the node's result for the attempt at the node. An answer the node confirmed settles
// the card whatever became of its session meanwhile; any other result leaves the card to the session's end.
func (m *overModel) settled(result string, reached map[string]int) {
	waited := m.waited
	m.atNode, m.waited = false, false
	switch result {
	case overDelivered:
		if waited {
			reached[reachLateDelivery]++
		}
		m.card, m.end, m.kept, m.told, m.recheck = "", "resolved", m.answer, true, false
		return
	case overBusy:
		if waited && m.over() {
			reached[reachLateRefusal]++
		}
	case overLost, overGone:
		if waited && m.over() {
			reached[reachLateLoss]++
		}
		m.card, m.recheck = "unconfirmed", false
	}
	m.ends(true, reached)
	if m.card == "queued" && m.recheck {
		m.recheck, m.atNode, m.calls = false, true, m.calls+1
	}
}

// relisted is the model after the node's listing: listed says whether it has the question, readable whether its
// rollout can be read. A card whose session is over ends before a queued answer is asked about again.
func (m *overModel) relisted(listed, readable, saved bool, reached map[string]int) {
	if m.card == "" {
		if listed && m.end == "cancelled" {
			reached[reachRelistedStays]++
		}
		return
	}
	changed := m.unknown != !readable
	m.unknown, m.unlisted = !readable, !listed
	switch {
	case !listed && m.row != rowEnded && !m.archived:
		reached[reachPartialKeeps]++
	case listed && m.row == rowEnded && !m.archived:
		reached[reachListedKeeps]++
	}
	m.ends(saved, reached)
	if m.card != "queued" || !changed {
		return
	}
	if m.atNode {
		m.recheck = true
	} else {
		m.atNode, m.calls = true, m.calls+1
	}
}

// listedSession is the model after the node's session list. The ledger weighs the list first, by its own rule: an
// archived session that is listed with a card its owner can answer is at work again, and its archive is restored.
// Only then is the card looked at.
func (m *overModel) listedSession(saved bool, reached map[string]int) {
	if m.end == "cancelled" && m.row == rowRunning {
		reached[reachResumeStays]++
	}
	m.unheard = false
	if m.archived && m.row != rowMissing && m.card == "open" && !m.unknown {
		m.archived = false
		reached[reachAskingRestores]++
	}
	m.ends(saved, reached)
}

// restarted is the model of a new manager on the same store: an accepted answer whose delivery it cannot vouch
// for comes back unconfirmed, a closed card does not come back, and what the old manager knew of the node's
// listing is gone.
func (m *overModel) restarted(reached map[string]int) {
	if m.end == "cancelled" {
		reached[reachRestartStays]++
	}
	if m.card == "queued" {
		m.card = "unconfirmed"
	}
	m.unknown, m.unlisted, m.atNode, m.recheck, m.waited, m.told, m.calls = m.card != "", false, false, false, false, false, 0
	m.restored, m.unheard = m.card != "", true
}

// receipt is the model after the node reports the answer typed on the computer: it settles a pending card, also
// one whose session is over. stale says an attempt was at the node: its late result must change nothing.
func (m *overModel) receipt(typed string, reached map[string]int) (stale bool) {
	if m.card == "" {
		return false
	}
	if m.over() {
		reached[reachReceiptWins]++
	}
	stale = m.atNode
	m.card, m.end, m.kept, m.told, m.atNode, m.recheck, m.waited, m.unsaved = "", "resolved", typed, true, false, false, false, false
	return stale
}

// compare reads the manager, its store, its node and what it told the hub, and reports the first difference from
// the model.
func (m *overModel) compare(t *testing.T, fleet SkipFleet, node *Node, id string) error {
	card, pending := fleet.Pending(id)
	want := map[bool]int{true: 1}[m.card != ""]
	snapshot := 0
	for _, ix := range fleet.Manager.snapshot(t.Context()) {
		if ix.ID == id {
			snapshot++
		}
	}
	if pending != (m.card != "") || len(fleet.Cards()) != want || snapshot != want {
		return fmt.Errorf("pending=%t with %d cards and %d in the reconnect snapshot, want the card %q", pending, len(fleet.Cards()), snapshot, m.card)
	}
	if pending {
		state := map[bool]string{true: "open"}[card.AnswerState.IsOpen()]
		switch {
		case card.AnswerState.IsQueued():
			state = "queued"
		case card.AnswerState.IsUnconfirmed():
			state = "unconfirmed"
		}
		if state != m.card {
			return fmt.Errorf("the card is %q (%s), want %q", state, card.AnswerState.Code(), m.card)
		}
		if card.QuestionSourceUnavailable != m.unknown {
			return fmt.Errorf("source unavailable=%t, want %t", card.QuestionSourceUnavailable, m.unknown)
		}
	}
	status, kept, err := fleet.Outcome(t.Context(), id)
	if err != nil || status != m.end {
		return fmt.Errorf("stored outcome %q (%v), want %q", status, err, m.end)
	}
	switch m.end {
	case "cancelled":
		if kept != nil {
			return fmt.Errorf("a card ended by its session keeps %+v, want no answer", kept)
		}
	case "resolved":
		if kept == nil || kept.Answers[skipQuestion] != m.kept {
			return fmt.Errorf("stored answer %+v, want %q", kept, m.kept)
		}
	}
	told := false
	for _, raw := range fleet.Manager.told(assistantwire.EventFleetResolved) {
		var done assistantwire.FleetResolved
		if err := json.Unmarshal(raw, &done); err != nil {
			return err
		}
		told = told || string(done.ID) == id
	}
	if told != m.told {
		return fmt.Errorf("the hub was told the card ended=%t, want %t", told, m.told)
	}
	seen, waiting := node.Attempts()
	if len(seen) != m.calls || waiting != map[bool]int{true: 1}[m.atNode] {
		return fmt.Errorf("the node received %d answers with %d waiting, want %d with at node=%t", len(seen), waiting, m.calls, m.atNode)
	}
	if n := len(seen); n > 0 && m.card == "queued" && seen[n-1].Answers[skipQuestion] != m.answer {
		return fmt.Errorf("the node received %+v, want the answer %q", seen[n-1], m.answer)
	}
	return nil
}
