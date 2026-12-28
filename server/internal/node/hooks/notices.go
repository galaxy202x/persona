package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A resident node's notification (`personad notify`) does not end with the command that asked for it (#42030). The
// node makes the call itself: while the transport under the connection is lost the call waits, and once the manager
// resumes it the answer comes. The command is told "kept" when the connection is known to be lost, when the manager
// cannot take it now, or after NoticeWait without an answer. By then it is in the spool, as standby keeps one, so that
// it outlives the node too; it leaves the spool once the manager answered. If the connection ends first, the next
// connection's Node replays it (spool_replay.go). Every try has the same id, by which a manager drops a repeat.

// NoticeWait bounds how long a command waits for the manager's answer.
var NoticeWait = 15 * time.Second

// lostCheck is how often a waiting command looks whether the transport was lost.
const lostCheck = 100 * time.Millisecond

// link is the node's connection as Notify sees it (*rpc.Peer).
type link interface {
	Lost() bool
	Done() <-chan struct{}
}

// NotifyCall hands the manager one notification under id. An error is the manager's refusal (*rpc.Error) or the
// connection's end; what is wrong with the notification itself is in the reply.
type NotifyCall func(ctx context.Context, req nodeclient.Request, id string) (nodeclient.NotifyReply, error)

type liveKey struct{} // the number of a try that the node makes for its command, from 0

// Try is the id to send with this try of notification id, by which the manager drops a repeat, and whether the node makes
// the try for its command: the manager then need not ask its database. A manager that does not know such a try would ask
// all the same, so it gets the very first one without an id, as before, and every later one as a replay.
func (o *Observer) Try(ctx context.Context, id string) (sendID string, live bool) {
	try, live := ctx.Value(liveKey{}).(int)
	knows := o.firstTry.Load()
	if live && try == 0 && !knows {
		return "", false
	}
	return id, live && knows && id != ""
}

// NoticeProblem says why input is no notification anybody can send; "" when it is one.
func NoticeProblem(input json.RawMessage) string {
	var nr nodeclient.NotifyRequest
	if json.Unmarshal(input, &nr) != nil {
		return "bad request"
	}
	if strings.TrimSpace(nr.Title) == "" && strings.TrimSpace(nr.Body) == "" {
		return "the notification is empty"
	}
	return ""
}

// notice is one notification on its way. Whoever comes first decides: the command going away (gone), the command
// being told "kept" (kept, with the entry in the spool), or the manager's answer (settled).
type notice struct {
	sp    *Spool
	entry spoolEntry
	call  func(context.Context) (nodeclient.NotifyReply, error)
	allow func(spoolEntry) bool // false: the user stopped what it is about (Replay.allows)
	away  chan struct{}         // closed when the manager first cannot take it now
	done  chan nodeclient.NotifyReply

	mu                  sync.Mutex
	gone, kept, settled bool
}

// Notify sends req for a command that waits as long as ctx. A command that goes away while it waits gives its
// notification up, unless the manager has it already; once told "kept", the notification is the node's. r is the replay of
// this connection: it makes the call, and says whether one may still be sent later than it was asked for.
func (o *Observer) Notify(ctx context.Context, peer link, sp *Spool, req nodeclient.Request, r *Replay) nodeclient.NotifyReply {
	if problem := NoticeProblem(req.Input); problem != "" {
		return nodeclient.NotifyReply{Error: problem}
	}
	e := NewEntry(uuid.NewString(), time.Now().UTC(), "notify", req)
	if hc := hookCallOf(ctx); hc != nil {
		e.Request = hc.sent // as it came: the replay resolves its pane again
	}
	if r.noticeOwner != nil {
		// A stop can close the pane and a restart can lose the shared task.
		e.Request.SessionID, e.SharedWorkflow = r.noticeOwner(req.Pane)
	}
	n := &notice{sp: sp, entry: e, allow: r.allows, away: make(chan struct{}), done: make(chan nodeclient.NotifyReply, 1),
		call: func(ctx context.Context) (nodeclient.NotifyReply, error) { return r.notifyCall(ctx, req, e.ID) }}
	own, cancel := context.WithCancel(context.WithoutCancel(ctx))
	o.noticeStarted()
	sp.hold(e.ID)
	go func() {
		defer o.noticeEnded()
		defer cancel()
		n.done <- n.handOver(own, peer)
	}()
	look, late := time.NewTicker(lostCheck), time.NewTimer(NoticeWait)
	defer look.Stop()
	defer late.Stop()
	for !peer.Lost() {
		select {
		case rep := <-n.done:
			return rep
		case <-look.C:
			continue
		case <-n.away:
		case <-late.C:
		case <-ctx.Done():
			if !nodeLifeOver(ctx) { // the command went away, not the connection
				return n.giveUp(cancel, ctx.Err())
			}
		}
		break
	}
	return n.keep(cancel)
}

// keep puts the notification in the spool and says so, unless the manager answered meanwhile.
func (n *notice) keep(cancel context.CancelFunc) nodeclient.NotifyReply {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.settled {
		return <-n.done
	}
	rep := n.keepLocked()
	if !n.kept {
		n.gone = true
		cancel()
	}
	return rep
}

func (n *notice) keepLocked() nodeclient.NotifyReply {
	dropped, err := n.sp.Add(n.entry)
	if err != nil {
		return nodeclient.NotifyReply{Error: "could not keep it for the manager: " + err.Error()}
	}
	if dropped > 0 {
		n.sp.log("spool: full, dropped the %d oldest", dropped)
	}
	n.kept = true
	return nodeclient.NotifyReply{Queued: true}
}

func (n *notice) giveUp(cancel context.CancelFunc, why error) nodeclient.NotifyReply {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.settled {
		return <-n.done
	}
	n.gone = true
	cancel()
	return nodeclient.NotifyReply{Error: why.Error()}
}

// handOver makes the call until the manager took the notification, refused it, or the connection ended. "Not now" (the
// manager cannot reach the hub, or still sends an earlier try) is asked again after the waits of a replay's retries.
// So is, of one the command was told is kept, a failure on this side, and a refusal, SpoolTriesMost times in all.
func (n *notice) handOver(ctx context.Context, peer link) nodeclient.NotifyReply {
	for tries, i := 0, 0; ; i++ {
		if i > 0 && !ended(peer, nil) && !n.allow(n.entry) { // after the end, the next connection's replay asks
			return n.stopped()
		}
		rep, err := n.call(context.WithValue(ctx, liveKey{}, i))
		if rep, settled := n.settle(peer, rep, err, &tries); settled {
			return rep
		}
		t := time.NewTimer(RetryWait(i))
		select {
		case <-t.C:
		case <-peer.Done():
		case <-ctx.Done():
		}
		t.Stop()
	}
}

// stopped ends a notification that waited for its next try when the user stopped what it is about: nobody gets it.
func (n *notice) stopped() nodeclient.NotifyReply {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.kept {
		n.sp.log("spool: notification %s blocked by stop-loss, dropped unsent", n.entry.ID)
		if err := n.sp.remove(n.entry.ID); err != nil {
			n.sp.log("spool: %v", err)
		}
	}
	n.settled = true
	n.sp.letGo(n.entry.ID, n.kept)
	return nodeclient.NotifyReply{Error: "what it is about was stopped before it could be sent"}
}

// settle decides what a try's answer means; false: it is tried again. When the connection ends, the notification is in
// the spool for the next one: already, or now.
func (n *notice) settle(peer link, rep nodeclient.NotifyReply, err error, tries *int) (nodeclient.NotifyReply, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	left := false // it was in the spool and is not any more
	var refused *rpc.Error
	switch {
	case n.gone:
	case err != nil && ended(peer, err):
		if !n.kept {
			rep = n.keepLocked()
		}
	case errors.As(err, &refused) && (refused.Code == nodeproto.ErrHubAway || refused.Code == nodeproto.ErrSpoolBusy) &&
		time.Since(n.entry.At) < SpoolMaxAge:
		select {
		case <-n.away:
		default:
			close(n.away)
		}
		return rep, false
	case err != nil && refused == nil && n.kept && time.Since(n.entry.At) < SpoolMaxAge:
		return rep, false // it did not get to the manager, and the command was told that it is kept
	case refused != nil && n.kept && *tries+1 < SpoolTriesMost:
		*tries++
		return rep, false
	default:
		if n.kept {
			if err != nil || rep.Error != "" {
				n.sp.log("spool: notification %s not sent: %s", n.entry.ID, rep.Error)
			}
			if err := n.sp.remove(n.entry.ID); err != nil {
				n.sp.log("spool: %v", err)
			}
			left = true
		}
	}
	n.settled = true
	n.sp.letGo(n.entry.ID, left)
	return rep, true
}

// ended says whether a call failed because the connection ended. Its error may be the cause of the end.
func ended(peer link, err error) bool {
	select {
	case <-peer.Done():
		return true
	default:
		return errors.Is(err, rpc.ErrClosed)
	}
}

func (o *Observer) noticeStarted() {
	o.mu.Lock()
	o.notices++
	o.mu.Unlock()
}

func (o *Observer) noticeEnded() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.notices--; o.notices == 0 && o.quiet != nil {
		close(o.quiet)
		o.quiet = nil
	}
}

// noticesDone is closed once no notification is on its way; nil when none is.
func (o *Observer) noticesDone() <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.notices == 0 {
		return nil
	}
	if o.quiet == nil {
		o.quiet = make(chan struct{})
	}
	return o.quiet
}
