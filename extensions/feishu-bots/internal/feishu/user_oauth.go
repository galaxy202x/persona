package feishu

import (
	"bytes"
	"cmp"
	"context"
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
	// DeviceAuthPath is the RFC 8628 device authorization endpoint on Feishu/Lark accounts hosts.
	DeviceAuthPath = "/oauth/v1/device_authorization"
	// UserOAuthTokenPath is the OAuth v2 token endpoint on Feishu/Lark open hosts.
	UserOAuthTokenPath = "/open-apis/authen/v2/oauth/token"

	deviceCodeGrantType = "urn:ietf:params:oauth:grant-type:device_code"

	// ScopeCalendarReadonly is the primary Feishu user scope for reading primary calendar and upcoming VC events.
	ScopeCalendarReadonly = "calendar:calendar:readonly"
	// ScopeCalendarRead and ScopeCalendarEventRead are fallback granular calendar user scopes.
	ScopeCalendarRead      = "calendar:calendar:read"
	ScopeCalendarEventRead = "calendar:calendar.event:read"
	// ScopeOfflineAccess requests a refresh_token alongside the user access token.
	ScopeOfflineAccess = "offline_access"
)

// CalendarPrimaryDeviceScopes are requested first during one-click calendar User OAuth.
var CalendarPrimaryDeviceScopes = []string{
	ScopeOfflineAccess,
	ScopeCalendarReadonly,
}

// CalendarFallbackDeviceScopes are tried when the primary scope returns invalid_scope.
var CalendarFallbackDeviceScopes = []string{
	ScopeOfflineAccess,
	ScopeCalendarRead,
	ScopeCalendarEventRead,
}

// MeetingUserRegisterScopes are user scopes declared in one-click app registration addons
// and Open Platform AutoConfigure only when EnableCalendar is explicitly true.
var MeetingUserRegisterScopes = []string{
	ScopeCalendarReadonly,
}

// invalidGrantCodes are Feishu OAuth v2 token endpoint codes meaning the refresh token
// or grant has expired, been revoked, or already been rotated and requires re-authorization.
var invalidGrantCodes = map[int]bool{
	20037: true,
	20064: true,
	20073: true,
	20074: true,
}

// OAuthError classifies failures from the Feishu User OAuth device/token endpoints.
type OAuthError struct {
	Op           string
	Status       int
	Code         int
	OAuthCode    string
	Msg          string
	InvalidGrant bool
	InvalidScope bool
}

func (e *OAuthError) Error() string {
	if e == nil {
		return ""
	}
	if e.Msg != "" {
		return fmt.Sprintf("feishu %s: %s", e.Op, e.Msg)
	}
	return fmt.Sprintf("feishu %s: HTTP %d code=%d", e.Op, e.Status, e.Code)
}

// IsInvalidGrant reports whether err indicates an expired, revoked, or rotated grant requiring re-authorization.
func IsInvalidGrant(err error) bool {
	var oe *OAuthError
	return errors.As(err, &oe) && oe.InvalidGrant
}

// IsInvalidScope reports whether err indicates an invalid_scope response.
func IsInvalidScope(err error) bool {
	var oe *OAuthError
	return errors.As(err, &oe) && oe.InvalidScope
}

// DeviceAuthChallenge holds the RFC 8628 challenge returned by BeginDeviceAuth.
type DeviceAuthChallenge struct {
	Region          string
	DeviceCode      string
	UserCode        string
	VerificationURL string
	Scope           string
	ExpiresIn       int
	Interval        int
}

// UserOAuthToken holds a Feishu User OAuth access/refresh token pair.
type UserOAuthToken struct {
	AccessToken      string
	RefreshToken     string
	ExpiresAt        time.Time
	RefreshExpiresAt time.Time
	Scope            string
}

// DeviceAuthPollStatus classifies one poll attempt against the OAuth v2 token endpoint.
type DeviceAuthPollStatus string

const (
	DeviceAuthDone     DeviceAuthPollStatus = "done"
	DeviceAuthPending  DeviceAuthPollStatus = "pending"
	DeviceAuthSlowDown DeviceAuthPollStatus = "slow_down"
	DeviceAuthExpired  DeviceAuthPollStatus = "expired"
	DeviceAuthDenied   DeviceAuthPollStatus = "denied"
	DeviceAuthFailed   DeviceAuthPollStatus = "failed"
)

// DeviceAuthPoll holds the result of one PollDeviceAuth call.
type DeviceAuthPoll struct {
	Status    DeviceAuthPollStatus
	Token     UserOAuthToken
	ErrorText string
}

// UserOAuthClient talks to Feishu/Lark accounts and open hosts for RFC 8628 User OAuth
// device authorization and refresh_token rotation. Its HTTP client strictly refuses 3xx redirects.
type UserOAuthClient struct {
	http         *http.Client
	accountsHost func(region string) string
	openHost     func(region string) string
	now          func() time.Time
}

// NewUserOAuthClient constructs a UserOAuthClient with redirect following disabled.
func NewUserOAuthClient() *UserOAuthClient {
	return &UserOAuthClient{
		http: &http.Client{
			Timeout: 30 * time.Second,
			// OAuth endpoints never legitimately redirect; refusing 3xx prevents leaking
			// app secrets, device codes, or refresh tokens to another listener.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		accountsHost: AccountsHost,
		openHost:     ResolveDomain,
		now:          func() time.Time { return time.Now().UTC() },
	}
}

// WithHTTP replaces the underlying HTTP client (primarily for tests).
func (u *UserOAuthClient) WithHTTP(h *http.Client) *UserOAuthClient {
	if h != nil {
		u.http = h
	}
	return u
}

// WithHosts overrides the accounts and open hosts for all regions (used in tests).
func (u *UserOAuthClient) WithHosts(accounts, open string) *UserOAuthClient {
	if a := strings.TrimRight(strings.TrimSpace(accounts), "/"); a != "" {
		u.accountsHost = func(string) string { return a }
	}
	if o := strings.TrimRight(strings.TrimSpace(open), "/"); o != "" {
		u.openHost = func(string) string { return o }
	}
	return u
}

// WithNow overrides the clock (used in tests).
func (u *UserOAuthClient) WithNow(fn func() time.Time) *UserOAuthClient {
	if fn != nil {
		u.now = fn
	}
	return u
}

// BeginCalendarDeviceAuth initiates RFC 8628 device authorization for calendar readonly scopes,
// falling back from calendar:calendar:readonly to calendar:calendar:read + calendar:calendar.event:read
// if the tenant/app responds with invalid_scope.
func (u *UserOAuthClient) BeginCalendarDeviceAuth(ctx context.Context, region, appID, appSecret string) (DeviceAuthChallenge, error) {
	ch, err := u.BeginDeviceAuth(ctx, region, appID, appSecret, CalendarPrimaryDeviceScopes)
	if err == nil || !IsInvalidScope(err) {
		return ch, err
	}
	return u.BeginDeviceAuth(ctx, region, appID, appSecret, CalendarFallbackDeviceScopes)
}

// BeginDeviceAuth calls POST <accounts_host>/oauth/v1/device_authorization using HTTP Basic Auth
// (appID:appSecret) and form-encoded client_id + scope.
func (u *UserOAuthClient) BeginDeviceAuth(ctx context.Context, region, appID, appSecret string, scopes []string) (DeviceAuthChallenge, error) {
	appID = strings.TrimSpace(appID)
	appSecret = strings.TrimSpace(appSecret)
	if appID == "" || appSecret == "" {
		return DeviceAuthChallenge{}, &OAuthError{Op: "device_authorization", Msg: "app_id and app_secret are required"}
	}
	region = NormalizeRegion(region)
	scopeStr := strings.Join(uniqueNonEmpty(scopes), " ")
	form := url.Values{
		"client_id": {appID},
		"scope":     {scopeStr},
	}
	endpoint := strings.TrimRight(u.accountsHost(region), "/") + DeviceAuthPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return DeviceAuthChallenge{}, &OAuthError{Op: "device_authorization", Msg: err.Error()}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(appID, appSecret)

	var out struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		ExpireIn                int    `json:"expire_in"`
		Interval                int    `json:"interval"`
		Code                    int    `json:"code"`
		Error                   string `json:"error"`
	}
	status, err := u.doJSON(req, "device_authorization", &out)
	if err != nil {
		return DeviceAuthChallenge{}, err
	}
	userCode := strings.TrimSpace(out.UserCode)
	page := buildDeviceVerificationPage(out.VerificationURIComplete, out.VerificationURI, userCode)
	deviceCode := strings.TrimSpace(out.DeviceCode)
	oauthErr := strings.TrimSpace(out.Error)
	if status/100 != 2 || out.Code != 0 || oauthErr != "" || deviceCode == "" || page == "" {
		oe := &OAuthError{
			Op:           "device_authorization",
			Status:       status,
			Code:         out.Code,
			OAuthCode:    oauthErr,
			InvalidScope: oauthErr == "invalid_scope",
			Msg:          formatOAuthDiagnostic(oauthErr, out.Code, status),
		}
		if status/100 == 2 && out.Code == 0 && oauthErr == "" {
			oe.Msg = "missing device_code or verification_uri in response"
		}
		return DeviceAuthChallenge{}, oe
	}
	expiresIn := out.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = out.ExpireIn
	}
	return DeviceAuthChallenge{
		Region:          region,
		DeviceCode:      deviceCode,
		UserCode:        userCode,
		VerificationURL: page,
		Scope:           scopeStr,
		ExpiresIn:       expiresIn,
		Interval:        out.Interval,
	}, nil
}

type oauthTokenAnswer struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	ExpiresIn        int    `json:"expires_in"`
	RefreshExpiresIn int    `json:"refresh_expires_in"`
	Scope            string `json:"scope"`
	Code             int    `json:"code"`
	Error            string `json:"error"`
}

func (a oauthTokenAnswer) failed(status int) bool {
	return status/100 != 2 || a.Code != 0 || strings.TrimSpace(a.Error) != "" || strings.TrimSpace(a.AccessToken) == ""
}

// PollDeviceAuth polls POST <open_host>/open-apis/authen/v2/oauth/token once for deviceCode.
func (u *UserOAuthClient) PollDeviceAuth(ctx context.Context, region, appID, appSecret, deviceCode string) (DeviceAuthPoll, error) {
	appID = strings.TrimSpace(appID)
	appSecret = strings.TrimSpace(appSecret)
	deviceCode = strings.TrimSpace(deviceCode)
	if appID == "" || appSecret == "" || deviceCode == "" {
		return DeviceAuthPoll{}, &OAuthError{Op: "device_poll", Msg: "app_id, app_secret, and device_code are required"}
	}
	ans, status, err := u.postToken(ctx, NormalizeRegion(region), map[string]string{
		"grant_type":    deviceCodeGrantType,
		"device_code":   deviceCode,
		"client_id":     appID,
		"client_secret": appSecret,
	})
	if err != nil {
		return DeviceAuthPoll{}, err
	}
	switch strings.TrimSpace(ans.Error) {
	case "authorization_pending":
		return DeviceAuthPoll{Status: DeviceAuthPending}, nil
	case "slow_down":
		return DeviceAuthPoll{Status: DeviceAuthSlowDown}, nil
	case "expired_token":
		return DeviceAuthPoll{Status: DeviceAuthExpired}, nil
	case "access_denied":
		return DeviceAuthPoll{Status: DeviceAuthDenied}, nil
	}
	if ans.failed(status) {
		oe := classifyTokenError("device_poll", status, ans)
		if status == http.StatusTooManyRequests || status >= 500 || ans.Code == 99991400 {
			return DeviceAuthPoll{}, oe
		}
		return DeviceAuthPoll{
			Status:    DeviceAuthFailed,
			ErrorText: cmp.Or(oe.Msg, oe.Error()),
		}, nil
	}
	return DeviceAuthPoll{
		Status: DeviceAuthDone,
		Token:  u.tokenFromAnswer(ans, ""),
	}, nil
}

// RefreshUserToken exchanges refreshToken for a fresh access/refresh token pair.
// When the platform omits a rotated refresh_token, the existing refreshToken is preserved.
func (u *UserOAuthClient) RefreshUserToken(ctx context.Context, region, appID, appSecret, refreshToken string) (UserOAuthToken, error) {
	appID = strings.TrimSpace(appID)
	appSecret = strings.TrimSpace(appSecret)
	refreshToken = strings.TrimSpace(refreshToken)
	if appID == "" || appSecret == "" || refreshToken == "" {
		return UserOAuthToken{}, &OAuthError{Op: "refresh_token", Msg: "app_id, app_secret, and refresh_token are required"}
	}
	ans, status, err := u.postToken(ctx, NormalizeRegion(region), map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": refreshToken,
		"client_id":     appID,
		"client_secret": appSecret,
	})
	if err != nil {
		return UserOAuthToken{}, err
	}
	if ans.failed(status) {
		return UserOAuthToken{}, classifyTokenError("refresh_token", status, ans)
	}
	return u.tokenFromAnswer(ans, refreshToken), nil
}

func (u *UserOAuthClient) postToken(ctx context.Context, region string, body map[string]string) (oauthTokenAnswer, int, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return oauthTokenAnswer{}, 0, err
	}
	endpoint := strings.TrimRight(u.openHost(region), "/") + UserOAuthTokenPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return oauthTokenAnswer{}, 0, &OAuthError{Op: "oauth_token", Msg: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	var ans oauthTokenAnswer
	status, err := u.doJSON(req, "oauth_token", &ans)
	return ans, status, err
}

func (u *UserOAuthClient) doJSON(req *http.Request, op string, out any) (int, error) {
	resp, err := u.http.Do(req)
	if err != nil {
		if ctxErr := req.Context().Err(); ctxErr != nil {
			return 0, ctxErr
		}
		return 0, &OAuthError{Op: op, Msg: err.Error()}
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
	if readErr != nil {
		return resp.StatusCode, &OAuthError{Op: op, Status: resp.StatusCode, Msg: readErr.Error()}
	}
	if len(raw) > responseLimit {
		return resp.StatusCode, &OAuthError{Op: op, Status: resp.StatusCode, Msg: fmt.Sprintf("response exceeded %d bytes", responseLimit)}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, &OAuthError{
			Op:     op,
			Status: resp.StatusCode,
			Msg:    fmt.Sprintf("HTTP %d: %s", resp.StatusCode, http.StatusText(resp.StatusCode)),
		}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return resp.StatusCode, &OAuthError{
			Op:     op,
			Status: resp.StatusCode,
			Msg:    fmt.Sprintf("HTTP %d: invalid JSON response", resp.StatusCode),
		}
	}
	return resp.StatusCode, nil
}

func (u *UserOAuthClient) tokenFromAnswer(a oauthTokenAnswer, oldRefresh string) UserOAuthToken {
	now := u.now().UTC()
	tok := UserOAuthToken{
		AccessToken:  strings.TrimSpace(a.AccessToken),
		RefreshToken: strings.TrimSpace(a.RefreshToken),
		ExpiresAt:    now.Add(time.Duration(max(a.ExpiresIn, 0)) * time.Second),
		Scope:        strings.TrimSpace(a.Scope),
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = oldRefresh
	}
	if a.RefreshExpiresIn > 0 {
		tok.RefreshExpiresAt = now.Add(time.Duration(a.RefreshExpiresIn) * time.Second)
	}
	return tok
}

func classifyTokenError(op string, status int, a oauthTokenAnswer) *OAuthError {
	oauthErr := strings.TrimSpace(a.Error)
	oe := &OAuthError{
		Op:           op,
		Status:       status,
		Code:         a.Code,
		OAuthCode:    oauthErr,
		InvalidGrant: oauthErr == "invalid_grant" || invalidGrantCodes[a.Code],
		InvalidScope: oauthErr == "invalid_scope",
		Msg:          formatOAuthDiagnostic(oauthErr, a.Code, status),
	}
	if status/100 == 2 && a.Code == 0 && oauthErr == "" && strings.TrimSpace(a.AccessToken) == "" {
		oe.Msg = "missing access_token in response"
	}
	return oe
}

func allowlistedOAuthError(code string) string {
	switch code {
	case "invalid_grant", "invalid_scope", "invalid_client", "invalid_request",
		"unsupported_grant_type", "unauthorized_client", "access_denied", "expired_token":
		return code
	default:
		return ""
	}
}

func formatOAuthDiagnostic(oauthErr string, platformCode, status int) string {
	slug := allowlistedOAuthError(oauthErr)
	switch {
	case slug != "" && platformCode != 0:
		return fmt.Sprintf("%s (code %d)", slug, platformCode)
	case slug != "":
		return slug
	case platformCode != 0:
		return fmt.Sprintf("HTTP %d, code %d", status, platformCode)
	default:
		return fmt.Sprintf("HTTP %d", status)
	}
}

func buildDeviceVerificationPage(complete, base, userCode string) string {
	if p := strings.TrimSpace(complete); p != "" {
		if validDeviceHTTPURL(p) {
			return p
		}
		return ""
	}
	base = strings.TrimSpace(base)
	if base == "" || userCode == "" || !validDeviceHTTPURL(base) {
		return ""
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return ""
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	q := parsed.Query()
	q.Set("user_code", userCode)
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

func validDeviceHTTPURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return false
	}
	return strings.EqualFold(parsed.Scheme, "https") || strings.EqualFold(parsed.Scheme, "http")
}
