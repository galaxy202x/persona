package conversationhistory

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func randomASCII(rt *rapid.T, label string, n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 ._-"
	var b strings.Builder
	for range n {
		b.WriteByte(alphabet[rapid.IntRange(0, len(alphabet)-1).Draw(rt, label)])
	}
	return b.String()
}

// MergeMissingSessions keeps base first, appends only new non-empty extra ids once, never mutates its inputs and is
// idempotent.
func TestMergeMissingSessionsProperties(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "a", ""}
	sawDuplicate, sawEmptySkipped, sawAdded := false, false, false
	{
		base := []proto.Session{{SessionID: "a"}, {SessionID: ""}}
		extra := []proto.Session{{SessionID: "a"}, {SessionID: ""}, {SessionID: "new-fixed"}}
		got := MergeMissingSessions(base, extra)
		want := []proto.Session{{SessionID: "a"}, {SessionID: ""}, {SessionID: "new-fixed"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("deterministic MergeMissingSessions = %+v, want %+v", got, want)
		}
		sawDuplicate, sawEmptySkipped, sawAdded = true, true, true
	}

	rapid.Check(t, func(rt *rapid.T) {
		baseLen := rapid.IntRange(0, 5).Draw(rt, "base_len")
		base := make([]proto.Session, baseLen)
		for i := range base {
			id := rapid.SampledFrom(ids).Draw(rt, "base_id")
			base[i] = proto.Session{SessionID: id, Title: fmt.Sprintf("base-%d", i)}
		}
		extra := []proto.Session{
			{SessionID: "", Title: "empty"},
			{SessionID: "a", Title: "dup-a"},
			{SessionID: "new-fixed", Title: "new-fixed"},
		}
		extraLen := rapid.IntRange(0, 4).Draw(rt, "extra_len")
		for i := range extraLen {
			extra = append(extra, proto.Session{SessionID: rapid.SampledFrom(ids).Draw(rt, "extra_id"), Title: fmt.Sprintf("extra-%d", i)})
		}
		baseCopy := slices.Clone(base)
		extraCopy := slices.Clone(extra)

		want := slices.Clone(base)
		seen := map[string]bool{}
		for _, s := range base {
			if s.SessionID != "" {
				seen[s.SessionID] = true
			}
		}
		for _, s := range extra {
			if s.SessionID == "" {
				continue
			}
			if seen[s.SessionID] {
				sawDuplicate = true
				continue
			}
			seen[s.SessionID] = true
			want = append(want, s)
			if s.SessionID == "new-fixed" {
				sawAdded = true
			}
		}
		got := MergeMissingSessions(base, extra)
		if !reflect.DeepEqual(got, want) {
			rt.Fatalf("MergeMissingSessions = %+v, want %+v", got, want)
		}
		for _, s := range extra {
			if s.SessionID == "" {
				sawEmptySkipped = true
			}
		}
		for i := len(base); i < len(got); i++ {
			if got[i].SessionID == "" {
				rt.Fatalf("MergeMissingSessions appended an empty id: %+v", got)
			}
		}
		if !reflect.DeepEqual(base, baseCopy) || !reflect.DeepEqual(extra, extraCopy) {
			rt.Fatalf("MergeMissingSessions mutated its inputs")
		}
		if again := MergeMissingSessions(got, extra); !reflect.DeepEqual(again, got) {
			rt.Fatalf("MergeMissingSessions is not idempotent: %+v vs %+v", again, got)
		}
		if empty := MergeMissingSessions(got, nil); !reflect.DeepEqual(empty, got) {
			rt.Fatalf("MergeMissingSessions with nil extra = %+v, want %+v", empty, got)
		}
	})
	if !sawDuplicate || !sawAdded || !sawEmptySkipped {
		t.Fatalf("coverage missing: duplicate=%v added=%v empty=%v", sawDuplicate, sawAdded, sawEmptySkipped)
	}
}

// RememberOrigin and RestoreOrigins restore both maps exactly, including keys that did not exist before, for any
// interleaving of additions, replacements and deletions.
func TestRestoreOriginsProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		origins := map[string]string{}
		checked := map[string]bool{}
		for _, id := range []string{"a", "b", "c", "d"} {
			if rapid.Bool().Draw(rt, "has_origin_"+id) {
				origins[id] = randomASCII(rt, "origin_"+id, rapid.IntRange(0, 6).Draw(rt, "olen_"+id))
			}
			if rapid.Bool().Draw(rt, "has_checked_"+id) {
				checked[id] = rapid.Bool().Draw(rt, "checked_"+id)
			}
		}
		wantOrigins := maps.Clone(origins)
		wantChecked := maps.Clone(checked)

		var undos []OriginUndo[string]
		steps := rapid.IntRange(5, 12).Draw(rt, "steps")
		for step := range steps {
			id := rapid.SampledFrom([]string{"a", "b", "c", "d", "missing"}).Draw(rt, fmt.Sprintf("id_%d", step))
			if step < 4 {
				id = []string{"a", "b", "c", "a"}[step]
			}
			undos = append(undos, RememberOrigin(origins, checked, id))
			op := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("op_%d", step))
			if step == 0 {
				op = 0
			} else if step == 1 {
				op = 1
			} else if step == 2 {
				op = 2
			} else if step == 3 {
				op = 3
			}
			switch op {
			case 0:
				origins[id] = randomASCII(rt, fmt.Sprintf("new_%d", step), 3)
				checked[id] = true
			case 1:
				delete(origins, id)
				delete(checked, id)
			case 2:
				origins[id] = randomASCII(rt, fmt.Sprintf("new_%d", step), 3)
				delete(checked, id)
			default:
				delete(origins, id)
				checked[id] = false
			}
		}
		RestoreOrigins(origins, checked, undos)
		if !maps.Equal(origins, wantOrigins) || !maps.Equal(checked, wantChecked) {
			rt.Fatalf("RestoreOrigins = %v / %v, want %v / %v", origins, checked, wantOrigins, wantChecked)
		}
		// Restoring again is harmless.
		RestoreOrigins(origins, checked, undos)
		if !maps.Equal(origins, wantOrigins) || !maps.Equal(checked, wantChecked) {
			rt.Fatalf("second RestoreOrigins changed maps to %v / %v", origins, checked)
		}
	})
	origins := map[string]string{"a": "x"}
	checked := map[string]bool{"a": true}
	RestoreOrigins(origins, checked, nil)
	if !maps.Equal(origins, map[string]string{"a": "x"}) || !maps.Equal(checked, map[string]bool{"a": true}) {
		t.Fatal("RestoreOrigins with no undos changed the maps")
	}
}

// FindOfflineSubagents returns exactly the non-main, non-empty, untitled sessions whose machine reports a subagent,
// and passes each session's own machine to the callback.
func TestFindOfflineSubagentsProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sessionMachine := map[string]string{
			"main":   "m1",
			"":       "m1",
			"titled": "m1",
			"sub":    "m1",
			"plain":  "m2",
		}
		hubTitles := map[string]bool{"titled": true}
		subagents := map[string]bool{"sub": true, "main": true, "titled": true}
		extra := rapid.IntRange(0, 5).Draw(rt, "extra")
		for i := range extra {
			id := fmt.Sprintf("x-%d", i)
			machine := rapid.SampledFrom([]string{"m1", "m2", "m3"}).Draw(rt, fmt.Sprintf("machine_%d", i))
			sessionMachine[id] = machine
			hubTitles[id] = rapid.Bool().Draw(rt, fmt.Sprintf("titled_%d", i))
			subagents[id] = rapid.Bool().Draw(rt, fmt.Sprintf("sub_%d", i))
		}
		seenMachines := map[string]string{}
		hasHubTitle := func(id string) bool { return hubTitles[id] }
		isSubagent := func(_ context.Context, machine, id string) bool {
			seenMachines[id] = machine
			return subagents[id]
		}
		got := FindOfflineSubagents(context.Background(), "main", sessionMachine, hasHubTitle, isSubagent)
		slices.Sort(got)
		var want []string
		for id := range sessionMachine {
			if id == "" || id == "main" || hubTitles[id] || !subagents[id] {
				continue
			}
			want = append(want, id)
			if seenMachines[id] != sessionMachine[id] {
				rt.Fatalf("isSubagent(%q) got machine %q, want %q", id, seenMachines[id], sessionMachine[id])
			}
		}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			rt.Fatalf("FindOfflineSubagents = %v, want %v", got, want)
		}
		if !slices.Contains(got, "sub") {
			rt.Fatalf("FindOfflineSubagents dropped fixed subagent: %v", got)
		}
		if slices.Contains(got, "main") || slices.Contains(got, "titled") || slices.Contains(got, "plain") || slices.Contains(got, "") {
			rt.Fatalf("FindOfflineSubagents included an excluded session: %v", got)
		}
		if nilTitle := FindOfflineSubagents(context.Background(), "main", sessionMachine, nil, isSubagent); !slices.Contains(nilTitle, "titled") {
			rt.Fatalf("nil hasHubTitle = %v, want titled included when it is a subagent", nilTitle)
		}
		if nilSub := FindOfflineSubagents(context.Background(), "main", sessionMachine, hasHubTitle, nil); len(nilSub) != 0 {
			rt.Fatalf("nil isSubagent = %v, want empty", nilSub)
		}
	})
	if got := FindOfflineSubagents(context.Background(), "main", nil, nil, nil); len(got) != 0 {
		t.Fatalf("nil map = %v, want empty", got)
	}
}

func guessOriginInput(rt *rapid.T, kind int) (title, by, inboxRef, taskRef string, hasInbox bool, wantOrigin, wantRef string) {
	byAuto := rapid.SampledFrom([]string{"", TitleAuto, TitlePending, TitleByAssistant, "other"}).Draw(rt, "by")
	switch kind {
	case 0:
		ref := randomASCII(rt, "inbox_ref", rapid.IntRange(1, 8).Draw(rt, "ref_len"))
		return randomASCII(rt, "title", 4), rapid.SampledFrom([]string{"", TitleByTask, TitleByInbox}).Draw(rt, "by0"), ref, "", true, OriginInbox, ref
	case 1:
		ref := randomASCII(rt, "task_ref", rapid.IntRange(1, 8).Draw(rt, "tref_len"))
		return randomASCII(rt, "title", 4), byAuto, "", ref, false, OriginTask, ref
	case 2:
		return randomASCII(rt, "title", 4), TitleByTask, "", "", false, OriginTask, ""
	case 3:
		return randomASCII(rt, "title", 4), TitleByInbox, "", "", false, OriginInbox, ""
	case 4:
		return inboxFirst + " " + randomASCII(rt, "suffix", 4), byAuto, "", "", false, OriginInbox, ""
	case 5:
		inboxSource := &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
		text := prompts.MessageSourceText(inboxFirst+" "+randomASCII(rt, "suffix", 4), inboxSource)
		return text, byAuto, "", "", false, OriginInbox, ""
	case 6:
		inboxSource := &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
		text := prompts.ProtectUserMessage(prompts.MessageSourceText(inboxFirst+" "+randomASCII(rt, "suffix", 4), inboxSource))
		return text, byAuto, "", "", false, OriginUser, ""
	case 7:
		return taskFirstPfx + " " + randomASCII(rt, "suffix", 4), byAuto, "", "", false, OriginTask, ""
	case 8:
		fromID := "abcd-1234"
		relay := prompts.RenderRelay(prompts.Relay{FromID: fromID, FromTitle: "peer", Tool: "conversation_new", Hop: 1, MaxHops: 3, Text: "hello"})
		return relay, byAuto, "", "", false, OriginSpawned, fromID
	case 9:
		title := "<persona-context kind=\"instructions\" title=\"\u7ed9 Agent \u7684\u8bf4\u660e\">" + "\nuse /agent please"
		return title, byAuto, "", "", false, OriginLarkAgent, ""
	case 10:
		return "Chat about " + randomASCII(rt, "suffix", 6), byAuto, "", "", false, OriginUser, ""
	case 11:
		return "  " + inboxFirst + " " + randomASCII(rt, "suffix", 4) + "  ", byAuto, "", "", false, OriginInbox, ""
	default:
		return "", byAuto, "", "", false, OriginUser, ""
	}
}

// GuessOrigin classifies by the hub's inbox/task records first, then the title markers and exact opening templates.
func TestGuessOriginProperties(t *testing.T) {
	saw := make([]bool, 13)
	// Fixed pass guarantees every classification branch is exercised in each run.
	for kind := range saw {
		// Deterministic inputs per kind; the rapid body checks random ones below.
		var title, by, inboxRef, taskRef, wantOrigin, wantRef string
		var hasInbox bool
		switch kind {
		case 0:
			title, by, inboxRef, hasInbox, wantOrigin, wantRef = "anything", "", "in-1", true, OriginInbox, "in-1"
		case 1:
			title, taskRef, wantOrigin, wantRef = "anything", "run-1", OriginTask, "run-1"
		case 2:
			title, by, wantOrigin = "anything", TitleByTask, OriginTask
		case 3:
			title, by, wantOrigin = "anything", TitleByInbox, OriginInbox
		case 4:
			title, wantOrigin = inboxFirst+" x", OriginInbox
		case 5:
			src := &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
			title, wantOrigin = prompts.MessageSourceText(inboxFirst+" x", src), OriginInbox
		case 6:
			src := &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
			title, wantOrigin = prompts.ProtectUserMessage(prompts.MessageSourceText(inboxFirst+" x", src)), OriginUser
		case 7:
			title, wantOrigin = taskFirstPfx+" x", OriginTask
		case 8:
			title, wantOrigin, wantRef = prompts.RenderRelay(prompts.Relay{FromID: "abcd-1234", FromTitle: "peer", Tool: "conversation_new", Hop: 1, MaxHops: 3, Text: "hello"}), OriginSpawned, "abcd-1234"
		case 9:
			title, wantOrigin = "<persona-context kind=\"instructions\" title=\"\u7ed9 Agent \u7684\u8bf4\u660e\">"+"\nuse /agent please", OriginLarkAgent
		case 10:
			title, wantOrigin = "Chat about test", OriginUser
		case 11:
			title, wantOrigin = "  "+inboxFirst+" x  ", OriginInbox
		default:
			title, wantOrigin = "", OriginUser
		}
		o, ref := GuessOrigin(title, by, inboxRef, taskRef, hasInbox)
		if o != wantOrigin || ref != wantRef {
			t.Fatalf("deterministic kind %d: GuessOrigin = %q %q, want %q %q", kind, o, ref, wantOrigin, wantRef)
		}
		saw[kind] = true
	}

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 12).Draw(rt, "kind")
		title, by, inboxRef, taskRef, hasInbox, wantOrigin, wantRef := guessOriginInput(rt, kind)
		gotOrigin, gotRef := GuessOrigin(title, by, inboxRef, taskRef, hasInbox)
		if gotOrigin != wantOrigin || gotRef != wantRef {
			rt.Fatalf("kind %d: GuessOrigin(%q, %q, %q, %q, %v) = %q %q, want %q %q",
				kind, title, by, inboxRef, taskRef, hasInbox, gotOrigin, gotRef, wantOrigin, wantRef)
		}
		if o, ref := GuessOrigin(title, by, inboxRef, taskRef, hasInbox); o != gotOrigin || ref != gotRef {
			rt.Fatalf("GuessOrigin is not deterministic for kind %d", kind)
		}
	})
	for i, ok := range saw {
		if !ok {
			t.Fatalf("coverage missing kind %d", i)
		}
	}
}

func subagentNoticeItems() []proto.Item {
	return []proto.Item{
		{Role: "system", Kind: proto.KindNotice, Text: "subagent run"},
		{Role: "system", Kind: proto.KindNotice, Text: "  Subagent worker"},
		{Role: "system", Kind: proto.KindNotice, Text: "\u5b50 Agent \u00b7 worker"},
		{Role: "system", Kind: proto.KindNotice, Text: "  \n\t"},
		{Role: "system", Kind: proto.KindNotice, Text: "other notice"},
		{Role: "user", Kind: proto.KindText, Text: "hello"},
		{Role: "user", Kind: proto.KindText, Text: "   "},
		{Role: "user", Kind: proto.KindNotice, Text: "hello"},
		{Role: "assistant", Kind: proto.KindText, Text: "hi"},
		{Role: "user", Kind: proto.KindText, Text: "  padded  "},
		{Role: "system", Kind: proto.KindNotice, Text: "subagent"},
		{Role: "system", Kind: proto.KindNotice, Text: "SUBAGENT x"},
	}
}

// IsSubagentNotice accepts only system notices whose trimmed text starts with the subagent marker, and
// InspectOriginTranscript stops at the first notice or the first non-empty user text.
func TestInspectOriginTranscriptAndNoticeProperties(t *testing.T) {
	sawSubagent, sawFirstText, sawEmpty := false, false, false
	base := subagentNoticeItems()
	wantNotice := []bool{true, true, true, false, false, false, false, false, false, false, true, true}
	wantFirstText := []string{"", "", "", "", "", "hello", "", "", "", "  padded  ", "", ""}
	wantSubagent := []bool{true, true, true, false, false, false, false, false, false, false, true, true}
	for i, it := range base {
		if got := IsSubagentNotice(it); got != wantNotice[i] {
			t.Fatalf("base %d IsSubagentNotice = %v, want %v (%+v)", i, got, wantNotice[i], it)
		}
		text, sub := InspectOriginTranscript([]proto.Item{it})
		if text != wantFirstText[i] || sub != wantSubagent[i] {
			t.Fatalf("base %d InspectOriginTranscript = (%q, %v), want (%q, %v)", i, text, sub, wantFirstText[i], wantSubagent[i])
		}
		if sub {
			sawSubagent = true
		} else if text != "" {
			sawFirstText = true
		} else {
			sawEmpty = true
		}
	}
	if text, sub := InspectOriginTranscript(nil); text != "" || sub {
		t.Fatalf("empty transcript = (%q, %v), want empty false", text, sub)
	}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "n")
		indices := make([]int, len(base))
		for i := range indices {
			indices[i] = i
		}
		order := rapid.Permutation(indices).Draw(rt, "order")
		items := make([]proto.Item, 0, n)
		for i := range n {
			idx := order[i%len(order)]
			it := base[idx]
			// Vary surrounding whitespace and case on the text while keeping its classification.
			switch rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("pad_%d", i)) {
			case 1:
				it.Text = " " + it.Text
			case 2:
				it.Text = it.Text + "\n"
			}
			items = append(items, it)
		}
		wantText, wantSub := "", false
		for _, it := range items {
			if IsSubagentNotice(it) {
				wantSub = true
				break
			}
			if it.Role == "user" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" {
				wantText = it.Text
				break
			}
		}
		gotText, gotSub := InspectOriginTranscript(items)
		if gotText != wantText || gotSub != wantSub {
			rt.Fatalf("InspectOriginTranscript = (%q, %v), want (%q, %v) for %+v", gotText, gotSub, wantText, wantSub, items)
		}
		if gotSub {
			sawSubagent = true
		} else if gotText != "" {
			sawFirstText = true
		} else {
			sawEmpty = true
		}
	})
	if !sawSubagent || !sawFirstText || !sawEmpty {
		t.Fatalf("coverage missing: subagent=%v text=%v empty=%v", sawSubagent, sawFirstText, sawEmpty)
	}
}

// IsRewindSnapshotUserItem accepts only plain user text items without automation markers or provenance.
func TestIsRewindSnapshotUserItemProperties(t *testing.T) {
	persisted := prompts.MessageSourceText("Review round reminder.", &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: "conv-sup"})
	base := []struct {
		item proto.Item
		want bool
	}{
		{proto.Item{Role: "user", Kind: proto.KindText, Text: "Fix the build"}, true},
		{proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "msg-1", Text: persisted}, true},
		{proto.Item{Role: "user", Kind: proto.KindText, Text: "  padded  "}, true},
		{proto.Item{Role: "assistant", Kind: proto.KindText, Text: "reply"}, false},
		{proto.Item{Role: "user", Kind: proto.KindToolUse, Text: "tool"}, false},
		{proto.Item{Role: "user", Kind: proto.KindText, Queued: true, Text: "queued"}, false},
		{proto.Item{Role: "user", Kind: proto.KindText, Wake: true, Text: "wake"}, false},
		{proto.Item{Role: "user", Kind: proto.KindText, From: "someone", Text: "from"}, false},
		{proto.Item{Role: "user", Kind: proto.KindText, Injected: &proto.Injected{}, Text: "injected"}, false},
		{proto.Item{Role: "user", Kind: proto.KindText, Task: &proto.TaskNote{}, Text: "task"}, false},
		{proto.Item{Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceSupervision}, Text: "source"}, false},
		{proto.Item{Role: "user", Kind: proto.KindText, Text: persisted}, false},
		{proto.Item{Role: "user", Kind: proto.KindText, Text: prompts.ProtectUserMessage(persisted)}, true},
	}
	for i, tc := range base {
		if got := IsRewindSnapshotUserItem(tc.item); got != tc.want {
			t.Fatalf("base %d IsRewindSnapshotUserItem = %v, want %v (%+v)", i, got, tc.want, tc.item)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 12).Draw(rt, "kind")
		tc := base[kind]
		if kind == 0 || kind == 2 {
			tc.item.Text = randomASCII(rt, "text", rapid.IntRange(1, 12).Draw(rt, "len"))
			if strings.TrimSpace(tc.item.Text) == "" {
				rt.Fatalf("unexpected blank random text")
			}
		}
		if got := IsRewindSnapshotUserItem(tc.item); got != tc.want {
			rt.Fatalf("kind %d: IsRewindSnapshotUserItem = %v, want %v (%+v)", kind, got, tc.want, tc.item)
		}
	})
}

// OriginOnMachine always matches when either side has no machine, and otherwise delegates to sameMachine
// symmetrically.
func TestOriginOnMachineProperties(t *testing.T) {
	pool := []string{"", "m1", "m2", "alias-m1"}
	rapid.Check(t, func(rt *rapid.T) {
		originMachine := rapid.SampledFrom(pool).Draw(rt, "origin")
		sessionMachine := rapid.SampledFrom(pool).Draw(rt, "session")
		alias := rapid.Bool().Draw(rt, "alias")
		same := func(a, b string) bool {
			if a == b {
				return true
			}
			if !alias {
				return false
			}
			return (a == "m1" && b == "alias-m1") || (a == "alias-m1" && b == "m1")
		}
		got := OriginOnMachine(originMachine, sessionMachine, same)
		want := originMachine == "" || sessionMachine == "" || same(originMachine, sessionMachine)
		if got != want {
			rt.Fatalf("OriginOnMachine(%q, %q, alias=%v) = %v, want %v", originMachine, sessionMachine, alias, got, want)
		}
		if rev := OriginOnMachine(sessionMachine, originMachine, same); rev != got {
			rt.Fatalf("OriginOnMachine is not symmetric: (%q,%q)=%v vs (%q,%q)=%v", originMachine, sessionMachine, got, sessionMachine, originMachine, rev)
		}
	})
	panicIfCalled := func(a, b string) bool {
		t.Fatalf("sameMachine called for %q/%q with an empty side", a, b)
		return false
	}
	if !OriginOnMachine("", "m1", panicIfCalled) || !OriginOnMachine("m1", "", panicIfCalled) || !OriginOnMachine("", "", panicIfCalled) {
		t.Fatal("empty machine side must match without calling sameMachine")
	}
}

func TestHubStarted(t *testing.T) {
	for _, by := range []string{TitlePending, TitleAuto, TitleByAssistant} {
		if !HubStarted(by) {
			t.Errorf("HubStarted(%q) = false, want true", by)
		}
	}
	for _, by := range []string{TitleByTask, TitleByInbox, "", "other", strings.ToUpper(TitleAuto)} {
		if HubStarted(by) {
			t.Errorf("HubStarted(%q) = true, want false", by)
		}
	}
}
