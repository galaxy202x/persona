// Command deploy-health-check is a reference deployment_verifiers extension that verifies live
// deployments by reading a configured HTTPS health/version JSON endpoint.
//
// Probes never follow HTTP redirects: a 3xx response fails the check instead of
// moving the request to another host, a plain-HTTP URL or an internal address.
//
//persona:layer application
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	extensionID           = "deploy-health-check"
	contributionID        = "http-health"
	maxResponseBytes      = 64 << 10
	maxEnvBytes           = 64
	maxRepoBytes          = 512
	maxVersionRunes       = 128
	reservedLocalHubEnv   = "local_hub"
	defaultRequestTimeout = 8 * time.Second
)

// target maps a repository+environment to an HTTPS health endpoint returning JSON {"commit": "...", "version": "..."}.
type target struct {
	EndpointURL string `json:"endpoint_url"`
	TargetURL   string `json:"target_url,omitempty"`
}

type targetID struct {
	env  string
	repo string
}

// config configures the reference verifier's single endpoint target (matching manifest.json configuration).
type config struct {
	Environment string `json:"environment"`
	Repository  string `json:"repository"`
	EndpointURL string `json:"endpoint_url"`
	TargetURL   string `json:"target_url"`
}

type healthPayload struct {
	Commit  string `json:"commit"`
	Version string `json:"version"`
}

// Verifier performs read-only HTTP health checks against configured targets.
type Verifier struct {
	mu              sync.RWMutex
	targets         map[targetID]target
	client          *http.Client
	usesSafeDial    bool
	fallbackTimeout time.Duration
	now             func() time.Time
	lookupIP        func(ctx context.Context, host string) ([]netip.Addr, error)
	dialRaw         func(ctx context.Context, network, addr string) (net.Conn, error)
	proxyFunc       func(*http.Request) (*url.URL, error)
}

func normalizeEnv(raw string) (string, bool) {
	if !utf8.ValidString(raw) || containsControl(raw) {
		return "", false
	}
	env := strings.ToLower(strings.Trim(raw, " "))
	if len(env) == 0 || len(env) > maxEnvBytes || env == reservedLocalHubEnv {
		return "", false
	}
	if env[0] < 'a' || env[0] > 'z' {
		return "", false
	}
	for i := 1; i < len(env); i++ {
		c := env[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return "", false
		}
	}
	return env, true
}

func normalizeRepo(raw string) (string, bool) {
	if !utf8.ValidString(raw) || containsControl(raw) {
		return "", false
	}
	trimmed := strings.Trim(raw, " ")
	if len(trimmed) < 3 || len(trimmed) > maxRepoBytes {
		return "", false
	}
	host, rest, ok := strings.Cut(trimmed, "/")
	if !ok || host == "" || rest == "" {
		return "", false
	}
	if containsAnySpace(host) || strings.ContainsAny(host, "\\@?#") {
		return "", false
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." || containsAnySpace(seg) || strings.ContainsAny(seg, "\\?#") {
			return "", false
		}
	}
	return strings.ToLower(host) + "/" + rest, true
}

func parseTargetKey(raw string) (targetID, bool) {
	envRaw, repoRaw, ok := strings.Cut(raw, ":")
	if !ok {
		return targetID{}, false
	}
	env, envOK := normalizeEnv(envRaw)
	repo, repoOK := normalizeRepo(repoRaw)
	if !envOK || !repoOK {
		return targetID{}, false
	}
	return targetID{env: env, repo: repo}, true
}

func normalizeTarget(t target) target {
	return target{
		EndpointURL: strings.Trim(t.EndpointURL, " "),
		TargetURL:   normalizeTargetURL(t.TargetURL),
	}
}

func isFullCommitSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func sanitizeRunningVersion(raw string) (string, bool) {
	if !utf8.ValidString(raw) || containsControl(raw) {
		return "", false
	}
	v := strings.TrimSpace(raw)
	if v == "" || utf8.RuneCountInString(v) > maxVersionRunes {
		return "", false
	}
	return v, true
}

func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// rejectRedirect tells net/http to hand the 3xx response back to the caller
// instead of following it. Health probes must stay on the registered endpoint:
// following a redirect could move the probe to another host, a plain-HTTP URL
// or an internal address and bypass the HTTPS/target-host constraints.
func rejectRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func (v *Verifier) newDefaultClient() *http.Client {
	return &http.Client{
		Timeout:       defaultRequestTimeout,
		Transport:     newDefaultTransport(v.safeDialContext, v.proxyFor),
		CheckRedirect: rejectRedirect,
	}
}

// NewVerifier creates a Verifier with optional initial targets and HTTP client.
func NewVerifier(targets map[string]target, client *http.Client) *Verifier {
	v := &Verifier{
		targets:         make(map[targetID]target, len(targets)),
		fallbackTimeout: defaultRequestTimeout,
		now:             time.Now,
	}
	if client == nil {
		v.client = v.newDefaultClient()
		v.usesSafeDial = true
	} else if client.CheckRedirect == nil {
		// Copy the caller's client rather than mutating it, and only install
		// the safe policy when the caller has not configured one of its own.
		hardened := *client
		hardened.CheckRedirect = rejectRedirect
		v.client = &hardened
	} else {
		v.client = client
	}

	keys := make([]string, 0, len(targets))
	for k := range targets {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	// First apply non-canonical keys in sorted order, then exact canonical keys so
	// canonical entries deterministically take precedence over padded/mixed-case duplicates.
	var canonicalKeys []string
	for _, k := range keys {
		id, ok := parseTargetKey(k)
		if !ok {
			continue
		}
		if k == id.env+":"+id.repo {
			canonicalKeys = append(canonicalKeys, k)
			continue
		}
		v.targets[id] = normalizeTarget(targets[k])
	}
	for _, k := range canonicalKeys {
		id, _ := parseTargetKey(k)
		v.targets[id] = normalizeTarget(targets[k])
	}
	return v
}

func (v *Verifier) nowTime() time.Time {
	if v.now != nil {
		return v.now()
	}
	return time.Now()
}

func (v *Verifier) requestFallbackTimeout() time.Duration {
	if v.fallbackTimeout > 0 {
		return v.fallbackTimeout
	}
	return defaultRequestTimeout
}

func (v *Verifier) httpClient() (*http.Client, bool) {
	v.mu.RLock()
	c := v.client
	safe := v.usesSafeDial
	v.mu.RUnlock()
	if c != nil {
		return c, safe
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.client == nil {
		v.client = v.newDefaultClient()
		v.usesSafeDial = true
	}
	return v.client, v.usesSafeDial
}

func (v *Verifier) proxyFor(req *http.Request) (*url.URL, error) {
	if v.proxyFunc != nil {
		return v.proxyFunc(req)
	}
	return http.ProxyFromEnvironment(req)
}

func contextFailureError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "health endpoint timed out"}
	}
	return &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "health check canceled"}
}

// Check answers deploy.check by fetching the configured health JSON endpoint for (environment, repository).
func (v *Verifier) Check(ctx context.Context, p wire.DeployCheckParams) (wire.DeployCheckResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return wire.DeployCheckResult{}, contextFailureError(ctx)
	}
	if contrib := strings.Trim(string(p.Contribution), " "); contrib != "" && contrib != contributionID {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.ErrorCodeNoContribution, Message: "unknown deployment verifier contribution"}
	}
	env, envOK := normalizeEnv(p.Environment)
	if !envOK {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid or reserved deployment environment"}
	}
	repo, repoOK := normalizeRepo(p.Repository)
	if !repoOK {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid repository"}
	}

	v.mu.RLock()
	tgt, ok := v.targets[targetID{env: env, repo: repo}]
	v.mu.RUnlock()
	if !ok || tgt.EndpointURL == "" {
		return wire.DeployCheckResult{
			State:     wire.DeployStateUnverified,
			CheckedAt: v.nowTime().UTC(),
			Detail:    "no health endpoint configured for repository",
		}, nil
	}

	endpoint, err := validateEndpointURL(tgt.EndpointURL)
	if err != nil {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: err.Error()}
	}

	client, usesSafeDial := v.httpClient()
	reqCtx := ctx
	var cancel context.CancelFunc
	if client.Timeout <= 0 {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			reqCtx, cancel = context.WithTimeout(ctx, v.requestFallbackTimeout())
			defer cancel()
		}
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint.url.String(), nil)
	if err != nil {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid endpoint url"}
	}
	if usesSafeDial {
		proxyURL, proxyErr := v.proxyFor(req)
		if proxyErr != nil {
			return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid proxy configuration"}
		}
		policy := dialTargetPolicy{
			viaProxy:            proxyURL != nil,
			proxyHostPort:       canonicalProxyAddr(proxyURL),
			allowDirectLoopback: endpoint.allowDirectLoopback,
		}
		req = req.WithContext(context.WithValue(reqCtx, dialContextKey{}, policy))
	}

	resp, err := client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		switch {
		case errors.Is(err, errEndpointHostBlocked):
			return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: errEndpointHostBlocked.Error()}
		case errors.Is(ctx.Err(), context.Canceled):
			return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "health check canceled"}
		case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) || isTimeoutError(err):
			return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "health endpoint timed out"}
		default:
			return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "health endpoint unreachable"}
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeNotSignedIn, Message: fmt.Sprintf("endpoint returned %d", resp.StatusCode)}
	}
	if resp.StatusCode != http.StatusOK {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: fmt.Sprintf("endpoint returned %d", resp.StatusCode)}
	}
	body, err := ext.ReadBounded(resp.Body, maxResponseBytes)
	if err != nil {
		switch {
		case errors.Is(err, ext.ErrResponseTooLarge):
			return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "health response body too large"}
		case errors.Is(ctx.Err(), context.Canceled):
			return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "health check canceled"}
		case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) || isTimeoutError(err):
			return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "health endpoint timed out"}
		default:
			return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "read health body failed"}
		}
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid health json"}
	}
	var payload healthPayload
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid health json"}
	}

	rawCommit := strings.ToLower(strings.TrimSpace(payload.Commit))
	runningCommit := ""
	if isFullCommitSHA(rawCommit) {
		runningCommit = rawCommit
	}
	rawVersion := strings.TrimSpace(payload.Version)
	runningVersion, validVersion := sanitizeRunningVersion(payload.Version)
	targetURL := normalizeTargetURL(tgt.TargetURL)

	if rawCommit == "" && rawVersion == "" {
		return wire.DeployCheckResult{
			State:     wire.DeployStateUnknown,
			CheckedAt: v.nowTime().UTC(),
			Detail:    "health payload reported neither commit nor version",
			TargetURL: targetURL,
		}, nil
	}
	if runningCommit == "" && !validVersion {
		detail := "health payload version is invalid"
		if rawCommit != "" {
			detail = "health payload commit is not a full 40-character sha; exclusion not proven"
		}
		return wire.DeployCheckResult{
			State:     wire.DeployStateUnknown,
			CheckedAt: v.nowTime().UTC(),
			Detail:    detail,
			TargetURL: targetURL,
		}, nil
	}

	state := wire.DeployStateUnknown
	detail := "running commit does not match target commit; exclusion not proven"
	targetCommit := strings.ToLower(strings.TrimSpace(p.Commit))
	switch {
	case runningCommit != "" && isFullCommitSHA(targetCommit) && runningCommit == targetCommit:
		state = wire.DeployStateIn
		detail = "running commit matches target commit"
	case !isFullCommitSHA(targetCommit):
		detail = "target commit is not a full 40-character sha"
	case runningCommit == "" && rawCommit != "":
		detail = "health payload commit is not a full 40-character sha; exclusion not proven"
	case runningCommit == "":
		detail = "health payload omitted commit; exclusion not proven"
	}
	return wire.DeployCheckResult{
		State:          state,
		RunningCommit:  runningCommit,
		RunningVersion: runningVersion,
		CheckedAt:      v.nowTime().UTC(),
		Detail:         detail,
		TargetURL:      targetURL,
	}, nil
}

// Program wires the deploy.check handler under ext.DeployNamespace.
func Program(v *Verifier) ext.Program {
	if v == nil {
		v = NewVerifier(nil, nil)
	}
	return ext.Program{
		ID:       extensionID,
		Version:  version,
		Manifest: manifest,
		Init: func(_ context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
			if init != nil {
				var cfg config
				if err := init.Config(&cfg); err != nil {
					return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid configuration"}
				}
				envRaw := strings.Trim(cfg.Environment, " ")
				repoRaw := strings.Trim(cfg.Repository, " ")
				endpointRaw := strings.Trim(cfg.EndpointURL, " ")
				if envRaw != "" && repoRaw != "" && endpointRaw != "" {
					env, envOK := normalizeEnv(cfg.Environment)
					if !envOK {
						return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid or reserved deployment environment"}
					}
					repo, repoOK := normalizeRepo(cfg.Repository)
					if !repoOK {
						return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid repository"}
					}
					validated, err := validateEndpointURL(cfg.EndpointURL)
					if err != nil {
						return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: err.Error()}
					}
					v.mu.Lock()
					if v.targets == nil {
						v.targets = make(map[targetID]target)
					}
					v.targets[targetID{env: env, repo: repo}] = target{
						EndpointURL: validated.url.String(),
						TargetURL:   normalizeTargetURL(cfg.TargetURL),
					}
					v.mu.Unlock()
				}
			}
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			ext.DeployNamespace: ext.Methods{
				"check": ext.Method(v.Check),
			}.For(contributionID),
		},
	}
}

// Serve runs the stdio extension loop until EOF.
func Serve(ctx context.Context, in io.Reader, out io.Writer, v *Verifier) error {
	if err := ext.Serve(ctx, in, out, Program(v)); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
