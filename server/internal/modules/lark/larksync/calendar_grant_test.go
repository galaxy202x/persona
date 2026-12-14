package larksync

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/larksyncwire"
)

const calendarScope = "calendar:calendar:readonly"

// The calendar's ask and the meeting's share the owner's one grant: an ask under way for one scope is not shared by a
// caller that needs another (its page would not grant it), a new ask carries the scopes of the one under way, so
// whichever completes last leaves both granted, and a restart finds each by its scopes.
func TestOwnerAskIsSharedOnlyForItsScopes(t *testing.T) {
	w, begun, scopes, _ := newOwnerWorld(t)
	w.svc.ownerPoll = time.Hour
	meetingLink, err := w.svc.AskOwner(t.Context(), "ou_owner", MeetingScope, nil)
	if err != nil {
		t.Fatal(err)
	}
	calendarLink, err := w.svc.AskOwner(t.Context(), "ou_owner", calendarScope, nil)
	if err != nil {
		t.Fatal(err)
	}
	if begun.Load() != 2 || calendarLink == "" || meetingLink == "" { // the fake gives every authorization the same page
		t.Fatalf("device authorizations begun = %d, want a second one for the calendar", begun.Load())
	}
	if !slices.Contains(*scopes, calendarScope) || !slices.Contains(*scopes, MeetingScope) || !slices.Contains(*scopes, scopeOffline) {
		t.Fatalf("the calendar's ask = %v, want the calendar's scope with the meeting's under way and offline_access", *scopes)
	}
	// A meeting now shares the calendar's ask, which asks for its scope too; another calendar ask shares it as well.
	if link, err := w.svc.AskOwner(t.Context(), "ou_owner", MeetingScope, nil); err != nil || link != calendarLink {
		t.Fatalf("meeting ask after the calendar's = %q, %v; want the calendar's page", link, err)
	}
	if link, _ := w.svc.AskOwner(t.Context(), "ou_owner", calendarScope, nil); link != calendarLink || begun.Load() != 2 {
		t.Fatalf("second calendar ask = %q (%d begun), want the same page", link, begun.Load())
	}

	// After a restart the kept ask still says its scopes: the meeting's AwaitOwner joins it, a scope it lacks does not.
	again := NewService(w.host)
	again.userAuth, again.now, again.ownerPoll = w.svc.userAuth, w.now, time.Hour
	if _, ok := again.joinOwnerAsk(t.Context(), "ou_owner", "im:message:readonly", nil, 0); ok {
		t.Fatal("an ask was shared with a caller whose scope it does not ask for")
	}
	if !again.AwaitOwner(t.Context(), "ou_owner", nil) {
		t.Fatal("the meeting did not find the kept ask that asks for its scope")
	}
}

// An authorization an older hub kept names no scopes: it asked for the meeting's alone.
func TestOwnerAskKeptByAnOlderHubIsTheMeetings(t *testing.T) {
	w, _, _, _ := newOwnerWorld(t)
	w.svc.ownerPoll = time.Hour
	if _, err := w.svc.AskOwner(t.Context(), "ou_owner", MeetingScope, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.change(context.Background(), func(st *syncState) error {
		st.binding(ownerAskKey).AuthScopes = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	again := NewService(w.host)
	again.userAuth, again.now, again.ownerPoll = w.svc.userAuth, w.now, time.Hour
	if _, ok := again.joinOwnerAsk(t.Context(), "ou_owner", calendarScope, nil, 0); ok {
		t.Fatal("the calendar shared an older hub's ask that never asked for it")
	}
	if !again.AwaitOwner(t.Context(), "ou_owner", nil) {
		t.Fatal("the meeting did not find the older hub's ask")
	}
}

func TestCanAskOwner(t *testing.T) {
	w, _, _, _ := newOwnerWorld(t)
	if !w.svc.CanAskOwner(t.Context()) {
		t.Fatal("the device flow is offered here")
	}
	if (&Service{}).CanAskOwner(t.Context()) {
		t.Fatal("a service without its host asks nobody")
	}
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_owner", "acc", "ref", time.Hour)
	if tok, ok, err := w.svc.OwnerToken(t.Context(), "ou_owner", calendarScope, ""); ok || tok != "" || err != nil {
		t.Fatalf("a grant without the calendar's scope gave %q %v %v", tok, ok, err)
	}
	if _, err := w.svc.change(context.Background(), func(st *syncState) error {
		st.binding(key).GrantedScopes = append(st.binding(key).GrantedScopes, calendarScope)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if tok, ok, err := w.svc.OwnerToken(t.Context(), "ou_owner", calendarScope, ""); !ok || tok != "acc" || err != nil {
		t.Fatalf("the calendar's grant = %q %v %v, want acc", tok, ok, err)
	}
}
