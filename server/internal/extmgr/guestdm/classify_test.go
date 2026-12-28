package guestdm_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr/guestdm"
	"pgregory.net/rapid"
)

func classify(t *testing.T, raw map[string]any) int {
	t.Helper()
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := guestdm.ClassifyMessage(b)
	if err != nil {
		t.Fatalf("classify %s: %v", b, err)
	}
	return got
}

func TestClassifyIdentityCombinations(t *testing.T) {
	guest := map[string]any{"version": 1, "sender_id": "u", "chat_id": "c", "trigger": "agent", "request_id": "m"}
	cases := map[string]struct {
		owner *bool
		guest any
		want  int
	}{
		"owner true":             {owner: boolPtr(true), want: guestdm.IdentityOwner},
		"owner omitted":          {want: guestdm.IdentityOwner},
		"owner false no guest":   {owner: boolPtr(false), want: guestdm.IdentityInvalid},
		"guest without owner":    {guest: guest, want: guestdm.IdentityInvalid},
		"owner true with guest":  {owner: boolPtr(true), guest: guest, want: guestdm.IdentityInvalid},
		"owner false + guest":    {owner: boolPtr(false), guest: guest, want: guestdm.IdentityGuest},
		"null guest is absent":   {owner: boolPtr(true), guest: nil, want: guestdm.IdentityOwner},
		"guest string malformed": {owner: boolPtr(false), guest: "bad", want: guestdm.IdentityInvalid},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			msg := map[string]any{}
			if tc.owner != nil {
				msg["owner"] = *tc.owner
			}
			if tc.guest != nil {
				msg["guest"] = tc.guest
			}
			if got := classify(t, msg); got != tc.want {
				t.Fatalf("got %d want %d", got, tc.want)
			}
		})
	}
}

// T6 property: every missing/contradictory combination is never classified as an owner message.
func TestClassifyNeverOwnersForInvalidOrGuestRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ownerState := rapid.SampledFrom([]int{0, 1, 2}).Draw(rt, "owner")
		guestState := rapid.SampledFrom([]int{0, 1, 2, 3}).Draw(rt, "guest")
		msg := map[string]any{"id": "m"}
		if ownerState == 1 {
			msg["owner"] = true
		} else if ownerState == 2 {
			msg["owner"] = false
		}
		switch guestState {
		case 2:
			msg["guest"] = map[string]any{"version": 1, "sender_id": "u", "chat_id": "c", "request_id": "m"}
		case 3:
			msg["guest"] = "malformed"
		}
		got := classify(t, msg)
		guestPresent := guestState == 2 || guestState == 3
		if guestPresent || ownerState == 2 {
			if got == guestdm.IdentityOwner {
				rt.Fatalf("invalid/guest combination classified owner: owner=%d guest=%d", ownerState, guestState)
			}
		} else if got != guestdm.IdentityOwner {
			rt.Fatalf("legacy owner message classified %d", got)
		}
	})
}

type policy struct {
	id        string
	source    map[string]string
	cancelled []string
	depends   []string
}

func (p *policy) Receive(_ context.Context, _ guestdm.Host, channelID string, raw json.RawMessage) (bool, error) {
	p.id = channelID
	var m struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &m)
	if m.ID != "" {
		p.source[m.ID] = channelID
	}
	return true, nil
}

func (p *policy) RequestSource(id string) (string, bool) {
	c, ok := p.source[id]
	return c, ok
}

func (p *policy) WorkspaceCall(context.Context, guestdm.WorkspaceHost, assistantwire.LarkxWorkspaceRequest) (assistantwire.LarkxWorkspaceResponse, error) {
	return assistantwire.LarkxWorkspaceResponse{}, nil
}

func (p *policy) CancelWorkspace(ids ...string) bool {
	p.cancelled = append(p.cancelled, ids...)
	for _, id := range ids {
		for _, d := range p.depends {
			if id == d {
				return true
			}
		}
	}
	return false
}

func TestRegistrySelectsByContributionID(t *testing.T) {
	ids := []string{"chat", "larkx", "fakexchat", "other_2"}
	policies := map[string]guestdm.Policy{}
	ps := map[string]*policy{}
	for _, id := range ids {
		p := &policy{source: map[string]string{}, depends: []string{id}}
		ps[id] = p
		policies[id] = p
	}
	reg := guestdm.NewRegistry(policies)
	n := 0
	rapid.Check(t, func(rt *rapid.T) {
		n++
		id := rapid.SampledFrom(ids).Draw(rt, "channel")
		raw, _ := json.Marshal(map[string]any{"id": "m" + fmt.Sprint(n)})
		handled, err := reg.Receive(context.Background(), nil, id, raw)
		if err != nil || !handled || ps[id].id != id {
			rt.Fatalf("channel %q not selected by its contribution: handled=%v err=%v", id, handled, err)
		}
		if src, ok := reg.RequestSource("m" + fmt.Sprint(n)); !ok || src != id {
			rt.Fatalf("source=%q ok=%v for %q", src, ok, id)
		}
	})
	if handled, err := reg.Receive(context.Background(), nil, "unregistered", nil); handled || err != nil {
		t.Fatalf("missing policy must be unhandled without error: handled=%v err=%v", handled, err)
	}
}

func TestRegistryCancelWorkspaceDispatchesByDependency(t *testing.T) {
	wp := &policy{source: map[string]string{}, depends: []string{"fakex", "guest-workspace"}}
	reg := guestdm.NewRegistry(map[string]guestdm.Policy{"fakexchat": wp})
	if !reg.CancelWorkspace("fakex") {
		t.Fatal("dependency change must report affected")
	}
	if reg.CancelWorkspace("unrelated") {
		t.Fatal("unrelated installation must not report affected")
	}
	if len(wp.cancelled) != 2 || wp.cancelled[0] != "fakex" || wp.cancelled[1] != "unrelated" {
		t.Fatalf("cancelled ids=%v", wp.cancelled)
	}
}

func TestResolveCallbackAfterExpiry(t *testing.T) {
	// A unique policy owns the callback after the in-memory request record is gone.
	only := &policy{source: map[string]string{}, depends: []string{"solo"}}
	reg := guestdm.NewRegistry(map[string]guestdm.Policy{"solo": only})
	if id, err := reg.ResolveCallback("gone"); err != nil || id != "solo" {
		t.Fatalf("unique fallback id=%q err=%v", id, err)
	}
	// A surviving record wins even with several policies.
	only.source["m1"] = "solo"
	if id, err := reg.ResolveCallback("m1"); err != nil || id != "solo" {
		t.Fatalf("record source id=%q err=%v", id, err)
	}
	// Several policies and an unknown request must fail closed, never guess.
	other := &policy{source: map[string]string{}}
	multi := guestdm.NewRegistry(map[string]guestdm.Policy{"a": only, "b": other})
	if _, err := multi.ResolveCallback("unknown"); err == nil {
		t.Fatal("ambiguous callback must be rejected")
	}
}

func boolPtr(b bool) *bool { return &b }
