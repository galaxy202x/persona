package meetingbook

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// coded reports whether err is the bad_request the hub shows as written.
func coded(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == assistantwire.CodeBadRequest
}

// unreadableStore is a settings store whose every read fails, as a database that is down.
type unreadableStore struct{}

func (unreadableStore) Setting(context.Context, string, any) (bool, error) {
	return false, errors.New("database down")
}
func (unreadableStore) PutSetting(context.Context, string, any) error {
	return errors.New("database down")
}

// While the recording candidate is not ready, a send to a meeting room is refused in the user's language. When the guest
// book cannot be read, the session list's own row decides as before #41755: a row that shows a meeting room is refused,
// a plain guest's row, an ordinary row and no row at all send. The refusal is never the book's internal read error.
func TestCandidateRoomSendErrorWhenTheGuestBookCannotBeRead(t *testing.T) {
	ctx := context.Background()
	refused := i18n.T(i18n.En, "assistant-meeting.room_send_unavailable")
	readable, _ := newGuestPort(nil)
	if err := readable.GuestSetRoom(ctx, "mac", "room1", "rec1"); err != nil {
		t.Fatal(err)
	}
	if err := readable.GuestSet(ctx, "mac", "guest1", []string{"kb_search"}); err != nil {
		t.Fatal(err)
	}
	svc := meetingsessionapp.NewService(unreadableStore{})
	unreadable := NewPort(func() *meetingsessionapp.Service { return svc }, func() []string { return nil })
	row := func(s proto.Session) func() (proto.Session, bool) {
		return func() (proto.Session, bool) { return s, true }
	}
	unlisted := func() (proto.Session, bool) { return proto.Session{}, false }
	for _, tc := range []struct {
		name    string
		rooms   Port
		session string
		listed  func() (proto.Session, bool)
		refuse  bool
	}{
		{"readable book: a room", readable, "room1", unlisted, true},
		{"readable book: a plain guest", readable, "guest1", unlisted, false},
		{"readable book: an ordinary conversation", readable, "o1", unlisted, false},
		{"unreadable book: a room by its origin", unreadable, "room1", row(proto.Session{Origin: "meeting"}), true},
		{"unreadable book: a room by its folder", unreadable, "room1", row(proto.Session{Cwd: "/home/u/.persona/guest-meeting/room1"}), true},
		{"unreadable book: a plain guest by its folder", unreadable, "guest1", row(proto.Session{Cwd: "/home/u/.persona/guest/guest1"}), false},
		{"unreadable book: an ordinary conversation", unreadable, "o1", row(proto.Session{Cwd: "/home/u/code/app"}), false},
		{"unreadable book: not listed, cannot tell", unreadable, "o2", unlisted, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CandidateRoomSendError(ctx, tc.rooms, false, "mac", tc.session, i18n.En, tc.listed, nil)
			if !tc.refuse {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil || err.Error() != refused || !coded(err) {
				t.Fatalf("err = %#v, want the localized bad_request %q", err, refused)
			}
		})
	}
	if err := CandidateRoomSendError(ctx, unreadable, true, "mac", "room1", i18n.En, unlisted, nil); err != nil {
		t.Fatalf("ready, and the book cannot say whether it is a room: %v", err)
	}
}

// The same decision as a property over books, sessions and rows: with a readable book only its room record refuses,
// and the session list is not read; with an unreadable book only a listed row that shows a meeting room refuses. A
// refusal is always the localized message, never the book's read error.
func TestCandidateRoomSendErrorProperty(t *testing.T) {
	ctx := context.Background()
	refused := i18n.T(i18n.En, "assistant-meeting.room_send_unavailable")
	readable, _ := newGuestPort(nil)
	if err := readable.GuestSetRoom(ctx, "mac", "room1", "rec1"); err != nil {
		t.Fatal(err)
	}
	if err := readable.GuestSet(ctx, "mac", "guest1", []string{"kb_search"}); err != nil {
		t.Fatal(err)
	}
	svc := meetingsessionapp.NewService(unreadableStore{})
	unreadable := NewPort(func() *meetingsessionapp.Service { return svc }, func() []string { return nil })
	rapid.Check(t, func(t *rapid.T) {
		bookReadable := rapid.Bool().Draw(t, "readable")
		session := rapid.SampledFrom([]string{"room1", "guest1", "o1"}).Draw(t, "session")
		origin := rapid.SampledFrom([]string{"", "meeting", "user", "channel"}).Draw(t, "origin")
		cwd := rapid.SampledFrom([]string{"", "/home/u/.persona/guest-meeting/" + session, "/home/u/.persona/guest/" + session,
			"/home/u/code/app"}).Draw(t, "cwd")
		listed := rapid.Bool().Draw(t, "listed")
		asked := false
		row := func() (proto.Session, bool) { asked = true; return proto.Session{Origin: origin, Cwd: cwd}, listed }
		rooms, want := unreadable, listed && (origin == "meeting" || strings.Contains(cwd, "/guest-meeting/"))
		if bookReadable {
			rooms, want = readable, session == "room1"
		}
		err := CandidateRoomSendError(ctx, rooms, false, "mac", session, i18n.En, row, nil)
		if bookReadable && asked {
			t.Fatal("the session list was read while the guest book was readable")
		}
		if (err != nil) != want || err != nil && (err.Error() != refused || !coded(err)) {
			t.Fatalf("err = %v, want refused=%v with %q", err, want, refused)
		}
	})
}
