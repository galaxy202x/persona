// Package outboundstyle implements outbound-style, the message-surface
// reference consumer of the domain-neutral outbound contract.
//
// It is a deliberately small, real loop rather than a forwarding stub:
//   - Prepare validates and normalizes conversational text and returns a
//     candidate only when something actually changed;
//   - Observe keeps a bounded, in-memory count of delivered messages.
//
// The extension depends only on the public SDK and the standard library. It
// never sends, writes or mutates anything: candidates are suggestions the
// hub validates and adopts through its own write airlock.
package main

import (
	"context"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/outbound-style/engine"
)

const (
	extensionID = "outbound-style"

	surfaceMessage = "message"
	kindSent       = "sent"

	// maxCountedChannels bounds the Observe ledger. Channel values come from
	// the closed neutral vocabulary, but a noisy or future value must not be
	// able to grow the map without limit.
	maxCountedChannels = 64

	// Wire schema bounds from schema/extension/outbound.schema.json so
	// outbound.prepare never returns a schema-invalid candidate.
	wirePrepareTextMaxRunes      = 100000
	wirePrepareModelMaxRunes     = 128
	wirePrepareMaxGuardCodes     = 64
	wirePrepareGuardCodeMaxRunes = 64
	wirePrepareMaxAnnotations    = 64
	maxErrorPurposeRunes         = 64
)

// knownPurposes is the small intent set this skeleton styles. The wire
// vocabulary is open, so an unknown purpose is a validation failure here:
// the hub fails open and keeps the original text. A full style extension
// would treat unknown intents as informational instead.
var knownPurposes = map[string]bool{
	"inform":  true,
	"ask":     true,
	"review":  true,
	"signoff": true,
}

// stats is the extension's bounded, process-local telemetry. It is safe for
// concurrent RPC workers.
type stats struct {
	mu sync.Mutex

	prepareCalls int64
	rewrites     int64
	invalid      int64
	sentTotal    int64
	// sentByChannel counts observed sends per neutral channel.
	sentByChannel map[string]int64
}

func newStats() *stats {
	return &stats{sentByChannel: make(map[string]int64)}
}

// snapshot is a point-in-time copy for tests and future diagnostics.
type snapshot struct {
	PrepareCalls  int64
	Rewrites      int64
	Invalid       int64
	SentTotal     int64
	SentByChannel map[string]int64
}

func (s *stats) snapshot() snapshot {
	if s == nil {
		return snapshot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	byChannel := make(map[string]int64, len(s.sentByChannel))
	for channel, count := range s.sentByChannel {
		byChannel[channel] = count
	}
	return snapshot{
		PrepareCalls:  s.prepareCalls,
		Rewrites:      s.rewrites,
		Invalid:       s.invalid,
		SentTotal:     s.sentTotal,
		SentByChannel: byChannel,
	}
}

func (s *stats) recordPrepare() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.prepareCalls++
	s.mu.Unlock()
}

func (s *stats) recordRewrite() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.rewrites++
	s.mu.Unlock()
}

func (s *stats) recordInvalid() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.invalid++
	s.mu.Unlock()
}

// recordSent adds one observed send. Channel keys are normalized and bounded
// before admission so whitespace, casing, or oversized strings cannot fragment
// or bloat the ledger; the total always advances so the bound never hides
// delivery volume.
func (s *stats) recordSent(channel string) {
	if s == nil {
		return
	}
	norm := engine.ParseChannel(strings.ToLower(channel)).String()
	if norm == "" {
		norm = "generic"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sentByChannel == nil {
		s.sentByChannel = make(map[string]int64)
	}
	s.sentTotal++
	if _, ok := s.sentByChannel[norm]; !ok && len(s.sentByChannel) >= maxCountedChannels {
		return
	}
	s.sentByChannel[norm]++
}

// styleHandler answers outbound.prepare and outbound.observe.
type styleHandler struct {
	stats *stats

	// composer is the migrated full style engine. It is nil in direct unit
	// construction, which keeps the deterministic whitespace-only behavior;
	// Program wires it with the hub-backed model completer.
	composer *engine.Composer
}

// Prepare is the message-surface style step.
func (h *styleHandler) Prepare(ctx context.Context, p wire.OutboundPrepareParams) (wire.OutboundPrepareResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	h.stats.recordPrepare()

	// This extension declares only the message surface. Calls for another
	// surface are routed here only by mistake; answer no candidate rather
	// than rejecting the whole fan-out.
	if p.Surface != surfaceMessage {
		return wire.OutboundPrepareResult{}, nil
	}

	if strings.TrimSpace(p.Text) == "" {
		h.stats.recordInvalid()
		return wire.OutboundPrepareResult{}, &ext.Error{
			Code:    "invalid_params",
			Message: "outbound-style: message text must not be empty",
		}
	}
	purpose := strings.ToLower(strings.TrimSpace(p.Purpose))
	if !knownPurposes[purpose] {
		h.stats.recordInvalid()
		return wire.OutboundPrepareResult{}, &ext.Error{
			Code:    "invalid_params",
			Message: unknownPurposeErrorMessage(p.Purpose),
		}
	}
	p.Purpose = purpose

	normalized := normalizeMessage(p.Text)

	// When the full engine is wired and the request is eligible (external
	// human reader, a configured model, circuit closed, guards pass), use its
	// validated model candidate. Any non-composed outcome (internal audience,
	// unconfigured model, circuit open, guard/length fallback) falls through to
	// the deterministic whitespace baseline below, preserving the exact
	// legacy contract and codes.
	if h.composer != nil {
		if out, ok := h.composeWithEngine(ctx, p); ok {
			return out, nil
		}
	}

	// An empty normalization, text already canonical, or an oversized result
	// beyond the wire text schema bound means no candidate: the hub passes the
	// original through unchanged.
	if normalized == "" || normalized == p.Text || utf8.RuneCountInString(normalized) > wirePrepareTextMaxRunes {
		return wire.OutboundPrepareResult{}, nil
	}

	h.stats.recordRewrite()
	return wire.OutboundPrepareResult{
		Text: normalized,
		Annotations: []wire.OutboundAnnotation{{
			Code:     "style.spacing",
			Severity: "soft",
			Message:  "Normalized surrounding whitespace and repeated spaces.",
		}},
		GuardCodes: []string{"style.whitespace"},
	}, nil
}

// composeWithEngine runs the migrated composer and maps a successful model
// candidate onto the wire result. It returns ok=false for every fail-open
// baseline so Prepare can apply the deterministic whitespace contract.
func (h *styleHandler) composeWithEngine(ctx context.Context, p wire.OutboundPrepareParams) (wire.OutboundPrepareResult, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	m := engineMessage(p)
	pack := engineContextPack(m)

	// Bound the model call to the IM deadline; the composer itself retries
	// zero times.
	callCtx, cancel := context.WithTimeout(ctx, engine.DefaultIMDeadline)
	defer cancel()

	res := h.composer.Compose(callCtx, m, pack)
	if !res.Composed() || utf8.RuneCountInString(res.FinalText()) > wirePrepareTextMaxRunes {
		return wire.OutboundPrepareResult{}, false
	}

	h.stats.recordRewrite()
	return wireComposeResult(res), true
}

// wireComposeResult projects a successful engine result onto the neutral wire
// result, including soft annotations for group-review decision gaps and
// residual agent-dialect terms. Both are advisory only; the hub keeps the
// authoritative airlock re-screen.
func wireComposeResult(res engine.ComposeResult) wire.OutboundPrepareResult {
	out := wire.OutboundPrepareResult{
		Text:       res.FinalText(),
		Model:      boundedRunes(res.Outcome().ModelID(), wirePrepareModelMaxRunes),
		GuardCodes: engineGuardCodes(res.Outcome()),
	}
	if gr := res.GroupReview(); gr.Required() && gr.MissingDecisionAsk() {
		out.Annotations = append(out.Annotations, wire.OutboundAnnotation{
			Code:     "style.group_review",
			Severity: "soft",
			Message:  "The group message may be missing the decision or confirmation recipients need.",
		})
	}
	if res.DialectResidual() {
		out.Annotations = append(out.Annotations, wire.OutboundAnnotation{
			Code:     "style.dialect_residual",
			Severity: "soft",
			Message:  "A flagged internal shorthand may still appear in the rewritten message.",
		})
	}
	if len(out.Annotations) > wirePrepareMaxAnnotations {
		out.Annotations = out.Annotations[:wirePrepareMaxAnnotations]
	}
	return out
}

func boundedRunes(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit])
}

// unknownPurposeErrorMessage formats a safe, single-line, bounded validation
// error without reflecting raw control characters, BiDi overrides, whitespace,
// or oversized untrusted strings back onto the wire.
func unknownPurposeErrorMessage(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxErrorPurposeRunes {
		return "outbound-style: unknown purpose"
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '-' || c == '.' || c == ':' {
			continue
		}
		return "outbound-style: unknown purpose"
	}
	return "outbound-style: unknown purpose " + trimmed
}

// Observe records delivered message events.
func (h *styleHandler) Observe(_ context.Context, ev wire.OutboundObserveParams) error {
	if ev.Surface != surfaceMessage || ev.Kind != kindSent {
		return nil
	}
	h.stats.recordSent(ev.Channel)
	return nil
}

// normalizeMessage applies the skeleton's deterministic style rule: trim
// surrounding whitespace and collapse runs of spaces and tabs into one
// space. Newlines are preserved because they carry paragraph structure.
func normalizeMessage(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	prevSpace := false
	for _, r := range text {
		if r == ' ' || r == '\t' {
			if !prevSpace {
				b.WriteRune(' ')
			}
			prevSpace = true
			continue
		}
		if unicode.IsSpace(r) {
			// Keep line breaks and other layout whitespace as-is, and reset
			// the horizontal collapse state around them.
			b.WriteRune(r)
			prevSpace = false
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}
