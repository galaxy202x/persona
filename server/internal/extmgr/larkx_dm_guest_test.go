package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/guestdm"
	"github.com/nwverse/persona/server/internal/extmgr/larkxdm"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
	"slices"
	"strings"
	"sync"
	"testing"
)

func guestMsg(id string, owner *bool, guest any) json.RawMessage {
	m := map[string]any{"id": id, "text": "hi", "chat_id": "c", "chat_kind": "direct"}
	if owner != nil {
		m["owner"] = *owner
	}
	if guest != nil {
		m["guest"] = guest
	}
	raw, _ := json.Marshal(m)
	return raw
}
func guestDesc(id string) map[string]any {
	return map[string]any{"version": 1, "sender_id": "u_guest", "chat_id": "c", "trigger": "agent", "request_id": id}
}
func registerChannel(t *testing.T, w *channelWorld, extID, channelID, schema string, config any) {
	t.Helper()
	raw, _ := json.Marshal([]channel.Item{{ID: channelID, Kind: channel.KindIM,
		Capabilities: channel.Capabilities{Format: channel.FormatPlain, MaxText: 4000, Asks: channel.AsksText}}})
	m := &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: extID, Version: "1",
		Engines: extension.Engines{ExtensionProtocol: extension.Protocol}, ActivationEvents: []string{extension.OnStartup},
		Configuration: json.RawMessage(schema), Contributes: map[string]json.RawMessage{"channel": raw}}
	if err := w.h.extensions.reg.AddBuiltin(m, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	if config != nil {
		cfg, _ := json.Marshal(config)
		if err := w.h.extensions.reg.SetConfig(context.Background(), extID, cfg, "test"); err != nil {
			t.Fatal(err)
		}
	}
}
func larkxGuestWorld(t *testing.T) (*channelWorld, *larkxdm.Service) {
	t.Helper()
	w := newChannelWorld(t)
	dm := &larkxdm.Service{}
	w.h.guestDM = guestdm.NewRegistry(map[string]guestdm.Policy{"larkx": dm})
	registerChannel(t, w, "larkx", "larkx", `{"type":"object","properties":{"guest_dm_enabled":{"type":"boolean"},
		"guest_dm_mode":{"type":"string"},"guest_dm_allowed_senders":{"type":"array","items":{"type":"string"}}}}`,
		map[string]any{"guest_dm_enabled": true, "guest_dm_mode": "shadow", "guest_dm_allowed_senders": []string{"u_guest"}})
	return w, dm
}
func larkxEntry(t *testing.T, w *channelWorld, msg json.RawMessage) error {
	t.Helper()
	env, _ := json.Marshal(map[string]any{"contribution": "larkx", "message": msg})
	_, err := w.h.extensionChannelCall("larkx", channel.MReceive, env)
	return err
}
func ownerCalls(w *channelWorld) int { return len(w.a.got(assistantwire.MethodChannelReceive)) }
func auditSource(w *channelWorld, want string) string {
	for _, row := range w.st.takeAudit() {
		if strings.Contains(row.Action, want) {
			return row.ID
		}
	}
	return ""
}
func TestLarkxGuestEntryWiring(t *testing.T) {
	w, _ := larkxGuestWorld(t)
	if err := larkxEntry(t, w, guestMsg("om_1", ptr(false), guestDesc("om_1"))); err != nil {
		t.Fatal(err)
	}
	if err := larkxEntry(t, w, guestMsg("om_1", ptr(false), guestDesc("om_1"))); err != nil {
		t.Fatal(err)
	}
	if err := larkxEntry(t, w, guestMsg("om_2", ptr(false), map[string]any{"version": 1, "sender_id": "u_stranger", "chat_id": "c", "trigger": "agent", "request_id": "om_2"})); err != nil {
		t.Fatal(err)
	}
	if got := len(w.a.got(assistantwire.MethodLarkxDMGuest)); got != 1 {
		t.Fatalf("guest turns=%d, want 1 (duplicate/stranger must not start another)", got)
	}
	if ownerCalls(w) != 0 {
		t.Fatalf("owner path calls=%d", ownerCalls(w))
	}
	if source := auditSource(w, "larkx_dm_triggered"); source != "larkx" {
		t.Fatalf("audit source=%q, want larkx", source)
	}

	w.h.guestDM = guestdm.NewRegistry(map[string]guestdm.Policy{"larkx": &larkxdm.Service{}})
	assertRestartCallback(t, w, "larkx", "om_1", "guest_dm_enabled")
}
func ptr(b bool) *bool { return &b }
func TestGuestEntryIdentityTable(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name      string
		owner     *bool
		guest     any
		wantOwner int
	}{
		{"owner true", &yes, nil, 1},
		{"owner false no guest", &no, nil, 0}, {"guest no owner", nil, guestDesc("m"), 0},
		{"owner true with guest", &yes, guestDesc("m"), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := larkxGuestWorld(t)
			before := ownerCalls(w)
			err := larkxEntry(t, w, guestMsg("m", tc.owner, tc.guest))
			if got := ownerCalls(w) - before; got != tc.wantOwner {
				t.Fatalf("owner calls=%d want %d err=%v", got, tc.wantOwner, err)
			}
			if tc.wantOwner == 0 && err == nil {
				t.Fatal("identity must be rejected")
			}
		})
	}
}

type recordingGuestPolicy struct {
	mu     sync.Mutex
	calls  int
	host   guestdm.Host
	source map[string]string
}

func (p *recordingGuestPolicy) Receive(_ context.Context, h guestdm.Host, id string, raw json.RawMessage) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	p.host = h
	var m struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &m)
	if m.ID != "" {
		p.source[m.ID] = id
	}
	return true, nil
}
func (p *recordingGuestPolicy) RequestSource(id string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.source[id]
	return c, ok
}
func TestGuestSecondChannelSourceAndReply(t *testing.T) {
	w := newChannelWorld(t)
	policy := &recordingGuestPolicy{source: map[string]string{}}
	registerChannel(t, w, "fakex", "fakexchat", `{"type":"object","properties":{"note":{"type":"string"}}}`,
		map[string]any{"note": "fakex-config"})
	w.h.guestDM = guestdm.NewRegistry(map[string]guestdm.Policy{"fakexchat": policy})
	env, _ := json.Marshal(map[string]any{"contribution": "fakexchat",
		"message": guestMsg("om_x", ptr(false), map[string]any{"version": 2, "sender_id": "u", "chat_id": "c", "trigger": "mention", "request_id": "om_x"})})
	if _, err := w.h.extensionChannelCall("fakex", channel.MReceive, env); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(policy.host.ConfigRaw()), "fakex-config") {
		t.Fatalf("config=%s", policy.host.ConfigRaw())
	}
	sp := channel.SendParams{Ref: "r", Text: "a", ReplyTo: "om_x"}
	if _, err := w.h.channelSendPiece(context.Background(), "otherchat", sp, proto.ToneCardRef{}); err == nil {
		t.Fatal("reply to another channel must be refused while the source is known")
	}
	w.h.guestDM = guestdm.NewRegistry(map[string]guestdm.Policy{"fakexchat": &recordingGuestPolicy{source: map[string]string{}}})
	assertRestartCallback(t, w, "fakexchat", "om_x", "fakex-config")
}
func TestGuestIdentityNeverReachesOwnerRapid(t *testing.T) {
	ids := []string{"chat", "larkx", "fakexchat", "other-chat_2", "x"}
	w := newChannelWorld(t)
	policy := &recordingGuestPolicy{source: map[string]string{}}
	registerChannel(t, w, "ext-0", ids[0], `{"type":"object","properties":{}}`, nil)
	policies := map[string]guestdm.Policy{ids[0]: policy}
	for i, id := range ids[1:] {
		registerChannel(t, w, fmt.Sprintf("ext-%d", i+1), id, `{"type":"object","properties":{}}`, nil)
		policies[id] = policy
	}
	w.h.guestDM = guestdm.NewRegistry(policies)
	env, _ := json.Marshal(map[string]any{"contribution": "examplechat", "message": guestMsg("np", ptr(false), guestDesc("np"))})
	if _, err := w.h.extensionChannelCall("example-chat", channel.MReceive, env); err == nil {
		t.Fatal("guest without policy must be rejected")
	}
	if ownerCalls(w) != 0 {
		t.Fatalf("owner path calls=%d", ownerCalls(w))
	}
	rapid.Check(t, func(rt *rapid.T) {
		ownerState := rapid.SampledFrom([]int{0, 1, 2}).Draw(rt, "owner")
		guestState := rapid.SampledFrom([]int{0, 1, 2, 3}).Draw(rt, "guest")
		owner := []*bool{nil, ptr(true), ptr(false)}[ownerState]
		guest := []any{nil, nil, guestDesc("m"), "bad"}[guestState]
		id := rapid.SampledFrom(ids).Draw(rt, "channel")
		before := ownerCalls(w)
		env, _ := json.Marshal(map[string]any{"contribution": id, "message": guestMsg("m", owner, guest)})
		_, _ = w.h.extensionChannelCall(fmt.Sprintf("ext-%d", slices.Index(ids, id)), channel.MReceive, env)
		got := ownerCalls(w) - before
		if (guestState >= 2 || ownerState == 2) && got != 0 {
			rt.Fatalf("owner path %d calls: owner=%d guest=%d channel=%q", got, ownerState, guestState, id)
		}
	})
}
func assertRestartCallback(t *testing.T, w *channelWorld, want, id, marker string) {
	t.Helper()
	host, err := w.h.guestHostForRequest(id)
	if err != nil {
		t.Fatalf("resolve host: %v", err)
	}
	if host.channelID != want || !strings.Contains(string(host.ConfigRaw()), marker) {
		t.Fatalf("host=%q config=%s", host.channelID, host.ConfigRaw())
	}
	guestdm.Audit(host, assistantwire.LarkxDMGuestAudit{Request: assistantwire.LarkxDMRequestID(id), Action: "sent"})
	if got := auditSource(w, "dm_sent"); got != want {
		t.Fatalf("audit source=%q want %q", got, want)
	}
	sent := ""
	base := w.h.channels.call
	w.h.channels.call = func(ctx context.Context, cid, method string, params, out any) error {
		if method == channel.MSend {
			sent = cid
		}
		return base(ctx, cid, method, params, out)
	}
	if err := host.SendWorkspaceAnswer(context.Background(), "c", id, "text"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.h.channelSendPiece(context.Background(), "", channel.SendParams{Ref: "r", Text: "a", ReplyTo: id}, proto.ToneCardRef{}); err != nil {
		t.Fatal(err)
	}
	if sent != want {
		t.Fatalf("sent on %q want %q", sent, want)
	}
}
