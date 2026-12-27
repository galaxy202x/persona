package memorydream

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type preferenceEvidenceTestHost struct {
	page           Page
	snapshot       Snapshot
	legacyBody     string
	recorded       preferenceEvidenceResult
	legacyInputs   []string
	evidenceInputs []string
	changes        []Change
}

func (h *preferenceEvidenceTestHost) Recent(context.Context, string, string) (Page, error) {
	return h.page, nil
}

func (h *preferenceEvidenceTestHost) Memory(context.Context, string, string) (Snapshot, error) {
	return h.snapshot, nil
}

func (h *preferenceEvidenceTestHost) Generate(_ context.Context, input string) (string, error) {
	h.legacyInputs = append(h.legacyInputs, input)
	return h.legacyBody, nil
}

func (h *preferenceEvidenceTestHost) GenerateEvidence(_ context.Context, input string) (preferenceEvidenceResult, error) {
	h.evidenceInputs = append(h.evidenceInputs, input)
	return h.recorded, nil
}

func (*preferenceEvidenceTestHost) CanWrite(context.Context, string, string) bool { return true }

func (h *preferenceEvidenceTestHost) Apply(_ context.Context, _ Run, change Change, _ bool) (WriteState, error) {
	h.changes = append(h.changes, change)
	return Applied, nil
}

func (*preferenceEvidenceTestHost) Message(item proto.Item) (string, bool) {
	return preferenceMessage(item)
}
func (*preferenceEvidenceTestHost) Nonce() string      { return "fixed" }
func (*preferenceEvidenceTestHost) Log(string, ...any) {}

func newPreferenceEvidenceHost(items ...proto.Item) *preferenceEvidenceTestHost {
	note := "# Current"
	return &preferenceEvidenceTestHost{
		page: Page{History: "history", Items: items},
		snapshot: Snapshot{
			Note: &note, Body: "- Existing", Index: "index", Transactional: true, Revision: "revision",
		},
	}
}

func preferenceOwnerMessage(seq int, id, text string) proto.Item {
	return proto.Item{Seq: seq, ID: id, Role: "user", Kind: proto.KindText, Text: text}
}

func runPreferenceEvidenceFixture(t *testing.T, h *preferenceEvidenceTestHost, memoryLab, evidence string) preferencesTestStore {
	t.Helper()
	t.Setenv("PERSONA_MEMORYLAB", memoryLab)
	t.Setenv("PERSONA_MEMORYLAB_PREFERENCE_EVIDENCE", evidence)
	store := make(preferencesTestStore)
	preferencesWithEvidenceGate(store, h).Run(t.Context(), "server", "main", "workspace", "default")
	return store
}

func requirePreferenceNoChange(t *testing.T, store preferencesTestStore) {
	t.Helper()
	status, err := At(store).Status(t.Context(), true, "", time.Now())
	if err != nil || status.Last == nil || status.Last.State != dreamNoChange {
		t.Fatalf("last run = %+v, err = %v; want no-change", status.Last, err)
	}
}

func TestPreferenceEvidenceRequiresBothGates(t *testing.T) {
	for _, tc := range []struct {
		name, memoryLab, evidence string
		want                      bool
	}{
		{"default", "", "", false},
		{"memory lab only", "1", "", false},
		{"evidence only", "", "1", false},
		{"non-boolean values", "true", "true", false},
		{"both enabled", "1", "1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_MEMORYLAB", tc.memoryLab)
			t.Setenv("PERSONA_MEMORYLAB_PREFERENCE_EVIDENCE", tc.evidence)
			if got := preferencesWithEvidenceGate(nil, nil).evidence; got != tc.want {
				t.Fatalf("evidence path enabled = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPreferenceEvidenceRejectsClaimsWithoutExactSourceEvidence(t *testing.T) {
	const original = "Every morning, I prefer tea. Please use loose leaf."
	validQuote := preferenceEvidenceQuote{MessageID: "m1", Quote: "I prefer tea."}
	for _, tc := range []struct {
		name  string
		claim preferenceEvidenceClaim
	}{
		{
			name: "fabricated message ID",
			claim: preferenceEvidenceClaim{Preference: "- I prefer tea.", SourceMessageIDs: []string{"invented"},
				Evidence: []preferenceEvidenceQuote{{MessageID: "invented", Quote: "I prefer tea."}}},
		},
		{
			name: "non-verbatim quote",
			claim: preferenceEvidenceClaim{Preference: "- I prefer tea.", SourceMessageIDs: []string{"m1"},
				Evidence: []preferenceEvidenceQuote{{MessageID: "m1", Quote: "I prefer tea, please."}}},
		},
		{
			name: "one listed source lacks evidence",
			claim: preferenceEvidenceClaim{Preference: "- I prefer tea.", SourceMessageIDs: []string{"m1", "m2"},
				Evidence: []preferenceEvidenceQuote{validQuote}},
		},
		{
			name: "evidence is not tied to a listed source",
			claim: preferenceEvidenceClaim{Preference: "- I prefer tea.", SourceMessageIDs: []string{"m1"},
				Evidence: []preferenceEvidenceQuote{{MessageID: "m2", Quote: "I prefer short answers."}}},
		},
		{
			name: "empty quote",
			claim: preferenceEvidenceClaim{Preference: "- I prefer tea.", SourceMessageIDs: []string{"m1"},
				Evidence: []preferenceEvidenceQuote{{MessageID: "m1"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPreferenceEvidenceHost(
				preferenceOwnerMessage(1, "m1", original),
				preferenceOwnerMessage(2, "m2", "I prefer short answers."),
			)
			h.recorded = preferenceEvidenceResult{Claims: []preferenceEvidenceClaim{tc.claim}}
			store := runPreferenceEvidenceFixture(t, h, "1", "1")
			if len(h.changes) != 0 || len(h.evidenceInputs) != 1 || len(h.legacyInputs) != 0 {
				t.Fatalf("writes=%d, evidence calls=%d, legacy calls=%d", len(h.changes), len(h.evidenceInputs), len(h.legacyInputs))
			}
			if got := readPreferenceProgress(t, store).Seq; got != 2 {
				t.Fatalf("checkpoint = %d, want 2", got)
			}
			requirePreferenceNoChange(t, store)
		})
	}
}

func TestPreferenceEvidenceKeepsOnlyValidClaimsFromRecordedResponse(t *testing.T) {
	h := newPreferenceEvidenceHost(
		preferenceOwnerMessage(1, "m1", "Every morning, I prefer tea. Please use loose leaf."),
		preferenceOwnerMessage(2, "m2", "I prefer short answers."),
	)
	h.recorded = preferenceEvidenceResult{Claims: []preferenceEvidenceClaim{
		{Preference: "- I prefer tea.", SourceMessageIDs: []string{"m1"},
			Evidence: []preferenceEvidenceQuote{{MessageID: "m1", Quote: "I prefer tea."}}},
		{Preference: "- I prefer coffee.", SourceMessageIDs: []string{"invented"},
			Evidence: []preferenceEvidenceQuote{{MessageID: "invented", Quote: "I prefer coffee."}}},
		{Preference: "- I prefer short answers.", SourceMessageIDs: []string{"m2"},
			Evidence: []preferenceEvidenceQuote{{MessageID: "m2", Quote: "I prefer concise answers."}}},
	}}
	runPreferenceEvidenceFixture(t, h, "1", "1")
	if len(h.changes) != 1 || len(h.evidenceInputs) != 1 || len(h.legacyInputs) != 0 {
		t.Fatalf("writes=%d, evidence calls=%d, legacy calls=%d", len(h.changes), len(h.evidenceInputs), len(h.legacyInputs))
	}
	change := h.changes[0]
	if change.After != "- Existing\n- I prefer tea." {
		t.Fatalf("written body = %q", change.After)
	}
	wantSources := conversationSources(target{machine: "server", session: "main", assistant: "default"}, []string{"m1"})
	if !reflect.DeepEqual(change.Sources, wantSources) {
		t.Fatalf("sources = %+v, want %+v", change.Sources, wantSources)
	}
	wantInput := `{"current_note":"# Current","memory_index":"index","user_messages":[{"message_id":"m1","text":"Every morning, I prefer tea. Please use loose leaf."},{"message_id":"m2","text":"I prefer short answers."}]}`
	if h.evidenceInputs[0] != wantInput {
		t.Fatalf("model input = %s, want %s", h.evidenceInputs[0], wantInput)
	}
}

func TestPreferenceEvidenceFailsClosedForLegacyMessagesWithoutIDs(t *testing.T) {
	h := newPreferenceEvidenceHost(preferenceOwnerMessage(1, "", "I prefer tea."))
	h.recorded = preferenceEvidenceResult{Claims: []preferenceEvidenceClaim{{
		Preference: "- I prefer tea.", SourceMessageIDs: []string{"m1"},
		Evidence: []preferenceEvidenceQuote{{MessageID: "m1", Quote: "I prefer tea."}},
	}}}
	store := runPreferenceEvidenceFixture(t, h, "1", "1")
	if len(h.changes) != 0 || len(h.evidenceInputs) != 0 || len(h.legacyInputs) != 0 {
		t.Fatalf("writes=%d, evidence calls=%d, legacy calls=%d", len(h.changes), len(h.evidenceInputs), len(h.legacyInputs))
	}
	if got := readPreferenceProgress(t, store).Seq; got != 1 {
		t.Fatalf("checkpoint = %d, want 1", got)
	}
	requirePreferenceNoChange(t, store)
}

func TestPreferenceEvidenceCanReplaceAnExplicitlyContradictedLine(t *testing.T) {
	h := newPreferenceEvidenceHost(preferenceOwnerMessage(1, "m1", "I no longer want the existing choice; I prefer coffee."))
	h.recorded = preferenceEvidenceResult{Claims: []preferenceEvidenceClaim{{
		Preference: "- I prefer coffee.", Replaces: "- Existing", SourceMessageIDs: []string{"m1"},
		Evidence: []preferenceEvidenceQuote{{MessageID: "m1", Quote: "I prefer coffee."}},
	}}}
	runPreferenceEvidenceFixture(t, h, "1", "1")
	if len(h.changes) != 1 || h.changes[0].After != "- I prefer coffee." {
		t.Fatalf("changes = %+v", h.changes)
	}
}

func TestPreferenceEvidenceGateOffPreservesLegacyInputAndWrite(t *testing.T) {
	for _, tc := range []struct{ name, memoryLab, evidence string }{
		{"default", "", ""},
		{"memory lab only", "1", ""},
		{"evidence only", "", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPreferenceEvidenceHost(preferenceOwnerMessage(1, "m1", "I prefer tea."))
			h.legacyBody = "- I prefer tea."
			h.recorded = preferenceEvidenceResult{Claims: []preferenceEvidenceClaim{{
				Preference: "- I prefer coffee.", SourceMessageIDs: []string{"m1"},
				Evidence: []preferenceEvidenceQuote{{MessageID: "m1", Quote: "I prefer tea."}},
			}}}
			runPreferenceEvidenceFixture(t, h, tc.memoryLab, tc.evidence)
			wantInput := `{"current_note":"# Current","memory_index":"index","user_messages":["I prefer tea."]}`
			if len(h.legacyInputs) != 1 || h.legacyInputs[0] != wantInput || len(h.evidenceInputs) != 0 {
				t.Fatalf("legacy inputs = %q, evidence inputs = %q", h.legacyInputs, h.evidenceInputs)
			}
			if len(h.changes) != 1 || h.changes[0].Before != "- Existing" || h.changes[0].After != h.legacyBody {
				t.Fatalf("changes = %+v", h.changes)
			}
		})
	}
}

type recordedPreferenceJSONModel struct {
	response         string
	system, input    string
	maxTokens, calls int
}

func (m *recordedPreferenceJSONModel) JSONMax(_ context.Context, system, input string, maxTokens int, out any) error {
	m.system, m.input, m.maxTokens = system, input, maxTokens
	m.calls++
	return json.Unmarshal([]byte(m.response), out)
}

func TestMemoryDreamGenerationReplaysRecordedJSONWithFixedParameters(t *testing.T) {
	legacy := &recordedPreferenceJSONModel{response: `{"body":"- I prefer tea."}`}
	body, err := generateMemoryDream(t.Context(), legacy, "legacy input")
	if err != nil || body != "- I prefer tea." || legacy.calls != 1 {
		t.Fatalf("body=%q, calls=%d, err=%v", body, legacy.calls, err)
	}
	if legacy.system != prompts.RenderMemoryDream() || legacy.input != "legacy input" || legacy.maxTokens != 1800 {
		t.Fatalf("legacy prompt=%q, input=%q, max tokens=%d", legacy.system, legacy.input, legacy.maxTokens)
	}

	evidence := &recordedPreferenceJSONModel{response: `{"claims":[{"preference":"- I prefer tea.","source_message_ids":["m1"],"evidence":[{"message_id":"m1","quote":"I prefer tea."}]}]}`}
	result, err := generatePreferenceEvidence(t.Context(), evidence, "evidence input")
	if err != nil || evidence.calls != 1 || len(result.Claims) != 1 || result.Claims[0].Preference != "- I prefer tea." {
		t.Fatalf("result=%+v, calls=%d, err=%v", result, evidence.calls, err)
	}
	if evidence.system != prompts.RenderMemoryDreamEvidence() || evidence.input != "evidence input" || evidence.maxTokens != 1800 {
		t.Fatalf("evidence prompt=%q, input=%q, max tokens=%d", evidence.system, evidence.input, evidence.maxTokens)
	}
}

func TestMemoryDreamEvidencePromptRequiresVerbatimSourceEvidence(t *testing.T) {
	prompt := prompts.RenderMemoryDreamEvidence()
	for _, want := range []string{`"source_message_ids"`, `"message_id"`, `"quote"`, "verbatim substring", "original whitespace and punctuation"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt does not contain %q", want)
		}
	}
	if prompt == prompts.RenderMemoryDream() || strings.HasSuffix(prompt, "\n") {
		t.Fatal("evidence prompt must be independent and trim its file's final newline")
	}
}

// TestPreferenceEvidenceExplicitContract verifies that generateEvidence uses the explicit evidenceGen callback
// captured at construction time (never an implicit host type assertion) and handles nil safely under -race.
func TestPreferenceEvidenceExplicitContract(t *testing.T) {
	batch := preferenceMessageBatch{
		messages: []string{"I prefer tea."},
		ids:      []string{"m1"},
		sources:  []preferenceSourceMessage{{ID: "m1", Text: "I prefer tea.", original: "I prefer tea."}},
		seq:      1,
	}
	snapshot := Snapshot{Body: "- Existing", Index: "index"}

	t.Run("PreferencesOn without evidence generator fails closed", func(t *testing.T) {
		h := newPreferenceEvidenceHost(preferenceOwnerMessage(1, "m1", "I prefer tea."))
		h.recorded = preferenceEvidenceResult{Claims: []preferenceEvidenceClaim{{
			Preference: "- I prefer tea.", SourceMessageIDs: []string{"m1"},
			Evidence: []preferenceEvidenceQuote{{MessageID: "m1", Quote: "I prefer tea."}},
		}}}
		p := PreferencesOn(make(preferencesTestStore), h)
		body, ids, err := p.generateEvidence(t.Context(), batch, snapshot)
		if err != nil || body != "" || len(ids) != 0 || len(h.evidenceInputs) != 0 {
			t.Fatalf("without explicit evidence wiring, got body=%q ids=%v err=%v calls=%d", body, ids, err, len(h.evidenceInputs))
		}
	})

	t.Run("concurrent evidence generation under race", func(t *testing.T) {
		t.Setenv("PERSONA_MEMORYLAB", "1")
		t.Setenv("PERSONA_MEMORYLAB_PREFERENCE_EVIDENCE", "1")
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for range 4 {
			wg.Go(func() {
				h := newPreferenceEvidenceHost(preferenceOwnerMessage(1, "m1", "I prefer tea."))
				h.recorded = preferenceEvidenceResult{Claims: []preferenceEvidenceClaim{{
					Preference: "- I prefer tea.", SourceMessageIDs: []string{"m1"},
					Evidence: []preferenceEvidenceQuote{{MessageID: "m1", Quote: "I prefer tea."}},
				}}}
				p := preferencesWithEvidenceGate(make(preferencesTestStore), h)
				body, ids, err := p.generateEvidence(t.Context(), batch, snapshot)
				if err != nil || body != "- Existing\n- I prefer tea." || len(ids) != 1 {
					errs <- err
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent generateEvidence error: %v", err)
		}
	})
}

func preferenceEvidenceSource(id, text string) preferenceSourceMessage {
	return preferenceSourceMessage{ID: id, Text: text, original: text}
}

func preferenceEvidenceClaimFor(preference, replaces, messageID, quote string) preferenceEvidenceClaim {
	return preferenceEvidenceClaim{
		Preference:       preference,
		Replaces:         replaces,
		SourceMessageIDs: []string{messageID},
		Evidence:         []preferenceEvidenceQuote{{MessageID: messageID, Quote: quote}},
	}
}

func preferenceEvidenceSourcesFor(lines []string) []preferenceSourceMessage {
	sources := make([]preferenceSourceMessage, 0, len(lines))
	for i, line := range lines {
		id := fmt.Sprintf("m%d", i+1)
		text := "Owner message contains " + line
		sources = append(sources, preferenceEvidenceSource(id, text))
	}
	return sources
}

func TestPreferenceEvidenceFoldsReplacementIntoExistingLine(t *testing.T) {
	sources := preferenceEvidenceSourcesFor([]string{"- Alpha", "- Beta"})
	for _, tc := range []struct {
		name   string
		before string
		want   string
	}{
		{name: "existing line keeps its position", before: "- Beta\n- Alpha", want: "- Beta"},
		{name: "final newline stays intact", before: "- Beta\n- Alpha\n", want: "- Beta\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claim := preferenceEvidenceClaimFor("- Beta", "- Alpha", "m1", "- Alpha")
			got, ids := applyPreferenceEvidence(tc.before, []preferenceEvidenceClaim{claim}, sources)
			if got != tc.want {
				t.Fatalf("body = %q, want %q", got, tc.want)
			}
			if wantIDs := []string{"m1"}; !reflect.DeepEqual(ids, wantIDs) {
				t.Fatalf("ids = %v, want %v", ids, wantIDs)
			}
		})
	}
}

func TestPreferenceEvidenceValidatesReplacementsAgainstCurrentBody(t *testing.T) {
	sources := preferenceEvidenceSourcesFor([]string{"- Alpha", "- Beta", "- Gamma"})
	claims := []preferenceEvidenceClaim{
		preferenceEvidenceClaimFor("- Beta", "", "m2", "- Beta"),
		preferenceEvidenceClaimFor("- Gamma", "- Beta", "m3", "- Gamma"),
	}
	got, ids := applyPreferenceEvidence("- Alpha", claims, sources)
	if want := "- Alpha\n- Gamma"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
	if wantIDs := []string{"m2", "m3"}; !reflect.DeepEqual(ids, wantIDs) {
		t.Fatalf("ids = %v, want %v", ids, wantIDs)
	}
}

func TestPreferenceEvidenceKeepsFirstClaimWhenTwoClaimsReplaceSameLine(t *testing.T) {
	sources := preferenceEvidenceSourcesFor([]string{"- Alpha", "- Beta", "- Gamma"})
	claims := []preferenceEvidenceClaim{
		preferenceEvidenceClaimFor("- Beta", "- Alpha", "m2", "- Beta"),
		preferenceEvidenceClaimFor("- Gamma", "- Alpha", "m3", "- Gamma"),
	}
	got, ids := applyPreferenceEvidence("- Alpha", claims, sources)
	if want := "- Beta"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
	if wantIDs := []string{"m2"}; !reflect.DeepEqual(ids, wantIDs) {
		t.Fatalf("ids = %v, want %v", ids, wantIDs)
	}
}

func TestPreferenceEvidenceDiscardsIDsWhenBatchReturnsToOriginalBody(t *testing.T) {
	sources := preferenceEvidenceSourcesFor([]string{"- Alpha", "- Beta", "- Gamma"})
	claims := []preferenceEvidenceClaim{
		preferenceEvidenceClaimFor("- Gamma", "", "m3", "- Gamma"),
		preferenceEvidenceClaimFor("- Beta", "- Gamma", "m2", "- Beta"),
	}
	got, ids := applyPreferenceEvidence("- Alpha\n- Beta", claims, sources)
	if got != "" {
		t.Fatalf("body = %q, want empty no-change sentinel", got)
	}
	if len(ids) != 0 {
		t.Fatalf("ids = %v, want none after batch net no change", ids)
	}
}

func TestPreferenceEvidenceHandlesBlankLinesAndWhitespaceOnlyBody(t *testing.T) {
	sources := preferenceEvidenceSourcesFor([]string{"- Alpha", "- Beta"})

	t.Run("blank separator is preserved", func(t *testing.T) {
		claim := preferenceEvidenceClaimFor("- Gamma", "- Alpha", "m1", "- Alpha")
		got, ids := applyPreferenceEvidence("- Alpha\n\n- Beta", []preferenceEvidenceClaim{claim}, sources)
		if want := "- Gamma\n\n- Beta"; got != want {
			t.Fatalf("body = %q, want %q", got, want)
		}
		if wantIDs := []string{"m1"}; !reflect.DeepEqual(ids, wantIDs) {
			t.Fatalf("ids = %v, want %v", ids, wantIDs)
		}
	})

	t.Run("whitespace-only body has no leading empty line", func(t *testing.T) {
		claim := preferenceEvidenceClaimFor("- Beta", "", "m2", "- Beta")
		got, ids := applyPreferenceEvidence("\n   ", []preferenceEvidenceClaim{claim}, sources)
		if want := "- Beta"; got != want {
			t.Fatalf("body = %q, want %q", got, want)
		}
		if wantIDs := []string{"m2"}; !reflect.DeepEqual(ids, wantIDs) {
			t.Fatalf("ids = %v, want %v", ids, wantIDs)
		}
	})
}

func TestPreferenceEvidenceRejectsReplacementWhenCurrentBodyIsEmpty(t *testing.T) {
	sources := preferenceEvidenceSourcesFor([]string{"- Alpha", "- Beta"})
	claim := preferenceEvidenceClaimFor("- Beta", "- Alpha", "m1", "- Alpha")
	got, ids := applyPreferenceEvidence("", []preferenceEvidenceClaim{claim}, sources)
	if got != "" || len(ids) != 0 {
		t.Fatalf("body = %q, ids = %v; want no change", got, ids)
	}
}

func TestPreferenceEvidenceDoesNotAttachIDsToNoOpClaims(t *testing.T) {
	sources := preferenceEvidenceSourcesFor([]string{"- Alpha"})
	for _, tc := range []struct {
		name  string
		claim preferenceEvidenceClaim
	}{
		{name: "same replacement", claim: preferenceEvidenceClaimFor("- Alpha", "- Alpha", "m1", "- Alpha")},
		{name: "existing line add", claim: preferenceEvidenceClaimFor("- Alpha", "", "m1", "- Alpha")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ids := applyPreferenceEvidence("- Alpha", []preferenceEvidenceClaim{tc.claim}, sources)
			if got != "" || len(ids) != 0 {
				t.Fatalf("body = %q, ids = %v; want no change", got, ids)
			}
		})
	}
}

func TestPreferenceEvidenceCapsReturnedSourceIDsAtEight(t *testing.T) {
	const count = 9
	sources := make([]preferenceSourceMessage, 0, count)
	ids := make([]string, 0, count)
	evidence := make([]preferenceEvidenceQuote, 0, count)
	for i := range count {
		id := fmt.Sprintf("m%d", i+1)
		quote := fmt.Sprintf("quote-%d", i+1)
		text := fmt.Sprintf("message %d says %s", i+1, quote)
		sources = append(sources, preferenceEvidenceSource(id, text))
		ids = append(ids, id)
		evidence = append(evidence, preferenceEvidenceQuote{MessageID: id, Quote: quote})
	}
	claim := preferenceEvidenceClaim{
		Preference:       "- New",
		SourceMessageIDs: ids,
		Evidence:         evidence,
	}
	got, returnedIDs := applyPreferenceEvidence("", []preferenceEvidenceClaim{claim}, sources)
	if got != "- New" {
		t.Fatalf("body = %q, want %q", got, "- New")
	}
	if len(returnedIDs) != 8 {
		t.Fatalf("returned %d ids (%v), want 8", len(returnedIDs), returnedIDs)
	}
	for i, id := range returnedIDs {
		if want := fmt.Sprintf("m%d", i+1); id != want {
			t.Fatalf("id[%d] = %q, want %q", i, id, want)
		}
	}
}

func TestRapidPreferenceEvidenceBatchNeverDuplicatesLines(t *testing.T) {
	lines := []string{"- Alpha", "- Beta", "- Gamma", "- Delta"}
	sources := preferenceEvidenceSourcesFor(lines)
	sourceIDs := make([]string, 0, len(sources))
	quotes := make(map[string]string, len(sources))
	for _, source := range sources {
		sourceIDs = append(sourceIDs, source.ID)
		quotes[source.ID] = source.Text[len("Owner message contains "):]
	}

	rapid.Check(t, func(rt *rapid.T) {
		drawn := rapid.SliceOfN(rapid.SampledFrom(lines), 0, len(lines)).Draw(rt, "initial lines")
		initial := make([]string, 0, len(drawn))
		seenInitial := map[string]bool{}
		for _, line := range drawn {
			if !seenInitial[line] {
				seenInitial[line] = true
				initial = append(initial, line)
			}
		}
		before := strings.Join(initial, "\n")

		claimCount := rapid.IntRange(0, 10).Draw(rt, "claim count")
		claims := make([]preferenceEvidenceClaim, 0, claimCount)
		for range claimCount {
			preference := rapid.SampledFrom(lines).Draw(rt, "preference")
			replaces := ""
			if rapid.Bool().Draw(rt, "replaces") {
				replaces = rapid.SampledFrom(lines).Draw(rt, "replaces")
			}
			selectedIDs := rapid.SliceOfNDistinct(
				rapid.SampledFrom(sourceIDs), 1, len(sourceIDs),
				func(id string) string { return id },
			).Draw(rt, "source ids")
			evidence := make([]preferenceEvidenceQuote, 0, len(selectedIDs))
			for _, id := range selectedIDs {
				evidence = append(evidence, preferenceEvidenceQuote{MessageID: id, Quote: quotes[id]})
			}
			claims = append(claims, preferenceEvidenceClaim{
				Preference:       preference,
				Replaces:         replaces,
				SourceMessageIDs: selectedIDs,
				Evidence:         evidence,
			})
		}

		got, gotIDs := applyPreferenceEvidence(before, claims, sources)
		seenOutput := map[string]bool{}
		for _, line := range strings.Split(got, "\n") {
			if line == "" {
				continue
			}
			if seenOutput[line] {
				rt.Fatalf("duplicate preference line %q in %q for claims %+v", line, got, claims)
			}
			seenOutput[line] = true
		}

		wantLines := append([]string(nil), initial...)
		wantIDs := make([]string, 0, 8)
		seenIDs := map[string]bool{}
		for _, claim := range claims {
			changed := false
			if claim.Replaces != "" {
				index := -1
				for i, line := range wantLines {
					if line == claim.Replaces {
						index = i
						break
					}
				}
				if index < 0 || claim.Preference == claim.Replaces {
					continue
				}
				if containsPreferenceLine(wantLines, claim.Preference) {
					wantLines = append(wantLines[:index], wantLines[index+1:]...)
				} else {
					wantLines[index] = claim.Preference
				}
				changed = true
			} else if !containsPreferenceLine(wantLines, claim.Preference) {
				wantLines = append(wantLines, claim.Preference)
				changed = true
			}
			if changed {
				for _, id := range claim.SourceMessageIDs {
					if !seenIDs[id] && len(wantIDs) < 8 {
						seenIDs[id] = true
						wantIDs = append(wantIDs, id)
					}
				}
			}
		}

		want := strings.Join(wantLines, "\n")
		if want == before {
			want = ""
			wantIDs = nil
		}
		if got != want {
			rt.Fatalf("body = %q, want %q; before=%q claims=%+v", got, want, before, claims)
		}
		if !reflect.DeepEqual(gotIDs, wantIDs) {
			rt.Fatalf("ids = %v, want %v; before=%q claims=%+v", gotIDs, wantIDs, before, claims)
		}
	})
}

func containsPreferenceLine(lines []string, want string) bool {
	for _, line := range lines {
		if line == want {
			return true
		}
	}
	return false
}
