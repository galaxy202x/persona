package lightning

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/core"
	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/coretest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const testKey = "lit_sa_test-key-000001"

// fake is Lightning's API as the SDK's source shows it. Every answer it gives passes hook first, when one is set.
type fake struct {
	*httptest.Server
	t *testing.T

	mu     sync.Mutex
	tokens int    // access tokens issued
	valid  string // the one accepted now
	life   int    // expires_in
	counts map[string]int
	bodies map[string]string
	hook   func(w http.ResponseWriter, r *http.Request) bool // true: it answered
	answer map[string]string                                 // GET path?page_token → body
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, life: 3600, counts: map[string]int{}, bodies: map[string]string{}, answer: map[string]string{
		"/v1/memberships": `{"memberships":[{"projectId":"ts1","balance":11.5,"freeCreditsEnabled":true,
			"nextFreeCreditsGrant":"2027-01-01T00:00:00Z","currentStorageBytes":"6200000000","freeStorageBytes":"10000000000"}]}`,
		"/v1/projects/ts1":                  `{"id":"ts1","projectSettings":{"startStudioOnSpotInstance":true}}`,
		"/v1/projects/ts1/cloudspaces":      `{"cloudspaces":[` + stopped + `]}`,
		"/v1/projects/ts1/cloudspaces/st-1": stopped,
	}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

const stopped = `{"id":"st-1","name":"dev","displayName":"Dev box","stopReason":"USER_STOP_WORKLOAD_REASON_AUTO_SLEEP",
	"codeConfig":{"computeConfig":{"name":"cpu-4"}},"codeStatus":{}}`

func inPhase(phase, more string) string {
	return `{"id":"st-1","name":"dev","codeConfig":{"computeConfig":{"name":"cpu-4"}},"codeStatus":{"inUse":{"phase":"` + phase + `"` + more + `}}}`
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	what := r.Method + " " + r.URL.Path
	f.counts[what]++
	f.bodies[what] = string(raw)
	if f.hook != nil && f.hook(w, r) {
		return
	}
	if what == "POST /oidc/token" {
		if string(raw) != "client_secret="+testKey+"&grant_type=client_credentials" {
			f.t.Errorf("token request %q", raw)
		}
		f.tokens++
		f.valid = fmt.Sprintf("access-token-%04d", f.tokens)
		fmt.Fprintf(w, `{"access_token":%q,"expires_in":%d}`, f.valid, f.life)
		return
	}
	if strings.Contains(r.Header.Get("Authorization")+r.URL.String()+string(raw), testKey) {
		f.t.Errorf("the key itself went to %s", what)
	}
	if r.Header.Get("Authorization") != "Bearer "+f.valid {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, `{"message":"bad %s"}`, r.Header.Get("Authorization"))
		return
	}
	key := r.URL.Path
	if p := r.URL.Query().Get("page_token"); p != "" {
		key += "?" + p
	}
	body, ok := f.answer[key]
	switch {
	case r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/start") || strings.HasSuffix(r.URL.Path, "/stop")):
		fmt.Fprint(w, `{}`)
	case r.Method == http.MethodGet && ok:
		fmt.Fprint(w, body)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"not found"}`)
	}
}

func (f *fake) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fake) count(what string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[what]
}

func (f *fake) provider(secret string) *core.Provider {
	f.t.Helper()
	a, err := New(Config{Tokens: secret, BaseURL: f.URL, HTTP: f.Client()})
	if err != nil {
		f.t.Fatal(err)
	}
	a.(*adapter).look = time.Millisecond
	return coretest.Provider(a, nil)
}

var ref = wire.CloudInstanceRef{Account: "default", ID: "ts1/st-1"}

func read(t *testing.T, p *core.Provider, locale string) wire.CloudInstance {
	t.Helper()
	in, err := p.Instance(context.Background(), wire.CloudInstanceParams{Instance: ref, Locale: locale})
	if err != nil {
		t.Fatal(err)
	}
	coretest.Valid(t, "cloud.instance", in)
	return in
}

func act(p *core.Provider, kind wire.CloudActionKind, id string) (wire.CloudActionResult, error) {
	return p.Action(context.Background(), wire.CloudActionParams{Instance: ref, Action: kind, RequestID: wire.CloudRequestID(id), Locale: "en"})
}

func TestKeys(t *testing.T) {
	for _, bad := range []string{"", "personal-api-key", "lit_sa_", "lit_sa_a b", "ok=lit_sa_good1\nold=abcdef"} {
		if _, err := New(Config{Tokens: bad}); coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
			t.Errorf("%q: %v", bad, err)
		} else {
			coretest.NoLeak(t, err.Error(), "personal-api-key", "abcdef")
		}
	}
}

func TestStates(t *testing.T) {
	start, stop := wire.CloudActionKindStart, wire.CloudActionKindStop
	for _, c := range []struct {
		phase string
		state wire.CloudInstanceState
		offer wire.CloudActionKind
	}{
		{"", wire.CloudInstanceStateStopped, start},
		{phasePrefix + "STOPPED", wire.CloudInstanceStateStopped, start},
		{phasePrefix + "RUNNING", wire.CloudInstanceStateRunning, stop},
		{phasePrefix + "PENDING", wire.CloudInstanceStateStarting, stop},
		{phasePrefix + "IMAGE_BUILDING", wire.CloudInstanceStateStarting, stop},
		{phasePrefix + "STOPPING", wire.CloudInstanceStateStopping, ""},
		{phasePrefix + "DELETED", wire.CloudInstanceStateTerminated, ""},
		{phasePrefix + "FAILED", wire.CloudInstanceStateUnknown, ""},
		{phasePrefix + "UNSPECIFIED", wire.CloudInstanceStateUnknown, ""},
		{"SOMETHING_NEW", wire.CloudInstanceStateUnknown, ""},
	} {
		f := newFake(t)
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = inPhase(c.phase, "")
		in := read(t, f.provider(testKey), "en")
		if in.State != c.state {
			t.Errorf("%q: state %s, want %s", c.phase, in.State, c.state)
		}
		for _, kind := range []wire.CloudActionKind{start, stop} {
			if core.Offers(in.Actions, kind) != (kind == c.offer) {
				t.Errorf("%q: offers %v, want only %q", c.phase, in.Actions, c.offer)
			}
		}
		if c.state == wire.CloudInstanceStateUnknown && !strings.Contains(in.StateDetail, strings.TrimPrefix(c.phase, phasePrefix)) {
			t.Errorf("%q: the detail does not say it: %q", c.phase, in.StateDetail)
		}
	}
}

func TestEvictedIsPreempted(t *testing.T) {
	f := newFake(t)
	f.answer["/v1/projects/ts1/cloudspaces/st-1"] = strings.Replace(stopped, "AUTO_SLEEP", "EVICTED_SPOT", 1)
	if in := read(t, f.provider(testKey), "en"); in.State != wire.CloudInstanceStatePreempted || !core.Offers(in.Actions, wire.CloudActionKindStart) {
		t.Fatalf("%+v", in)
	}
}

func TestOutOfCredits(t *testing.T) {
	for reason, want := range map[string]string{"ORGANIZATION_OUT_OF_FUNDS": "已停止：组织额度用完", "TEAMSPACE_OUT_OF_FUNDS": "已停止：额度用完", "OUT_OF_FUNDS": "已停止：额度用完"} {
		f := newFake(t)
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = strings.Replace(stopped, "AUTO_SLEEP", reason, 1)
		if d := read(t, f.provider(testKey), "zh-Hans").StateDetail; !strings.HasPrefix(d, want+" · ") {
			t.Errorf("%s: %q", reason, d)
		}
	}
}

func TestDetail(t *testing.T) {
	f := newFake(t)
	p := f.provider(testKey)
	in := read(t, p, "en")
	if want := "Went to sleep after being idle · Without Persona Link in ~/.lightning_studio/on_start.sh, it may use credits and stay offline · " +
		"Saved machine cpu-4, may start on the default one (price not reported) · Balance reported: 11.5 · " +
		"next free credits 2027-01-01 · storage used 6.2 GB (10.0 GB free)"; in.StateDetail != want {
		t.Errorf("stopped:\n got %q\nwant %q", in.StateDetail, want)
	}
	if in.DisplayName != "Dev box" || in.Spec != nil || in.ConsoleURL != consoleURL {
		t.Errorf("%+v", in)
	}
	if zh := read(t, p, "zh-Hans").StateDetail; zh != "闲置后自动休眠 · 没把 Persona Link 写进 ~/.lightning_studio/on_start.sh 时，开机可能花了额度却仍然离线 · "+
		"保存的机型 cpu-4，实际可能用默认机型（价格未报告） · 报告的余额：11.5 · 下次赠送额度 2027-01-01 · 已用存储 6.2 GB（免费 10.0 GB）" {
		t.Errorf("zh: %q", zh)
	}

	// Running: the machine in use and its price, the addresses, and that Persona Link needs the start script.
	f.set(func() {
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = inPhase(phasePrefix+"RUNNING",
			`,"computeConfig":{"name":"lit-t4-1","spot":true},"price":0.55,"instanceRegion":"us-east-1","publicIpAddress":"192.0.2.7","privateIpAddress":"10.0.0.7"`)
	})
	in = read(t, p, "en")
	for _, want := range []string{"on_start.sh", "Machine lit-t4-1 (price reported: 0.55)", "Balance reported: 11.5"} {
		if !strings.Contains(in.StateDetail, want) {
			t.Errorf("running: %q lacks %q", in.StateDetail, want)
		}
	}
	if in.Region != "us-east-1" || !slices.Equal(in.PublicIps, []string{"192.0.2.7"}) || in.Lifecycle == nil || !in.Lifecycle.Spot || in.Spec.Size != "lit-t4-1" {
		t.Errorf("running: %+v", in)
	}
	f.set(func() {
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = inPhase(phasePrefix+"RUNNING", `,"free":true`)
	})
	if d := read(t, p, "en").StateDetail; !strings.Contains(d, "Machine cpu-4 (marked free by Lightning)") {
		t.Errorf("free: %q", d)
	}

	// What Lightning leaves out, or writes in a way this version does not read, is left out and never made up.
	f.set(func() {
		f.answer["/v1/memberships"] = `{"memberships":[{"projectId":"ts1","balance":{"units":"1"},"nextFreeCreditsGrant":"soon"}]}`
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = `{"id":"st-1","stopDetail":"The disk was full."}`
	})
	if d := read(t, p, "en").StateDetail; d != "The disk was full. · Without Persona Link in ~/.lightning_studio/on_start.sh, it may use credits and stay offline · Machine type and price not reported" {
		t.Errorf("sparse: %q", d)
	}

	// The credits come from a second request: the Studio is answered without them.
	f.set(func() { delete(f.answer, "/v1/memberships") })
	if in := read(t, p, "en"); in.State != wire.CloudInstanceStateStopped || strings.Contains(in.StateDetail, "Balance") {
		t.Errorf("without credits: %+v", in)
	}
}

func TestJoinDropsWholeNotes(t *testing.T) {
	long := strings.Repeat("字", 200)
	if got := join([]string{long, "", strings.Repeat("a", 120), "short"}); got != long+" · short" {
		t.Fatalf("%q", got)
	}
}

func list(t *testing.T, p *core.Provider) wire.CloudInstanceList {
	t.Helper()
	l, err := p.Instances(context.Background(), wire.CloudInstancesParams{Refresh: true, Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	coretest.Valid(t, "cloud.instances", l)
	return l
}

func TestListReadsEveryPageAndTeamspace(t *testing.T) {
	f := newFake(t)
	f.answer["/v1/memberships"] = `{"memberships":[{"projectId":"ts1"},{"projectId":"ts2"}]}`
	f.answer["/v1/projects/ts1/cloudspaces"] = `{"cloudspaces":[{"id":"a"},{"id":"../b"}],"nextPageToken":"p2"}`
	f.answer["/v1/projects/ts1/cloudspaces?p2"] = `{"cloudspaces":[{"id":"c"}],"nextPageToken":""}`
	f.answer["/v1/projects/ts2/cloudspaces"] = `{"cloudspaces":[{"id":"d"}]}`
	l := list(t, f.provider(testKey))
	var ids []string
	for _, in := range l.Instances {
		ids = append(ids, string(in.ID))
	}
	if !slices.Equal(ids, []string{"ts1/a", "ts1/c", "ts2/d"}) || l.Partial {
		t.Fatalf("%v partial %v", ids, l.Partial)
	}
	if f.tokens != 1 {
		t.Fatalf("%d sign-ins for one list", f.tokens)
	}
}

func TestListIsPartial(t *testing.T) {
	f := newFake(t)
	f.answer["/v1/memberships"] = `{"memberships":[{"projectId":"ts1"},{"projectId":"gone"}]}`
	p := f.provider(testKey)
	if l := list(t, p); len(l.Instances) != 1 || !l.Partial || !strings.Contains(l.Detail, "default") {
		t.Fatalf("one teamspace failed: %+v", l)
	}
	// A page that names itself as the next one ends the reading, and the list says it is not whole.
	f.set(func() {
		f.answer["/v1/memberships"] = `{"memberships":[{"projectId":"ts1"}]}`
		f.answer["/v1/projects/ts1/cloudspaces"] = `{"cloudspaces":[{"id":"a"}],"nextPageToken":"p"}`
		f.answer["/v1/projects/ts1/cloudspaces?p"] = `{"cloudspaces":[{"id":"b"}],"nextPageToken":"p"}`
	})
	if l := list(t, p); len(l.Instances) != 2 || !l.Partial {
		t.Fatalf("a looping page: %+v", l)
	}
	f.set(func() { f.answer["/v1/memberships"] = `{"memberships":[{"projectId":"gone"}]}` })
	if _, err := p.Instances(context.Background(), wire.CloudInstancesParams{Refresh: true}); coretest.Code(err) != wire.CloudErrorCodeNotFound {
		t.Fatalf("nothing could be read: %v", err)
	}
	f.set(func() { f.answer["/v1/memberships"] = `{}` })
	if l := list(t, p); len(l.Instances) != 0 || l.Partial {
		t.Fatalf("no teamspace: %+v", l)
	}
}

func TestKeyRefused(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		code   wire.CloudErrorCode
	}{
		{401, `{"error":"invalid_client","error_description":"` + testKey + ` expired"}`, wire.CloudErrorCodeNotSignedIn},
		{400, `{"error":"unsupported_grant_type"}`, wire.CloudErrorCodeNotSignedIn},
		{429, ``, wire.CloudErrorCodeRateLimited},
		{503, `upstream ` + testKey, wire.CloudErrorCodeFailed}, // says nothing about the key
		{200, `{"access_token":"","expires_in":3600}`, wire.CloudErrorCodeFailed},
		{200, `{"access_token":"access-token-0001","expires_in":0}`, wire.CloudErrorCodeFailed},
		{200, `<html>`, wire.CloudErrorCodeFailed},
	} {
		f := newFake(t)
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			w.WriteHeader(c.status)
			fmt.Fprint(w, c.body)
			return true
		}
		_, err := f.provider(testKey).Instance(context.Background(), wire.CloudInstanceParams{Instance: ref, Locale: "en"})
		if coretest.Code(err) != c.code {
			t.Errorf("%d %s: %v", c.status, c.body, err)
		}
		coretest.NoLeak(t, fmt.Sprint(err), testKey, "access-token")
	}
}

func TestTokenIsRenewed(t *testing.T) {
	f := newFake(t)
	p := f.provider(testKey)
	read(t, p, "en")
	read(t, p, "en")
	if f.tokens != 1 {
		t.Fatalf("%d sign-ins for two reads", f.tokens)
	}
	// Lightning ends the token early: one renewal, and the read still answers.
	f.set(func() { f.valid = "another" })
	read(t, p, "en")
	if f.tokens != 2 {
		t.Fatalf("%d sign-ins after a 401", f.tokens)
	}
	// A 401 that a new token does not cure is asked twice, not forever.
	f.set(func() {
		f.counts = map[string]int{}
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/oidc/token" {
				return false
			}
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
	})
	if _, err := act(p, wire.CloudActionKindStart, "r1"); coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Fatalf("still 401: %v", err)
	}
	if n := f.count("GET /v1/projects/ts1/cloudspaces/st-1"); n != 2 {
		t.Fatalf("asked %d times", n)
	}
}

func TestTokenNearItsEnd(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	a, err := New(Config{Tokens: testKey, BaseURL: f.URL, HTTP: f.Client(), Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	p := coretest.Provider(a, nil)
	read(t, p, "en")
	now = now.Add(time.Hour - refreshMargin + time.Second)
	read(t, p, "en")
	if f.tokens != 2 {
		t.Fatalf("%d sign-ins near the end", f.tokens)
	}
	// An early renewal that Lightning cannot serve does not stop a token that still works; an ended one does.
	f.set(func() {
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/oidc/token" {
				w.WriteHeader(http.StatusBadGateway)
				return true
			}
			return false
		}
	})
	now = now.Add(time.Hour - refreshMargin + time.Second)
	read(t, p, "en")
	now = now.Add(refreshMargin)
	if _, err := p.Instance(context.Background(), wire.CloudInstanceParams{Instance: ref}); coretest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("an ended token: %v", err)
	}
}

func TestStart(t *testing.T) {
	f := newFake(t)
	p := f.provider(testKey)
	for range 2 { // the hub's second try with the same id must not start it twice
		res, err := act(p, wire.CloudActionKindStart, "r1")
		if err != nil || res.Status != wire.CloudActionStatusAccepted || !strings.Contains(res.Message, "Saved machine cpu-4, may start on the default one (price not reported)") {
			t.Fatalf("%+v %v", res, err)
		}
		coretest.Valid(t, "cloud.action", res)
	}
	const path = "POST /v1/projects/ts1/cloudspaces/st-1/start"
	if n := f.count(path); n != 1 {
		t.Fatalf("started %d times", n)
	}
	// No machine is chosen: only the teamspace's interruptible setting goes along.
	if body := f.bodies[path]; body != `{"compute_config":{"spot":true}}` {
		t.Fatalf("body %s", body)
	}
}

func TestStartAndStopByState(t *testing.T) {
	const post = "POST /v1/projects/ts1/cloudspaces/st-1/"
	for _, c := range []struct {
		phase       string
		start, stop string // "done", "accepted" or an error code
	}{
		{"", "accepted", "done"},
		{phasePrefix + "RUNNING", "done", "accepted"},
		{phasePrefix + "PENDING", "invalid_state", "accepted"},
		{phasePrefix + "STOPPING", "invalid_state", "invalid_state"},
		{phasePrefix + "FAILED", "invalid_state", "invalid_state"},
	} {
		f := newFake(t)
		f.answer["/v1/projects/ts1/cloudspaces/st-1"] = inPhase(c.phase, "")
		p := f.provider(testKey)
		for kind, want := range map[wire.CloudActionKind]string{wire.CloudActionKindStart: c.start, wire.CloudActionKindStop: c.stop} {
			res, err := act(p, kind, string(kind))
			got := string(res.Status)
			if err != nil {
				got = string(coretest.Code(err))
			}
			if got != want {
				t.Errorf("%q %s: %s, want %s", c.phase, kind, got, want)
			}
			if sent := f.count(post+string(kind)) == 1; sent != (want == "accepted") {
				t.Errorf("%q %s: sent %v", c.phase, kind, sent)
			}
		}
		if body := f.bodies[post+"stop"]; body != "" {
			t.Errorf("stop has a body: %s", body)
		}
	}
	if _, err := act(newFake(t).provider(testKey), wire.CloudActionKindReboot, "r"); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Errorf("reboot: %v", err)
	}
}

func TestStartRefused(t *testing.T) {
	for _, c := range []struct {
		status int
		words  string
		code   wire.CloudErrorCode
		again  bool // the same request id is sent again
	}{
		{429, "slow down", wire.CloudErrorCodeRateLimited, true},
		{429, "no capacity for lit-t4-1", wire.CloudErrorCodeCapacity, false},
		{503, "no machines of this type are free", wire.CloudErrorCodeCapacity, false},
		{400, "insufficient credits", wire.CloudErrorCodeRefused, false},
		{402, "", wire.CloudErrorCodeRefused, false},
		{403, "role may not start Studios", wire.CloudErrorCodeRefused, false},
		{412, "the Studio is being deleted", wire.CloudErrorCodeInvalidState, false},
		{409, "busy", wire.CloudErrorCodeInvalidState, false},
		{500, "oops", wire.CloudErrorCodeFailed, false},
	} {
		f := newFake(t)
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/start") {
				return false
			}
			w.WriteHeader(c.status)
			fmt.Fprintf(w, `{"message":%q}`, c.words)
			return true
		}
		p := f.provider(testKey)
		for range 2 {
			if _, err := act(p, wire.CloudActionKindStart, "r1"); coretest.Code(err) != c.code || !strings.Contains(err.Error(), c.words) {
				t.Errorf("%d %q: %v", c.status, c.words, err)
			}
		}
		if n := f.count("POST /v1/projects/ts1/cloudspaces/st-1/start"); (n == 2) != c.again {
			t.Errorf("%d %q: sent %d times", c.status, c.words, n)
		}
	}
}

// Lightning accepts a start and only then says that it cannot be: the reason is the action's answer, and shows in the
// Studio's notes when it comes too late for that.
func TestStartFailsAfterItWasAccepted(t *testing.T) {
	const status = "/v1/projects/ts1/cloudspaces/st-1/codestatus"
	for _, c := range []struct {
		alert string
		code  wire.CloudErrorCode
		says  string
	}{
		{`{"severity":"SERVER_ALERT_SEVERITY_ERROR","message":"No machines of this type are free"}`, wire.CloudErrorCodeCapacity, "No machines of this type are free"},
		{`{"message":"Insufficient credits"}`, wire.CloudErrorCodeRefused, "Insufficient credits"},
		{`{"type":"IMAGE_PULL"}`, wire.CloudErrorCodeRefused, "IMAGE_PULL"},
	} {
		f := newFake(t)
		looks := 0
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != status {
				return false
			}
			switch looks++; looks {
			case 1:
				w.WriteHeader(http.StatusBadGateway) // one look that fails says nothing
			case 2:
				fmt.Fprint(w, `{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_PENDING"}}`)
			default:
				fmt.Fprint(w, `{"requested":{"alerts":[`+c.alert+`]}}`)
			}
			return true
		}
		if _, err := act(f.provider(testKey), wire.CloudActionKindStart, "r1"); coretest.Code(err) != c.code || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", c.alert, err)
		}
		if looks != 3 {
			t.Errorf("%s: looked %d times", c.alert, looks)
		}
	}

	// a phase that Lightning's own client takes for a failed start is one, with or without words for it
	for _, c := range []struct {
		body string
		code wire.CloudErrorCode
		says string
	}{
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_FAILED"}}`, wire.CloudErrorCodeFailed, "FAILED"},
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_FAILED","statusMessage":"The image is broken"}}`, wire.CloudErrorCodeFailed, "The image is broken"},
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_FAILED"},"requested":{"alerts":[{"message":"No machines of this type are free"}]}}`, wire.CloudErrorCodeCapacity, "No machines of this type are free"},
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_STOPPING"}}`, wire.CloudErrorCodeFailed, "STOPPING"},
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_STOPPED"}}`, wire.CloudErrorCodeFailed, "STOPPED"},
		{`{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_DELETED"}}`, wire.CloudErrorCodeFailed, "DELETED"},
	} {
		f := newFake(t)
		f.answer[status] = c.body
		if _, err := act(f.provider(testKey), wire.CloudActionKindStart, "r1"); coretest.Code(err) != c.code || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", c.body, err)
		}
	}

	// what the machine before this start left behind says nothing about it
	old := newFake(t)
	old.answer[status] = `{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_STOPPED","cloudSpaceInstanceId":"before"}}`
	old.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/start") {
			return false
		}
		fmt.Fprint(w, `{"cloudSpaceInstanceId":"this"}`)
		return true
	}
	if res, err := act(old.provider(testKey), wire.CloudActionKindStart, "r1"); err != nil || res.Status != wire.CloudActionStatusAccepted {
		t.Errorf("an old machine's phase: %+v %v", res, err)
	}

	// a start that nothing is said about, or that runs, is accepted
	f := newFake(t)
	f.answer[status] = `{"inUse":{"phase":"CLOUD_SPACE_INSTANCE_STATE_RUNNING"}}`
	if res, err := act(f.provider(testKey), wire.CloudActionKindStart, "r1"); err != nil || res.Status != wire.CloudActionStatusAccepted || f.count("GET "+status) != 1 {
		t.Errorf("%+v %v after %d looks", res, err, f.count("GET "+status))
	}

	for phase, state := range map[string]wire.CloudInstanceState{"": wire.CloudInstanceStateStopped, "PENDING": wire.CloudInstanceStateStarting,
		phasePrefix + "FAILED": wire.CloudInstanceStateUnknown, phasePrefix + "STOPPING": wire.CloudInstanceStateStopping} {
		f.set(func() {
			f.answer["/v1/projects/ts1/cloudspaces/st-1"] = `{"id":"st-1","codeStatus":{"inUse":{"phase":"` + phase + `"},"requested":{"alerts":[{"message":"No machines of this type are free"}]}}}`
		})
		if in := read(t, f.provider(testKey), "en"); in.State != state || !strings.HasPrefix(in.StateDetail, "Lightning reports: No machines of this type are free · ") {
			t.Errorf("%q: %+v", phase, in)
		}
	}
}

// A failure before the start was sent leaves the request open: the same id starts it once Lightning answers again.
func TestStartAfterAFailedLook(t *testing.T) {
	f := newFake(t)
	broken := "/v1/projects/ts1"
	f.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != broken {
			return false
		}
		w.WriteHeader(http.StatusInternalServerError)
		return true
	}
	p := f.provider(testKey)
	if _, err := act(p, wire.CloudActionKindStart, "r1"); err == nil {
		t.Fatal("started without knowing the teamspace's setting")
	}
	f.set(func() { broken = "" })
	if res, err := act(p, wire.CloudActionKindStart, "r1"); err != nil || res.Status != wire.CloudActionStatusAccepted {
		t.Fatalf("%+v %v", res, err)
	}
}

// Lightning echoing the key or the access token, in a name, an id or an error, does not get it out of the program.
func TestNothingLeaks(t *testing.T) {
	f := newFake(t)
	const token = "access-token-0001"
	echo := token + " " + testKey
	f.answer["/v1/projects/ts1/cloudspaces"] = `{"cloudspaces":[{"id":"st-1","displayName":"` + echo + `","stopDetail":"` + echo + `"},{"id":"` + token + `"}]}`
	f.answer["/v1/projects/ts1/cloudspaces/st-1"] = `{"id":"st-1","name":"` + echo + `","codeConfig":{"computeConfig":{"name":"` + echo + `"}}}`
	f.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/start") {
			return false
		}
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, `{"message":"%s and Bearer other-token-9999"}`, echo)
		return true
	}
	p := f.provider(testKey)
	l := list(t, p)
	if len(l.Instances) != 1 {
		t.Errorf("a Studio whose id is a credential was listed: %+v", l)
	}
	_, err := act(p, wire.CloudActionKindStart, "r1")
	if err == nil {
		t.Fatal("the start did not fail")
	}
	for _, v := range []any{l, read(t, p, "en"), err.Error()} {
		raw, _ := json.Marshal(v)
		coretest.NoLeak(t, string(raw), testKey, token, "other-token-9999")
	}
}

func TestAccountsAndRefs(t *testing.T) {
	f := newFake(t)
	p := f.provider("work=" + testKey)
	for _, r := range []wire.CloudInstanceRef{
		{Account: "default", ID: "ts1/st-1"}, {Account: "work", ID: "ts1"}, {Account: "work", ID: "ts1/../st-1"},
		{Account: "work", ID: "ts1/st-1/start"}, {Account: "work", ID: "/st-1"}, {Account: "work", ID: "ts1/other"},
	} {
		if _, err := p.Instance(context.Background(), wire.CloudInstanceParams{Instance: r}); coretest.Code(err) != wire.CloudErrorCodeNotFound {
			t.Errorf("%v: %v", r, err)
		}
	}
	if in, err := p.Instance(context.Background(), wire.CloudInstanceParams{Instance: wire.CloudInstanceRef{Account: "work", ID: "ts1/st-1"}}); err != nil || in.Account != "work" {
		t.Errorf("%+v %v", in, err)
	}
	if _, err := p.Snapshots(context.Background(), wire.CloudSnapshotsParams{Instance: ref}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Errorf("snapshots: %v", err)
	}
}

func TestAccessTokenWaiterHonoursContext(t *testing.T) {
	f := newFake(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	f.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/oidc/token" {
			return false
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return false
	}

	rawAd, err := New(Config{Tokens: testKey, BaseURL: f.URL, HTTP: f.Client()})
	if err != nil {
		t.Fatal(err)
	}
	ad := rawAd.(*adapter)
	joined := make(chan struct{}, 1)
	ad.onJoin = func() {
		select {
		case joined <- struct{}{}:
		default:
		}
	}

	// Leader starts token exchange and blocks inside /oidc/token.
	leaderDone := make(chan error, 1)
	go func() {
		_, err := ad.accessToken(context.Background(), ad.accounts[0], "")
		leaderDone <- err
	}()
	<-entered

	// Waiter joins the in-flight exchange with a short timeout and must return promptly without waiting for leader.
	waiterCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, waiterErr := ad.accessToken(waiterCtx, ad.accounts[0], "")
	elapsed := time.Since(start)
	if coretest.Code(waiterErr) != wire.CloudErrorCodeFailed {
		t.Fatalf("waiter err = %v, want failed", waiterErr)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("waiter blocked for %v instead of honouring its context", elapsed)
	}
	select {
	case <-joined:
	default:
		t.Fatal("waiter did not join the in-flight token exchange")
	}

	// Unblock leader: it completes cleanly with a single token exchange.
	close(release)
	if err := <-leaderDone; err != nil {
		t.Fatalf("leader err: %v", err)
	}
	if f.count("POST /oidc/token") != 1 {
		t.Fatalf("token exchanges = %d, want 1", f.count("POST /oidc/token"))
	}
}

func TestAccessTokenLiveWaiterRetriesWhenLeaderCancels(t *testing.T) {
	f := newFake(t)
	firstEntered := make(chan struct{}, 1)
	attempts := 0
	f.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/oidc/token" {
			return false
		}
		attempts++
		if attempts == 1 {
			select {
			case firstEntered <- struct{}{}:
			default:
			}
			// Release f.mu while waiting for leader cancellation so the retry can proceed.
			f.mu.Unlock()
			<-r.Context().Done()
			f.mu.Lock()
			return true
		}
		return false
	}

	rawAd, err := New(Config{Tokens: testKey, BaseURL: f.URL, HTTP: f.Client()})
	if err != nil {
		t.Fatal(err)
	}
	ad := rawAd.(*adapter)
	joined := make(chan struct{}, 1)
	ad.onJoin = func() {
		select {
		case joined <- struct{}{}:
		default:
		}
	}

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan error, 1)
	go func() {
		_, err := ad.accessToken(leaderCtx, ad.accounts[0], "")
		leaderDone <- err
	}()
	<-firstEntered

	waiterDone := make(chan string, 1)
	waiterErr := make(chan error, 1)
	go func() {
		tok, err := ad.accessToken(context.Background(), ad.accounts[0], "")
		waiterDone <- tok
		waiterErr <- err
	}()
	<-joined

	cancelLeader()
	if err := <-leaderDone; err == nil {
		t.Fatal("canceled leader unexpectedly succeeded")
	}
	if err := <-waiterErr; err != nil {
		t.Fatalf("live waiter failed after leader canceled: %v", err)
	}
	if tok := <-waiterDone; tok == "" {
		t.Fatal("live waiter returned empty token")
	}
	if f.count("POST /oidc/token") != 2 {
		t.Fatalf("token exchanges = %d, want 2", f.count("POST /oidc/token"))
	}
}

type exchangeOutcome int

const (
	outcomeOK exchangeOutcome = iota
	outcomeErr500
	outcomeErr401
	outcomeWaitCancel
)

type exchangeStep struct {
	outcome exchangeOutcome
	gate    <-chan struct{}
	entered chan<- struct{}
	yield   bool
	panicOn bool
}

type tokenPropTransport struct {
	seed        uint64
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	total       atomic.Int32
	seq         atomic.Int64

	mu           sync.Mutex
	steps        []exchangeStep
	defaultStep  exchangeStep
	issuedTokens map[string]bool
}

func newTokenPropTransport(seed uint64) *tokenPropTransport {
	return &tokenPropTransport{
		seed:         seed,
		issuedTokens: map[string]bool{},
		defaultStep:  exchangeStep{outcome: outcomeOK},
	}
}

func (tr *tokenPropTransport) setScript(steps []exchangeStep, fallback exchangeStep) {
	tr.mu.Lock()
	tr.steps = append([]exchangeStep(nil), steps...)
	tr.defaultStep = fallback
	tr.mu.Unlock()
}

func (tr *tokenPropTransport) nextStep() exchangeStep {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.steps) == 0 {
		return tr.defaultStep
	}
	step := tr.steps[0]
	tr.steps = tr.steps[1:]
	return step
}

func (tr *tokenPropTransport) isIssued(tok string) bool {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.issuedTokens[tok]
}

func (tr *tokenPropTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path != "/oidc/token" {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"message":"unexpected path"}`)),
			Request:    r,
		}, nil
	}
	cur := tr.inFlight.Add(1)
	defer tr.inFlight.Add(-1)
	for {
		prev := tr.maxInFlight.Load()
		if cur <= prev || tr.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	tr.total.Add(1)

	step := tr.nextStep()
	if step.entered != nil {
		select {
		case step.entered <- struct{}{}:
		default:
		}
	}
	if step.yield {
		runtime.Gosched()
	}
	if step.outcome == outcomeWaitCancel {
		if step.gate != nil {
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-step.gate:
				return nil, context.Canceled
			}
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	if step.gate != nil {
		select {
		case <-step.gate:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	if step.panicOn {
		panic("injected token exchange panic")
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	switch step.outcome {
	case outcomeErr500:
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"error":"temporary"}`)),
			Request:    r,
		}, nil
	case outcomeErr401:
		return &http.Response{
			StatusCode: http.StatusUnauthorized,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"error":"invalid_client"}`)),
			Request:    r,
		}, nil
	default:
		seq := tr.seq.Add(1)
		tok := fmt.Sprintf("prop-tok-%x-%04d", tr.seed, seq)
		tr.mu.Lock()
		tr.issuedTokens[tok] = true
		tr.mu.Unlock()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(fmt.Sprintf(`{"access_token":%q,"expires_in":1000}`, tok))),
			Request:    r,
		}, nil
	}
}

type propClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *propClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *propClock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

func (c *propClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func snapshotAccount(acct *account) (tok string, exp time.Time, hasFlight bool) {
	acct.mu.Lock()
	defer acct.mu.Unlock()
	return acct.token, acct.expires, acct.flight != nil
}

func waitChan(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

// TestAccessTokenLeaderPanicReleasesFlight verifies that an abnormal exit inside the leader's exchange still
// clears acct.flight and closes f.done so waiters unblock and later refreshes succeed.
func TestAccessTokenLeaderPanicReleasesFlight(t *testing.T) {
	tr := newTokenPropTransport(0xdead)
	rawAd, err := New(Config{
		Tokens:  testKey,
		BaseURL: "https://lightning.invalid",
		HTTP:    &http.Client{Transport: tr},
	})
	if err != nil {
		t.Fatal(err)
	}
	ad := rawAd.(*adapter)
	acct := ad.accounts[0]

	entered := make(chan struct{}, 1)
	gate := make(chan struct{})
	joined := make(chan struct{}, 1)
	ad.onJoin = func() {
		select {
		case joined <- struct{}{}:
		default:
		}
	}

	// Hold the leader at the transport boundary until the waiter joins, then panic.
	tr.setScript(
		[]exchangeStep{{entered: entered, gate: gate, panicOn: true}},
		exchangeStep{outcome: outcomeOK},
	)

	leaderPanicked := make(chan any, 1)
	go func() {
		defer func() { leaderPanicked <- recover() }()
		_, _ = ad.accessToken(context.Background(), acct, "")
	}()
	waitChan(t, entered, "leader entry")

	waiterErr := make(chan error, 1)
	go func() {
		_, err := ad.accessToken(context.Background(), acct, "")
		waiterErr <- err
	}()
	waitChan(t, joined, "waiter join")

	close(gate)
	if r := <-leaderPanicked; r == nil {
		t.Fatal("expected leader panic to propagate")
	}
	select {
	case err := <-waiterErr:
		if coretest.Code(err) != wire.CloudErrorCodeFailed {
			t.Fatalf("waiter err = %v, want failed", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waiter deadlocked after leader panicked")
	}
	if _, _, hasFlight := snapshotAccount(acct); hasFlight {
		t.Fatal("acct.flight remained non-nil after leader panicked")
	}
	if got := tr.inFlight.Load(); got != 0 {
		t.Fatalf("in-flight exchanges = %d, want 0", got)
	}

	// Subsequent normal exchange succeeds without leaking or sticking the slot.
	ad.onJoin = nil
	tok, err := ad.accessToken(context.Background(), acct, "")
	if err != nil || !tr.isIssued(tok) {
		t.Fatalf("recovery call = (%q, %v), want issued token", tok, err)
	}
}

// TestAccessTokenSingleFlightStateMachineProperty is a bounded seeded state-machine property test for the
// tokenFlight single-flight protocol. Across fixed seeds and randomized concurrent interleavings it verifies:
//   - at most one in-flight /oidc/token exchange per account at any instant;
//   - a caller passing rejected never receives that rejected token back from cache or reuse;
//   - pre-canceled and mid-wait canceled callers return boundedly without blocking on the leader;
//   - live waiters retry and recover when a leader cancels mid-exchange;
//   - early-refresh 500s reuse a live unrejected token while 401 NotSignedIn and expired 500s never reuse;
//   - acct.flight is always cleared (nil) after every round with zero data races under -race.
func TestAccessTokenSingleFlightStateMachineProperty(t *testing.T) {
	type callResult struct {
		tok string
		err error
	}
	type propStats struct {
		joins                       atomic.Int64
		leaderCancelRecoveries      atomic.Int64
		midWaitCancels              atomic.Int64
		preCanceledBlockedRefreshes atomic.Int64
		rejectedEvictions           atomic.Int64
		earlyReuseOn500             atomic.Int64
		notSignedInNoReuse          atomic.Int64
		expiredNoReuseOn500         atomic.Int64
	}
	var stats propStats

	seeds := []uint64{1, 2, 3, 7, 13, 29, 42, 99, 20261227, 0x5eed0001}
	const roundsPerSeed = 28

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		clk := &propClock{t: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)}
		tr := newTokenPropTransport(seed)
		rawAd, err := New(Config{
			Tokens:  testKey,
			BaseURL: "https://lightning.invalid",
			HTTP:    &http.Client{Transport: tr},
			Now:     clk.now,
		})
		if err != nil {
			t.Fatalf("seed=%d: New: %v", seed, err)
		}
		ad := rawAd.(*adapter)
		acct := ad.accounts[0]

		ensureToken := func(round int) (string, time.Time) {
			tok, exp, _ := snapshotAccount(acct)
			if tok != "" {
				return tok, exp
			}
			tr.setScript(nil, exchangeStep{outcome: outcomeOK})
			got, err := ad.accessToken(context.Background(), acct, "")
			if err != nil || !tr.isIssued(got) {
				t.Fatalf("seed=%d round=%d: seed token failed: (%q, %v)", seed, round, got, err)
			}
			tok, exp, _ = snapshotAccount(acct)
			return tok, exp
		}

		forceRefreshWindow := func(curTok string, curExp time.Time) {
			if curTok == "" || !clk.now().Before(curExp) {
				return
			}
			if rng.IntN(2) == 0 {
				// Inside refreshMargin (still valid, triggers early refresh).
				delta := time.Duration(1+rng.IntN(240)) * time.Second
				clk.set(curExp.Add(-refreshMargin + delta))
			} else {
				// Past expiry.
				delta := time.Duration(rng.IntN(60)) * time.Second
				clk.set(curExp.Add(delta))
			}
		}

		for round := range roundsPerSeed {
			curTok, curExp, _ := snapshotAccount(acct)
			archetype := rng.IntN(6)

			switch archetype {
			case 0: // Leader cancels mid-exchange while live waiters join and automatically recover.
				forceRefreshWindow(curTok, curExp)
				entered := make(chan struct{}, 1)
				joined := make(chan struct{}, 8)
				ad.onJoin = func() {
					stats.joins.Add(1)
					select {
					case joined <- struct{}{}:
					default:
					}
				}
				tr.setScript(
					[]exchangeStep{{outcome: outcomeWaitCancel, entered: entered}},
					exchangeStep{outcome: outcomeOK, yield: true},
				)

				leaderCtx, cancelLeader := context.WithCancel(context.Background())
				leaderRej := ""
				if curTok != "" && rng.IntN(2) == 0 {
					leaderRej = curTok
				}
				leaderCh := make(chan callResult, 1)
				go func() {
					tok, err := ad.accessToken(leaderCtx, acct, leaderRej)
					leaderCh <- callResult{tok, err}
				}()
				waitChan(t, entered, fmt.Sprintf("seed=%d round=%d leader entry", seed, round))

				nWaiters := 1 + rng.IntN(3)
				waiterRejs := make([]string, nWaiters)
				waiterChs := make([]chan callResult, nWaiters)
				for i := range nWaiters {
					if curTok != "" && rng.IntN(2) == 0 {
						waiterRejs[i] = curTok
					}
					waiterChs[i] = make(chan callResult, 1)
					go func(idx int) {
						tok, err := ad.accessToken(context.Background(), acct, waiterRejs[idx])
						waiterChs[idx] <- callResult{tok, err}
					}(i)
				}
				for i := range nWaiters {
					waitChan(t, joined, fmt.Sprintf("seed=%d round=%d waiter %d join", seed, round, i))
				}

				// A pre-canceled caller must return immediately without blocking on the active leader.
				preCtx, preCancel := context.WithCancel(context.Background())
				preCancel()
				preDone := make(chan callResult, 1)
				go func() {
					tok, err := ad.accessToken(preCtx, acct, "")
					preDone <- callResult{tok, err}
				}()
				select {
				case res := <-preDone:
					if res.err == nil {
						t.Fatalf("seed=%d round=%d: pre-canceled caller unexpectedly succeeded with %q", seed, round, res.tok)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("seed=%d round=%d: pre-canceled caller blocked on leader", seed, round)
				}

				cancelLeader()
				select {
				case res := <-leaderCh:
					if res.err == nil {
						t.Fatalf("seed=%d round=%d: canceled leader unexpectedly succeeded with %q", seed, round, res.tok)
					}
				case <-time.After(3 * time.Second):
					t.Fatalf("seed=%d round=%d: canceled leader did not return", seed, round)
				}

				for i := range nWaiters {
					select {
					case res := <-waiterChs[i]:
						if res.err != nil {
							t.Fatalf("seed=%d round=%d: live waiter %d failed after leader cancel: %v", seed, round, i, res.err)
						}
						if !tr.isIssued(res.tok) {
							t.Fatalf("seed=%d round=%d: live waiter %d got non-issued token %q", seed, round, i, res.tok)
						}
						if waiterRejs[i] != "" {
							if res.tok == waiterRejs[i] {
								t.Fatalf("seed=%d round=%d: waiter %d received rejected token %q", seed, round, i, res.tok)
							}
							stats.rejectedEvictions.Add(1)
						}
					case <-time.After(5 * time.Second):
						t.Fatalf("seed=%d round=%d: live waiter %d hung after leader cancel", seed, round, i)
					}
				}
				ad.onJoin = nil
				stats.leaderCancelRecoveries.Add(1)

			case 1: // Mid-flight canceled waiter and pre-canceled caller must return before leader unblocks.
				forceRefreshWindow(curTok, curExp)
				outcomes := []exchangeOutcome{outcomeOK, outcomeErr500, outcomeErr401}
				leaderOutcome := outcomes[rng.IntN(len(outcomes))]

				entered := make(chan struct{}, 1)
				gate := make(chan struct{})
				joined := make(chan struct{}, 8)
				ad.onJoin = func() {
					stats.joins.Add(1)
					select {
					case joined <- struct{}{}:
					default:
					}
				}
				tr.setScript(
					[]exchangeStep{{outcome: leaderOutcome, gate: gate, entered: entered}},
					exchangeStep{outcome: leaderOutcome},
				)

				leaderRej := ""
				if curTok != "" && rng.IntN(2) == 0 {
					leaderRej = curTok
				}
				leaderCh := make(chan callResult, 1)
				go func() {
					tok, err := ad.accessToken(context.Background(), acct, leaderRej)
					leaderCh <- callResult{tok, err}
				}()
				waitChan(t, entered, fmt.Sprintf("seed=%d round=%d leader entry", seed, round))

				nCancelWaiters := 1 + rng.IntN(2)
				cancelFuncs := make([]context.CancelFunc, nCancelWaiters)
				cancelChs := make([]chan callResult, nCancelWaiters)
				for i := range nCancelWaiters {
					wCtx, wCancel := context.WithCancel(context.Background())
					cancelFuncs[i] = wCancel
					cancelChs[i] = make(chan callResult, 1)
					wRej := ""
					if curTok != "" && rng.IntN(2) == 0 {
						wRej = curTok
					}
					go func(idx int, ctx context.Context, rej string) {
						tok, err := ad.accessToken(ctx, acct, rej)
						cancelChs[idx] <- callResult{tok, err}
					}(i, wCtx, wRej)
				}
				for i := range nCancelWaiters {
					waitChan(t, joined, fmt.Sprintf("seed=%d round=%d cancel-waiter %d join", seed, round, i))
				}

				// Pre-canceled caller returns while leader is still blocked on gate.
				preCtx, preCancel := context.WithCancel(context.Background())
				preCancel()
				preDone := make(chan callResult, 1)
				go func() {
					tok, err := ad.accessToken(preCtx, acct, "")
					preDone <- callResult{tok, err}
				}()
				select {
				case res := <-preDone:
					if res.err == nil {
						t.Fatalf("seed=%d round=%d: pre-canceled caller succeeded with %q", seed, round, res.tok)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("seed=%d round=%d: pre-canceled caller blocked on leader", seed, round)
				}
				stats.preCanceledBlockedRefreshes.Add(1)

				// Cancel joined waiters and prove they return BEFORE gate releases leader.
				for _, fn := range cancelFuncs {
					fn()
				}
				for i := range nCancelWaiters {
					select {
					case res := <-cancelChs[i]:
						if res.err == nil {
							t.Fatalf("seed=%d round=%d: mid-canceled waiter %d succeeded with %q", seed, round, i, res.tok)
						}
					case <-time.After(2 * time.Second):
						t.Fatalf("seed=%d round=%d: mid-canceled waiter %d blocked on leader", seed, round, i)
					}
				}
				stats.midWaitCancels.Add(1)

				// Join one live waiter and then release the leader.
				liveRej := ""
				if curTok != "" && rng.IntN(2) == 0 {
					liveRej = curTok
				}
				liveCh := make(chan callResult, 1)
				go func() {
					tok, err := ad.accessToken(context.Background(), acct, liveRej)
					liveCh <- callResult{tok, err}
				}()
				waitChan(t, joined, fmt.Sprintf("seed=%d round=%d live waiter join", seed, round))

				close(gate)
				for _, item := range []struct {
					name string
					rej  string
					ch   chan callResult
				}{
					{"leader", leaderRej, leaderCh},
					{"live waiter", liveRej, liveCh},
				} {
					select {
					case res := <-item.ch:
						if leaderOutcome == outcomeErr401 {
							if coretest.Code(res.err) != wire.CloudErrorCodeNotSignedIn {
								t.Fatalf("seed=%d round=%d: %s got (%q, %v), want NotSignedIn", seed, round, item.name, res.tok, res.err)
							}
						}
						if res.err == nil {
							if !tr.isIssued(res.tok) {
								t.Fatalf("seed=%d round=%d: %s got non-issued token %q", seed, round, item.name, res.tok)
							}
							if item.rej != "" && res.tok == item.rej {
								t.Fatalf("seed=%d round=%d: %s received rejected token %q", seed, round, item.name, res.tok)
							}
						}
					case <-time.After(5 * time.Second):
						t.Fatalf("seed=%d round=%d: %s hung after gate closed", seed, round, item.name)
					}
				}
				ad.onJoin = nil

			case 2: // Pre-canceled callers never occupy acct.flight or trigger /oidc/token exchanges.
				forceRefreshWindow(curTok, curExp)
				before := tr.total.Load()
				tr.setScript(nil, exchangeStep{outcome: outcomeOK})

				n := 2 + rng.IntN(3)
				var wg sync.WaitGroup
				results := make([]callResult, n)
				for i := range n {
					rej := ""
					if curTok != "" && rng.IntN(2) == 0 {
						rej = curTok
					}
					wg.Add(1)
					go func(idx int, rejected string) {
						defer wg.Done()
						var (
							ctx    context.Context
							cancel context.CancelFunc
						)
						if idx%2 == 0 {
							ctx, cancel = context.WithCancel(context.Background())
							cancel()
						} else {
							ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
							defer cancel()
						}
						tok, err := ad.accessToken(ctx, acct, rejected)
						results[idx] = callResult{tok, err}
					}(i, rej)
				}
				wg.Wait()
				for i, res := range results {
					if res.err == nil {
						t.Fatalf("seed=%d round=%d: pre-canceled caller %d unexpectedly succeeded with %q", seed, round, i, res.tok)
					}
				}
				if got := tr.total.Load(); got != before {
					t.Fatalf("seed=%d round=%d: pre-canceled callers triggered %d exchanges, want 0", seed, round, got-before)
				}
				stats.preCanceledBlockedRefreshes.Add(1)

			case 3: // Early-refresh error matrix: near-expiry 500 reuses, near-expiry 401 & expired 500 never reuse.
				curTok, curExp = ensureToken(round)
				sub := rng.IntN(3)
				var outcome exchangeOutcome
				switch sub {
				case 0: // near-expiry + 500 -> must reuse curTok
					delta := time.Duration(1+rng.IntN(240)) * time.Second
					clk.set(curExp.Add(-refreshMargin + delta))
					outcome = outcomeErr500
				case 1: // near-expiry + 401 -> must return NotSignedIn, never reuse
					delta := time.Duration(1+rng.IntN(240)) * time.Second
					clk.set(curExp.Add(-refreshMargin + delta))
					outcome = outcomeErr401
				default: // expired + 500 -> must fail, never reuse expired token
					delta := time.Duration(rng.IntN(60)) * time.Second
					clk.set(curExp.Add(delta))
					outcome = outcomeErr500
				}

				entered := make(chan struct{}, 1)
				gate := make(chan struct{})
				joined := make(chan struct{}, 8)
				ad.onJoin = func() {
					stats.joins.Add(1)
					select {
					case joined <- struct{}{}:
					default:
					}
				}
				tr.setScript(
					[]exchangeStep{{outcome: outcome, gate: gate, entered: entered}},
					exchangeStep{outcome: outcome},
				)

				n := 2 + rng.IntN(3)
				chs := make([]chan callResult, n)
				for i := range n {
					chs[i] = make(chan callResult, 1)
					go func(idx int) {
						tok, err := ad.accessToken(context.Background(), acct, "")
						chs[idx] <- callResult{tok, err}
					}(i)
				}
				waitChan(t, entered, fmt.Sprintf("seed=%d round=%d matrix leader entry", seed, round))
				waitChan(t, joined, fmt.Sprintf("seed=%d round=%d matrix waiter join", seed, round))
				close(gate)

				for i := range n {
					select {
					case res := <-chs[i]:
						switch sub {
						case 0:
							if res.err != nil || res.tok != curTok {
								t.Fatalf("seed=%d round=%d: near-expiry 500 caller %d = (%q, %v), want reuse %q", seed, round, i, res.tok, res.err, curTok)
							}
						case 1:
							if coretest.Code(res.err) != wire.CloudErrorCodeNotSignedIn {
								t.Fatalf("seed=%d round=%d: near-expiry 401 caller %d = (%q, %v), want NotSignedIn", seed, round, i, res.tok, res.err)
							}
						default:
							if res.err == nil {
								t.Fatalf("seed=%d round=%d: expired 500 caller %d unexpectedly reused %q", seed, round, i, res.tok)
							}
						}
					case <-time.After(5 * time.Second):
						t.Fatalf("seed=%d round=%d: matrix caller %d hung", seed, round, i)
					}
				}
				ad.onJoin = nil
				switch sub {
				case 0:
					stats.earlyReuseOn500.Add(1)
				case 1:
					stats.notSignedInNoReuse.Add(1)
				default:
					stats.expiredNoReuseOn500.Add(1)
				}

			case 4: // Concurrent rejected-token eviction mixed with normal callers across clock regimes.
				curTok, curExp = ensureToken(round)
				switch rng.IntN(3) {
				case 0: // fresh token: rejected caller must still evict it
					clk.set(curExp.Add(-refreshMargin - 120*time.Second))
				case 1: // near-expiry: rejected caller must prevent reuse of curTok
					clk.set(curExp.Add(-refreshMargin + 60*time.Second))
				default: // expired
					clk.set(curExp.Add(10 * time.Second))
				}

				entered := make(chan struct{}, 1)
				gate := make(chan struct{})
				switch rng.IntN(3) {
				case 0:
					tr.setScript(
						[]exchangeStep{{outcome: outcomeErr500, gate: gate, entered: entered}},
						exchangeStep{outcome: outcomeOK, yield: true},
					)
				case 1:
					tr.setScript(
						[]exchangeStep{{outcome: outcomeOK, gate: gate, entered: entered}},
						exchangeStep{outcome: outcomeOK, yield: true},
					)
				default:
					tr.setScript(
						[]exchangeStep{{outcome: outcomeErr401, gate: gate, entered: entered}},
						exchangeStep{outcome: outcomeErr401},
					)
				}

				n := 3 + rng.IntN(4)
				rejs := make([]string, n)
				preCanceled := make([]bool, n)
				// Caller 0 is always a live caller rejecting curTok so a refresh is guaranteed.
				rejs[0] = curTok
				for i := 1; i < n; i++ {
					if rng.IntN(2) == 0 {
						rejs[i] = curTok
					}
					if i == n-1 && rng.IntN(2) == 0 {
						preCanceled[i] = true
					}
				}
				chs := make([]chan callResult, n)
				for i := range n {
					chs[i] = make(chan callResult, 1)
					go func(idx int) {
						ctx := context.Background()
						if preCanceled[idx] {
							var cancel context.CancelFunc
							ctx, cancel = context.WithCancel(ctx)
							cancel()
						}
						tok, err := ad.accessToken(ctx, acct, rejs[idx])
						chs[idx] <- callResult{tok, err}
					}(i)
				}
				waitChan(t, entered, fmt.Sprintf("seed=%d round=%d rejected-mix entry", seed, round))
				runtime.Gosched()
				close(gate)

				for i := range n {
					select {
					case res := <-chs[i]:
						if res.err == nil {
							if !tr.isIssued(res.tok) {
								t.Fatalf("seed=%d round=%d: caller %d got non-issued token %q", seed, round, i, res.tok)
							}
							if rejs[i] != "" {
								if res.tok == rejs[i] {
									t.Fatalf("seed=%d round=%d: caller %d got rejected token %q back", seed, round, i, res.tok)
								}
								stats.rejectedEvictions.Add(1)
							}
						}
					case <-time.After(5 * time.Second):
						t.Fatalf("seed=%d round=%d: rejected-mix caller %d hung", seed, round, i)
					}
				}

			default: // Unconstrained concurrent race storm with clock jumps and random cancellations.
				steps := []time.Duration{0, 100 * time.Second, 750 * time.Second, 1100 * time.Second}
				if curTok != "" && rng.IntN(3) == 0 {
					clk.set(curExp.Add(-refreshMargin))
				} else {
					clk.advance(steps[rng.IntN(len(steps))])
				}
				outcomes := []exchangeOutcome{outcomeOK, outcomeErr500, outcomeErr401}
				script := make([]exchangeStep, 3)
				for i := range script {
					script[i] = exchangeStep{outcome: outcomes[rng.IntN(len(outcomes))], yield: true}
				}
				tr.setScript(script, exchangeStep{outcome: outcomeOK, yield: true})

				n := 4 + rng.IntN(3)
				rejs := make([]string, n)
				modes := make([]int, n) // 0=live, 1=pre-canceled, 2=cancel-mid-flight
				for i := range n {
					if curTok != "" && rng.IntN(3) == 0 {
						rejs[i] = curTok
					}
					modes[i] = rng.IntN(3)
				}
				start := make(chan struct{})
				chs := make([]chan callResult, n)
				for i := range n {
					chs[i] = make(chan callResult, 1)
					go func(idx int) {
						<-start
						var (
							ctx    context.Context
							cancel context.CancelFunc
						)
						switch modes[idx] {
						case 1:
							ctx, cancel = context.WithCancel(context.Background())
							cancel()
						case 2:
							ctx, cancel = context.WithCancel(context.Background())
							go func() {
								runtime.Gosched()
								cancel()
							}()
						default:
							ctx = context.Background()
							cancel = func() {}
						}
						defer cancel()
						tok, err := ad.accessToken(ctx, acct, rejs[idx])
						chs[idx] <- callResult{tok, err}
					}(i)
				}
				close(start)

				for i := range n {
					select {
					case res := <-chs[i]:
						if res.err == nil {
							if !tr.isIssued(res.tok) {
								t.Fatalf("seed=%d round=%d: burst caller %d got non-issued token %q", seed, round, i, res.tok)
							}
							if rejs[i] != "" && res.tok == rejs[i] {
								t.Fatalf("seed=%d round=%d: burst caller %d got rejected token %q back", seed, round, i, res.tok)
							}
						}
					case <-time.After(5 * time.Second):
						t.Fatalf("seed=%d round=%d: burst caller %d hung", seed, round, i)
					}
				}
			}

			// End-of-round invariants (a) and (e).
			tok, _, hasFlight := snapshotAccount(acct)
			if hasFlight {
				t.Fatalf("seed=%d round=%d (archetype=%d): acct.flight leaked non-nil", seed, round, archetype)
			}
			if got := tr.inFlight.Load(); got != 0 {
				t.Fatalf("seed=%d round=%d (archetype=%d): in-flight exchanges = %d, want 0", seed, round, archetype, got)
			}
			if max := tr.maxInFlight.Load(); max > 1 {
				t.Fatalf("seed=%d round=%d (archetype=%d): max concurrent exchanges = %d, want <= 1", seed, round, archetype, max)
			}
			if tok != "" && !tr.isIssued(tok) {
				t.Fatalf("seed=%d round=%d (archetype=%d): cached unknown token %q", seed, round, archetype, tok)
			}
		}
	}

	// Anti-vacuity checks: verify every modeled transition actually executed across the seeded runs.
	for _, check := range []struct {
		name  string
		count int64
	}{
		{"single-flight joins", stats.joins.Load()},
		{"leader cancel recoveries", stats.leaderCancelRecoveries.Load()},
		{"mid-wait cancellations", stats.midWaitCancels.Load()},
		{"pre-canceled refresh skips", stats.preCanceledBlockedRefreshes.Load()},
		{"rejected token evictions", stats.rejectedEvictions.Load()},
		{"early-refresh 500 reuses", stats.earlyReuseOn500.Load()},
		{"401 NotSignedIn non-reuses", stats.notSignedInNoReuse.Load()},
		{"expired 500 non-reuses", stats.expiredNoReuseOn500.Load()},
	} {
		if check.count == 0 {
			t.Errorf("anti-vacuity failure: %s never exercised across seeded runs", check.name)
		}
	}
}
