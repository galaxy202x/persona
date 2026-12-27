package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// Async decoupled deadlines (Invariant I5: 0 online retries, realistic IM/Inbox budgets).
	DefaultIMDeadline    = 8 * time.Second
	MaxIMDeadline        = 10 * time.Second
	DefaultInboxDeadline = 30 * time.Second

	// Composer sampling and dynamic max_tokens bounds.
	DefaultTemperature = 0.3
	MinMaxTokens       = 256
	MaxMaxTokens       = 4096

	// PolicyVersionV1 identifies the clean-context prompt and validation policy version bound into
	// deduplication keys.
	PolicyVersionV1 = "v1"

	defaultDedupCacheCap = 512
	maxPromptAskRunes    = 512
)

// ErrModelUnconfigured is returned by a Completer when no outbound.compose model is configured.
// Composer maps it to OutcomeSkippedUnconfigured without tripping the circuit breaker.
var ErrModelUnconfigured = errors.New("outboundcompose: compose model unconfigured")

// CompletionRequest is the immutable, tool-free LLM request built by Composer.
type CompletionRequest struct {
	system          string
	user            string
	maxTokens       int
	temperature     float64
	disableThinking bool
}

func NewCompletionRequest(system, user string, maxTokens int, temperature float64, disableThinking bool) CompletionRequest {
	return CompletionRequest{
		system:          system,
		user:            user,
		maxTokens:       maxTokens,
		temperature:     temperature,
		disableThinking: disableThinking,
	}
}

func (r CompletionRequest) System() string        { return r.system }
func (r CompletionRequest) User() string          { return r.user }
func (r CompletionRequest) MaxTokens() int        { return r.maxTokens }
func (r CompletionRequest) Temperature() float64  { return r.temperature }
func (r CompletionRequest) DisableThinking() bool { return r.disableThinking }

// CompletionResponse is the immutable reply returned by a Completer.
type CompletionResponse struct {
	text         string
	modelID      string
	inputTokens  int
	outputTokens int
}

func NewCompletionResponse(text, modelID string, inputTokens, outputTokens int) CompletionResponse {
	return CompletionResponse{
		text:         text,
		modelID:      strings.TrimSpace(modelID),
		inputTokens:  inputTokens,
		outputTokens: outputTokens,
	}
}

func (r CompletionResponse) Text() string      { return r.text }
func (r CompletionResponse) ModelID() string   { return r.modelID }
func (r CompletionResponse) InputTokens() int  { return r.inputTokens }
func (r CompletionResponse) OutputTokens() int { return r.outputTokens }

// Completer executes a single stateless, tool-free model completion within ctx's deadline.
type Completer interface {
	Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error)
}

// ComposeOption configures per-call options on Composer.Compose.
type ComposeOption func(*composeCallConfig)

type composeCallConfig struct {
	mode          Mode
	verbatim      bool
	userEdited    bool
	policyVersion string
	modelVersion  string
}

func WithComposeMode(mode Mode) ComposeOption {
	return func(c *composeCallConfig) {
		if mode.Valid() {
			c.mode = mode
		}
	}
}

func WithVerbatimRequest(verbatim bool) ComposeOption {
	return func(c *composeCallConfig) { c.verbatim = verbatim }
}

func WithUserEdited(userEdited bool) ComposeOption {
	return func(c *composeCallConfig) { c.userEdited = userEdited }
}

func WithPolicyVersion(v string) ComposeOption {
	return func(c *composeCallConfig) {
		if s := strings.TrimSpace(v); s != "" {
			c.policyVersion = s
		}
	}
}

func WithModelVersion(v string) ComposeOption {
	return func(c *composeCallConfig) {
		if s := strings.TrimSpace(v); s != "" {
			c.modelVersion = s
		}
	}
}

// ComposeResult is the immutable result of a Composer.Compose call.
type ComposeResult struct {
	finalText          string
	composedBody       string
	baselineBody       string
	prepared           PreparedMessage
	composed           bool
	usedBaseline       bool
	dialectResidual    bool
	outputDialectCount int
	groupReview        GroupReviewReport
	outcome            ComposeOutcome
}

func (r ComposeResult) FinalText() string              { return r.finalText }
func (r ComposeResult) ComposedBody() string           { return r.composedBody }
func (r ComposeResult) BaselineBody() string           { return r.baselineBody }
func (r ComposeResult) Prepared() PreparedMessage      { return r.prepared }
func (r ComposeResult) Composed() bool                 { return r.composed }
func (r ComposeResult) UsedBaseline() bool             { return r.usedBaseline }
func (r ComposeResult) DialectResidual() bool          { return r.dialectResidual }
func (r ComposeResult) OutputDialectCount() int        { return r.outputDialectCount }
func (r ComposeResult) GroupReview() GroupReviewReport { return r.groupReview }
func (r ComposeResult) Outcome() ComposeOutcome        { return r.outcome }

// ComposerOption configures a Composer instance.
type ComposerOption func(*Composer)

func WithCircuitBreaker(cb *CircuitBreaker) ComposerOption {
	return func(c *Composer) {
		if cb != nil {
			c.breaker = cb
		}
	}
}

func WithTelemetrySink(sink TelemetrySink) ComposerOption {
	return func(c *Composer) { c.sink = sink }
}

func WithClock(now func() time.Time) ComposerOption {
	return func(c *Composer) {
		if now != nil {
			c.now = now
		}
	}
}

func WithDedupCapacity(cap int) ComposerOption {
	return func(c *Composer) {
		if cap > 0 {
			c.dedupCap = cap
		}
	}
}

func WithTemperature(temp float64) ComposerOption {
	return func(c *Composer) {
		if !math.IsNaN(temp) && !math.IsInf(temp, 0) && temp >= 0 && temp <= 2 {
			c.temperature = temp
		}
	}
}

type inFlightCall struct {
	done    chan struct{}
	result  ComposeResult
	aborted bool
	waiters int
}

// Composer is Persona's stateless Phase 1 v2 clean-context outbound message composer.
// It owns eligibility filtering, at-most-once ActionID+Revision deduplication scoped by
// (accountScope, targetScope), circuit breaking, deterministic integrity/length guarding,
// fail-open baseline fallback, and zero-PII telemetry emission.
type Composer struct {
	completer   Completer
	breaker     *CircuitBreaker
	sink        TelemetrySink
	now         func() time.Time
	temperature float64

	dedupMu    sync.Mutex
	dedupCap   int
	dedupMap   map[string]ComposeResult
	dedupOrder []string
	inFlight   map[string]*inFlightCall
}

// NewComposer constructs a stateless Composer. Passing a nil completer is valid and fails open to
// deterministic baseline with OutcomeSkippedUnconfigured.
func NewComposer(completer Completer, opts ...ComposerOption) *Composer {
	c := &Composer{
		completer:   completer,
		breaker:     NewCircuitBreaker(),
		now:         time.Now,
		temperature: DefaultTemperature,
		dedupCap:    defaultDedupCacheCap,
		dedupMap:    make(map[string]ComposeResult),
		inFlight:    make(map[string]*inFlightCall),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// CircuitBreaker returns the composer's sliding-window circuit breaker.
func (c *Composer) CircuitBreaker() *CircuitBreaker { return c.breaker }

// EstimateTokens provides a conservative token estimate for mixed CJK/ASCII text.
func EstimateTokens(text string) int {
	if strings.TrimSpace(text) == "" {
		return 0
	}
	cjkOrMulti := 0
	asciiBytes := 0
	for _, r := range text {
		if r >= utf8.RuneSelf {
			cjkOrMulti++
		} else {
			asciiBytes++
		}
	}
	return cjkOrMulti + (asciiBytes+3)/4
}

// DynamicMaxTokens computes clamp(ceil(estInputTokens*1.5) + 120, 256, 4096) from draft.
func DynamicMaxTokens(draft string) int {
	est := EstimateTokens(draft)
	scaled := int(math.Ceil(float64(est)*1.5)) + 120
	if scaled < MinMaxTokens {
		return MinMaxTokens
	}
	if scaled > MaxMaxTokens {
		return MaxMaxTokens
	}
	return scaled
}

// DedupKey computes the scoped SHA-256 deduplication key binding accountScope, targetScope,
// actionID, revision, policyVersion, modelVersion, mode, format, audience register, and
// draftPayloadHash so no cross-account, cross-scope, cross-mode, or cross-draft cache reuse is
// possible (Invariants I3 and I6).
func DedupKey(
	accountScope string,
	targetScope PrivacyScope,
	actionID string,
	revision uint64,
	policyVersion, modelVersion string,
	mode Mode,
	format string,
	register AudienceRegister,
	draftPayloadHash string,
) string {
	payload := strings.ToLower(strings.TrimSpace(accountScope)) + "\x00" +
		targetScope.String() + "\x00" +
		strings.TrimSpace(actionID) + "\x00" +
		strconv.FormatUint(revision, 10) + "\x00" +
		strings.TrimSpace(policyVersion) + "\x00" +
		strings.TrimSpace(modelVersion) + "\x00" +
		mode.String() + "\x00" +
		strings.TrimSpace(format) + "\x00" +
		register.String() + "\x00" +
		strings.TrimSpace(draftPayloadHash)
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// CheckEligibility reports whether m is eligible for stateless outbound composition.
// Default-eligible for external human readers; skips user-edited revisions (I2), explicit verbatim
// requests, trivial acknowledgements, and pure raw code/command/log blocks.
func CheckEligibility(m Message, verbatim, userEdited bool) (eligible bool, reason string) {
	if !m.ExternalHuman() {
		return false, "non_external_audience"
	}
	if userEdited || m.userEdited {
		return false, "user_edited"
	}
	if verbatim || m.verbatim || hasVerbatimSignal(m.ask) {
		return false, "verbatim_requested"
	}
	draft := strings.TrimSpace(normalizeLF(m.text))
	if draft == "" {
		return false, "empty_draft"
	}
	if EstimateTokens(draft) > MaxMaxTokens {
		return false, "draft_too_long"
	}
	if isRawCodeOrLogBlock(draft) {
		return false, "raw_code_block"
	}
	if isStructuredAck(draft) {
		return false, "trivial_ack"
	}
	return true, ""
}

// BuildPrompt prepares typed template data and renders the pure-English clean-context system
// prompt and tightly scoped user payload from embedded templates. The system prompt contains zero
// CJK runes, never instructs "be concise", and never exposes voicelint diagnostics (preventing
// Goodhart synonym evasion).
func BuildPrompt(prep PreparedMessage, m Message, pack ContextPack) (system, user string) {
	register := effectiveAudienceRegister(m, pack)

	rawSlots := prep.Slots()
	slots := make([]map[string]any, 0, len(rawSlots))
	for _, slot := range rawSlots {
		// Only placeholders that really occur in the draft are authorized for
		// output. Metadata for a slot rendered as a bare label (e.g. "@Name")
		// must not tempt the model to mint an illegal ⟦id⟧ token.
		if !slot.PresentIn(prep.NormalizedDraft()) {
			continue
		}
		slots = append(slots, map[string]any{
			"Placeholder": slot.Placeholder(),
			"Kind":        slot.Kind().String(),
			"Label":       safeSlotLabel(slot),
		})
	}

	rawSnippets := pack.Snippets()
	snippets := make([]map[string]any, 0, len(rawSnippets))
	for _, sn := range rawSnippets {
		snippets = append(snippets, map[string]any{
			"Source": sn.Source().String(),
			"Text":   sn.Text(),
		})
	}

	rawHits := pack.DialectHits()
	shorthands := make([]map[string]any, 0, len(rawHits))
	for _, h := range rawHits {
		shorthands = append(shorthands, map[string]any{
			"Term":    h.Term(),
			"Snippet": h.Snippet(),
		})
	}

	review := m.ReviewView(prep.NormalizedDraft())
	groupReviewReq := GroupReviewRequired(review, pack)
	groupPurpose := ""
	if groupReviewReq {
		groupPurpose = ResolveEffectivePurpose(review).String()
	}

	system = RenderComposeSystem(map[string]any{
		"Executive":           register == RegisterExecutive,
		"GroupReviewRequired": groupReviewReq,
		"GroupReviewPurpose":  groupPurpose,
	})
	user = RenderComposeInput(map[string]any{
		"AudienceRegister":    register.String(),
		"ColdStart":           pack.ColdStart(),
		"IsGroup":             pack.IsGroup(),
		"RecipientCount":      pack.RecipientCount(),
		"GroupReviewRequired": groupReviewReq,
		"GroupReviewPurpose":  groupPurpose,
		"GroupReviewMembers":  pack.RecipientCount(),
		"Ask":                 sanitizePromptAsk(m.ask),
		"Slots":               slots,
		"Snippets":            snippets,
		"Shorthands":          shorthands,
		"Draft":               prep.NormalizedDraft(),
	})
	return system, user
}

// Compose runs the full Phase 1 v2 pipeline: deterministic PrepareEnvelope,
// eligibility check, scoped ActionID+Revision deduplication, circuit breaker check, single
// tool-free completion within ctx's deadline (0 retries), deterministic integrity & length
// validation, single-pass slot rendering, fail-open residual dialect check, and anonymous
// telemetry emission. Any timeout, provider error, circuit-open, or guard violation fails open to
// deterministic prep.BaselineBody().
func (c *Composer) Compose(ctx context.Context, m Message, pack ContextPack, opts ...ComposeOption) ComposeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	start := c.now()
	cfg := composeCallConfig{
		mode:          ModeEnforce,
		policyVersion: PolicyVersionV1,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	prep := PrepareMessage(m)
	// Enforce fail-closed compatibility between ContextPack and Message (Invariant I6).
	pack = pack.bindForTarget(m.scope, m.accountScope)
	register := effectiveAudienceRegister(m, pack)
	draftRunes := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(prep.BaselineBody())))
	stratum := ClassifyLengthStratum(prep.BaselineBody())
	inputDialectCount := len(pack.DialectHits())
	review := m.ReviewView(prep.NormalizedDraft())
	groupReviewReq := GroupReviewRequired(review, pack)
	baseOutcome := func(kind OutcomeKind, reason FallbackReason, outputText, modelID string, outDialect int, circuitOpen bool, guardDiags []Diagnostic, gr GroupReviewReport) ComposeOutcome {
		now := c.now()
		latency := now.Sub(start).Milliseconds()
		if latency < 0 {
			latency = 0
		}
		outRunes := utf8.RuneCountInString(strings.TrimSpace(normalizeLF(outputText)))
		return ComposeOutcome{
			mode:                       cfg.mode,
			channel:                    m.channel,
			origin:                     m.origin,
			audienceRegister:           register,
			kind:                       kind,
			fallbackReason:             reason,
			lengthStratum:              stratum,
			actionHash:                 HashAnonymous16(m.actionID),
			accountScopeHash:           HashAnonymous16(m.accountScope),
			targetScopeHash:            HashAnonymous16(m.scope.String()),
			modelID:                    SanitizeModelID(modelID),
			latencyMs:                  latency,
			draftRunes:                 draftRunes,
			outputRunes:                outRunes,
			lengthRatioBP:              computeLengthRatioBP(draftRunes, outRunes),
			snippetCount:               len(pack.Snippets()),
			filteredSnippetCount:       pack.FilteredSnippetCount(),
			inputDialectCount:          inputDialectCount,
			outputDialectCount:         outDialect,
			coldStart:                  pack.ColdStart(),
			dialectResidual:            outDialect > 0,
			circuitOpen:                circuitOpen,
			groupReviewApplied:         gr.Required(),
			groupReviewMissingDecision: gr.MissingDecisionAsk(),
			guardCodes:                 closedGuardCodes(guardDiags),
			recordedAt:                 formatRecordedAt(now),
		}
	}
	emit := func(res ComposeResult) ComposeResult {
		if c.sink != nil {
			c.sink.RecordComposeOutcome(res.outcome)
		}
		return res
	}
	baselineResult := func(kind OutcomeKind, reason FallbackReason, modelID string, circuitOpen bool, guardDiags []Diagnostic) ComposeResult {
		gr := EvaluateGroupReview(prep.BaselineBody(), review, pack)
		out := baseOutcome(kind, reason, prep.BaselineBody(), modelID, inputDialectCount, circuitOpen, guardDiags, gr)
		return ComposeResult{
			finalText:          prep.BaselineBody(),
			baselineBody:       prep.BaselineBody(),
			prepared:           prep,
			composed:           false,
			usedBaseline:       true,
			dialectResidual:    inputDialectCount > 0,
			outputDialectCount: inputDialectCount,
			groupReview:        gr,
			outcome:            out,
		}
	}

	// 1. Eligibility check.
	if eligible, _ := CheckEligibility(m, cfg.verbatim, cfg.userEdited); !eligible {
		return emit(baselineResult(OutcomeSkippedIneligible, FallbackNone, cfg.modelVersion, false, nil))
	}

	// Short-circuit already-canceled or already-expired contexts before
	// touching deduplication or the circuit breaker: caller cancellation or a
	// pre-expired deadline is not a model provider fault.
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return emit(baselineResult(OutcomeFallbackTimeout, FallbackTimeout, cfg.modelVersion, false, nil))
		}
		return emit(baselineResult(OutcomeFallbackError, FallbackProviderError, cfg.modelVersion, false, nil))
	}

	// 2. Scoped ActionID + Revision deduplication (Invariants I3 & I6). The wire
	// contract carries no action id, so the extension path normally skips this.
	dedupKey := ""
	if m.actionID != "" {
		dedupKey = DedupKey(
			m.accountScope,
			m.scope,
			m.actionID,
			m.revision,
			cfg.policyVersion,
			cfg.modelVersion,
			cfg.mode,
			"text",
			register,
			prep.DraftPayloadHash(),
		)
		cached, wait, leader := c.beginDedup(dedupKey)
		if cached != nil {
			dupRes := *cached
			dupRes.outcome.kind = OutcomeDeduplicated
			dupRes.outcome.mode = cfg.mode
			dupRes.outcome.latencyMs = 0
			dupRes.outcome.recordedAt = formatRecordedAt(c.now())
			return emit(dupRes)
		}
		if wait != nil {
			select {
			case <-wait.done:
				if wait.aborted {
					return emit(baselineResult(OutcomeFallbackError, FallbackProviderError, cfg.modelVersion, false, nil))
				}
				dupRes := wait.result
				dupRes.outcome.kind = OutcomeDeduplicated
				dupRes.outcome.mode = cfg.mode
				dupRes.outcome.recordedAt = formatRecordedAt(c.now())
				return emit(dupRes)
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return emit(baselineResult(OutcomeFallbackTimeout, FallbackTimeout, cfg.modelVersion, false, nil))
				}
				return emit(baselineResult(OutcomeFallbackError, FallbackProviderError, cfg.modelVersion, false, nil))
			}
		}
		if leader != nil {
			finished := false
			defer func() {
				if !finished {
					c.abortDedup(dedupKey, leader)
				}
			}()
			res, callerCanceled := c.composeUncached(ctx, m, prep, pack, register, groupReviewReq, review, cfg, baseOutcome, baselineResult)
			if callerCanceled {
				c.abortDedup(dedupKey, leader)
			} else {
				c.finishDedup(dedupKey, leader, res)
			}
			finished = true
			return emit(res)
		}
	}

	res, _ := c.composeUncached(ctx, m, prep, pack, register, groupReviewReq, review, cfg, baseOutcome, baselineResult)
	return emit(res)
}

func (c *Composer) composeUncached(
	ctx context.Context,
	m Message,
	prep PreparedMessage,
	pack ContextPack,
	register AudienceRegister,
	groupReviewReq bool,
	review ReviewMessage,
	cfg composeCallConfig,
	baseOutcome func(OutcomeKind, FallbackReason, string, string, int, bool, []Diagnostic, GroupReviewReport) ComposeOutcome,
	baselineResult func(OutcomeKind, FallbackReason, string, bool, []Diagnostic) ComposeResult,
) (ComposeResult, bool) {
	if c.completer == nil {
		return baselineResult(OutcomeSkippedUnconfigured, FallbackModelUnconfigured, cfg.modelVersion, false, nil), false
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return baselineResult(OutcomeFallbackTimeout, FallbackTimeout, cfg.modelVersion, false, nil), false
		}
		return baselineResult(OutcomeFallbackError, FallbackProviderError, cfg.modelVersion, false, nil), true
	}
	allowed, isProbe := c.breaker.Allow()
	if !allowed {
		return baselineResult(OutcomeFallbackCircuitOpen, FallbackCircuitOpen, cfg.modelVersion, true, nil), false
	}
	recorded := false
	defer func() {
		if !recorded {
			c.breaker.RecordFallback(isProbe)
		}
	}()

	system, user := BuildPrompt(prep, m, pack)
	req := NewCompletionRequest(system, user, DynamicMaxTokens(prep.NormalizedDraft()), c.temperature, true)

	// Single attempt within caller's ctx deadline; zero online retries (Invariant I5).
	resp, err := c.completer.Complete(ctx, req)
	modelID := resp.ModelID()
	if modelID == "" {
		modelID = cfg.modelVersion
	}
	if err != nil {
		if errors.Is(err, ErrModelUnconfigured) {
			recorded = true
			if isProbe {
				// Release half-open probe cleanly without faking success or tripping the circuit.
				c.breaker.CancelProbe()
			}
			return baselineResult(OutcomeSkippedUnconfigured, FallbackModelUnconfigured, modelID, false, nil), false
		}
		if isCallerCanceled(ctx, err) {
			recorded = true
			if isProbe {
				// Caller cancellation is not a provider failure; release any half-open probe cleanly.
				c.breaker.CancelProbe()
			}
			return baselineResult(OutcomeFallbackError, FallbackProviderError, modelID, false, nil), true
		}
		recorded = true
		c.breaker.RecordFallback(isProbe)
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return baselineResult(OutcomeFallbackTimeout, FallbackTimeout, modelID, false, nil), false
		}
		return baselineResult(OutcomeFallbackError, FallbackProviderError, modelID, false, nil), false
	}

	candidate := strings.TrimSpace(normalizeLF(resp.Text()))
	if candidate == "" {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackError, FallbackEmptyOutput, modelID, false, nil), false
	}

	// Reject newly wrapped fenced code blocks not present in draft.
	if !ContainsFencedCodeBlock(prep.NormalizedDraft()) && ContainsFencedCodeBlock(candidate) {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackGuard, FallbackGuard, modelID, false, []Diagnostic{
			NewDiagnostic(DiagRawNativeTag, "fence", "unexpected fenced code block in composed output"),
		}), false
	}

	// Reject newly introduced invisible BiDi/zero-width format runes or C0/C1 control characters.
	if HasDisallowedInvisibleOrControl(prep.NormalizedDraft(), candidate) {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackGuard, FallbackGuard, modelID, false, []Diagnostic{
			NewDiagnostic(DiagInvisibleControlChars, "output", "disallowed invisible or control rune in composed output"),
		}), false
	}

	// Unconditionally reject raw native <at ...> / </at> tags (raw or HTML-entity-encoded).
	if containsRawNativeAtTag(candidate) {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackGuard, FallbackGuard, modelID, false, []Diagnostic{
			NewDiagnostic(DiagRawNativeTag, "native_tag", "raw native <at> tag forbidden in composed output"),
		}), false
	}

	// Minimal deterministic integrity guard over placeholder retention, abnormal
	// repetition, authorized draft URLs, unsafe link schemes, and invented
	// mentions. Core's airlock re-runs the full audience-aware validation after
	// return, so this is a quality and safety gate on the extension side.
	if retentionDiags := validateSlotAndLinkRetention(prep, candidate); len(retentionDiags) > 0 {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackGuard, FallbackGuard, modelID, false, retentionDiags), false
	}

	// The extension never expands slots: the candidate keeps the same
	// placeholders and the hub expands them authoritatively.
	rendered := candidate

	// Anti-bureaucratic post-compose length inflation guardrail against BaselineBody().
	// Grant the structured-context allowance (+80 runes) for cold starts AND Group Review Contract
	// rewrites so short abrupt review requests do not self-sabotage into 1.5x fallback.
	if ExceedsLengthBudget(prep.BaselineBody(), rendered, pack.ColdStart() || groupReviewReq) {
		recorded = true
		c.breaker.RecordFallback(isProbe)
		return baselineResult(OutcomeFallbackLengthBudget, FallbackLengthBudget, modelID, false, nil), false
	}

	// Fail-open post-compose dialect residual and Group Review Contract checks (non-blocking).
	residualHits := pack.DetectResidualDialect(candidate)
	outDialectCount := len(residualHits)
	gr := EvaluateGroupReview(rendered, review, pack)

	recorded = true
	c.breaker.RecordSuccess(isProbe)
	outcome := baseOutcome(OutcomeComposed, FallbackNone, rendered, modelID, outDialectCount, false, nil, gr)
	return ComposeResult{
		finalText:          rendered,
		composedBody:       candidate,
		baselineBody:       prep.BaselineBody(),
		prepared:           prep,
		composed:           true,
		usedBaseline:       false,
		dialectResidual:    outDialectCount > 0,
		outputDialectCount: outDialectCount,
		groupReview:        gr,
		outcome:            outcome,
	}, false
}

func isCallerCanceled(ctx context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return false
	}
	return errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
}

// sanitizePromptAsk collapses Ask into a single bounded line stripped of
// invisible BiDi/format and control characters so untrusted ask text cannot
// break out of the ASK header to forge prompt sections or inflate token cost.
func sanitizePromptAsk(raw string) string {
	cleaned := stripInvisibleAndNonSpaceControl(normalizeLF(raw))
	collapsed := strings.Join(strings.Fields(cleaned), " ")
	if collapsed == "" {
		return ""
	}
	if utf8.RuneCountInString(collapsed) <= maxPromptAskRunes {
		return collapsed
	}
	runes := []rune(collapsed)
	trimmed := strings.TrimRightFunc(string(runes[:maxPromptAskRunes-1]), unicode.IsSpace)
	if trimmed == "" {
		return string(runes[:maxPromptAskRunes])
	}
	return trimmed + "…"
}

func (c *Composer) beginDedup(key string) (cached *ComposeResult, wait *inFlightCall, leader *inFlightCall) {
	c.dedupMu.Lock()
	defer c.dedupMu.Unlock()
	if res, ok := c.dedupMap[key]; ok {
		cp := res
		return &cp, nil, nil
	}
	if existing, ok := c.inFlight[key]; ok {
		existing.waiters++
		return nil, existing, nil
	}
	call := &inFlightCall{done: make(chan struct{})}
	c.inFlight[key] = call
	return nil, nil, call
}

func (c *Composer) finishDedup(key string, leader *inFlightCall, res ComposeResult) {
	c.dedupMu.Lock()
	leader.result = res
	if c.inFlight[key] == leader {
		delete(c.inFlight, key)
	}
	// Do not persist transient unconfigured or circuit-open outcomes across later retries.
	if res.outcome.kind != OutcomeSkippedUnconfigured && res.outcome.kind != OutcomeFallbackCircuitOpen {
		if _, exists := c.dedupMap[key]; !exists {
			if len(c.dedupOrder) >= c.dedupCap {
				evict := c.dedupOrder[0]
				c.dedupOrder = c.dedupOrder[1:]
				delete(c.dedupMap, evict)
			}
			c.dedupOrder = append(c.dedupOrder, key)
		}
		c.dedupMap[key] = res
	}
	c.dedupMu.Unlock()
	close(leader.done)
}

func (c *Composer) abortDedup(key string, leader *inFlightCall) {
	c.dedupMu.Lock()
	leader.aborted = true
	if c.inFlight[key] == leader {
		delete(c.inFlight, key)
	}
	c.dedupMu.Unlock()
	close(leader.done)
}

// validateSlotAndLinkRetention is the extension's deterministic integrity
// guard. It checks that every placeholder present in the draft survives in the
// candidate (no silent mention/entity/link deletion), is not repeated
// abnormally, that literal draft URLs are retained without unauthorized or
// dangerous links, and that no unauthorized standalone @mentions are invented.
// The hub's full airlock performs the authoritative audience-aware and
// reference resolution checks afterwards.
func validateSlotAndLinkRetention(prep PreparedMessage, candidate string) []Diagnostic {
	draft := prep.NormalizedDraft()
	var diags []Diagnostic
	knownSlots := make(map[string]struct{}, len(prep.Slots()))
	for _, slot := range prep.Slots() {
		tok := slot.Placeholder()
		knownSlots[tok] = struct{}{}
		draftCount := strings.Count(draft, tok)
		candCount := strings.Count(candidate, tok)
		if draftCount == 0 {
			// The token was never in the draft: any occurrence in the candidate
			// is a phantom placeholder the hub airlock would reject.
			if candCount > 0 {
				diags = append(diags, NewDiagnostic(DiagUnauthorizedSlot, slot.ID(), "placeholder absent from draft emitted by composed output"))
			}
			continue
		}
		if candCount == 0 {
			diags = append(diags, NewDiagnostic(DiagUnresolvedReference, slot.ID(), "authorized slot dropped from composed output"))
			continue
		}
		maxAllowed := max(2, draftCount+1)
		if candCount > maxAllowed {
			diags = append(diags, NewDiagnostic(DiagUnauthorizedSlot, slot.ID(), "authorized slot repeated abnormally in composed output"))
		}
	}
	candTokens, candDanglingOpen, candDanglingClose := scanSlotDelimiters(candidate)
	draftTokens, draftDanglingOpen, draftDanglingClose := scanSlotDelimiters(draft)
	for tok, candCount := range candTokens {
		if _, declared := knownSlots[tok]; declared {
			continue
		}
		if candCount > draftTokens[tok] {
			id := strings.TrimSuffix(strings.TrimPrefix(tok, SlotOpenDelim), SlotCloseDelim)
			diags = append(diags, NewDiagnostic(DiagUnauthorizedSlot, id, "undeclared placeholder emitted by composed output"))
		}
	}
	if candDanglingOpen > draftDanglingOpen || candDanglingClose > draftDanglingClose {
		diags = append(diags, NewDiagnostic(DiagUnauthorizedSlot, "delimiter", "unmatched slot delimiter emitted by composed output"))
	}
	draftURLs := extractDraftHTTPURLs(draft)
	candURLs := extractDraftHTTPURLs(candidate)
	draftURLSet := make(map[string]struct{}, len(draftURLs))
	if len(draftURLs) > 0 || len(candURLs) > 0 {
		candURLSet := make(map[string]struct{}, len(candURLs))
		for _, u := range candURLs {
			if key := normalizeDraftURLKey(u); key != "" {
				candURLSet[key] = struct{}{}
			}
		}
		for _, u := range draftURLs {
			key := normalizeDraftURLKey(u)
			if key == "" {
				continue
			}
			if _, seen := draftURLSet[key]; seen {
				continue
			}
			draftURLSet[key] = struct{}{}
			if _, ok := candURLSet[key]; !ok {
				diags = append(diags, NewDiagnostic(DiagUnresolvedReference, "link", "authorized draft URL dropped from composed output"))
			}
		}
		seenUnauthorized := make(map[string]struct{})
		for _, u := range candURLs {
			key := normalizeDraftURLKey(u)
			if key == "" {
				continue
			}
			if _, ok := draftURLSet[key]; !ok {
				if _, dup := seenUnauthorized[key]; !dup {
					seenUnauthorized[key] = struct{}{}
					diags = append(diags, NewDiagnostic(DiagUnauthorizedSlot, "link", "unauthorized URL emitted by composed output"))
				}
			}
		}
	}
	if hasDangerousURLScheme(candidate) {
		diags = append(diags, NewDiagnostic(DiagUnauthorizedSlot, "link", "dangerous URL scheme emitted by composed output"))
	}
	if hasUnauthorizedNonHTTPLink(draft, candidate, draftURLSet) {
		diags = append(diags, NewDiagnostic(DiagUnauthorizedSlot, "link", "unauthorized link emitted by composed output"))
	}
	if hasUnauthorizedStandaloneMention(draft, candidate) {
		diags = append(diags, NewDiagnostic(DiagUnauthorizedSlot, "mention", "unauthorized mention emitted by composed output"))
	}
	return diags
}

func containsRawNativeAtTag(s string) bool {
	if hasRawAtTagInText(s) {
		return true
	}
	decoded := unescapeStrictHTMLEntities(s)
	return decoded != s && hasRawAtTagInText(decoded)
}

func hasRawAtTagInText(s string) bool {
	lower := asciiLower(normalizeLF(s))
	for i := 0; i < len(lower); {
		rel := strings.IndexByte(lower[i:], '<')
		if rel < 0 {
			return false
		}
		pos := i + rel
		rest := lower[pos+1:]
		if strings.HasPrefix(rest, "at") && len(rest) >= 3 {
			switch rest[2] {
			case ' ', '\t', '\n', '\r', '>', '/':
				return true
			}
		}
		if strings.HasPrefix(rest, "/at") && len(rest) >= 4 {
			switch rest[3] {
			case ' ', '\t', '\n', '\r', '>':
				return true
			}
		}
		i = pos + 1
	}
	return false
}

var alwaysDangerousSchemes = [...]string{
	"javascript:",
	"vbscript:",
	"blob:",
	"filesystem:",
}

var allLinkDangerousSchemes = [...]string{
	"javascript:",
	"vbscript:",
	"data:",
	"file:",
	"blob:",
	"filesystem:",
	"about:",
}

var slashlessURISchemes = map[string]struct{}{
	"mailto":     {},
	"tel":        {},
	"sms":        {},
	"urn":        {},
	"javascript": {},
	"vbscript":   {},
	"data":       {},
	"file":       {},
	"blob":       {},
	"filesystem": {},
	"about":      {},
	"magnet":     {},
	"geo":        {},
}

func hasDangerousURLScheme(s string) bool {
	decoded := unescapeStrictHTMLEntities(s)
	for _, dest := range extractMarkdownLinkDestinations(decoded) {
		if hasLinkDangerousScheme(dest) {
			return true
		}
	}
	for _, dest := range extractHTMLAttrLinkTargets(decoded) {
		if hasLinkDangerousScheme(dest) {
			return true
		}
	}
	for _, dest := range extractAngleAutolinks(decoded) {
		if hasLinkDangerousScheme(dest) {
			return true
		}
	}
	cleaned := asciiLower(stripInvisibleAndNonSpaceControl(decoded))
	for _, scheme := range alwaysDangerousSchemes {
		if containsSchemeToken(cleaned, scheme) {
			return true
		}
	}
	if containsSchemeToken(cleaned, "file:/") {
		return true
	}
	if containsDataURIScheme(cleaned) {
		return true
	}
	return false
}

func hasLinkDangerousScheme(dest string) bool {
	compact := asciiLower(stripAllWhitespaceAndInvisible(unescapeStrictHTMLEntities(dest)))
	for _, scheme := range allLinkDangerousSchemes {
		if strings.HasPrefix(compact, scheme) {
			return true
		}
	}
	return false
}

func containsSchemeToken(lower, scheme string) bool {
	for off := 0; off < len(lower); {
		idx := strings.Index(lower[off:], scheme)
		if idx < 0 {
			return false
		}
		pos := off + idx
		if pos == 0 || !isASCIIIdentChar(lower[pos-1]) {
			return true
		}
		off = pos + len(scheme)
	}
	return false
}

func containsDataURIScheme(lower string) bool {
	for off := 0; off < len(lower); {
		idx := strings.Index(lower[off:], "data:")
		if idx < 0 {
			return false
		}
		pos := off + idx
		if pos > 0 && isASCIIIdentChar(lower[pos-1]) {
			off = pos + len("data:")
			continue
		}
		rest := lower[pos+len("data:"):]
		comma := strings.IndexByte(rest, ',')
		if comma >= 0 && comma <= 128 {
			meta := rest[:comma]
			if !strings.ContainsAny(meta, " \t\r\n") &&
				(strings.Contains(meta, "/") || strings.Contains(meta, ";base64")) {
				return true
			}
		}
		off = pos + len("data:")
	}
	return false
}

func hasUnauthorizedNonHTTPLink(draft, candidate string, draftHTTPSet map[string]struct{}) bool {
	draftTargets := collectLinkTargetSet(draft)
	candDecoded := unescapeStrictHTMLEntities(candidate)
	for _, target := range extractCandidateLinkTargets(candidate, candDecoded) {
		if isHTTPURLTarget(target) {
			if key := normalizeDraftURLKey(target); key != "" {
				if _, ok := draftHTTPSet[key]; ok {
					continue
				}
			}
			return true
		}
		norm := normalizeLinkTargetKey(target)
		if norm == "" {
			continue
		}
		if _, ok := draftTargets[norm]; !ok {
			return true
		}
	}
	return false
}

func collectLinkTargetSet(s string) map[string]struct{} {
	decoded := unescapeStrictHTMLEntities(s)
	targets := extractCandidateLinkTargets(s, decoded)
	if len(targets) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		if k := normalizeLinkTargetKey(t); k != "" {
			set[k] = struct{}{}
		}
	}
	return set
}

func normalizeLinkTargetKey(raw string) string {
	compact := strings.TrimRight(strings.TrimSpace(stripInvisibleAndNonSpaceControl(unescapeStrictHTMLEntities(raw))), ".,;:!?/")
	return strings.ToLower(compact)
}

func isHTTPURLTarget(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	return (len(trimmed) >= 8 && strings.EqualFold(trimmed[:8], "https://")) ||
		(len(trimmed) >= 7 && strings.EqualFold(trimmed[:7], "http://"))
}

func extractCandidateLinkTargets(rawText, decodedText string) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(target string) {
		t := strings.TrimSpace(target)
		if t == "" {
			return
		}
		if _, dup := seen[t]; dup {
			return
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	scan := func(s string) {
		for _, dest := range extractMarkdownLinkDestinations(s) {
			if isLinkTargetCandidate(dest) {
				add(dest)
			}
		}
		for _, dest := range extractHTMLAttrLinkTargets(s) {
			if isLinkTargetCandidate(dest) {
				add(dest)
			}
		}
		for _, dest := range extractAngleAutolinks(s) {
			if isLinkTargetCandidate(dest) {
				add(dest)
			}
		}
		for _, dest := range extractBareWWWAndNonHTTPURIs(s) {
			add(dest)
		}
	}
	scan(rawText)
	if decodedText != rawText {
		scan(decodedText)
	}
	return out
}

func isLinkTargetCandidate(dest string) bool {
	compact := stripAllWhitespaceAndInvisible(dest)
	if compact == "" {
		return false
	}
	if strings.HasPrefix(compact, "//") {
		return true
	}
	if len(compact) >= 4 && strings.EqualFold(compact[:4], "www.") {
		return true
	}
	_, ok := leadingURIScheme(compact)
	return ok
}

func leadingURIScheme(s string) (string, bool) {
	if len(s) < 2 || !isASCIILetter(s[0]) {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == ':' {
			if i+1 < len(s) && s[i+1] == ':' {
				return "", false
			}
			scheme := strings.ToLower(s[:i])
			if i+2 < len(s) && s[i+1] == '/' && s[i+2] == '/' {
				return scheme, true
			}
			if _, ok := slashlessURISchemes[scheme]; ok {
				return scheme, true
			}
			return "", false
		}
		if !(isASCIILetter(c) || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.') {
			return "", false
		}
	}
	return "", false
}

func extractMarkdownLinkDestinations(s string) []string {
	var out []string
	n := len(s)
	for i := 0; i < n; i++ {
		if s[i] != ']' || i+1 >= n || s[i+1] != '(' {
			continue
		}
		// Require an opening '[' earlier on the same line so stray "](" in
		// prose is ignored.
		lineStart := strings.LastIndexByte(s[:i], '\n') + 1
		if strings.LastIndexByte(s[lineStart:i], '[') < 0 {
			continue
		}
		j := i + 2
		for j < n && (s[j] == ' ' || s[j] == '\t') {
			j++
		}
		if j >= n || s[j] == '\n' {
			continue
		}
		if s[j] == '<' {
			endRel := strings.IndexAny(s[j+1:], ">\n")
			if endRel > 0 && s[j+1+endRel] == '>' {
				dest := strings.TrimSpace(s[j+1 : j+1+endRel])
				if dest != "" {
					out = append(out, dest)
				}
				i = j + 1 + endRel
			}
			continue
		}
		start := j
		parenDepth := 0
		destEnd := -1
		closed := false
		for j < n && s[j] != '\n' {
			switch s[j] {
			case '(':
				parenDepth++
			case ')':
				if parenDepth == 0 {
					if destEnd < 0 {
						destEnd = j
					}
					closed = true
				} else {
					parenDepth--
				}
			case ' ', '\t':
				if parenDepth == 0 && destEnd < 0 {
					destEnd = j
				}
			}
			if closed {
				break
			}
			j++
		}
		if closed && destEnd > start {
			if dest := strings.TrimSpace(s[start:destEnd]); dest != "" {
				out = append(out, dest)
			}
			i = j
		}
	}
	return out
}

func extractHTMLAttrLinkTargets(s string) []string {
	lower := asciiLower(s)
	var out []string
	for _, attr := range []string{"href", "src"} {
		for off := 0; off < len(lower); {
			idx := strings.Index(lower[off:], attr)
			if idx < 0 {
				break
			}
			pos := off + idx
			if pos > 0 && isASCIIIdentChar(lower[pos-1]) {
				off = pos + len(attr)
				continue
			}
			j := pos + len(attr)
			for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j >= len(s) || s[j] != '=' {
				off = pos + len(attr)
				continue
			}
			j++
			for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j >= len(s) {
				break
			}
			var dest string
			if s[j] == '"' || s[j] == '\'' {
				q := s[j]
				j++
				end := strings.IndexByte(s[j:], q)
				if end < 0 {
					off = j
					continue
				}
				dest = strings.TrimSpace(s[j : j+end])
				off = j + end + 1
			} else {
				start := j
				for j < len(s) {
					r, size := utf8.DecodeRuneInString(s[j:])
					if unicode.IsSpace(r) || r == '>' {
						break
					}
					j += size
				}
				dest = strings.TrimSpace(s[start:j])
				off = j
			}
			if dest != "" {
				out = append(out, dest)
			}
		}
	}
	return out
}

func extractAngleAutolinks(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		if s[i] != '<' {
			continue
		}
		endRel := strings.IndexAny(s[i+1:], ">\n")
		if endRel <= 0 || s[i+1+endRel] != '>' {
			continue
		}
		body := strings.TrimSpace(s[i+1 : i+1+endRel])
		if body != "" && !strings.ContainsAny(body, " \t<") {
			out = append(out, body)
		}
		i = i + 1 + endRel
	}
	return out
}

func extractBareWWWAndNonHTTPURIs(s string) []string {
	scrubbed := stripCodeBlocksAndSpans(normalizeLF(s))
	var out []string
	n := len(scrubbed)
	for i := 0; i < n; {
		// Bare www.<domain> autolink.
		if (i == 0 || (!isASCIIIdentChar(scrubbed[i-1]) && scrubbed[i-1] != '.' && scrubbed[i-1] != '/')) &&
			n-i >= 6 && strings.EqualFold(scrubbed[i:i+4], "www.") {
			end := scanDraftURLTokenEnd(scrubbed, i)
			tok := strings.TrimRight(scrubbed[i:end], ".,;:!?")
			if len(tok) > 4 && strings.EqualFold(tok[:4], "www.") {
				if dot := strings.IndexByte(tok[4:], '.'); dot > 0 && dot+5 < len(tok) {
					out = append(out, tok)
				}
			}
			i = end
			continue
		}
		// Non-HTTP scheme://... URI (e.g. ftp://, ssh://, file://).
		if (i == 0 || !isASCIIIdentChar(scrubbed[i-1])) && isASCIILetter(scrubbed[i]) {
			j := i + 1
			for j < n && j-i < 16 && (isASCIILetter(scrubbed[j]) || (scrubbed[j] >= '0' && scrubbed[j] <= '9') || scrubbed[j] == '+' || scrubbed[j] == '-' || scrubbed[j] == '.') {
				j++
			}
			if j+2 < n && scrubbed[j] == ':' && scrubbed[j+1] == '/' && scrubbed[j+2] == '/' {
				scheme := strings.ToLower(scrubbed[i:j])
				end := scanDraftURLTokenEnd(scrubbed, i)
				if scheme != "http" && scheme != "https" {
					tok := strings.TrimRight(scrubbed[i:end], ".,;:!?")
					if tok != "" {
						out = append(out, tok)
					}
				}
				i = end
				continue
			}
			// Bare mailto:user@host URI.
			if j < n && scrubbed[j] == ':' && strings.EqualFold(scrubbed[i:j], "mailto") && j+1 < n {
				nextR, _ := utf8.DecodeRuneInString(scrubbed[j+1:])
				if !unicode.IsSpace(nextR) {
					end := scanDraftURLTokenEnd(scrubbed, i)
					tok := strings.TrimRight(scrubbed[i:end], ".,;:!?")
					if strings.Contains(tok, "@") {
						out = append(out, tok)
					}
					i = end
					continue
				}
			}
		}
		i++
	}
	return out
}

func stripAllWhitespaceAndInvisible(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

func unescapeStrictHTMLEntities(s string) string {
	if !strings.ContainsRune(s, '&') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		if s[i] != '&' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+2 < n && s[i+1] == '#' {
			if decoded, nextIdx, ok := decodeNumericHTMLEntity(s, i); ok {
				b.WriteRune(decoded)
				i = nextIdx
				continue
			}
		}
		limit := min(n, i+33)
		semiRel := strings.IndexByte(s[i+1:limit], ';')
		if semiRel <= 0 {
			b.WriteByte('&')
			i++
			continue
		}
		body := s[i+1 : i+1+semiRel]
		if isStrictNamedEntityBody(body) {
			b.WriteString(html.UnescapeString(s[i : i+1+semiRel+1]))
			i += semiRel + 2
			continue
		}
		b.WriteByte('&')
		i++
	}
	return b.String()
}

func decodeNumericHTMLEntity(s string, start int) (rune, int, bool) {
	n := len(s)
	j := start + 2
	if j >= n {
		return 0, start, false
	}
	hexMode := false
	if s[j] == 'x' || s[j] == 'X' {
		hexMode = true
		j++
	}
	sawDigit := false
	var val uint32
	overflow := false
	for j < n {
		c := s[j]
		var d uint32
		if hexMode {
			switch {
			case c >= '0' && c <= '9':
				d = uint32(c - '0')
			case c >= 'a' && c <= 'f':
				d = uint32(c-'a') + 10
			case c >= 'A' && c <= 'F':
				d = uint32(c-'A') + 10
			default:
				goto done
			}
			sawDigit = true
			if !overflow {
				val = val*16 + d
				if val > utf8.MaxRune {
					overflow = true
				}
			}
		} else {
			if c < '0' || c > '9' {
				goto done
			}
			sawDigit = true
			if !overflow {
				val = val*10 + uint32(c-'0')
				if val > utf8.MaxRune {
					overflow = true
				}
			}
		}
		j++
	}
done:
	if !sawDigit {
		return 0, start, false
	}
	if j < n && s[j] == ';' {
		j++
	}
	if overflow || val == 0 || val > utf8.MaxRune || (val >= 0xD800 && val <= 0xDFFF) {
		return utf8.RuneError, j, true
	}
	return rune(val), j, true
}

func isStrictNamedEntityBody(body string) bool {
	if len(body) == 0 || !isASCIILetter(body[0]) {
		return false
	}
	for i := 1; i < len(body); i++ {
		if !isASCIILetter(body[i]) && (body[i] < '0' || body[i] > '9') {
			return false
		}
	}
	return true
}

func hasUnauthorizedStandaloneMention(draft, candidate string) bool {
	candMentions := extractStandaloneMentions(candidate)
	if decoded := unescapeStrictHTMLEntities(candidate); decoded != candidate {
		candMentions = append(candMentions, extractStandaloneMentions(decoded)...)
	}
	if len(candMentions) == 0 {
		return false
	}
	draftSet := make(map[string]struct{})
	for _, m := range extractStandaloneMentions(draft) {
		draftSet[m] = struct{}{}
	}
	if decoded := unescapeStrictHTMLEntities(draft); decoded != draft {
		for _, m := range extractStandaloneMentions(decoded) {
			draftSet[m] = struct{}{}
		}
	}
	for _, m := range candMentions {
		if _, ok := draftSet[m]; !ok {
			return true
		}
	}
	return false
}

func extractStandaloneMentions(s string) []string {
	scrubbed := stripURLTokens(stripPlaceholders(stripCodeBlocksAndSpans(normalizeLF(s))))
	var out []string
	seen := make(map[string]struct{})
	n := len(scrubbed)
	for i := 0; i < n; {
		r, size := utf8.DecodeRuneInString(scrubbed[i:])
		if r != '@' && r != '＠' {
			i += size
			continue
		}
		if i > 0 {
			prev := scrubbed[i-1]
			if isASCIIIdentChar(prev) || prev == '.' || prev == '%' || prev == '+' || prev == '-' {
				i += size
				continue
			}
		}
		rest := scrubbed[i+size:]
		if rest == "" {
			i += size
			continue
		}
		first, firstSize := utf8.DecodeRuneInString(rest)
		if first == utf8.RuneError && firstSize == 1 {
			i += size
			continue
		}
		j := 0
		switch {
		case first < utf8.RuneSelf && (isASCIIIdentChar(byte(first))):
			for j < len(rest) && j < 64 && isASCIIHandleByte(rest[j]) {
				j++
			}
			for j > 0 && (rest[j-1] == '.' || rest[j-1] == '-') {
				j--
			}
		case unicode.IsLetter(first):
			runes := 0
			for j < len(rest) && runes < 32 {
				hr, hs := utf8.DecodeRuneInString(rest[j:])
				if !unicode.IsLetter(hr) && !unicode.IsDigit(hr) && hr != '_' && hr != '-' {
					break
				}
				j += hs
				runes++
			}
		}
		if j > 0 {
			norm := "@" + strings.ToLower(rest[:j])
			if _, dup := seen[norm]; !dup {
				seen[norm] = struct{}{}
				out = append(out, norm)
			}
		}
		i += size + j
	}
	return out
}

func scanSlotDelimiters(s string) (tokens map[string]int, danglingOpen, danglingClose int) {
	if !strings.Contains(s, SlotOpenDelim) && !strings.Contains(s, SlotCloseDelim) {
		return nil, 0, 0
	}
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], SlotOpenDelim) {
			after := i + len(SlotOpenDelim)
			nextOpen := strings.Index(s[after:], SlotOpenDelim)
			nextClose := strings.Index(s[after:], SlotCloseDelim)
			if nextClose >= 0 && (nextOpen < 0 || nextClose < nextOpen) {
				if tokens == nil {
					tokens = make(map[string]int, 4)
				}
				end := after + nextClose + len(SlotCloseDelim)
				tokens[s[i:end]]++
				i = end
				continue
			}
			danglingOpen++
			i = after
			continue
		}
		if strings.HasPrefix(s[i:], SlotCloseDelim) {
			danglingClose++
			i += len(SlotCloseDelim)
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return tokens, danglingOpen, danglingClose
}

func extractDraftHTTPURLs(s string) []string {
	var urls []string
	seen := make(map[string]struct{})
	n := len(s)
	for i := 0; i < n; {
		if (i == 0 || !isASCIILetter(s[i-1])) &&
			((n-i >= 8 && strings.EqualFold(s[i:i+8], "https://")) ||
				(n-i >= 7 && strings.EqualFold(s[i:i+7], "http://"))) {
			end := scanDraftURLTokenEnd(s, i)
			u := strings.TrimRight(s[i:end], ".,;:!?")
			if u != "" {
				if _, dup := seen[u]; !dup {
					seen[u] = struct{}{}
					urls = append(urls, u)
				}
			}
			i = end
			continue
		}
		i++
	}
	return urls
}

func scanDraftURLTokenEnd(s string, start int) int {
	i := start
	parenDepth := 0
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if unicode.IsSpace(r) || unicode.IsControl(r) || isCJKRune(r) {
			break
		}
		if r >= utf8.RuneSelf && (unicode.IsPunct(r) || unicode.IsSymbol(r)) {
			break
		}
		switch r {
		case '<', '>', '"', '\'', '`', '[', ']', '{', '}':
			return i
		case '(':
			parenDepth++
		case ')':
			if parenDepth == 0 {
				return i
			}
			parenDepth--
		}
		i += size
	}
	return i
}

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r)
}

var markdownURLCanonicalizer = strings.NewReplacer(
	"(", "%28",
	")", "%29",
	`\`, "%5C",
	"%5c", "%5C",
)

// normalizeDraftURLKey canonicalizes equivalent http(s) URL spellings to match
// Core's visiblewrite authorization: lowercase scheme/host, trim trailing
// slashes, and fold Markdown-escaped parens/backslashes while preserving path
// and query case.
func normalizeDraftURLKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	canonical := markdownURLCanonicalizer.Replace(trimmed)
	parsed, err := url.Parse(canonical)
	if err == nil && parsed.Scheme != "" && parsed.Host != "" {
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		parsed.Host = strings.ToLower(parsed.Host)
		return strings.TrimRight(parsed.String(), "/")
	}
	return strings.TrimRight(canonical, "/")
}

func effectiveAudienceRegister(m Message, pack ContextPack) AudienceRegister {
	if pack.AudienceRegister().Valid() && pack.AudienceRegister() == RegisterExecutive {
		return RegisterExecutive
	}
	if m.register.Valid() {
		return m.register
	}
	return RegisterEngineer
}

func safeSlotLabel(slot Slot) string {
	if name := strings.TrimSpace(slot.Label()); name != "" {
		return SanitizeSnippetText(name, 64)
	}
	switch slot.Kind() {
	case SlotKindEntity:
		return "entity"
	case SlotKindMention:
		return "person"
	case SlotKindLink:
		return "link"
	default:
		return "reference"
	}
}

var trivialAcks = map[string]struct{}{
	"ok": {}, "okay": {}, "k": {}, "kk": {}, "got it": {}, "roger": {}, "ack": {},
	"thanks": {}, "thank you": {}, "thx": {}, "ty": {}, "lgtm": {}, "+1": {},
	"sgtm": {}, "sounds good": {}, "done": {}, "noted": {},
	"sure": {}, "yes": {}, "yep": {}, "no": {}, "nope": {}, "np": {},
	"收到": {}, "好的": {}, "好": {}, "行": {}, "嗯": {}, "嗯嗯": {}, "明白": {},
	"知道了": {}, "了解了": {}, "没问题": {}, "谢谢": {}, "感谢": {}, "辛苦了": {},
	"已收到": {}, "好嘞": {}, "可以": {}, "好的谢谢": {}, "收到谢谢": {},
}

func hasVerbatimSignal(ask string) bool {
	trimmed := strings.TrimSpace(ask)
	if trimmed == "" {
		return false
	}
	if trimmed == "原样" {
		return true
	}
	for _, cue := range []string{
		"原样发", "原样转", "原样输出", "原样保留原文", "原样保留文案", "按原文", "原文发送", "逐字发",
		"不要改写", "别改写", "勿改写", "不要润色", "别润色",
	} {
		if strings.Contains(trimmed, cue) {
			return true
		}
	}
	low := strings.ToLower(trimmed)
	if low == "verbatim" || low == "as-is" || low == "as is" {
		return true
	}
	for _, explicit := range []string{"do not rewrite", "don't rewrite", "no rewrite", "verbatim only"} {
		if hasASCIIPhraseWordBounded(low, explicit) {
			return true
		}
	}
	// Require send/forward/post/quote/draft context around "verbatim" or "as-is"/"as is" so
	// normal engineering asks ("keep retry cap as is", "logged verbatim") stay eligible.
	hasDirectiveTerm := hasASCIIWord(low, "verbatim") ||
		hasASCIIPhraseWordBounded(low, "as-is") ||
		hasASCIIPhraseWordBounded(low, "as is")
	if !hasDirectiveTerm {
		return false
	}
	for _, verb := range []string{"send", "forward", "post", "quote", "copy", "reply", "deliver", "publish"} {
		if hasASCIIWord(low, verb) {
			return true
		}
	}
	if hasASCIIWord(low, "keep") {
		for _, noun := range []string{"draft", "text", "message", "wording", "copy", "original"} {
			if hasASCIIWord(low, noun) {
				return true
			}
		}
	}
	return false
}

func isStructuredAck(draft string) bool {
	if strings.ContainsAny(draft, "?？\n") ||
		strings.Contains(draft, "http://") || strings.Contains(draft, "https://") ||
		strings.Contains(strings.ToLower(draft), "www.") {
		return false
	}
	clean := stripAckFraming(draft)
	if clean == "" || utf8.RuneCountInString(clean) > 24 {
		return false
	}
	if strings.ContainsAny(clean, "?？\n") ||
		strings.Contains(clean, SlotOpenDelim) ||
		strings.Contains(clean, SlotCloseDelim) {
		return false
	}
	if containsAckTechnicalSymbol(clean) || containsAckCommitmentWord(clean) {
		return false
	}
	norm := normalizeAckClause(clean)
	if norm == "" {
		return false
	}
	if _, ok := trivialAcks[norm]; ok {
		return true
	}
	// Check 1–2 short clauses separated by punctuation (e.g. "收到，谢谢", "好的，没问题", "OK, thanks").
	clauses := splitAckClauses(clean)
	if len(clauses) >= 1 && len(clauses) <= 2 {
		allAck := true
		for _, cl := range clauses {
			if _, ok := trivialAcks[cl]; !ok {
				allAck = false
				break
			}
		}
		if allAck {
			return true
		}
	}
	// Check 2 space-separated ack clauses without punctuation (e.g. "收到 谢谢", "OK thanks", "got it thanks").
	if len(clauses) == 1 {
		fields := strings.Fields(clauses[0])
		if len(fields) >= 2 && len(fields) <= 4 {
			for split := 1; split < len(fields); split++ {
				left := strings.Join(fields[:split], " ")
				right := strings.Join(fields[split:], " ")
				if _, okL := trivialAcks[left]; okL {
					if _, okR := trivialAcks[right]; okR {
						return true
					}
				}
			}
		}
	}
	return false
}

func stripAckFraming(s string) string {
	s = strings.TrimSpace(s)
	for s != "" {
		before := s
		s = strings.TrimLeftFunc(s, isAckTrimLeadingRune)
		if rest, ok := trimLeadingAtTag(s); ok {
			s = strings.TrimSpace(rest)
			continue
		}
		if rest, ok := trimLeadingSlotPlaceholder(s); ok {
			s = strings.TrimSpace(rest)
			continue
		}
		if rest, ok := trimLeadingAtMention(s); ok {
			s = strings.TrimSpace(rest)
			continue
		}
		s = strings.TrimRightFunc(s, isAckTrimTrailingRune)
		if rest, ok := trimTrailingAtTag(s); ok {
			s = strings.TrimSpace(rest)
			continue
		}
		if rest, ok := trimTrailingSlotPlaceholder(s); ok {
			s = strings.TrimSpace(rest)
			continue
		}
		if rest, ok := trimTrailingAtMention(s); ok {
			s = strings.TrimSpace(rest)
			continue
		}
		if s == before {
			break
		}
	}
	return strings.TrimSpace(s)
}

func isAckTrimLeadingRune(r rune) bool {
	return unicode.IsSpace(r) || isAckEmojiRune(r) || r == ',' || r == '，' || r == ':' || r == '：' || r == '、'
}

func isAckTrimTrailingRune(r rune) bool {
	return unicode.IsSpace(r) || isAckEmojiRune(r)
}

func isAckEmojiRune(r rune) bool {
	if r == 0xFE0F || r == 0xFE0E || r == 0x200D || r == 0x20E3 {
		return true
	}
	if (r >= 0x1F300 && r <= 0x1FAFF) || (r >= 0x2600 && r <= 0x27BF) || (r >= 0x1F1E6 && r <= 0x1F1FF) {
		return true
	}
	return unicode.Is(unicode.So, r)
}

// asciiLower folds only ASCII A-Z to a-z so byte indices remain 1:1 identical with s
// (avoiding UTF-8 byte-length expansion/contraction from Unicode case folding like Ⱥ or İ).
func asciiLower(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			if b.Len() == 0 {
				b.Grow(len(s))
				b.WriteString(s[:i])
			}
			b.WriteByte(c + ('a' - 'A'))
		} else if b.Len() > 0 {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
}

const maxAckAtTagBodyBytes = 128

func trimLeadingAtTag(s string) (string, bool) {
	low := asciiLower(s)
	if !strings.HasPrefix(low, "<at ") {
		return s, false
	}
	gt := strings.IndexByte(low, '>')
	if gt <= 0 || strings.ContainsRune(low[1:gt], '<') {
		return s, false
	}
	endRel := strings.Index(low[gt+1:], "</at>")
	if endRel < 0 || endRel > maxAckAtTagBodyBytes || strings.ContainsRune(low[gt+1:gt+1+endRel], '<') {
		return s, false
	}
	return s[gt+1+endRel+len("</at>"):], true
}

func trimTrailingAtTag(s string) (string, bool) {
	low := asciiLower(s)
	if !strings.HasSuffix(low, "</at>") {
		return s, false
	}
	closeStart := len(low) - len("</at>")
	start := strings.LastIndex(low[:closeStart], "<at ")
	if start < 0 {
		return s, false
	}
	gtRel := strings.IndexByte(low[start:closeStart], '>')
	if gtRel <= 0 {
		return s, false
	}
	gt := start + gtRel
	if strings.ContainsRune(low[start+1:gt], '<') ||
		closeStart-(gt+1) > maxAckAtTagBodyBytes ||
		strings.ContainsRune(low[gt+1:closeStart], '<') {
		return s, false
	}
	return s[:start], true
}

func trimLeadingSlotPlaceholder(s string) (string, bool) {
	if !strings.HasPrefix(s, SlotOpenDelim+"r") {
		return s, false
	}
	end := strings.Index(s, SlotCloseDelim)
	if end < 0 {
		return s, false
	}
	digits := s[len(SlotOpenDelim)+1 : end]
	if digits == "" || !isAllDigits(digits) {
		return s, false
	}
	return s[end+len(SlotCloseDelim):], true
}

func trimTrailingSlotPlaceholder(s string) (string, bool) {
	if !strings.HasSuffix(s, SlotCloseDelim) {
		return s, false
	}
	start := strings.LastIndex(s, SlotOpenDelim+"r")
	if start < 0 {
		return s, false
	}
	digits := s[start+len(SlotOpenDelim)+1 : len(s)-len(SlotCloseDelim)]
	if digits == "" || !isAllDigits(digits) {
		return s, false
	}
	return s[:start], true
}

func isASCIIHandleByte(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
		c == '.' || c == '_' || c == '-'
}

func isAtMentionBoundary(r rune) bool {
	return unicode.IsSpace(r) || r == ',' || r == '，' || r == ':' || r == '：' || r == '、' || r == '!' || r == '！' || r == '.' || r == '。'
}

func trimLeadingAtMention(s string) (string, bool) {
	if !strings.HasPrefix(s, "@") && !strings.HasPrefix(s, "＠") {
		return s, false
	}
	_, prefixLen := utf8.DecodeRuneInString(s)
	rest := s[prefixLen:]
	if rest == "" {
		return s, false
	}
	first, _ := utf8.DecodeRuneInString(rest)
	i := 0
	switch {
	case first < utf8.RuneSelf && isASCIIHandleByte(byte(first)):
		for i < len(rest) && isASCIIHandleByte(rest[i]) {
			i++
		}
		if i == 0 || i > 32 {
			return s, false
		}
	case unicode.Is(unicode.Han, first):
		hanCount := 0
		for i < len(rest) {
			r, size := utf8.DecodeRuneInString(rest[i:])
			if !unicode.Is(unicode.Han, r) {
				break
			}
			hanCount++
			if hanCount > 4 {
				return s, false
			}
			i += size
		}
	default:
		return s, false
	}
	if i < len(rest) {
		nextR, _ := utf8.DecodeRuneInString(rest[i:])
		if !isAtMentionBoundary(nextR) {
			return s, false
		}
	}
	return rest[i:], true
}

func trimTrailingAtMention(s string) (string, bool) {
	idx := strings.LastIndexAny(s, "@＠")
	if idx <= 0 {
		return s, false
	}
	prev, _ := utf8.DecodeLastRuneInString(s[:idx])
	if !unicode.IsSpace(prev) && prev != ',' && prev != '，' && prev != '、' {
		return s, false
	}
	_, prefixLen := utf8.DecodeRuneInString(s[idx:])
	tail := s[idx+prefixLen:]
	if tail == "" || strings.ContainsAny(tail, " \t\n,，:：、!！.。?？;；") {
		return s, false
	}
	first, _ := utf8.DecodeRuneInString(tail)
	switch {
	case first < utf8.RuneSelf && isASCIIHandleByte(byte(first)):
		if len(tail) > 32 {
			return s, false
		}
		for i := 0; i < len(tail); i++ {
			if !isASCIIHandleByte(tail[i]) {
				return s, false
			}
		}
	case unicode.Is(unicode.Han, first):
		hanCount := 0
		for _, r := range tail {
			if !unicode.Is(unicode.Han, r) {
				return s, false
			}
			hanCount++
			if hanCount > 4 {
				return s, false
			}
		}
	default:
		return s, false
	}
	return s[:idx], true
}

func containsAckTechnicalSymbol(clean string) bool {
	if strings.TrimSpace(clean) == "+1" {
		return false
	}
	if strings.ContainsAny(clean, "`<>{}[]()=/\\_|$@#%^&*") {
		return true
	}
	for _, run := range ExtractASCIIRuns(clean) {
		if _, isAck := trivialAcks[strings.ToLower(strings.TrimSpace(run))]; !isAck {
			return true
		}
	}
	return false
}

func containsAckCommitmentWord(clean string) bool {
	for _, cue := range []string{
		"稍后", "等下", "等会", "回头", "明天", "今晚", "今天", "下周",
		"我来", "我去", "我先", "我看", "我改", "我查", "我跟", "安排", "处理", "跟进", "看下", "看一下",
	} {
		if strings.Contains(clean, cue) {
			return true
		}
	}
	low := strings.ToLower(clean)
	for _, w := range []string{"later", "tomorrow", "tonight", "today", "will", "check", "fix", "update", "send", "follow"} {
		if hasASCIIWord(low, w) {
			return true
		}
	}
	return strings.Contains(low, "i'll")
}

func normalizeAckClause(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || isAckEmojiRune(r) ||
			r == '.' || r == '!' || r == '~' || r == '。' || r == '！' || r == '～' ||
			r == ',' || r == '，' || r == '、' || r == ';' || r == '；'
	})
	return s
}

func splitAckClauses(s string) []string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		switch r {
		case ',', '，', '、', ';', '；', '.', '。', '!', '！', '~', '～':
			return true
		}
		return false
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if norm := normalizeAckClause(p); norm != "" {
			out = append(out, norm)
		}
	}
	return out
}

func isRawCodeOrLogBlock(draft string) bool {
	if ContainsFencedCodeBlock(draft) {
		return true
	}
	lines := strings.Split(draft, "\n")
	nonEmpty := 0
	logOrCmd := 0
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		nonEmpty++
		if looksLikeCommandOrLogLine(line) {
			logOrCmd++
		}
	}
	return nonEmpty >= 3 && logOrCmd*5 >= nonEmpty*4
}

func looksLikeCommandOrLogLine(line string) bool {
	for _, prefix := range []string{
		"$ ", ">>> ", "panic:", "fatal error:", "goroutine ", "Traceback ", "File \"",
		"at ", "Caused by:", "ERROR ", "WARN ", "INFO ", "DEBUG ", "FATAL ",
		"[ERROR]", "[WARN]", "[INFO]", "[DEBUG]", "exit status ",
	} {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	// Timestamp-prefixed log lines (YYYY-MM-DD HH:MM or YYYY-MM-DDTHH:MM).
	if len(line) >= 16 &&
		line[4] == '-' && line[7] == '-' && (line[10] == ' ' || line[10] == 'T') &&
		line[13] == ':' &&
		line[0] >= '0' && line[0] <= '9' && line[1] >= '0' && line[1] <= '9' {
		return true
	}
	return false
}
