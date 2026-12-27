package integration_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Where a manager ends on the way from the judge's answer to its supervisor's message.
const (
	cutBeforeVerdict = "before the verdict is kept"
	cutAtVerdict     = "as soon as the verdict is kept"
	cutBeforeState   = "before the task waits for review"
	cutAfterState    = "as soon as the task waits for review"
	cutBeforeMessage = "before the message is queued"
	cutBeforeSend    = "before the message is sent"
)

var errCut = errors.New("the manager's process is gone")

// cutStore is the store of a manager that ends at one write (at). It has a pool of its own: from then on nothing that
// manager still does reaches the database. With stop set it is stopped the ordinary way instead, and the write goes on.
type cutStore struct {
	*db.DB
	at, kind string // kind is the message the verdict calls for
	stop     func()
	once     sync.Once
	ended    chan struct{}
}

func (c *cutStore) cut(ctx context.Context) error {
	c.once.Do(func() {
		defer close(c.ended)
		if c.stop != nil {
			go c.stop()
			select { // the write goes on once the stop took its context away
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		go c.DB.Close()
	})
	return errCut
}

func (c *cutStore) gone() bool {
	select {
	case <-c.ended:
		return c.stop == nil
	default:
		return false
	}
}

func (c *cutStore) CompareSettingRevision(ctx context.Context, key string, rev int64, v any) (int64, bool, error) {
	raw, _ := json.Marshal(v)
	verdict := key == "assistant.task_turns" && strings.Contains(string(raw), `"judged":{`)
	message := key == "assistant.relay" && strings.Contains(string(raw), `|`+c.kind+`"`)
	if c.gone() || verdict && c.at == cutBeforeVerdict || message && c.at == cutBeforeMessage {
		return 0, false, c.cut(ctx)
	}
	next, saved, err := c.DB.CompareSettingRevision(ctx, key, rev, v)
	if err == nil && saved && (verdict && c.at == cutAtVerdict || message && c.at == cutBeforeSend) {
		return next, saved, c.cut(ctx)
	}
	return next, saved, err
}

func (c *cutStore) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	if waitsForSomeone(r) && c.at == cutBeforeState || c.gone() {
		if err := c.cut(ctx); c.stop == nil {
			return err
		}
	}
	err := c.DB.PutTodoSupervision(ctx, r)
	if err == nil && waitsForSomeone(r) && c.at == cutAfterState {
		return c.cut(ctx)
	}
	return err
}

// waitsForSomeone: r is a task that waits for its review, or for the user.
func waitsForSomeone(r db.TodoSupervisionRow) bool {
	return r.State == "pending_review" || len(r.Waits) > 0 && string(r.Waits) != "null"
}

// cutTask is a supervised task whose agent finishes, and the hub around it.
type cutTask struct {
	t        *testing.T
	database *db.DB
	url      string
	hub      *rrHub
	kind     string
	rest     proto.Session // the agent, at rest
	judged   int32         // how often the judge was asked by then
	sent     int           // messages to the supervisor by then
}

const cutTaskID, cutAgentID = "todo_cutstop", "01a27901-cutstop-agent"

// verdictHeld is the verdict of a judge whose connection is held for a while: it is not asked.
const verdictHeld = "held"

// newVerdictTask has a judge that says verdict ("": no judge is set up), which calls for a message of kind.
func newVerdictTask(t *testing.T, verdict, kind string) *cutTask {
	t.Helper()
	database, url := openIsolatedManagerDBWithURL(t)
	database.UseTodoState(statestore.Machine{})
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	c := &cutTask{t: t, database: database, url: url, kind: kind, hub: newRRHub(t, `{"verdict":"`+verdict+`","reason":"what the judge saw"}`)}
	switch verdict {
	case "":
		c.hub.hello.Models.AI = ai.Config{}
	case verdictHeld:
		c.hub.setJudgeStatus(http.StatusTooManyRequests)
	}
	c.hub.setSessions("server", proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	before := time.Now().UTC().Add(-2 * time.Minute)
	c.agent(nil, proto.StatusIdle, before, 10)
	if err := database.CreateTodo(t.Context(), db.TodoRow{ID: cutTaskID, Title: "Cut stop test", ItemType: db.ItemTypeTask,
		Origin: "main0001", CreatedAt: before, UpdatedAt: before}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.LinkTodoAgentWithSource(t.Context(), cutTaskID, "box", cutAgentID, "Agent", "/code/app", "codex", "", "", "", before); err != nil {
		t.Fatal(err)
	}
	c.supervised("", `[]`, before)
	rr5BackdateLedger(t, database)
	return c
}

// newCutTask is a task judged by a manager that ended at at.
func newCutTask(t *testing.T, verdict, kind, at string, ordinary bool) *cutTask {
	t.Helper()
	c := newVerdictTask(t, verdict, kind)
	c.endsAt(at, ordinary, func(s *assistant.Service) {
		c.works(s)
		c.finishes(s, "done", "All tests pass.")
	})
	return c
}

// endsAt runs a manager that sees what turn does, until it ends at at.
func (c *cutTask) endsAt(at string, ordinary bool, turn func(s *assistant.Service)) {
	c.t.Helper()
	own, err := db.Open(c.t.Context(), c.url, db.ManagerSet)
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(own.Close)
	store := &cutStore{DB: own, at: at, kind: c.kind, ended: make(chan struct{})}
	s, _ := restartOnHoldingHub(c.t, &holdingHub{rrHub: c.hub}, store)
	if ordinary {
		store.stop = s.Close
	}
	turn(s)
	waitChan(c.t, "the manager to end "+at, 20*time.Second, store.ended)
	s.Close()
	c.judged, c.sent = c.hub.judgeCalls.Load(), len(c.messages())
}

func (c *cutTask) supervised(state, reviews string, at time.Time) {
	c.t.Helper()
	if err := c.database.PutTodoSupervision(c.t.Context(), db.TodoSupervisionRow{TodoID: cutTaskID, Supervisor: "main0001", SupervisorSource: "manual",
		DoneWhen: []string{"tests pass"}, State: state, Reviews: json.RawMessage(reviews), UpdatedAt: at}); err != nil {
		c.t.Fatal(err)
	}
}

// agent has the agent's computer list it, and tells s (nil: nobody) so.
func (c *cutTask) agent(s *assistant.Service, status string, at time.Time, rev int64) {
	state := map[string]string{proto.StatusIdle: proto.StateIdle, proto.StatusWorking: proto.StateWorking}[status]
	c.rest = rr5Codex(cutAgentID, "box", "Agent", status, state, at, rev)
	c.hub.setConnectedAt("box", at)
	c.hub.setSessions("box", c.rest)
	if s != nil {
		rr5NodeSessions(s, "box", c.rest)
	}
}

func (c *cutTask) works(s *assistant.Service) {
	c.agent(s, proto.StatusWorking, time.Now().UTC(), c.rest.Rev+1)
	s.TurnStarted(c.t.Context(), assistant.SessionRef{MachineID: "box", SessionID: cutAgentID})
}

func (c *cutTask) finishes(s *assistant.Service, turn, answer string) {
	at := time.Now().UTC().Add(time.Second)
	c.hub.setItems(cutAgentID, closedCodexItems(at, turn, answer)...)
	c.agent(s, proto.StatusIdle, at, c.rest.Rev+1)
}

// next starts the manager after the one that ended, and runs it until stop.
func (c *cutTask) next(st assistant.Store) (s *assistant.Service, stop func()) {
	c.t.Helper()
	if st == nil {
		st = c.database
	}
	s, _ = restartOnHoldingHub(c.t, &holdingHub{rrHub: c.hub}, st)
	return s, c.run(s)
}

func (c *cutTask) run(s *assistant.Service) (stop func()) {
	c.t.Helper()
	rr5NodeSessions(s, "box", c.rest)
	ctx, cancel := context.WithCancel(c.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	stop = sync.OnceFunc(func() { cancel(); <-done; s.Close() })
	c.t.Cleanup(stop)
	return stop
}

// messages are those that told the supervisor of the task what the verdict calls for.
func (c *cutTask) messages() (out []string) {
	c.hub.resumeFakeHub.mu.Lock()
	defer c.hub.resumeFakeHub.mu.Unlock()
	for _, m := range c.hub.resumeFakeHub.sends {
		if text := fmt.Sprint(m["text"]); m["session_id"] == "main0001" && strings.Contains(text, cutTaskID) && strings.Contains(text, "signal="+c.kind) {
			out = append(out, text)
		}
	}
	return out
}

func (c *cutTask) state(s *assistant.Service) string {
	c.t.Helper()
	return readStaleTodo(c.t, s, cutTaskID).Supervision.State
}

// noted is whether the ledger says that the supervisor was told what the verdict calls for.
func (c *cutTask) noted() bool {
	c.t.Helper()
	var doc struct {
		Turns map[string]struct {
			Signal struct {
				Told *time.Time `json:"told"`
			} `json:"signal"`
		} `json:"turns"`
	}
	if _, err := c.database.Setting(c.t.Context(), "assistant.task_turns", &doc); err != nil {
		c.t.Fatal(err)
	}
	return doc.Turns[cutTaskID].Signal.Told != nil
}

// settlesAfter sets how long an agent must be at rest before its turn's end is taken up, and returns what it was.
func (c *cutTask) settlesAfter(ms int64) (was int64) {
	h := c.hub.resumeFakeHub
	h.mu.Lock()
	defer h.mu.Unlock()
	was, h.hello.DoneDelayMS = h.hello.DoneDelayMS, ms
	return was
}

// recovered is whether the ledger says that nothing is left to do for the round that a start opened.
func (c *cutTask) recovered() bool {
	c.t.Helper()
	var doc struct {
		Recovered map[string]time.Time `json:"resumed_recovered"`
	}
	if _, err := c.database.Setting(c.t.Context(), "assistant.task_turns", &doc); err != nil {
		c.t.Fatal(err)
	}
	return !doc.Recovered[cutTaskID].IsZero()
}

// owed is whether the ledger says that something still follows the verdict.
func (c *cutTask) owed() bool {
	c.t.Helper()
	var doc struct {
		Turns map[string]struct {
			Judged struct {
				Owed bool `json:"owed"`
			} `json:"judged"`
		} `json:"turns"`
	}
	if _, err := c.database.Setting(c.t.Context(), "assistant.task_turns", &doc); err != nil {
		c.t.Fatal(err)
	}
	return doc.Turns[cutTaskID].Judged.Owed
}

// told waits for the supervisor's message and a moment longer, and fails unless there was one in all.
func (c *cutTask) told() {
	c.t.Helper()
	c.toldMoreThan(0, 10*time.Second)
	again := 300 * time.Millisecond
	if c.sent > 0 {
		again += time.Second // told before this manager: give it time to do so again
	}
	c.toldMoreThan(1, again)
	if c.sent = len(c.messages()); c.sent != 1 {
		c.t.Fatalf("the supervisor was told %d times, want once", c.sent)
	}
}

// toldAndJudgedOnce: a verdict that is put back is not told again, and the judge is not asked again.
func (c *cutTask) toldAndJudgedOnce() {
	c.t.Helper()
	c.told()
	if judged := c.hub.judgeCalls.Load(); judged != 1 {
		c.t.Fatalf("the judge was asked %d times", judged)
	}
}

// toldMoreThan: the supervisor was told more than n times, by now or within that long.
func (c *cutTask) toldMoreThan(n int, within time.Duration) bool {
	return pollUntil(within, func() bool { return len(c.messages()) > n })
}

func fastSupervision(t *testing.T) {
	t.Helper()
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
}

// TestVerdictSurvivesAManagerThatEnds: wherever the manager ends between the judge's answer and its supervisor's message,
// the next one goes on from there: the task waits for review when it is done, and its supervisor is told, once, what it
// would have been told. The judge is asked again only when its answer was not kept.
func TestVerdictSurvivesAManagerThatEnds(t *testing.T) {
	fastSupervision(t)
	for _, verdict := range []struct{ name, kind, state, text string }{
		{"done", "review", "pending_review", "what the judge saw"}, {"not_done", "idle", "", "what the judge saw"},
		{"unsure", "unjudged", "", "what the judge saw"}, {"waiting", "idle", "", "what the judge saw"},
		{"needs_user", "idle", "", "what the judge saw"}, {"", "unjudged", "", "判定模型未配置"}, // i18n-ignore: supervisor prompt
	} {
		for _, at := range []string{cutBeforeVerdict, cutAtVerdict, cutBeforeState, cutAfterState, cutBeforeMessage, cutBeforeSend} {
			for _, ordinary := range []bool{false, true} {
				changesState := verdict.name == "done" || verdict.name == "needs_user"
				if (at == cutBeforeState || at == cutAfterState) && !changesState || ordinary && (at != cutBeforeState || verdict.name != "done") ||
					(verdict.name == "waiting" || verdict.name == "") && at != cutAtVerdict { // as not_done and unsure, only worded otherwise
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/ordinary=%v", cmp.Or(verdict.name, "no judge"), at, ordinary), func(t *testing.T) {
					c := newCutTask(t, verdict.name, verdict.kind, at, ordinary)
					s, _ := c.next(nil)
					c.told()
					// A task that waits for its review already is brought up from its state, with the agent's words alone.
					if told := c.messages()[0]; !strings.Contains(told, verdict.text) && (verdict.name != "done" || at != cutAfterState) {
						t.Fatalf("the supervisor was told %q", told)
					}
					asked, again := int32(0), c.hub.judgeCalls.Load()-c.judged
					if at == cutBeforeVerdict {
						asked = 1
					}
					if verdict.name == "needs_user" && at != cutAtVerdict { // told before its verdict is kept (applyTaskDone)
						asked = min(again, 1)
					}
					if state := c.state(s); state != verdict.state || again != asked {
						t.Fatalf("the task is %q, want %q; the judge was asked %d times more, want %d", state, verdict.state, again, asked)
					}
					if !pollUntil(5*time.Second, func() bool { return !c.owed() }) {
						t.Fatal("the ledger still says that the message is owed")
					}
				})
			}
		}
	}
}

// TestHeldJudgmentStaysHeld: a judge that could not be asked because its connection is held is no news until that time.
// The manager after the one that kept so, which has not asked itself, knows the time from the ledger.
func TestHeldJudgmentStaysHeld(t *testing.T) {
	fastSupervision(t)
	ai.SetBusyPauseForTest(t, time.Hour)
	c := newCutTask(t, verdictHeld, "unjudged", cutAtVerdict, false)
	c.hub.resumeFakeHub.mu.Lock()
	c.hub.hello.Models.AI.Model = "asked-by-nobody-yet" // another process holds nothing
	c.hub.resumeFakeHub.mu.Unlock()
	c.next(nil)
	if !pollUntil(5*time.Second, func() bool { return !c.owed() }) {
		t.Fatal("still owed")
	}
	if c.toldMoreThan(0, 500*time.Millisecond) {
		t.Fatalf("told at once: %q", c.messages()[0])
	}
	var relay json.RawMessage
	if !pollUntil(5*time.Second, func() bool {
		_, err := c.database.Setting(t.Context(), "assistant.relay", &relay)
		return err == nil && strings.Contains(string(relay), cutTaskID+"|outage_recovery")
	}) {
		t.Fatalf("no message waits for that time: %s", relay)
	}
}

// TestVerdictOfAnOlderManager: a manager before this one kept its verdict on an Antigravity pane without noting that the
// supervisor was still to be told, and its successor told it when no message was noted. Such a ledger is read the same way.
func TestVerdictOfAnOlderManager(t *testing.T) {
	fastSupervision(t)
	c := newCutTask(t, "unsure", "unjudged", cutAtVerdict, false)
	var ledger map[string]any
	if _, err := c.database.Setting(t.Context(), "assistant.task_turns", &ledger); err != nil {
		t.Fatal(err)
	}
	judged := ledger["turns"].(map[string]any)[cutTaskID].(map[string]any)["judged"].(map[string]any)
	delete(judged, "owed")
	delete(judged, "work")
	judged["agy_unlinked"] = []any{map[string]any{"machine_id": "box", "session_id": cutAgentID, "linked_at": time.Now().UTC()}}
	if err := c.database.PutSetting(t.Context(), "assistant.task_turns", ledger); err != nil {
		t.Fatal(err)
	}
	_, stop := c.next(nil)
	c.told()
	stop()
	c.next(nil)
	c.told()
}

// TestKeptVerdictOvertaken: what happened to the task while no manager ran, or before the new one looked, counts for more
// than the verdict kept: nothing is asked of the supervisor for it any more, and nothing stays owed.
func TestKeptVerdictOvertaken(t *testing.T) {
	fastSupervision(t)
	edit := func(c *cutTask, done bool) {
		c.t.Helper()
		if _, err := c.database.UpdateTodo(c.t.Context(), cutTaskID, nil, nil, &done, time.Now().UTC()); err != nil {
			c.t.Fatal(err)
		}
	}
	for name, change := range map[string]func(c *cutTask, s *assistant.Service){
		"closed":            func(c *cutTask, _ *assistant.Service) { edit(c, true) },
		"closed and opened": func(c *cutTask, _ *assistant.Service) { edit(c, true); edit(c, false) },
		"a newer review": func(c *cutTask, _ *assistant.Service) {
			at := time.Now().UTC()
			c.supervised("rework", fmt.Sprintf(`[{"at":%q,"verdict":"rework","round":1,"note":"Add a test."}]`, at.Format(time.RFC3339Nano)), at)
		},
		"a newer verdict": func(c *cutTask, s *assistant.Service) {
			c.hub.mu.Lock()
			c.hub.judgeReply = `{"verdict":"not_done","reason":"two tests fail"}`
			c.hub.mu.Unlock()
			if code, body := resumeHTTPJSON(c.t, s, http.MethodPost, "/api/v1/todos/"+cutTaskID+"/done-check", map[string]any{"apply": true}); code != http.StatusOK {
				c.t.Fatalf("done-check = %d: %s", code, body)
			}
		},
		"works again": func(c *cutTask, s *assistant.Service) { c.works(s) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCutTask(t, "done", "review", cutAtVerdict, false)
			if !c.owed() {
				t.Fatal("the verdict was kept without what it owes")
			}
			s, _ := restartOnHoldingHub(t, &holdingHub{rrHub: c.hub}, c.database)
			if name == "works again" || name == "a newer verdict" {
				rr5NodeSessions(s, "box", c.rest)
			}
			change(c, s)
			c.run(s)
			if name == "works again" {
				if c.toldMoreThan(0, time.Second) {
					t.Fatal("asked for the review of work that goes on")
				}
				c.finishes(s, "again", "Now the last test passes too.")
				c.told() // for the new end, judged by itself
				if again := c.hub.judgeCalls.Load() - c.judged; again != 1 {
					t.Fatalf("the new end was judged %d times", again)
				}
			} else if !pollUntil(5*time.Second, func() bool { return !c.owed() }) && name != "closed" {
				t.Fatal("still owed")
			}
			if name != "works again" && c.toldMoreThan(0, 500*time.Millisecond) {
				t.Fatal("the supervisor was asked for a review that nobody needs")
			}
			if name != "closed" {
				if state := c.state(s); (state == "pending_review") != (name == "works again") {
					t.Fatalf("the task is %q", state)
				}
			}
		})
	}
}

// refusingStore cannot save what refuse says it cannot: the turn ledger as text, or the task's new state; nor a message
// of the kind unsent.
type refusingStore struct {
	*db.DB
	refuse  func(ledger, state string) bool
	unsent  string
	refused atomic.Int32
}

func (r *refusingStore) CompareSettingRevision(ctx context.Context, key string, rev int64, v any) (int64, bool, error) {
	if raw, _ := json.Marshal(v); key == "assistant.task_turns" && r.refuse != nil && r.refuse(string(raw), "") {
		r.refused.Add(1)
		return 0, false, errors.New("the ledger cannot be saved")
	} else if key == "assistant.relay" && r.unsent != "" && strings.Contains(string(raw), `|`+r.unsent) {
		r.refused.Add(1)
		return 0, false, errors.New("the message cannot be saved")
	}
	return r.DB.CompareSettingRevision(ctx, key, rev, v)
}

func (r *refusingStore) PutTodoSupervision(ctx context.Context, row db.TodoSupervisionRow) error {
	if r.refuse != nil && r.refuse("", row.State) {
		r.refused.Add(1)
		return errors.New("the task cannot be saved")
	}
	return r.DB.PutTodoSupervision(ctx, row)
}

// TestKeptVerdictToldOnce: while the ledger cannot be saved, each manager that starts finds the same verdict owed. None
// tells the supervisor before the ledger says so; once it does, no later one tells it again.
func TestKeptVerdictToldOnce(t *testing.T) {
	fastSupervision(t)
	for _, verdict := range []struct{ name, kind string }{{"done", "review"}, {"not_done", "idle"}} {
		t.Run(verdict.name, func(t *testing.T) {
			c := newCutTask(t, verdict.name, verdict.kind, cutAtVerdict, false)
			manager := func(refuse func(ledger, state string) bool) (*refusingStore, func()) {
				store := &refusingStore{DB: c.database, refuse: refuse}
				_, stop := c.next(store)
				return store, stop
			}
			for range 3 { // nothing can be saved
				store, stop := manager(func(ledger, _ string) bool { return ledger != "" })
				if !pollUntil(10*time.Second, func() bool { return store.refused.Load() > 0 }) {
					t.Fatal("the manager did not get to the message")
				}
				if told, owed := c.toldMoreThan(0, 300*time.Millisecond), c.owed(); told || !owed {
					t.Fatalf("told before the ledger has it: %v; still owed: %v", told, owed)
				}
				stop()
			}
			for range 3 { // that it is to be told can be saved, that it was told cannot
				_, stop := manager(func(ledger, _ string) bool { return strings.Contains(ledger, `"told":`) })
				c.told()
				stop()
				if c.owed() {
					t.Fatal("still owed, though the ledger has the message")
				}
			}
			_, stop := c.next(nil)
			defer stop()
			c.told()
			if again := c.hub.judgeCalls.Load() - c.judged; again != 0 {
				t.Fatalf("the judge was asked %d times more", again)
			}
		})
	}
}

// TestVerdictFollowedAfterFailedWrites: what follows a verdict could not be saved at first, and the manager runs on: its
// next look at the tasks (every 30 seconds) does it, without a restart and without asking the judge again.
func TestVerdictFollowedAfterFailedWrites(t *testing.T) {
	fastSupervision(t)
	state := func(_, state string) bool { return state == "pending_review" }
	signal := func(ledger, _ string) bool { return strings.Contains(ledger, `"signal":{`) }
	for _, tc := range []struct {
		name, verdict, kind, state string
		refuse                     func(ledger, state string) bool
		times                      int32
		within                     time.Duration
	}{
		{"the task's state", "done", "review", "pending_review", state, 1, 75 * time.Second},
		{"the message once", "not_done", "idle", "", signal, 1, 15 * time.Second}, // tried again at once
		{"the message", "not_done", "idle", "", signal, 3, 75 * time.Second},
	} {
		for _, fresh := range []bool{true, false} { // judged as the agent finishes, or by the next manager's look
			t.Run(fmt.Sprintf("%s/fresh=%v", tc.name, fresh), func(t *testing.T) {
				t.Parallel()
				c := newVerdictTask(t, tc.verdict, tc.kind)
				if !fresh {
					c = newCutTask(t, tc.verdict, tc.kind, cutBeforeVerdict, false)
				}
				store := &refusingStore{DB: c.database}
				store.refuse = func(ledger, state string) bool { return store.refused.Load() < tc.times && tc.refuse(ledger, state) }
				s, _ := c.next(store)
				if fresh {
					c.works(s)
					c.finishes(s, "done", "All tests pass.")
				}
				if !c.toldMoreThan(0, tc.within) {
					t.Fatalf("not told; %d writes refused, still owed %v", store.refused.Load(), c.owed())
				}
				c.told()
				if state, judged, refused := c.state(s), c.hub.judgeCalls.Load()-c.judged, store.refused.Load(); state != tc.state || judged != 1 || refused != tc.times {
					t.Fatalf("the task is %q, judged %d times, %d writes refused", state, judged, refused)
				}
				if !pollUntil(5*time.Second, func() bool { return !c.owed() }) {
					t.Fatal("still owed")
				}
			})
		}
	}
}

// staleStart: s hears late of a start whose turn is the one that was judged already, and no turn follows it.
func (c *cutTask) staleStart(s *assistant.Service) {
	c.works(s)
	c.agent(s, proto.StatusIdle, time.Now().UTC().Add(time.Second), c.rest.Rev+1)
}

// TestVerdictPutBackIsOwedAgain: a stale start takes the wait for review off the task, and the verdict is put back. When
// that cannot be saved it stays owed, for the work as it is since the start, and the next manager does it. The
// supervisor, who was told before the start, is not told again.
func TestVerdictPutBackIsOwedAgain(t *testing.T) {
	fastSupervision(t)
	c := newVerdictTask(t, "done", "review")
	var down atomic.Bool
	store := &refusingStore{DB: c.database, refuse: func(_, state string) bool { return down.Load() && state == "pending_review" }}
	s, stop := c.next(store)
	waits := func(s *assistant.Service) func() bool {
		return func() bool { return !c.owed() && c.state(s) == "pending_review" }
	}
	c.works(s)
	c.finishes(s, "done", "All tests pass.")
	c.told()
	if !pollUntil(5*time.Second, waits(s)) {
		t.Fatal("the task does not wait for its review")
	}
	down.Store(true)
	c.staleStart(s)
	if !pollUntil(20*time.Second, func() bool { return store.refused.Load() > 0 }) {
		t.Fatal("the verdict was not put back")
	}
	if !pollUntil(5*time.Second, c.owed) {
		t.Fatal("what could not be saved is not owed")
	}
	stop()
	s, _ = c.next(nil)
	if !pollUntil(20*time.Second, waits(s)) {
		t.Fatalf("the task is %q, still owed %v", c.state(s), c.owed())
	}
	c.toldAndJudgedOnce()
}

// TestPutBackWaitsForTheLedger: while the ledger cannot say that what follows a verdict is owed once more, nothing follows:
// a manager that ended then would leave a task that waits for nobody. It is put back once the ledger can be saved.
func TestPutBackWaitsForTheLedger(t *testing.T) {
	fastSupervision(t)
	c := newVerdictTask(t, "done", "review")
	var down atomic.Bool
	store := &refusingStore{DB: c.database, refuse: func(ledger, _ string) bool { return down.Load() && strings.Contains(ledger, `"owed":true`) }}
	s, _ := c.next(store)
	waits := func() bool { return !c.owed() && c.state(s) == "pending_review" }
	c.works(s)
	c.finishes(s, "done", "All tests pass.")
	c.told()
	if !pollUntil(5*time.Second, waits) {
		t.Fatal("the task does not wait for its review")
	}
	down.Store(true)
	c.staleStart(s)
	if !pollUntil(20*time.Second, func() bool { return store.refused.Load() > 0 }) {
		t.Fatal("the verdict was not put back")
	}
	if pollUntil(time.Second, func() bool { return c.state(s) == "pending_review" }) {
		t.Fatal("the task waits for its review again, and the ledger does not say what is owed")
	}
	down.Store(false)
	if !pollUntil(45*time.Second, waits) { // the end is looked at again after half a minute, or by the sweep
		t.Fatalf("the task is %q, still owed %v", c.state(s), c.owed())
	}
	c.toldAndJudgedOnce()
}

// TestNextManagerPutsTheVerdictBack: a manager heard a stale start, which took the wait for review and the check off the
// task, and ended before the agent was at rest for long enough. The next one puts the verdict back; also when the sweep
// of the first one saw the agent at rest meanwhile, and left the verdict to the turn's end.
func TestNextManagerPutsTheVerdictBack(t *testing.T) {
	fastSupervision(t)
	for _, tc := range []struct {
		name, verdict, kind, state string
		swept                      bool
	}{{"done", "done", "review", "pending_review", false}, {"needs user", "needs_user", "idle", "", false}, {"swept", "done", "review", "pending_review", true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := newVerdictTask(t, tc.verdict, tc.kind)
			// stands: the task is as its verdict left it, or as a start did.
			stands := func(s *assistant.Service, want bool) func() bool {
				return func() bool {
					td := readStaleTodo(t, s, cutTaskID)
					return want == (!c.owed() && td.Check != nil && td.Supervision.ResumedAt == nil && td.Supervision.State == tc.state &&
						(td.Supervision.Waits != nil) == (tc.verdict == "needs_user"))
				}
			}
			s, stop := c.next(nil)
			c.works(s)
			c.finishes(s, "done", "All tests pass.")
			c.told()
			if !pollUntil(5*time.Second, c.noted) || !pollUntil(5*time.Second, stands(s, true)) {
				t.Fatal("what follows the verdict is not done")
			}
			stop()

			soon := c.settlesAfter(time.Hour.Milliseconds())
			s, _ = restartOnHoldingHub(t, &holdingHub{rrHub: c.hub}, c.database)
			rr5NodeSessions(s, "box", c.rest)
			c.works(s)
			if !pollUntil(5*time.Second, stands(s, false)) {
				t.Fatal("the start was not heard")
			}
			c.agent(s, proto.StatusIdle, time.Now().UTC().Add(time.Second), c.rest.Rev+1)
			if tc.swept {
				stop = c.run(s) // which looks at every task first
				if pollUntil(3*time.Second, c.recovered) || stands(s, true)() {
					t.Fatal("the sweep took the round for done with")
				}
				stop()
			}
			s.Close()
			c.settlesAfter(soon)
			s, _ = c.next(nil)
			if !pollUntil(20*time.Second, stands(s, true)) {
				t.Fatalf("the task is %q, still owed %v", c.state(s), c.owed())
			}
			c.toldAndJudgedOnce()
		})
	}
}

// TestStandInVerdictKeepsItsRecovery: a turn that ended with the runtime's stand-in for a reply has a recovery of its own.
// It has it too when the manager ended right after the verdict: the next one begins it, and the supervisor is not told
// that the agent stopped.
func TestStandInVerdictKeepsItsRecovery(t *testing.T) {
	fastSupervision(t)
	c := newVerdictTask(t, "not_done", "idle")
	c.endsAt(cutAtVerdict, false, func(s *assistant.Service) {
		c.works(s)
		// Its agent has said that it is blocked: else the stand-in is answered before it is judged.
		if res := callAgentTool(t, s, "box", cutAgentID, "report_to_supervisor", json.RawMessage(`{"kind":"blocked","text":"Waits for a key."}`)); res.IsError {
			t.Fatalf("report: %+v", res.Content)
		}
		c.finishes(s, "done", "No response requested.")
	})
	if !c.owed() {
		t.Fatal("the verdict was kept without what it owes")
	}
	c.next(nil)
	recovers := func() bool {
		var doc map[string]json.RawMessage
		_, err := c.database.Setting(t.Context(), "assistant.sentinel_recovery", &doc)
		return err == nil && len(doc[cutTaskID]) > 0
	}
	if !pollUntil(20*time.Second, func() bool { return !c.owed() && recovers() }) {
		t.Fatalf("its recovery did not begin; still owed %v", c.owed())
	}
	if c.toldMoreThan(0, time.Second) {
		t.Fatalf("the supervisor was told %q", c.messages()[0])
	}
}

// TestNewsForAnOpenQuestionStaysOwed: an agent ends a turn while the owner still decides. The supervisor's message about it
// could not be saved, so a manager that starts later sends it.
func TestNewsForAnOpenQuestionStaysOwed(t *testing.T) {
	fastSupervision(t)
	const news = "needs_user_external_info"
	c := newVerdictTask(t, "not_done", news)
	at := time.Now().UTC().Add(-time.Minute)
	c.supervised("needs_user", fmt.Sprintf(`[{"at":%q,"verdict":"needs_user","round":1,"reason":"Which of the two?"}]`, at.Format(time.RFC3339Nano)), at)
	store := &refusingStore{DB: c.database, unsent: news}
	s, stop := c.next(store)
	c.works(s)
	c.finishes(s, "done", "The second one is gone.")
	if !pollUntil(10*time.Second, func() bool { return store.refused.Load() > 0 }) {
		t.Fatal("the message was not raised")
	}
	if pollUntil(time.Second, func() bool { return !c.owed() }) {
		t.Fatal("the message is saved nowhere, and nothing is owed")
	}
	stop()
	sent := len(c.messages())
	c.next(nil)
	if !c.toldMoreThan(sent, 10*time.Second) || !pollUntil(5*time.Second, func() bool { return !c.owed() }) {
		t.Fatalf("not told; still owed %v", c.owed())
	}
}
