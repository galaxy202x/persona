package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The primary device for phone calls (docs/apple/phone-tools.md "Which device takes a call"): the owner picks one of
// the paired devices that offer phone tools in Settings › Devices, and phone_* calls go to it first instead of to
// whichever connected device was active last. It is a choice about the hub's own phone transport (where a tool call
// is sent, which device a silent push wakes), so it lives in the hub's settings, one value for all clients. With none
// chosen (Automatic) every call goes where it went before.

// phoneDeviceHints snapshots per-device OS and push kind hints outside h.mu so routing and wake helpers never acquire
// h.apps.mu or h.push.mu while holding h.mu (h.push callbacks may take h.mu).
type phoneDeviceHints struct {
	appsOS  map[string]string
	pushPad map[string]bool
}

func (h *Hub) phoneDeviceHints() (hints phoneDeviceHints) {
	h.apps.mu.Lock()
	if !h.apps.loaded {
		ctx, cancel := context.WithTimeout(context.Background(), helloStoreTimeout)
		h.loadClientAppsLocked(ctx)
		cancel()
	}
	hints.appsOS = taskcaps.AppsOS(h.apps.byCred)
	h.apps.mu.Unlock()
	if h.push != nil {
		h.push.mu.Lock()
		hints.pushPad = taskcaps.PushIPads(h.push.devices)
		h.push.mu.Unlock()
	}
	return hints
}

// clientOSLocked is c's best known OS name. The caller holds h.mu, here and in the three below.
func (h *Hub) clientOSLocked(c *client, hints phoneDeviceHints) string {
	return taskcaps.DeviceOS(c.osName(), c.device, h.clientOS, hints.appsOS)
}

// isClientIPadLocked reports whether a connected client is an iPadOS device.
func (h *Hub) isClientIPadLocked(c *client, hints phoneDeviceHints) bool {
	return taskcaps.IsIPad(h.clientOSLocked(c, hints), hints.pushPad, c.phoneID, c.pushDevice, c.device)
}

// isRegIPadLocked reports whether a stored phone tool registration belongs to an iPadOS device.
func (h *Hub) isRegIPadLocked(r db.PhoneToolRegistration, hints phoneDeviceHints) bool {
	return taskcaps.IsIPad(taskcaps.DeviceOS("", r.CredentialID, h.clientOS, hints.appsOS), hints.pushPad, r.DeviceID, r.CredentialID)
}

// isRegIOSPhoneLocked reports whether a stored phone tool registration belongs to an iOS (iPhone) device.
func (h *Hub) isRegIOSPhoneLocked(r db.PhoneToolRegistration, hints phoneDeviceHints) bool {
	return !h.isRegIPadLocked(r, hints) && taskcaps.IsIOSPhoneOSName(taskcaps.DeviceOS("", r.CredentialID, h.clientOS, hints.appsOS))
}

// onlyIPadConnected is the connected iPad's name when an iPad is connected and the hub knows of no other phone (iPhone
// or Android), connected or not.
func (h *Hub) onlyIPadConnected() (string, bool) {
	hints := h.phoneDeviceHints()
	h.mu.Lock()
	defer h.mu.Unlock()
	ipad := h.phoneClientMatchingLocked("", "", hints, false, false)
	if ipad == nil || h.phoneClientMatchingLocked("", "", hints, true, false) != nil {
		return "", false
	}
	for _, r := range h.phoneTools {
		if !h.isRegIPadLocked(r, hints) {
			return "", false
		}
	}
	if taskcaps.KnowsPhone(h.clientOS, h.isDeviceRevoked) || taskcaps.KnowsPhone(hints.appsOS, h.isDeviceRevoked) {
		return "", false
	}
	return ipad.name, true
}

// phonePrimaryKey is the hub's setting that holds the chosen primary device.
const phonePrimaryKey = "phone.primary"

// phonePrimary is the chosen primary device: its credential, and the name that credential had when it was chosen (for
// what the model is told). The zero value is Automatic.
type phonePrimary struct {
	CredentialID string `json:"credential_id"`
	Name         string `json:"name,omitempty"`
}

// phonePrimaryView is the phone object of GET /api/v1/auth/tokens and the answer of PUT /api/v1/phone/primary. The
// wire record moved to hub/httpauth with the token list route (H11, #34788); this alias keeps the root phone
// routes and their white-box tests on the old name.
type phonePrimaryView = httpauth.PhonePrimaryView

// loadPhonePrimary reads the chosen primary device at start.
func (h *Hub) loadPhonePrimary(ctx context.Context) {
	if h.store == nil {
		return
	}
	var p phonePrimary
	if _, err := h.store.Setting(ctx, phonePrimaryKey, &p); err != nil {
		h.logf("load the primary device for phone calls: %v", err)
		return
	}
	h.mu.Lock()
	h.primaryPhone = p
	h.mu.Unlock()
}

// primaryPhoneLocked is the chosen primary device's credential while the hub knows the device (connected, or with a
// registration; revoking a credential drops both, revoked()), and whether it offers tool ("" any tool). Connected, that
// is what its app offers now: a registration is written after the connection learns the tools, and a failed write
// leaves it behind. Away, it is its latest registration (an older app's, kept under the credential itself, may be left
// beside it). A primary device that does not offer the tool (that data source is off there, or the tool is another
// platform's, or it is an iPad and the tool skips those) leaves the call to the automatic order. The
// caller holds h.mu.
func (h *Hub) primaryPhoneLocked(tool string, hints phoneDeviceHints) (credential string, offers bool) {
	id := h.primaryPhone.CredentialID
	if id == "" {
		return "", false
	}
	skipIPad := taskcaps.PhoneToolSkipsIPad(tool)
	if c := h.phoneClientMatchingLocked("", id, hints, false, false); c != nil {
		if skipIPad && h.isClientIPadLocked(c, hints) {
			return id, false
		}
		return id, tool == "" || c.phoneToolNames[tool]
	}
	var latest *db.PhoneToolRegistration
	for _, r := range h.phoneTools {
		if r.CredentialID == id && (latest == nil || r.UpdatedAt.After(latest.UpdatedAt)) {
			latest = &r
		}
	}
	if latest == nil {
		return "", false
	}
	if skipIPad && h.isRegIPadLocked(*latest, hints) {
		return id, false
	}
	for _, t := range latest.Tools {
		if tool == "" || t.Name == tool {
			return id, true
		}
	}
	return id, false
}

// primaryPhoneFor is primaryPhoneLocked under h.mu, with the primary device's name for what the model is told.
func (h *Hub) primaryPhoneFor(tool string) (credential, name string, offers bool) {
	return h.primaryPhoneForWithHints(tool, h.phoneDeviceHints())
}

func (h *Hub) primaryPhoneForWithHints(tool string, hints phoneDeviceHints) (credential, name string, offers bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	credential, offers = h.primaryPhoneLocked(tool, hints)
	return credential, h.primaryPhone.Name, offers
}

// phoneClientMatchingLocked is the connected phone that takes tool ("" any): only credential's connections when it is
// not empty; real devices before simulators, optionally skipping iPadOS and preferring iOS,
// then the one that sent a message last. The caller holds h.mu.
func (h *Hub) phoneClientMatchingLocked(tool, credential string, hints phoneDeviceHints, skipIPad, preferIOS bool) *client {
	var best *client
	bestIOS := false
	for c := range h.clients {
		select {
		case <-c.done:
			continue
		default:
		}
		if !c.phone || (tool != "" && !c.phoneToolNames[tool]) || (credential != "" && c.device != credential) {
			continue
		}
		if skipIPad && h.isClientIPadLocked(c, hints) {
			continue
		}
		ios := preferIOS && !h.isClientIPadLocked(c, hints) && taskcaps.IsIOSPhoneOSName(h.clientOSLocked(c, hints))
		if best == nil ||
			(best.sim && !c.sim) ||
			(best.sim == c.sim && preferIOS && ios != bestIOS && ios) ||
			(best.sim == c.sim && (!preferIOS || ios == bestIOS) &&
				(c.activeAt.After(best.activeAt) || (c.activeAt.Equal(best.activeAt) && c.since.After(best.since)))) {
			best = c
			bestIOS = ios
		}
	}
	return best
}

// phoneClientLocked is the connected phone that takes tool ("" any): only credential's connections when it is not
// empty; tools that skip iPads prefer iOS; real devices before simulators, then the one active last.
// The caller holds h.mu.
func (h *Hub) phoneClientLocked(tool, credential string, hints phoneDeviceHints) *client {
	skipIPad := taskcaps.PhoneToolSkipsIPad(tool)
	return h.phoneClientMatchingLocked(tool, credential, hints, skipIPad, skipIPad)
}

// phoneClientOf is phoneClientLocked under h.mu: credential's connection, or with credential "" the automatic order.
func (h *Hub) phoneClientOf(tool, credential string) *client {
	hints := h.phoneDeviceHints()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.phoneClientLocked(tool, credential, hints)
}

// phoneClientPreferring is the connected phone that takes tool: primary's connection while it has one, else the
// automatic order. Unlike phoneClient it does not read the setting again, so one call keeps the primary it started with.
func (h *Hub) phoneClientPreferring(tool, primary string) *client {
	return h.phoneClientPreferringWithHints(tool, primary, h.phoneDeviceHints())
}

func (h *Hub) phoneClientPreferringWithHints(tool, primary string, hints phoneDeviceHints) *client {
	h.mu.Lock()
	defer h.mu.Unlock()
	if primary != "" {
		if c := h.phoneClientLocked(tool, primary, hints); c != nil {
			return c
		}
	}
	return h.phoneClientLocked(tool, "", hints)
}

// queuedWriteClient is where a queued write is delivered: the primary device when one is chosen and offers the tool
// (queued writes wait for it, even while another device is connected), otherwise the automatic order.
func (h *Hub) queuedWriteClient(tool string) *client {
	hints := h.phoneDeviceHints()
	h.mu.Lock()
	defer h.mu.Unlock()
	if primary, offers := h.primaryPhoneLocked(tool, hints); offers {
		return h.phoneClientLocked(tool, primary, hints)
	}
	return h.phoneClientLocked(tool, "", hints)
}

// phonePrimaryView is what Settings › Devices reads: tokens are the hub's credentials, revoked ones included, and a
// primary device whose credential is gone shows as Automatic.
func (h *Hub) phonePrimaryView(tokens []db.DeviceToken) phonePrimaryView {
	active := map[string]bool{}
	for _, t := range tokens {
		if t.RevokedAt == nil {
			active[t.ID] = true
		}
	}
	view := phonePrimaryView{Candidates: []string{}}
	h.mu.Lock()
	for _, r := range h.phoneTools {
		if r.CredentialID != "" && len(r.Tools) > 0 && active[r.CredentialID] && !slices.Contains(view.Candidates, r.CredentialID) {
			view.Candidates = append(view.Candidates, r.CredentialID)
		}
	}
	if id := h.primaryPhone.CredentialID; active[id] {
		view.Primary = id
	}
	h.mu.Unlock()
	slices.Sort(view.Candidates)
	return view
}

// phonePrimaryRoutes mounts PUT /api/v1/phone/primary in httpauth at the same register point in
// registerAPIRoutes as before (full credentials only: an answer-only device puts nothing but its
// widgets, allowed()). The root keeps the setting, candidate view and queued-write wake.
func (h *Hub) phonePrimaryRoutes(api *http.ServeMux) {
	httpauth.RegisterPhonePrimaryRoutes(api, h.phonePrimaryDeps())
}

func (h *Hub) phonePrimaryDeps() httpauth.PhonePrimaryDeps {
	return httpauth.PhonePrimaryDeps{Choose: h.choosePhonePrimary}
}

// choosePhonePrimary validates the already-trimmed credential against the active phone-offering
// devices, persists it and returns the view to answer. The HTTP decoding and status mapping live in
// httpauth.
func (h *Hub) choosePhonePrimary(ctx context.Context, id string) (phonePrimaryView, error) {
	if h.store == nil {
		return phonePrimaryView{}, httpauth.ErrNoDatabase
	}
	// One choice written at a time, so the setting and what calls read agree on the last one. Not under h.mu:
	// the hub's global lock never waits on the database (#5358).
	h.primaryPhoneMu.Lock()
	defer h.primaryPhoneMu.Unlock()
	tokens, err := h.store.DeviceTokens(ctx)
	if err != nil {
		return phonePrimaryView{}, err
	}
	var next phonePrimary
	if id != "" {
		i := slices.IndexFunc(tokens, func(t db.DeviceToken) bool { return t.ID == id && t.RevokedAt == nil })
		if i < 0 || !slices.Contains(h.phonePrimaryView(tokens).Candidates, id) {
			return phonePrimaryView{}, httpauth.ErrPhonePrimaryNotCandidate
		}
		next = phonePrimary{CredentialID: id, Name: tokens[i].Name}
	}
	if err := h.store.PutSetting(ctx, phonePrimaryKey, next); err != nil {
		return phonePrimaryView{}, err
	}
	h.mu.Lock()
	h.primaryPhone = next
	h.mu.Unlock()
	h.wakePhoneWrites() // writes queued for the previous choice may go now
	return h.phonePrimaryView(tokens), nil
}

// withStandInNote tells the model which device answered when a primary device is chosen and another one took the
// call. A result that is one JSON object gets the note as its device_note field, so what reads that object (the map
// and quick-result cards, which see the result's text blocks joined) still parses it; any other result gets the note
// as a text block of its own after the result.
func withStandInNote(r proto.ToolResult, device, primary string) proto.ToolResult {
	note := prompts.RenderPhoneStandIn(prompts.PhoneStandIn{Device: device, Primary: primary})
	r.Content = slices.Clone(r.Content)
	text := -1
	for i, c := range r.Content {
		if c.Type == "text" {
			if text >= 0 { // two text blocks never parse as one object
				text = -1
				break
			}
			text = i
		}
	}
	if text >= 0 {
		var object map[string]json.RawMessage
		if json.Unmarshal([]byte(r.Content[text].Text), &object) == nil && object != nil {
			object["device_note"], _ = json.Marshal(note)
			if b, err := json.Marshal(object); err == nil {
				r.Content[text].Text = string(b)
				return r
			}
		}
	}
	// TextResult builds the block in the proto package (see compat.AnnotatePhoneToolResult).
	r.Content = append(r.Content, proto.TextResult(note, false).Content...)
	return r
}

// standInName is how the model is told about a device that answered: the name it gave itself, else its platform
// ("" leaves the template's own words).
func (h *Hub) standInName(c *client) string {
	h.mu.Lock()
	name := strings.TrimSpace(c.name)
	h.mu.Unlock()
	if name != "" {
		return name
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.TrimSpace(c.meta.Platform)
}
