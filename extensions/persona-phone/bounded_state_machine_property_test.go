package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const propertySeeds = 16

func propRNG(seed int) *rand.Rand {
	return rand.New(rand.NewPCG(uint64(seed)+1, uint64(seed)*7919+3))
}

func propString(r *rand.Rand, alphabet string, minLen, maxLen int) string {
	n := minLen + r.IntN(maxLen-minLen+1)
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteByte(alphabet[r.IntN(len(alphabet))])
	}
	return b.String()
}

const (
	propAlnum      = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	propLowerAlnum = "abcdefghijklmnopqrstuvwxyz0123456789"
	propHex        = "0123456789abcdef"
)

func TestPropertyURISchemeClassifier(t *testing.T) {
	checked := 0
	blockedSchemes := []string{"taobao", "weixin", "alipay", "meituan", "javascript", "android-app", "snssdk1128", "customx"}
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		payload := propString(r, propAlnum, 8, 24)
		// http/https references stay allowed and never echo payload in an error.
		for _, scheme := range []string{"http", "https", "HTTP", "Https"} {
			text := scheme + "://example.com/path?token=" + payload
			if err := rejectAppURIScheme(text, "goal"); err != nil {
				t.Fatalf("seed %d: rejectAppURIScheme(%q) = %v, want nil", seed, text, err)
			}
			if err := rejectAnyURIScheme(text); err == nil {
				t.Fatalf("seed %d: rejectAnyURIScheme(%q) accepted a scheme", seed, text)
			}
			checked += 2
		}
		// Custom app schemes are blocked and the error never echoes the payload.
		for _, scheme := range blockedSchemes {
			text := "open " + scheme + "://item?id=" + payload
			err := rejectAppURIScheme(text, "goal")
			if !errors.Is(err, errInvalidArgument) {
				t.Fatalf("seed %d: rejectAppURIScheme(%q) = %v, want errInvalidArgument", seed, text, err)
			}
			if strings.Contains(err.Error(), payload) {
				t.Fatalf("seed %d: rejectAppURIScheme leaked payload: %v", seed, err)
			}
			if err := rejectAnyURIScheme(scheme + "://item"); err == nil {
				t.Fatalf("seed %d: rejectAnyURIScheme(%q) accepted", seed, scheme+"://item")
			}
			checked += 2
		}
		// Opaque schemes without // are blocked by the app classifier.
		for _, opaque := range []string{"tel", "sms", "intent", "javascript", "alipays", "wechat"} {
			text := opaque + ":payload-" + payload
			err := rejectAppURIScheme(text, "goal")
			if !errors.Is(err, errInvalidArgument) {
				t.Fatalf("seed %d: rejectAppURIScheme(%q) = %v, want errInvalidArgument", seed, text, err)
			}
			if strings.Contains(err.Error(), payload) {
				t.Fatalf("seed %d: opaque scheme error leaked payload: %v", seed, err)
			}
			checked++
		}
		// Plain app labels and natural text pass both classifiers.
		label := "com.example." + propString(r, propLowerAlnum, 4, 10)
		if err := rejectAppURIScheme("open the "+label+" app", "goal"); err != nil {
			t.Fatalf("seed %d: plain label rejected: %v", seed, err)
		}
		if err := rejectAnyURIScheme(label); err != nil {
			t.Fatalf("seed %d: launch_app label %q rejected: %v", seed, label, err)
		}
		checked += 2
	}
	if checked < propertySeeds*32 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*32)
	}
}

func TestPropertyScrubSecretsEliminatesTokens(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		tokenCount := 2 + r.IntN(3)
		tokens := make([]string, 0, tokenCount+1)
		first := propString(r, propAlnum, 4, 12)
		tokens = append(tokens, first)
		for i := 1; i < tokenCount; i++ {
			tokens = append(tokens, propString(r, propAlnum, 4, 12))
		}
		// Add duplicates and whitespace-padded duplicates; collectScrubTokens dedupes and trims.
		more := append([]string{"  " + first + "  ", ""}, tokens[1:]...)
		collected := collectScrubTokens(first, more...)
		seen := map[string]bool{}
		for i, tok := range collected {
			if tok == "" || strings.TrimSpace(tok) != tok || seen[tok] {
				t.Fatalf("seed %d: invalid collected token %q", seed, tok)
			}
			seen[tok] = true
			if i > 0 && len(collected[i-1]) < len(tok) {
				t.Fatalf("seed %d: tokens not sorted by length desc: %v", seed, collected)
			}
		}
		// Build text by joining tokens with random separators.
		var b strings.Builder
		for _, tok := range tokens {
			b.WriteString(propString(r, propLowerAlnum, 1, 6))
			b.WriteString(tok)
			b.WriteString(propString(r, propLowerAlnum, 1, 6))
		}
		text := b.String()
		out := scrubSecrets(text, collected)
		for _, tok := range collected {
			if strings.Contains(out, tok) {
				t.Fatalf("seed %d: scrubSecrets left token %q in %q", seed, tok, out)
			}
		}
		if !strings.Contains(out, "[redacted]") {
			t.Fatalf("seed %d: scrubSecrets did not insert redaction marker: %q", seed, out)
		}
		if again := scrubSecrets(out, collected); again != out {
			t.Fatalf("seed %d: scrubSecrets is not idempotent", seed)
		}
		if scrubSecrets(text, nil) != text {
			t.Fatalf("seed %d: nil secrets changed text", seed)
		}
		checked++
	}
	if checked < propertySeeds {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds)
	}
}

func TestPropertyClipTextRuneBound(t *testing.T) {
	checked := 0
	pool := []rune{'a', 'Z', '0', ' ', '-', '中', '文', '日', 'é', '😀', '—'}
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		var b strings.Builder
		n := r.IntN(40)
		for i := 0; i < n; i++ {
			b.WriteRune(pool[r.IntN(len(pool))])
		}
		text := b.String()
		limit := 1 + r.IntN(16)
		got := clipText(text, limit)
		inRunes := utf8.RuneCountInString(text)
		if inRunes <= limit {
			if got != text {
				t.Fatalf("seed %d: clipText changed short text %q -> %q", seed, text, got)
			}
		} else {
			if utf8.RuneCountInString(got) != limit {
				t.Fatalf("seed %d: clipText(%d runes, limit %d) produced %d runes", seed, inRunes, limit, utf8.RuneCountInString(got))
			}
			if !strings.HasSuffix(got, "…") {
				t.Fatalf("seed %d: clipped text missing ellipsis: %q", seed, got)
			}
			if !strings.HasPrefix(text, strings.TrimSuffix(got, "…")) {
				t.Fatalf("seed %d: clipped text is not a prefix of the input", seed)
			}
		}
		checked++
	}
	if checked < propertySeeds {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds)
	}
}

func TestPropertyValidDeviceSelector(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		base := propString(r, propAlnum+"_.-", 1, maxDeviceSel)
		padded := "  " + base + "  "
		sel, err := validDeviceSelector(padded)
		if err != nil || sel != base {
			t.Fatalf("seed %d: validDeviceSelector(%q) = (%q, %v), want (%q, nil)", seed, padded, sel, err, base)
		}
		checked++
		// A control character anywhere is rejected.
		bad := base[:len(base)/2] + "\x1b" + base[len(base)/2:]
		if _, err := validDeviceSelector(bad); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("seed %d: control-char selector accepted: %v", seed, err)
		}
		checked++
		// Over-long selector is rejected by rune count.
		long := strings.Repeat("中", maxDeviceSel+1+r.IntN(3))
		if _, err := validDeviceSelector(long); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("seed %d: over-long selector accepted", seed)
		}
		checked++
	}
	if checked < propertySeeds*3 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*3)
	}
}

func TestPropertyValidTextInputBounds(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		words := []string{propString(r, propAlnum, 1, 6), propString(r, propAlnum, 1, 6)}
		sep := []string{" ", "\n", "\t", "\r\n"}[r.IntN(4)]
		text := "  " + words[0] + sep + words[1] + "  "
		trimmed := strings.TrimSpace(text)
		maxChars := utf8.RuneCountInString(trimmed)
		got, err := validTextInput(text, "text", maxChars)
		if err != nil || got != trimmed {
			t.Fatalf("seed %d: validTextInput(%q, %d) = (%q, %v), want (%q, nil)", seed, text, maxChars, got, err, trimmed)
		}
		checked++
		if _, err := validTextInput(text, "text", maxChars-1); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("seed %d: overlong text accepted", seed)
		}
		checked++
		// Control characters other than newline/carriage-return/tab are rejected.
		ctrl := "a" + string([]rune{0, 7, 0x1b, 0x7f, 0x85}[r.IntN(5)]) + "b"
		if _, err := validTextInput(ctrl, "text", 16); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("seed %d: control chars accepted in %q", seed, ctrl)
		}
		checked++
		if _, err := validTextInput("   \n\t ", "text", 16); !errors.Is(err, errInvalidArgument) {
			t.Fatalf("seed %d: blank text accepted", seed)
		}
		checked++
	}
	if checked < propertySeeds*4 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*4)
	}
}

func TestPropertyWriteStoreCommitStateMachine(t *testing.T) {
	type entry struct {
		state string
		key   string
		text  string
	}
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		store := newWriteStore(filepath.Join(t.TempDir(), fmt.Sprintf("receipts-%d.json", seed)))
		model := map[string]entry{}
		fnCalls := 0
		ops := 6 + r.IntN(4)
		for i := 0; i < ops; i++ {
			id := []string{"id_a", "id_b", "id_c"}[r.IntN(3)]
			key := []string{"k1", "k2"}[r.IntN(2)]
			kind := []string{"ok", "refuse", "unknown"}[r.IntN(3)]
			wantText := fmt.Sprintf("seed-%d-op-%d", seed, i)
			callsBefore := fnCalls
			text, err := store.commit(id, key, func() (string, error) {
				fnCalls++
				switch kind {
				case "ok":
					return wantText, nil
				case "refuse":
					return "", errInvalidArgument
				default:
					return "", errUnavailable
				}
			})
			existing, has := model[id]
			if !has {
				if fnCalls != callsBefore+1 {
					t.Fatalf("seed %d op %d: new receipt did not run action", seed, i)
				}
				switch kind {
				case "ok":
					if err != nil || text != wantText {
						t.Fatalf("seed %d op %d: ok commit = (%q, %v)", seed, i, text, err)
					}
					model[id] = entry{state: "done", key: key, text: wantText}
				case "refuse":
					if !errors.Is(err, errInvalidArgument) {
						t.Fatalf("seed %d op %d: refusal commit error = %v", seed, i, err)
					}
					if _, ok := model[id]; ok {
						t.Fatalf("seed %d op %d: model retained refused receipt", seed, i)
					}
				default:
					if err == nil || !strings.Contains(err.Error(), "outcome is unknown") {
						t.Fatalf("seed %d op %d: unknown-outcome commit error = %v", seed, i, err)
					}
					model[id] = entry{state: "pending", key: key}
				}
			} else {
				if fnCalls != callsBefore {
					t.Fatalf("seed %d op %d: existing receipt re-ran action", seed, i)
				}
				if existing.key != key {
					if err == nil || !strings.Contains(err.Error(), "different Persona Phone parameters") {
						t.Fatalf("seed %d op %d: key conflict error = %v", seed, i, err)
					}
				} else if existing.state == "done" {
					if err != nil || text != existing.text {
						t.Fatalf("seed %d op %d: replay = (%q, %v), want (%q, nil)", seed, i, text, err, existing.text)
					}
				} else {
					if err == nil || !strings.Contains(err.Error(), "unknown outcome") {
						t.Fatalf("seed %d op %d: pending replay error = %v", seed, i, err)
					}
				}
			}
			checked++
		}
	}
	if checked < propertySeeds*6 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*6)
	}
}

func propGuardEqual(a, b visualDetourGuard) bool {
	return a.hasLastTap == b.hasLastTap &&
		a.lastX == b.lastX && a.lastY == b.lastY &&
		a.backSinceTap == b.backSinceTap &&
		a.repeatTaps == b.repeatTaps &&
		slices.Equal(a.lastFP.Cells, b.lastFP.Cells)
}

func TestPropertyVisualDetourGuardInvariants(t *testing.T) {
	checked := 0
	fpA := screenshotFingerprint{Cells: []float64{10, 20, 30, 40, 50, 60}}
	fpB := screenshotFingerprint{Cells: []float64{200, 210, 220, 230, 240, 250}}
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		var g visualDetourGuard
		actions := []string{"tap", "wait", "press_back", "scroll", "tap_xy", "inspect_screen", "swipe", "double_tap"}
		for i := 0; i < 12; i++ {
			action := actions[r.IntN(len(actions))]
			x := 100 + r.IntN(60)
			y := 200 + r.IntN(60)
			fp := fpA
			if r.IntN(4) == 0 {
				fp = fpB
			}
			hasPoint := r.IntN(6) != 0
			before := g
			block1 := g.wouldBlock(x, y, fp)
			block2 := g.wouldBlock(x, y, fp)
			if block1 != block2 {
				t.Fatalf("seed %d step %d: wouldBlock is not pure", seed, i)
			}
			if !propGuardEqual(g, before) {
				t.Fatalf("seed %d step %d: wouldBlock mutated guard state", seed, i)
			}
			expectedBlock := g.sameTapContext(x, y, fp) && g.repeatTaps+1 >= hubVisualDetourMaxTaps
			if block1 != expectedBlock {
				t.Fatalf("seed %d step %d: wouldBlock=%t, want %t (repeatTaps=%d)", seed, i, block1, expectedBlock, g.repeatTaps)
			}
			isTap := action == "tap" || action == "tap_xy" || action == "double_tap"
			if isTap && hasPoint && block1 {
				// Production does not call note for a blocked tap; the guard must stay unchanged.
				if !propGuardEqual(g, before) {
					t.Fatalf("seed %d step %d: blocked tap mutated guard state", seed, i)
				}
				checked++
				continue
			}
			prev := g
			g.note(action, x, y, hasPoint, fp)
			switch action {
			case "wait", "inspect_screen":
				if !propGuardEqual(g, prev) {
					t.Fatalf("seed %d step %d: %s mutated guard state", seed, i, action)
				}
			case "press_back":
				if !prev.hasLastTap && !propGuardEqual(g, prev) {
					t.Fatalf("seed %d step %d: back without last tap mutated state", seed, i)
				}
				if prev.hasLastTap && !g.backSinceTap {
					t.Fatalf("seed %d step %d: back did not mark return", seed, i)
				}
			case "scroll", "swipe":
				if !propGuardEqual(g, visualDetourGuard{}) {
					t.Fatalf("seed %d step %d: %s did not reset guard", seed, i, action)
				}
			case "tap", "tap_xy", "double_tap":
				if !hasPoint {
					if !propGuardEqual(g, visualDetourGuard{}) {
						t.Fatalf("seed %d step %d: point-less tap did not reset guard", seed, i)
					}
					break
				}
				wantRepeat := 0
				if prev.sameTapContext(x, y, fp) {
					wantRepeat = prev.repeatTaps + 1
				}
				if g.repeatTaps != wantRepeat || !g.hasLastTap || g.backSinceTap ||
					g.lastX != x || g.lastY != y || !slices.Equal(g.lastFP.Cells, fp.Cells) {
					t.Fatalf("seed %d step %d: accepted tap state = %+v, want repeatTaps=%d", seed, i, g, wantRepeat)
				}
			}
			checked++
		}
		// Explicit loop: tap -> back -> tap -> wouldBlock true, then tap twice tolerated.
		var loop visualDetourGuard
		loop.note("tap", 100, 100, true, fpA)
		if loop.wouldBlock(100, 100, fpA) {
			t.Fatal("first tap must not be blocked")
		}
		loop.note("press_back", 0, 0, false, fpA)
		if loop.wouldBlock(100, 100, fpA) {
			t.Fatal("second tap after back must be tolerated")
		}
		loop.note("tap", 100, 100, true, fpA)
		loop.note("press_back", 0, 0, false, fpA)
		if !loop.wouldBlock(100, 100, fpA) {
			t.Fatal("third identical tap after back must be blocked")
		}
		loop.reset()
		if !propGuardEqual(loop, visualDetourGuard{}) {
			t.Fatal("reset did not clear guard")
		}
		checked++
	}
	if checked < propertySeeds*13 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*13)
	}
}

func TestPropertyFingerprintsNearIdentical(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		n := 4 + r.IntN(12)
		a := make([]float64, n)
		b := make([]float64, n)
		for i := range a {
			base := float64(r.IntN(200))
			a[i] = base
			b[i] = base + float64(r.IntN(3)) - 1
		}
		fa := screenshotFingerprint{Cells: a}
		fb := screenshotFingerprint{Cells: b}
		if !fingerprintsNearIdentical(fa, fa) {
			t.Fatalf("seed %d: fingerprint not reflexive", seed)
		}
		checked++
		if fingerprintsNearIdentical(fa, fb) != fingerprintsNearIdentical(fb, fa) {
			t.Fatalf("seed %d: fingerprintsNearIdentical is not symmetric", seed)
		}
		checked++
		if !fingerprintsNearIdentical(fa, fb) {
			t.Fatalf("seed %d: minor per-cell drift reported as different screen", seed)
		}
		checked++
		if fingerprintsNearIdentical(fa, screenshotFingerprint{Cells: a[:n-1]}) {
			t.Fatalf("seed %d: length mismatch reported near-identical", seed)
		}
		checked++
		if fingerprintsNearIdentical(screenshotFingerprint{}, fa) || fingerprintsNearIdentical(fa, screenshotFingerprint{}) {
			t.Fatalf("seed %d: empty fingerprint reported near-identical", seed)
		}
		checked += 2
		// A large uniform change is never near-identical.
		far := make([]float64, n)
		for i := range far {
			far[i] = a[i] + 80
		}
		if fingerprintsNearIdentical(fa, screenshotFingerprint{Cells: far}) {
			t.Fatalf("seed %d: far fingerprint reported near-identical", seed)
		}
		checked++
	}
	if checked < propertySeeds*7 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*7)
	}
}

func TestPropertyDetectStagnationWarning(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		hash := int64(100 + r.IntN(50))
		if got := detectStagnationWarning(nil, hash); got != "" {
			t.Fatalf("seed %d: empty history warning = %q", seed, got)
		}
		if got := detectStagnationWarning([]hubStepRecord{{Step: 1, UIHash: hash, Action: "tap", Target: "@e1", OK: true}}, hash); got != "" {
			t.Fatalf("seed %d: single step warning = %q", seed, got)
		}
		checked += 2

		same := []hubStepRecord{
			{Step: 1, UIHash: hash, Action: "tap", Target: "@e1", OK: true},
			{Step: 2, UIHash: hash, Action: "tap", Target: "@e1", OK: true},
		}
		if got := detectStagnationWarning(same, hash); !strings.HasPrefix(got, "STAGNATION WARNING:") {
			t.Fatalf("seed %d: unchanged hash warning = %q", seed, got)
		}
		checked++

		diffHash := []hubStepRecord{
			{Step: 1, UIHash: hash + 1, Action: "tap", Target: "@e1", OK: false},
			{Step: 2, UIHash: hash + 2, Action: "tap", Target: "@e1", OK: false},
		}
		if got := detectStagnationWarning(diffHash, hash+3); !strings.HasPrefix(got, "REPEATED ACTION WARNING:") {
			t.Fatalf("seed %d: repeated failed action warning = %q", seed, got)
		}
		checked++

		scrollProgress := []hubStepRecord{
			{Step: 1, UIHash: hash + 1, Action: "scroll", Target: "list", OK: true},
			{Step: 2, UIHash: hash + 2, Action: "scroll", Target: "list", OK: true},
		}
		if got := detectStagnationWarning(scrollProgress, hash+3); got != "" {
			t.Fatalf("seed %d: progressing scroll warned: %q", seed, got)
		}
		checked++

		tapProgress := []hubStepRecord{
			{Step: 1, UIHash: hash + 1, Action: "tap", Target: "@e1", OK: true},
			{Step: 2, UIHash: hash + 2, Action: "tap", Target: "@e1", OK: true},
		}
		if got := detectStagnationWarning(tapProgress, hash+3); !strings.HasPrefix(got, "REPEATED ACTION WARNING:") {
			t.Fatalf("seed %d: repeated tap warning = %q", seed, got)
		}
		checked++
	}
	if checked < propertySeeds*6 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*6)
	}
}

func TestPropertyTrimHubHistoryAndStripImages(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		n := 1 + r.IntN(10)
		history := make([]wire.ModelMessage, 0, n)
		for i := 0; i < n; i++ {
			role := wire.ModelRoleUser
			if i%2 == 1 {
				role = wire.ModelRoleAssistant
			}
			msg := wire.ModelMessage{Role: role, Content: fmt.Sprintf("content-%d", i)}
			if i%3 == 0 {
				msg.Parts = []wire.ModelContentPart{
					{Type: wire.ModelContentPartTypeText, Text: fmt.Sprintf("part-%d", i)},
					{Type: wire.ModelContentPartTypeImage, MimeType: "image/png", ImageBase64: "BASE64IMG"},
				}
			}
			history = append(history, msg)
		}
		stripped := stripHistoryImages(append([]wire.ModelMessage(nil), history...))
		if len(stripped) != len(history) {
			t.Fatalf("seed %d: strip changed message count %d -> %d", seed, len(history), len(stripped))
		}
		for i, msg := range stripped {
			if len(msg.Parts) != 0 {
				t.Fatalf("seed %d: message %d still has parts", seed, i)
			}
			if strings.Contains(msg.Content, "BASE64IMG") {
				t.Fatalf("seed %d: message %d still contains image data", seed, i)
			}
			wantContent := fmt.Sprintf("content-%d", i)
			if i%3 == 0 {
				wantContent += fmt.Sprintf("\npart-%d", i)
			}
			if msg.Content != wantContent {
				t.Fatalf("seed %d: message %d content = %q, want %q", seed, i, msg.Content, wantContent)
			}
			if msg.Role != history[i].Role {
				t.Fatalf("seed %d: message %d role = %q, want %q", seed, i, msg.Role, history[i].Role)
			}
		}
		if again := stripHistoryImages(append([]wire.ModelMessage(nil), stripped...)); fmt.Sprint(again) != fmt.Sprint(stripped) {
			t.Fatalf("seed %d: stripHistoryImages is not idempotent", seed)
		}
		checked += 2

		maxMsgs := 1 + r.IntN(6)
		trimmed := trimHubHistory(append([]wire.ModelMessage(nil), history...), maxMsgs)
		start := 0
		if maxMsgs > 0 && len(history) > maxMsgs {
			start = len(history) - maxMsgs
		}
		if start < len(history) && history[start].Role != wire.ModelRoleUser {
			start++
		}
		wantTrimmed := history[start:]
		if len(trimmed) != len(wantTrimmed) {
			t.Fatalf("seed %d: trim returned %d messages, want %d (max %d)", seed, len(trimmed), len(wantTrimmed), maxMsgs)
		}
		for i, msg := range trimmed {
			wantIndex := start + i
			wantContent := fmt.Sprintf("content-%d", wantIndex)
			if wantIndex%3 == 0 {
				wantContent += fmt.Sprintf("\npart-%d", wantIndex)
			}
			if msg.Role != history[wantIndex].Role || msg.Content != wantContent || len(msg.Parts) != 0 {
				t.Fatalf("seed %d: trimmed[%d] = %+v, want role=%q content=%q without parts", seed, i, msg, history[wantIndex].Role, wantContent)
			}
		}
		trimmedAgain := trimHubHistory(append([]wire.ModelMessage(nil), trimmed...), maxMsgs)
		if len(trimmedAgain) != len(trimmed) {
			t.Fatalf("seed %d: trim is not idempotent: %d vs %d", seed, len(trimmed), len(trimmedAgain))
		}
		checked += 2
	}
	if checked < propertySeeds*4 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*4)
	}
}

func TestPropertyAppendStepRecordBound(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		initial := r.IntN(6)
		records := make([]hubStepRecord, initial)
		for i := range records {
			records[i] = hubStepRecord{Step: i, UIHash: int64(i), Action: "tap", Target: "@e1", OK: true}
		}
		maxLen := 1 + r.IntN(8)
		rec := hubStepRecord{Step: initial, UIHash: int64(initial + 100), Action: "finish", Target: "done", OK: true}
		got := appendStepRecord(records, rec, maxLen)
		wantLen := initial + 1
		if wantLen > maxLen {
			wantLen = maxLen
		}
		if len(got) != wantLen {
			t.Fatalf("seed %d: appendStepRecord len=%d, want %d", seed, len(got), wantLen)
		}
		if got[len(got)-1] != rec {
			t.Fatalf("seed %d: appended record not last: %+v", seed, got[len(got)-1])
		}
		if len(got) > 1 && got[len(got)-2] != records[len(records)-1] {
			t.Fatalf("seed %d: previous record not preserved", seed)
		}
		checked++
	}
	if checked < propertySeeds {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds)
	}
}

func TestPropertyMapScrollDistanceToSwipeBounds(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		w := 320 + r.IntN(1200)
		h := 800 + r.IntN(2000)
		obs := screenObserveResponse{Width: w, Height: h}
		useRef := r.IntN(2) == 0
		ref := ""
		left, top, right, bottom := 0, 0, w, h
		if useRef {
			top = r.IntN(h / 2)
			bottom = top + 300 + r.IntN(h-top-300+1)
			left = r.IntN(w / 4)
			right = left + 100 + r.IntN(w-left-100+1)
			obs.Elements = []screenElement{{Ref: "@list", Bounds: []int{left, top, right, bottom}, Scrollable: true}}
			ref = "@list"
		}
		for _, direction := range []string{"down", "up"} {
			for _, distance := range []string{"short", "long"} {
				action, params := mapScrollDistanceToSwipe(direction, distance, ref, obs)
				if action != "swipe" {
					t.Fatalf("seed %d: action=%q, want swipe", seed, action)
				}
				x1, _ := intParam(params, "x1")
				y1, _ := intParam(params, "y1")
				x2, _ := intParam(params, "x2")
				y2, _ := intParam(params, "y2")
				dur, _ := intParam(params, "duration_ms")
				if x1 != x2 || x1 < 0 || x1 > w || y1 < 0 || y1 > h || y2 < 0 || y2 > h {
					t.Fatalf("seed %d: swipe coords out of bounds: %v (w=%d h=%d)", seed, params, w, h)
				}
				wantDur := 260
				startFrac, endFrac := 0.875, 0.125
				if distance == "short" {
					wantDur = 360
					startFrac, endFrac = 0.65, 0.35
				}
				if dur != wantDur {
					t.Fatalf("seed %d: duration=%d, want %d", seed, dur, wantDur)
				}
				wantX := w / 2
				wantTop, wantBottom := 0, h
				if useRef {
					wantX = (left + right) / 2
					wantTop, wantBottom = top, bottom
				}
				spanH := wantBottom - wantTop
				wantY1 := wantTop + int(math.Round(float64(spanH)*startFrac))
				wantY2 := wantTop + int(math.Round(float64(spanH)*endFrac))
				if direction == "up" {
					wantY1, wantY2 = wantY2, wantY1
				}
				if x1 != wantX || y1 != wantY1 || y2 != wantY2 {
					t.Fatalf("seed %d: swipe(%s,%s) coords = (%d,%d->%d), want (%d,%d->%d)", seed, direction, distance, x1, y1, y2, wantX, wantY1, wantY2)
				}
				_, downParams := mapScrollDistanceToSwipe("down", distance, ref, obs)
				_, upParams := mapScrollDistanceToSwipe("up", distance, ref, obs)
				dy1, _ := intParam(downParams, "y1")
				dy2, _ := intParam(downParams, "y2")
				uy1, _ := intParam(upParams, "y1")
				uy2, _ := intParam(upParams, "y2")
				if dy1 <= dy2 {
					t.Fatalf("seed %d: down swipe y1=%d must exceed y2=%d", seed, dy1, dy2)
				}
				if uy1 != dy2 || uy2 != dy1 {
					t.Fatalf("seed %d: up swipe did not flip down coordinates", seed)
				}
				if direction == "down" && (y1 != dy1 || y2 != dy2) {
					t.Fatalf("seed %d: inconsistent down swipe", seed)
				}
				checked += 2
			}
		}
	}
	if checked < propertySeeds*8 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*8)
	}
}

func TestPropertyNormalizeActionParamsRefSynthesis(t *testing.T) {
	checked := 0
	obs := screenObserveResponse{
		Width: 1080, Height: 2400,
		Elements: []screenElement{
			{Ref: "@e1", Name: "Button", Bounds: []int{0, 0, 200, 200}, CenterX: 100, CenterY: 100, Clickable: true},
			{Ref: "@e2", Name: "Search", Bounds: []int{0, 300, 400, 460}, CenterX: 200, CenterY: 380, Editable: true, Focused: true},
			{Ref: "@e3", Name: "Field", Bounds: []int{0, 600, 400, 760}, CenterX: 200, CenterY: 680, Editable: true},
			{Ref: "@e4", Name: "Secret", Bounds: []int{0, 900, 400, 1060}, CenterX: 200, CenterY: 980, Editable: true, Focused: false, Secret: true},
		},
	}
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		// Case-insensitive ref normalization.
		refVariant := []string{"@e1", "E1", " e1 ", "@E1"}[r.IntN(4)]
		params := normalizeActionParams("tap", map[string]any{"ref": refVariant}, obs)
		if params["ref"] != "@e1" {
			t.Fatalf("seed %d: ref %q normalized to %v, want @e1", seed, refVariant, params["ref"])
		}
		checked++
		// Tap by coordinates inside @e1 resolves the ref and drops x/y.
		params = normalizeActionParams("tap", map[string]any{"x": 80 + r.IntN(40), "y": 80 + r.IntN(40)}, obs)
		if params["ref"] != "@e1" {
			t.Fatalf("seed %d: point tap ref = %v, want @e1", seed, params["ref"])
		}
		if _, hasX := params["x"]; hasX {
			t.Fatalf("seed %d: point tap kept x after ref resolution", seed)
		}
		if _, hasY := params["y"]; hasY {
			t.Fatalf("seed %d: point tap kept y after ref resolution", seed)
		}
		checked++
		// Inline @eN token in narration/text is extracted for tap.
		params = normalizeActionParams("tap", map[string]any{"narration": "tap the @e1 button now"}, obs)
		if params["ref"] != "@e1" {
			t.Fatalf("seed %d: inline ref not extracted: %v", seed, params["ref"])
		}
		checked++
		// input_text without ref uses the single focused editable.
		params = normalizeActionParams("input_text", map[string]any{"text": "hello"}, obs)
		if params["ref"] != "@e2" {
			t.Fatalf("seed %d: input_text synthesized ref = %v, want @e2", seed, params["ref"])
		}
		checked++
		// fill_verification_code without ref uses the single editable when unfocused.
		singleEditable := screenObserveResponse{Width: 1080, Height: 2400, Elements: []screenElement{
			{Ref: "@e9", Editable: true},
		}}
		params = normalizeActionParams("fill_verification_code", map[string]any{"text": "123456"}, singleEditable)
		if params["ref"] != "@e9" {
			t.Fatalf("seed %d: fill_verification_code synthesized ref = %v, want @e9", seed, params["ref"])
		}
		checked++
		// Explicit stale ref is binding and never replaced.
		params = normalizeActionParams("input_text", map[string]any{"ref": "@stale", "text": "x"}, obs)
		if params["ref"] != "@stale" {
			t.Fatalf("seed %d: explicit stale ref replaced with %v", seed, params["ref"])
		}
		checked++
	}
	if checked < propertySeeds*6 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*6)
	}
}

func TestPropertyBuildDiscoveredAndResolveDevices(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		count := 2 + r.IntN(4)
		raw := make([]wire.DeviceRelayDevice, 0, count+2)
		raw = append(raw, wire.DeviceRelayDevice{DeviceID: "wrong_channel", Channel: "other_channel"})
		raw = append(raw, wire.DeviceRelayDevice{DeviceID: "bad id!", Channel: phoneControlChannel})
		ids := make([]string, 0, count)
		for i := 0; i < count; i++ {
			id := fmt.Sprintf("dev_%d_%s", i, propString(r, propLowerAlnum, 3, 6))
			ids = append(ids, id)
			raw = append(raw, sampleDevice(id, fmt.Sprintf("Phone %d", i), fmt.Sprintf("MODEL-%d", i), i == 0, true))
		}
		// Duplicate of the first valid device must be ignored.
		raw = append(raw, sampleDevice(ids[0], "Duplicate", "DUP", false, true))

		defaultSel := ids[r.IntN(len(ids))]
		devices := buildDiscoveredDevices(raw, defaultSel)
		if len(devices) != count {
			t.Fatalf("seed %d: discovered %d devices, want %d", seed, len(devices), count)
		}
		seen := map[string]bool{}
		for i, d := range devices {
			if seen[d.id] {
				t.Fatalf("seed %d: duplicate device id %q", seed, d.id)
			}
			seen[d.id] = true
			if d.index != i+1 {
				t.Fatalf("seed %d: device %d index = %d", seed, i, d.index)
			}
		}
		if devices[0].id != defaultSel || !devices[0].defaultDev {
			t.Fatalf("seed %d: default %q not promoted to front (front=%q default=%t)", seed, defaultSel, devices[0].id, devices[0].defaultDev)
		}
		checked += 2

		if _, err := resolveDeviceFromList(nil, ""); !errors.Is(err, errNoDevices) {
			t.Fatalf("seed %d: empty list error = %v, want errNoDevices", seed, err)
		}
		got, err := resolveDeviceFromList(devices, strings.ToUpper(ids[0]))
		if err != nil || got.id != ids[0] {
			t.Fatalf("seed %d: id resolve = (%q, %v), want %q", seed, got.id, err, ids[0])
		}
		idx := 1 + r.IntN(len(devices))
		got, err = resolveDeviceFromList(devices, fmt.Sprintf("%d", idx))
		if err != nil || got.index != idx {
			t.Fatalf("seed %d: index resolve %d = (%d, %v)", seed, idx, got.index, err)
		}
		def, err := resolveDeviceFromList(devices, "default")
		if err != nil || !def.defaultDev {
			t.Fatalf("seed %d: default resolve = (%q, %v)", seed, def.id, err)
		}
		prim, err := resolveDeviceFromList(devices, "primary")
		if err != nil || !prim.primary {
			t.Fatalf("seed %d: primary resolve = (%q, %v)", seed, prim.id, err)
		}
		if _, err := resolveDeviceFromList(devices, "no-such-device-xyz"); !errors.Is(err, errDeviceNotFound) {
			t.Fatalf("seed %d: unknown selector error = %v, want errDeviceNotFound", seed, err)
		}
		checked += 5
	}
	if checked < propertySeeds*7 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*7)
	}
}

func TestPropertyParseHubPlannedActionCodec(t *testing.T) {
	checked := 0
	actions := []string{"tap", "input_text", "finish", "scroll", "tap_xy"}
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		action := actions[r.IntN(len(actions))]
		messy := []string{" " + strings.ToUpper(action) + " ", action + "\t", "\n" + action}[r.IntN(3)]
		answer := propString(r, propAlnum, 2, 8)
		planned, err := parseHubPlannedAction(wire.ModelCompleteResult{
			JSON: mustJSON(map[string]any{"action": messy, "answer": answer}),
		})
		if err != nil || planned.Action != action || planned.Answer != answer {
			t.Fatalf("seed %d: parsed = (%+v, %v), want action %q", seed, planned, err, action)
		}
		checked++
		// Text fallback extracts the JSON object from surrounding prose.
		payload := mustJSON(map[string]any{"action": action, "narration": answer})
		planned, err = parseHubPlannedAction(wire.ModelCompleteResult{
			Text: "thinking... " + string(payload) + " done",
		})
		if err != nil || planned.Action != action || planned.Narration != answer {
			t.Fatalf("seed %d: text fallback = (%+v, %v)", seed, planned, err)
		}
		checked++
		if _, err := parseHubPlannedAction(wire.ModelCompleteResult{JSON: json.RawMessage(`{"text":"x"}`)}); err == nil || !strings.Contains(err.Error(), "missing required field 'action'") {
			t.Fatalf("seed %d: missing action error = %v", seed, err)
		}
		if _, err := parseHubPlannedAction(wire.ModelCompleteResult{JSON: json.RawMessage(`{"action":`)}); err == nil || !strings.Contains(err.Error(), "invalid action JSON") {
			t.Fatalf("seed %d: invalid JSON error = %v", seed, err)
		}
		if _, err := parseHubPlannedAction(wire.ModelCompleteResult{}); err == nil || !strings.Contains(err.Error(), "empty action payload") {
			t.Fatalf("seed %d: empty payload error = %v", seed, err)
		}
		checked += 3
	}
	if checked < propertySeeds*5 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*5)
	}
}

func TestPropertyPrepareVisionAttachmentAndMagic(t *testing.T) {
	checked := 0
	maxB64 := base64.StdEncoding.EncodedLen(hubVisionMaxImageBytes) + 4
	oversized := strings.Repeat("A", maxB64+8)
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		type magicCase struct {
			mime  string
			magic []byte
		}
		cases := []magicCase{
			{"image/jpeg", []byte{0xFF, 0xD8, 0xFF}},
			{"image/png", []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}},
			{"image/gif", []byte("GIF87a")},
			{"image/gif", []byte("GIF89a")},
			{"image/webp", append(append([]byte("RIFF"), []byte{0, 0, 0, 0}...), []byte("WEBP")...)},
		}
		mc := cases[r.IntN(len(cases))]
		body := []byte(propString(r, propAlnum, 1, 64))
		data := append(append([]byte(nil), mc.magic...), body...)
		b64 := base64.StdEncoding.EncodeToString(data)
		got, err := prepareVisionAttachment(&screenScreenshot{MimeType: mc.mime, DataBase64: b64})
		if err != nil || got.MimeType != wire.ModelImageMimeType(mc.mime) || got.DecodedBytes != len(data) || got.ImageBase64 != b64 {
			t.Fatalf("seed %d: prepareVisionAttachment(%s) = (%+v, %v)", seed, mc.mime, got, err)
		}
		checked++

		// Wrong mime for the same bytes is rejected.
		wrongMime := "image/jpeg"
		if mc.mime == "image/jpeg" {
			wrongMime = "image/png"
		}
		if _, err := prepareVisionAttachment(&screenScreenshot{MimeType: wrongMime, DataBase64: b64}); err == nil {
			t.Fatalf("seed %d: %s accepted %s bytes", seed, wrongMime, mc.mime)
		}
		checked++

		if _, err := prepareVisionAttachment(&screenScreenshot{MimeType: "image/bmp", DataBase64: b64}); err == nil {
			t.Fatalf("seed %d: unsupported mime accepted", seed)
		}
		checked++

		if _, err := prepareVisionAttachment(nil); err == nil {
			t.Fatalf("seed %d: nil screenshot accepted", seed)
		}
		checked++
		if _, err := prepareVisionAttachment(&screenScreenshot{MimeType: mc.mime, DataBase64: "   "}); err == nil {
			t.Fatalf("seed %d: empty screenshot accepted", seed)
		}
		checked++
		if _, err := prepareVisionAttachment(&screenScreenshot{MimeType: mc.mime, DataBase64: "!!!" + b64}); err == nil {
			t.Fatalf("seed %d: invalid base64 accepted", seed)
		}
		checked++
		err = func() error {
			_, e := prepareVisionAttachment(&screenScreenshot{MimeType: mc.mime, DataBase64: oversized})
			return e
		}()
		wantCapMsg := fmt.Sprintf("screenshot exceeds %d byte cap", hubVisionMaxImageBytes)
		if err == nil || !strings.Contains(err.Error(), wantCapMsg) || strings.Contains(err.Error(), oversized) {
			t.Fatalf("seed %d: oversized screenshot error = %v, want %q", seed, err, wantCapMsg)
		}
		checked++
	}
	if checked < propertySeeds*7 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*7)
	}
}
