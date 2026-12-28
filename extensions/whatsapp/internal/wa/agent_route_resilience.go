package wa

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	maxAgentRouteFallbacks           = 8
	maxAgentRouteFallbackLen         = 512
	maxAgentRouteFallbacksBytes      = 2048
	maxAgentRouteRetryAttempts       = 5
	minAgentRouteRetryMs             = 100
	maxAgentRouteRetryBaseMs         = 30000
	maxAgentRouteRetryMaxMs          = 60000
	defaultAgentRouteRetryBaseMs     = 1000
	defaultAgentRouteRetryMaxMs      = 5000
	maxAgentRouteCooldownSeconds     = 86400
	defaultAgentRouteCooldownSeconds = 600
	maxTransientRouteCooldown        = 60 * time.Second
)

type agentRouteCandidate struct {
	Target         string // conversation | session
	Launcher       string
	Model          string
	Effort         string
	Host           string
	Machine        string
	Dir            string
	PermissionMode string
}

type agentRouteRetry struct {
	MaxAttempts     int
	BaseMs          int
	MaxMs           int
	CooldownSeconds int
}

type routeCooldownEntry struct {
	until  time.Time
	reason string
}

type resolvedRouteCandidate struct {
	index          int
	target         string
	launcher       string
	model          string
	effort         string
	host           string
	machine        string
	dir            string
	permissionMode string
	key            string
}

type sessionStartOriginState struct {
	creationAttempted     bool
	continuationAmbiguous bool
	resolvedMachine       string
	replaced              bool
	stripOrigin           bool
	compatOpID            string
}

// hubReadOnlyError marks an error returned by a pure read-only Hub GET (such as GET /api/v1/assistant)
// before any mutating POST has occurred, so failover knows no write was delivered.
type hubReadOnlyError struct {
	err error
}

func (e *hubReadOnlyError) Error() string { return e.err.Error() }
func (e *hubReadOnlyError) Unwrap() error { return e.err }

func isReadOnlyHubError(err error) bool {
	var re *hubReadOnlyError
	return errors.As(err, &re)
}

// isAmbiguousDeliveryError reports whether err leaves request delivery uncertain (everything in
// isAmbiguousContinuationTransportError plus unmarked HTTP 500). Callers may retry the SAME
// candidate with identical idempotency keys, but must NOT open a replacement session or fail over
// to a different candidate with fresh IDs.
func isAmbiguousDeliveryError(err error) bool {
	if err == nil || isReadOnlyHubError(err) {
		return false
	}
	if isAmbiguousContinuationTransportError(err) {
		return true
	}
	var he *hubError
	if errors.As(err, &he) {
		if strings.EqualFold(strings.TrimSpace(he.delivered), "none") {
			return false
		}
		return he.status == http.StatusInternalServerError
	}
	return false
}

// isConfirmedUndeliveredForFailover reports whether a retryable error affirmatively proves the Hub
// did not accept/deliver the candidate's request (connection refused, explicit delivered:"none", or
// pre-processing 425/429 rejection), making failover to a different candidate safe once retries finish.
func isConfirmedUndeliveredForFailover(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if isReadOnlyHubError(err) {
		return true
	}
	if isAmbiguousDeliveryError(err) {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var he *hubError
	if errors.As(err, &he) {
		if strings.EqualFold(strings.TrimSpace(he.delivered), "none") {
			return true
		}
		return he.status == http.StatusTooEarly || he.status == http.StatusTooManyRequests
	}
	return false
}

var (
	routeLabelTokenRe          = regexp.MustCompile(`^[\p{L}\p{N}._+:-]+(?:/[\p{L}\p{N}._+:-]+)?$`)
	originFieldRejectPrefix    = regexp.MustCompile(`(?i)\b(?:unknown|unexpected|unsupported)\s+field(?:\s+name)?(?:\s*:\s*|\s+)`)
	routeHardUnavailableTextRe = regexp.MustCompile(`(?i)\byou(?:'|’)ve hit your [^·\n.]{0,40}\blimit\b|usage limit reached|usage_limit_exceeded|usageLimitExceeded|\b(?:individual|third-party) quota reached\b|quota exceeded|insufficient_quota|user location is not supported`)
	routeRetryableTextRe       = regexp.MustCompile(`(?i)currently overloaded|\boverloaded\b|rate limit|too many requests|try again later|temporarily unavailable`)
)

func cleanRouteLabelToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || utf8.RuneCountInString(s) > 96 || strings.Contains(s, "..") || !routeLabelTokenRe.MatchString(s) {
		return ""
	}
	if strings.EqualFold(s, "persona") {
		return ""
	}
	return s
}

func formatRouteCandidateLabel(target, launcher, model, effort string) string {
	l := cleanRouteLabelToken(launcher)
	m := cleanRouteLabelToken(model)
	e := cleanRouteLabelToken(effort)
	var base string
	switch {
	case l != "" && m != "":
		base = l + " · " + m
	case l != "":
		base = l
	case m != "":
		base = m
	default:
		return cleanRouteLabelToken(target)
	}
	if e != "" {
		return base + " (" + e + ")"
	}
	return base
}

func (c resolvedRouteCandidate) label() string {
	return formatRouteCandidateLabel(c.target, c.launcher, c.model, c.effort)
}

func startedCandidateLabel(s agentStarted, c resolvedRouteCandidate) string {
	launcher := firstNonEmpty(strings.TrimSpace(s.launcher), strings.TrimSpace(c.launcher))
	model := firstNonEmpty(strings.TrimSpace(s.model), strings.TrimSpace(c.model))
	effort := firstNonEmpty(strings.TrimSpace(s.effort), strings.TrimSpace(c.effort))
	return formatRouteCandidateLabel(c.target, launcher, model, effort)
}

func canonicalCandidateKey(target, launcher, model, effort, host, machine, dir string) string {
	return strings.Join([]string{
		strings.ToLower(target),
		strings.ToLower(launcher),
		strings.ToLower(model),
		strings.ToLower(effort),
		strings.ToLower(host),
		strings.ToLower(machine),
		dir,
	}, "|")
}

func buildRouteCandidates(route *agentPrefixRoute, defaultLauncher, defaultMachine, defaultDir, defaultMode string) []resolvedRouteCandidate {
	pickOr := func(v, def string) string {
		if v != "" {
			return v
		}
		return def
	}
	primaryTarget := route.Target
	primaryLauncher := strings.TrimSpace(route.Launcher)
	if primaryTarget != agentRouteTargetMain {
		primaryLauncher = pickOr(route.Launcher, defaultLauncher)
	}
	primaryMachine := pickOr(route.Machine, defaultMachine)
	primaryDir, primaryHost := "", ""
	if primaryTarget == agentRouteTargetSession {
		primaryDir = pickOr(route.Dir, defaultDir)
		primaryHost = route.Host
	}
	primary := resolvedRouteCandidate{
		index:          0,
		target:         primaryTarget,
		launcher:       primaryLauncher,
		model:          route.Model,
		effort:         route.Effort,
		host:           primaryHost,
		machine:        primaryMachine,
		dir:            primaryDir,
		permissionMode: pickOr(route.PermissionMode, defaultMode),
	}
	primary.key = canonicalCandidateKey(primary.target, primary.launcher, primary.model, primary.effort, primary.host, primary.machine, primary.dir)

	out := make([]resolvedRouteCandidate, 0, 1+len(route.Fallbacks))
	out = append(out, primary)
	seen := map[string]bool{primary.key: true}
	for i, fb := range route.Fallbacks {
		t := fb.Target
		if t == "" {
			t = agentRouteTargetConversation
		}
		c := resolvedRouteCandidate{
			index:          i + 1,
			target:         t,
			launcher:       pickOr(fb.Launcher, defaultLauncher),
			model:          fb.Model,
			effort:         fb.Effort,
			machine:        pickOr(fb.Machine, defaultMachine),
			permissionMode: pickOr(fb.PermissionMode, defaultMode),
		}
		if t == agentRouteTargetSession {
			c.host = fb.Host
			c.dir = pickOr(fb.Dir, defaultDir)
		}
		c.key = canonicalCandidateKey(c.target, c.launcher, c.model, c.effort, c.host, c.machine, c.dir)
		if seen[c.key] {
			continue
		}
		seen[c.key] = true
		out = append(out, c)
	}
	return out
}

func isHardCandidateUnavailable(err error) bool {
	if err == nil || errorAlreadyDelivered(err) || isAmbiguousDeliveryError(err) {
		return false
	}
	he := hubErrorOf(err)
	if he == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(he.code)) {
	case "launcher_missing",
		"launcher_out_of_scope",
		"launcher_own_service",
		"launcher_other_kind",
		"launcher_disabled",
		"launcher_unavailable",
		"launcher_signed_out",
		"launcher_incompatible",
		"launcher_kind_missing",
		"claude_missing",
		"not_logged_in",
		"claude_not_logged_in",
		"codex_not_logged_in",
		"codex_invalid_config_model",
		"model_not_offered",
		"model_unavailable",
		"agy_companion_offline",
		"agy_pool_full",
		"agy_upgrading",
		"agy_cold_start_timeout",
		"agy_start_timeout",
		"agy_incompatible",
		"api_protocol":
		return true
	}
	return routeHardUnavailableTextRe.MatchString(he.text) || routeHardUnavailableTextRe.MatchString(he.reason)
}

func isRetryableRouteStartError(err error, allowAmbiguousTransport bool) bool {
	if err == nil || errors.Is(err, context.Canceled) || errorAlreadyDelivered(err) || isHardCandidateUnavailable(err) {
		return false
	}
	if he := hubErrorOf(err); he != nil {
		if he.retryable != nil {
			return *he.retryable
		}
		deliveredNone := strings.EqualFold(strings.TrimSpace(he.delivered), "none")
		switch he.status {
		case http.StatusTooEarly, http.StatusTooManyRequests:
			return true
		case http.StatusRequestTimeout,
			http.StatusInternalServerError,
			http.StatusBadGateway,
			http.StatusServiceUnavailable,
			http.StatusGatewayTimeout:
			return deliveredNone || allowAmbiguousTransport
		}
		return (deliveredNone || allowAmbiguousTransport) && routeRetryableTextRe.MatchString(he.text)
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	if !allowAmbiguousTransport {
		return false
	}
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func shouldAbortRouteContinuation(err error) bool {
	if err == nil {
		return false
	}
	if errorAlreadyDelivered(err) || isAmbiguousDeliveryError(err) {
		return true
	}
	if conversationGone(err) {
		return false
	}
	return modelOrLauncherRefused(err) || isHardCandidateUnavailable(err) || isRetryableRouteStartError(err, true)
}

func sessionOriginRef(routePrefix string) string {
	p := strings.TrimSpace(routePrefix)
	if p == "" {
		return hubSessionOriginExtID
	}
	ref := hubSessionOriginExtID + ":" + p
	if len(ref) > maxHubSessionOriginRefLen {
		return hubSessionOriginExtID
	}
	return ref
}

func sessionStartRejectedOriginFields(err error) bool {
	if errorAlreadyDelivered(err) {
		return false
	}
	he := hubErrorOf(err)
	if he == nil || he.status != http.StatusBadRequest {
		return false
	}
	for _, msg := range []string{he.text, he.reason} {
		for _, loc := range originFieldRejectPrefix.FindAllStringIndex(msg, -1) {
			rest := strings.TrimLeft(msg[loc[1]:], `"'`+"`")
			if strings.HasPrefix(strings.ToLower(rest), "origin_ref") || strings.HasPrefix(strings.ToLower(rest), "origin") {
				return true
			}
		}
	}
	return false
}

type hubAssistantInfo struct {
	MachineID     string `json:"machine_id"`
	Main          string `json:"main"`
	MainMachineID string `json:"main_machine_id"`
}

func (a *agentRunner) assistantInfo(ctx context.Context) (hubAssistantInfo, error) {
	var info hubAssistantInfo
	if err := a.hub.call(ctx, http.MethodGet, "/api/v1/assistant", nil, &info); err != nil {
		return hubAssistantInfo{}, &hubReadOnlyError{err: err}
	}
	return info, nil
}

func (a *agentRunner) isCandidateCooling(key string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.routeCooldowns == nil {
		return false
	}
	e, ok := a.routeCooldowns[key]
	if !ok {
		return false
	}
	if !now.Before(e.until) {
		delete(a.routeCooldowns, key)
		return false
	}
	return true
}

func (a *agentRunner) markCandidateCooldown(key string, d time.Duration, reason string, now time.Time) {
	if d <= 0 || key == "" {
		return
	}
	a.mu.Lock()
	if a.routeCooldowns == nil {
		a.routeCooldowns = map[string]routeCooldownEntry{}
	}
	a.routeCooldowns[key] = routeCooldownEntry{until: now.Add(d), reason: reason}
	a.mu.Unlock()
}

func (a *agentRunner) clearCandidateCooldown(key string) {
	a.mu.Lock()
	delete(a.routeCooldowns, key)
	a.mu.Unlock()
}

func routeRetryDelay(retry agentRouteRetry, attempt int, retryAfter time.Duration) time.Duration {
	base := retry.BaseMs
	if base <= 0 {
		base = defaultAgentRouteRetryBaseMs
	}
	capMs := retry.MaxMs
	if capMs <= 0 {
		capMs = max(defaultAgentRouteRetryMaxMs, base)
	}
	delay := time.Duration(base) * time.Millisecond
	for i := 1; i < attempt; i++ {
		delay *= 2
		if delay >= time.Duration(capMs)*time.Millisecond {
			delay = time.Duration(capMs) * time.Millisecond
			break
		}
	}
	if retryAfter > delay {
		delay = min(retryAfter, time.Duration(capMs)*time.Millisecond)
	}
	// Small deterministic-safe jitter (0..25% of delay).
	if jitter := delay / 4; jitter > 0 {
		delay += time.Duration(rand.Int64N(int64(jitter)))
	}
	return delay
}

func (a *agentRunner) sleepRetry(ctx context.Context, d time.Duration) error {
	if a.sleepFn != nil {
		return a.sleepFn(ctx, d)
	}
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (a *agentRunner) orderedRouteCandidates(candidates []resolvedRouteCandidate, now time.Time, resumedCandidateKey string) []resolvedRouteCandidate {
	if len(candidates) <= 1 {
		return candidates
	}
	var active, cooled []resolvedRouteCandidate
	for _, c := range candidates {
		if a.isCandidateCooling(c.key, now) {
			cooled = append(cooled, c)
		} else {
			active = append(active, c)
		}
	}
	// Preserve conversation continuity by trying the resumed session's active candidate first when not cooled down.
	if resumedCandidateKey != "" {
		for i, c := range active {
			if c.key == resumedCandidateKey && i > 0 {
				reordered := make([]resolvedRouteCandidate, 0, len(active))
				reordered = append(reordered, c)
				reordered = append(reordered, active[:i]...)
				reordered = append(reordered, active[i+1:]...)
				active = reordered
				break
			}
		}
	}
	return append(active, cooled...)
}

func (a *agentRunner) startRouteWithResilience(
	ctx context.Context,
	machineID, sessionID, resumedRouteTarget, resumedCandidateKey string,
	promptWithMode func(resumed, directSession bool) string,
	defaultLauncher string,
	route *agentPrefixRoute,
) (agentStarted, error) {
	cfg := a.cfg()
	candidates := buildRouteCandidates(route, defaultLauncher, cfg.AgentMachine, "", cfg.AgentPermissionMode)
	primary := candidates[0]
	hasFallbacks := len(candidates) > 1
	hasResilience := hasFallbacks || route.Retry.MaxAttempts > 0

	ordered := a.orderedRouteCandidates(candidates, a.now(), resumedCandidateKey)
	primaryLabel := primary.label()
	cooldown := time.Duration(route.Retry.CooldownSeconds) * time.Second

	var lastErr error
	for _, cand := range ordered {
		resMachine, resSession := "", ""
		candResumed := false
		if sessionID != "" && machineID != "" &&
			((cand.index == 0 && resumedCandidateKey == "") || cand.key == resumedCandidateKey) &&
			(resumedRouteTarget == "" || resumedRouteTarget == cand.target) {
			resMachine, resSession = machineID, sessionID
			candResumed = true
		}
		// Reuse one UUIDv4 X-Persona-Op-Id and client_msg_id across retries of the same candidate for idempotency.
		// Keep strict-Hub origin-stripping fallback state and sticky ambiguous-delivery state candidate-scoped.
		cid := newHubClientMsgID()
		opID := newHubOpID()
		originState := &sessionStartOriginState{}
		ambiguousSeen := false
		allowAmbiguous := opID != "" && cid != ""

		for attempt := 0; attempt <= route.Retry.MaxAttempts; attempt++ {
			direct := cand.target == agentRouteTargetSession || cand.target == agentRouteTargetMain
			promptFn := func(resumed bool) string { return promptWithMode(resumed, direct) }

			var s agentStarted
			var err error
			switch cand.target {
			case agentRouteTargetMain:
				s, err = a.startMainRouteWithOp(ctx, resMachine, resSession, promptFn, cand.launcher, cand.machine, cand.permissionMode, cid, opID, hasResilience)
			case agentRouteTargetSession:
				s, err = a.startSessionRouteWithOriginState(ctx, resMachine, resSession, promptFn, cand.launcher, cand.model, cand.effort, cand.host, cand.machine, cand.dir, cand.permissionMode, cid, opID, route.Prefix, originState)
			default:
				s, err = a.startConversationRouteWithState(ctx, resMachine, resSession, promptFn, cand.launcher, cand.model, cand.effort, cand.machine, cand.permissionMode, cid, opID, originState)
			}
			if err == nil {
				a.clearCandidateCooldown(cand.key)
				s.actualTarget = cand.target
				s.actualCandidateKey = cand.key
				if cand.index > 0 {
					if !candResumed || s.replaced {
						s.fallbackFrom = primaryLabel
						s.fallbackTo = startedCandidateLabel(s, cand)
					}
				} else if !candResumed || s.replaced {
					launcherSwapped := strings.TrimSpace(s.launcher) != "" && primary.launcher != "" && !strings.EqualFold(strings.TrimSpace(s.launcher), primary.launcher)
					modelSwapped := strings.TrimSpace(s.model) != "" && primary.model != "" && !strings.EqualFold(strings.TrimSpace(s.model), primary.model)
					if launcherSwapped || modelSwapped {
						from := primaryLabel
						to := startedCandidateLabel(s, cand)
						if from != "" && to != "" && from != to {
							s.fallbackFrom = from
							s.fallbackTo = to
						}
					}
				}
				return s, nil
			}
			lastErr = err
			if isAmbiguousDeliveryError(err) {
				ambiguousSeen = true
			}
			if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) || errorAlreadyDelivered(err) {
				return agentStarted{}, err
			}
			if isHardCandidateUnavailable(err) {
				if ambiguousSeen {
					if hasFallbacks {
						a.logf("whatsapp agent: route %s candidate %s unavailable after ambiguous attempt (%s); stopping without fallback", route.Prefix, cand.label(), safeHubMessage(err))
					}
					return agentStarted{}, err
				}
				if hasFallbacks && cooldown > 0 {
					a.markCandidateCooldown(cand.key, cooldown, safeHubMessage(err), a.now())
				}
				a.logf("whatsapp agent: route %s candidate %s unavailable (%s); trying next fallback", route.Prefix, cand.label(), safeHubMessage(err))
				break
			}
			if isRetryableRouteStartError(err, allowAmbiguous) {
				if attempt < route.Retry.MaxAttempts {
					var ra time.Duration
					if he := hubErrorOf(err); he != nil {
						ra = he.retryAfter
					}
					delay := routeRetryDelay(route.Retry, attempt+1, ra)
					a.logf("whatsapp agent: route %s candidate %s attempt %d failed (%s); retrying in %s", route.Prefix, cand.label(), attempt+1, safeHubMessage(err), delay)
					if serr := a.sleepRetry(ctx, delay); serr != nil {
						return agentStarted{}, err
					}
					continue
				}
				if ambiguousSeen || !isConfirmedUndeliveredForFailover(err) {
					if hasFallbacks {
						a.logf("whatsapp agent: route %s candidate %s retries exhausted with ambiguous delivery (%s); stopping without fallback", route.Prefix, cand.label(), safeHubMessage(err))
					}
					return agentStarted{}, err
				}
				if hasFallbacks && cooldown > 0 {
					tc := min(cooldown, maxTransientRouteCooldown)
					a.markCandidateCooldown(cand.key, tc, safeHubMessage(err), a.now())
				}
				if hasFallbacks {
					a.logf("whatsapp agent: route %s candidate %s retries exhausted (%s); trying next fallback", route.Prefix, cand.label(), safeHubMessage(err))
				}
				break
			}
			return agentStarted{}, err
		}
	}
	return agentStarted{}, lastErr
}

func (a *agentRunner) startMainRouteWithOp(ctx context.Context, machineID, sessionID string, prompt func(resumed bool) string, launcher, machine, mode, cidOverride, opID string, hasResilience bool) (agentStarted, error) {
	replacedMain := false
	info, err := a.assistantInfo(ctx)
	if err != nil {
		if hasResilience {
			return agentStarted{}, err
		}
		a.logf("whatsapp agent: read assistant main: %s; falling back to assistant conversation", safeHubMessage(err))
	} else {
		mainID := strings.TrimSpace(info.Main)
		mainMachine := firstNonEmpty(strings.TrimSpace(info.MainMachineID), strings.TrimSpace(info.MachineID))
		if mainID != "" && mainMachine != "" {
			resumed := sessionID == mainID && machineID == mainMachine
			path := "/api/v1/sessions/" + url.PathEscape(mainMachine) + "/" + url.PathEscape(mainID) + "/messages"
			cid := cidOverride
			if cid == "" {
				cid = newHubClientMsgID()
			}
			msg := map[string]any{
				"text":          prompt(resumed),
				"client_msg_id": cid,
			}
			if pending, err := a.postSessionMessage(ctx, path, msg); err == nil {
				return agentStarted{machineID: mainMachine, sessionID: mainID, keepTitle: true, clientMsgID: cid, deliveryPending: pending}, nil
			} else {
				if hasResilience || errors.Is(err, context.Canceled) || errorAlreadyDelivered(err) || isAmbiguousContinuationTransportError(err) {
					return agentStarted{}, err
				}
				a.logf("whatsapp agent: send to main %s/%s: %s; falling back to assistant conversation", mainMachine, mainID, safeHubMessage(err))
				if sessionID == mainID && machineID == mainMachine {
					replacedMain = conversationGone(err)
					sessionID, machineID = "", ""
				}
			}
		} else if hasResilience {
			return agentStarted{}, &hubError{
				method:    http.MethodGet,
				path:      "/api/v1/assistant",
				status:    http.StatusConflict,
				code:      "launcher_unavailable",
				delivered: "none",
				text:      "no active main conversation",
			}
		}
	}
	s, err := a.startConversationRouteWithState(ctx, machineID, sessionID, prompt, launcher, "", "", machine, mode, cidOverride, opID, nil)
	if err == nil && replacedMain {
		s.replaced = true
	}
	return s, err
}

func (a *agentRunner) startConversationRouteWithState(ctx context.Context, machineID, sessionID string, prompt func(resumed bool) string, launcher, model, effort, machine, mode, cidOverride, opID string, originState *sessionStartOriginState) (agentStarted, error) {
	if originState == nil {
		originState = &sessionStartOriginState{}
	}
	replaced := false
	if sessionID != "" && machineID != "" {
		path := "/api/v1/sessions/" + url.PathEscape(machineID) + "/" + url.PathEscape(sessionID)
		var err error
		if mode != "" {
			err = a.hub.call(ctx, http.MethodPost, path+"/modes", map[string]any{"permission_mode": mode}, nil)
			if replaced = !originState.continuationAmbiguous && !errorAlreadyDelivered(err) && (notOpened(err) || conversationGone(err)); err != nil && !replaced {
				return agentStarted{}, fmt.Errorf("set /agent permission mode: %w", err)
			}
		}
		if !replaced {
			cid := cidOverride
			if cid == "" {
				cid = newHubClientMsgID()
			}
			msg := map[string]any{
				"text":          prompt(true),
				"client_msg_id": cid,
			}
			if launcher != "" {
				msg["launcher"] = launcher
			}
			if model != "" {
				msg["model"] = model
			}
			if effort != "" {
				msg["effort"] = effort
			}
			var pending bool
			if pending, err = a.postSessionMessage(ctx, path+"/messages", msg); err == nil {
				return agentStarted{machineID: machineID, sessionID: sessionID, clientMsgID: cid, deliveryPending: pending}, nil
			}
			if isAmbiguousDeliveryError(err) {
				originState.continuationAmbiguous = true
			}
			if originState.continuationAmbiguous || shouldAbortRouteContinuation(err) {
				return agentStarted{}, err
			}
			replaced = conversationGone(err)
		}
		a.logf("whatsapp agent: go on in %s: %s; starting a new conversation", sessionID, safeHubMessage(err))
	}
	return a.openAssistantConversationWithOp(ctx, prompt(false), launcher, model, effort, machine, mode, replaced, opID)
}

func (a *agentRunner) startSessionRouteWithOriginState(ctx context.Context, machineID, sessionID string, prompt func(resumed bool) string, launcher, model, effort, host, machine, dir, mode, cidOverride, opID, routePrefix string, originState *sessionStartOriginState) (agentStarted, error) {
	if originState == nil {
		originState = &sessionStartOriginState{}
	}
	replaced := originState.replaced
	if !originState.creationAttempted && sessionID != "" && machineID != "" {
		path := "/api/v1/sessions/" + url.PathEscape(machineID) + "/" + url.PathEscape(sessionID) + "/messages"
		cid := cidOverride
		if cid == "" {
			cid = newHubClientMsgID()
		}
		msg := map[string]any{
			"text":          prompt(true),
			"client_msg_id": cid,
		}
		if model != "" {
			msg["model"] = model
		}
		if effort != "" {
			msg["effort"] = effort
		}
		if pending, err := a.postSessionMessage(ctx, path, msg); err == nil {
			return agentStarted{machineID: machineID, sessionID: sessionID, clientMsgID: cid, deliveryPending: pending}, nil
		} else {
			if isAmbiguousDeliveryError(err) {
				originState.continuationAmbiguous = true
			}
			if originState.continuationAmbiguous || shouldAbortRouteContinuation(err) {
				return agentStarted{}, err
			}
			replaced = conversationGone(err)
			a.logf("whatsapp agent: go on in session %s: %s; starting a new session", sessionID, safeHubMessage(err))
		}
	}
	if originState.creationAttempted && originState.resolvedMachine != "" {
		machine = originState.resolvedMachine
	}
	if machine == "" {
		info, err := a.assistantInfo(ctx)
		if err != nil {
			return agentStarted{}, fmt.Errorf("resolve machine for session route: %w", err)
		}
		machine = firstNonEmpty(strings.TrimSpace(info.MachineID), strings.TrimSpace(info.MainMachineID))
	}
	if machine == "" {
		return agentStarted{}, errors.New("未配置或无法获取目标电脑，请先在设置中配置")
	}
	originState.creationAttempted = true
	originState.resolvedMachine = machine
	originState.replaced = replaced

	in := map[string]any{
		"machine_id": machine,
		"prompt":     prompt(false),
	}
	if launcher != "" {
		in["launcher"] = launcher
	}
	if model != "" {
		in["model"] = model
	}
	if effort != "" {
		in["effort"] = effort
	}
	if host != "" {
		in["host"] = host
	}
	if dir != "" {
		in["cwd"] = dir
	}
	if mode != "" {
		in["permission_mode"] = mode
	}
	useOpID := opID
	if !originState.stripOrigin {
		in["origin"] = hubSessionOriginAgent
		in["origin_ref"] = sessionOriginRef(routePrefix)
	} else if originState.compatOpID != "" {
		useOpID = originState.compatOpID
	}

	var res struct {
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
		Launcher  string `json:"launcher"`
		Model     string `json:"model"`
		Effort    string `json:"effort"`
		Session   *struct {
			MachineID string `json:"machine_id"`
			SessionID string `json:"session_id"`
			Launcher  string `json:"launcher"`
			Model     string `json:"model"`
			Effort    string `json:"effort"`
		} `json:"session"`
	}
	_, _, err := a.hub.callWithHeaders(ctx, http.MethodPost, "/api/v1/sessions", hubOpHeaders(useOpID), in, &res)
	if err != nil && !originState.stripOrigin && sessionStartRejectedOriginFields(err) {
		originState.stripOrigin = true
		originState.compatOpID = newHubOpID()
		delete(in, "origin")
		delete(in, "origin_ref")
		_, _, err = a.hub.callWithHeaders(ctx, http.MethodPost, "/api/v1/sessions", hubOpHeaders(originState.compatOpID), in, &res)
	}
	if err != nil {
		return agentStarted{}, err
	}
	mid, sid, gotLauncher, gotModel, gotEffort := res.MachineID, res.SessionID, res.Launcher, res.Model, res.Effort
	if res.Session != nil && res.Session.SessionID != "" {
		mid = firstNonEmpty(res.Session.MachineID, mid)
		sid = res.Session.SessionID
		gotLauncher = firstNonEmpty(res.Session.Launcher, gotLauncher)
		gotModel = firstNonEmpty(res.Session.Model, gotModel)
		gotEffort = firstNonEmpty(res.Session.Effort, gotEffort)
	}
	if mid == "" {
		mid = machine
	}
	if sid == "" {
		return agentStarted{}, errors.New("the hub started no session")
	}
	return agentStarted{
		machineID: mid,
		sessionID: sid,
		replaced:  replaced,
		launcher:  gotLauncher,
		model:     gotModel,
		effort:    gotEffort,
	}, nil
}

func (a *agentRunner) tellRouteFallback(ctx context.Context, run *AgentRun, fromLabel, toLabel string) {
	if fromLabel == "" || toLabel == "" || strings.EqualFold(fromLabel, toLabel) {
		return
	}
	text := fmt.Sprintf("首选路由「%s」当前不可用，已自动降级到「%s」处理。", fromLabel, toLabel)
	a.postAgentNote(ctx, run, text, "route fallback "+fromLabel+" -> "+toLabel)
}
