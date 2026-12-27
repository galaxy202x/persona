// Package lightning is the cloud-hosts adapter for Lightning AI Studios (https://lightning.ai): it lists the Studios of
// every teamspace a key can reach, says why one stopped, which machine it starts on and what Lightning reports of the
// teamspace's balance and storage, and starts and stops them.
//
// An account is one service-account key ("default" or "name=key" lines); an instance id is "<project_id>/<studio_id>"
// (Lightning's API calls a teamspace a project and a Studio a cloudspace). The key is exchanged for a short-lived access
// token, which stays in memory. The requests are those of Lightning's own Python SDK (lightning-sdk 2026.12.23), the
// only public description of this API.
package lightning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/core"
	"github.com/nwverse/persona/sdk/go/wire"
)

// DefaultBaseURL is the Lightning AI platform.
const DefaultBaseURL = "https://platform.lightning.ai"

const (
	vendor = "Lightning AI"
	// consoleURL is the site itself: how a Studio's own address is built is not documented.
	consoleURL = "https://lightning.ai/"
	keyPrefix  = "lit_sa_"

	parallel    = 8
	maxPages    = 50
	listBudget  = 18 * time.Second
	readBudget  = 14 * time.Second
	writeBudget = 28 * time.Second

	// startWatch is how long an accepted start is watched for a failure that only shows afterwards (no machine free, no
	// credits), and startLook how often: short, since the hub waits for this answer and follows the start itself.
	startWatch = 6 * time.Second
	startLook  = time.Second

	// refreshMargin is how long before its end an access token is replaced (the SDK's own margin).
	refreshMargin = 300 * time.Second
	// keptTokens is how many of an account's last access tokens are still removed from answers.
	keptTokens = 4
	// maxDetail is the state detail's limit on the wire: a fact that no longer fits is left out whole.
	maxDetail = 300
)

// Config is the Lightning AI adapter's setup.
type Config struct {
	// Tokens is the secret: one service-account key, or "name=key" lines for several accounts.
	Tokens string
	// BaseURL overrides DefaultBaseURL for tests only.
	BaseURL string
	// HTTP is the client (core.NewHTTPClient when nil).
	HTTP *http.Client
	// Now is the clock (time.Now when nil).
	Now func() time.Time
}

type adapter struct {
	base     string
	client   *http.Client
	now      func() time.Time
	accounts []*account
	look     time.Duration // startLook, shorter in tests
	onJoin   func()        // test hook: a caller joins an in-flight token exchange
}

// tokenFlight is one token exchange that concurrent callers wait on while honouring their own context.
type tokenFlight struct {
	done      chan struct{}
	token     string
	err       error
	cancelled bool
	reused    bool
}

// account is one service-account key and the access token it was last exchanged for.
type account struct {
	name string
	key  string

	mu      sync.Mutex
	token   string
	expires time.Time
	flight  *tokenFlight

	seenMu sync.Mutex
	seen   []string // the last access tokens, newest last
}

var (
	idRe     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
	bearerRe = regexp.MustCompile(`(?i:bearer)\s+\S+`)
)

// New is the Lightning AI adapter for cfg.
func New(cfg Config) (core.Adapter, error) {
	a := &adapter{base: strings.TrimSpace(cfg.BaseURL), client: cfg.HTTP, now: cfg.Now, look: startLook}
	if a.base == "" {
		a.base = DefaultBaseURL
	}
	if _, err := core.JoinURL(a.base, "/v1/memberships", nil); err != nil {
		return nil, err
	}
	for _, t := range core.ParseNamedTokens(cfg.Tokens) {
		if len(t.Token) <= len(keyPrefix) || !strings.HasPrefix(t.Token, keyPrefix) ||
			strings.ContainsFunc(t.Token, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
			return nil, core.NotSignedIn("The Lightning AI key of account %s is not a service-account key (they start with %s).", t.Account, keyPrefix)
		}
		a.accounts = append(a.accounts, &account{name: t.Account, key: t.Token})
	}
	if len(a.accounts) == 0 {
		return nil, core.NotSignedIn("No Lightning AI service-account key is set up.")
	}
	if a.client == nil {
		a.client = core.NewHTTPClient(core.HTTPOptions{})
	}
	if a.now == nil {
		a.now = time.Now
	}
	return a, nil
}

// SecretValues are the keys. The access tokens they are exchanged for come later than the Provider asks, so request
// removes those itself.
func (a *adapter) SecretValues() []string {
	out := make([]string, 0, len(a.accounts))
	for _, acct := range a.accounts {
		out = append(out, acct.key)
	}
	return out
}

func (acct *account) remember(token string) {
	acct.seenMu.Lock()
	defer acct.seenMu.Unlock()
	if acct.seen = append(acct.seen, token); len(acct.seen) > keptTokens {
		acct.seen = acct.seen[len(acct.seen)-keptTokens:]
	}
}

// scrub is body without the key and the access tokens, in the forms a vendor may echo them in.
func (acct *account) scrub(body []byte) []byte {
	acct.seenMu.Lock()
	secrets := append([]string{acct.key}, acct.seen...)
	acct.seenMu.Unlock()
	for _, s := range secrets {
		forms := []string{s, url.QueryEscape(s), url.PathEscape(s)}
		if b, err := json.Marshal(s); err == nil {
			forms = append(forms, string(b[1:len(b)-1]))
		}
		for _, f := range forms {
			body = bytes.ReplaceAll(body, []byte(f), []byte("[redacted]"))
		}
	}
	return body
}

// accessToken is a token for acct: the one held unless it nears its end or is the one Lightning just rejected.
// Concurrent callers share one in-flight exchange without holding acct.mu across the network call, so each waiter
// still honours its own context cancellation and deadline.
func (a *adapter) accessToken(ctx context.Context, acct *account, rejected string) (string, error) {
	for {
		acct.mu.Lock()
		if rejected != "" && acct.token == rejected {
			acct.token, acct.expires = "", time.Time{}
		}
		now := a.now()
		held := acct.token != "" && now.Before(acct.expires)
		if held && acct.expires.Sub(now) >= refreshMargin {
			tok := acct.token
			acct.mu.Unlock()
			return tok, nil
		}
		if err := ctx.Err(); err != nil {
			acct.mu.Unlock()
			return "", core.AsError(err)
		}
		if f := acct.flight; f != nil {
			acct.mu.Unlock()
			if a.onJoin != nil {
				a.onJoin()
			}
			select {
			case <-f.done:
				if f.err != nil && f.cancelled {
					if ctx.Err() == nil {
						continue
					}
					return "", core.AsError(ctx.Err())
				}
				if f.err != nil {
					return "", f.err
				}
				if f.reused && rejected != "" && f.token == rejected {
					continue
				}
				return f.token, nil
			case <-ctx.Done():
				return "", core.AsError(ctx.Err())
			}
		}
		f := &tokenFlight{done: make(chan struct{})}
		acct.flight = f
		acct.mu.Unlock()

		return a.runFlight(ctx, acct, f, now)
	}
}

// runFlight executes one shared token exchange and always clears acct.flight and closes f.done, even on abnormal exit.
func (a *adapter) runFlight(ctx context.Context, acct *account, f *tokenFlight, now time.Time) (string, error) {
	completed := false
	defer func() {
		if completed {
			return
		}
		acct.mu.Lock()
		f.err = core.Failed("%s sign-in did not complete.", vendor)
		if acct.flight == f {
			acct.flight = nil
		}
		acct.mu.Unlock()
		close(f.done)
	}()

	token, life, err := a.exchange(ctx, acct)
	var (
		doneAt    time.Time
		errCode   wire.CloudErrorCode
		cancelled bool
	)
	if err != nil {
		doneAt = a.now()
		errCode = core.AsError(err).Code
		cancelled = ctx.Err() != nil
	}

	acct.mu.Lock()
	switch {
	case err == nil:
		acct.token, acct.expires = token, now.Add(life)
		f.token = token
	case !cancelled && acct.token != "" && doneAt.Before(acct.expires) && errCode != wire.CloudErrorCodeNotSignedIn:
		// An early renewal that failed is no reason to stop: the held token still works.
		f.token = acct.token
		f.reused = true
	default:
		f.err = err
		f.cancelled = cancelled
	}
	acct.flight = nil
	acct.mu.Unlock()
	close(f.done)
	completed = true
	if f.err != nil {
		return "", f.err
	}
	return f.token, nil
}

// exchange trades the key for an access token. The key goes to this one address only.
func (a *adapter) exchange(ctx context.Context, acct *account) (string, time.Duration, error) {
	u, err := core.JoinURL(a.base, "/oidc/token", nil)
	if err != nil {
		return "", 0, err
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_secret": {acct.key}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, core.Failed("the request to %s could not be made", vendor)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := core.Do(ctx, a.client, req)
	if err != nil {
		return "", 0, err
	}
	var body struct {
		AccessToken string  `json:"access_token"`
		ExpiresIn   float64 `json:"expires_in"`
		Error       string  `json:"error"`
	}
	decodeErr := json.Unmarshal(resp.Body, &body)
	loc := core.Locale(ctx)
	switch {
	case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden || body.Error == "invalid_client":
		return "", 0, core.NotSignedIn("%s", core.T(loc,
			"Lightning AI refused the key of account "+acct.name+". Service-account keys expire: it may need a new one.",
			"Lightning AI 拒绝了账户 "+acct.name+" 的密钥。服务账号密钥会过期，可能需要换一个新的。"))
	case body.Error == "unsupported_grant_type":
		return "", 0, core.NotSignedIn("%s", core.T(loc,
			"Lightning AI does not take this kind of key.", "Lightning AI 不接受这种密钥。"))
	case resp.Status == http.StatusTooManyRequests:
		return "", 0, core.RateLimited("%s", core.T(loc,
			"Lightning AI is limiting sign-ins right now.", "Lightning AI 正在限制登录次数。"))
	case !resp.OK():
		// The key says nothing here, and neither does the answer: its text is not passed on.
		return "", 0, core.Failed("%s", core.T(loc,
			fmt.Sprintf("Lightning AI could not sign in (status %d).", resp.Status),
			fmt.Sprintf("Lightning AI 登录失败（状态码 %d）。", resp.Status)))
	}
	life := time.Duration(min(body.ExpiresIn, 24*3600) * float64(time.Second))
	if decodeErr != nil || body.AccessToken == "" || life <= 0 {
		return "", 0, core.Failed("%s", core.T(loc,
			"Lightning AI's sign-in answer could not be read.", "无法读取 Lightning AI 的登录回答。"))
	}
	acct.remember(body.AccessToken)
	return body.AccessToken, life, nil
}

// call is one API request. A 401 is tried once more with a new access token: Lightning did not take the request.
func (a *adapter) call(ctx context.Context, acct *account, method, path string, q url.Values, body, out any) error {
	rejected := ""
	for {
		token, err := a.accessToken(ctx, acct, rejected)
		if err != nil {
			return err
		}
		resp, err := a.request(ctx, acct, token, method, path, q, body)
		if err != nil {
			return err
		}
		if resp.Status == http.StatusUnauthorized && rejected == "" {
			rejected = token
			continue
		}
		if !resp.OK() {
			return vendorError(resp)
		}
		if out != nil {
			return resp.JSON(out)
		}
		return nil
	}
}

func (a *adapter) request(ctx context.Context, acct *account, token, method, path string, q url.Values, body any) (*core.Response, error) {
	u, err := core.JoinURL(a.base, path, q)
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, core.Failed("the request to %s could not be made", vendor)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return nil, core.Failed("the request to %s could not be made", vendor)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := core.Do(ctx, a.client, req)
	if err != nil {
		return nil, err
	}
	// Everything read from Lightning passes here, so no name, id or error can carry a credential further.
	resp.Body = acct.scrub(resp.Body)
	return resp, nil
}

// vendorError is a refusal in the hub's vocabulary. Lightning does not document its error answers, so beyond the status
// only plain words are looked for.
func vendorError(resp *core.Response) *core.Error {
	var body struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(resp.Body, &body)
	detail := core.OneLine(bearerRe.ReplaceAllString(body.Message, "[redacted]"), 0)
	msg := vendor + ": " + detail
	if detail == "" {
		msg = fmt.Sprintf("%s answered status %d", vendor, resp.Status)
	}
	if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusNotFound {
		return core.StatusError(vendor, resp.Status, detail)
	}
	if e := byWords(msg); e != nil {
		return e
	}
	switch resp.Status {
	case http.StatusPaymentRequired:
		return core.Refused("%s", msg)
	case http.StatusForbidden: // the key works, its role in the teamspace does not allow this
		return core.Refused("%s", msg)
	case http.StatusPreconditionFailed:
		return core.InvalidState("%s", msg)
	}
	return core.StatusError(vendor, resp.Status, detail)
}

// byWords is the failure Lightning's own words name, nil when they name none this knows.
func byWords(msg string) *core.Error {
	lower := strings.ToLower(msg)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(lower, w) })
	}
	switch {
	case has("capacity", "no machines", "out of stock"):
		return core.Capacity("%s", msg)
	case has("insufficient", "out of funds", "credits", "balance", "quota"):
		return core.Refused("%s", msg)
	}
	return nil
}

// number is a JSON number, or one in a string (how protobuf's JSON writes 64-bit integers). Anything else is not set.
type number struct {
	value float64
	set   bool
}

func (n *number) UnmarshalJSON(b []byte) error {
	v, err := strconv.ParseFloat(strings.Trim(string(b), `"`), 64)
	if err == nil && v-v == 0 { // neither NaN nor infinite
		n.value, n.set = v, true
	}
	return nil
}

func (n number) String() string { return strconv.FormatFloat(n.value, 'f', -1, 64) }

// membership is a teamspace the key can reach, with what Lightning says of its credits and storage.
type membership struct {
	ProjectID            string `json:"projectId"`
	Balance              number `json:"balance"`
	FreeCreditsEnabled   bool   `json:"freeCreditsEnabled"`
	NextFreeCreditsGrant string `json:"nextFreeCreditsGrant"`
	CurrentStorageBytes  number `json:"currentStorageBytes"`
	FreeStorageBytes     number `json:"freeStorageBytes"`
}

type compute struct {
	Name string `json:"name"`
	Spot bool   `json:"spot"`
}

type studio struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	StopReason  string `json:"stopReason"`
	StopDetail  string `json:"stopDetail"`
	CodeConfig  struct {
		Compute compute `json:"computeConfig"`
	} `json:"codeConfig"`
	CodeStatus codeStatus `json:"codeStatus"`
}

// codeStatus is the machine in use and, in Requested, what became of the one last asked for.
type codeStatus struct {
	Requested struct {
		Alerts []struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"alerts"`
	} `json:"requested"`
	InUse struct {
		ID            string  `json:"cloudSpaceInstanceId"`
		Phase         string  `json:"phase"`
		Compute       compute `json:"computeConfig"`
		Free          bool    `json:"free"`
		Price         number  `json:"price"`
		Region        string  `json:"instanceRegion"`
		PublicIP      string  `json:"publicIpAddress"`
		PrivateIP     string  `json:"privateIpAddress"`
		StatusMessage string  `json:"statusMessage"`
	} `json:"inUse"`
}

// alert is what Lightning says went wrong with the machine last asked for ("" when nothing did). Its SDK takes any such
// alert for a failed start.
func (c *codeStatus) alert() string {
	for _, a := range c.Requested.Alerts {
		if s := clip(a.Message); s != "" {
			return s
		}
		if s := clip(a.Type); s != "" {
			return s
		}
	}
	return ""
}

const (
	phasePrefix  = "CLOUD_SPACE_INSTANCE_STATE_"
	reasonPrefix = "USER_STOP_WORKLOAD_REASON_"
)

// state is the Studio's power. A Studio without a running machine has no phase; a phase this version does not know is
// unknown, never guessed.
func (s *studio) state() wire.CloudInstanceState {
	switch strings.TrimPrefix(s.CodeStatus.InUse.Phase, phasePrefix) {
	case "", "STOPPED":
		if strings.TrimPrefix(s.StopReason, reasonPrefix) == "EVICTED_SPOT" {
			return wire.CloudInstanceStatePreempted
		}
		return wire.CloudInstanceStateStopped
	case "RUNNING":
		return wire.CloudInstanceStateRunning
	case "PENDING", "IMAGE_BUILDING":
		return wire.CloudInstanceStateStarting
	case "STOPPING":
		return wire.CloudInstanceStateStopping
	case "DELETED":
		return wire.CloudInstanceStateTerminated
	}
	return wire.CloudInstanceStateUnknown
}

// machine is the machine in use, or the saved one, which a start without a machine asks for.
func (s *studio) machine() string {
	if s.CodeStatus.InUse.Compute.Name != "" {
		return s.CodeStatus.InUse.Compute.Name
	}
	return s.CodeConfig.Compute.Name
}

func stopReason(loc string, s *studio) string {
	if a := s.CodeStatus.alert(); a != "" {
		return alertNote(loc, a)
	}
	switch strings.TrimPrefix(s.StopReason, reasonPrefix) {
	case "AUTO_SLEEP":
		return core.T(loc, "Went to sleep after being idle", "闲置后自动休眠")
	case "ORGANIZATION_OUT_OF_FUNDS":
		return core.T(loc, "Stopped: the organization is out of credits", "已停止：组织额度用完")
	case "OUT_OF_FUNDS", "TEAMSPACE_OUT_OF_FUNDS":
		return core.T(loc, "Stopped: out of credits", "已停止：额度用完")
	case "FREE_COMPUTE_QUOTA":
		return core.T(loc, "Stopped: free compute used up", "已停止：免费算力用完")
	case "REQUESTED_BY_USER":
		return core.T(loc, "Stopped by a user", "由用户停止")
	case "EVICTED_SPOT":
		return core.T(loc, "Lightning took the interruptible machine back", "可中断机器被 Lightning 收回")
	case "EVICTED_ONDEMAND":
		return core.T(loc, "Lightning took the machine back", "机器被 Lightning 收回")
	case "OUT_OF_CAPACITY":
		return core.T(loc, "Stopped: no machine of this type was free", "已停止：这种机型没有空闲机器")
	case "MEMORY_PRESSURE":
		return core.T(loc, "Stopped: out of memory", "已停止：内存不足")
	case "SCHEDULE_STOPPED":
		return core.T(loc, "Stopped by its schedule", "按计划停止")
	case "MACHINE_MAINTENANCE":
		return core.T(loc, "Stopped for machine maintenance", "因机器维护停止")
	}
	return clip(s.StopDetail) // Lightning's own sentence for people
}

func alertNote(loc, alert string) string {
	return core.T(loc, "Lightning reports: ", "Lightning 报告：") + alert
}

// clip is a vendor's sentence short enough to leave room for the other facts.
func clip(s string) string { return core.OneLine(s, 120) }

// machineNote names the machine and its price as Lightning reports it: the price's unit is not documented, so none is
// claimed. A stopped Studio's machine is the saved one, which is not promised: Lightning's pages say that a Studio that
// slept comes back on the teamspace's default machine.
func machineNote(loc string, s *studio, state wire.CloudInstanceState) string {
	name := s.machine()
	if name == "" {
		return core.T(loc, "Machine type and price not reported", "机型和价格未报告")
	}
	price := core.T(loc, "price not reported", "价格未报告")
	use := s.CodeStatus.InUse
	switch {
	case state != wire.CloudInstanceStateRunning && state != wire.CloudInstanceStateStarting:
		// a price beside a stopped Studio would be the last machine's, not the next one's
	case use.Free:
		price = core.T(loc, "marked free by Lightning", "Lightning 标为免费")
	case use.Price.set:
		price = core.T(loc, "price reported: ", "报告的价格：") + use.Price.String()
	}
	label, caveat := core.T(loc, "Machine ", "机型 "), ""
	if core.Offers(actions(state), wire.CloudActionKindStart) {
		label = core.T(loc, "Saved machine ", "保存的机型 ")
		caveat = core.T(loc, ", may start on the default one", "，实际可能用默认机型")
	}
	return label + core.OneLine(name, 60) + caveat + core.T(loc, " (", "（") + price + core.T(loc, ")", "）")
}

// creditNotes is what Lightning says of the teamspace's credits and storage; what it does not say is left out.
func creditNotes(loc string, m *membership) []string {
	if m == nil {
		return nil
	}
	var out []string
	if m.Balance.set {
		out = append(out, core.T(loc, "Balance reported: ", "报告的余额：")+m.Balance.String())
	}
	if t, err := time.Parse(time.RFC3339, m.NextFreeCreditsGrant); err == nil && m.FreeCreditsEnabled && t.Year() > 1970 {
		out = append(out, core.T(loc, "next free credits ", "下次赠送额度 ")+t.UTC().Format(time.DateOnly))
	}
	if m.CurrentStorageBytes.set {
		gb := func(n number) string { return strconv.FormatFloat(n.value/1e9, 'f', 1, 64) + " GB" }
		used := core.T(loc, "storage used ", "已用存储 ") + gb(m.CurrentStorageBytes)
		if m.FreeStorageBytes.set {
			used += core.T(loc, " (", "（免费 ") + gb(m.FreeStorageBytes) + core.T(loc, " free)", "）")
		}
		out = append(out, used)
	}
	return out
}

func actions(state wire.CloudInstanceState) []wire.CloudActionKind {
	switch state {
	case wire.CloudInstanceStateStopped, wire.CloudInstanceStatePreempted:
		return []wire.CloudActionKind{wire.CloudActionKindStart, wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
	case wire.CloudInstanceStateRunning, wire.CloudInstanceStateStarting:
		return []wire.CloudActionKind{wire.CloudActionKindStop, wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
	case wire.CloudInstanceStateTerminated:
		return []wire.CloudActionKind{wire.CloudActionKindSyncIp}
	}
	return []wire.CloudActionKind{wire.CloudActionKindSyncIp, wire.CloudActionKindConsole}
}

func (a *adapter) toInstance(loc, account, project string, s *studio, m *membership) wire.CloudInstance {
	state := s.state()
	use := s.CodeStatus.InUse
	in := wire.CloudInstance{
		Account:     wire.CloudAccountID(account),
		ID:          wire.CloudInstanceID(project + "/" + s.ID),
		DisplayName: s.DisplayName,
		State:       state,
		ConsoleURL:  consoleURL,
		Actions:     actions(state),
		ObservedAt:  a.now(),
	}
	if in.DisplayName == "" {
		in.DisplayName = s.Name
	}
	if in.DisplayName == "" {
		in.DisplayName = s.ID
	}
	// off, the saved machine is only a guess at the next one: machineNote says so, a spec line would not
	if name := s.machine(); name != "" && !core.Offers(in.Actions, wire.CloudActionKindStart) {
		in.Spec = &wire.CloudSpec{Size: name}
	}

	var notes []string
	switch state {
	case wire.CloudInstanceStateStopped, wire.CloudInstanceStatePreempted:
		// before the press, since a start that cannot reconnect may still cost credits
		notes = append(notes, stopReason(loc, s), core.T(loc,
			"Without Persona Link in ~/.lightning_studio/on_start.sh, it may use credits and stay offline",
			"没把 Persona Link 写进 ~/.lightning_studio/on_start.sh 时，开机可能花了额度却仍然离线"))
	case wire.CloudInstanceStateRunning:
		in.Region = use.Region
		in.PublicIps, in.PrivateIps = core.PlainIPs(use.PublicIP), core.PlainIPs(use.PrivateIP)
		if use.Compute.Spot {
			in.Lifecycle = &wire.CloudLifecycle{Spot: true}
		}
		notes = append(notes, core.T(loc,
			"Persona Link does not come back by itself after a restart: start it in ~/.lightning_studio/on_start.sh",
			"重启后 Persona Link 不会自己回来：把它写进 ~/.lightning_studio/on_start.sh"))
	case wire.CloudInstanceStateUnknown:
		if a := s.CodeStatus.alert(); a != "" {
			notes = append(notes, alertNote(loc, a))
		}
		notes = append(notes, core.T(loc, "Lightning reports ", "Lightning 报告状态：")+
			core.OneLine(strings.TrimPrefix(use.Phase, phasePrefix), 60), clip(use.StatusMessage))
	default:
		if a := s.CodeStatus.alert(); a != "" && state != wire.CloudInstanceStateTerminated {
			notes = append(notes, alertNote(loc, a))
		}
		notes = append(notes, clip(use.StatusMessage))
	}
	if state != wire.CloudInstanceStateTerminated {
		notes = append(notes, machineNote(loc, s, state))
		notes = append(notes, creditNotes(loc, m)...)
	}
	in.StateDetail = join(notes)
	return in
}

// join is the notes with " · " between them; one that would pass the limit is left out rather than cut.
func join(notes []string) string {
	out := ""
	for _, n := range notes {
		if n == "" {
			continue
		}
		next := n
		if out != "" {
			next = out + " · " + n
		}
		if utf8.RuneCountInString(next) <= maxDetail {
			out = next
		}
	}
	return out
}

func (a *adapter) memberships(ctx context.Context, acct *account) ([]membership, error) {
	var body struct {
		Memberships []membership `json:"memberships"`
	}
	err := a.call(ctx, acct, http.MethodGet, "/v1/memberships", url.Values{"filter_by_user_id": {"true"}}, nil, &body)
	return body.Memberships, err
}

func studiosPath(project string) string {
	return "/v1/projects/" + url.PathEscape(project) + "/cloudspaces"
}

// studios are a teamspace's Studios; complete is false when Lightning had more pages than were read.
func (a *adapter) studios(ctx context.Context, acct *account, project string) (out []studio, complete bool, err error) {
	token := ""
	for range maxPages {
		var page struct {
			Cloudspaces   []studio `json:"cloudspaces"`
			NextPageToken string   `json:"nextPageToken"`
		}
		q := url.Values{}
		if token != "" {
			q.Set("page_token", token)
		}
		if err := a.call(ctx, acct, http.MethodGet, studiosPath(project), q, nil, &page); err != nil {
			return out, false, err
		}
		out = append(out, page.Cloudspaces...)
		if page.NextPageToken == "" {
			return out, true, nil
		}
		if page.NextPageToken == token || len(out) >= core.MaxInstances {
			break
		}
		token = page.NextPageToken
	}
	return out, false, nil
}

// Instances lists the Studios of every teamspace each account's key can reach.
func (a *adapter) Instances(ctx context.Context) ([]wire.CloudInstance, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, listBudget)
	defer cancel()
	type result struct {
		list    []wire.CloudInstance
		partial bool
		err     error
	}
	results := make([]result, len(a.accounts))
	sem := make(chan struct{}, parallel) // requests at once, over all accounts
	var wg sync.WaitGroup
	for i, acct := range a.accounts {
		wg.Go(func() {
			r := &results[i]
			r.list, r.partial, r.err = a.listAccount(ctx, acct, sem)
		})
	}
	wg.Wait()

	var out []wire.CloudInstance
	var problems []string
	var firstErr error
	failed := 0
	for i, r := range results {
		if r.err != nil {
			failed++
			if firstErr == nil {
				firstErr = r.err
			}
		}
		if r.err != nil || r.partial {
			problems = append(problems, a.accounts[i].name)
		}
		out = append(out, r.list...)
	}
	if failed == len(a.accounts) {
		return nil, nil, firstErr
	}
	return out[:min(len(out), core.MaxInstances)], problems, nil
}

func (a *adapter) listAccount(ctx context.Context, acct *account, sem chan struct{}) ([]wire.CloudInstance, bool, error) {
	teamspaces, err := a.memberships(ctx, acct)
	if err != nil {
		return nil, false, err
	}
	loc := core.Locale(ctx)
	lists := make([][]wire.CloudInstance, len(teamspaces))
	errs := make([]error, len(teamspaces))
	var wg sync.WaitGroup
	for i := range teamspaces {
		m := &teamspaces[i]
		if !idRe.MatchString(m.ProjectID) {
			errs[i] = core.Failed("%s answered a teamspace without a usable id", vendor)
			continue
		}
		wg.Go(func() {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			defer func() { <-sem }()
			studios, complete, err := a.studios(ctx, acct, m.ProjectID)
			if err == nil && !complete && len(studios) < core.MaxInstances {
				err = core.Failed("%s answered more pages than this extension reads", vendor)
			}
			errs[i] = err
			for j := range studios { // what was read before a later page failed is still true
				if idRe.MatchString(studios[j].ID) {
					lists[i] = append(lists[i], a.toInstance(loc, acct.name, m.ProjectID, &studios[j], m))
				}
			}
		})
	}
	wg.Wait()
	var out []wire.CloudInstance
	var firstErr error
	for i := range teamspaces {
		out = append(out, lists[i]...)
		if errs[i] != nil && firstErr == nil {
			firstErr = errs[i]
		}
	}
	if firstErr != nil && len(out) == 0 && !slices.Contains(errs, nil) {
		return nil, false, firstErr
	}
	return out, firstErr != nil, nil
}

// resolve is the account, teamspace and Studio ref names.
func (a *adapter) resolve(loc string, ref wire.CloudInstanceRef) (acct *account, project, id string, err error) {
	project, id, _ = strings.Cut(string(ref.ID), "/")
	i := slices.IndexFunc(a.accounts, func(acct *account) bool { return acct.name == string(ref.Account) })
	if i < 0 || !idRe.MatchString(project) || !idRe.MatchString(id) {
		return nil, "", "", noStudio(loc)
	}
	return a.accounts[i], project, id, nil
}

func noStudio(loc string) error {
	return core.NotFound("%s", core.T(loc, "Lightning AI: no such Studio.", "Lightning AI：没有这个 Studio。"))
}

func (a *adapter) studio(ctx context.Context, acct *account, project, id string) (*studio, error) {
	s := &studio{}
	if err := a.call(ctx, acct, http.MethodGet, studiosPath(project)+"/"+url.PathEscape(id), nil, nil, s); err != nil {
		return nil, err
	}
	if s.ID != id {
		return nil, noStudio(core.Locale(ctx))
	}
	return s, nil
}

// Instance reads one Studio now. The credits and storage come from a second request: without them the Studio is still
// answered.
func (a *adapter) Instance(ctx context.Context, ref wire.CloudInstanceRef) (wire.CloudInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	loc := core.Locale(ctx)
	acct, project, id, err := a.resolve(loc, ref)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	var teamspace *membership
	var wg sync.WaitGroup
	wg.Go(func() {
		list, err := a.memberships(ctx, acct)
		if i := slices.IndexFunc(list, func(m membership) bool { return m.ProjectID == project }); err == nil && i >= 0 {
			teamspace = &list[i]
		}
	})
	s, err := a.studio(ctx, acct, project, id)
	if err != nil {
		cancel()
		wg.Wait()
		return wire.CloudInstance{}, err
	}
	wg.Wait()
	return a.toInstance(loc, acct.name, project, s, teamspace), nil
}

// Action starts or stops a Studio.
func (a *adapter) Action(ctx context.Context, act core.Action) (wire.CloudActionResult, error) {
	ctx, cancel := context.WithTimeout(core.WithLocale(ctx, act.Locale), writeBudget)
	defer cancel()
	if act.Kind != wire.CloudActionKindStart && act.Kind != wire.CloudActionKindStop {
		return wire.CloudActionResult{}, core.Unsupported("%s", core.T(act.Locale,
			"Lightning AI does not offer this action.", "Lightning AI 不支持这个操作。"))
	}
	acct, project, id, err := a.resolve(act.Locale, act.Ref)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	s, err := a.studio(ctx, acct, project, id)
	if err != nil {
		return wire.CloudActionResult{}, notAsked(err)
	}
	if act.Kind == wire.CloudActionKindStop {
		return a.stop(ctx, act, acct, project, s)
	}
	return a.start(ctx, act, acct, project, s)
}

// notAsked marks a failure from before the start or stop was sent: the same request may be tried again.
func notAsked(err error) error {
	var e *core.Error
	if !errors.As(err, &e) {
		e = core.AsError(err)
	}
	again := *e
	again.Transient = true
	return &again
}

// start asks for the Studio on its saved machine, as the SDK does when no machine is named: only whether the machine is
// interruptible is sent, and that is the teamspace's own setting. No machine is ever chosen here.
func (a *adapter) start(ctx context.Context, act core.Action, acct *account, project string, s *studio) (wire.CloudActionResult, error) {
	state := s.state()
	if state == wire.CloudInstanceStateRunning {
		return wire.CloudActionResult{Status: wire.CloudActionStatusDone,
			Message: core.T(act.Locale, "The Studio is already running.", "Studio 已在运行。")}, nil
	}
	if !core.Offers(actions(state), wire.CloudActionKindStart) {
		return wire.CloudActionResult{}, core.InvalidState("%s", core.T(act.Locale,
			"Lightning AI only starts a Studio that is stopped.", "Lightning AI 只能启动已停止的 Studio。"))
	}
	var teamspace struct {
		Settings struct {
			Spot bool `json:"startStudioOnSpotInstance"`
		} `json:"projectSettings"`
	}
	if err := a.call(ctx, acct, http.MethodGet, "/v1/projects/"+url.PathEscape(project), nil, nil, &teamspace); err != nil {
		return wire.CloudActionResult{}, notAsked(err)
	}
	var started struct {
		ID string `json:"cloudSpaceInstanceId"`
	}
	body := map[string]any{"compute_config": map[string]any{"spot": teamspace.Settings.Spot}}
	if err := a.call(ctx, acct, http.MethodPost, studiosPath(project)+"/"+url.PathEscape(s.ID)+"/start", nil, body, &started); err != nil {
		return wire.CloudActionResult{}, err
	}
	if failed := a.watchStart(ctx, acct, project, s.ID, started.ID); failed != nil {
		return wire.CloudActionResult{}, failed
	}
	return wire.CloudActionResult{Status: wire.CloudActionStatusAccepted, Message: core.T(act.Locale,
		"Asked Lightning AI to start the Studio. ", "已请 Lightning AI 启动 Studio。") + machineNote(act.Locale, s, state)}, nil
}

// watchStart is what went wrong right after Lightning accepted a start, nil when nothing did while it was watched or the
// machine runs. It takes for a failure what Lightning's own client does (cli/src/commands/studio_lifecycle.rs): an alert
// about the requested machine, or a machine that failed or is stopping, stopped or deleted. machine is the one this
// start made, "" when Lightning did not say: another one's phase says nothing about it. A look that fails says nothing.
func (a *adapter) watchStart(ctx context.Context, acct *account, project, id, machine string) *core.Error {
	for range int(startWatch / startLook) {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(a.look):
		}
		var now codeStatus
		if err := a.call(ctx, acct, http.MethodGet, studiosPath(project)+"/"+url.PathEscape(id)+"/codestatus", nil, nil, &now); err != nil {
			continue
		}
		if alert := now.alert(); alert != "" {
			msg := vendor + ": " + alert
			if e := byWords(msg); e != nil {
				return e
			}
			return core.Refused("%s", msg)
		}
		if machine != "" && now.InUse.ID != "" && now.InUse.ID != machine {
			continue
		}
		switch phase := strings.TrimPrefix(now.InUse.Phase, phasePrefix); phase {
		case "RUNNING":
			return nil
		case "FAILED", "STOPPING", "STOPPED", "DELETED":
			msg := vendor + ": " + core.T(core.Locale(ctx), "the start ended as ", "启动后变成 ") + phase
			if why := clip(now.InUse.StatusMessage); why != "" {
				msg += " · " + why
			}
			if e := byWords(msg); e != nil {
				return e
			}
			return core.Failed("%s", msg)
		}
	}
	return nil
}

func (a *adapter) stop(ctx context.Context, act core.Action, acct *account, project string, s *studio) (wire.CloudActionResult, error) {
	state := s.state()
	if state == wire.CloudInstanceStateStopped || state == wire.CloudInstanceStatePreempted {
		return wire.CloudActionResult{Status: wire.CloudActionStatusDone,
			Message: core.T(act.Locale, "The Studio is already stopped.", "Studio 已经停止。")}, nil
	}
	if !core.Offers(actions(state), wire.CloudActionKindStop) {
		return wire.CloudActionResult{}, core.InvalidState("%s", core.T(act.Locale,
			"Lightning AI only stops a Studio that is running or starting.", "Lightning AI 只能停止运行中或启动中的 Studio。"))
	}
	if err := a.call(ctx, acct, http.MethodPost, studiosPath(project)+"/"+url.PathEscape(s.ID)+"/stop", nil, nil, nil); err != nil {
		return wire.CloudActionResult{}, err
	}
	return wire.CloudActionResult{Status: wire.CloudActionStatusAccepted,
		Message: core.T(act.Locale, "Asked Lightning AI to stop the Studio.", "已请 Lightning AI 停止 Studio。")}, nil
}

// Snapshots is unsupported: Studios keep their files, but Lightning has no snapshots of them to list.
func (a *adapter) Snapshots(ctx context.Context, _ wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	return nil, core.Unsupported("%s", core.T(core.Locale(ctx),
		"Lightning AI does not have Studio snapshots.", "Lightning AI 不支持 Studio 快照。"))
}
