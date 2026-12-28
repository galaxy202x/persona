package extmgr

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// The route that takes back a message the ledger has a row for (docs/protocol.md "Connector API", docs/connectors.md
// "Sent as the user", #5278). The core is RecallSent (sent_recall.go); this is who may ask and how the user agreed.

// mayReadLedger says whether the request is from who may read the ledger of what was sent as the user: one of the
// user's own full devices, or the owner on the hub machine. Never an answer-only device, a pairing token (a script or an
// AI the user paired) or an extension's token, whatever its scopes: the ledger holds the text of what was written in the
// user's name.
func mayReadLedger(ctx context.Context) bool {
	return (byOwnDevice(ctx) || principalOf(ctx).Owner) && principalOf(ctx).Extension == ""
}

// byUsersOwnHand says whether the request is what the user did by hand on their own device: a full device token the
// hub found, never a pairing token, an answer-only device, an extension, or the owner's master token. It is for the acts
// that need no card because the user made them themselves (#1190: a reply typed on the device, a message taken back
// there), and for those only. The owner's token is not enough: any process on the hub machine can read it, and what it
// does cannot be told from a person's in the audit.
func byUsersOwnHand(ctx context.Context) bool {
	return byOwnDevice(ctx) && principalOf(ctx).Extension == ""
}

// errRecallNotConfirmed is a recall request that did not say the user agreed.
var errRecallNotConfirmed = errors.New(`the user has not agreed: send {"confirm": true} once they have`)

// recallStatus is the status each reason a recall did not happen is answered with (docs/connectors.md "Sent as the
// user", Failures); the body carries the reason's code. An error that is not a RecallError is a plain 500.
var recallStatus = map[string]int{
	RecallNotFound:        http.StatusNotFound,
	RecallNotRecallable:   http.StatusConflict,
	RecallTooOld:          http.StatusConflict,
	RecallAlreadyRecalled: http.StatusConflict,
	RecallUnavailable:     http.StatusServiceUnavailable,
	RecallRefused:         http.StatusBadGateway,
	RecallUnknown:         http.StatusGatewayTimeout,
	RecallNoDatabase:      http.StatusServiceUnavailable,
}

// recallLocks shares one recall of a ledger row (RecallSent leaves that to its caller). Every confirmed request that
// finds the flight on its way waits for its actual row and error, never calling the connector itself; the most any
// request waits is one recall's time, however many come at once. The zero value is ready.
type recallLocks struct {
	mu   sync.Mutex
	busy map[int64]*recallFlight
}

type recallFlight struct {
	done     chan struct{}
	cancel   context.CancelFunc
	waiters  int
	canceled bool
	finished bool
	row      db.SentAsUser
	err      error
}

// do runs run once for row id, or shares the flight already running. The flight executes under a
// cancellation-detached context that is canceled only when every attached caller has canceled, so a
// leader disconnect never aborts an active recall for remaining live waiters. A caller arriving
// while a fully-canceled flight is still unwinding waits for it to finish before returning its
// success or starting a fresh flight, keeping at most one recall in flight per row.
func (l *recallLocks) do(ctx context.Context, id int64, run func(context.Context) (db.SentAsUser, error)) (row db.SentAsUser, err error) {
	for {
		l.mu.Lock()
		if f := l.busy[id]; f != nil {
			if f.canceled {
				l.mu.Unlock()
				select {
				case <-f.done:
					if f.err == nil {
						return f.row, nil
					}
					continue
				case <-ctx.Done():
					return db.SentAsUser{}, ctx.Err()
				}
			}
			f.waiters++
			l.mu.Unlock()
			return l.wait(ctx, f)
		}
		if l.busy == nil {
			l.busy = map[int64]*recallFlight{}
		}
		flightCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f := &recallFlight{
			done:    make(chan struct{}),
			cancel:  cancel,
			waiters: 1,
			err:     errors.New("recall ended without a result"),
		}
		l.busy[id] = f
		l.mu.Unlock()

		go func() {
			defer func() {
				cancel()
				l.mu.Lock()
				f.finished = true
				if l.busy[id] == f {
					delete(l.busy, id)
				}
				close(f.done)
				l.mu.Unlock()
			}()
			f.row, f.err = run(flightCtx)
		}()

		return l.wait(ctx, f)
	}
}

func (l *recallLocks) wait(ctx context.Context, f *recallFlight) (db.SentAsUser, error) {
	select {
	case <-f.done:
		return f.row, f.err
	case <-ctx.Done():
		l.mu.Lock()
		shouldCancel := false
		if !f.finished {
			f.waiters--
			if f.waiters == 0 {
				f.canceled = true
				shouldCancel = true
			}
		}
		l.mu.Unlock()
		if shouldCancel {
			f.cancel()
		}
		return db.SentAsUser{}, ctx.Err()
	}
}

// sentRecallRoutes: POST /api/v1/connectors/sent/{id}/recall with {"confirm": true}.
func (h *Manager) sentRecallRoutes(api *http.ServeMux) {
	api.HandleFunc("POST /api/v1/connectors/sent/{id}/recall", func(w http.ResponseWriter, r *http.Request) {
		// Only the user's own device, by hand: not the owner's token (which reads the ledger), a pairing token, an
		// answer-only device or an extension (docs/connectors.md "Sent as the user", Recall).
		if !byUsersOwnHand(r.Context()) {
			writeErrCode(w, http.StatusForbidden, "own_device_only", errors.New("a message can only be taken back on your own device, signed in to the app: "+
				"not with the owner's token on the hub machine, a pairing token, an answer-only device or an extension"))
			return
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id < 1 {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("the id of a row of the ledger, a number from 1"))
			return
		}
		var in struct {
			Confirm bool `json:"confirm"`
		}
		if err := decodeJSONBody(w, r, &in, 4<<10); err != nil && !errors.Is(err, io.EOF) {
			writeBodyErr(w, err, errors.New(`the body is {"confirm": true}`))
			return
		}
		// The user agreed in the app's dialog on their own device (that it is their own device is byUsersOwnHand, from
		// the hub's authentication, not the client's word), and the request says so: no card is shown (#1190, as for a
		// reply the user writes by hand). Without it nothing is tried, and the request does not take a place in line.
		if !in.Confirm {
			writeErrCode(w, http.StatusBadRequest, "confirm_required", errRecallNotConfirmed)
			return
		}
		leaderCtx := context.WithoutCancel(r.Context())
		row, err := h.recalls.do(r.Context(), id, func(flightCtx context.Context) (db.SentAsUser, error) {
			// confirm:true on the user's own full device is the user's agreement, already checked above.
			got, rerr := h.RecallSent(flightCtx, id, func(context.Context, db.SentAsUser) error { return nil })
			if rerr == nil {
				// Who took it back, like a sign-in or a switch is recorded: the connector in the plugin column, and
				// which row and kind of message; never its text. Recording inside the flight writes exactly one audit
				// row before releasing any waiter, even if the initiating caller disconnected before completion.
				auditCtx, cancel := context.WithTimeout(leaderCtx, 5*time.Second)
				h.auditConnector(auditCtx, got.Connector, auditConnectorRecall, map[string]any{"row": got.ID, "action": got.Action})
				cancel()
			}
			return got, rerr
		})
		if err != nil {
			var re *RecallError
			if errors.As(err, &re) {
				if status, ok := recallStatus[re.Code]; ok {
					var extra map[string]any
					if re.Code == RecallAlreadyRecalled { // the row, as the ledger has it now, for a screen that was behind
						extra = map[string]any{"item": h.sentItems(r.Context(), []db.SentAsUser{row})[0]}
					}
					writeCode(w, status, re.Code, re.Error(), extra)
					return
				}
			}
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "item": h.sentItems(r.Context(), []db.SentAsUser{row})[0]})
	})
}
