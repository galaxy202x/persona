// Package voice owns the Hub's voice-specific rules and the live voice-call state. Nothing outside
// this package can mutate the call registry or read its origin-device context key; the root Hub only
// starts/ends a tracked call and asks whether a request is attributable to a verified device.
//
// Live voice call origin attribution (#32282):
//
// When a paired user device holds an active WebSocket to a voice extension (/api/v1/extensions/{id}/ws),
// the voice extension relays the user's spoken delegations to the main conversation using its own hub
// credential (the hub's master token for the built-in voice extension, or an extension token for a
// marketplace/relayed voice package). Without attribution, originDeviceID(ctx) is empty and downstream
// connectors such as Ensemble reject personal-agent writes as unattended background tasks.
//
// Security boundary:
//   - Only active WebSocket connections from verified, non-revoked, registered full paired user devices
//     to genuine kind=="voice" extensions are tracked; closing the socket or revoking the device removes
//     the entry immediately.
//   - Only voice delegation sends carrying X-Persona-Voice-Origin-Device from either the exact voice
//     extension holding that live socket (roleExtension) or the hub's master token while the default
//     manager's voice extension holds that live socket (built-in voice) receive the paired origin_device_id.
//   - Scheduled tasks, supervision turns, non-voice extensions, pairing codes, revoked devices, ended
//     calls, continuous meeting calls, and forwarded member-local master calls never receive it.
//   - personSent(ctx) / Human is intentionally NOT elevated, so voice never bypasses Human-only gates
//     (secret handoff, Always rules, outbound screen approval).
//
//persona:layer library
package voice

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

const (
	// Kind is the extension kind the voice rules recognize (the manifest kind and channel prefix).
	Kind = "voice"
	// RoleFull and RoleExtension are the authenticated principal roles voice attribution accepts.
	RoleFull      = "full"
	RoleExtension = "extension"
)

// Caller is the authenticated identity facts the voice attribution rules need. The root Hub maps its
// principal into this value through NewCaller; the fields stay unexported so only this package applies
// the voice rules to them.
type Caller struct {
	registeredDevice bool
	role             string
	id               string
	pairHash         string
	extension        string
	manager          string
}

// NewCaller builds the identity facts the voice rules need from a hub principal.
func NewCaller(role, id, pairHash, extension, manager string, registeredDevice bool) Caller {
	return Caller{
		registeredDevice: registeredDevice,
		role:             role,
		id:               id,
		pairHash:         pairHash,
		extension:        extension,
		manager:          manager,
	}
}

type callKey struct {
	manager  string
	extID    string
	deviceID string
}

// Calls is the set of active live voice WebSocket calls. Its fields are unexported so only this
// package can change the registry. The zero value is ready to use.
type Calls struct {
	mu     sync.Mutex
	counts map[callKey]int
}

func (c *Calls) add(manager, extID, deviceID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		c.counts = map[callKey]int{}
	}
	c.counts[callKey{manager: manager, extID: extID, deviceID: deviceID}]++
}

func (c *Calls) remove(manager, extID, deviceID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := callKey{manager: manager, extID: extID, deviceID: deviceID}
	if n := c.counts[k]; n <= 1 {
		delete(c.counts, k)
	} else {
		c.counts[k] = n - 1
	}
}

func (c *Calls) has(manager, extID, deviceID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts[callKey{manager: manager, extID: extID, deviceID: deviceID}] > 0
}

func (c *Calls) hasForManager(manager, deviceID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, n := range c.counts {
		if n > 0 && k.manager == manager && k.deviceID == deviceID {
			return true
		}
	}
	return false
}

// IsExtension reports whether extID on manager is a genuine kind=="voice" extension according to the
// manager's extension report. Older managers that do not declare VoiceExtensions fall back to matching
// only the built-in id "voice".
func IsExtension(report *extwire.Report, extID string) bool {
	if extID == "" {
		return false
	}
	if report != nil && report.VoiceExtensionsDeclared {
		return slices.Contains(report.VoiceExtensions, extID)
	}
	return extID == Kind
}

// Track records an active voice WebSocket call for a verified, non-revoked registered full paired user
// device and returns a cleanup function called when the proxied socket ends. It returns a no-op cleanup
// when the request is not a voice WebSocket or the caller does not qualify; nothing is tracked then.
func (c *Calls) Track(r *http.Request, managerID string, caller Caller, report *extwire.Report, revoked func(string) bool) func() {
	noop := func() {}
	if r == nil || r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return noop
	}
	extID, leaf, ok := extwire.VoiceExtensionPath(r.URL.Path)
	if !ok || leaf != "ws" || !IsExtension(report, extID) {
		return noop
	}
	if !caller.registeredDevice || caller.role != RoleFull || caller.id == "" ||
		caller.pairHash != "" || caller.extension != "" || revoked(caller.id) {
		return noop
	}
	devID := SanitizeDevice(caller.id)
	if devID == "" {
		return noop
	}
	c.add(managerID, extID, devID)
	var once sync.Once
	return func() {
		once.Do(func() {
			c.remove(managerID, extID, devID)
		})
	}
}

// SanitizeDevice trims and validates a claimed origin device id.
func SanitizeDevice(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 128 || strings.Contains(s, ",") {
		return ""
	}
	if strings.HasPrefix(s, "pair_") || strings.HasPrefix(s, "extension:") {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] >= 0x7f {
			return ""
		}
	}
	return s
}

// HeaderValues returns every X-Persona-Voice-Origin-Device header value in canonical header order.
func HeaderValues(h http.Header) []string {
	var vals []string
	for k, v := range h {
		if strings.EqualFold(k, extwire.HeaderVoiceOriginDevice) {
			vals = append(vals, v...)
		}
	}
	return vals
}

// VerifyInput carries the generic identity facts the hub resolves around a voice request. Its fields are
// unexported; the root Hub builds it with NewVerifyInput.
type VerifyInput struct {
	forwardedLocal      bool
	authenticatedDevice string
	caller              Caller
	revoked             func(deviceID string) bool
}

// NewVerifyInput builds the request facts Verify needs.
func NewVerifyInput(forwardedLocal bool, authenticatedDevice string, caller Caller, revoked func(string) bool) VerifyInput {
	return VerifyInput{
		forwardedLocal:      forwardedLocal,
		authenticatedDevice: authenticatedDevice,
		caller:              caller,
		revoked:             revoked,
	}
}

// Verify validates X-Persona-Voice-Origin-Device against the active live voice WebSockets and caller
// principal. Returns "" whenever the claim is absent, malformed, revoked, or not backed by a live voice
// call belonging to the caller.
func (c *Calls) Verify(r *http.Request, in VerifyInput) string {
	if r == nil || in.forwardedLocal {
		return ""
	}
	if in.authenticatedDevice != "" {
		return "" // a paired device always keeps its own authenticated identity
	}
	vals := HeaderValues(r.Header)
	if len(vals) != 1 {
		return ""
	}
	dev := SanitizeDevice(vals[0])
	if dev == "" || in.revoked(dev) {
		return ""
	}
	switch {
	case in.caller.role == RoleExtension:
		if in.caller.extension == "" || in.caller.manager == "" {
			return ""
		}
		if c.has(in.caller.manager, in.caller.extension, dev) {
			return dev
		}
	case in.caller.role == RoleFull && in.caller.id == "" && in.caller.pairHash == "" && in.caller.extension == "":
		if c.hasForManager(assistantwire.AssistantID, dev) {
			return dev
		}
	}
	return ""
}

type deviceKey struct{}

// WithDevice attaches the verified device id to ctx for downstream identity resolution.
func WithDevice(ctx context.Context, deviceID string) context.Context {
	return context.WithValue(ctx, deviceKey{}, deviceID)
}

// DeviceFromContext returns the device id attached by WithDevice, or "". The context key is unexported,
// so only this package can attach or read it.
func DeviceFromContext(ctx context.Context) string {
	dev, _ := ctx.Value(deviceKey{}).(string)
	return dev
}
