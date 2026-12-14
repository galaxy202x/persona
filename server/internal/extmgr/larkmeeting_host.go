package extmgr

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The extension manager's side of the Lark meeting service (internal/modules/lark/meetingbot):
// a thin Host adapter and lazy lookup behind botport. When the lark module is absent or switched off,
// larkMeeting returns botport.NopMeetingService().

var _ botport.MeetingHost = (*larkMeetingHost)(nil)

type larkMeetingHost struct{ h *Manager }

func (a larkMeetingHost) BotClient() (botport.MeetingClient, string, string, string, bool) {
	b := &a.h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		_ = a.h.loadBotsLocked(context.Background())
	}
	if b.api == nil || !b.set.Enabled || b.set.Owner == nil {
		return nil, "", "", "", false
	}
	return b.api, b.set.Owner.OpenID, b.set.Owner.ChatID, b.info.OpenID, true
}

func (a larkMeetingHost) MeetingsEnabled() bool {
	b := &a.h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		_ = a.h.loadBotsLocked(context.Background())
	}
	return b.set.Enabled && b.set.Owner != nil && b.set.Features.Meetings
}

func (a larkMeetingHost) Capture() recordingwire.Capture {
	return a.h.RecordingCapture()
}

func (a larkMeetingHost) HasMeetingAudio(kind string) bool {
	return a.h.HasMeetingAudio(kind)
}

func (a larkMeetingHost) DialMeetingAudio(ctx context.Context, kind string) (botport.MeetingAudioConn, error) {
	conn, done, err := a.h.MeetingAudioDial(ctx, kind)
	if err != nil {
		return nil, err
	}
	return &wsMeetingAudioConn{conn: conn, done: done}, nil
}

func (a larkMeetingHost) DialVoice(ctx context.Context) (botport.MeetingVoiceConn, error) {
	conn, done, err := a.h.VoiceDial(ctx)
	if err != nil {
		return nil, err
	}
	return &wsMeetingAudioConn{conn: conn, done: done}, nil
}

// VoiceFeatures is the voice extension's GET /info features (Manager.VoiceFeatures): the meeting bot reads them before
// it dials a continuous meeting call (#28665).
func (a larkMeetingHost) VoiceFeatures(ctx context.Context) ([]string, error) {
	return a.h.VoiceFeatures(ctx)
}

type wsMeetingAudioConn struct {
	conn *websocket.Conn
	done func()
	once sync.Once
}

func (w *wsMeetingAudioConn) Read(ctx context.Context) (bool, []byte, error) {
	typ, data, err := w.conn.Read(ctx)
	return typ == websocket.MessageBinary, data, err
}

func (w *wsMeetingAudioConn) WriteText(ctx context.Context, data []byte) error {
	return w.conn.Write(ctx, websocket.MessageText, data)
}

func (w *wsMeetingAudioConn) WriteBinary(ctx context.Context, data []byte) error {
	return w.conn.Write(ctx, websocket.MessageBinary, data)
}

func (w *wsMeetingAudioConn) Close() error {
	var err error
	w.once.Do(func() {
		err = w.conn.CloseNow()
		if w.done != nil {
			w.done()
		}
	})
	return err
}

func (a larkMeetingHost) MeetingPreferences(ctx context.Context) (transcription, attendance string) {
	if a.h == nil || a.h.store == nil {
		return "", ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	readCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		readCtx, cancel = context.WithTimeout(ctx, botSettingsReadTimeout)
		defer cancel()
	}
	var stored struct {
		MeetingTranscriptionDefault *string `json:"meeting_transcription_default,omitempty"`
		MeetingAttendanceDefault    *string `json:"meeting_attendance_default,omitempty"`
	}
	if ok, err := a.h.store.Setting(readCtx, "assistant", &stored); err != nil || !ok {
		return "", ""
	}
	if stored.MeetingTranscriptionDefault != nil {
		transcription = strings.TrimSpace(*stored.MeetingTranscriptionDefault)
	}
	if stored.MeetingAttendanceDefault != nil {
		attendance = strings.TrimSpace(*stored.MeetingAttendanceDefault)
	}
	return transcription, attendance
}

func (a larkMeetingHost) RunContext() context.Context {
	b := &a.h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	return a.h.meetingRunContextLocked()
}

func (a larkMeetingHost) Logf(format string, args ...any) { a.h.logf(format, args...) }

func (a larkMeetingHost) UserLang() i18n.Lang { return a.h.userLang() }

func (a larkMeetingHost) UserLocation() *time.Location { return a.h.userLocation() }

func (a larkMeetingHost) WebBase() string {
	if a.h == nil || a.h.cfg == nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(a.h.cfg.PublicURL), "/")
}

func (a larkMeetingHost) DecorateOwnerCard(ctx context.Context, cardJSON string) string {
	if a.h == nil || cardJSON == "" {
		return cardJSON
	}
	b := &a.h.bots
	b.mu.Lock()
	set := b.set.copy()
	b.mu.Unlock()
	if set.Owner == nil || set.Owner.ChatID == "" {
		return cardJSON
	}
	return a.h.decorateFeishuDMCard(ctx, set, set.Owner.ChatID, cardJSON)
}

func (a larkMeetingHost) Audit(ctx context.Context, action string, detail map[string]any) {
	a.h.auditBot(ctx, botRecord{action: action, detail: detail})
}

func (a larkMeetingHost) IsMember() bool { return a.h.isMember() }

// ownerGrants is what the Lark user sync gives a meeting of the owner's grant on the primary bot's app
// (internal/modules/lark/larksync meeting_grant.go): the one holder of that grant, so a meeting, the calendar read for
// the meetings the owner picks and the daily sync never refresh it twice.
type ownerGrants interface {
	OwnerToken(ctx context.Context, ownerOpenID, scope, refused string) (token string, ok bool, err error)
	AskOwner(ctx context.Context, ownerOpenID, scope string, done func()) (link string, err error)
	AwaitOwner(ctx context.Context, ownerOpenID string, done func()) bool
	CanAskOwner(ctx context.Context) bool
	OwnerAskOpen(ctx context.Context, ownerOpenID, scope string) bool
}

// meetingOwnerScope is the user scope the realtime meeting endpoint needs when it is asked as the owner.
const meetingOwnerScope = "vc:meeting.bot.realtime:write"

func (a larkMeetingHost) grants() (ownerGrants, string) {
	if a.h == nil || a.h.isMember() {
		return nil, ""
	}
	g, ok := a.h.larkSync().(ownerGrants)
	if !ok {
		return nil, ""
	}
	b := &a.h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.set.Owner == nil {
		return nil, ""
	}
	return g, b.set.Owner.OpenID
}

// OwnerMeetingToken is the owner's user access token for the meeting bot's app, refreshed silently when it must be
// (refused: the token a call saw refused); ok false when the owner has to authorize first.
func (a larkMeetingHost) OwnerMeetingToken(ctx context.Context, refused string) (string, bool, error) {
	g, owner := a.grants()
	if g == nil || owner == "" {
		return "", false, nil
	}
	return g.OwnerToken(ctx, owner, meetingOwnerScope, refused)
}

// AskOwnerMeetingGrant starts the owner's one-tap authorization, or joins the one under way, and gives its page; done
// runs once it is in, while ctx (the waiting meeting's life) has not ended.
func (a larkMeetingHost) AskOwnerMeetingGrant(ctx context.Context, done func()) (string, error) {
	g, owner := a.grants()
	if g == nil || owner == "" {
		return "", errors.New("the owner's authorization is not available on this server")
	}
	return g.AskOwner(ctx, owner, meetingOwnerScope, done)
}

// AwaitOwnerMeetingGrant joins the owner's authorization under way (one a restart left, or another session's of the
// same meeting) without starting one; false when there is none.
func (a larkMeetingHost) AwaitOwnerMeetingGrant(ctx context.Context, done func()) bool {
	g, owner := a.grants()
	if g == nil || owner == "" {
		return false
	}
	return g.AwaitOwner(ctx, owner, done)
}

func (h *Manager) meetingRunContextLocked() context.Context {
	if h.bots.base != nil {
		return h.bots.base
	}
	if h.ctx != nil {
		return h.ctx
	}
	return context.Background()
}

// larkMeeting returns this manager's Lark meeting service, falling back to botport.NopMeetingService()
// when the lark module is absent, switched off, or has no meeting implementation wired.
func (h *Manager) larkMeeting() botport.MeetingService {
	if !botport.Available(h.modules()) {
		return botport.NopMeetingService()
	}
	h.bots.meetingMu.Lock()
	defer h.bots.meetingMu.Unlock()
	if h.bots.meeting == nil {
		h.bots.meeting = botport.NewMeetingService(&larkMeetingHost{h})
	}
	return h.bots.meeting
}

func (h *Manager) larkMeetingStart(ctx context.Context) {
	h.larkMeeting().Start(ctx)
}

// ---- what the meeting service asks of the manager for a meeting the owner picks (bots_meeting_join.go) ----

// The scope sets of the owner's grant that read both their primary calendar (calendars/primary: calendar:calendar:read
// or :readonly) and its events (instance_view: calendar:calendar, calendar:calendar.event:read or :readonly):
// calendar:calendar:readonly alone (what the one-tap authorization asks for), or calendar:calendar:read with either
// calendar:calendar.event:read or calendar:calendar.
const larkCalendarAskScope = "calendar:calendar:readonly"

var larkCalendarScopeSets = [][]string{
	{larkCalendarAskScope},
	{"calendar:calendar:read", "calendar:calendar.event:read"},
	{"calendar:calendar:read", "calendar:calendar"},
}

// ownerCalendarToken is the owner's user access token when their grant g holds one of larkCalendarScopeSets, asked
// with refused (a token a call saw refused) so the grant refreshes it; ok false when none is held.
func ownerCalendarToken(ctx context.Context, g ownerGrants, owner, refused string) (string, bool, error) {
	for _, set := range larkCalendarScopeSets {
		token := ""
		held := true
		for _, scope := range set {
			tok, ok, err := g.OwnerToken(ctx, owner, scope, refused)
			if err != nil {
				return "", false, err
			}
			if !ok {
				held = false
				break
			}
			token = tok
		}
		if held && token != "" {
			return token, true, nil
		}
	}
	return "", false, nil
}

// Setting reads a setting of the meeting service (the joins waiting for their meeting).
func (a larkMeetingHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	if a.h == nil || a.h.store == nil {
		return false, nil
	}
	return a.h.store.Setting(ctx, key, out)
}

// PutSetting keeps a setting of the meeting service.
func (a larkMeetingHost) PutSetting(ctx context.Context, key string, v any) error {
	if a.h == nil || a.h.store == nil {
		return errors.New("no settings store")
	}
	return a.h.store.PutSetting(ctx, key, v)
}

// SealSecret seals a meeting password kept with a waiting join.
func (a larkMeetingHost) SealSecret(plain string) (string, error) { return a.h.sealKey(plain) }

// OpenSecret opens a sealed meeting password.
func (a larkMeetingHost) OpenSecret(sealed string) (string, error) { return a.h.openKey(sealed) }

// OwnerCalendarToken is the owner's user access token for the bot's app when their grant reads the calendar (one of
// larkCalendarScopeSets), refreshed silently when it must be; ok false when it does not and the owner must authorize.
func (a larkMeetingHost) OwnerCalendarToken(ctx context.Context, refused string) (string, bool, error) {
	g, owner := a.grants()
	if g == nil || owner == "" {
		return "", false, nil
	}
	return ownerCalendarToken(ctx, g, owner, refused)
}

// OwnerCalendarGrantOpen reports whether an authorization of the owner that asks for the calendar is still open.
func (a larkMeetingHost) OwnerCalendarGrantOpen(ctx context.Context) bool {
	g, owner := a.grants()
	return g != nil && owner != "" && g.OwnerAskOpen(ctx, owner, larkCalendarAskScope)
}

// CanAskOwnerCalendar reports whether the owner's one-tap authorization can be asked for here.
func (a larkMeetingHost) CanAskOwnerCalendar(ctx context.Context) bool {
	g, owner := a.grants()
	return g != nil && owner != "" && g.CanAskOwner(ctx)
}

// AskOwnerCalendarGrant starts the owner's one-tap authorization for reading their calendar, or joins the one under
// way that asks for it, and gives its page; done runs once it is in, while ctx lives.
func (a larkMeetingHost) AskOwnerCalendarGrant(ctx context.Context, done func()) (string, error) {
	g, owner := a.grants()
	if g == nil || owner == "" {
		return "", errors.New("the owner's authorization is not available on this server")
	}
	return g.AskOwner(ctx, owner, larkCalendarAskScope, done)
}
