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
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Joining a meeting the owner picks (#32149, docs/protocol/protocol.md "Joining a Feishu meeting the owner picks"):
// besides answering an invite from inside a meeting, the bot joins one meeting the owner picks in Persona, by its
// number or from their Feishu calendar (JoinByNumber). It never joins a meeting because the owner is in it: only the
// one picked.
//
//   - The join is the invite's (Service.join) without a call_id, the paired owner as the one who asked, with the same
//     per-meeting dedup; joined at once, the recording is the meeting's as for an invite (RecordingID).
//   - bots/join's codes mean what they mean at this call site: 121005 is a wrong or expired number here (no invite came
//     first, so no race to wait out: feishubot BotJoinByNumber asks once), while the invite path keeps its retry. The
//     hub, not the client, says what each refusal offers (joinAffordance: retryable, action).
//   - A meeting that has not started (121014) is waited for: the join is kept (bots.feishu.meeting_joins, its password
//     sealed, with the owner who asked) under a recording id of its own, one wait per meeting number, tried again every
//     minute (bots/join asks not to poll a number fast; longer after Feishu asks to slow down) until the event ends, or
//     2 hours for a typed number, across a restart. The owner cancels it by stopping that recording
//     (recordingwire.Capture.RegisterWaitStopper); once in, the recording keeps that id.
//   - A kept join never outlives its owner or the feature: a different owner, Join online meetings off at start, an
//     unpairing (ForgetOwner) or a give-up long past drops it without telling anyone.
//   - A meeting with a password the bot is in keeps its sealed password until its recording ends, so a restart can join
//     it again (recoverOne).
//   - A join that fails in the background (after waiting) tells the owner in the bot's chat, so a refusal such as the
//     bot being in another meeting (121007) is never only a log line.
//   - Once in, the bot posts one line in the meeting chat saying whose assistant it is and how not to be recorded
//     (bots/message); without vc:meeting.message:write it skips that quietly and the participant list shows it.
//   - The owner's calendar (Upcoming) is read with the owner's user access token for the bot's app, the same grant the
//     daily sync and the realtime fallback use (larksync OwnerToken under its one refresh lock), never lark-cli's. What
//     is cached of the owner (name, calendar, events) is the current owner's only.
//
// The logs never carry an event's title, a link, a password or a token, and a meeting number only by its last 4 digits.

const (
	// joinsKey is the setting that keeps the joins the owner picked (their passwords sealed with the manager's key,
	// which db.SealedSettings lists for its rotation).
	joinsKey = larkmeetingwire.SettingMeetingJoins
	// defaultJoinRetry is the wait between two tries of a meeting that has not started.
	defaultJoinRetry = time.Minute
	// rateLimitedRetries is how many times the wait doubles after Feishu asks to slow down (121012: back off).
	rateLimitedRetries = 4
	// maxJoinFailedTries is how many tries in a row may fail for no reason Feishu names before a wait gives up.
	maxJoinFailedTries = 10
	// typedNumberWait is how long a typed number (no calendar event) is waited for.
	typedNumberWait = 2 * time.Hour
	// staleWaitGrace is how long past its give-up a kept wait found at a start is still ended with a word to the
	// owner; one older is dropped quietly.
	staleWaitGrace = time.Hour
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
	// maxPasswordLen is the longest meeting password the hub takes.
	maxPasswordLen = 64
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

// joinStoreHost is where a host keeps the joins the owner picked (extmgr larkMeetingHost: the manager's settings in
// Postgres) and seals their passwords. Without it a kept join lives in memory only.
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
	// OwnerCalendarGrantOpen reports whether an authorization that asks for the calendar is still open for the owner.
	OwnerCalendarGrantOpen(ctx context.Context) bool
	// AskOwnerCalendarGrant starts the owner's one-tap authorization for the calendar, or joins the one under way
	// that asks for it, and gives its page; done runs once it is in, while ctx lives.
	AskOwnerCalendarGrant(ctx context.Context, done func()) (link string, err error)
}

// keptJoin is a join the owner picked that bots.feishu.meeting_joins keeps: one waiting for its meeting to start, or
// (Joined) one the bot is in whose meeting has a password, kept until its recording ends so a restart can join again.
type keptJoin struct {
	Recording   larkmeetingwire.LarkJoinRecordingID `json:"recording"`
	MeetingNo   string                              `json:"meeting_no"`
	PasswordEnc string                              `json:"password_enc,omitempty"`
	Event       larkmeetingwire.LarkCalendarEventID `json:"event,omitempty"`
	Title       string                              `json:"title,omitempty"`
	Organizer   bool                                `json:"organizer,omitempty"`
	Owner       string                              `json:"owner"` // the paired owner's open id when it was asked
	Since       time.Time                           `json:"since"`
	GiveUpAt    time.Time                           `json:"give_up_at,omitzero"`
	Joined      bool                                `json:"joined,omitempty"`

	password    string             // opened from PasswordEnc (or as given, without a sealing host)
	stop        context.CancelFunc // ends a wait's retry loop
	failedTries int                // tries in a row that failed for no reason Feishu names
	slowDowns   int                // tries in a row Feishu asked to slow down
}

// joinOutcome is a join's last state, for its status route.
type joinOutcome struct {
	recording larkmeetingwire.LarkJoinRecordingID
	state     larkmeetingwire.LarkMeetingJoinState
	reason    larkmeetingwire.LarkMeetingJoinReason
	organizer bool
	at        time.Time
}

// joinBook is the service's joins the owner asked for: those waiting for their meeting, the password meetings the bot
// is in, the last state of each, and what is cached of the owner they are for.
type joinBook struct {
	mu       sync.Mutex
	saveMu   sync.Mutex // held across a snapshot and its write, so saves land in order
	loaded   bool
	waiting  map[larkmeetingwire.LarkJoinRecordingID]*keptJoin
	joined   map[larkmeetingwire.LarkJoinRecordingID]*keptJoin
	outcomes map[larkmeetingwire.LarkJoinRecordingID]joinOutcome
	retry    time.Duration

	// picking serializes picks of one meeting number (a double tap, two devices): the second sees the first's wait or
	// session instead of racing it to Feishu.
	picking map[string]*pickLock

	// owner is whose the caches below are (an open id): another owner finds them empty (forOwnerLocked).
	owner     string
	events    map[larkmeetingwire.LarkCalendarEventID]larkmeetingwire.CalendarMeeting // the calendar as last read
	calendar  string                                                                  // the owner's primary calendar id
	ownerName string
	noticeOff time.Time // in-meeting line refused until then
}

// pickLock is one meeting number's pick lock and how many picks hold or wait for it.
type pickLock struct {
	mu    sync.Mutex
	users int
}

// lockPick holds meetingNo's pick lock until the returned func is called.
func (s *Service) lockPick(meetingNo string) func() {
	s.joins.mu.Lock()
	if s.joins.picking == nil {
		s.joins.picking = map[string]*pickLock{}
	}
	l := s.joins.picking[meetingNo]
	if l == nil {
		l = &pickLock{}
		s.joins.picking[meetingNo] = l
	}
	l.users++
	s.joins.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.joins.mu.Lock()
		if l.users--; l.users == 0 {
			delete(s.joins.picking, meetingNo)
		}
		s.joins.mu.Unlock()
	}
}

// forOwnerLocked makes the caches the owner's (s.joins.mu held): they are dropped when another owner asks.
func (b *joinBook) forOwnerLocked(owner string) {
	if b.owner == owner {
		return
	}
	b.owner, b.events, b.calendar, b.ownerName = owner, nil, "", ""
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

// currentOwner is the paired owner's open id ("" with no bot or owner).
func (s *Service) currentOwner() string {
	_, owner, _, _, ok := s.host.BotClient()
	if !ok {
		return ""
	}
	return owner
}

// lang is the language a route answers in: the request's, else the owner's.
func (s *Service) lang(ctx context.Context) i18n.Lang {
	return i18n.From(ctx).Or(s.host.UserLang())
}

// JoinByNumber joins the meeting the owner picked (POST /api/v1/meetings/lark/join): by the number they typed or
// pasted, or the one of the calendar event they picked. It answers joined with the meeting's recording, waiting with
// the recording id a meeting that has not started will have, or failed with why. larkmeetingwire.ErrJoinOff: the bot
// cannot join meetings here; larkmeetingwire.ErrBadMeetingNo / ErrBadPassword: the request is not one.
func (s *Service) JoinByNumber(ctx context.Context, req larkmeetingwire.LarkMeetingJoinRequest) (larkmeetingwire.LarkMeetingJoin, error) {
	if !s.joinsOn() {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
	}
	meetingNo, ok := larkmeetingwire.ParseMeetingNo(req.MeetingNo)
	if !ok {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrBadMeetingNo
	}
	password := strings.TrimSpace(req.Password)
	if len([]rune(password)) > maxPasswordLen {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrBadPassword
	}
	owner := s.currentOwner()
	if owner == "" {
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
	}
	s.loadWaiting(ctx)
	lang := s.lang(ctx)
	now := s.clock().UTC()

	// The event the owner picked names the recording and says how long to wait, but only when it is the meeting whose
	// number came with it (as last read: the calendar is read again when it is not there); else the number is a
	// typed one.
	title, organizer, giveUp := "", false, now.Add(typedNumberWait)
	event := larkmeetingwire.LarkCalendarEventID("")
	if ev, found := s.pickedEvent(ctx, owner, req.EventID); found {
		if no, ok := larkmeetingwire.MeetingNoFromURL(ev.MeetingURL); ok && no == meetingNo {
			event, title, organizer = ev.Event, ev.Title, ev.OwnOrganized
			if ev.End.After(now) {
				giveUp = ev.End
			}
		}
	}

	unlock := s.lockPick(meetingNo)
	defer unlock()

	// Already waiting for this meeting: the same wait (a password given now is used from the next try).
	if w := s.waitingFor(meetingNo); w != nil {
		if password != "" {
			s.joins.mu.Lock()
			w.password = password
			s.joins.mu.Unlock()
			s.saveKept(ctx)
		}
		return s.waitingAnswer(w, lang), nil
	}

	recID, err := s.join(ctx, joinSpec{invite: larkmeetingwire.Invite{MeetingNo: meetingNo, Topic: title}, byOwner: true, password: password})
	switch {
	case errors.Is(err, errJoinedAlready) && recID == "":
		err = errors.New("the session in this meeting ended meanwhile") // asked again, it joins afresh
	case err == nil || errors.Is(err, errJoinedAlready):
		id := larkmeetingwire.LarkJoinRecordingID(recID)
		if err == nil {
			s.logf("meetingbot: joined the meeting the owner picked meeting_no=%s", larkmeetingwire.MeetingNoTail(meetingNo))
			s.keepJoinedPassword(ctx, id, meetingNo, password, owner)
		}
		s.noteOutcome(id, joinOutcome{recording: id, state: larkmeetingwire.LarkMeetingJoinStateJoined, at: now})
		return larkmeetingwire.LarkMeetingJoin{RecordingID: id, State: larkmeetingwire.LarkMeetingJoinStateJoined}, nil
	case errors.Is(err, errJoinUnavailable):
		return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
	}
	reason := pickReason(err)
	s.logf("meetingbot: joining the meeting the owner picked meeting_no=%s: %s (%v)", larkmeetingwire.MeetingNoTail(meetingNo), reason, err)
	if reason != larkmeetingwire.LarkMeetingJoinReasonNotStarted {
		return failedAnswer(lang, "", reason, organizer), nil
	}
	w := s.startWaiting(&keptJoin{Recording: newJoinRecordingID(), MeetingNo: meetingNo, Event: event, Title: title,
		Organizer: organizer, Owner: owner, Since: now, GiveUpAt: giveUp, password: password})
	s.saveKept(ctx)
	return s.waitingAnswer(w, lang), nil
}

// JoinStatus is where the join recording id names is (GET /api/v1/meetings/lark/join/{id}); false when this hub does
// not know it (never asked, or its state outlived joinOutcomeKeep or a restart).
func (s *Service) JoinStatus(ctx context.Context, id larkmeetingwire.LarkJoinRecordingID) (larkmeetingwire.LarkMeetingJoin, bool) {
	if s == nil || s.host == nil || strings.TrimSpace(string(id)) == "" {
		return larkmeetingwire.LarkMeetingJoin{}, false
	}
	if s.joinsOn() {
		s.loadWaiting(ctx)
	}
	lang := s.lang(ctx)
	s.joins.mu.Lock()
	w := s.joins.waiting[id]
	o, known := s.joins.outcomes[id]
	s.joins.mu.Unlock()
	if w != nil {
		return s.waitingAnswer(w, lang), true
	}
	if known {
		if o.state == larkmeetingwire.LarkMeetingJoinStateFailed {
			return failedAnswer(lang, o.recording, o.reason, o.organizer), true
		}
		return larkmeetingwire.LarkMeetingJoin{RecordingID: o.recording, State: o.state}, true
	}
	if s.sessionByRecordingID(string(id)) != nil {
		return larkmeetingwire.LarkMeetingJoin{RecordingID: id, State: larkmeetingwire.LarkMeetingJoinStateJoined}, true
	}
	return larkmeetingwire.LarkMeetingJoin{}, false
}

func (s *Service) waitingAnswer(w *keptJoin, lang i18n.Lang) larkmeetingwire.LarkMeetingJoin {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	return larkmeetingwire.LarkMeetingJoin{RecordingID: w.Recording, State: larkmeetingwire.LarkMeetingJoinStateWaiting,
		Reason:   larkmeetingwire.LarkMeetingJoinReasonNotStarted,
		Message:  reasonMessage(lang, larkmeetingwire.LarkMeetingJoinReasonNotStarted, w.Organizer),
		GiveUpAt: w.GiveUpAt}
}

// failedAnswer is a failed join's answer: the reason in the owner's words and what the client offers beside it.
func failedAnswer(lang i18n.Lang, id larkmeetingwire.LarkJoinRecordingID, reason larkmeetingwire.LarkMeetingJoinReason, organizer bool) larkmeetingwire.LarkMeetingJoin {
	retryable, action := joinAffordance(reason)
	return larkmeetingwire.LarkMeetingJoin{RecordingID: id, State: larkmeetingwire.LarkMeetingJoinStateFailed, Reason: reason,
		Message: reasonMessage(lang, reason, organizer), Retryable: retryable, Action: action}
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
// so 121005 is a wrong or expired number, never the invite race.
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

// joinAffordance is what a client offers beside a failed join's words, decided here so no client maps reasons itself:
// whether sending it again as it is may work, and what else to offer (the password, the meeting permissions).
func joinAffordance(reason larkmeetingwire.LarkMeetingJoinReason) (retryable bool, action larkmeetingwire.LarkMeetingJoinAction) {
	switch reason {
	case larkmeetingwire.LarkMeetingJoinReasonPasswordRequired, larkmeetingwire.LarkMeetingJoinReasonPasswordWrong:
		return true, larkmeetingwire.LarkMeetingJoinActionPassword
	case larkmeetingwire.LarkMeetingJoinReasonNoPermission:
		return true, larkmeetingwire.LarkMeetingJoinActionEnablePermissions
	case larkmeetingwire.LarkMeetingJoinReasonMeetingNotFound, larkmeetingwire.LarkMeetingJoinReasonMeetingUnavailable,
		larkmeetingwire.LarkMeetingJoinReasonPasswordAttempts, larkmeetingwire.LarkMeetingJoinReasonSecurityBlocked,
		larkmeetingwire.LarkMeetingJoinReasonNotAllowed, larkmeetingwire.LarkMeetingJoinReasonNotStartedTimeout,
		larkmeetingwire.LarkMeetingJoinReasonNotStarted:
		return false, larkmeetingwire.LarkMeetingJoinActionNone
	}
	return true, larkmeetingwire.LarkMeetingJoinActionNone
}

// errNoNumberJoin: the bot's client cannot join by number without an invite; a pick never falls back to the invite's
// join, which would retry 121005 and drop the password.
var errNoNumberJoin = errors.New("the bot's client cannot join a meeting by its number")

// keepsWaiting reports whether a wait's try that failed with err is tried again: the meeting has still not started,
// Feishu asked to slow down, or the failure may pass (the network). Anything Feishu refused for good ends it, and so
// do its internal error and invalid parameters (121001, 121002: asking again cannot help).
func keepsWaiting(err error) bool {
	if errors.Is(err, errNoNumberJoin) {
		return false
	}
	switch botcard.ErrorCode(err) {
	case 121001, 121002:
		return false
	}
	switch pickReason(err) {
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

// ---- the kept joins ----

// loadWaiting reads the kept joins once: a wait of the current owner waits again (one whose give-up passed long ago is
// dropped quietly), a joined one keeps its password for a restart's join, and one of another owner is dropped.
func (s *Service) loadWaiting(ctx context.Context) {
	s.joins.mu.Lock()
	if s.joins.loaded {
		s.joins.mu.Unlock()
		return
	}
	s.joins.loaded = true
	s.joins.mu.Unlock()
	store, ok := s.host.(joinStoreHost)
	if !ok {
		return
	}
	var kept []keptJoin
	if found, err := store.Setting(ctx, joinsKey, &kept); err != nil {
		s.logf("meetingbot: reading the joins the owner picked: %v", err)
		return
	} else if !found || len(kept) == 0 {
		return
	}
	owner := s.currentOwner()
	now := s.clock()
	dropped := 0
	var waits []*keptJoin
	for i := range kept {
		k := kept[i]
		if k.Recording == "" || k.MeetingNo == "" || owner == "" || k.Owner != owner ||
			(!k.Joined && k.GiveUpAt.Add(staleWaitGrace).Before(now)) {
			dropped++
			continue
		}
		if k.PasswordEnc != "" {
			pw, err := store.OpenSecret(k.PasswordEnc)
			if err != nil {
				// Kept sealed as it is (the next save keeps it): a later key may open it; this join tries without.
				s.logf("meetingbot: opening a kept join's password meeting_no=%s: %v", larkmeetingwire.MeetingNoTail(k.MeetingNo), err)
			} else {
				k.password = pw
			}
		}
		if k.Joined {
			s.joins.mu.Lock()
			if s.joins.joined == nil {
				s.joins.joined = map[larkmeetingwire.LarkJoinRecordingID]*keptJoin{}
			}
			s.joins.joined[k.Recording] = &k
			s.joins.mu.Unlock()
			continue
		}
		waits = append(waits, &k)
	}
	for _, w := range waits {
		s.logf("meetingbot: waiting again for meeting_no=%s to start", larkmeetingwire.MeetingNoTail(w.MeetingNo))
		s.startWaiting(w)
	}
	if dropped > 0 {
		s.logf("meetingbot: dropped %d kept joins of another owner or long past", dropped)
		s.saveKept(ctx)
	}
}

// dropKept forgets every kept join without telling anyone (the feature is off at a start, or the owner changed or
// left): their loops stop and their passwords are gone.
func (s *Service) dropKept(ctx context.Context) {
	s.joins.mu.Lock()
	waits := make([]*keptJoin, 0, len(s.joins.waiting))
	for _, w := range s.joins.waiting {
		waits = append(waits, w)
	}
	s.joins.waiting, s.joins.joined = nil, nil
	s.joins.outcomes = nil
	s.joins.loaded = true
	s.joins.mu.Unlock()
	for _, w := range waits {
		if w.stop != nil {
			w.stop()
		}
	}
	store, ok := s.host.(joinStoreHost)
	if !ok {
		return
	}
	var kept []keptJoin
	if found, err := store.Setting(ctx, joinsKey, &kept); err == nil && (!found || len(kept) == 0) && len(waits) == 0 {
		return // nothing kept: no write
	}
	s.saveKept(ctx)
}

// ForgetOwner ends every kept join and forgets what was cached of the owner, saying nothing to anyone: the paired owner
// changed or left (extmgr's pairing and unpairing).
func (s *Service) ForgetOwner(ctx context.Context) {
	if s == nil || s.host == nil {
		return
	}
	s.dropKept(ctx)
	s.joins.mu.Lock()
	s.joins.forOwnerLocked("")
	s.joins.loaded = false // the next owner's joins are read afresh (there are none: they were dropped)
	s.joins.mu.Unlock()
}

// saveKept keeps the joins waiting now and the password meetings the bot is in (passwords sealed), or none. Saves are
// serialized from the snapshot to the write, so an older snapshot never lands after a newer one.
func (s *Service) saveKept(ctx context.Context) {
	store, ok := s.host.(joinStoreHost)
	if !ok {
		return
	}
	s.joins.saveMu.Lock()
	defer s.joins.saveMu.Unlock()
	s.joins.mu.Lock()
	kept := make([]keptJoin, 0, len(s.joins.waiting)+len(s.joins.joined))
	for _, set := range []map[larkmeetingwire.LarkJoinRecordingID]*keptJoin{s.joins.waiting, s.joins.joined} {
		for _, w := range set {
			k := *w
			k.stop = nil
			if w.password != "" {
				sealed, err := store.SealSecret(w.password)
				if err != nil {
					continue // a password that cannot be sealed is not kept: the join lives in memory only
				}
				k.PasswordEnc = sealed
			}
			kept = append(kept, k)
		}
	}
	s.joins.mu.Unlock()
	slices.SortFunc(kept, func(a, b keptJoin) int { return a.Since.Compare(b.Since) })
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meetingCallTimeout)
	defer cancel()
	if err := store.PutSetting(saveCtx, joinsKey, kept); err != nil {
		s.logf("meetingbot: keeping the joins the owner picked: %v", err)
	}
}

// keepJoinedPassword keeps a password meeting the bot joined until its recording ends, so a restart joins it again.
func (s *Service) keepJoinedPassword(ctx context.Context, id larkmeetingwire.LarkJoinRecordingID, meetingNo, password, owner string) {
	if id == "" || password == "" {
		return
	}
	s.joins.mu.Lock()
	if s.joins.joined == nil {
		s.joins.joined = map[larkmeetingwire.LarkJoinRecordingID]*keptJoin{}
	}
	s.joins.joined[id] = &keptJoin{Recording: id, MeetingNo: meetingNo, Owner: owner, Since: s.clock().UTC(), Joined: true, password: password}
	s.joins.mu.Unlock()
	s.saveKept(ctx)
}

// joinedPassword is the password kept for the meeting recording id is of ("" when none).
func (s *Service) joinedPassword(recordingID string) string {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	if k := s.joins.joined[larkmeetingwire.LarkJoinRecordingID(recordingID)]; k != nil {
		return k.password
	}
	return ""
}

// forgetJoined drops the password kept for the meeting recording id is of: its recording ended.
func (s *Service) forgetJoined(ctx context.Context, recordingID string) {
	id := larkmeetingwire.LarkJoinRecordingID(recordingID)
	s.joins.mu.Lock()
	_, had := s.joins.joined[id]
	delete(s.joins.joined, id)
	s.joins.mu.Unlock()
	if had {
		s.saveKept(ctx)
	}
}

// pruneJoined drops the passwords kept for recordings that are no longer active after a start's recovery.
func (s *Service) pruneJoined(ctx context.Context, capPort recordingwire.Capture) {
	s.joins.mu.Lock()
	n := len(s.joins.joined)
	s.joins.mu.Unlock()
	if n == 0 || capPort == nil {
		return
	}
	actives, err := capPort.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil {
		return
	}
	s.joins.mu.Lock()
	dropped := false
	for id := range s.joins.joined {
		if !slices.ContainsFunc(actives, func(ac recordingwire.ActiveCapture) bool { return string(ac.ID) == string(id) }) {
			delete(s.joins.joined, id)
			dropped = true
		}
	}
	s.joins.mu.Unlock()
	if dropped {
		s.saveKept(ctx)
	}
}

// ---- waiting for a meeting to start ----

// waitingFor is the join waiting for meetingNo, nil when none.
func (s *Service) waitingFor(meetingNo string) *keptJoin {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	return s.waitingForLocked(meetingNo)
}

func (s *Service) waitingForLocked(meetingNo string) *keptJoin {
	for _, w := range s.joins.waiting {
		if w.MeetingNo == meetingNo {
			return w
		}
	}
	return nil
}

// startWaiting keeps w and tries it again until it is in, fails, is given up or cancelled, and gives it; when a wait
// for the same meeting number is kept already (two asks at once), that one is given instead and w is dropped.
func (s *Service) startWaiting(w *keptJoin) *keptJoin {
	ctx, stop := context.WithCancel(s.baseContext(nil))
	s.joins.mu.Lock()
	if s.joins.waiting == nil {
		s.joins.waiting = map[larkmeetingwire.LarkJoinRecordingID]*keptJoin{}
	}
	if existing := s.waitingForLocked(w.MeetingNo); existing != nil {
		if w.password != "" {
			existing.password = w.password
		}
		s.joins.mu.Unlock()
		stop()
		return existing
	}
	if s.joins.waiting[w.Recording] != nil {
		existing := s.joins.waiting[w.Recording]
		s.joins.mu.Unlock()
		stop()
		return existing
	}
	w.stop = stop
	s.joins.waiting[w.Recording] = w
	s.joins.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.waitLoop(ctx, w)
	}()
	return w
}

// nextTry is how long a wait waits before its next try: a minute, doubled for each time in a row Feishu asked to slow
// down (up to rateLimitedRetries times), never past its give-up.
func (s *Service) nextTry(w *keptJoin) time.Duration {
	d := s.joinRetry()
	s.joins.mu.Lock()
	slow := min(w.slowDowns, rateLimitedRetries)
	s.joins.mu.Unlock()
	d <<= slow
	return min(d, max(w.GiveUpAt.Sub(s.clock()), time.Millisecond))
}

func (s *Service) waitLoop(ctx context.Context, w *keptJoin) {
	for {
		if !s.clock().Before(w.GiveUpAt) {
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateFailed, larkmeetingwire.LarkMeetingJoinReasonNotStartedTimeout, "")
			return
		}
		timer := time.NewTimer(s.nextTry(w))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return
		}
		if !s.joinsOn() || s.currentOwner() != w.Owner {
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
			if err == nil {
				s.joins.mu.Lock()
				if s.joins.joined == nil {
					s.joins.joined = map[larkmeetingwire.LarkJoinRecordingID]*keptJoin{}
				}
				if password != "" {
					s.joins.joined[larkmeetingwire.LarkJoinRecordingID(recID)] = &keptJoin{Recording: larkmeetingwire.LarkJoinRecordingID(recID),
						MeetingNo: w.MeetingNo, Owner: w.Owner, Since: s.clock().UTC(), Joined: true, password: password}
				}
				s.joins.mu.Unlock()
			}
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateJoined, "", larkmeetingwire.LarkJoinRecordingID(recID))
			return
		}
		if errors.Is(err, errJoinUnavailable) {
			s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateCancelled, "", "")
			return
		}
		reason := pickReason(err)
		if keepsWaiting(err) {
			s.joins.mu.Lock()
			if reason == larkmeetingwire.LarkMeetingJoinReasonRateLimited {
				w.slowDowns++
			} else {
				w.slowDowns = 0
			}
			if reason == larkmeetingwire.LarkMeetingJoinReasonJoinFailed {
				w.failedTries++
			} else {
				w.failedTries = 0
			}
			gaveUp := w.failedTries >= maxJoinFailedTries
			s.joins.mu.Unlock()
			if !gaveUp {
				continue
			}
		}
		s.logf("meetingbot: stopped waiting for meeting_no=%s: %s (%v)", larkmeetingwire.MeetingNoTail(w.MeetingNo), reason, err)
		s.endWaiting(ctx, w, larkmeetingwire.LarkMeetingJoinStateFailed, reason, "")
		return
	}
}

// stillWaiting reports whether w is still kept as waiting (the owner has not cancelled it).
func (s *Service) stillWaiting(w *keptJoin) bool {
	s.joins.mu.Lock()
	defer s.joins.mu.Unlock()
	return s.joins.waiting[w.Recording] == w
}

// endWaiting ends w's wait in state (with reason when it failed; joined names the recording it joined, which is w's
// own unless the bot was in that meeting already), keeps the joins left, and tells the owner of a failure.
func (s *Service) endWaiting(ctx context.Context, w *keptJoin, state larkmeetingwire.LarkMeetingJoinState, reason larkmeetingwire.LarkMeetingJoinReason, joined larkmeetingwire.LarkJoinRecordingID) {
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
	s.saveKept(ctx)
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
	if s.joinsOn() {
		s.loadWaiting(ctx)
	}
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

// tellOwnerJoinFailed tells the owner who asked, in the bot's chat, that a join that waited could not get in, and why:
// nobody may be looking at the page that asked for it any more. Another owner is told nothing.
func (s *Service) tellOwnerJoinFailed(ctx context.Context, w *keptJoin, reason larkmeetingwire.LarkMeetingJoinReason) {
	client, ownerOpenID, _, _, ok := s.host.BotClient()
	if !ok || client == nil || ownerOpenID == "" || ownerOpenID != w.Owner {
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

// ownerName is the paired owner's display name (cached for that owner), "" when Feishu does not say.
func (s *Service) ownerName(ctx context.Context, client meetingClient, ownerOpenID string) string {
	s.joins.mu.Lock()
	s.joins.forOwnerLocked(ownerOpenID)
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
		if s.joins.owner == ownerOpenID {
			s.joins.ownerName = name
		}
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

// pickedEvent is the owner's calendar event id names, as their calendar was last read, or read now when it is not
// there.
func (s *Service) pickedEvent(ctx context.Context, owner string, id larkmeetingwire.LarkCalendarEventID) (larkmeetingwire.CalendarMeeting, bool) {
	if strings.TrimSpace(string(id)) == "" {
		return larkmeetingwire.CalendarMeeting{}, false
	}
	lookup := func() (larkmeetingwire.CalendarMeeting, bool) {
		s.joins.mu.Lock()
		defer s.joins.mu.Unlock()
		s.joins.forOwnerLocked(owner)
		ev, ok := s.joins.events[id]
		return ev, ok
	}
	if ev, ok := lookup(); ok {
		return ev, true
	}
	if _, err := s.Upcoming(ctx); err != nil {
		return larkmeetingwire.CalendarMeeting{}, false
	}
	return lookup()
}

// Upcoming is the owner's Feishu video meetings going on now or starting in the next 12 hours (GET
// /api/v1/meetings/lark/upcoming), read from their primary calendar with their user access token for the bot's app.
// larkmeetingwire.ErrJoinOff: the bot cannot join meetings here; another error: Feishu could not be read.
func (s *Service) Upcoming(ctx context.Context) (larkmeetingwire.LarkUpcomingMeetings, error) {
	none := larkmeetingwire.LarkUpcomingMeetings{Events: []larkmeetingwire.LarkUpcomingMeeting{}}
	if !s.joinsOn() {
		return none, larkmeetingwire.ErrJoinOff
	}
	client, owner, _, _, ok := s.host.BotClient()
	if !ok || client == nil || owner == "" {
		return none, larkmeetingwire.ErrJoinOff
	}
	cc, isCalendarClient := client.(calendarClient)
	grants, hasGrants := s.host.(calendarGrantHost)
	if !isCalendarClient || !hasGrants {
		none.Calendar = larkmeetingwire.LarkCalendarAccessUnavailable
		return none, nil
	}
	needsGrant := func() (larkmeetingwire.LarkUpcomingMeetings, error) {
		none.Calendar = larkmeetingwire.LarkCalendarAccessUnavailable
		if grants.CanAskOwnerCalendar(ctx) {
			none.Calendar = larkmeetingwire.LarkCalendarAccessNeedsGrant
			none.GrantPending = grants.OwnerCalendarGrantOpen(ctx)
		}
		return none, nil
	}
	token, ok, err := grants.OwnerCalendarToken(ctx, "")
	if err != nil {
		return none, err
	}
	if !ok {
		return needsGrant()
	}
	now := s.clock().UTC()
	var meetings []larkmeetingwire.CalendarMeeting
	for attempt := 0; ; attempt++ {
		meetings, err = s.readCalendar(ctx, cc, owner, token, now)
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
			return needsGrant()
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
	s.joins.forOwnerLocked(owner)
	s.joins.events = events
	s.joins.mu.Unlock()
	return out, nil
}

// readCalendar reads the owner's primary calendar from 12 hours ago (a meeting going on now started before now) to
// upcomingWindow ahead.
func (s *Service) readCalendar(ctx context.Context, cc calendarClient, owner, token string, now time.Time) ([]larkmeetingwire.CalendarMeeting, error) {
	callCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	defer cancel()
	s.joins.mu.Lock()
	s.joins.forOwnerLocked(owner)
	calendar := s.joins.calendar
	s.joins.mu.Unlock()
	if calendar == "" {
		id, err := cc.CalendarPrimaryAsUser(callCtx, token)
		if err != nil {
			return nil, err
		}
		calendar = id
		s.joins.mu.Lock()
		if s.joins.owner == owner {
			s.joins.calendar = id
		}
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
