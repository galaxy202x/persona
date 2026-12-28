package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type rotationOriginPreset struct {
	raw    string
	origin string
	host   string
}

type rotationDevicePreset struct {
	raw string
	set map[string]struct{}
}

type rotationModelKey struct {
	origin  string
	timeout time.Duration
	digest  [32]byte
}

func newRotationModelKey(origin, mode, key string, timeout int) rotationModelKey {
	return rotationModelKey{
		origin:  origin,
		timeout: time.Duration(timeout) * time.Second,
		digest:  sha256.Sum256([]byte(mode + "\x00" + key)),
	}
}

type rotationModel struct {
	ready    bool
	apiKey   string
	mode     string
	timeout  int
	origin   rotationOriginPreset
	devices  rotationDevicePreset
	openAI   bool
	keyState apiKeyState
	key      rotationModelKey
}

type rotationRequestVariant struct {
	role   string
	device string
	dup    bool
}

type rotationCoverage struct {
	validInits          int
	failedMalformed     int
	failedNil           int
	invalidConfigInits  int
	keyRotations        int
	authModeRotations   int
	originRotations     int
	timeoutRotations    int
	reuseHits           int
	requests200         int
	requests403Role     int
	requests403Device   int
	requests503         int
	deviceDupDenied     int
	masterAllowed       int
	staleFenceIgnored   int
	currentFenceRetires int
	explicitCloses      int
	failedRetire        int
	statusRenders       int
	readyRenders        int
	unreadyRenders      int
}

var (
	rotationOrigins = []rotationOriginPreset{
		{raw: "https://alpha.example.com/v1", origin: "https://alpha.example.com", host: "alpha.example.com"},
		{raw: "https://beta.example.com/proxy/v1", origin: "https://beta.example.com", host: "beta.example.com"},
		{raw: "http://alpha.example.com:8443/v1", origin: "http://alpha.example.com:8443", host: "alpha.example.com:8443"},
	}
	rotationDevices = []rotationDevicePreset{
		{raw: "", set: nil},
		{raw: "device-1, device-2", set: map[string]struct{}{"device-1": {}, "device-2": {}}},
		{raw: "master", set: map[string]struct{}{"master": {}}},
		{raw: "device-1", set: map[string]struct{}{"device-1": {}}},
	}
	rotationKeys     = []string{"sk-rot-a", "sk-rot-b"}
	rotationModes    = []string{"x-api-key", "bearer"}
	rotationTimeouts = []int{15, 45, 300}
	rotationSecrets  = []string{"sk-rot-a", "sk-rot-b", "sk-bad", "sk-never-active"}
)

type rotationInvalidCase struct {
	name           string
	cfg            Config
	key            string
	reasonContains string
	keyState       apiKeyState
	apiKey         string
	mode           string
	timeout        int
}

var rotationInvalidCases = []rotationInvalidCase{
	{
		name:           "timeout below minimum",
		cfg:            Config{UpstreamBaseURL: "https://alpha.example.com/v1", UpstreamTimeoutSeconds: 9},
		key:            "sk-rot-a",
		reasonContains: "upstream_timeout_seconds",
		keyState:       apiKeyValid,
		apiKey:         "sk-rot-a",
		mode:           "x-api-key",
		timeout:        9,
	},
	{
		name:           "ftp scheme",
		cfg:            Config{UpstreamBaseURL: "ftp://alpha.example.com"},
		key:            "sk-rot-a",
		reasonContains: "must use http or https",
		keyState:       apiKeyValid,
		apiKey:         "sk-rot-a",
		mode:           "x-api-key",
		timeout:        300,
	},
	{
		name:           "bad key",
		cfg:            Config{UpstreamBaseURL: "https://alpha.example.com/v1"},
		key:            "sk-bad\nkey",
		reasonContains: "invalid header characters",
		keyState:       apiKeyInvalid,
		apiKey:         "",
		mode:           "x-api-key",
		timeout:        300,
	},
	{
		name:           "bad auth mode",
		cfg:            Config{UpstreamBaseURL: "https://alpha.example.com/v1", AuthMode: "bogus"},
		key:            "",
		reasonContains: "auth_mode",
		keyState:       apiKeyMissing,
		apiKey:         "",
		mode:           "bogus",
		timeout:        300,
	},
	{
		name:           "missing url",
		cfg:            Config{},
		key:            "sk-rot-a",
		reasonContains: "upstream_base_url is not set",
		keyState:       apiKeyValid,
		apiKey:         "sk-rot-a",
		mode:           "x-api-key",
		timeout:        300,
	},
}

type rotationHarness struct {
	t           *testing.T
	seed        int
	a           *app
	created     []*trackedTransport
	current     *trackedTransport
	currentKey  rotationModelKey
	retired     map[int]bool
	nextID      int
	gens        []uint64
	expectedGen uint64
	m           rotationModel
	cover       rotationCoverage
	requests    int
}

func newRotationHarness(t *testing.T, seed int) *rotationHarness {
	t.Helper()
	h := &rotationHarness{t: t, seed: seed, a: newApp(), retired: map[int]bool{}}
	h.a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
		h.nextID++
		tr := &trackedTransport{id: h.nextID, timeout: timeout}
		h.created = append(h.created, tr)
		return tr
	}
	return h
}

func (h *rotationHarness) retireIfStale(newReady bool, newKey rotationModelKey) {
	if h.current != nil && (!newReady || h.currentKey != newKey) {
		h.retired[h.current.id] = true
		h.current = nil
	}
}

func (h *rotationHarness) checkSnapshot(stage string) {
	h.t.Helper()
	snap := h.a.current()
	if snap == nil {
		h.t.Fatalf("%s: snapshot is nil", stage)
	}
	if snap.ready != h.m.ready {
		h.t.Fatalf("%s: ready=%v want %v reason=%q", stage, snap.ready, h.m.ready, snap.reason)
	}
	if snap.apiKey != h.m.apiKey {
		h.t.Fatalf("%s: apiKey=%q want %q", stage, snap.apiKey, h.m.apiKey)
	}
	if snap.keyState != h.m.keyState {
		h.t.Fatalf("%s: keyState=%v want %v", stage, snap.keyState, h.m.keyState)
	}
	if snap.cfg.AuthMode != h.m.mode {
		h.t.Fatalf("%s: auth mode=%q want %q", stage, snap.cfg.AuthMode, h.m.mode)
	}
	if snap.cfg.UpstreamTimeoutSeconds != h.m.timeout {
		h.t.Fatalf("%s: timeout=%d want %d", stage, snap.cfg.UpstreamTimeoutSeconds, h.m.timeout)
	}
	if snap.cfg.EnableOpenAIRoutes != h.m.openAI {
		h.t.Fatalf("%s: openAI=%v want %v", stage, snap.cfg.EnableOpenAIRoutes, h.m.openAI)
	}
	if h.m.ready {
		if snap.base == nil || snap.base.Host != h.m.origin.host {
			h.t.Fatalf("%s: base host=%v want %q", stage, snap.base, h.m.origin.host)
		}
		if snap.reason != "" {
			h.t.Fatalf("%s: ready snapshot has reason %q", stage, snap.reason)
		}
		if len(snap.devices) != len(h.m.devices.set) {
			h.t.Fatalf("%s: devices=%v want %v", stage, snap.devices, h.m.devices.set)
		}
		for dev := range h.m.devices.set {
			if _, ok := snap.devices[dev]; !ok {
				h.t.Fatalf("%s: missing device %q in %v", stage, dev, snap.devices)
			}
		}
	} else {
		if snap.base != nil {
			h.t.Fatalf("%s: unready snapshot kept base %v", stage, snap.base)
		}
		if snap.reason == "" {
			h.t.Fatalf("%s: unready snapshot has empty reason", stage)
		}
		if len(snap.devices) != 0 {
			h.t.Fatalf("%s: unready snapshot kept devices %v", stage, snap.devices)
		}
		for _, secret := range rotationSecrets {
			if strings.Contains(snap.reason, secret) {
				h.t.Fatalf("%s: reason leaked %q: %q", stage, secret, snap.reason)
			}
		}
	}
	if h.a.initGen != h.expectedGen {
		h.t.Fatalf("%s: initGen=%d want %d", stage, h.a.initGen, h.expectedGen)
	}
}

func (h *rotationHarness) syncPool(stage string) {
	h.t.Helper()
	cur := h.a.relay.pool.current
	if cur == nil {
		if h.current != nil {
			h.t.Fatalf("%s: pool.current=nil but model current=tr#%d", stage, h.current.id)
		}
		return
	}
	if h.current == nil {
		h.t.Fatalf("%s: pool.current set but model current=nil", stage)
	}
	tr, ok := cur.transport.(*trackedTransport)
	if !ok || tr.id != h.current.id {
		h.t.Fatalf("%s: pool.current transport mismatch", stage)
	}
	if cur.key.origin != h.currentKey.origin ||
		cur.key.timeout != h.currentKey.timeout ||
		cur.key.authDigest != h.currentKey.digest {
		h.t.Fatalf("%s: pool key mismatch: %+v vs %+v", stage, cur.key, h.currentKey)
	}
	if cur.active != 0 {
		h.t.Fatalf("%s: pool entry active=%d want 0", stage, cur.active)
	}
}

func (h *rotationHarness) initPreset(stage string, op rotationOriginPreset, mode, key string, timeout int, dev rotationDevicePreset, openAI bool) {
	h.t.Helper()
	cfgJSON, err := json.Marshal(Config{
		UpstreamBaseURL:        op.raw,
		AuthMode:               mode,
		AllowedDevices:         dev.raw,
		EnableOpenAIRoutes:     openAI,
		UpstreamTimeoutSeconds: timeout,
	})
	if err != nil {
		h.t.Fatalf("%s: marshal config: %v", stage, err)
	}
	if _, err := h.a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgJSON,
		Secrets: map[string]string{"upstream_api_key": key},
		Hub:     wire.HubInfo{URL: "https://hub.example.com"},
	}}, nil); err != nil {
		h.t.Fatalf("%s: valid init failed: %v", stage, err)
	}
	newKey := newRotationModelKey(op.origin, mode, key, timeout)
	if h.m.ready {
		sameOrigin := h.m.origin.origin == op.origin
		sameMode := h.m.mode == mode
		sameKey := h.m.apiKey == key
		sameTimeout := h.m.timeout == timeout
		switch {
		case sameOrigin && sameMode && sameKey && sameTimeout:
			h.cover.reuseHits++
		case sameOrigin && sameMode && sameTimeout && !sameKey:
			h.cover.keyRotations++
		case sameOrigin && sameTimeout && sameKey && !sameMode:
			h.cover.authModeRotations++
		case !sameOrigin && sameMode && sameTimeout && sameKey:
			h.cover.originRotations++
		case sameOrigin && sameMode && sameKey && !sameTimeout:
			h.cover.timeoutRotations++
		}
	}
	h.retireIfStale(true, newKey)
	h.m = rotationModel{
		ready:    true,
		apiKey:   key,
		mode:     mode,
		timeout:  timeout,
		origin:   op,
		devices:  dev,
		openAI:   openAI,
		keyState: apiKeyValid,
		key:      newKey,
	}
	h.expectedGen++
	h.cover.validInits++
	h.checkSnapshot(stage)
	h.syncPool(stage)
	h.gens = append(h.gens, h.a.initGen)
}

func (h *rotationHarness) initFailed(stage string, nilInit bool) {
	h.t.Helper()
	var in *ext.Init
	if !nilInit {
		in = &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"upstream_timeout_seconds":"not-a-number"}`),
			Secrets: map[string]string{"upstream_api_key": "sk-never-active"},
		}}
	}
	if _, err := h.a.init(context.Background(), in, nil); err == nil {
		h.t.Fatalf("%s: failed init unexpectedly succeeded", stage)
	}
	hadCurrent := h.current != nil
	h.retireIfStale(false, rotationModelKey{})
	if hadCurrent {
		h.cover.failedRetire++
	}
	h.m = rotationModel{
		ready:    false,
		apiKey:   "",
		mode:     defaultAuthMode,
		timeout:  defaultTimeoutSecs,
		keyState: apiKeyMissing,
	}
	h.expectedGen++
	if nilInit {
		h.cover.failedNil++
	} else {
		h.cover.failedMalformed++
	}
	h.checkSnapshot(stage)
	h.syncPool(stage)
	h.gens = append(h.gens, h.a.initGen)
}

func (h *rotationHarness) initInvalidConfig(stage string, idx int) {
	h.t.Helper()
	ic := rotationInvalidCases[idx%len(rotationInvalidCases)]
	cfgJSON, err := json.Marshal(ic.cfg)
	if err != nil {
		h.t.Fatalf("%s: marshal config: %v", stage, err)
	}
	if _, err := h.a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgJSON,
		Secrets: map[string]string{"upstream_api_key": ic.key},
		Hub:     wire.HubInfo{URL: "https://hub.example.com"},
	}}, nil); err != nil {
		h.t.Fatalf("%s: valid JSON config returned error: %v", stage, err)
	}
	h.retireIfStale(false, rotationModelKey{})
	h.m = rotationModel{
		ready:    false,
		apiKey:   ic.apiKey,
		mode:     ic.mode,
		timeout:  ic.timeout,
		keyState: ic.keyState,
	}
	h.expectedGen++
	h.cover.invalidConfigInits++
	snap := h.a.current()
	if snap == nil || snap.ready || !strings.Contains(snap.reason, ic.reasonContains) {
		h.t.Fatalf("%s: unexpected invalid snapshot: %+v", stage, snap)
	}
	h.checkSnapshot(stage)
	h.syncPool(stage)
	h.gens = append(h.gens, h.a.initGen)
}

func (h *rotationHarness) request(stage string, v rotationRequestVariant) {
	h.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(anthropicBody))
	if v.role != "" {
		req.Header.Set(HeaderRole, v.role)
	}
	if v.dup {
		req.Header.Add(HeaderDevice, "device-1")
		req.Header.Add(HeaderDevice, "device-2")
	} else if v.device != "" {
		req.Header.Set(HeaderDevice, v.device)
	}

	roleOK := v.role == "full"
	deviceOK := true
	expected := http.StatusOK
	if !roleOK {
		expected = http.StatusForbidden
		h.cover.requests403Role++
	} else if len(h.m.devices.set) > 0 {
		if v.dup {
			deviceOK = false
			expected = http.StatusForbidden
			h.cover.deviceDupDenied++
		} else {
			dev := v.device
			if dev == "" {
				dev = masterDevice
			}
			if _, ok := h.m.devices.set[dev]; !ok {
				deviceOK = false
				expected = http.StatusForbidden
				h.cover.requests403Device++
			} else if dev == masterDevice {
				h.cover.masterAllowed++
			}
		}
	}
	if roleOK && deviceOK && !h.m.ready {
		expected = http.StatusServiceUnavailable
	}

	beforeCreated := len(h.created)
	totalBefore, deniedBefore, ueBefore := h.a.counts.snapshot()
	rec := serveRecorder(h.a.relay, req)
	if rec.Code != expected {
		h.t.Fatalf("%s: status=%d want %d body=%s", stage, rec.Code, expected, rec.Body.String())
	}
	totalAfter, deniedAfter, ueAfter := h.a.counts.snapshot()
	wantDenied := int64(0)
	if expected == http.StatusForbidden {
		wantDenied = 1
	}
	if totalAfter != totalBefore+1 || deniedAfter != deniedBefore+wantDenied || ueAfter != ueBefore {
		h.t.Fatalf("%s: counters total=%d denied=%d upstreamErr=%d, want +1/+%d/+0",
			stage, totalAfter, deniedAfter, ueAfter, wantDenied)
	}
	switch expected {
	case http.StatusOK:
		h.cover.requests200++
		if len(h.created) == beforeCreated+1 {
			h.current = h.created[len(h.created)-1]
			h.currentKey = h.m.key
		} else if len(h.created) != beforeCreated {
			h.t.Fatalf("%s: unexpected transport count %d -> %d", stage, beforeCreated, len(h.created))
		} else if h.current == nil {
			h.t.Fatalf("%s: pool reused without a modeled transport", stage)
		}
		if h.a.relay.pool.current == nil || h.a.relay.pool.current.transport != h.current {
			h.t.Fatalf("%s: pool did not retain modeled transport", stage)
		}
		if h.current.timeout != time.Duration(h.m.timeout)*time.Second {
			h.t.Fatalf("%s: transport timeout=%v want %v", stage, h.current.timeout, time.Duration(h.m.timeout)*time.Second)
		}
	case http.StatusServiceUnavailable:
		h.cover.requests503++
	}
	if expected != http.StatusOK && len(h.created) != beforeCreated {
		h.t.Fatalf("%s: rejected request created a transport", stage)
	}
	h.requests++
	h.syncPool(stage)
}

func (h *rotationHarness) staleFence(stage string) {
	h.t.Helper()
	if len(h.gens) < 2 {
		return
	}
	stale := h.gens[len(h.gens)-2]
	beforeCreated := len(h.created)
	closesBefore := make(map[int]int, len(h.created))
	for _, tr := range h.created {
		_, closes, _ := tr.snapshot()
		closesBefore[tr.id] = closes
	}
	h.a.closeIdleForGen(stale)
	if len(h.created) != beforeCreated {
		h.t.Fatalf("%s: stale fence created a transport", stage)
	}
	for _, tr := range h.created {
		if _, closes, _ := tr.snapshot(); closes != closesBefore[tr.id] {
			h.t.Fatalf("%s: stale generation %d closed live transport #%d (%d -> %d)",
				stage, stale, tr.id, closesBefore[tr.id], closes)
		}
	}
	h.cover.staleFenceIgnored++
	h.syncPool(stage)
}

func (h *rotationHarness) currentFence(stage string) {
	h.t.Helper()
	h.a.closeIdleForGen(h.a.initGen)
	if h.a.relay.pool.current != nil {
		h.t.Fatalf("%s: current fence did not detach pool transport", stage)
	}
	if h.current != nil {
		h.retired[h.current.id] = true
		h.current = nil
		h.cover.currentFenceRetires++
	}
	h.syncPool(stage)
}

func (h *rotationHarness) explicitClose(stage string) {
	h.t.Helper()
	h.a.relay.CloseIdleConnections()
	if h.a.relay.pool.current != nil {
		h.t.Fatalf("%s: explicit close did not detach pool transport", stage)
	}
	if h.current != nil {
		h.retired[h.current.id] = true
		h.current = nil
		h.cover.explicitCloses++
	}
	h.syncPool(stage)
}

func (h *rotationHarness) status(stage string) {
	h.t.Helper()
	view, err := h.a.renderStatus(context.Background(), nil)
	if err != nil {
		h.t.Fatalf("%s: renderStatus: %v", stage, err)
	}
	if err := wire.CheckView(view); err != nil {
		h.t.Fatalf("%s: CheckView: %v", stage, err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		h.t.Fatalf("%s: marshal view: %v", stage, err)
	}
	text := string(raw)
	for _, secret := range rotationSecrets {
		if strings.Contains(text, secret) {
			h.t.Fatalf("%s: status view leaked %q", stage, secret)
		}
	}
	h.cover.statusRenders++
	if h.m.ready {
		h.cover.readyRenders++
		if !strings.Contains(text, "Ready") ||
			!strings.Contains(text, h.m.origin.host) ||
			!strings.Contains(text, h.m.mode) {
			h.t.Fatalf("%s: ready view missing expected fields: %s", stage, text)
		}
	} else {
		h.cover.unreadyRenders++
		if !strings.Contains(text, "Not ready") {
			h.t.Fatalf("%s: unready view missing Not ready: %s", stage, text)
		}
	}
}

func (h *rotationHarness) finish() {
	h.t.Helper()
	h.a.relay.CloseIdleConnections()
	if h.a.relay.pool.current != nil {
		h.t.Fatalf("seed %d: pool transport survived final close", h.seed)
	}
	if h.current != nil {
		h.retired[h.current.id] = true
		h.current = nil
	}
	if len(h.created) == 0 {
		h.t.Fatalf("seed %d: no transports created", h.seed)
	}
	for _, tr := range h.created {
		act, closes, closedAfterZero := tr.snapshot()
		if !h.retired[tr.id] {
			h.t.Fatalf("seed %d: tr#%d was never retired", h.seed, tr.id)
		}
		if act != 0 || closes != 1 || !closedAfterZero {
			h.t.Fatalf("seed %d: tr#%d final state active=%d closes=%d closedAfterZero=%v, want 0/1/true",
				h.seed, tr.id, act, closes, closedAfterZero)
		}
	}
}

func (h *rotationHarness) runPrelude() {
	h.t.Helper()
	p0, p1 := rotationOrigins[0], rotationOrigins[1]
	dEmpty, dPair, dMaster := rotationDevices[0], rotationDevices[1], rotationDevices[2]
	keyA, keyB := rotationKeys[0], rotationKeys[1]
	full := rotationRequestVariant{role: "full"}

	h.initPreset("prelude-init-a", p0, "x-api-key", keyA, 15, dEmpty, false)
	h.request("prelude-request-a", full)
	h.status("prelude-status-ready")
	h.initPreset("prelude-reuse", p0, "x-api-key", keyA, 15, dEmpty, false)
	h.request("prelude-request-reuse", full)
	h.initPreset("prelude-key-rotation", p0, "x-api-key", keyB, 15, dEmpty, false)
	h.request("prelude-request-key", full)
	h.initPreset("prelude-mode-rotation", p0, "bearer", keyB, 15, dEmpty, false)
	h.request("prelude-request-mode", full)
	h.initPreset("prelude-origin-rotation", p1, "bearer", keyB, 15, dEmpty, false)
	h.request("prelude-request-origin", full)
	h.initPreset("prelude-timeout-rotation", p1, "bearer", keyB, 45, dEmpty, false)
	h.request("prelude-request-timeout", full)
	h.initPreset("prelude-master", p1, "bearer", keyB, 45, dMaster, true)
	h.request("prelude-request-master", full)
	h.request("prelude-request-device-denied", rotationRequestVariant{role: "full", device: "other"})
	h.request("prelude-request-role-denied", rotationRequestVariant{role: "extension", device: "device-1"})
	h.initPreset("prelude-pair", p1, "bearer", keyB, 45, dPair, true)
	h.request("prelude-request-dup", rotationRequestVariant{role: "full", dup: true})
	h.initPreset("prelude-fence-ready", p1, "bearer", keyB, 45, dEmpty, false)
	h.request("prelude-request-fence", full)
	h.staleFence("prelude-stale-fence")
	h.currentFence("prelude-current-fence")
	h.initPreset("prelude-close-ready", p1, "bearer", keyB, 45, dEmpty, false)
	h.request("prelude-request-close", full)
	h.explicitClose("prelude-explicit-close")
	h.initPreset("prelude-fail-ready", p0, "x-api-key", keyA, 15, dEmpty, false)
	h.request("prelude-request-before-fail", full)
	h.initFailed("prelude-malformed", false)
	h.request("prelude-request-unready", full)
	h.status("prelude-status-unready")
	h.initFailed("prelude-nil", true)
	h.initInvalidConfig("prelude-invalid-config", h.seed)
	h.request("prelude-request-unready-invalid", full)
}

func (h *rotationHarness) randomStep(rng *rand.Rand, step int) {
	op := rng.IntN(9)
	stage := "seed-" + strconv.Itoa(h.seed) + "-step-" + strconv.Itoa(step)
	switch op {
	case 0:
		origin := rotationOrigins[rng.IntN(len(rotationOrigins))]
		mode := rotationModes[rng.IntN(len(rotationModes))]
		key := rotationKeys[rng.IntN(len(rotationKeys))]
		timeout := rotationTimeouts[rng.IntN(len(rotationTimeouts))]
		dev := rotationDevices[rng.IntN(len(rotationDevices))]
		h.initPreset(stage+"-init", origin, mode, key, timeout, dev, rng.IntN(2) == 0)
	case 1:
		h.initFailed(stage+"-malformed", false)
	case 2:
		h.initFailed(stage+"-nil", true)
	case 3:
		h.initInvalidConfig(stage+"-invalid", rng.IntN(len(rotationInvalidCases)))
	case 4:
		role := []string{"full", "full", "extension", ""}[rng.IntN(4)]
		device := []string{"", "device-1", "device-2", "master", "other", "   "}[rng.IntN(6)]
		h.request(stage+"-request", rotationRequestVariant{role: role, device: device, dup: rng.IntN(7) == 0})
	case 5:
		h.staleFence(stage + "-stale-fence")
	case 6:
		h.currentFence(stage + "-current-fence")
	case 7:
		h.explicitClose(stage + "-close")
	default:
		h.status(stage + "-status")
	}
}

func TestAppConfigRotationSeededStateMachineProperty(t *testing.T) {
	const (
		seedCount   = 24
		randomSteps = 90
	)
	if seedCount < 16 {
		t.Fatalf("seedCount=%d must be at least 16", seedCount)
	}
	var total rotationCoverage
	for seed := 1; seed <= seedCount; seed++ {
		h := newRotationHarness(t, seed)
		h.runPrelude()
		rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed)^0x9e3779b97f4a7c15))
		for step := 0; step < randomSteps; step++ {
			h.randomStep(rng, step)
		}
		h.finish()
		if h.cover.validInits == 0 || h.cover.requests200 == 0 || h.cover.requests503 == 0 {
			t.Fatalf("seed %d produced vacuous coverage: %+v", seed, h.cover)
		}
		total.validInits += h.cover.validInits
		total.failedMalformed += h.cover.failedMalformed
		total.failedNil += h.cover.failedNil
		total.invalidConfigInits += h.cover.invalidConfigInits
		total.keyRotations += h.cover.keyRotations
		total.authModeRotations += h.cover.authModeRotations
		total.originRotations += h.cover.originRotations
		total.timeoutRotations += h.cover.timeoutRotations
		total.reuseHits += h.cover.reuseHits
		total.requests200 += h.cover.requests200
		total.requests403Role += h.cover.requests403Role
		total.requests403Device += h.cover.requests403Device
		total.requests503 += h.cover.requests503
		total.deviceDupDenied += h.cover.deviceDupDenied
		total.masterAllowed += h.cover.masterAllowed
		total.staleFenceIgnored += h.cover.staleFenceIgnored
		total.currentFenceRetires += h.cover.currentFenceRetires
		total.explicitCloses += h.cover.explicitCloses
		total.failedRetire += h.cover.failedRetire
		total.statusRenders += h.cover.statusRenders
		total.readyRenders += h.cover.readyRenders
		total.unreadyRenders += h.cover.unreadyRenders
	}

	requireRotationCoverage(t, "validInits", total.validInits, seedCount)
	requireRotationCoverage(t, "failedMalformed", total.failedMalformed, seedCount)
	requireRotationCoverage(t, "failedNil", total.failedNil, seedCount)
	requireRotationCoverage(t, "invalidConfigInits", total.invalidConfigInits, seedCount)
	requireRotationCoverage(t, "keyRotations", total.keyRotations, seedCount)
	requireRotationCoverage(t, "authModeRotations", total.authModeRotations, seedCount)
	requireRotationCoverage(t, "originRotations", total.originRotations, seedCount)
	requireRotationCoverage(t, "timeoutRotations", total.timeoutRotations, seedCount)
	requireRotationCoverage(t, "reuseHits", total.reuseHits, seedCount)
	requireRotationCoverage(t, "requests200", total.requests200, seedCount)
	requireRotationCoverage(t, "requests403Role", total.requests403Role, seedCount)
	requireRotationCoverage(t, "requests403Device", total.requests403Device, seedCount)
	requireRotationCoverage(t, "requests503", total.requests503, seedCount)
	requireRotationCoverage(t, "deviceDupDenied", total.deviceDupDenied, seedCount)
	requireRotationCoverage(t, "masterAllowed", total.masterAllowed, seedCount)
	requireRotationCoverage(t, "staleFenceIgnored", total.staleFenceIgnored, seedCount)
	requireRotationCoverage(t, "currentFenceRetires", total.currentFenceRetires, seedCount)
	requireRotationCoverage(t, "explicitCloses", total.explicitCloses, seedCount)
	requireRotationCoverage(t, "failedRetire", total.failedRetire, seedCount)
	requireRotationCoverage(t, "statusRenders", total.statusRenders, seedCount)
	requireRotationCoverage(t, "readyRenders", total.readyRenders, seedCount)
	requireRotationCoverage(t, "unreadyRenders", total.unreadyRenders, seedCount)
}

func requireRotationCoverage(t *testing.T, name string, got, want int) {
	t.Helper()
	if got < want {
		t.Fatalf("anti-vacuity gate: %s observed %d times, want at least %d", name, got, want)
	}
}

type classificationPreset struct {
	name    string
	cfg     Config
	key     string
	ready   bool
	openAI  bool
	devices map[string]struct{}
}

type classificationPathCase struct {
	name        string
	target      string
	route       string
	openAIOnly  bool
	badEncoding bool
	preAuth404  bool
}

type classificationRequest struct {
	pathCase classificationPathCase
	method   string
	role     string
	device   string
	upgrade  int // 0 none, 1 Upgrade header, 2 Connection upgrade token
	bodyMode int // 0 none, 1 JSON body, 2 chunked empty body
}

type classificationCoverage struct {
	status200             int
	status400             int
	status403             int
	status404             int
	status405             int
	status503             int
	roleDenied            int
	deviceDenied          int
	duplicateDeviceDenied int
	masterAllowed         int
	openAIDisabled404     int
	openAIEnabled200      int
	unknownPath404        int
	wrongMethod405        int
	upgradeRejected       int
	modelsBodyRejected    int
	traversalRejected     int
	preAuth404            int
	barePath200           int
	extensionPrefix200    int
	pluginPrefix200       int
	queryPreserved        int
	chunkedEmptyModels200 int
	unready503            int
}

func classificationMethodAllowed(route, method string) bool {
	if route == "/v1/models" {
		return method == http.MethodGet
	}
	return method == http.MethodPost
}

func TestRelayRequestClassificationSeededProperty(t *testing.T) {
	const (
		seedCount   = 20
		randomSteps = 10
	)
	if seedCount < 16 {
		t.Fatalf("seedCount=%d must be at least 16", seedCount)
	}

	messages := classificationPathCase{name: "messages", target: "/v1/messages", route: "/v1/messages"}
	messagesQuery := classificationPathCase{name: "messages-query", target: "/v1/messages?beta=true", route: "/v1/messages"}
	extensionMessages := classificationPathCase{name: "extension-messages", target: extensionPrefix + "/v1/messages", route: "/v1/messages"}
	countTokens := classificationPathCase{name: "count-tokens", target: "/v1/messages/count_tokens", route: "/v1/messages/count_tokens"}
	models := classificationPathCase{name: "models", target: "/v1/models", route: "/v1/models"}
	pluginModels := classificationPathCase{name: "plugin-models", target: pluginPrefix + "/v1/models", route: "/v1/models"}
	chat := classificationPathCase{name: "chat", target: "/v1/chat/completions", route: "/v1/chat/completions", openAIOnly: true}
	responses := classificationPathCase{name: "responses", target: "/v1/responses", route: "/v1/responses", openAIOnly: true}
	unknownV1 := classificationPathCase{name: "unknown-v1", target: "/v1/unknown"}
	extensionUnknown := classificationPathCase{name: "extension-unknown", target: extensionPrefix + "/admin"}
	outsidePrefix := classificationPathCase{name: "outside-prefix", target: "/admin", preAuth404: true}
	lookalikePrefix := classificationPathCase{name: "lookalike-prefix", target: extensionPrefix + "-extra/v1/messages", preAuth404: true}
	traversalLiteral := classificationPathCase{name: "traversal-literal", target: "/v1/../etc/passwd", badEncoding: true}
	traversalEncodedDot := classificationPathCase{name: "traversal-encoded-dot", target: "/v1/%2e%2e/%2e%2e/etc", badEncoding: true}
	traversalEncodedSlash := classificationPathCase{name: "traversal-encoded-slash", target: "/v1/messages%2f..%2fsecret", badEncoding: true}
	traversalUpperSlash := classificationPathCase{name: "traversal-upper-slash", target: "/v1/messages%2F..%2Fsecret", badEncoding: true}
	traversalEncodedBackslash := classificationPathCase{name: "traversal-encoded-backslash", target: "/v1/messages%5c..%5csecret", badEncoding: true}
	traversalLiteralBackslash := classificationPathCase{name: "traversal-literal-backslash", target: "/v1/messages\\..\\secret", badEncoding: true}
	prefixTraversal := classificationPathCase{name: "prefix-traversal", target: extensionPrefix + "/v1/%2e%2e/admin", badEncoding: true}

	allCases := []classificationPathCase{
		messages, messagesQuery, extensionMessages, countTokens, models, pluginModels,
		chat, responses, unknownV1, extensionUnknown, outsidePrefix, lookalikePrefix,
		traversalLiteral, traversalEncodedDot, traversalEncodedSlash, traversalUpperSlash,
		traversalEncodedBackslash, traversalLiteralBackslash, prefixTraversal,
	}

	presets := []classificationPreset{
		{
			name: "ready-closed-empty",
			cfg:  Config{UpstreamBaseURL: "https://upstream.example.com", AuthMode: "x-api-key", UpstreamTimeoutSeconds: 30},
			key:  "sk-class-a", ready: true,
		},
		{
			name: "ready-open-empty",
			cfg:  Config{UpstreamBaseURL: "https://upstream.example.com", AuthMode: "x-api-key", EnableOpenAIRoutes: true, UpstreamTimeoutSeconds: 30},
			key:  "sk-class-a", ready: true, openAI: true,
		},
		{
			name: "ready-closed-dev1",
			cfg:  Config{UpstreamBaseURL: "https://upstream.example.com", AuthMode: "x-api-key", AllowedDevices: "device-1", UpstreamTimeoutSeconds: 30},
			key:  "sk-class-a", ready: true,
			devices: map[string]struct{}{"device-1": {}},
		},
		{
			name: "ready-open-dev1-master",
			cfg:  Config{UpstreamBaseURL: "https://upstream.example.com", AuthMode: "bearer", AllowedDevices: "device-1, master", EnableOpenAIRoutes: true, UpstreamTimeoutSeconds: 30},
			key:  "sk-class-b", ready: true, openAI: true,
			devices: map[string]struct{}{"device-1": {}, "master": {}},
		},
		{
			name: "unready-invalid-url",
			cfg:  Config{UpstreamBaseURL: "ftp://upstream.example.com", AuthMode: "x-api-key", UpstreamTimeoutSeconds: 30},
			key:  "sk-class-a", ready: false,
		},
		{
			name: "unready-missing-key",
			cfg:  Config{UpstreamBaseURL: "https://upstream.example.com", AuthMode: "x-api-key", EnableOpenAIRoutes: true, UpstreamTimeoutSeconds: 30},
			key:  "", ready: false, openAI: true,
		},
		{
			name: "ready-open-master",
			cfg:  Config{UpstreamBaseURL: "https://upstream.example.com", AuthMode: "x-api-key", AllowedDevices: "master", EnableOpenAIRoutes: true, UpstreamTimeoutSeconds: 30},
			key:  "sk-class-b", ready: true, openAI: true,
			devices: map[string]struct{}{"master": {}},
		},
		{
			name: "ready-closed-dev1-dev2",
			cfg:  Config{UpstreamBaseURL: "https://upstream.example.com", AuthMode: "x-api-key", AllowedDevices: "device-1, device-2", UpstreamTimeoutSeconds: 30},
			key:  "sk-class-a", ready: true,
			devices: map[string]struct{}{"device-1": {}, "device-2": {}},
		},
	}

	var cover classificationCoverage

	runRequest := func(t *testing.T, rl *relay, counts *counters, capture *upstreamCapture, preset classificationPreset, req classificationRequest, stage string) {
		t.Helper()
		roleOK := req.role == "full"
		deviceOK := true
		if roleOK && len(preset.devices) > 0 {
			if req.device == "dup" {
				deviceOK = false
				cover.duplicateDeviceDenied++
			} else {
				dev := req.device
				if dev == "" {
					dev = masterDevice
				}
				if _, ok := preset.devices[dev]; !ok {
					deviceOK = false
					cover.deviceDenied++
				} else if dev == masterDevice {
					cover.masterAllowed++
				}
			}
		}
		expected := http.StatusOK
		switch {
		case req.pathCase.badEncoding:
			expected = http.StatusBadRequest
			cover.traversalRejected++
		case req.pathCase.preAuth404:
			expected = http.StatusNotFound
			cover.preAuth404++
		case !roleOK:
			expected = http.StatusForbidden
			cover.roleDenied++
		case !deviceOK:
			expected = http.StatusForbidden
		case !preset.ready:
			expected = http.StatusServiceUnavailable
			cover.unready503++
		default:
			routeKnown := req.pathCase.route != "" && (!req.pathCase.openAIOnly || preset.openAI)
			if !routeKnown {
				expected = http.StatusNotFound
				if req.pathCase.openAIOnly {
					cover.openAIDisabled404++
				} else {
					cover.unknownPath404++
				}
			} else if !classificationMethodAllowed(req.pathCase.route, req.method) {
				expected = http.StatusMethodNotAllowed
				cover.wrongMethod405++
			} else if req.upgrade != 0 {
				expected = http.StatusBadRequest
				cover.upgradeRejected++
			} else if req.pathCase.route == "/v1/models" && req.method == http.MethodGet && req.bodyMode == 1 {
				expected = http.StatusBadRequest
				cover.modelsBodyRejected++
			}
		}
		switch expected {
		case http.StatusOK:
			cover.status200++
			if req.pathCase.route == "/v1/messages" &&
				!strings.HasPrefix(req.pathCase.target, extensionPrefix) &&
				!strings.HasPrefix(req.pathCase.target, pluginPrefix) {
				cover.barePath200++
			}
			if strings.HasPrefix(req.pathCase.target, extensionPrefix) {
				cover.extensionPrefix200++
			}
			if strings.HasPrefix(req.pathCase.target, pluginPrefix) {
				cover.pluginPrefix200++
			}
			if req.pathCase.openAIOnly {
				cover.openAIEnabled200++
			}
			if strings.Contains(req.pathCase.target, "beta=true") {
				cover.queryPreserved++
			}
			if req.pathCase.route == "/v1/models" && req.bodyMode == 2 {
				cover.chunkedEmptyModels200++
			}
		case http.StatusBadRequest:
			cover.status400++
		case http.StatusForbidden:
			cover.status403++
		case http.StatusNotFound:
			cover.status404++
		case http.StatusMethodNotAllowed:
			cover.status405++
		case http.StatusServiceUnavailable:
			cover.status503++
		}

		var body io.Reader
		switch req.bodyMode {
		case 1:
			body = strings.NewReader(anthropicBody)
		case 2:
			body = strings.NewReader("")
		}
		httpReq := httptest.NewRequest(req.method, req.pathCase.target, body)
		if req.bodyMode == 2 {
			httpReq.ContentLength = -1
			httpReq.TransferEncoding = []string{"chunked"}
		}
		switch req.role {
		case "":
		case "dup":
			httpReq.Header.Add(HeaderRole, "full")
			httpReq.Header.Add(HeaderRole, "full")
		default:
			httpReq.Header.Set(HeaderRole, req.role)
		}
		switch req.device {
		case "":
		case "dup":
			httpReq.Header.Add(HeaderDevice, "device-1")
			httpReq.Header.Add(HeaderDevice, "device-2")
		default:
			httpReq.Header.Set(HeaderDevice, req.device)
		}
		switch req.upgrade {
		case 1:
			httpReq.Header.Set("Upgrade", "websocket")
		case 2:
			httpReq.Header.Set("Connection", "keep-alive, Upgrade")
		}

		totalBefore, deniedBefore, ueBefore := counts.snapshot()
		captureBefore := len(capture.snapshot())
		rec := serveRecorder(rl, httpReq)
		if rec.Code != expected {
			t.Fatalf("%s: status=%d want %d body=%s", stage, rec.Code, expected, rec.Body.String())
		}
		if expected == http.StatusMethodNotAllowed {
			wantAllow := "POST"
			if req.pathCase.route == "/v1/models" {
				wantAllow = "GET"
			}
			if got := rec.Header().Get("Allow"); got != wantAllow {
				t.Fatalf("%s: Allow=%q want %q", stage, got, wantAllow)
			}
		}
		if expected == http.StatusOK {
			if rec.Body.String() != `{"ok":true}` {
				t.Fatalf("%s: body=%q want upstream payload", stage, rec.Body.String())
			}
		} else {
			var env relayErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("%s: decode error envelope: %v", stage, err)
			}
			if env.Error.Type == "" || env.Error.Message == "" {
				t.Fatalf("%s: incomplete error envelope: %+v", stage, env)
			}
		}
		totalAfter, deniedAfter, ueAfter := counts.snapshot()
		wantDenied := int64(0)
		switch expected {
		case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed:
			wantDenied = 1
		}
		if totalAfter != totalBefore+1 || deniedAfter != deniedBefore+wantDenied || ueAfter != ueBefore {
			t.Fatalf("%s: counters total=%d denied=%d upstreamErr=%d, want +1/+%d/+0",
				stage, totalAfter, deniedAfter, ueAfter, wantDenied)
		}
		reqs := capture.snapshot()
		if expected == http.StatusOK {
			if len(reqs) != captureBefore+1 {
				t.Fatalf("%s: upstream calls=%d want %d", stage, len(reqs), captureBefore+1)
			}
			got := reqs[len(reqs)-1]
			if got.method != req.method || got.path != req.pathCase.route {
				t.Fatalf("%s: upstream request %s %s want %s %s", stage, got.method, got.path, req.method, req.pathCase.route)
			}
			if strings.Contains(req.pathCase.target, "beta=true") && got.rawQuery != "beta=true" {
				t.Fatalf("%s: upstream query=%q want beta=true", stage, got.rawQuery)
			}
		} else if len(reqs) != captureBefore {
			t.Fatalf("%s: rejected request reached upstream", stage)
		}
	}

	fixedRequests := func(preset classificationPreset) []classificationRequest {
		allowed := ""
		if len(preset.devices) > 0 {
			if _, ok := preset.devices["device-1"]; ok {
				allowed = "device-1"
			} else if _, ok := preset.devices["master"]; ok {
				allowed = ""
			} else {
				allowed = "device-1"
			}
		}
		return []classificationRequest{
			{pathCase: messages, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: messagesQuery, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: extensionMessages, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: countTokens, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: chat, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: responses, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: models, method: http.MethodGet, role: "full", device: allowed, bodyMode: 0},
			{pathCase: models, method: http.MethodGet, role: "full", device: allowed, bodyMode: 2},
			{pathCase: pluginModels, method: http.MethodGet, role: "full", device: allowed, bodyMode: 0},
			{pathCase: models, method: http.MethodGet, role: "full", device: allowed, bodyMode: 1},
			{pathCase: models, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: messages, method: http.MethodGet, role: "full", device: allowed, bodyMode: 0},
			{pathCase: messages, method: http.MethodDelete, role: "full", device: allowed, bodyMode: 0},
			{pathCase: messages, method: http.MethodPost, role: "extension", device: allowed, bodyMode: 1},
			{pathCase: messages, method: http.MethodPost, role: "dup", device: allowed, bodyMode: 1},
			{pathCase: messages, method: http.MethodPost, role: "full", device: "dup", bodyMode: 1},
			{pathCase: messages, method: http.MethodPost, role: "full", device: "other", bodyMode: 1},
			{pathCase: messages, method: http.MethodPost, role: "full", device: "master", bodyMode: 1},
			{pathCase: messages, method: http.MethodPost, role: "full", device: "", bodyMode: 1},
			{pathCase: messages, method: http.MethodPost, role: "full", device: "   ", bodyMode: 1},
			{pathCase: messages, method: http.MethodPost, role: "full", device: allowed, upgrade: 1, bodyMode: 1},
			{pathCase: messages, method: http.MethodPost, role: "full", device: allowed, upgrade: 2, bodyMode: 1},
			{pathCase: messages, method: http.MethodPost, role: "full", device: allowed, bodyMode: 2},
			{pathCase: unknownV1, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: extensionUnknown, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: outsidePrefix, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: lookalikePrefix, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: traversalLiteral, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: traversalEncodedDot, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: traversalEncodedSlash, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: traversalUpperSlash, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: traversalEncodedBackslash, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: traversalLiteralBackslash, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
			{pathCase: prefixTraversal, method: http.MethodPost, role: "full", device: allowed, bodyMode: 1},
		}
	}

	roles := []string{"full", "full", "extension", "", "dup"}
	devices := []string{"", "device-1", "device-2", "master", "other", "   ", "dup"}
	methods := []string{http.MethodPost, http.MethodGet, http.MethodDelete}

	for seed := 1; seed <= seedCount; seed++ {
		rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed)^0x9e3779b97f4a7c15))
		for _, preset := range presets {
			snap := buildSnapshot(preset.cfg, preset.key)
			if snap.ready != preset.ready {
				t.Fatalf("seed %d preset %s ready=%v want %v reason=%q", seed, preset.name, snap.ready, preset.ready, snap.reason)
			}
			counts := &counters{}
			rl := newRelay(func() *snapshot { return snap }, counts, "")
			capture := &upstreamCapture{}
			rl.upstreamTransport = &upstreamRoundTripper{snap: snap, base: capture}

			for i, req := range fixedRequests(preset) {
				stage := "seed-" + strconv.Itoa(seed) + "-" + preset.name + "-fixed-" + strconv.Itoa(i)
				runRequest(t, rl, counts, capture, preset, req, stage)
			}
			for i := 0; i < randomSteps; i++ {
				req := classificationRequest{
					pathCase: allCases[rng.IntN(len(allCases))],
					method:   methods[rng.IntN(len(methods))],
					role:     roles[rng.IntN(len(roles))],
					device:   devices[rng.IntN(len(devices))],
					upgrade:  rng.IntN(3),
					bodyMode: rng.IntN(3),
				}
				stage := "seed-" + strconv.Itoa(seed) + "-" + preset.name + "-rand-" + strconv.Itoa(i)
				runRequest(t, rl, counts, capture, preset, req, stage)
			}
		}
	}

	requireClassificationCoverage(t, "status200", cover.status200, seedCount)
	requireClassificationCoverage(t, "status400", cover.status400, seedCount)
	requireClassificationCoverage(t, "status403", cover.status403, seedCount)
	requireClassificationCoverage(t, "status404", cover.status404, seedCount)
	requireClassificationCoverage(t, "status405", cover.status405, seedCount)
	requireClassificationCoverage(t, "status503", cover.status503, seedCount)
	requireClassificationCoverage(t, "roleDenied", cover.roleDenied, seedCount)
	requireClassificationCoverage(t, "deviceDenied", cover.deviceDenied, seedCount)
	requireClassificationCoverage(t, "duplicateDeviceDenied", cover.duplicateDeviceDenied, seedCount)
	requireClassificationCoverage(t, "masterAllowed", cover.masterAllowed, seedCount)
	requireClassificationCoverage(t, "openAIDisabled404", cover.openAIDisabled404, seedCount)
	requireClassificationCoverage(t, "openAIEnabled200", cover.openAIEnabled200, seedCount)
	requireClassificationCoverage(t, "unknownPath404", cover.unknownPath404, seedCount)
	requireClassificationCoverage(t, "wrongMethod405", cover.wrongMethod405, seedCount)
	requireClassificationCoverage(t, "upgradeRejected", cover.upgradeRejected, seedCount)
	requireClassificationCoverage(t, "modelsBodyRejected", cover.modelsBodyRejected, seedCount)
	requireClassificationCoverage(t, "traversalRejected", cover.traversalRejected, seedCount)
	requireClassificationCoverage(t, "preAuth404", cover.preAuth404, seedCount)
	requireClassificationCoverage(t, "barePath200", cover.barePath200, seedCount)
	requireClassificationCoverage(t, "extensionPrefix200", cover.extensionPrefix200, seedCount)
	requireClassificationCoverage(t, "pluginPrefix200", cover.pluginPrefix200, seedCount)
	requireClassificationCoverage(t, "queryPreserved", cover.queryPreserved, seedCount)
	requireClassificationCoverage(t, "chunkedEmptyModels200", cover.chunkedEmptyModels200, seedCount)
	requireClassificationCoverage(t, "unready503", cover.unready503, seedCount)
}

func requireClassificationCoverage(t *testing.T, name string, got, want int) {
	t.Helper()
	if got < want {
		t.Fatalf("anti-vacuity gate: %s observed %d times, want at least %d", name, got, want)
	}
}

func TestCloseIdleForGenFence(t *testing.T) {
	var (
		mu      sync.Mutex
		created []*trackedTransport
		nextID  int
	)
	a := newApp()
	a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
		mu.Lock()
		defer mu.Unlock()
		nextID++
		tr := &trackedTransport{id: nextID, timeout: timeout}
		created = append(created, tr)
		return tr
	}
	initConfig := func() {
		t.Helper()
		cfgJSON, err := json.Marshal(Config{
			UpstreamBaseURL:        "https://api.example.com/v1",
			AuthMode:               "x-api-key",
			UpstreamTimeoutSeconds: 30,
		})
		if err != nil {
			t.Fatalf("marshal config: %v", err)
		}
		if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfgJSON,
			Secrets: map[string]string{"upstream_api_key": "sk-fence"},
		}}, nil); err != nil {
			t.Fatalf("init: %v", err)
		}
	}

	initConfig()
	if rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())); rec.Code != http.StatusOK {
		t.Fatalf("first request status=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	tr1 := created[0]
	mu.Unlock()

	initConfig()
	if a.initGen != 2 {
		t.Fatalf("initGen=%d want 2", a.initGen)
	}
	a.closeIdleForGen(1)
	if _, closes, _ := tr1.snapshot(); closes != 0 {
		t.Fatalf("stale generation closed live transport: closes=%d", closes)
	}
	if a.relay.pool.current == nil {
		t.Fatal("stale generation detached current transport")
	}
	if rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())); rec.Code != http.StatusOK {
		t.Fatalf("request after stale fence status=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	if len(created) != 1 {
		mu.Unlock()
		t.Fatalf("created transports=%d want 1 after reuse", len(created))
	}
	mu.Unlock()

	a.closeIdleForGen(a.initGen)
	if _, closes, closedAfterZero := tr1.snapshot(); closes != 1 || !closedAfterZero {
		t.Fatalf("current generation fence state closes=%d closedAfterZero=%v want 1/true", closes, closedAfterZero)
	}
	if a.relay.pool.current != nil {
		t.Fatal("current generation fence left pool transport attached")
	}
	if rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())); rec.Code != http.StatusOK {
		t.Fatalf("request after current fence status=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	if len(created) != 2 {
		mu.Unlock()
		t.Fatalf("created transports=%d want 2 after fence", len(created))
	}
	tr2 := created[1]
	mu.Unlock()

	a.relay.CloseIdleConnections()
	if _, closes, closedAfterZero := tr2.snapshot(); closes != 1 || !closedAfterZero {
		t.Fatalf("final close state closes=%d closedAfterZero=%v want 1/true", closes, closedAfterZero)
	}
}

type gatedTransport struct {
	mu              sync.Mutex
	active          int
	closes          int
	closedAfterZero bool
	started         chan struct{}
	release         chan struct{}
}

func newGatedTransport() *gatedTransport {
	return &gatedTransport{
		started: make(chan struct{}, 4),
		release: make(chan struct{}),
	}
}

func (g *gatedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	g.mu.Lock()
	g.active++
	g.mu.Unlock()
	select {
	case g.started <- struct{}{}:
	default:
	}
	select {
	case <-g.release:
	case <-req.Context().Done():
		g.mu.Lock()
		g.active--
		g.mu.Unlock()
		return nil, req.Context().Err()
	}
	g.mu.Lock()
	g.active--
	g.mu.Unlock()
	return jsonUpstreamResponse(req, http.StatusOK, `{"ok":true}`), nil
}

func (g *gatedTransport) CloseIdleConnections() {
	g.mu.Lock()
	g.closes++
	if g.active == 0 {
		g.closedAfterZero = true
	}
	g.mu.Unlock()
}

func (g *gatedTransport) snapshot() (active, closes int, closedAfterZero bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active, g.closes, g.closedAfterZero
}

func TestTransportRotationDrainsActiveLease(t *testing.T) {
	createdCh := make(chan *gatedTransport, 4)
	a := newApp()
	a.relay.pool.factory = func(time.Duration) pooledTransport {
		tr := newGatedTransport()
		createdCh <- tr
		return tr
	}
	initConfig := func(rawURL, key string) {
		t.Helper()
		cfgJSON, err := json.Marshal(Config{
			UpstreamBaseURL:        rawURL,
			AuthMode:               "x-api-key",
			UpstreamTimeoutSeconds: 30,
		})
		if err != nil {
			t.Fatalf("marshal config: %v", err)
		}
		if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfgJSON,
			Secrets: map[string]string{"upstream_api_key": key},
		}}, nil); err != nil {
			t.Fatalf("init(%s): %v", rawURL, err)
		}
	}

	initConfig("https://alpha.example.com/v1", "sk-rotate-a")
	recA := httptest.NewRecorder()
	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		a.relay.ServeHTTP(recA, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
	}()
	trA := <-createdCh
	waitSignal(t, trA.started, "first transport request start")

	initConfig("https://beta.example.com/v1", "sk-rotate-b")
	if active, closes, closedAfterZero := trA.snapshot(); active != 1 || closes != 1 || closedAfterZero {
		t.Fatalf("retired active transport state active=%d closes=%d closedAfterZero=%v, want 1/1/false",
			active, closes, closedAfterZero)
	}
	if a.relay.pool.current != nil {
		t.Fatal("retired transport remained current after rotation")
	}

	close(trA.release)
	waitSignal(t, doneA, "first request completion")
	if recA.Code != http.StatusOK {
		t.Fatalf("first request status=%d body=%s", recA.Code, recA.Body.String())
	}
	if active, closes, closedAfterZero := trA.snapshot(); active != 0 || closes != 2 || !closedAfterZero {
		t.Fatalf("drained transport state active=%d closes=%d closedAfterZero=%v, want 0/2/true",
			active, closes, closedAfterZero)
	}

	recB := httptest.NewRecorder()
	doneB := make(chan struct{})
	go func() {
		defer close(doneB)
		a.relay.ServeHTTP(recB, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
	}()
	trB := <-createdCh
	if trB == trA {
		t.Fatal("rotation reused the retired transport")
	}
	waitSignal(t, trB.started, "second transport request start")
	close(trB.release)
	waitSignal(t, doneB, "second request completion")
	if recB.Code != http.StatusOK {
		t.Fatalf("second request status=%d body=%s", recB.Code, recB.Body.String())
	}

	a.relay.CloseIdleConnections()
	if active, closes, closedAfterZero := trB.snapshot(); active != 0 || closes != 1 || !closedAfterZero {
		t.Fatalf("second transport close state active=%d closes=%d closedAfterZero=%v, want 0/1/true",
			active, closes, closedAfterZero)
	}
}

type ctxBlockingTransport struct {
	mu              sync.Mutex
	active          int
	closes          int
	closedAfterZero bool
	started         chan struct{}
}

func newCtxBlockingTransport() *ctxBlockingTransport {
	return &ctxBlockingTransport{started: make(chan struct{}, 4)}
}

func (g *ctxBlockingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	g.mu.Lock()
	g.active++
	g.mu.Unlock()
	select {
	case g.started <- struct{}{}:
	default:
	}
	<-req.Context().Done()
	g.mu.Lock()
	g.active--
	g.mu.Unlock()
	return nil, req.Context().Err()
}

func (g *ctxBlockingTransport) CloseIdleConnections() {
	g.mu.Lock()
	g.closes++
	if g.active == 0 {
		g.closedAfterZero = true
	}
	g.mu.Unlock()
}

func (g *ctxBlockingTransport) snapshot() (active, closes int, closedAfterZero bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active, g.closes, g.closedAfterZero
}

func TestRelayCancellationReleasesPoolLease(t *testing.T) {
	createdCh := make(chan *ctxBlockingTransport, 4)
	a := newApp()
	a.relay.pool.factory = func(time.Duration) pooledTransport {
		tr := newCtxBlockingTransport()
		createdCh <- tr
		return tr
	}
	cfgJSON, err := json.Marshal(Config{
		UpstreamBaseURL:        "https://api.example.com/v1",
		AuthMode:               "x-api-key",
		UpstreamTimeoutSeconds: 30,
	})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgJSON,
		Secrets: map[string]string{"upstream_api_key": "sk-cancel-lease"},
	}}, nil); err != nil {
		t.Fatalf("init: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()).WithContext(ctx)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.relay.ServeHTTP(rec, req)
	}()
	tr := <-createdCh
	waitSignal(t, tr.started, "blocking transport request start")
	cancel()
	waitSignal(t, done, "ServeHTTP exit after cancel")
	if rec.Code != statusClientClosedRequest {
		t.Fatalf("status=%d want %d body=%s", rec.Code, statusClientClosedRequest, rec.Body.String())
	}
	if _, _, ue := a.counts.snapshot(); ue != 0 {
		t.Fatalf("upstreamErr=%d want 0 on client cancel", ue)
	}
	if a.relay.pool.current == nil {
		t.Fatal("pool transport missing after canceled request")
	}
	if a.relay.pool.current.active != 0 {
		t.Fatalf("pool lease active=%d want 0 after cancel", a.relay.pool.current.active)
	}

	a.relay.CloseIdleConnections()
	if active, closes, closedAfterZero := tr.snapshot(); active != 0 || closes != 1 || !closedAfterZero {
		t.Fatalf("transport close state active=%d closes=%d closedAfterZero=%v, want 0/1/true",
			active, closes, closedAfterZero)
	}
}

func TestAppConcurrentInitAndRequestRace(t *testing.T) {
	var (
		mu      sync.Mutex
		created []*trackedTransport
		nextID  int
	)
	a := newApp()
	a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
		mu.Lock()
		defer mu.Unlock()
		nextID++
		tr := &trackedTransport{id: nextID, timeout: timeout}
		created = append(created, tr)
		return tr
	}

	configs := []Config{
		{UpstreamBaseURL: "https://alpha.example.com/v1", AuthMode: "x-api-key", UpstreamTimeoutSeconds: 15},
		{UpstreamBaseURL: "https://beta.example.com/proxy/v1", AuthMode: "bearer", UpstreamTimeoutSeconds: 45},
		{UpstreamBaseURL: "https://alpha.example.com/v1", AuthMode: "bearer", EnableOpenAIRoutes: true, UpstreamTimeoutSeconds: 30},
	}
	keys := []string{"sk-race-a", "sk-race-b"}
	secrets := []string{"sk-race-a", "sk-race-b", "sk-race-bad"}

	start := make(chan struct{})
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		var cancels []context.CancelFunc
		for i := 0; i < 60; i++ {
			ctx, cancel := context.WithCancel(context.Background())
			cancels = append(cancels, cancel)
			switch i % 10 {
			case 3:
				if _, err := a.init(ctx, nil, nil); err == nil {
					t.Errorf("nil init unexpectedly succeeded")
				}
			case 6:
				bad := &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{"upstream_timeout_seconds":"bad"}`),
					Secrets: map[string]string{"upstream_api_key": "sk-race-bad"},
				}}
				if _, err := a.init(ctx, bad, nil); err == nil {
					t.Errorf("malformed config init unexpectedly succeeded")
				}
			default:
				cfgJSON, err := json.Marshal(configs[i%len(configs)])
				if err != nil {
					t.Errorf("marshal config: %v", err)
					continue
				}
				in := &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  cfgJSON,
					Secrets: map[string]string{"upstream_api_key": keys[i%len(keys)]},
					Hub:     wire.HubInfo{URL: "https://hub.example.com"},
				}}
				if _, err := a.init(ctx, in, nil); err != nil {
					t.Errorf("valid init failed: %v", err)
				}
			}
			if i >= 4 && i%5 == 0 {
				cancels[i-4]()
			}
		}
		for _, cancel := range cancels {
			cancel()
		}
	}()

	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 80; i++ {
				req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())
				rec := serveRecorder(a.relay, req)
				if rec.Code != http.StatusOK && rec.Code != http.StatusServiceUnavailable {
					t.Errorf("concurrent request status=%d body=%s", rec.Code, rec.Body.String())
				}
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 50; i++ {
			view, err := a.renderStatus(context.Background(), nil)
			if err != nil {
				t.Errorf("renderStatus: %v", err)
				continue
			}
			if err := wire.CheckView(view); err != nil {
				t.Errorf("CheckView: %v", err)
				continue
			}
			raw, err := json.Marshal(view)
			if err != nil {
				t.Errorf("marshal view: %v", err)
				continue
			}
			text := string(raw)
			for _, secret := range secrets {
				if strings.Contains(text, secret) {
					t.Errorf("status view leaked %q", secret)
				}
			}
		}
	}()

	close(start)
	wg.Wait()
	a.relay.CloseIdleConnections()
	if a.relay.pool.current != nil {
		t.Fatal("pool transport survived final close")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(created) == 0 {
		t.Fatal("concurrent run created no transports")
	}
	for _, tr := range created {
		act, closes, closedAfterZero := tr.snapshot()
		if act != 0 || closes == 0 || !closedAfterZero {
			t.Fatalf("tr#%d leaked after concurrent run: active=%d closes=%d closedAfterZero=%v",
				tr.id, act, closes, closedAfterZero)
		}
	}
}
