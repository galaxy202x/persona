package clientoptest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/clientop"
)

// StartRequest builds the first POST or a repeat under the same operation ID.
func StartRequest(ctx context.Context, token, op string) *http.Request {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "https://hub.example.com/api/v1/assistant/conversations",
		strings.NewReader(`{"prompt":"Plan a weekend trip.","main":true}`))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	if op != "" {
		r.Header.Set("X-Persona-Op-Id", op)
	}
	return r
}

// StartAgainHub is one hub behind its real conversation-start route, with its receipt store and the bus a manager
// connects to (#42570).
type StartAgainHub struct {
	// Post sends the same start under op, as the same device.
	Post func(op string) (int, map[string]any)
	// Connect replaces the manager's connection by one that advertises deduplication by operation id, or does not.
	// serve answers each start that reaches it; a nil answer closes the connection without one.
	Connect func(dedup bool, serve func(op string) *assistantwire.HTTPResponse)
	// Disconnect leaves no manager connected, and returns once the hub knows.
	Disconnect func()
	// Receipt reads the stored receipt, Put overwrites it: what a hub restart, the timeout or an older hub leaves.
	Receipt func(op string) *db.ClientOp
	Put     func(db.ClientOp)
	// HoldTakeBack runs hold just before each receipt is taken back for a repeated start; nil stops that.
	HoldTakeBack func(hold func())
	Close        func()
}

type startFailer interface {
	Helper()
	Fatalf(format string, args ...any)
}

// startScript is how the manager treats the next start that reaches it.
type startScript struct {
	pre     string // refused or cut off before its record is read: "400", "409", "500", "cut"
	fresh   string // with no record of the operation: "open", "doubt-open", "doubt", "none", "busy"
	lost    bool   // the work is done and the reply is lost
	restart bool   // the hub restarts while the request runs
}

type startRecord struct {
	state   string // done, failed, unknown
	ran     bool   // an unknown start that did open the conversation
	session string
}

// startManager is the checker's manager. With dedup it keeps what it did under each operation id and answers a
// repeat from that, as assistant_start_ops does; without, every start that reaches it opens another conversation.
type startManager struct {
	mu      sync.Mutex
	asked   int // starts that reached a manager
	opened  int // conversations opened
	records map[string]startRecord
	script  startScript
	reply   *assistantwire.HTTPResponse // what the last start was answered, nil when it got no answer
	restart func(op string)
}

func startReply(status int, body string) *assistantwire.HTTPResponse {
	return &assistantwire.HTTPResponse{Status: status, Header: map[string][]string{"Content-Type": {"application/json"}}, Body: []byte(body)}
}

func (m *startManager) serve(dedup bool) func(string) *assistantwire.HTTPResponse {
	return func(op string) *assistantwire.HTTPResponse {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.asked++
		m.reply = nil
		s := m.script
		if s.restart {
			m.restart(op)
		}
		switch s.pre {
		case "cut":
			return nil
		case "400":
			m.reply = startReply(400, `{"error":"space is not registered"}`)
			return m.reply
		case "409":
			m.reply = startReply(409, `{"code":"op_id_reused","error":"conflict"}`)
			return m.reply
		case "500":
			m.reply = startReply(500, `{"error":"internal error"}`)
			return m.reply
		}
		open := func() string {
			m.opened++
			return fmt.Sprintf("s%d", m.opened)
		}
		opened := func(session string) *assistantwire.HTTPResponse {
			return startReply(200, `{"session":{"machine_id":"m1","session_id":"`+session+`"}}`)
		}
		const doubt, none = `{"code":"node_unreachable","delivered":"unknown","retryable":false,"error":"the computer dropped out"}`,
			`{"code":"launcher_missing","delivered":"none","retryable":false,"error":"no such launcher"}`
		var reply *assistantwire.HTTPResponse
		rec, known := m.records[op]
		switch {
		case !dedup:
			reply = opened(open())
		case !known:
			switch s.fresh {
			case "doubt-open":
				rec, reply = startRecord{state: "unknown", ran: true, session: open()}, startReply(502, doubt)
			case "doubt":
				rec, reply = startRecord{state: "unknown"}, startReply(502, doubt)
			case "none":
				rec, reply = startRecord{state: "failed"}, startReply(503, none)
			case "busy":
				reply = startReply(503, `{"code":"node_unreachable","delivered":"none","retryable":true,"error":"the computer is offline"}`)
			default:
				rec = startRecord{state: "done", session: open()}
				reply = opened(rec.session)
			}
			if rec.state != "" {
				m.records[op] = rec
			}
		case rec.state == "done", rec.state == "unknown" && rec.ran: // the second is what asking the computer finds
			rec.state = "done"
			m.records[op] = rec
			reply = opened(rec.session)
		case rec.state == "failed":
			reply = startReply(503, none)
		default:
			reply = startReply(502, `{"code":"assistant_in_doubt","delivered":"unknown","retryable":false,"error":"still in doubt"}`)
		}
		if s.lost {
			return nil
		}
		m.reply = reply
		return reply
	}
}

// startAnswer is what of an answer the checks compare.
type startAnswer struct {
	Status                          int
	Code, Delivered, Session, State string
	Retryable                       bool
}

func startAnswerOf(status int, body map[string]any) startAnswer {
	a := startAnswer{Status: status}
	a.Code, _ = body["code"].(string)
	a.Delivered, _ = body["delivered"].(string)
	a.State, _ = body["state"].(string)
	a.Retryable, _ = body["retryable"].(bool)
	if session, ok := body["session"].(map[string]any); ok {
		a.Session, _ = session["session_id"].(string)
	}
	return a
}

func startAnswerOfReply(reply *assistantwire.HTTPResponse) startAnswer {
	var body map[string]any
	_ = json.Unmarshal(reply.Body, &body)
	return startAnswerOf(reply.Status, body)
}

// startReceipt is the model's receipt: what the rules of #42570 say the hub keeps, worked out from the requests and
// the manager's answers alone.
type startReceipt struct {
	state  string       // done, failed, unknown
	marked bool         // claimed for a deduplicating manager
	flag   bool         // an older hub's reconcile_start: a lost reply from a deduplicating manager
	stuck  bool         // still pending past the hub's bound
	answer *startAnswer // nil without a result
}

// startRun is one operation id against one hub, with the model beside it.
type startRun struct {
	t       *testing.T
	f       startFailer
	hub     StartAgainHub
	op      string
	manager *startManager
	conn    string // "", "legacy", "dedup"
	receipt *startReceipt
}

var startRunSeq struct {
	sync.Mutex
	n int
}

func newStartRun(t *testing.T, f startFailer, open func(*testing.T) StartAgainHub) *startRun {
	startRunSeq.Lock()
	startRunSeq.n++
	n := startRunSeq.n
	startRunSeq.Unlock()
	r := &startRun{t: t, f: f, hub: open(t), op: fmt.Sprintf("00000000-0000-4000-8000-%012d", 425700000+n),
		manager: &startManager{records: map[string]startRecord{}}}
	r.manager.restart = func(op string) {
		got := r.hub.Receipt(op)
		at := time.Now().Add(-time.Minute) // past the grace in which the slot switched away from may still finish
		got.State, got.Result, got.RecoveredAt = "unknown", nil, &at
		r.hub.Put(*got)
	}
	return r
}

func (r *startRun) connect(dedup bool) {
	r.conn = "legacy"
	if dedup {
		r.conn = "dedup"
	}
	r.hub.Connect(dedup, r.manager.serve(dedup))
}

func (r *startRun) disconnect() {
	r.conn = ""
	r.hub.Disconnect()
}

// expire leaves the receipt pending past the hub's bound, as a start that never recorded an outcome.
func (r *startRun) expire() {
	got := r.hub.Receipt(r.op)
	got.State, got.Result, got.RecoveredAt, got.UpdatedAt = "pending", nil, nil, time.Now().Add(-clientop.PendingStaleAfter-time.Minute)
	r.hub.Put(*got)
	r.receipt.state, r.receipt.stuck, r.receipt.answer = "pending", true, nil
}

// older rewrites the receipt as a hub before the claim's mark stored it.
func (r *startRun) older() {
	got := r.hub.Receipt(r.op)
	var target map[string]json.RawMessage
	if err := json.Unmarshal(got.Target, &target); err != nil {
		r.f.Fatalf("stored target %s: %v", got.Target, err)
	}
	delete(target, "start_dedup")
	got.Target, _ = json.Marshal(target)
	r.hub.Put(*got)
	r.receipt.marked = false
}

var startTimedOut = startAnswer{Status: 504, Code: clientop.TimeoutCode, Delivered: "unknown"}

// post sends the start once more and checks the answer, the receipt and what reached the manager against the model.
func (r *startRun) post(s startScript) startAnswer {
	r.f.Helper()
	before, asked := r.hub.Receipt(r.op), r.manager.asked
	r.manager.mu.Lock()
	r.manager.script, r.manager.reply = s, nil
	r.manager.mu.Unlock()
	status, body := r.hub.Post(r.op)
	got := startAnswerOf(status, body)
	r.manager.mu.Lock()
	reply, asks := r.manager.reply, r.manager.asked-asked
	r.manager.mu.Unlock()
	conn := r.conn
	if asks > 0 && reply == nil { // the manager closed its connection instead of answering
		r.disconnect()
	}

	rec, first := r.receipt, r.receipt == nil
	ask := conn != "" && (first || rec.state == "unknown" && conn == "dedup" &&
		(rec.flag || rec.marked && (rec.answer == nil || rec.answer.Delivered == "unknown")))
	if want := map[bool]int{true: 1}[ask]; asks != want {
		r.f.Fatalf("%+v reached the manager %d times, want %d (receipt %+v, manager %q); got %+v", s, asks, want, rec, conn, got)
	}
	if r.manager.opened > 1 {
		r.f.Fatalf("%+v opened conversation number %d under one operation id", s, r.manager.opened)
	}
	unchanged := func() {
		r.f.Helper()
		after := r.hub.Receipt(r.op)
		if (before == nil) != (after == nil) || before != nil && (after.State != before.State || !bytes.Equal(after.Result, before.Result) ||
			!bytes.Equal(after.Target, before.Target) || after.Digest != before.Digest) {
			r.f.Fatalf("%+v changed the receipt: %+v, was %+v", s, after, before)
		}
	}
	var want startAnswer
	switch {
	case conn == "":
		want = startAnswer{Status: 503, Code: assistantwire.CodeAssistantOffline}
		unchanged()
	case !ask && rec.stuck: // the hub's bound has passed: the timeout is recorded and answered
		rec.state, rec.stuck, rec.answer = "unknown", false, &startTimedOut
		want = startTimedOut
	case !ask:
		want = startAnswer{Status: 202, State: "unknown"}
		if rec.answer != nil {
			want = *rec.answer
		}
		unchanged()
	case s.restart: // the answer went to nobody, and the receipt has no result
		marked := conn == "dedup"
		if !first {
			marked = rec.marked
		}
		r.receipt = &startReceipt{state: "unknown", marked: marked}
		if left := r.hub.Receipt(r.op); left == nil || left.State != "unknown" || len(left.Result) != 0 {
			r.f.Fatalf("%+v: a restart left %+v", s, left)
		}
		return got
	case first:
		want = startAnswer{Status: 502, Code: assistantwire.CodeAssistantInDoubt, Delivered: "unknown"}
		if reply != nil {
			want = startAnswerOfReply(reply)
		}
		switch {
		case want.Delivered == "none" && want.Retryable: // nothing reached the computer: the same id may run again
			r.receipt = nil
		case want.Status == 200:
			r.receipt = &startReceipt{state: "done", answer: &want}
		case want.Delivered == "none" || want.Status == 400 || want.Status == 409:
			r.receipt = &startReceipt{state: "failed", answer: &want}
		default:
			r.receipt = &startReceipt{state: "unknown", marked: conn == "dedup", answer: &want,
				flag: conn == "dedup" && want.Code == assistantwire.CodeAssistantInDoubt}
		}
	case reply != nil && reply.Status == 200: // the manager's record: the conversation
		want = startAnswerOfReply(reply)
		r.receipt = &startReceipt{state: "done", answer: &want}
	case reply != nil && startAnswerOfReply(reply).Delivered == "none" && !startAnswerOfReply(reply).Retryable: // nothing was started
		want = startAnswerOfReply(reply)
		r.receipt = &startReceipt{state: "failed", answer: &want}
	default: // the repeated request was refused or lost: the first answer stands, and can be asked about again
		want = startAnswer{Status: 202, State: "unknown"}
		if rec.answer != nil {
			want = *rec.answer
		}
		unchanged()
	}
	if got != want {
		r.f.Fatalf("%+v answered %+v, want %+v (receipt before %+v, manager %q)", s, got, want, rec, conn)
	}
	if after := r.hub.Receipt(r.op); (after == nil) != (r.receipt == nil) || after != nil && after.State != r.receipt.state {
		r.f.Fatalf("%+v left the receipt %+v, want %+v", s, after, r.receipt)
	}
	return got
}

// CheckStartAskedAgain checks that a conversation start whose answer was lost gets a final answer when it is asked
// about again under the same operation id (#42570): through the manager that keeps starts by operation id, never by
// starting a second conversation, and never by taking a refusal of the repeated request for the first outcome.
func CheckStartAskedAgain(t *testing.T, open func(*testing.T) StartAgainHub) {
	run := func(t *testing.T) *startRun {
		r := newStartRun(t, t, open)
		t.Cleanup(r.hub.Close)
		return r
	}
	opened := startAnswer{Status: 200, Session: "s1"}
	want := func(t *testing.T, got, want startAnswer) {
		t.Helper()
		if got != want {
			t.Fatalf("answered %+v, want %+v", got, want)
		}
	}
	t.Run("the computer dropped out", func(t *testing.T) {
		r := run(t)
		r.connect(true)
		want(t, r.post(startScript{fresh: "doubt-open"}), startAnswer{Status: 502, Code: "node_unreachable", Delivered: "unknown"})
		want(t, r.post(startScript{}), opened)
		want(t, r.post(startScript{}), opened) // from the receipt
		if r.manager.asked != 2 || r.manager.opened != 1 {
			t.Fatalf("the manager was asked %d times and opened %d conversations, want 2 and 1", r.manager.asked, r.manager.opened)
		}
	})
	t.Run("the start timed out", func(t *testing.T) {
		r := run(t)
		r.connect(true)
		r.post(startScript{restart: true})
		r.expire()
		want(t, r.post(startScript{}), startTimedOut)
		want(t, r.post(startScript{}), opened)
		if r.manager.opened != 1 {
			t.Fatalf("opened %d conversations", r.manager.opened)
		}
	})
	t.Run("the hub restarted", func(t *testing.T) {
		for _, arrived := range []bool{true, false} {
			r := run(t)
			r.connect(true)
			script := startScript{restart: true}
			if !arrived {
				script.pre = "cut"
			}
			r.post(script)
			if r.conn == "" {
				r.connect(true)
			}
			want(t, r.post(startScript{}), opened)
			if r.manager.opened != 1 || r.hub.Receipt(r.op).State != "done" {
				t.Fatalf("arrived %v: opened %d conversations, receipt %+v", arrived, r.manager.opened, r.hub.Receipt(r.op))
			}
		}
	})
	t.Run("a refused repeat keeps the first answer", func(t *testing.T) {
		offline := startAnswer{Status: 503, Code: assistantwire.CodeAssistantOffline}
		for _, tc := range []struct {
			name   string
			first  startScript
			refuse func(*startRun) startAnswer
			answer *startAnswer // when the repeat is not answered from the receipt
		}{
			{name: "manager away", first: startScript{fresh: "doubt-open"}, answer: &offline,
				refuse: func(r *startRun) startAnswer { r.disconnect(); return r.post(startScript{}) }},
			{name: "manager without the capability", first: startScript{fresh: "doubt-open"},
				refuse: func(r *startRun) startAnswer { r.connect(false); return r.post(startScript{}) }},
			{name: "not delivered", first: startScript{pre: "cut"},
				refuse: func(r *startRun) startAnswer { return r.post(startScript{fresh: "busy"}) }},
			{name: "operation id refused", first: startScript{fresh: "doubt-open"},
				refuse: func(r *startRun) startAnswer { return r.post(startScript{pre: "409"}) }},
			{name: "refused 400", first: startScript{fresh: "doubt-open"},
				refuse: func(r *startRun) startAnswer { return r.post(startScript{pre: "400"}) }},
			{name: "refused 500", first: startScript{lost: true},
				refuse: func(r *startRun) startAnswer { return r.post(startScript{pre: "500"}) }},
			{name: "cut off again", first: startScript{fresh: "doubt-open"},
				refuse: func(r *startRun) startAnswer { return r.post(startScript{pre: "cut"}) }},
			{name: "still in doubt", first: startScript{fresh: "doubt"},
				refuse: func(r *startRun) startAnswer { return r.post(startScript{}) }},
		} {
			for _, restarted := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/restarted=%v", tc.name, restarted), func(t *testing.T) {
					r := run(t)
					r.connect(true)
					script := tc.first
					script.restart = restarted // the same start, its receipt left without a result
					first := r.post(script)
					if restarted {
						first = startAnswer{Status: 202, State: "unknown"}
					}
					if r.conn == "" {
						r.connect(true)
					}
					if tc.answer != nil {
						first = *tc.answer
					}
					kept := r.hub.Receipt(r.op)
					want(t, tc.refuse(r), first)
					if after := r.hub.Receipt(r.op); after.State != "unknown" || after.State != kept.State || !bytes.Equal(after.Result, kept.Result) {
						t.Fatalf("the refused repeat left %+v, was %+v", after, kept)
					}
					if tc.name == "still in doubt" {
						return // the manager cannot tell yet: the next repeat asks it again, which the any-order check covers
					}
					r.connect(true)
					want(t, r.post(startScript{}), opened)
					if r.manager.opened != 1 || r.hub.Receipt(r.op).State != "done" {
						t.Fatalf("opened %d conversations, receipt %+v", r.manager.opened, r.hub.Receipt(r.op))
					}
				})
			}
		}
	})
	t.Run("nothing was started", func(t *testing.T) {
		r := run(t)
		r.connect(true)
		r.post(startScript{restart: true, pre: "cut"})
		r.connect(true)
		none := startAnswer{Status: 503, Code: "launcher_missing", Delivered: "none"}
		want(t, r.post(startScript{fresh: "none"}), none)
		want(t, r.post(startScript{}), none) // final: answered from the receipt
		if got := r.hub.Receipt(r.op); got.State != "failed" || r.manager.asked != 2 || r.manager.opened != 0 {
			t.Fatalf("receipt %+v, the manager was asked %d times and opened %d conversations", got, r.manager.asked, r.manager.opened)
		}
	})
	t.Run("a start no manager kept is never repeated", func(t *testing.T) {
		inDoubt := startAnswer{Status: 502, Code: assistantwire.CodeAssistantInDoubt, Delivered: "unknown"}
		t.Run("lost by a manager without the capability", func(t *testing.T) {
			r := run(t)
			r.connect(false)
			want(t, r.post(startScript{lost: true}), inDoubt)
			r.connect(false)
			want(t, r.post(startScript{}), inDoubt)
			r.connect(true) // upgrading afterwards cannot make the original start safe to repeat
			want(t, r.post(startScript{}), inDoubt)
			if r.manager.asked != 1 || r.manager.opened != 1 {
				t.Fatalf("the manager was asked %d times and opened %d conversations, want 1 and 1", r.manager.asked, r.manager.opened)
			}
		})
		t.Run("left without a result by an older hub", func(t *testing.T) {
			r := run(t)
			r.connect(true)
			r.post(startScript{restart: true})
			r.older()
			for range 2 {
				want(t, r.post(startScript{}), startAnswer{Status: 202, State: "unknown"})
			}
			if r.manager.asked != 1 {
				t.Fatalf("the manager was asked %d times, want 1", r.manager.asked)
			}
		})
		t.Run("an older hub's lost reply is still asked about", func(t *testing.T) {
			r := run(t)
			r.connect(true)
			want(t, r.post(startScript{lost: true}), inDoubt)
			r.older()
			r.connect(true)
			want(t, r.post(startScript{}), opened)
		})
	})
	t.Run("two repeats at once ask the manager once", func(t *testing.T) {
		r := run(t)
		r.connect(true)
		doubt := r.post(startScript{fresh: "doubt-open"})
		arrived, release := make(chan struct{}, 2), make(chan struct{})
		r.hub.HoldTakeBack(func() {
			arrived <- struct{}{}
			<-release
		})
		answers := make(chan startAnswer, 2)
		for range 2 {
			go func() {
				status, body := r.hub.Post(r.op)
				answers <- startAnswerOf(status, body)
			}()
		}
		for range 2 { // both read the receipt in doubt before either takes it back
			select {
			case <-arrived:
			case <-time.After(10 * time.Second):
				t.Fatal("a repeat did not reach the receipt")
			}
		}
		close(release)
		got := []startAnswer{<-answers, <-answers}
		r.hub.HoldTakeBack(nil)
		if got[0] != opened {
			got[0], got[1] = got[1], got[0]
		}
		// The one that took the receipt has the conversation; the other is answered what it read.
		if got[0] != opened || got[1] != doubt || r.manager.asked != 2 || r.manager.opened != 1 || r.hub.Receipt(r.op).State != "done" {
			t.Fatalf("answers %+v, the manager was asked %d times and opened %d conversations, receipt %+v",
				got, r.manager.asked, r.manager.opened, r.hub.Receipt(r.op))
		}
	})
	// Sequences the any-order check failed on before #42570, shrunk and kept.
	t.Run("found in any order", func(t *testing.T) {
		t.Run("a repeat refused for its operation id was not sent and would have been recorded", func(t *testing.T) {
			r := run(t)
			r.connect(true)
			doubt := r.post(startScript{fresh: "doubt"})
			want(t, r.post(startScript{pre: "409", fresh: "open"}), doubt)
		})
		t.Run("a repeat that failed in the manager replaced a lost reply", func(t *testing.T) {
			r := run(t)
			r.connect(true)
			lost := r.post(startScript{lost: true})
			r.connect(true)
			want(t, r.post(startScript{pre: "500"}), lost)
			want(t, r.post(startScript{}), opened)
		})
		t.Run("a start refused before anything was sent was kept as a doubt", func(t *testing.T) {
			r := run(t)
			r.connect(true)
			want(t, r.post(startScript{fresh: "none"}), startAnswer{Status: 503, Code: "launcher_missing", Delivered: "none"})
			if got := r.hub.Receipt(r.op); got.State != "failed" {
				t.Fatalf("receipt %+v, want failed", got)
			}
		})
	})
	t.Run("any order", func(t *testing.T) { checkStartAskedAgainAnyOrder(t, open) })
}

// checkStartAskedAgainAnyOrder draws first outcomes, restarts, timeouts, repeats and changes of the manager in any
// order. The model in startRun.post says what each request must answer and leave; under one operation id at most one
// conversation is opened, and a repeat that was refused leaves the receipt as it was.
func checkStartAskedAgainAnyOrder(t *testing.T, open func(*testing.T) StartAgainHub) {
	rapid.Check(t, func(rt *rapid.T) {
		r := newStartRun(t, rt, open)
		defer r.hub.Close()
		steps := rapid.IntRange(3, 12).Draw(rt, "steps")
		for i := range steps {
			label := func(name string) string { return fmt.Sprintf("%s_%d", name, i) }
			switch action := rapid.SampledFrom([]string{"post", "post", "post", "dedup", "dedup", "legacy", "away", "expire", "older"}).Draw(rt, label("action")); action {
			case "dedup", "legacy":
				r.connect(action == "dedup")
			case "away":
				r.disconnect()
			case "expire":
				if r.receipt != nil && r.receipt.state == "unknown" && r.receipt.answer == nil {
					r.expire()
				}
			case "older":
				if r.receipt != nil && r.receipt.state == "unknown" && !r.receipt.stuck {
					r.older()
				}
			default:
				r.post(startScript{
					pre:     rapid.SampledFrom([]string{"", "", "", "", "400", "409", "500", "cut"}).Draw(rt, label("pre")),
					fresh:   rapid.SampledFrom([]string{"open", "open", "doubt-open", "doubt", "none", "busy"}).Draw(rt, label("fresh")),
					lost:    rapid.IntRange(0, 3).Draw(rt, label("lost")) == 0,
					restart: rapid.IntRange(0, 4).Draw(rt, label("restart")) == 0,
				})
			}
		}
	})
}
