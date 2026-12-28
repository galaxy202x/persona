package larkext

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
)

// The app's tokens (docs/extensions/lark-token-providers.md). The extension holds the app secret and trades it at the
// platform when the host asks. The host alone stores refresh tokens and decides when to refresh: one is here only for
// the call that trades it. What stays is the access token of each answer, for this extension's own reads.

const (
	tokensNamespace    = "lark_tokens"
	tokensContribution = "app"
	appSecretName      = "app_secret"
	// userTokensKey is the managed secret (sealed by the host) that keeps the access tokens over a restart.
	userTokensKey = "user_tokens"
	platformLimit = 12 * time.Second // the host waits 15
	identifyLimit = time.Minute
)

// errNoUserToken: the host has not refreshed this account since the extension last had its token.
var errNoUserToken = errors.New("no access token for this account until the host refreshes it")

// accessToken is a user's short-lived token. It has no field for a refresh token on purpose.
type accessToken struct {
	Token   string    `json:"token"`
	Expires time.Time `json:"expires"`
}

type issuedToken struct {
	accessToken
	domain string
}

type tokenSource struct {
	http *http.Client
	now  func() time.Time

	// Set once by start, before the host can call.
	run           context.Context
	hub           *ext.Hub
	appID, secret string

	settling     sync.Mutex // one settle at a time; held over its requests
	mu           sync.Mutex
	loaded       bool
	issued       []issuedToken          // handed out, account not known yet
	accounts     map[string]accessToken // by accountKey
	persistGen   uint64                 // bumped on every mutation to accounts
	persistedGen uint64                 // highest persistGen durably saved via Secrets().Put
}

func newTokenSource() *tokenSource {
	return &tokenSource{now: time.Now, accounts: map[string]accessToken{}, http: &http.Client{
		// A redirect would send the app secret on to wherever it points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (s *tokenSource) start(ctx context.Context, init *ext.Init, hub *ext.Hub) error {
	var config struct {
		AppID string `json:"app_id"`
	}
	if err := init.Config(&config); err != nil {
		return err
	}
	s.run, s.hub, s.appID, s.secret = ctx, hub, strings.TrimSpace(config.AppID), init.Secrets[appSecretName]
	return nil
}

func (s *tokenSource) handler() ext.Handler {
	return ext.Methods{
		"tenant":   ext.Method(s.tenant),
		"user":     ext.Method(s.user),
		"endpoint": ext.Method(s.endpoint),
	}.For(tokensContribution)
}

// client is the platform's client for the app the host names, which has to be the one whose secret is here.
func (s *tokenSource) client(appID wire.LarkAppID, domain string) (*larkauth.Client, error) {
	switch {
	case s.appID == "" || s.secret == "":
		return nil, &ext.Error{Code: "unavailable", Message: "the App ID or App Secret is not set in this extension"}
	case string(appID) != s.appID:
		return nil, &ext.Error{Code: "refused", Message: "this extension holds the secret of another app"}
	}
	return s.platform(domain), nil
}

func (s *tokenSource) platform(domain string) *larkauth.Client {
	return larkauth.NewClient(s.http, s.now, larkauth.App{AppID: larkauth.AppID(s.appID), AppSecret: s.secret,
		Open: strings.TrimRight(domain, "/")}, nil)
}

func (s *tokenSource) tenant(ctx context.Context, p wire.LarkTenantTokenParams) (wire.LarkTenantTokenResult, error) {
	c, err := s.client(p.AppID, p.Domain)
	if err != nil {
		return wire.LarkTenantTokenResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, platformLimit)
	defer cancel()
	token, expiresIn, err := c.TenantToken(ctx)
	return wire.LarkTenantTokenResult{AccessToken: token, ExpiresIn: int(expiresIn)}, tokenFailure(err)
}

func (s *tokenSource) endpoint(ctx context.Context, p wire.LarkEndpointParams) (wire.LarkEndpointResult, error) {
	c, err := s.client(p.AppID, p.Domain)
	if err != nil {
		return wire.LarkEndpointResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, platformLimit)
	defer cancel()
	e, err := c.Endpoint(ctx)
	if err != nil {
		return wire.LarkEndpointResult{}, tokenFailure(err)
	}
	return wire.LarkEndpointResult{URL: e.URL, ClientConfig: &wire.LarkEndpointClientConfig{
		ReconnectCount: e.ClientConfig.ReconnectCount, ReconnectInterval: e.ClientConfig.ReconnectInterval,
		ReconnectNonce: e.ClientConfig.ReconnectNonce, PingInterval: e.ClientConfig.PingInterval}}, nil
}

// user trades the host's code or refresh token. The new pair goes back at once: the old refresh token no longer works,
// so nothing that can fail comes between the platform's answer and the host's.
func (s *tokenSource) user(ctx context.Context, p wire.LarkUserTokenParams) (wire.LarkUserTokenResult, error) {
	c, err := s.client(p.AppID, p.Domain)
	if err != nil {
		return wire.LarkUserTokenResult{}, err
	}
	grant := larkauth.Grant{Code: p.Code, RedirectURI: p.RedirectUri, CodeVerifier: p.CodeVerifier, RefreshToken: p.RefreshToken}
	switch p.GrantType {
	case wire.LarkUserGrantTypeAuthorizationCode:
		grant.GrantType = larkauth.GrantAuthorizationCode
	case wire.LarkUserGrantTypeRefreshToken:
		grant.GrantType = larkauth.GrantRefreshToken
	default:
		return wire.LarkUserTokenResult{}, &ext.Error{Code: "refused", Message: "unknown grant type"}
	}
	ctx, cancel := context.WithTimeout(ctx, platformLimit)
	defer cancel()
	cred, err := c.Issue(ctx, grant)
	if err != nil {
		return wire.LarkUserTokenResult{}, tokenFailure(err)
	}
	s.mu.Lock()
	s.issued = append(s.issued, issuedToken{domain: p.Domain,
		accessToken: accessToken{Token: cred.AccessToken, Expires: s.now().Add(time.Duration(cred.ExpiresIn) * time.Second)}})
	s.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(s.run, identifyLimit)
		defer cancel()
		if err := s.settle(ctx); err != nil && ctx.Err() == nil {
			log.Printf("lark tokens: %v", err)
		}
	}()
	return wire.LarkUserTokenResult{AccessToken: cred.AccessToken, ExpiresIn: int(cred.ExpiresIn), RefreshToken: cred.RefreshToken,
		RefreshTokenExpiresIn: int(cred.RefreshExpiresIn), Scope: cred.Scope}, nil
}

// UserToken is the access token of an account, by accountKey. It never asks for a new one: only the host refreshes.
func (s *tokenSource) UserToken(ctx context.Context, account string) (string, error) {
	err := s.settle(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.accounts[account]; t.Expires.After(s.now()) {
		return t.Token, nil
	}
	return "", errors.Join(errNoUserToken, err)
}

// Refused drops an access token the platform took no more before its end. nil: the host has brought another since.
func (s *tokenSource) Refused(account, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.accounts[account]
	if t.Token == token {
		delete(s.accounts, account)
		s.persistGen++
	} else if t.Expires.After(s.now()) {
		return nil
	}
	return &syncread.Error{Kind: syncread.ErrKindTransient, Op: "token", Msg: errNoUserToken.Error()}
}

// settle files the tokens handed out since the last time under their accounts, which the host's call does not name, and
// keeps the result sealed for the next start. A token whose account cannot be read now stays for the next time, and any
// unpersisted account mutations (after a failed Put or a Refused deletion) are retried on the next settle.
func (s *tokenSource) settle(ctx context.Context) error {
	s.settling.Lock()
	defer s.settling.Unlock()
	if err := s.load(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	issued := s.issued
	s.issued = nil
	needPersist := s.persistGen != s.persistedGen
	s.mu.Unlock()
	if len(issued) == 0 && !needPersist {
		return nil
	}
	var failed error
	var left []issuedToken
	for _, t := range issued {
		if !t.Expires.After(s.now()) {
			continue
		}
		who, err := s.platform(t.domain).Identify(ctx, t.Token)
		var refused *larkauth.Error
		switch {
		case err == nil:
			key := accountKey(t.domain, who.TenantKey, string(who.OpenID))
			s.mu.Lock()
			if s.accounts == nil {
				s.accounts = map[string]accessToken{}
			}
			if t.Expires.After(s.accounts[key].Expires) {
				s.accounts[key] = t.accessToken
				s.persistGen++
			}
			s.mu.Unlock()
		case errors.As(err, &refused) && refused.Kind == larkauth.ErrKindAuth:
			failed = errors.Join(failed, err) // the platform no longer takes it
		default:
			failed, left = errors.Join(failed, err), append(left, t)
		}
	}
	s.mu.Lock()
	s.issued = append(left, s.issued...)
	for key, t := range s.accounts {
		if !t.Expires.After(s.now()) {
			delete(s.accounts, key)
			s.persistGen++
		}
	}
	snapGen := s.persistGen
	shouldPut := snapGen != s.persistedGen && s.hub != nil
	var raw []byte
	var err error
	if shouldPut {
		raw, err = json.Marshal(s.accounts)
	}
	s.mu.Unlock()
	if shouldPut && err == nil {
		if _, err = s.hub.Secrets().Put(ctx, userTokensKey, string(raw)); err == nil {
			s.mu.Lock()
			if s.persistedGen < snapGen {
				s.persistedGen = snapGen
			}
			s.mu.Unlock()
		}
	}
	return errors.Join(failed, err)
}

// load reads what an earlier run kept (settling held).
func (s *tokenSource) load(ctx context.Context) error {
	if s.loaded {
		return nil
	}
	kept, err := s.hub.Secrets().Get(ctx, userTokensKey)
	if err != nil {
		return err
	}
	accounts := map[string]accessToken{}
	if kept.Exists {
		if err := json.Unmarshal([]byte(kept.Value), &accounts); err != nil {
			return err
		}
	}
	if accounts == nil {
		accounts = map[string]accessToken{}
	}
	s.mu.Lock()
	s.accounts = accounts
	s.mu.Unlock()
	s.loaded = true
	return nil
}

// accountKey names an account as the host's bindings do: its cloud, tenant and open id.
func accountKey(domain, tenant, openID string) string {
	cloud := "feishu"
	if strings.TrimRight(domain, "/") == "https://open.larksuite.com" {
		cloud = "lark"
	}
	return cloud + ":" + tenant + ":" + openID
}

// tokenFailure is err with the code the host acts on. Its words come from larkauth, which leaves tokens and the
// platform's own text out.
func tokenFailure(err error) error {
	if err == nil {
		return nil
	}
	out := &ext.Error{Code: "unavailable", Message: err.Error()}
	var e *larkauth.Error
	if !errors.As(err, &e) {
		return out
	}
	switch e.Kind {
	case larkauth.ErrKindTransient:
	case larkauth.ErrKindInvalidGrant:
		out.Code = "invalid_grant"
	case larkauth.ErrKindRateLimited:
		out.Code = "rate_limited"
		out.Data, _ = json.Marshal(map[string]int{"retry_after": int(e.RetryAfter.Seconds())})
	default:
		out.Code = "refused"
	}
	return out
}
