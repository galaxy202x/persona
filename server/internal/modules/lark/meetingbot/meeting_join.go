package meetingbot

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
)

// Joining a meeting the owner picks (#32149, docs/protocol/protocol.md "Joining a Feishu meeting the owner picks"):
// besides answering an invite from inside a meeting, the bot joins one meeting the owner picks in Persona, by its
// number or from their Feishu calendar (JoinByNumber). It never joins a meeting because the owner is in it: only the
// one picked.
//
//   - The join is the invite's (Service.join) without a call_id, the paired owner as the one who asked, with the same
//     per-meeting dedup; joined at once, the recording is the meeting's as for an invite (RecordingID).
//   - bots/join's codes mean what they mean at this call site: 121005 is a wrong or expired number here (no invite came
//     first, so no race to wait out: feishubot BotJoinByNumber asks once), while the invite path keeps its retry.
//   - A meeting that has not started (121014) is waited for: the join is kept (bots.feishu.meeting_joins, its password
//     sealed) under a recording id of its own, tried again every minute (bots/join asks not to poll a number fast)
//     until the event ends, or 2 hours for a typed number, across a restart. The owner cancels it by stopping that
//     recording (recordingwire.Capture.RegisterWaitStopper); once in, the recording keeps that id.
//   - A join that fails in the background (after waiting) tells the owner in the bot's chat, so a refusal such as the
//     bot being in another meeting (121007) is never only a log line.
//   - Once in, the bot posts one line in the meeting chat saying whose assistant it is and how not to be recorded
//     (bots/message); without vc:meeting.message:write it skips that quietly and the participant list shows it.
//   - The owner's calendar (Upcoming) is read with the owner's user access token for the bot's app, the same grant the
//     daily sync and the realtime fallback use (larksync OwnerToken under its one refresh lock), never lark-cli's.
//
// The logs never carry an event's title, a link or a token, and a meeting number only by its last 4 digits.

const (
	// joinsKey is the setting that keeps the joins waiting for their meeting to start (their passwords sealed with
	// the manager's key, which db.SealedSettings lists for its rotation).
	joinsKey = larkmeetingwire.SettingMeetingJoins
	// defaultJoinRetry is the wait between two tries of a meeting that has not started.
	defaultJoinRetry = time.Minute
	// typedNumberWait is how long a typed number (no calendar event) is waited for.
	typedNumberWait = 2 * time.Hour
	// joinOutcomeKeep is how long a join's last state answers GET /api/v1/meetings/lark/join/{id}.
	joinOutcomeKeep = 12 * time.Hour
	// upcomingWindow is how far ahead the calendar is read.
	upcomingWindow = 12 * time.Hour
	// upcomingMax is the most meetings the calendar answer lists.
	upcomingMax = 5
	// calendarGrantWait is how long the hub polls the owner's calendar authorization after it is asked for.
	calendarGrantWait = 15 * time.Minute
	// noticeRefusedFor is how long the in-meeting line is not tried again after Feishu refused its permission.
	noticeRefusedFor = time.Hour
	// ownerNameTimeout bounds the owner's name lookup on a join.
	ownerNameTimeout = 3 * time.Second
)

// numberJoinClient is a meeting client that joins once by number with a password (feishubot BotJoinByNumber).
type numberJoinClient interface {
	BotJoinByNumber(ctx context.Context, meetingNo, password string) (string, error)
}

// meetingMessageClient is a meeting client that posts a line in the meeting chat (feishubot BotMessage).
type meetingMessageClient interface {
	BotMessage(ctx context.Context, meetingID, text, uuid string) error
}

// calendarClient is a meeting client that reads the owner's calendar with their user access token (feishubot).
type calendarClient interface {
	CalendarPrimaryAsUser(ctx context.Context, userToken string) (string, error)
	CalendarMeetingsAsUser(ctx context.Context, userToken, calendarID string, from, to time.Time) ([]larkmeetingwire.CalendarMeeting, error)
}

// joinStoreHost is where a host keeps the joins that wait (extmgr larkMeetingHost: the manager's settings in Postgres)
// and seals their passwords. Without it a waiting join lives in memory only.
type joinStoreHost interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
	SealSecret(plain string) (string, error)
	OpenSecret(sealed string) (string, error)
}

// calendarGrantHost is what a host offers of the owner's grant for their calendar (extmgr larkMeetingHost).
type calendarGrantHost interface {
	// OwnerCalendarToken is the owner's user access token when their grant reads the calendar (refused: a token a
	// call saw refused); ok false (err nil) when it does not, and the owner must authorize.
	OwnerCalendarToken(ctx context.Context, refused string) (token string, ok bool, err error)
	// CanAskOwnerCalendar reports whether the one-tap authorization can be asked for on this server.
	CanAskOwnerCalendar(ctx context.Context) bool
	// AskOwnerCalendarGrant starts the owner's one-tap authorization for the calendar, or joins the one under way
	// that asks for it, and gives its page; done runs once it is in, while ctx lives.
	AskOwnerCalendarGrant(ctx context.Context, done func()) (link string, err error)
}

// waitingJoin is a join kept while its meeting has not started, as bots.feishu.meeting_joins stores it.
type waitingJoin struct {
	Recording   larkmeetingwire.LarkJoinRecordingID `json:"recording"`
	MeetingNo   string                              `json:"meeting_no"`
	PasswordEnc string                              `json:"password_enc,omitempty"`
	Event       larkmeetingwire.LarkCalendarEventID `json:"event,omitempty"`
	Title       string                              `json:"title,omitempty"`
	Organizer   bool                                `json:"organizer,omitempty"`
	Since       time.Time                           `json:"since"`
	GiveUpAt    time.Time                           `json:"give_up_at"`

	password string             // opened from PasswordEnc (or as given, without a sealing host)
	stop     context.CancelFunc // ends its retry loop
}

// joinOutcome is a join's last state, for its status route.
type joinOutcome struct {
	recording larkmeetingwire.LarkJoinRecordingID
	state     larkmeetingwire.LarkMeetingJoinState
	reason    larkmeetingwire.LarkMeetingJoinReason
	organizer bool
	at        time.Time
}

// joinBook is the service's joins the owner asked for: those waiting for their meeting and the last state of each.
type joinBook struct {
	mu        sync.Mutex
	loaded    bool
	waiting   map[larkmeetingwire.LarkJoinRecordingID]*waitingJoin
	outcomes  map[larkmeetingwire.LarkJoinRecordingID]joinOutcome
	retry     time.Duration
	events    map[larkmeetingwire.LarkCalendarEventID]larkmeetingwire.CalendarMeeting // the calendar as last read
	calendar  string                                                                  // the owner's primary calendar id
	noticeOff time.Time                                                               // in-meeting line refused until then
	ownerName string
}

// SetJoinRetry overrides the wait between two tries of a meeting that has not started (tests).
func (s *Service) SetJoinRetry(d time.Duration) {
	if s == nil || d <= 0 {
		return
	}
	s.joins.mu.Lock()
	s.joins.retry = d
	s.joins.mu.Unlock()
}

func (s *Service) joinRetry() time.Duration {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	if s.joins.retry > 0 {
		return s.joins.retry
	}
	return defaultJoinRetry
}

// joinsOn reports whether the bot may join a meeting the owner picks here now.
func (s *Service) joinsOn() bool {
	return s != nil && s.host != nil && s.host.MeetingsEnabled() && !s.host.IsMember()
}

// lang is the language a route answers in: the request's, else the owner's.
func (s *Service) lang(ctx context.Context) i18n.Lang {
	return i18n.From(ctx).Or(s.host.UserLang())
}

// JoinByNumber joins the meeting the owner picked (POST /api/v1/meetings/lark/join): by the number they typed or
// pasted, or the one of the calendar event they picked. It answers joined with the meeting's recording, waiting with
// the recording id a meeting that has not started will have, or failed with why. larkmeetingwire.ErrJoinOff: the bot
// cannot join meetings here; larkmeetingwire.ErrBadMeetingNo: the number is not one.
func (s *Service) JoinByNumber(ctx context.Context, req larkmeetingwire.LarkMeetingJoinRequest) (larkmeetingwire.LarkMeetingJoin, error) {
	if !s.joinsOn() {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
	}
	meetingNo, ok := larkmeetingwire.ParseMeetingNo(req.MeetingNo)
	if !ok {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrBadMeetingNo
	}
	if _, _, _, _, ok := s.host.BotClient(); !ok {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
	}
	s.loadWaiting(ctx)
	lang := s.lang(ctx)
	password := strings.TrimSpace(req.Password)
	now := s.clock().UTC()

	// The event the owner picked names the recording and says how long to wait (as last read: the calendar is read
	// again when it is not there).
	ev, fromCalendar := s.pickedEvent(ctx, req.EventID)
	title, organizer, giveUp := "", false, now.Add(typedNumberWait)
	if fromCalendar {
		title, organizer = ev.Title, ev.OwnOrganized
		if ev.End.After(now) {
			giveUp = ev.End
		}
	}

	// Already waiting for this meeting: the same wait (a password given now is used from the next try).
	if w := s.waitingFor(meetingNo); w != nil {
		if password != "" {
			s.joins.mu.Lock()
			w.password = password
			s.joins.mu.Unlock()
			s.saveWaiting(ctx)
		}
		return s.waitingAnswer(w, lang), nil
	}

	recID, err := s.join(ctx, joinSpec{invite: larkmeetingwire.Invite{MeetingNo: meetingNo, Topic: title}, byOwner: true, password: password})
	switch {
	case errors.Is(err, errJoinedAlready) && recID == "":
		err = errors.New("the session in this meeting ended meanwhile") // asked again, it joins afresh
	case err == nil || errors.Is(err, errJoinedAlready):
		if err == nil {
			s.logf("meetingbot: joined the meeting the owner picked meeting_no=%s", larkmeetingwire.MeetingNoTail(meetingNo))
		}
		id := larkmeetingwire.LarkJoinRecordingID(recID)
		s.noteOutcome(id, joinOutcome{recording: id, state: larkmeetingwire.LarkMeetingJoinStateJoined, at: now})
		return larkmeetingwire.LarkMeetingJoin{RecordingID: id, State: larkmeetingwire.LarkMeetingJoinStateJoined}, nil
	case errors.Is(err, errJoinUnavailable):
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
	}
	reason := pickReason(err)
	s.logf("meetingbot: joining the meeting the owner picked meeting_no=%s: %s (%v)", larkmeetingwire.MeetingNoTail(meetingNo), reason, err)
	if reason != larkmeetingwire.LarkMeetingJoinReasonNotStarted {
		return larkmeetingwire.LarkMeetingJoin{State: larkmeetingwire.LarkMeetingJoinStateFailed, Reason: reason,
			Message: reasonMessage(lang, reason, organizer)}, nil
	}
	w := &waitingJoin{Recording: newJoinRecordingID(), MeetingNo: meetingNo, Event: req.EventID, Title: title,
		Organizer: organizer, Since: now, GiveUpAt: giveUp, password: password}
	s.startWaiting(w)
	s.saveWaiting(ctx)
	return s.waitingAnswer(w, lang), nil
}

// JoinStatus is where the join recording id names is (GET /api/v1/meetings/lark/join/{id}); false when this hub does
// not know it (never asked, or its state outlived joinOutcomeKeep or a restart).
func (s *Service) JoinStatus(ctx context.Context, id larkmeetingwire.LarkJoinRecordingID) (larkmeetingwire.LarkMeetingJoin, bool) {
	if s == nil || s.host == nil || strings.TrimSpace(string(id)) == "" {
		return larkmeetingwire.LarkMeetingJoin{}, false
	}
	s.loadWaiting(ctx)
	lang := s.lang(ctx)
	s.joins.mu.Lock()
	w := s.joins.waiting[id]
	o, known := s.joins.outcomes[id]
	s.joins.mu.Unlock()
	if w != nil {
		return s.waitingAnswer(w, lang), true
	}
	if known {
		out := larkmeetingwire.LarkMeetingJoin{RecordingID: o.recording, State: o.state, Reason: o.reason}
		if o.reason != "" {
			out.Message = reasonMessage(lang, o.reason, o.organizer)
		}
		return out, true
	}
	if s.sessionByRecordingID(string(id)) != nil {
		return larkmeetingwire.LarkMeetingJoin{RecordingID: id, State: larkmeetingwire.LarkMeetingJoinStateJoined}, true
	}
	return larkmeetingwire.LarkMeetingJoin{}, false
}

func (s *Service) waitingAnswer(w *waitingJoin, lang i18n.Lang) larkmeetingwire.LarkMeetingJoin {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	return larkmeetingwire.LarkMeetingJoin{RecordingID: w.Recording, State: larkmeetingwire.LarkMeetingJoinStateWaiting,
		Reason:   larkmeetingwire.LarkMeetingJoinReasonNotStarted,
		Message:  reasonMessage(lang, larkmeetingwire.LarkMeetingJoinReasonNotStarted, w.Organizer),
		GiveUpAt: w.GiveUpAt}
}

// noteOutcome keeps o as the last state of the join id names, dropping those older than joinOutcomeKeep.
func (s *Service) noteOutcome(id larkmeetingwire.LarkJoinRecordingID, o joinOutcome) {
	if id == "" {
		return
	}
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	if s.joins.outcomes == nil {
		s.joins.outcomes = map[larkmeetingwire.LarkJoinRecordingID]joinOutcome{}
	}
	for id, old := range s.joins.outcomes {
		if o.at.Sub(old.at) > joinOutcomeKeep {
			delete(s.joins.outcomes, id)
		}
	}
	s.joins.outcomes[id] = o
}

// newJoinRecordingID is a fresh recording id (a random UUID) for a join that waits for its meeting.
func newJoinRecordingID() larkmeetingwire.LarkJoinRecordingID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return larkmeetingwire.LarkJoinRecordingID(fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]))
}

// pickReason is why bots/join refused the owner's pick, by its code as this call site means it: no invite came first,
// so 121005 is a wrong or expired number (or another organization's meeting), never the invite race.
func pickReason(err error) larkmeetingwire.LarkMeetingJoinReason {
	switch botcard.ErrorCode(err) {
	case 121003, 99991672, 99991676:
		return larkmeetingwire.LarkMeetingJoinReasonNoPermission
	case 121004:
		return larkmeetingwire.LarkMeetingJoinReasonMeetingUnavailable
	case 121005:
		return larkmeetingwire.LarkMeetingJoinReasonMeetingNotFound
	case 121006:
		return larkmeetingwire.LarkMeetingJoinReasonMeetingFull
	case 121007:
		return larkmeetingwire.LarkMeetingJoinReasonBotBusy
	case 121008:
		return larkmeetingwire.LarkMeetingJoinReasonMeetingLocked
	case 121009:
		return larkmeetingwire.LarkMeetingJoinReasonPasswordRequired
	case 121010:
		return larkmeetingwire.LarkMeetingJoinReasonPasswordWrong
	case 121011:
		return larkmeetingwire.LarkMeetingJoinReasonPasswordAttempts
	case 121012, 99991400:
		return larkmeetingwire.LarkMeetingJoinReasonRateLimited
	case 121013:
		return larkmeetingwire.LarkMeetingJoinReasonNotAllowed
	case 121014:
		return larkmeetingwire.LarkMeetingJoinReasonNotStarted
	case 121015:
		return larkmeetingwire.LarkMeetingJoinReasonSecurityBlocked
	case 121016:
		return larkmeetingwire.LarkMeetingJoinReasonAgentsNotAllowed
	}
	return larkmeetingwire.LarkMeetingJoinReasonJoinFailed
}

// keepsWaiting reports whether a try of a waiting join that failed for reason is tried again: the meeting has still not
// started, Feishu asked to slow down, or the failure may pass (the network). Anything Feishu refused for good ends it.
func keepsWaiting(reason larkmeetingwire.LarkMeetingJoinReason) bool {
	switch reason {
	case larkmeetingwire.LarkMeetingJoinReasonNotStarted, larkmeetingwire.LarkMeetingJoinReasonRateLimited,
		larkmeetingwire.LarkMeetingJoinReasonJoinFailed:
		return true
	}
	return false
}

// reasonMessage is reason in the owner's words in lang; organizer picks the words for the meeting's organizer where
// they can act themselves.
func reasonMessage(lang i18n.Lang, reason larkmeetingwire.LarkMeetingJoinReason, organizer bool) string {
	if !reason.Valid() {
		reason = larkmeetingwire.LarkMeetingJoinReasonJoinFailed
	}
	key := "hub-meeting_join.reason_" + string(reason)
	if organizer && reason == larkmeetingwire.LarkMeetingJoinReasonAgentsNotAllowed {
		key += "_organizer"
	}
	return i18n.T(lang, key)
}

// ---- waiting for a meeting to start ----

// loadWaiting reads the kept joins once and starts waiting for each again (after a restart).
func (s *Service) loadWaiting(ctx context.Context) {
	s.joins.mu.Lock()
	if s.joins.loaded {
		s.joins.mu.Unlock()
		return
	}
	s.joins.loaded = true
	if s.joins.waiting == nil {
		s.joins.waiting = map[larkmeetingwire.LarkJoinRecordingID]*waitingJoin{}
	}
	s.joins.mu.Unlock()
	store, ok := s.host.(joinStoreHost)
	if !ok {
		return
	}
	var kept []waitingJoin
	if found, err := store.Setting(ctx, joinsKey, &kept); err != nil {
		s.logf("meetingbot: reading the joins waiting for their meeting: %v", err)
		return
	} else if !found {
		return
	}
	for i := range kept {
		w := kept[i]
		if w.Recording == "" || w.MeetingNo == "" {
			continue
		}
		if w.PasswordEnc != "" {
			if pw, err := store.OpenSecret(w.PasswordEnc); err == nil {
				w.password = pw
			}
		}
		s.logf("meetingbot: waiting again for meeting_no=%s to start", larkmeetingwire.MeetingNoTail(w.MeetingNo))
		s.startWaiting(&w)
	}
}

// saveWaiting keeps the joins waiting now (their passwords sealed), or none.
func (s *Service) saveWaiting(ctx context.Context) {
	store, ok := s.host.(joinStoreHost)
	if !ok {
		return
	}
	s.joins.mu.Lock()
	kept := make([]waitingJoin, 0, len(s.joins.waiting))
	for _, w := range s.joins.waiting {
		k := *w
		k.stop = nil
		k.PasswordEnc = ""
		if w.password != "" {
			sealed, err := store.SealSecret(w.password)
			if err != nil {
				continue // a password that cannot be sealed is not kept: the join waits in memory only
			}
			k.PasswordEnc = sealed
		}
		kept = append(kept, k)
	}
	s.joins.mu.Unlock()
	slices.SortFunc(kept, func(a, b waitingJoin) int { return a.Since.Compare(b.Since) })
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meetingCallTimeout)
	defer cancel()
	if err := store.PutSetting(saveCtx, joinsKey, kept); err != nil {
		s.logf("meetingbot: keeping the joins waiting for their meeting: %v", err)
	}
}

// waitingFor is the join waiting for meetingNo, nil when none.
func (s *Service) waitingFor(meetingNo string) *waitingJoin {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	for _, w := range s.joins.waiting {
		if w.MeetingNo == meetingNo {
			return w
		}
	}
	return nil
}

// startWaiting keeps w and tries it again every joinRetry until it is in, fails, is given up or cancelled.
func (s *Service) startWaiting(w *waitingJoin) {
	ctx, stop := context.WithCancel(s.baseContext(nil))
	s.joins.mu.Lock()
	if s.joins.waiting == nil {
		s.joins.waiting = map[larkmeetingwire.LarkJoinRecordingID]*waitingJoin{}
	}
	if s.joins.waiting[w.Recording] != nil {
		s.joins.mu.Unlock()
		stop()
		return
	}
	w.stop = stop
	s.joins.waiting[w.Recording] = w
	s.joins.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.waitLoop(ctx, w)
	}()
}

func (s *Service) waitLoop(ctx context.Context, w *waitingJoin) {
	for {
		if !s.clock().Before(w.GiveUpAt) {
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateFailed, larkmeetingwire.LarkMeetingJoinReasonNotStartedTimeout, "")
			return
		}
		timer := time.NewTimer(min(s.joinRetry(), max(w.GiveUpAt.Sub(s.clock()), time.Millisecond)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return
		}
		if !s.joinsOn() {
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateCancelled, "", "")
			return
		}
		if !s.clock().Before(w.GiveUpAt) {
			continue // given up at the top
		}
		s.joins.mu.Lock()
		password := w.password
		s.joins.mu.Unlock()
		recID, err := s.join(ctx, joinSpec{invite: larkmeetingwire.Invite{MeetingNo: w.MeetingNo, Topic: w.Title}, byOwner: true,
			password: password, recordingID: string(w.Recording)})
		if ctx.Err() != nil {
			// Cancelled (or the hub stopping) while trying: a join that got in meanwhile leaves again at once, so the
			// bot never stays in a meeting the owner stopped waiting for.
			if err == nil && !s.stillWaiting(w) {
				if sess := s.sessionByRecordingID(recID); sess != nil {
					sess.requestEnd("owner_stop")
				}
			}
			return
		}
		if err == nil || errors.Is(err, errJoinedAlready) {
			s.logf("meetingbot: the meeting the owner picked started; joined meeting_no=%s", larkmeetingwire.MeetingNoTail(w.MeetingNo))
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateJoined, "", larkmeetingwire.LarkJoinRecordingID(recID))
			return
		}
		if errors.Is(err, errJoinUnavailable) {
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateCancelled, "", "")
			return
		}
		reason := pickReason(err)
		if keepsWaiting(reason) {
			continue
		}
		s.logf("meetingbot: stopped waiting for meeting_no=%s: %s (%v)", larkmeetingwire.MeetingNoTail(w.MeetingNo), reason, err)
		s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateFailed, reason, "")
		return
	}
}

// stillWaiting reports whether w is still kept as waiting (the owner has not cancelled it).
func (s *Service) stillWaiting(w *waitingJoin) bool {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	return s.joins.waiting[w.Recording] == w
}

// endWaiting ends w's wait in state (with reason when it failed; joined names the recording it joined, which is w's
// own unless the bot was in that meeting already), keeps the joins left, and tells the owner of a failure.
func (s *Service) endWaiting(ctx context.Context, w *waitingJoin, state larkmeetingwire.LarkMeetingJoinState, reason larkmeetingwire.LarkMeetingJoinReason, joined larkmeetingwire.LarkJoinRecordingID) {
	s.joins.mu.Lock()
	if s.joins.waiting[w.Recording] != w {
		s.joins.mu.Unlock()
		return // ended already (cancelled meanwhile)
	}
	delete(s.joins.waiting, w.Recording)
	stop := w.stop
	s.joins.mu.Unlock()
	if stop != nil {
		stop()
	}
	now := s.clock().UTC()
	answer := w.Recording
	if joined != "" {
		answer = joined // the waiting id answers the recording the bot is in (another when it was in that meeting already)
		s.noteOutcome(joined, joinOutcome{recording: joined, state: state, at: now})
	}
	s.noteOutcome(w.Recording, joinOutcome{recording: answer, state: state, reason: reason, organizer: w.Organizer, at: now})
	s.saveWaiting(ctx)
	if state == larkmeetingwire.LarkMeetingJoinStateFailed {
		s.tellOwnerJoinFailed(context.WithoutCancel(ctx), w, reason)
	}
}

// stopWaitingJoin ends the wait recording id names, the owner having stopped it (recordingwire.CaptureWaitStopper):
// whether it was one.
func (s *Service) stopWaitingJoin(ctx context.Context, id string) bool {
	if s == nil || s.host == nil {
		return false
	}
	s.loadWaiting(ctx)
	s.joins.mu.Lock()
	w := s.joins.waiting[larkmeetingwire.LarkJoinRecordingID(strings.TrimSpace(id))]
	s.joins.mu.Unlock()
	if w == nil {
		return false
	}
	s.logf("meetingbot: the owner stopped waiting for meeting_no=%s", larkmeetingwire.MeetingNoTail(w.MeetingNo))
	s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateCancelled, "", "")
	return true
}

// tellOwnerJoinFailed tells the owner in the bot's chat that a join that waited could not get in, and why: nobody may
// be looking at the page that asked for it any more.
func (s *Service) tellOwnerJoinFailed(ctx context.Context, w *waitingJoin, reason larkmeetingwire.LarkMeetingJoinReason) {
	client, ownerOpenID, _, _, ok := s.host.BotClient()
	if !ok || client == nil || ownerOpenID == "" {
		return
	}
	lang := s.host.UserLang()
	args := i18n.Args{"reason": reasonMessage(lang, reason, w.Organizer), "tail": strings.TrimPrefix(larkmeetingwire.MeetingNoTail(w.MeetingNo), "…")}
	key := "hub-meeting_join.owner_failed_number"
	if strings.TrimSpace(w.Title) != "" {
		key, args["title"] = "hub-meeting_join.owner_failed", w.Title
	}
	sendCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	defer cancel()
	if _, _, err := client.SendUser(sendCtx, ownerOpenID, botcard.TypeText, botcard.TextContent(i18n.T(lang, key, args)), "join-"+string(w.Recording)[:min(len(w.Recording), 36)]); err != nil {
		s.logf("meetingbot: telling the owner a join failed: %v", err)
	}
}

// ---- the owner's name and the line in the meeting ----

// ownerName is the paired owner's display name (cached for the hub's run), "" when Feishu does not say.
func (s *Service) ownerName(ctx context.Context, client meetingClient, ownerOpenID string) string {
	s.joins.mu.Lock()
	name := s.joins.ownerName
	s.joins.mu.Unlock()
	if name != "" || ownerOpenID == "" || client == nil {
		return name
	}
	nameCtx, cancel := context.WithTimeout(ctx, ownerNameTimeout)
	defer cancel()
	got, err := client.UserName(nameCtx, ownerOpenID)
	if err != nil {
		return ""
	}
	name = strings.TrimSpace(got)
	if name != "" {
		s.joins.mu.Lock()
		s.joins.ownerName = name
		s.joins.mu.Unlock()
	}
	return name
}

// announce posts the bot's one line in the meeting chat after it joined a meeting the owner picked: whose assistant
// it is, that it takes notes, and how not to be recorded. It is skipped, quietly, when the app lacks the permission.
func (s *Service) announce(ctx context.Context, client meetingClient, meetingID, ownerName string) {
	mc, ok := client.(meetingMessageClient)
	if !ok || strings.TrimSpace(meetingID) == "" {
		return
	}
	now := s.clock()
	s.joins.mu.Lock()
	refused := now.Before(s.joins.noticeOff)
	s.joins.mu.Unlock()
	if refused {
		return
	}
	lang := s.host.UserLang()
	text := i18n.T(lang, "hub-meeting_join.notice_unnamed")
	if ownerName != "" {
		text = i18n.T(lang, "hub-meeting_join.notice", i18n.Args{"owner": ownerName})
	}
	sendCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	defer cancel()
	err := mc.BotMessage(sendCtx, meetingID, text, "notice-"+RecordingID(meetingID))
	if err == nil {
		return
	}
	if noticeRefused(err) {
		s.joins.mu.Lock()
		s.joins.noticeOff = now.Add(noticeRefusedFor)
		s.joins.mu.Unlock()
		return
	}
	s.logf("meetingbot: in-meeting notice meeting_id=%s: %v", meetingID, err)
}

// noticeRefused reports whether Feishu refused the in-meeting line for want of its permission.
func noticeRefused(err error) bool {
	switch botcard.ErrorCode(err) {
	case 99991672, 99991676, 99991679, 121003:
		return true
	}
	return false
}

// ---- the owner's calendar ----

// pickedEvent is the calendar event id names, as the calendar was last read, or read now when it is not there.
func (s *Service) pickedEvent(ctx context.Context, id larkmeetingwire.LarkCalendarEventID) (larkmeetingwire.CalendarMeeting, bool) {
	if strings.TrimSpace(string(id)) == "" {
		return larkmeetingwire.CalendarMeeting{}, false
	}
	s.joins.mu.Lock()
	ev, ok := s.joins.events[id]
	s.joins.mu.Unlock()
	if ok {
		return ev, true
	}
	if _, err := s.Upcoming(ctx); err != nil {
		return larkmeetingwire.CalendarMeeting{}, false
	}
	s.joins.mu.Lock()
	ev, ok = s.joins.events[id]
	s.joins.mu.Unlock()
	return ev, ok
}

// Upcoming is the owner's Feishu video meetings going on now or starting in the next 12 hours (GET
// /api/v1/meetings/lark/upcoming), read from their primary calendar with their user access token for the bot's app.
// larkmeetingwire.ErrJoinOff: the bot cannot join meetings here; another error: Feishu could not be read.
func (s *Service) Upcoming(ctx context.Context) (larkmeetingwire.LarkUpcomingMeetings, error) {
	none := larkmeetingwire.LarkUpcomingMeetings{Events: []larkmeetingwire.LarkUpcomingMeeting{}}
	if !s.joinsOn() {
		return none, larkmeetingwire.ErrJoinOff
	}
	client, _, _, _, ok := s.host.BotClient()
	if !ok || client == nil {
		return none, larkmeetingwire.ErrJoinOff
	}
	cc, isCalendarClient := client.(calendarClient)
	grants, hasGrants := s.host.(calendarGrantHost)
	if !isCalendarClient || !hasGrants {
		none.Calendar = larkmeetingwire.LarkCalendarAccessUnavailable
		return none, nil
	}
	token, ok, err := grants.OwnerCalendarToken(ctx, "")
	if err != nil {
		return none, err
	}
	if !ok {
		none.Calendar = larkmeetingwire.LarkCalendarAccessUnavailable
		if grants.CanAskOwnerCalendar(ctx) {
			none.Calendar = larkmeetingwire.LarkCalendarAccessNeedsGrant
		}
		return none, nil
	}
	now := s.clock().UTC()
	var meetings []larkmeetingwire.CalendarMeeting
	for attempt := 0; ; attempt++ {
		meetings, err = s.readCalendar(ctx, cc, token, now)
		if err == nil {
			break
		}
		code := botcard.ErrorCode(err)
		if attempt == 0 && userTokenGone(code) {
			// Refused: the grant refreshes it (under its one lock) and the calendar is asked once more.
			fresh, ok, terr := grants.OwnerCalendarToken(ctx, token)
			if terr == nil && ok && fresh != token {
				token = fresh
				continue
			}
		}
		if code == 99991679 || code == 99991672 || code == 191002 {
			// The grant (or the app) does not hold the calendar's scope after all.
			none.Calendar = larkmeetingwire.LarkCalendarAccessNeedsGrant
			return none, nil
		}
		return none, err
	}
	out := larkmeetingwire.LarkUpcomingMeetings{Calendar: larkmeetingwire.LarkCalendarAccessReady, Events: []larkmeetingwire.LarkUpcomingMeeting{}}
	events := map[larkmeetingwire.LarkCalendarEventID]larkmeetingwire.CalendarMeeting{}
	horizon := now.Add(upcomingWindow)
	for _, m := range meetings {
		if !m.FeishuVideo || !m.End.After(now) || !m.Start.Before(horizon) {
			continue
		}
		// The number is the meeting link's last 9 digits (unverified against a live calendar: MeetingNoFromURL).
		no, ok := larkmeetingwire.MeetingNoFromURL(m.MeetingURL)
		if !ok {
			continue
		}
		events[m.Event] = m
		ev := larkmeetingwire.LarkUpcomingMeeting{EventID: m.Event, Title: m.Title, Start: m.Start, End: m.End,
			MeetingNo: no, IsOrganizer: m.OwnOrganized, InProgress: !m.Start.After(now), Private: m.Private}
		if !m.OwnOrganized {
			ev.OrganizerName = m.OrganizerName
		}
		out.Events = append(out.Events, ev)
	}
	slices.SortStableFunc(out.Events, func(a, b larkmeetingwire.LarkUpcomingMeeting) int {
		if a.InProgress != b.InProgress {
			if a.InProgress {
				return -1
			}
			return 1
		}
		return a.Start.Compare(b.Start)
	})
	if len(out.Events) > upcomingMax {
		out.Events = out.Events[:upcomingMax]
	}
	s.joins.mu.Lock()
	s.joins.events = events
	s.joins.mu.Unlock()
	return out, nil
}

// readCalendar reads the owner's primary calendar from 12 hours ago (a meeting going on now started before now) to
// upcomingWindow ahead.
func (s *Service) readCalendar(ctx context.Context, cc calendarClient, token string, now time.Time) ([]larkmeetingwire.CalendarMeeting, error) {
	callCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	defer cancel()
	s.joins.mu.Lock()
	calendar := s.joins.calendar
	s.joins.mu.Unlock()
	if calendar == "" {
		id, err := cc.CalendarPrimaryAsUser(callCtx, token)
		if err != nil {
			return nil, err
		}
		calendar = id
		s.joins.mu.Lock()
		s.joins.calendar = id
		s.joins.mu.Unlock()
	}
	return cc.CalendarMeetingsAsUser(callCtx, token, calendar, now.Add(-upcomingWindow), now.Add(upcomingWindow))
}

// AskCalendarGrant starts the owner's one-tap authorization for reading their calendar (POST
// /api/v1/meetings/lark/calendar-grant) and gives its page. larkmeetingwire.ErrCalendarGrantUnavailable: it is not
// offered here.
func (s *Service) AskCalendarGrant(ctx context.Context) (larkmeetingwire.LarkCalendarGrant, error) {
	if !s.joinsOn() {
		return larkmeetingwire.LarkCalendarGrant{}, larkmeetingwire.ErrJoinOff
	}
	grants, ok := s.host.(calendarGrantHost)
	if !ok || !grants.CanAskOwnerCalendar(ctx) {
		return larkmeetingwire.LarkCalendarGrant{}, larkmeetingwire.ErrCalendarGrantUnavailable
	}
	// The authorization is polled for a while after the owner asked, whether or not this request lasts.
	waitCtx, cancel := context.WithTimeout(s.baseContext(ctx), calendarGrantWait)
	link, err := grants.AskOwnerCalendarGrant(waitCtx, cancel)
	if err != nil {
		cancel()
		return larkmeetingwire.LarkCalendarGrant{}, fmt.Errorf("%w: %w", larkmeetingwire.ErrCalendarGrantUnavailable, err)
	}
	return larkmeetingwire.LarkCalendarGrant{Link: link}, nil
}
