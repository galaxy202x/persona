package feishu

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	AccountsFeishu     = "https://accounts.feishu.cn"
	AccountsLark       = "https://accounts.larksuite.com"
	LauncherLarkOffice = "https://open.larkoffice.com"
	RegistrationPath   = "/oauth/v1/app/registration"

	registrationArchetype  = "PersonalAgent"
	registrationAuthMethod = "client_secret"
	registrationUserInfo   = "open_id tenant_brand"

	// ScopeSelfManage lets the app inspect its own configuration.
	ScopeSelfManage = "application:application:self_manage"

	// Unmentioned group messaging scopes (all three are required together so
	// alert/incident groups dominated by other bots do not silently drop events).
	ScopeGroupMessage             = "im:message.group_msg"
	ScopeGroupMessageIncludeBot   = "im:message.group_msg.include_bot:read"
	ScopeGroupAtMessageIncludeBot = "im:message.group_at_msg.include_bot:readonly"

	CallbackCardAction = "card.action.trigger"
)

// BaseRegisterScopes are the minimal messaging scopes requested for every bot
// created via device-code registration. Sensitive unmentioned group scopes and
// meeting scopes stay opt-in to reduce enterprise admin approval friction.
var BaseRegisterScopes = []string{
	ScopeSelfManage,
	"im:message",
	"im:message:send_as_bot",
	"im:message.p2p_msg:readonly",
	"im:message.group_at_msg:readonly",
	"im:chat:readonly",
	"contact:user.base:readonly",
	"cardkit:card:write",
	"im:message.reactions:read",
	"im:message.reactions:write_only",
	"im:resource",
}

// GroupAllMsgScopes are requested only when EnableGroupAllMsg is true.
var GroupAllMsgScopes = []string{
	ScopeGroupMessage,
	ScopeGroupMessageIncludeBot,
	ScopeGroupAtMessageIncludeBot,
}

// MeetingRegisterScopes are requested only when EnableMeeting is true.
var MeetingRegisterScopes = []string{
	"vc:meeting.bot.join:write",
	"vc:meeting.meetingevent:read",
	"vc:meeting:readonly",
	"vc:meeting.bot.realtime:write",
	"vc:meeting.message:write",
}

// NormalizeRegion normalizes a region label to "feishu" or "lark".
func NormalizeRegion(region string) string {
	switch strings.ToLower(strings.TrimSpace(region)) {
	case "lark":
		return "lark"
	default:
		return "feishu"
	}
}

// AccountsHost maps a region name ("feishu" or "lark") to the official accounts origin.
func AccountsHost(region string) string {
	if NormalizeRegion(region) == "lark" {
		return AccountsLark
	}
	return AccountsFeishu
}

// AppConsoleURL returns the Feishu/Lark developer console URL for an app ID.
func AppConsoleURL(region, appID string) string {
	id := strings.TrimSpace(appID)
	if id == "" {
		return ""
	}
	return ResolveDomain(NormalizeRegion(region)) + "/app/" + url.PathEscape(id)
}

// MeetingLauncherURL returns the official Feishu/Lark tp=vc launcher URL used to
// enable video-conferencing (VC) bot capability on an app without requiring calendar scopes.
func MeetingLauncherURL(region, appID string) string {
	id := strings.TrimSpace(appID)
	if id == "" {
		return ""
	}
	host := LauncherLarkOffice
	if NormalizeRegion(region) == "lark" {
		host = DomainLark
	}
	return host + "/page/launcher?clientID=" + url.QueryEscape(id) + "&tp=vc"
}

// PollStatus classifies the protocol result of a single registration poll.
type PollStatus string

const (
	PollDone     PollStatus = "done"
	PollPending  PollStatus = "pending"
	PollSlowDown PollStatus = "slow_down"
	PollExpired  PollStatus = "expired"
	PollDenied   PollStatus = "denied"
	PollInvalid  PollStatus = "invalid" // invalid_grant: terminal, must not switch region
	PollUnknown  PollStatus = "unknown" // unrecognized error: may indicate wrong region if TenantBrand is set
)

// Terminal reports whether polling further cannot produce a credential.
func (s PollStatus) Terminal() bool {
	switch s {
	case PollExpired, PollDenied, PollInvalid:
		return true
	default:
		return false
	}
}

// BeginSpec configures one device-code app registration request.
type BeginSpec struct {
	AppName           string
	Region            string // "feishu" or "lark" (default "feishu")
	AppID             string // optional: add scopes to an existing app instead of creating a new one
	EnableGroupAllMsg bool   // include unmentioned group message + include_bot triple
	EnableMeeting     bool   // include VC meeting tenant scopes
	EnableCalendar    bool   // explicitly opt into calendar user scopes (default false; enterprise tenants may block calendar scopes)
}

// RegisterChallenge holds the device-code challenge returned by Begin.
type RegisterChallenge struct {
	Region          string
	DeviceCode      string
	UserCode        string
	VerificationURL string
	ExpiresIn       int
	Interval        int
}

// RegisterTicket holds the result of one Poll call.
type RegisterTicket struct {
	Status           PollStatus
	AppID            string
	AppSecret        string
	OwnerOpenID      string
	TenantBrand      string
	Error            string
	ErrorDescription string
}

// Registrar talks to Feishu/Lark accounts sites for device-code app registration.
// Its HTTP client strictly refuses 3xx redirects.
type Registrar struct {
	http *http.Client
	host func(region string) string
}

// NewRegistrar constructs a Registrar with redirect following disabled.
func NewRegistrar() *Registrar {
	return &Registrar{
		http: &http.Client{
			Timeout: 30 * time.Second,
			// Registration endpoints never legitimately redirect; refusing 3xx prevents
			// leaking device_code or form payloads to another listener.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		host: AccountsHost,
	}
}

// WithHTTP replaces the HTTP client (primarily for tests).
func (r *Registrar) WithHTTP(h *http.Client) *Registrar {
	if h != nil {
		r.http = h
	}
	return r
}

// WithHost overrides the accounts host for all regions (used in tests).
func (r *Registrar) WithHost(host string) *Registrar {
	trimmed := strings.TrimRight(strings.TrimSpace(host), "/")
	if trimmed != "" {
		r.host = func(string) string { return trimmed }
	}
	return r
}

// WithHostFunc overrides the per-region host resolver (used in dual-region tests).
func (r *Registrar) WithHostFunc(fn func(region string) string) *Registrar {
	if fn != nil {
		r.host = fn
	}
	return r
}

// ScopesForSpec returns the deduplicated tenant scopes requested for spec.
func ScopesForSpec(spec BeginSpec) []string {
	scopes := make([]string, 0, len(BaseRegisterScopes)+len(GroupAllMsgScopes)+len(MeetingRegisterScopes))
	scopes = append(scopes, BaseRegisterScopes...)
	if spec.EnableGroupAllMsg {
		scopes = append(scopes, GroupAllMsgScopes...)
	}
	if spec.EnableMeeting {
		scopes = append(scopes, MeetingRegisterScopes...)
	}
	return uniqueNonEmpty(scopes)
}

// UserScopesForSpec returns the deduplicated user scopes requested for spec.
// Calendar readonly user scopes are requested only when EnableCalendar is explicitly true
// so enterprise tenants blocking calendar scopes do not reject default meeting registration.
func UserScopesForSpec(spec BeginSpec) []string {
	if !spec.EnableCalendar {
		return nil
	}
	return uniqueNonEmpty(MeetingUserRegisterScopes)
}

// Begin initiates a Feishu/Lark device-code app registration flow.
func (r *Registrar) Begin(ctx context.Context, spec BeginSpec) (RegisterChallenge, error) {
	region := NormalizeRegion(spec.Region)
	form := url.Values{
		"action":            {"begin"},
		"archetype":         {registrationArchetype},
		"auth_method":       {registrationAuthMethod},
		"request_user_info": {registrationUserInfo},
	}
	appID := strings.TrimSpace(spec.AppID)
	if appID != "" {
		form.Set("client_id", appID)
		form.Set("app_id", appID)
	}

	var out struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		ExpireIn                int    `json:"expire_in"`
		Interval                int    `json:"interval"`
		Error                   string `json:"error"`
		ErrorDescription        string `json:"error_description"`
	}
	if err := r.postForm(ctx, region, form, &out); err != nil {
		return RegisterChallenge{}, err
	}
	if strings.TrimSpace(out.Error) != "" {
		return RegisterChallenge{}, fmt.Errorf("feishu registration begin: %s", cmp.Or(strings.TrimSpace(out.ErrorDescription), strings.TrimSpace(out.Error)))
	}
	deviceCode := strings.TrimSpace(out.DeviceCode)
	if deviceCode == "" {
		return RegisterChallenge{}, errors.New("feishu registration begin: missing device_code")
	}

	rawURL := strings.TrimSpace(out.VerificationURIComplete)
	userCode := strings.TrimSpace(out.UserCode)
	if rawURL == "" {
		base := strings.TrimSpace(out.VerificationURI)
		if base != "" && userCode != "" {
			rawURL = strings.TrimRight(base, "/") + "?user_code=" + url.QueryEscape(userCode)
		}
	}
	if rawURL == "" {
		return RegisterChallenge{}, errors.New("feishu registration begin: missing verification_uri")
	}

	verificationURL, err := buildVerificationURL(rawURL, spec)
	if err != nil {
		return RegisterChallenge{}, err
	}
	expiresIn := out.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = out.ExpireIn
	}
	return RegisterChallenge{
		Region:          region,
		DeviceCode:      deviceCode,
		UserCode:        userCode,
		VerificationURL: verificationURL,
		ExpiresIn:       expiresIn,
		Interval:        out.Interval,
	}, nil
}

// Poll checks the status of an in-progress device-code registration once.
// Protocol errors (including HTTP 200 responses with a non-empty JSON error field)
// are returned in RegisterTicket.Status rather than as a Go error.
func (r *Registrar) Poll(ctx context.Context, region, deviceCode string) (RegisterTicket, error) {
	code := strings.TrimSpace(deviceCode)
	if code == "" {
		return RegisterTicket{}, errors.New("feishu registration poll: device_code is required")
	}
	form := url.Values{
		"action":      {"poll"},
		"device_code": {code},
	}
	var out struct {
		ClientID         string `json:"client_id"`
		ClientSecret     string `json:"client_secret"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		UserInfo         struct {
			OpenID      string `json:"open_id"`
			TenantBrand string `json:"tenant_brand"`
		} `json:"user_info"`
	}
	if err := r.postForm(ctx, NormalizeRegion(region), form, &out); err != nil {
		return RegisterTicket{}, err
	}

	protoErr := strings.TrimSpace(out.Error)
	ticket := RegisterTicket{
		AppID:            strings.TrimSpace(out.ClientID),
		AppSecret:        strings.TrimSpace(out.ClientSecret),
		OwnerOpenID:      strings.TrimSpace(out.UserInfo.OpenID),
		TenantBrand:      strings.ToLower(strings.TrimSpace(out.UserInfo.TenantBrand)),
		Error:            protoErr,
		ErrorDescription: strings.TrimSpace(out.ErrorDescription),
	}
	switch protoErr {
	case "":
		// Credentials may still be provisioning even when error is empty.
		if ticket.AppID != "" && ticket.AppSecret != "" {
			ticket.Status = PollDone
		} else {
			ticket.Status = PollPending
		}
	case "authorization_pending":
		ticket.Status = PollPending
	case "slow_down":
		ticket.Status = PollSlowDown
	case "expired_token":
		ticket.Status = PollExpired
	case "access_denied":
		ticket.Status = PollDenied
	case "invalid_grant":
		ticket.Status = PollInvalid
	default:
		ticket.Status = PollUnknown
	}
	return ticket, nil
}

func (r *Registrar) postForm(ctx context.Context, region string, form url.Values, out any) error {
	endpoint := strings.TrimRight(r.host(region), "/") + RegistrationPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := r.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
	if readErr != nil {
		return readErr
	}
	if len(raw) > responseLimit {
		return fmt.Errorf("feishu registration: response exceeded %d bytes", responseLimit)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("feishu registration: HTTP %d: %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("feishu registration: HTTP %d: %w", resp.StatusCode, err)
	}
	return nil
}

func buildVerificationURL(raw string, spec BeginSpec) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("feishu registration: parse verification url: %w", err)
	}
	q := parsed.Query()
	setIfAbsent(q, "from", "sdk")
	setIfAbsent(q, "tp", "sdk")
	if name := strings.TrimSpace(spec.AppName); name != "" {
		setIfAbsent(q, "name", name)
	}
	appID := strings.TrimSpace(spec.AppID)
	if appID != "" {
		setIfAbsent(q, "clientID", appID)
	}
	if q.Get("addons") == "" {
		addons, err := EncodeAddonsWithUserScopes(ScopesForSpec(spec), UserScopesForSpec(spec), []string{CallbackCardAction}, appID)
		if err != nil {
			return "", err
		}
		if addons != "" {
			q.Set("addons", addons)
		}
	}
	parsed.RawQuery = q.Encode()
	return parsed.String(), nil
}

// EncodeAddons encodes tenant scopes, callbacks, and optional existing app_id into
// the Feishu registration addons query parameter: JSON -> gzip -> base64url (no padding).
func EncodeAddons(tenantScopes, callbacks []string, appID string) (string, error) {
	return EncodeAddonsWithUserScopes(tenantScopes, nil, callbacks, appID)
}

// EncodeAddonsWithUserScopes encodes tenant scopes, optional user scopes ("scopes.user"),
// callbacks, and optional existing app_id into the Feishu registration addons query parameter.
func EncodeAddonsWithUserScopes(tenantScopes, userScopes, callbacks []string, appID string) (string, error) {
	tenantScopes = uniqueNonEmpty(tenantScopes)
	userScopes = uniqueNonEmpty(userScopes)
	callbacks = uniqueNonEmpty(callbacks)
	appID = strings.TrimSpace(appID)
	if len(tenantScopes) == 0 && len(userScopes) == 0 && len(callbacks) == 0 && appID == "" {
		return "", nil
	}
	payload := make(map[string]any, 3)
	if len(tenantScopes) > 0 || len(userScopes) > 0 {
		scopesObj := make(map[string][]string, 2)
		if len(tenantScopes) > 0 {
			scopesObj["tenant"] = tenantScopes
		}
		if len(userScopes) > 0 {
			scopesObj["user"] = userScopes
		}
		payload["scopes"] = scopesObj
	}
	if len(callbacks) > 0 {
		payload["callbacks"] = map[string][]string{"items": callbacks}
	}
	if appID != "" {
		payload["app_id"] = appID
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("feishu registration: marshal addons: %w", err)
	}
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(raw); err != nil {
		_ = w.Close()
		return "", fmt.Errorf("feishu registration: gzip addons: %w", err)
	}
	if err := w.Close(); err != nil {
		return "", fmt.Errorf("feishu registration: close gzip addons: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf.Bytes()), nil
}

func setIfAbsent(q url.Values, key, val string) {
	if q.Get(key) == "" {
		q.Set(key, val)
	}
}

func uniqueNonEmpty(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
