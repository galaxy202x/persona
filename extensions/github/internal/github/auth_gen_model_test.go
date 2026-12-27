package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

type modelAccount struct {
	login string
	id    int64
}

var modelAccounts = []modelAccount{
	{login: "alice", id: 1},
	{login: "bob", id: 2},
	{login: "carol", id: 3},
}

var modelTabs = []string{TabReview, TabMine}
var modelJobs = []int64{101, 102}

type listRateLimitMode int

const (
	rateLimitNone listRateLimitMode = iota
	// rateLimitBoth returns 429 on /graphql and on the /search/issues fallback.
	rateLimitBoth
	// rateLimitGraphQLOnly returns 429 on /graphql while /search/issues succeeds,
	// modeling pulls()'s GraphQL-to-REST fallback.
	rateLimitGraphQLOnly
)

type requestGate struct {
	entered   chan struct{}
	release   chan struct{}
	exited    chan struct{}
	rateLimit listRateLimitMode
	tok       string
	enterOnce sync.Once
	relOnce   sync.Once
	exitOnce  sync.Once
}

func newRequestGate() *requestGate {
	return &requestGate{
		entered: make(chan struct{}),
		release: make(chan struct{}),
		exited:  make(chan struct{}),
	}
}

func (g *requestGate) markEntered() { g.enterOnce.Do(func() { close(g.entered) }) }
func (g *requestGate) unlock()      { g.relOnce.Do(func() { close(g.release) }) }
func (g *requestGate) markExited()  { g.exitOnce.Do(func() { close(g.exited) }) }

type modelSecrets struct {
	mu       sync.Mutex
	data     []byte
	loadGate *requestGate
}

func (s *modelSecrets) armLoadGate() *requestGate {
	g := newRequestGate()
	s.mu.Lock()
	s.loadGate = g
	s.mu.Unlock()
	return g
}

func (s *modelSecrets) Load(ctx context.Context) ([]byte, error) {
	s.mu.Lock()
	g := s.loadGate
	s.loadGate = nil
	s.mu.Unlock()
	if g != nil {
		g.markEntered()
		defer g.markExited()
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.data...), nil
}

func (s *modelSecrets) Save(_ context.Context, d []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = append([]byte(nil), d...)
	return nil
}

func (s *modelSecrets) Delete(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = nil
	return nil
}

func (s *modelSecrets) token() string {
	s.mu.Lock()
	raw := append([]byte(nil), s.data...)
	s.mu.Unlock()
	if len(raw) == 0 {
		return ""
	}
	var d deviceLogin
	if err := json.Unmarshal(raw, &d); err != nil {
		return ""
	}
	return d.Token
}

type stagedDeviceToken struct {
	owner string
	token string
	gate  *requestGate
}

type modelBackend struct {
	mu           sync.Mutex
	tokenOwners  map[string]modelAccount
	revoked      map[string]bool
	failUserOnce bool
	codeSeq      int
	deviceCodes  map[string]stagedDeviceToken
	nextDevice   stagedDeviceToken

	listGates        map[string]*requestGate // key: owner|tab
	searchRateLimits map[string]bool         // key: tok|tab (one-shot 429 for REST fallback)
	jobGates         map[string]*requestGate // key: owner|job
	etagGates        map[string]*requestGate // key: owner
	activeGates      []*requestGate
	tokenSeq         int
	graphqlCounter   atomic.Int64
	searchCounter    atomic.Int64
	jobLogCounter    atomic.Int64
}

func newModelBackend() *modelBackend {
	return &modelBackend{
		tokenOwners:      map[string]modelAccount{},
		revoked:          map[string]bool{},
		deviceCodes:      map[string]stagedDeviceToken{},
		listGates:        map[string]*requestGate{},
		searchRateLimits: map[string]bool{},
		jobGates:         map[string]*requestGate{},
		etagGates:        map[string]*requestGate{},
	}
}

func (b *modelBackend) issueToken(acc modelAccount, kind string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tokenSeq++
	tok := fmt.Sprintf("gho_%s_%s_%04d", acc.login, kind, b.tokenSeq)
	b.tokenOwners[tok] = acc
	return tok
}

func (b *modelBackend) ownerOf(tok string) (modelAccount, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	acc, ok := b.tokenOwners[tok]
	return acc, ok
}

func (b *modelBackend) revoke(tok string) {
	if tok == "" {
		return
	}
	b.mu.Lock()
	b.revoked[tok] = true
	b.mu.Unlock()
}

func (b *modelBackend) stageDeviceToken(acc modelAccount, tok string, gated bool) *requestGate {
	var g *requestGate
	if gated {
		g = newRequestGate()
	}
	b.mu.Lock()
	b.nextDevice = stagedDeviceToken{owner: acc.login, token: tok, gate: g}
	if g != nil {
		b.activeGates = append(b.activeGates, g)
	}
	b.mu.Unlock()
	return g
}

func (b *modelBackend) armListGate(owner, tab string, rateLimit listRateLimitMode) *requestGate {
	g := newRequestGate()
	g.rateLimit = rateLimit
	b.mu.Lock()
	b.listGates[owner+"|"+tab] = g
	b.activeGates = append(b.activeGates, g)
	b.mu.Unlock()
	return g
}

func (b *modelBackend) clearSearchRateLimit(tok, tab string) {
	if tok == "" {
		return
	}
	b.mu.Lock()
	delete(b.searchRateLimits, tok+"|"+tab)
	b.mu.Unlock()
}

func (b *modelBackend) armJobGate(owner string, job int64) *requestGate {
	g := newRequestGate()
	b.mu.Lock()
	b.jobGates[fmt.Sprintf("%s|%d", owner, job)] = g
	b.activeGates = append(b.activeGates, g)
	b.mu.Unlock()
	return g
}

func (b *modelBackend) armETagGate(owner string) *requestGate {
	g := newRequestGate()
	b.mu.Lock()
	b.etagGates[owner] = g
	b.activeGates = append(b.activeGates, g)
	b.mu.Unlock()
	return g
}

func (b *modelBackend) setFailUserOnce(v bool) {
	b.mu.Lock()
	b.failUserOnce = v
	b.mu.Unlock()
}

func (b *modelBackend) releaseAllGates() {
	b.mu.Lock()
	gates := append([]*requestGate(nil), b.activeGates...)
	b.listGates = map[string]*requestGate{}
	b.searchRateLimits = map[string]bool{}
	b.jobGates = map[string]*requestGate{}
	b.etagGates = map[string]*requestGate{}
	b.mu.Unlock()
	for _, g := range gates {
		g.unlock()
	}
}

func writeRateLimit429(w http.ResponseWriter) {
	w.Header().Set("X-RateLimit-Resource", "core")
	w.Header().Set("X-RateLimit-Limit", "5000")
	w.Header().Set("X-RateLimit-Remaining", "0")
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	w.Header().Set("Retry-After", "60")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
}

func (b *modelBackend) authAccount(r *http.Request) (modelAccount, string, bool) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	b.mu.Lock()
	defer b.mu.Unlock()
	if tok == "" || b.revoked[tok] {
		return modelAccount{}, tok, false
	}
	acc, ok := b.tokenOwners[tok]
	return acc, tok, ok
}

func (b *modelBackend) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/login/device/code":
		b.mu.Lock()
		b.codeSeq++
		code := fmt.Sprintf("dc-%04d", b.codeSeq)
		b.deviceCodes[code] = b.nextDevice
		b.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"device_code":%q,"user_code":"CODE-%04d","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`, code, b.codeSeq)
		return

	case "/login/oauth/access_token":
		_ = r.ParseForm()
		dc := r.Form.Get("device_code")
		b.mu.Lock()
		st, ok := b.deviceCodes[dc]
		b.mu.Unlock()
		if !ok || st.token == "" {
			_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
			return
		}
		if st.gate != nil {
			st.gate.markEntered()
			defer st.gate.markExited()
			select {
			case <-st.gate.release:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"bearer"}`, st.token)
		return

	case "/user":
		acc, _, ok := b.authAccount(r)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		b.mu.Lock()
		fail := b.failUserOnce
		b.failUserOnce = false
		b.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"transient error"}`))
			return
		}
		w.Header().Set("X-OAuth-Scopes", "repo")
		_, _ = fmt.Fprintf(w, `{"login":%q,"id":%d}`, acc.login, acc.id)
		return

	case "/graphql":
		acc, tok, ok := b.authAccount(r)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var reqBody struct {
			Variables struct {
				Q string `json:"q"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		tab := TabReview
		if strings.Contains(reqBody.Variables.Q, "author:@me") {
			tab = TabMine
		}
		b.mu.Lock()
		key := acc.login + "|" + tab
		g := b.listGates[key]
		if g != nil {
			delete(b.listGates, key)
		}
		b.mu.Unlock()
		if g != nil {
			g.tok = tok
			g.markEntered()
			defer g.markExited()
			select {
			case <-g.release:
			case <-r.Context().Done():
				return
			}
		}
		b.graphqlCounter.Add(1)
		if g != nil && g.rateLimit != rateLimitNone {
			if g.rateLimit == rateLimitBoth {
				b.mu.Lock()
				b.searchRateLimits[tok+"|"+tab] = true
				b.mu.Unlock()
			}
			writeRateLimit429(w)
			return
		}
		title := fmt.Sprintf("PR:%s:%s:%s", acc.login, tab, tok)
		repo := acc.login + "/priv"
		_, _ = fmt.Fprintf(w, `{"data":{"search":{"nodes":[{"number":%d,"title":%q,"url":"https://github.com/%s/pull/%d","updatedAt":"2026-11-27T10:00:00Z","repository":{"nameWithOwner":%q},"author":{"login":%q}}]}}}`,
			acc.id, title, repo, acc.id, repo, acc.login)
		return

	case "/search/issues":
		acc, tok, ok := b.authAccount(r)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		tab := TabReview
		if strings.Contains(r.URL.Query().Get("q"), "author:@me") {
			tab = TabMine
		}
		b.searchCounter.Add(1)
		b.mu.Lock()
		key := tok + "|" + tab
		limited := b.searchRateLimits[key]
		if limited {
			delete(b.searchRateLimits, key)
		}
		b.mu.Unlock()
		if limited {
			writeRateLimit429(w)
			return
		}
		title := fmt.Sprintf("PR:%s:%s:%s", acc.login, tab, tok)
		repo := acc.login + "/priv"
		_, _ = fmt.Fprintf(w, `{"items":[{"number":%d,"title":%q,"html_url":"https://github.com/%s/pull/%d","repository_url":"https://api.github.com/repos/%s","updated_at":"2026-11-27T10:00:00Z","pull_request":{},"user":{"login":%q}}]}`,
			acc.id, title, repo, acc.id, repo, acc.login)
		return

	case "/repos/org/repo/issues/1":
		acc, tok, ok := b.authAccount(r)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		b.mu.Lock()
		g := b.etagGates[acc.login]
		if g != nil {
			delete(b.etagGates, acc.login)
		}
		b.mu.Unlock()
		if g != nil {
			g.markEntered()
			defer g.markExited()
			select {
			case <-g.release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("ETag", fmt.Sprintf(`"etag-%s-%s"`, acc.login, tok))
		_, _ = fmt.Fprintf(w, `{"title":"ISSUE:%s:%s","state":"open","user":{"login":%q}}`, acc.login, tok, acc.login)
		return
	}

	if strings.HasPrefix(r.URL.Path, "/repos/org/repo/actions/jobs/") && strings.HasSuffix(r.URL.Path, "/logs") {
		acc, tok, ok := b.authAccount(r)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		idPart := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/org/repo/actions/jobs/"), "/logs")
		jobID, _ := strconv.ParseInt(idPart, 10, 64)
		b.mu.Lock()
		key := fmt.Sprintf("%s|%d", acc.login, jobID)
		g := b.jobGates[key]
		if g != nil {
			delete(b.jobGates, key)
		}
		b.mu.Unlock()
		if g != nil {
			g.markEntered()
			defer g.markExited()
			select {
			case <-g.release:
			case <-r.Context().Done():
				return
			}
		}
		b.jobLogCounter.Add(1)
		_, _ = fmt.Fprintf(w, "LOG:%s:%s:job%d", acc.login, tok, jobID)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func ownerFromPRTitle(title string) string {
	parts := strings.Split(title, ":")
	if len(parts) >= 2 && parts[0] == "PR" {
		return parts[1]
	}
	return ""
}

func ownerFromLogText(logText string) string {
	parts := strings.Split(logText, ":")
	if len(parts) >= 2 && parts[0] == "LOG" {
		return parts[1]
	}
	return ""
}

func ownerFromIssueTitle(title string) string {
	parts := strings.Split(title, ":")
	if len(parts) >= 2 && parts[0] == "ISSUE" {
		return parts[1]
	}
	return ""
}

type modelMachineSlot struct {
	mu    sync.Mutex
	owner string
	token string
	err   error
}

func (m *modelMachineSlot) set(owner, token string, err error) {
	m.mu.Lock()
	m.owner, m.token, m.err = owner, token, err
	m.mu.Unlock()
}

func (m *modelMachineSlot) fetch(context.Context, string) (string, error) {
	m.mu.Lock()
	tok, err := m.token, m.err
	m.mu.Unlock()
	if err != nil {
		return "", err
	}
	return tok, nil
}

type opKind int

const (
	opList opKind = iota
	opJobLog
	opETag
	opDevicePoll
)

type listOpResult struct {
	entries []Entry
	at      time.Time
	err     error
}

type jobLogOpResult struct {
	log     string
	pending bool
}

type etagOpResult struct {
	title string
	err   error
}

type pollOpResult struct {
	prompt connector.Prompt
	err    error
}

type listJoiner struct {
	ch       chan listOpResult
	cancel   context.CancelFunc
	canceled bool
}

type jobJoiner struct {
	ch chan jobJoinerResult
}

type jobJoinerResult struct {
	startGen uint64
	endGen   uint64
	log      string
	pending  bool
}

type inFlightOp struct {
	kind       opKind
	startGen   uint64
	startOwner string
	tab        string
	job        int64
	targetTok  string
	gate       *requestGate
	cancel     context.CancelFunc
	canceled   bool
	rateLimit  listRateLimitMode
	joiners    []*listJoiner
	jobJoiners []*jobJoiner
	doneCbHit  *atomic.Bool

	listDone chan listOpResult
	jobDone  chan jobLogOpResult
	etagDone chan etagOpResult
	pollDone chan pollOpResult
}

type authModelCounters struct {
	useMachine                 int
	useDevice                  int
	logout                     int
	machineOnlineActive        int
	machineOnlineOther         int
	checkVerified              int
	checkAccountChanged        int
	refresh401SameAccount      int
	refresh401AccountSwitch    int
	deviceCodeFinish           int
	deviceCodeSwitchAccount    int
	deviceCodeSuperseded       int
	deviceTokenLoadFenced      int
	listCompletedSameGen       int
	listJoinedSameGen          int
	listFencedCrossGen         int
	listNewGenUnblockedByStale int
	listCanceled               int
	jobLogCompletedSameGen     int
	jobLogJoinedSameGen        int
	jobLogFencedCrossGen       int
	jobLogNewGenUnblocked      int
	etagCompletedSameGen       int
	etagFencedCrossGen         int
	rateLimitFencedCrossGen    int
	rateLimitBothSameGen       int
	rateLimitFallbackOKSameGen int
}

type authModelHarness struct {
	t       *testing.T
	seed    uint64
	rng     *rand.Rand
	backend *modelBackend
	srv     *httptest.Server
	sec     *modelSecrets
	c       *Connector
	counts  *authModelCounters

	// Explicit reference FSM state.
	lastEpoch   uint64
	source      string
	machineID   string
	machines    map[string]*modelMachineSlot
	epochOwners map[uint64]string // epoch -> expected active owner ("" when signed out or not yet signed in)
	inFlight    []*inFlightOp
	history     []string
}

func newAuthModelHarness(t *testing.T, seed uint64, counts *authModelCounters) *authModelHarness {
	t.Helper()
	b := newModelBackend()
	srv := httptest.NewServer(http.HandlerFunc(b.serveHTTP))
	// LIFO cleanup: releaseAllGates runs before srv.Close so failing tests never deadlock.
	t.Cleanup(srv.Close)
	t.Cleanup(b.releaseAllGates)

	sec := &modelSecrets{}
	m1 := &modelMachineSlot{}
	m2 := &modelMachineSlot{}
	acc0 := modelAccounts[0]
	tok0 := b.issueToken(acc0, "m")
	m1.set(acc0.login, tok0, nil)

	c := New(Config{Auth: AuthConfig{FromMachine: "mac-1"}}, "Mac 1", m1.fetch)
	c.api, c.web = srv.URL, srv.URL
	c.UseSecrets(sec)

	initEpoch := c.AuthEpoch()
	return &authModelHarness{
		t:           t,
		seed:        seed,
		rng:         rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95)),
		backend:     b,
		srv:         srv,
		sec:         sec,
		c:           c,
		counts:      counts,
		lastEpoch:   initEpoch,
		source:      SourceMachine,
		machineID:   "mac-1",
		machines:    map[string]*modelMachineSlot{"mac-1": m1, "mac-2": m2},
		epochOwners: map[uint64]string{initEpoch: acc0.login},
	}
}

func (h *authModelHarness) logStep(step int, desc string) {
	h.history = append(h.history, fmt.Sprintf("step=%d(ep=%d): %s", step, h.c.AuthEpoch(), desc))
}

func (h *authModelHarness) failf(step int, format string, args ...any) {
	h.t.Helper()
	h.backend.releaseAllGates()
	msg := fmt.Sprintf(format, args...)
	h.t.Fatalf("seed=%d step=%d: %s\ntrace:\n%s", h.seed, step, msg, strings.Join(h.history, "\n"))
}

func (h *authModelHarness) activeOwner() string {
	if h.source == SourceMachine {
		slot := h.machines[h.machineID]
		slot.mu.Lock()
		defer slot.mu.Unlock()
		if slot.err != nil {
			return ""
		}
		return slot.owner
	}
	tok := h.sec.token()
	if tok == "" {
		return ""
	}
	if acc, ok := h.backend.ownerOf(tok); ok {
		return acc.login
	}
	return ""
}

func (h *authModelHarness) recordEpoch(step int, mustAdvance bool, why string) uint64 {
	cur := h.c.AuthEpoch()
	if cur < h.lastEpoch || cur == 0 {
		h.failf(step, "%s: auth epoch regressed %d -> %d", why, h.lastEpoch, cur)
	}
	if mustAdvance && cur <= h.lastEpoch {
		h.failf(step, "%s: auth epoch failed to advance (stayed at %d)", why, cur)
	}
	if cur > h.lastEpoch {
		h.lastEpoch = cur
		h.epochOwners[cur] = h.activeOwner()
	}
	return cur
}

func (h *authModelHarness) checkInvariants(step int, why string) {
	h.t.Helper()
	cur := h.recordEpoch(step, false, why)

	if got := h.c.Source(); got != h.source {
		h.failf(step, "%s: Source()=%q, want %q", why, got, h.source)
	}
	wantMachine := ""
	if h.source == SourceMachine {
		wantMachine = h.machineID
	}
	if got := h.c.MachineID(); got != wantMachine {
		h.failf(step, "%s: MachineID()=%q, want %q", why, got, wantMachine)
	}

	curOwner := h.epochOwners[cur]

	// Inspect in-memory token ownership.
	h.c.mu.Lock()
	memTok := h.c.token
	statusAcct := h.c.status.Account
	statusState := h.c.status.State
	h.c.mu.Unlock()

	if h.source == SourceDevice && h.sec.token() == "" && memTok != "" {
		h.failf(step, "%s: device token resurrected in memory (%q) while secrets store is empty", why, memTok)
	}
	if h.source == SourceMachine && h.sec.token() != "" {
		h.failf(step, "%s: secrets store still contains device token %q while on SourceMachine", why, h.sec.token())
	}
	if memTok != "" && curOwner != "" {
		if acc, ok := h.backend.ownerOf(memTok); ok && acc.login != curOwner {
			h.failf(step, "%s: in-memory token belongs to %q, want %q at epoch %d", why, acc.login, curOwner, cur)
		}
	}
	if statusState == connector.StateOK && curOwner != "" && statusAcct != "" && statusAcct != curOwner {
		h.failf(step, "%s: status account=%q, want %q at epoch %d", why, statusAcct, curOwner, cur)
	}
	if curOwner == "" && statusState == connector.StateOK {
		h.failf(step, "%s: signed-out epoch %d reports StateOK (account=%q)", why, cur, statusAcct)
	}

	// Inspect list cache and in-flight list readers for cross-account contamination.
	h.c.lists.mu.Lock()
	for tab, pl := range h.c.lists.tabs {
		for _, e := range pl.entries {
			gotOwner := ownerFromPRTitle(e.Title)
			if gotOwner != "" && (curOwner == "" || gotOwner != curOwner) {
				h.c.lists.mu.Unlock()
				h.failf(step, "%s: list cache[%s] contaminated with owner %q (want %q at epoch %d): %+v", why, tab, gotOwner, curOwner, cur, e)
			}
		}
	}
	for tab, r := range h.c.lists.reading {
		if r.gen > cur {
			h.c.lists.mu.Unlock()
			h.failf(step, "%s: list reading[%s] has future gen %d > cur %d", why, tab, r.gen, cur)
		}
	}
	h.c.lists.mu.Unlock()

	// Inspect etag / jobLog caches for cross-account contamination.
	h.c.etags.mu.Lock()
	for job, logText := range h.c.etags.logs {
		gotOwner := ownerFromLogText(logText)
		if gotOwner != "" && (curOwner == "" || gotOwner != curOwner) {
			h.c.etags.mu.Unlock()
			h.failf(step, "%s: job log cache[%d] contaminated with owner %q (want %q at epoch %d): %q", why, job, gotOwner, curOwner, cur, logText)
		}
	}
	for path, entry := range h.c.etags.m {
		var iss threadIssue
		if json.Unmarshal(entry.body, &iss) == nil {
			gotOwner := ownerFromIssueTitle(iss.Title)
			if gotOwner != "" && (curOwner == "" || gotOwner != curOwner) {
				h.c.etags.mu.Unlock()
				h.failf(step, "%s: etag cache[%s] contaminated with owner %q (want %q at epoch %d): %q", why, path, gotOwner, curOwner, cur, iss.Title)
			}
		}
	}
	h.c.etags.mu.Unlock()
}

func (h *authModelHarness) assertCachesEmpty(step int, why string) {
	h.t.Helper()
	h.c.lists.mu.Lock()
	listLen := len(h.c.lists.tabs)
	h.c.lists.mu.Unlock()
	h.c.etags.mu.Lock()
	etagLen, logLen := len(h.c.etags.m), len(h.c.etags.logs)
	h.c.etags.mu.Unlock()
	if listLen != 0 || etagLen != 0 || logLen != 0 {
		h.failf(step, "%s: caches not cleared: lists=%d etags=%d logs=%d", why, listLen, etagLen, logLen)
	}
	if h.c.ratesLow() || h.c.searchQuotaLow() || h.c.pauseLeft() > 0 {
		h.failf(step, "%s: rate state not cleared: rateLow=%v searchLow=%v pauseLeft=%v", why, h.c.ratesLow(), h.c.searchQuotaLow(), h.c.pauseLeft())
	}
}

func (h *authModelHarness) waitChan(step int, ch <-chan struct{}, label string) {
	h.t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		h.failf(step, "timed out waiting for %s", label)
	}
}

func (h *authModelHarness) findGatedList(tab string) *inFlightOp {
	for _, op := range h.inFlight {
		if op.kind == opList && op.tab == tab {
			return op
		}
	}
	return nil
}

func (h *authModelHarness) findGatedJob(job int64) *inFlightOp {
	for _, op := range h.inFlight {
		if op.kind == opJobLog && op.job == job {
			return op
		}
	}
	return nil
}

func (h *authModelHarness) findGatedETag() *inFlightOp {
	for _, op := range h.inFlight {
		if op.kind == opETag {
			return op
		}
	}
	return nil
}

func (h *authModelHarness) findGatedDevicePoll() *inFlightOp {
	for _, op := range h.inFlight {
		if op.kind == opDevicePoll {
			return op
		}
	}
	return nil
}

func (h *authModelHarness) releaseAndVerifyOp(step int, idx int, cancelInstead bool) {
	op := h.inFlight[idx]
	h.inFlight = append(h.inFlight[:idx], h.inFlight[idx+1:]...)

	curBeforeRelease := h.c.AuthEpoch()
	staleBeforeRelease := curBeforeRelease != op.startGen
	beforeSearchHits := h.backend.searchCounter.Load()
	beforeRatesLow := h.c.ratesLow()
	h.c.mu.Lock()
	beforePausedUntil := h.c.pausedUntil
	h.c.mu.Unlock()

	if cancelInstead && op.cancel != nil {
		op.canceled = true
		op.cancel()
		h.waitChan(step, op.gate.exited, "canceled handler exit")
		op.gate.unlock()
	} else {
		op.gate.unlock()
		h.waitChan(step, op.gate.exited, "handler exit")
	}

	switch op.kind {
	case opList:
		var res listOpResult
		select {
		case res = <-op.listDone:
		case <-time.After(5 * time.Second):
			h.failf(step, "timed out waiting for opList completion")
		}
		h.verifyListResult(step, op, res, staleBeforeRelease, op.canceled)
		for _, j := range op.joiners {
			var jres listOpResult
			select {
			case jres = <-j.ch:
			case <-time.After(5 * time.Second):
				h.failf(step, "timed out waiting for opList joiner completion")
			}
			h.verifyListResult(step, op, jres, staleBeforeRelease, op.canceled || j.canceled)
		}
		h.backend.clearSearchRateLimit(op.gate.tok, op.tab)
		if op.rateLimit != rateLimitNone && staleBeforeRelease {
			h.c.mu.Lock()
			afterPausedUntil := h.c.pausedUntil
			h.c.mu.Unlock()
			if (!beforeRatesLow && h.c.ratesLow()) || afterPausedUntil.After(beforePausedUntil) {
				h.failf(step, "stale rate-limited List (gen=%d) poisoned new epoch %d rate state", op.startGen, h.c.AuthEpoch())
			}
			if got := h.backend.searchCounter.Load(); got != beforeSearchHits {
				h.failf(step, "stale rate-limited List (gen=%d) fell back to REST search (%d -> %d)", op.startGen, beforeSearchHits, got)
			}
			h.counts.rateLimitFencedCrossGen++
		} else if op.rateLimit != rateLimitNone && !staleBeforeRelease && !op.canceled {
			if !h.c.ratesLow() || h.c.pauseLeft() <= 0 {
				h.failf(step, "same-gen rate-limited List (gen=%d, mode=%d) failed to record rate-limit pause", op.startGen, op.rateLimit)
			}
			if op.rateLimit == rateLimitGraphQLOnly && h.backend.searchCounter.Load() <= beforeSearchHits {
				h.failf(step, "GraphQL-429 List (gen=%d) did not exercise REST search fallback", op.startGen)
			}
		}

	case opJobLog:
		var res jobLogOpResult
		select {
		case res = <-op.jobDone:
		case <-time.After(5 * time.Second):
			h.failf(step, "timed out waiting for opJobLog completion")
		}
		h.verifyJobLogResult(step, op, res, staleBeforeRelease)
		for _, j := range op.jobJoiners {
			var jres jobJoinerResult
			select {
			case jres = <-j.ch:
			case <-time.After(5 * time.Second):
				h.failf(step, "timed out waiting for opJobLog joiner completion")
			}
			if jres.startGen == op.startGen {
				h.verifyJobLogResult(step, op, jobLogOpResult{log: jres.log, pending: jres.pending}, staleBeforeRelease)
			} else if !jres.pending && jres.log != "" && jres.startGen == jres.endGen {
				wantOwner := h.epochOwners[jres.startGen]
				if gotOwner := ownerFromLogText(jres.log); gotOwner != "" && (wantOwner == "" || gotOwner != wantOwner) {
					h.failf(step, "late JobLog joiner at epoch %d leaked owner %q, want %q", jres.startGen, gotOwner, wantOwner)
				}
			}
		}

	case opETag:
		var res etagOpResult
		select {
		case res = <-op.etagDone:
		case <-time.After(5 * time.Second):
			h.failf(step, "timed out waiting for opETag completion")
		}
		if staleBeforeRelease {
			if !errors.Is(res.err, ErrAccountChanged) && !errors.Is(res.err, context.Canceled) {
				h.failf(step, "stale cachedGet (gen=%d, cur=%d) returned (%q, %v), want ErrAccountChanged", op.startGen, h.c.AuthEpoch(), res.title, res.err)
			}
			h.counts.etagFencedCrossGen++
		} else if !op.canceled {
			if res.err != nil {
				h.failf(step, "same-gen cachedGet failed: %v", res.err)
			}
			if got := ownerFromIssueTitle(res.title); got != op.startOwner {
				h.failf(step, "same-gen cachedGet owner=%q, want %q (%q)", got, op.startOwner, res.title)
			}
			h.counts.etagCompletedSameGen++
		}

	case opDevicePoll:
		var res pollOpResult
		select {
		case res = <-op.pollDone:
		case <-time.After(5 * time.Second):
			h.failf(step, "timed out waiting for opDevicePoll completion")
		}
		if staleBeforeRelease {
			if res.prompt.Done {
				h.failf(step, "superseded pollDevice (gen=%d, cur=%d) unexpectedly completed: %+v", op.startGen, h.c.AuthEpoch(), res.prompt)
			}
			if h.sec.token() == op.targetTok {
				h.failf(step, "superseded pollDevice persisted stale token %q into secrets", op.targetTok)
			}
			h.counts.deviceCodeSuperseded++
		} else if res.err == nil && res.prompt.Done {
			h.recordEpoch(step, false, "gated pollDevice done")
			h.epochOwners[h.c.AuthEpoch()] = op.startOwner
			h.counts.deviceCodeFinish++
		}
	}

	h.checkInvariants(step, fmt.Sprintf("after release op kind=%d", op.kind))
}

func (h *authModelHarness) verifyListResult(step int, op *inFlightOp, res listOpResult, staleBeforeRelease, canceled bool) {
	h.t.Helper()
	if canceled {
		if res.err == nil {
			h.failf(step, "canceled List unexpectedly succeeded with entries=%+v", res.entries)
		}
		if len(res.entries) != 0 && staleBeforeRelease {
			h.failf(step, "canceled stale List leaked entries: %+v", res.entries)
		}
		if errors.Is(res.err, context.Canceled) || strings.Contains(res.err.Error(), "context canceled") {
			h.counts.listCanceled++
			return
		}
		if staleBeforeRelease && errors.Is(res.err, ErrAccountChanged) {
			h.counts.listFencedCrossGen++
			return
		}
		h.failf(step, "canceled List returned unexpected error: %v", res.err)
	}
	if staleBeforeRelease {
		if !errors.Is(res.err, ErrAccountChanged) {
			h.failf(step, "stale List (gen=%d, cur=%d) returned entries=%+v err=%v, want ErrAccountChanged", op.startGen, h.c.AuthEpoch(), res.entries, res.err)
		}
		if len(res.entries) != 0 {
			h.failf(step, "stale List returned entries alongside ErrAccountChanged: %+v", res.entries)
		}
		h.counts.listFencedCrossGen++
		return
	}
	if op.rateLimit == rateLimitBoth {
		if res.err == nil {
			h.failf(step, "rate-limited List(%s) unexpectedly succeeded", op.tab)
		}
		for _, e := range res.entries {
			if got := ownerFromPRTitle(e.Title); got != "" && got != op.startOwner {
				h.failf(step, "rate-limited List(%s) fallback cache leaked owner %q, want %q", op.tab, got, op.startOwner)
			}
		}
		h.counts.rateLimitBothSameGen++
		return
	}
	if op.rateLimit == rateLimitGraphQLOnly {
		if res.err != nil {
			h.failf(step, "GraphQL-429 REST-fallback List(%s) failed unexpectedly: %v", op.tab, res.err)
		}
		if len(res.entries) != 1 || ownerFromPRTitle(res.entries[0].Title) != op.startOwner {
			h.failf(step, "GraphQL-429 REST-fallback List(%s) owner mismatch: got %+v, want owner %q", op.tab, res.entries, op.startOwner)
		}
		h.counts.rateLimitFallbackOKSameGen++
		return
	}
	if res.err != nil {
		h.failf(step, "same-gen List(%s) failed unexpectedly: %v", op.tab, res.err)
	}
	if len(res.entries) != 1 || ownerFromPRTitle(res.entries[0].Title) != op.startOwner {
		h.failf(step, "same-gen List(%s) owner mismatch: got %+v, want owner %q", op.tab, res.entries, op.startOwner)
	}
	h.counts.listCompletedSameGen++
}

func (h *authModelHarness) verifyJobLogResult(step int, op *inFlightOp, res jobLogOpResult, staleBeforeRelease bool) {
	h.t.Helper()
	if res.pending {
		h.failf(step, "JobLog(%d) timed out pending after gate release", op.job)
	}
	if staleBeforeRelease {
		if res.log != "" {
			h.failf(step, "stale JobLog (gen=%d, cur=%d) returned %q, want empty", op.startGen, h.c.AuthEpoch(), res.log)
		}
		if op.doneCbHit != nil && op.doneCbHit.Load() {
			h.failf(step, "stale JobLog (gen=%d, cur=%d) invoked done callback", op.startGen, h.c.AuthEpoch())
		}
		h.counts.jobLogFencedCrossGen++
		return
	}
	if got := ownerFromLogText(res.log); got != op.startOwner {
		h.failf(step, "same-gen JobLog(%d) owner=%q, want %q (%q)", op.job, got, op.startOwner, res.log)
	}
	h.counts.jobLogCompletedSameGen++
}

func (h *authModelHarness) runSteps(steps int) {
	ctx := context.Background()
	h.c.check(ctx)
	h.checkInvariants(-1, "initial check")

	for step := range steps {
		roll := h.rng.IntN(100)
		switch {
		case roll < 11:
			// SwitchToMachine (UseMachine).
			id := "mac-1"
			name := "Mac 1"
			if h.rng.IntN(2) == 1 {
				id, name = "mac-2", "Mac 2"
			}
			acc := modelAccounts[h.rng.IntN(len(modelAccounts))]
			tok := h.backend.issueToken(acc, "m")
			slot := h.machines[id]
			slot.set(acc.login, tok, nil)

			h.logStep(step, fmt.Sprintf("UseMachine(%s -> %s)", id, acc.login))
			h.source = SourceMachine
			h.machineID = id
			h.c.UseMachine(ctx, id, name, slot.fetch)
			h.recordEpoch(step, true, "UseMachine")
			h.assertCachesEmpty(step, "UseMachine")
			if h.rng.IntN(3) != 0 {
				h.c.check(ctx)
			}
			h.counts.useMachine++

		case roll < 19:
			// SwitchToDevice (UseDevice).
			wasMachine := h.source == SourceMachine
			h.logStep(step, fmt.Sprintf("UseDevice(wasMachine=%t)", wasMachine))
			h.source = SourceDevice
			h.machineID = ""
			h.c.UseDevice()
			h.recordEpoch(step, wasMachine, "UseDevice")
			if wasMachine {
				h.assertCachesEmpty(step, "UseDevice from machine")
			}
			h.counts.useDevice++

		case roll < 27:
			// SignOut (Logout).
			h.logStep(step, "Logout")
			if err := h.c.Logout(ctx); err != nil {
				h.failf(step, "Logout failed: %v", err)
			}
			h.recordEpoch(step, true, "Logout")
			h.assertCachesEmpty(step, "Logout")
			if h.source == SourceDevice {
				if st := h.c.Status(ctx); st.State != connector.StateNotSignedIn || st.Account != "" {
					h.failf(step, "Logout on SourceDevice left status=%+v", st)
				}
			}
			h.counts.logout++

		case roll < 34:
			// MachineOnline (active or unrelated machine).
			pickActive := h.rng.IntN(2) == 0 && h.source == SourceMachine
			targetID := "mac-other"
			if pickActive {
				targetID = h.machineID
				acc := modelAccounts[h.rng.IntN(len(modelAccounts))]
				tok := h.backend.issueToken(acc, "mo")
				h.machines[targetID].set(acc.login, tok, nil)
			}
			before := h.c.AuthEpoch()
			h.logStep(step, fmt.Sprintf("MachineOnline(%s, active=%t)", targetID, pickActive))
			h.c.MachineOnline(targetID)
			if pickActive {
				h.recordEpoch(step, true, "MachineOnline active")
				h.assertCachesEmpty(step, "MachineOnline active")
				if h.rng.IntN(2) == 0 {
					h.c.check(ctx)
				}
				h.counts.machineOnlineActive++
			} else {
				if got := h.c.AuthEpoch(); got != before {
					h.failf(step, "MachineOnline(%s) unexpectedly bumped epoch %d -> %d", targetID, before, got)
				}
				h.counts.machineOnlineOther++
			}

		case roll < 43:
			// RefreshToken401 on SourceMachine (same account or account switch).
			if h.source != SourceMachine {
				h.stepCheck(step, ctx)
				break
			}
			slot := h.machines[h.machineID]
			// Ensure a token is loaded in memory first so 401 refresh actually fires.
			if _, err := h.c.currentToken(ctx, false); err != nil {
				h.stepCheck(step, ctx)
				break
			}
			h.c.mu.Lock()
			oldTok := h.c.token
			h.c.mu.Unlock()
			oldAcc, _ := h.backend.ownerOf(oldTok)
			sameAcc := h.rng.IntN(2) == 0
			newAcc := oldAcc
			if !sameAcc {
				for _, cand := range modelAccounts {
					if cand.login != oldAcc.login {
						newAcc = cand
						break
					}
				}
			}
			newTok := h.backend.issueToken(newAcc, "r401")
			h.backend.revoke(oldTok)
			slot.set(newAcc.login, newTok, nil)

			before := h.c.AuthEpoch()
			viaList := h.rng.IntN(2) == 0
			listTab := ""
			if viaList {
				startIdx := h.rng.IntN(len(modelTabs))
				for i := range modelTabs {
					cand := modelTabs[(startIdx+i)%len(modelTabs)]
					if ex := h.findGatedList(cand); ex == nil || ex.startGen != before {
						listTab = cand
						break
					}
				}
				if listTab == "" {
					viaList = false
				}
			}
			h.logStep(step, fmt.Sprintf("Refresh401(%s->%s, viaList=%t)", oldAcc.login, newAcc.login, viaList))
			if viaList {
				entries, _, err := h.c.List(ctx, listTab, true)
				if !errors.Is(err, ErrAccountChanged) {
					h.failf(step, "List across 401 token change returned entries=%+v err=%v, want ErrAccountChanged", entries, err)
				}
				if len(entries) != 0 {
					h.failf(step, "List across 401 token change leaked entries: %+v", entries)
				}
				h.recordEpoch(step, true, "Refresh401 via List")
				h.assertCachesEmpty(step, "Refresh401 via List")
			} else {
				h.c.check(ctx)
				h.recordEpoch(step, true, "Refresh401 via check")
				st := h.c.Status(ctx)
				if st.State != connector.StateOK || st.Account != newAcc.login {
					h.failf(step, "check after 401 refresh status=%+v, want StateOK/%s", st, newAcc.login)
				}
				if h.c.AuthEpoch() <= before {
					h.failf(step, "check after 401 token rotation did not bump authGen (%d)", before)
				}
			}
			if sameAcc {
				h.counts.refresh401SameAccount++
			} else {
				h.counts.refresh401AccountSwitch++
			}

		case roll < 51:
			// DeviceCodeStartAndFinish (synchronous, account-switch while signed in, or gated in-flight).
			if h.source != SourceDevice {
				h.source = SourceDevice
				h.machineID = ""
				h.c.UseDevice()
				h.recordEpoch(step, true, "UseDevice for device login")
				h.counts.useDevice++
			}
			prevOwner := h.activeOwner()
			acc := modelAccounts[h.rng.IntN(len(modelAccounts))]
			if prevOwner != "" && h.rng.IntN(2) == 0 {
				for _, cand := range modelAccounts {
					if cand.login != prevOwner {
						acc = cand
						break
					}
				}
			}
			tok := h.backend.issueToken(acc, "d")
			gated := h.rng.IntN(2) == 0 && h.findGatedDevicePoll() == nil

			h.logStep(step, fmt.Sprintf("DeviceLogin(%s->%s, gated=%t)", prevOwner, acc.login, gated))
			gate := h.backend.stageDeviceToken(acc, tok, gated)
			if _, err := h.c.LoginStep(ctx, "", nil); err != nil {
				h.failf(step, "startDevice failed: %v", err)
			}
			if gated {
				startGen := h.c.AuthEpoch()
				doneCh := make(chan pollOpResult, 1)
				go func() {
					p, err := h.c.LoginStep(ctx, "device", nil)
					doneCh <- pollOpResult{prompt: p, err: err}
				}()
				h.waitChan(step, gate.entered, "gated pollDevice entered")
				h.inFlight = append(h.inFlight, &inFlightOp{
					kind:       opDevicePoll,
					startGen:   startGen,
					startOwner: acc.login,
					targetTok:  tok,
					gate:       gate,
					pollDone:   doneCh,
				})
			} else {
				failUser := prevOwner != "" && prevOwner != acc.login && h.rng.IntN(2) == 0
				if failUser {
					h.backend.setFailUserOnce(true)
				}
				p, err := h.c.LoginStep(ctx, "device", nil)
				if err != nil {
					h.failf(step, "pollDevice error: %v", err)
				}
				if !failUser && (!p.Done || p.Account != acc.login) {
					h.failf(step, "pollDevice = %+v, want Done for %s", p, acc.login)
				}
				h.recordEpoch(step, true, "pollDevice finish")
				if prevOwner != "" && prevOwner != acc.login {
					h.assertCachesEmpty(step, "pollDevice account switch")
					h.counts.deviceCodeSwitchAccount++
				}
				if failUser {
					// Even after transient /user 500 during pollDevice, old account caches must be gone
					// and subsequent check succeeds cleanly for the new owner.
					h.c.check(ctx)
					if st := h.c.Status(ctx); st.State != connector.StateOK || st.Account != acc.login {
						h.failf(step, "post-failUser check status=%+v, want %s", st, acc.login)
					}
				}
				h.counts.deviceCodeFinish++
			}

		case roll < 57:
			// DeviceTokenLoadFenced: arm secrets.Load gate on SourceDevice, trigger Logout or UseMachine, release.
			if h.source != SourceDevice || h.sec.token() == "" {
				h.stepCheck(step, ctx)
				break
			}
			staleTok := h.sec.token()
			// Clear only in-memory c.token via UseDevice (same source) so currentToken must call secrets.Load.
			h.c.UseDevice()
			// Ensure c.devLoaded is false so loadDevice calls sec.Load.
			h.c.mu.Lock()
			h.c.devLoaded = false
			h.c.mu.Unlock()

			gate := h.sec.armLoadGate()
			type tokRes struct {
				tok string
				err error
			}
			loadDone := make(chan tokRes, 1)
			go func() {
				tok, err := h.c.currentToken(ctx, false)
				loadDone <- tokRes{tok: tok, err: err}
			}()
			h.waitChan(step, gate.entered, "secrets.Load entered")

			doLogout := h.rng.IntN(2) == 0
			h.logStep(step, fmt.Sprintf("DeviceTokenLoadFenced(logout=%t)", doLogout))
			if doLogout {
				logoutDone := make(chan error, 1)
				go func() {
					logoutDone <- h.c.Logout(ctx)
				}()
				// Also test bumping authGen via resetAuthState or waiting for Logout after release.
				gate.unlock()
				h.waitChan(step, gate.exited, "secrets.Load exited")
				if err := <-logoutDone; err != nil {
					h.failf(step, "concurrent Logout failed: %v", err)
				}
				got := <-loadDone
				if got.err == nil && got.tok == staleTok {
					// Even if load finished just before Logout took saving, Logout must still have cleared c.token.
					h.c.mu.Lock()
					afterTok := h.c.token
					h.c.mu.Unlock()
					if afterTok != "" {
						h.failf(step, "concurrent Logout left stale device token %q in memory", afterTok)
					}
				}
				h.recordEpoch(step, true, "concurrent Logout with device token load")
				h.assertCachesEmpty(step, "concurrent Logout with device token load")
				if st := h.c.Status(ctx); st.State != connector.StateNotSignedIn || st.Account != "" {
					h.failf(step, "concurrent Logout resurrected account: %+v", st)
				}
			} else {
				// Bump authGen while Load is blocked inside secrets.Load.
				h.c.resetAuthState()
				gate.unlock()
				h.waitChan(step, gate.exited, "secrets.Load exited")
				got := <-loadDone
				if !errors.Is(got.err, ErrAccountChanged) {
					h.failf(step, "fenced device token load returned (%q, %v), want ErrAccountChanged", got.tok, got.err)
				}
				h.c.mu.Lock()
				afterTok := h.c.token
				h.c.mu.Unlock()
				if afterTok == staleTok {
					h.failf(step, "fenced device token load resurrected %q into c.token", staleTok)
				}
				h.recordEpoch(step, true, "resetAuthState during device token load")
			}
			h.counts.deviceTokenLoadFenced++

		case roll < 70:
			// StartGatedList (or same-gen joiner, or unblocked new-gen List while stale List is still gated).
			owner := h.activeOwner()
			if owner == "" {
				h.stepCheck(step, ctx)
				break
			}
			tab := modelTabs[h.rng.IntN(len(modelTabs))]
			curGen := h.c.AuthEpoch()
			existing := h.findGatedList(tab)

			if existing != nil && existing.startGen != curGen {
				// A stale List from an older epoch is STILL in flight on this tab:
				// a new-gen List MUST complete immediately with the new owner's data and never block on it!
				h.logStep(step, fmt.Sprintf("ListNewGenUnblocked(%s, owner=%s, staleGen=%d)", tab, owner, existing.startGen))
				entries, _, err := h.c.List(ctx, tab, false)
				if err != nil || len(entries) != 1 || ownerFromPRTitle(entries[0].Title) != owner {
					h.failf(step, "new-gen List(%s) blocked/poisoned by stale gen %d: entries=%+v err=%v want owner=%q",
						tab, existing.startGen, entries, err, owner)
				}
				h.counts.listNewGenUnblockedByStale++
				break
			}

			// Under a core rate-limit pause, List serves same-gen cached entries even when fresh=true
			// without issuing a new GraphQL call or hitting listLooked.
			h.c.lists.mu.Lock()
			_, tabCached := h.c.lists.tabs[tab]
			h.c.lists.mu.Unlock()
			if tabCached && h.c.ratesLow() {
				h.logStep(step, fmt.Sprintf("ListCachedUnderRateLimit(%s, owner=%s)", tab, owner))
				beforeHits := h.backend.graphqlCounter.Load()
				entries, _, err := h.c.List(ctx, tab, true)
				if err != nil || len(entries) != 1 || ownerFromPRTitle(entries[0].Title) != owner {
					h.failf(step, "rate-limited cached List(%s) returned (%+v, %v), want owner %q", tab, entries, err, owner)
				}
				if gotHits := h.backend.graphqlCounter.Load(); gotHits != beforeHits {
					h.failf(step, "rate-limited cached List(%s) hit GraphQL unexpectedly: %d -> %d", tab, beforeHits, gotHits)
				}
				h.counts.listCompletedSameGen++
				break
			}

			if existing != nil && existing.startGen == curGen {
				// Spawn a same-generation joiner on the same tab (and occasionally cancel the joiner).
				// Use listLooked to deterministically confirm the joiner entered List at curGen before advancing.
				cancelJoiner := h.rng.IntN(3) == 0
				h.logStep(step, fmt.Sprintf("ListJoinSameGen(%s, owner=%s, cancel=%t)", tab, owner, cancelJoiner))
				joinEntered := make(chan struct{})
				var enterOnce sync.Once
				prevHook := listLooked
				listLooked = func(string) { enterOnce.Do(func() { close(joinEntered) }) }
				jctx, jcancel := context.WithCancel(WithAuthEpoch(ctx, curGen))
				jch := make(chan listOpResult, 1)
				go func() {
					entries, at, err := h.c.List(jctx, tab, true)
					jch <- listOpResult{entries: entries, at: at, err: err}
				}()
				h.waitChan(step, joinEntered, "List joiner entered")
				listLooked = prevHook
				if cancelJoiner {
					jcancel()
					var jres listOpResult
					select {
					case jres = <-jch:
					case <-time.After(5 * time.Second):
						h.failf(step, "timed out waiting for canceled List joiner")
					}
					if !errors.Is(jres.err, context.Canceled) && !errors.Is(jres.err, ErrAccountChanged) {
						h.failf(step, "canceled List joiner returned (%+v, %v), want context.Canceled or ErrAccountChanged", jres.entries, jres.err)
					}
					h.counts.listCanceled++
				} else {
					existing.joiners = append(existing.joiners, &listJoiner{ch: jch, cancel: jcancel})
					h.counts.listJoinedSameGen++
				}
				break
			}

			// Start a fresh gated List.
			rlMode := rateLimitNone
			switch h.rng.IntN(5) {
			case 0:
				rlMode = rateLimitBoth
			case 1:
				rlMode = rateLimitGraphQLOnly
			}
			gate := h.backend.armListGate(owner, tab, rlMode)
			opCtx, cancel := context.WithCancel(ctx)
			doneCh := make(chan listOpResult, 1)
			h.logStep(step, fmt.Sprintf("StartGatedList(%s, owner=%s, rl=%d)", tab, owner, rlMode))
			go func() {
				entries, at, err := h.c.List(opCtx, tab, true)
				doneCh <- listOpResult{entries: entries, at: at, err: err}
			}()
			h.waitChan(step, gate.entered, "gated List entered")
			h.inFlight = append(h.inFlight, &inFlightOp{
				kind:       opList,
				startGen:   curGen,
				startOwner: owner,
				tab:        tab,
				gate:       gate,
				cancel:     cancel,
				rateLimit:  rlMode,
				listDone:   doneCh,
			})

		case roll < 78:
			// StartGatedJobLog (or same-gen joiner, or new-gen unblocked JobLog while stale JobLog is gated).
			owner := h.activeOwner()
			if owner == "" {
				h.stepCheck(step, ctx)
				break
			}
			job := modelJobs[h.rng.IntN(len(modelJobs))]
			curGen := h.c.AuthEpoch()
			existing := h.findGatedJob(job)

			if existing != nil && existing.startGen == curGen {
				h.logStep(step, fmt.Sprintf("JobLogJoinSameGen(%d, owner=%s)", job, owner))
				// First prove deduplication deterministically: a short-wait joiner returns pending without a second HTTP fetch.
				beforeHits := h.backend.jobLogCounter.Load()
				if logText, pending := h.c.JobLog("org/repo", job, time.Millisecond, nil); !pending || logText != "" {
					h.failf(step, "JobLog same-gen pending joiner = (%q, pending=%v), want empty pending", logText, pending)
				}
				if gotHits := h.backend.jobLogCounter.Load(); gotHits != beforeHits {
					h.failf(step, "JobLog same-gen joiner triggered extra HTTP fetch: %d -> %d", beforeHits, gotHits)
				}
				// Also spawn a blocking joiner that waits until the gate releases.
				jch := make(chan jobJoinerResult, 1)
				go func() {
					sGen := h.c.AuthEpoch()
					logText, pending := h.c.JobLog("org/repo", job, 5*time.Second, nil)
					eGen := h.c.AuthEpoch()
					jch <- jobJoinerResult{startGen: sGen, endGen: eGen, log: logText, pending: pending}
				}()
				existing.jobJoiners = append(existing.jobJoiners, &jobJoiner{ch: jch})
				h.counts.jobLogJoinedSameGen++
				break
			}
			if existing != nil && existing.startGen != curGen {
				h.logStep(step, fmt.Sprintf("JobLogNewGenUnblocked(%d, owner=%s, staleGen=%d)", job, owner, existing.startGen))
				logText, pending := h.c.JobLog("org/repo", job, 5*time.Second, nil)
				if pending || ownerFromLogText(logText) != owner {
					h.failf(step, "new-gen JobLog(%d) blocked/poisoned by stale gen %d: log=%q pending=%v want owner=%q",
						job, existing.startGen, logText, pending, owner)
				}
				h.counts.jobLogNewGenUnblocked++
				break
			}

			// Clear any already-cached entry for this job in the current epoch only if we want a network hit.
			h.c.etags.mu.Lock()
			_, alreadyCached := h.c.etags.logs[job]
			h.c.etags.mu.Unlock()
			if alreadyCached {
				// Verify cached read belongs to current owner.
				logText, pending := h.c.JobLog("org/repo", job, time.Second, nil)
				if pending || ownerFromLogText(logText) != owner {
					h.failf(step, "cached JobLog(%d) returned (%q, pending=%v), want owner %q", job, logText, pending, owner)
				}
				h.counts.jobLogCompletedSameGen++
				break
			}

			gate := h.backend.armJobGate(owner, job)
			var cbHit atomic.Bool
			doneCh := make(chan jobLogOpResult, 1)
			h.logStep(step, fmt.Sprintf("StartGatedJobLog(%d, owner=%s)", job, owner))
			go func() {
				logText, pending := h.c.JobLog("org/repo", job, 5*time.Second, func() { cbHit.Store(true) })
				doneCh <- jobLogOpResult{log: logText, pending: pending}
			}()
			h.waitChan(step, gate.entered, "gated JobLog entered")
			h.inFlight = append(h.inFlight, &inFlightOp{
				kind:       opJobLog,
				startGen:   curGen,
				startOwner: owner,
				job:        job,
				gate:       gate,
				doneCbHit:  &cbHit,
				jobDone:    doneCh,
			})

		case roll < 84:
			// StartGatedETag (cachedGet).
			owner := h.activeOwner()
			if owner == "" || h.findGatedETag() != nil {
				h.stepCheck(step, ctx)
				break
			}
			// Only arm HTTP gate when the path is not freshly cached.
			h.c.etags.mu.Lock()
			_, cached := h.c.etags.m["/repos/org/repo/issues/1"]
			h.c.etags.mu.Unlock()
			if cached {
				var iss threadIssue
				if err := h.c.cachedGet(ctx, "/repos/org/repo/issues/1", &iss); err != nil {
					h.failf(step, "cached cachedGet failed: %v", err)
				}
				if got := ownerFromIssueTitle(iss.Title); got != owner {
					h.failf(step, "cached cachedGet owner=%q, want %q", got, owner)
				}
				h.counts.etagCompletedSameGen++
				break
			}
			curGen := h.c.AuthEpoch()
			gate := h.backend.armETagGate(owner)
			opCtx, cancel := context.WithCancel(ctx)
			doneCh := make(chan etagOpResult, 1)
			h.logStep(step, fmt.Sprintf("StartGatedETag(owner=%s)", owner))
			go func() {
				var iss threadIssue
				err := h.c.cachedGet(opCtx, "/repos/org/repo/issues/1", &iss)
				doneCh <- etagOpResult{title: iss.Title, err: err}
			}()
			h.waitChan(step, gate.entered, "gated ETag entered")
			h.inFlight = append(h.inFlight, &inFlightOp{
				kind:       opETag,
				startGen:   curGen,
				startOwner: owner,
				gate:       gate,
				cancel:     cancel,
				etagDone:   doneCh,
			})

		default:
			// Release or cancel one random in-flight operation, or run check() / in-place SetToken account change.
			if len(h.inFlight) > 0 {
				idx := h.rng.IntN(len(h.inFlight))
				cancelInstead := h.inFlight[idx].cancel != nil && h.rng.IntN(3) == 0
				h.logStep(step, fmt.Sprintf("ReleaseInFlight(idx=%d, kind=%d, cancel=%t)", idx, h.inFlight[idx].kind, cancelInstead))
				h.releaseAndVerifyOp(step, idx, cancelInstead)
				continue
			}
			h.stepCheck(step, ctx)
		}

		h.checkInvariants(step, "end of step")
	}

	// Drain all remaining in-flight ops in a seeded random permutation.
	for len(h.inFlight) > 0 {
		idx := h.rng.IntN(len(h.inFlight))
		h.releaseAndVerifyOp(steps, idx, false)
	}

	// Final convergence check: a clean read under the settled account sees ONLY its own data (or fails cleanly if signed out).
	h.c.check(ctx)
	h.checkInvariants(steps+1, "final settled check")
	owner := h.activeOwner()
	if owner == "" {
		if entries, _, err := h.c.List(ctx, TabReview, false); err == nil || len(entries) != 0 {
			h.failf(steps+1, "settled signed-out List returned (%+v, %v), want error and empty entries", entries, err)
		}
		if logText, pending := h.c.JobLog("org/repo", modelJobs[0], time.Second, nil); pending || logText != "" {
			h.failf(steps+1, "settled signed-out JobLog returned (%q, pending=%v), want empty", logText, pending)
		}
	} else {
		entries, _, err := h.c.List(ctx, TabReview, false)
		if err != nil || len(entries) != 1 || ownerFromPRTitle(entries[0].Title) != owner {
			h.failf(steps+1, "settled List returned (%+v, %v), want owner %q", entries, err, owner)
		}
		logText, pending := h.c.JobLog("org/repo", modelJobs[0], 5*time.Second, nil)
		if pending || ownerFromLogText(logText) != owner {
			h.failf(steps+1, "settled JobLog returned (%q, pending=%v), want owner %q", logText, pending, owner)
		}
		var iss threadIssue
		if err := h.c.cachedGet(ctx, "/repos/org/repo/issues/1", &iss); err != nil || ownerFromIssueTitle(iss.Title) != owner {
			h.failf(steps+1, "settled cachedGet returned (%q, %v), want owner %q", iss.Title, err, owner)
		}
	}
	// Verify cache generation fencing holds even if authGen advances before clearAccountCaches runs.
	h.verifyLazyCacheFence(steps + 2)
}

func (h *authModelHarness) verifyLazyCacheFence(step int) {
	ctx := context.Background()
	accA := modelAccounts[0]
	accB := modelAccounts[1]
	tokA := h.backend.issueToken(accA, "lazyA")
	tokB := h.backend.issueToken(accB, "lazyB")
	h.machines["mac-1"].set(accA.login, tokA, nil)
	h.source = SourceMachine
	h.machineID = "mac-1"
	h.c.UseMachine(ctx, "mac-1", "Mac 1", h.machines["mac-1"].fetch)
	epochA := h.recordEpoch(step, true, "lazy fence setup A")
	h.c.check(ctx)

	if entries, _, err := h.c.List(ctx, TabReview, true); err != nil || len(entries) != 1 || ownerFromPRTitle(entries[0].Title) != accA.login {
		h.failf(step, "lazy fence populate List: %+v %v", entries, err)
	}
	if logText, pending := h.c.JobLog("org/repo", modelJobs[0], 5*time.Second, nil); pending || ownerFromLogText(logText) != accA.login {
		h.failf(step, "lazy fence populate JobLog: %q %v", logText, pending)
	}
	var iss threadIssue
	if err := h.c.cachedGet(ctx, "/repos/org/repo/issues/1", &iss); err != nil || ownerFromIssueTitle(iss.Title) != accA.login {
		h.failf(step, "lazy fence populate cachedGet: %q %v", iss.Title, err)
	}

	// Simulate the exact scheduling window after invalidateAccountLocked() and before clearAccountCaches().
	h.machines["mac-2"].set(accB.login, tokB, nil)
	h.c.mu.Lock()
	h.c.source, h.c.machineID, h.c.machine, h.c.fetch, h.c.token = SourceMachine, "mac-2", "Mac 2", h.machines["mac-2"].fetch, ""
	h.c.scopes, h.c.scopesKnown = nil, false
	h.c.invalidateAccountLocked()
	h.c.mu.Unlock()
	h.machineID = "mac-2"
	h.recordEpoch(step, true, "lazy fence window B")

	if entries, _, err := h.c.List(ctx, TabReview, false); err != nil || len(entries) != 1 || ownerFromPRTitle(entries[0].Title) != accB.login {
		h.failf(step, "lazy fence List leaked prior epoch cache before clearAccountCaches: %+v %v", entries, err)
	}
	if logText, pending := h.c.JobLog("org/repo", modelJobs[0], 5*time.Second, nil); pending || ownerFromLogText(logText) != accB.login {
		h.failf(step, "lazy fence JobLog leaked prior epoch cache before clearAccountCaches: %q %v", logText, pending)
	}
	iss = threadIssue{}
	if err := h.c.cachedGet(ctx, "/repos/org/repo/issues/1", &iss); err != nil || ownerFromIssueTitle(iss.Title) != accB.login {
		h.failf(step, "lazy fence cachedGet leaked prior epoch cache before clearAccountCaches: %q %v", iss.Title, err)
	}

	// A context pinned to epochA must never receive epochB's cached entries either.
	staleCtx := WithAuthEpoch(ctx, epochA)
	if entries, _, err := h.c.List(staleCtx, TabReview, false); !errors.Is(err, ErrAccountChanged) || len(entries) != 0 {
		h.failf(step, "stale WithAuthEpoch List hit newer cache: entries=%+v err=%v", entries, err)
	}
	if logText, ok := h.c.jobLog(staleCtx, "org/repo", modelJobs[0]); ok || logText != "" {
		h.failf(step, "stale WithAuthEpoch jobLog hit newer cache: log=%q ok=%v", logText, ok)
	}
	iss = threadIssue{}
	if err := h.c.cachedGet(staleCtx, "/repos/org/repo/issues/1", &iss); !errors.Is(err, ErrAccountChanged) {
		h.failf(step, "stale WithAuthEpoch cachedGet hit newer cache: title=%q err=%v", iss.Title, err)
	}
}

func (h *authModelHarness) stepCheck(step int, ctx context.Context) {
	// Occasionally rotate in-memory c.token on SourceMachine to exercise check()'s verified account-change branch.
	if h.source == SourceMachine && h.c.Status(ctx).State == connector.StateOK && h.rng.IntN(3) == 0 {
		prevOwner := h.activeOwner()
		var nextAcc modelAccount
		for _, cand := range modelAccounts {
			if cand.login != prevOwner {
				nextAcc = cand
				break
			}
		}
		tok := h.backend.issueToken(nextAcc, "set")
		h.machines[h.machineID].set(nextAcc.login, tok, nil)
		h.c.mu.Lock()
		h.c.token = tok
		h.c.mu.Unlock()
		h.logStep(step, fmt.Sprintf("SetToken+Check(%s->%s)", prevOwner, nextAcc.login))
		h.c.check(ctx)
		h.recordEpoch(step, true, "SetToken+Check account change")
		h.assertCachesEmpty(step, "SetToken+Check account change")
		if st := h.c.Status(ctx); st.State != connector.StateOK || st.Account != nextAcc.login {
			h.failf(step, "SetToken+Check status=%+v, want %s", st, nextAcc.login)
		}
		h.counts.checkAccountChanged++
		return
	}
	h.logStep(step, "Check")
	h.c.check(ctx)
	owner := h.activeOwner()
	if owner != "" {
		st := h.c.Status(ctx)
		if st.State == connector.StateOK && st.Account != owner {
			h.failf(step, "Check status=%+v, want account %q", st, owner)
		}
		if st.State == connector.StateOK {
			h.counts.checkVerified++
		}
	}
}

func TestAuthGenerationModelProperties(t *testing.T) {
	var counts authModelCounters
	for seed := uint64(1); seed <= 16; seed++ {
		h := newAuthModelHarness(t, seed, &counts)
		h.runSteps(90)
	}

	// Anti-vacuity gates: every modeled transition and fencing class must be reached.
	checks := []struct {
		name string
		n    int
	}{
		{"useMachine", counts.useMachine},
		{"useDevice", counts.useDevice},
		{"logout", counts.logout},
		{"machineOnlineActive", counts.machineOnlineActive},
		{"machineOnlineOther", counts.machineOnlineOther},
		{"checkVerified", counts.checkVerified},
		{"checkAccountChanged", counts.checkAccountChanged},
		{"refresh401SameAccount", counts.refresh401SameAccount},
		{"refresh401AccountSwitch", counts.refresh401AccountSwitch},
		{"deviceCodeFinish", counts.deviceCodeFinish},
		{"deviceCodeSwitchAccount", counts.deviceCodeSwitchAccount},
		{"deviceCodeSuperseded", counts.deviceCodeSuperseded},
		{"deviceTokenLoadFenced", counts.deviceTokenLoadFenced},
		{"listCompletedSameGen", counts.listCompletedSameGen},
		{"listJoinedSameGen", counts.listJoinedSameGen},
		{"listFencedCrossGen", counts.listFencedCrossGen},
		{"listNewGenUnblockedByStale", counts.listNewGenUnblockedByStale},
		{"listCanceled", counts.listCanceled},
		{"jobLogCompletedSameGen", counts.jobLogCompletedSameGen},
		{"jobLogJoinedSameGen", counts.jobLogJoinedSameGen},
		{"jobLogFencedCrossGen", counts.jobLogFencedCrossGen},
		{"jobLogNewGenUnblocked", counts.jobLogNewGenUnblocked},
		{"etagCompletedSameGen", counts.etagCompletedSameGen},
		{"etagFencedCrossGen", counts.etagFencedCrossGen},
		{"rateLimitFencedCrossGen", counts.rateLimitFencedCrossGen},
		{"rateLimitBothSameGen", counts.rateLimitBothSameGen},
		{"rateLimitFallbackOKSameGen", counts.rateLimitFallbackOKSameGen},
	}
	for _, c := range checks {
		if c.n == 0 {
			t.Fatalf("anti-vacuity gate failed: transition class %s was never exercised", c.name)
		}
	}
}

func TestAuthGenerationConcurrentRaceProperties(t *testing.T) {
	for seed := uint64(1); seed <= 4; seed++ {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			b := newModelBackend()
			srv := httptest.NewServer(http.HandlerFunc(b.serveHTTP))
			t.Cleanup(srv.Close)

			sec := &modelSecrets{}
			initTok := b.issueToken(modelAccounts[0], "m")
			initFetch := func(context.Context, string) (string, error) { return initTok, nil }
			curMachineOwner := modelAccounts[0].login

			c := New(Config{Auth: AuthConfig{FromMachine: "mac-1"}}, "Mac 1", initFetch)
			c.api, c.web = srv.URL, srv.URL
			c.UseSecrets(sec)

			var epochMu sync.RWMutex
			epochOwners := map[uint64]string{c.AuthEpoch(): modelAccounts[0].login}
			recordEpoch := func(ep uint64, owner string) {
				epochMu.Lock()
				epochOwners[ep] = owner
				epochMu.Unlock()
			}
			ownerForEpoch := func(ep uint64) (string, bool) {
				epochMu.RLock()
				o, ok := epochOwners[ep]
				epochMu.RUnlock()
				return o, ok
			}

			ctx := context.Background()
			c.check(ctx)

			stop := make(chan struct{})
			var errMu sync.Mutex
			var firstErr error
			fail := func(msg string) {
				errMu.Lock()
				if firstErr == nil {
					firstErr = errors.New(msg)
				}
				errMu.Unlock()
			}

			var readersWG sync.WaitGroup
			for worker := range 3 {
				readersWG.Add(1)
				go func(id int) {
					defer readersWG.Done()
					wrng := rand.New(rand.NewPCG(seed*100+uint64(id)+1, 0x9e3779b97f4a7c15))
					for {
						select {
						case <-stop:
							return
						default:
						}
						beforeGen := c.AuthEpoch()
						switch wrng.IntN(3) {
						case 0:
							tab := modelTabs[wrng.IntN(len(modelTabs))]
							entries, _, err := c.List(ctx, tab, wrng.IntN(3) == 0)
							afterGen := c.AuthEpoch()
							if err == nil && beforeGen == afterGen {
								if want, ok := ownerForEpoch(beforeGen); ok {
									for _, e := range entries {
										if got := ownerFromPRTitle(e.Title); got != "" && got != want {
											fail(fmt.Sprintf("List(%s) at stable epoch %d leaked owner %q, want %q", tab, beforeGen, got, want))
										}
									}
								}
							}
						case 1:
							job := modelJobs[wrng.IntN(len(modelJobs))]
							logText, pending := c.JobLog("org/repo", job, 200*time.Millisecond, nil)
							afterGen := c.AuthEpoch()
							if !pending && logText != "" && beforeGen == afterGen {
								if want, ok := ownerForEpoch(beforeGen); ok {
									if got := ownerFromLogText(logText); got != "" && got != want {
										fail(fmt.Sprintf("JobLog(%d) at stable epoch %d leaked owner %q, want %q", job, beforeGen, got, want))
									}
								}
							}
						case 2:
							var iss threadIssue
							err := c.cachedGet(ctx, "/repos/org/repo/issues/1", &iss)
							afterGen := c.AuthEpoch()
							if err == nil && beforeGen == afterGen {
								if want, ok := ownerForEpoch(beforeGen); ok {
									if got := ownerFromIssueTitle(iss.Title); got != "" && got != want {
										fail(fmt.Sprintf("cachedGet at stable epoch %d leaked owner %q, want %q", beforeGen, got, want))
									}
								}
							}
						}
					}
				}(worker)
			}

			rng := rand.New(rand.NewPCG(seed, 0x243f6a8885a308d3))
			prevGen := c.AuthEpoch()
			for range 60 {
				switch rng.IntN(5) {
				case 0, 1:
					acc := modelAccounts[rng.IntN(len(modelAccounts))]
					tok := b.issueToken(acc, "rc")
					fetch := func(context.Context, string) (string, error) { return tok, nil }
					curMachineOwner = acc.login
					if rng.IntN(2) == 0 {
						c.UseMachine(ctx, "mac-1", "Mac 1", fetch)
					} else {
						c.UseMachine(ctx, "mac-2", "Mac 2", fetch)
					}
					ep := c.AuthEpoch()
					if ep <= prevGen {
						fail(fmt.Sprintf("UseMachine did not advance epoch: %d -> %d", prevGen, ep))
					}
					prevGen = ep
					recordEpoch(ep, acc.login)
				case 2:
					wasMachine := c.Source() != SourceDevice
					c.UseDevice()
					ep := c.AuthEpoch()
					if wasMachine && ep <= prevGen {
						fail(fmt.Sprintf("UseDevice from machine did not advance epoch: %d -> %d", prevGen, ep))
					}
					if ep < prevGen {
						fail(fmt.Sprintf("UseDevice regressed epoch: %d -> %d", prevGen, ep))
					}
					prevGen = ep
					if wasMachine {
						recordEpoch(ep, "")
					}
				case 3:
					if c.Source() != SourceDevice {
						c.UseDevice()
						ep := c.AuthEpoch()
						if ep <= prevGen {
							fail(fmt.Sprintf("UseDevice before LoginStep did not advance epoch: %d -> %d", prevGen, ep))
						}
						prevGen = ep
						recordEpoch(ep, "")
					}
					acc := modelAccounts[rng.IntN(len(modelAccounts))]
					tok := b.issueToken(acc, "rd")
					b.stageDeviceToken(acc, tok, false)
					if _, err := c.LoginStep(ctx, "", nil); err == nil {
						if p, err := c.LoginStep(ctx, "device", nil); err == nil && p.Done {
							ep := c.AuthEpoch()
							if ep <= prevGen {
								fail(fmt.Sprintf("LoginStep did not advance epoch: %d -> %d", prevGen, ep))
							}
							prevGen = ep
							recordEpoch(ep, acc.login)
						}
					}
				case 4:
					if err := c.Logout(ctx); err != nil {
						fail(fmt.Sprintf("Logout error: %v", err))
					}
					ep := c.AuthEpoch()
					if ep <= prevGen {
						fail(fmt.Sprintf("Logout did not advance epoch: %d -> %d", prevGen, ep))
					}
					prevGen = ep
					if c.Source() == SourceDevice {
						recordEpoch(ep, "")
					} else {
						recordEpoch(ep, curMachineOwner)
					}
				}
			}

			close(stop)
			readersWG.Wait()
			if firstErr != nil {
				t.Fatal(firstErr)
			}
		})
	}
}

func TestPollDeviceAtomicEpochCommitNoStaleTokenLeak(t *testing.T) {
	b := newModelBackend()
	srv := httptest.NewServer(http.HandlerFunc(b.serveHTTP))
	t.Cleanup(srv.Close)

	sec := &modelSecrets{}
	c := New(Config{}, "", nil)
	c.api, c.web = srv.URL, srv.URL
	c.UseSecrets(sec)

	ctx := context.Background()
	c.check(ctx)
	signedOutEpoch := c.AuthEpoch()

	bob := modelAccounts[1]
	bobTok := b.issueToken(bob, "dev")
	b.stageDeviceToken(bob, bobTok, false)
	if _, err := c.LoginStep(ctx, "", nil); err != nil {
		t.Fatalf("startDevice: %v", err)
	}

	listEntered := make(chan struct{})
	var listEnterOnce sync.Once
	oldListHook := listLooked
	listLooked = func(string) { listEnterOnce.Do(func() { close(listEntered) }) }
	t.Cleanup(func() { listLooked = oldListHook })

	listDone := make(chan listOpResult, 1)
	var listEndGen atomic.Uint64
	tokDone := make(chan struct {
		tok string
		gen uint64
		err error
	}, 1)

	oldSaveHook := pollDeviceAfterSave
	pollDeviceAfterSave = func() {
		// While pollDevice has persisted bob's token to secrets and has not yet
		// committed the new auth generation, old-epoch state must remain untouched
		// and concurrent readers must never observe bob's token under signedOutEpoch.
		if got := c.AuthEpoch(); got != signedOutEpoch {
			t.Errorf("epoch advanced before commit: got %d, want %d", got, signedOutEpoch)
		}
		if via := c.Status(ctx).Via; via != "" {
			t.Errorf("Status().Via leaked %q before epoch commit", via)
		}
		c.mu.Lock()
		devTok, memTok := c.dev.Token, c.token
		c.mu.Unlock()
		if devTok != "" || memTok != "" {
			t.Errorf("device token published before authGen increment: dev=%q token=%q", devTok, memTok)
		}

		go func() {
			entries, at, err := c.List(ctx, TabMine, true)
			listEndGen.Store(c.AuthEpoch())
			listDone <- listOpResult{entries: entries, at: at, err: err}
		}()
		go func() {
			tok, gen, err := c.currentTokenWithGen(ctx, false)
			tokDone <- struct {
				tok string
				gen uint64
				err error
			}{tok: tok, gen: gen, err: err}
		}()
		select {
		case <-listEntered:
		case <-time.After(5 * time.Second):
			t.Errorf("timed out waiting for concurrent List to reach listLooked")
		}
	}
	t.Cleanup(func() { pollDeviceAfterSave = oldSaveHook })

	p, err := c.LoginStep(ctx, "device", nil)
	if err != nil || !p.Done || p.Account != bob.login {
		t.Fatalf("pollDevice = (%+v, %v), want Done for %s", p, err, bob.login)
	}
	newEpoch := c.AuthEpoch()
	if newEpoch <= signedOutEpoch {
		t.Fatalf("pollDevice did not advance epoch: %d -> %d", signedOutEpoch, newEpoch)
	}

	var lres listOpResult
	select {
	case lres = <-listDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for concurrent List")
	}
	if !errors.Is(lres.err, ErrAccountChanged) || len(lres.entries) != 0 {
		t.Fatalf("concurrent List across pollDevice commit returned (entries=%+v, err=%v, endGen=%d), want ErrAccountChanged and empty entries",
			lres.entries, lres.err, listEndGen.Load())
	}

	select {
	case tres := <-tokDone:
		if tres.err == nil && tres.gen == signedOutEpoch {
			t.Fatalf("concurrent currentTokenWithGen leaked token %q at signed-out epoch %d", tres.tok, signedOutEpoch)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for concurrent currentTokenWithGen")
	}
}

func TestPollDeviceRollbackRestoresPriorDeviceToken(t *testing.T) {
	b := newModelBackend()
	srv := httptest.NewServer(http.HandlerFunc(b.serveHTTP))
	t.Cleanup(srv.Close)

	alice := modelAccounts[0]
	bob := modelAccounts[1]
	aliceTok := b.issueToken(alice, "devA")
	bobTok := b.issueToken(bob, "devB")

	sec := &modelSecrets{data: []byte(fmt.Sprintf(`{"token":%q}`, aliceTok))}
	c := New(Config{}, "", nil)
	c.api, c.web = srv.URL, srv.URL
	c.UseSecrets(sec)

	ctx := context.Background()
	c.check(ctx)
	aliceEpoch := c.AuthEpoch()
	if st := c.Status(ctx); st.State != connector.StateOK || st.Account != alice.login {
		t.Fatalf("initial status = %+v, want alice", st)
	}

	b.stageDeviceToken(bob, bobTok, false)
	if _, err := c.LoginStep(ctx, "", nil); err != nil {
		t.Fatalf("startDevice: %v", err)
	}

	oldSaveHook := pollDeviceAfterSave
	pollDeviceAfterSave = func() {
		// Supersede the pending device code while pollDevice holds saving after persisting bobTok.
		if _, err := c.LoginStep(ctx, "", nil); err != nil {
			t.Errorf("superseding startDevice: %v", err)
		}
	}
	t.Cleanup(func() { pollDeviceAfterSave = oldSaveHook })

	p, err := c.LoginStep(ctx, "device", nil)
	if err != nil {
		t.Fatalf("pollDevice error: %v", err)
	}
	if p.Done {
		t.Fatalf("superseded pollDevice unexpectedly completed: %+v", p)
	}
	if got := sec.token(); got != aliceTok {
		t.Fatalf("superseded pollDevice corrupted prior device secret: got %q, want %q", got, aliceTok)
	}
	if got := c.AuthEpoch(); got != aliceEpoch {
		t.Fatalf("superseded pollDevice unexpectedly bumped epoch %d -> %d", aliceEpoch, got)
	}
	if st := c.Status(ctx); st.State != connector.StateOK || st.Account != alice.login {
		t.Fatalf("status after superseded pollDevice = %+v, want alice", st)
	}
}
