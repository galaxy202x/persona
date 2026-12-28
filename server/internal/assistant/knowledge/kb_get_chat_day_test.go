package knowledge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

func newChatDayTestEngine(t *testing.T) *kb.Engine {
	t.Helper()
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Rezone(time.UTC); err != nil {
		t.Fatal(err)
	}
	return &kb.Engine{Store: st}
}

func seedChatDayMessages(t *testing.T, e *kb.Engine, chatID string, msgs []kb.Line) {
	t.Helper()
	c := &kb.Chat{ID: chatID, Source: "lark", SourceID: chatID, Kind: "group", Name: chatID}
	if err := e.Store.PutChat(c); err != nil {
		t.Fatalf("put chat %s: %v", chatID, err)
	}
	if err := e.Store.AppendMessages(c, msgs); err != nil {
		t.Fatalf("append chat %s: %v", chatID, err)
	}
}

func renderChatDayTool(e *kb.Engine, chatID, section, day string, recent *int, limit, maxBytes, offset int, outward bool, allow func(string) bool) (string, error) {
	return RenderKBGetTool(
		context.Background(), nil, e, kb.KindChat, chatID, section, day, "", "", recent,
		limit, maxBytes, offset, outward, allow, time.UTC, i18n.En, nil, nil, nil,
	)
}

func TestKBGetChatDayReadsHistoryAndAdjacentDays(t *testing.T) {
	e := newChatDayTestEngine(t)
	now := time.Now().UTC().Truncate(time.Minute)
	oldDay1 := now.AddDate(0, 0, -40)
	oldDay2 := now.AddDate(0, 0, -30)
	recentDay := now.AddDate(0, 0, -1)

	d1 := oldDay1.Format("2006-01-02")
	d2 := oldDay2.Format("2006-01-02")
	dRecent := recentDay.Format("2006-01-02")
	dEmptyBetween := now.AddDate(0, 0, -35).Format("2006-01-02")

	seedChatDayMessages(t, e, "team-chat", []kb.Line{
		{At: oldDay1, Sender: "Alice", Text: "OLD_DAY1_ALPHA"},
		{At: oldDay2, Sender: "Bob", Text: "OLD_DAY2_LINE1\nOLD_DAY2_CONT"},
		{At: oldDay2.Add(5 * time.Minute), Sender: "Carol", Text: "OLD_DAY2_SECOND"},
		{At: recentDay, Sender: "Dave", Text: "RECENT_MSG_ONLY"},
	})

	// Without day: behavior stays on the last 7 days and omits older messages.
	noDay, err := renderChatDayTool(e, "team-chat", "", "", nil, 0, 0, 0, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(noDay, "Messages, last 7 days:") || !strings.Contains(noDay, "RECENT_MSG_ONLY") {
		t.Fatalf("without day missing recent messages:\n%s", noDay)
	}
	if strings.Contains(noDay, "OLD_DAY1_ALPHA") || strings.Contains(noDay, "OLD_DAY2_LINE1") || strings.Contains(noDay, "Messages on ") {
		t.Fatalf("without day leaked historical day or changed header:\n%s", noDay)
	}

	// Middle historical day (>7 days ago) in full view and messages section: includes messages, continuation lines, prev & next.
	for _, section := range []string{"", "messages"} {
		out, err := renderChatDayTool(e, "team-chat", section, d2, nil, 0, 0, 0, false, nil)
		if err != nil {
			t.Fatalf("section=%q day=%s: %v", section, d2, err)
		}
		wantHeader := fmt.Sprintf("Messages on %s (prev: %s, next: %s):", d2, d1, dRecent)
		if !strings.Contains(out, wantHeader) {
			t.Fatalf("section=%q missing header %q:\n%s", section, wantHeader, out)
		}
		for _, want := range []string{"OLD_DAY2_LINE1", "  OLD_DAY2_CONT", "OLD_DAY2_SECOND"} {
			if !strings.Contains(out, want) {
				t.Fatalf("section=%q missing %q:\n%s", section, want, out)
			}
		}
		if strings.Contains(out, "RECENT_MSG_ONLY") || strings.Contains(out, "OLD_DAY1_ALPHA") {
			t.Fatalf("section=%q leaked messages from another day:\n%s", section, out)
		}
	}

	// Oldest day: only next, no prev.
	oldest, err := renderChatDayTool(e, "team-chat", "messages", d1, nil, 0, 0, 0, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(oldest, fmt.Sprintf("Messages on %s (next: %s):", d1, d2)) || strings.Contains(oldest, "prev:") {
		t.Fatalf("oldest day nav mismatch:\n%s", oldest)
	}

	// Newest day: only prev, no next.
	newest, err := renderChatDayTool(e, "team-chat", "messages", dRecent, nil, 0, 0, 0, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(newest, fmt.Sprintf("Messages on %s (prev: %s):", dRecent, d2)) || strings.Contains(newest, "next:") {
		t.Fatalf("newest day nav mismatch:\n%s", newest)
	}

	// Day with no messages in an existing chat: explicit notice + adjacent days with messages.
	for _, section := range []string{"", "messages"} {
		empty, err := renderChatDayTool(e, "team-chat", section, dEmptyBetween, nil, 0, 0, 0, false, nil)
		if err != nil {
			t.Fatalf("empty day section=%q: %v", section, err)
		}
		wantHeader := fmt.Sprintf("Messages on %s (prev: %s, next: %s):", dEmptyBetween, d1, d2)
		wantNotice := fmt.Sprintf("(no messages on %s)", dEmptyBetween)
		if !strings.Contains(empty, wantHeader) || !strings.Contains(empty, wantNotice) {
			t.Fatalf("empty day section=%q missing header or notice:\n%s", section, empty)
		}
	}
}

func TestKBGetChatDayValidationAndAuthorization(t *testing.T) {
	e := newChatDayTestEngine(t)
	oldDay := time.Date(2025, 2, 10, 9, 0, 0, 0, time.UTC)
	seedChatDayMessages(t, e, "private-chat", []kb.Line{
		{At: oldDay, Sender: "Alice", Text: "SECRET_CHAT_TOKEN"},
	})

	// Reject day on non-chat kinds.
	if _, err := RenderKBGetTool(context.Background(), nil, e, kb.KindProject, "alpha", "", "2025-02-10", "", "", nil, 0, 0, 0, false, nil, time.UTC, i18n.En, nil, nil, nil); err == nil || !strings.Contains(err.Error(), `day is supported only for kind="chats"`) {
		t.Fatalf("non-chat day error = %v", err)
	}

	// Reject malformed dates strictly.
	for _, bad := range []string{"2025-2-10", "2025-02-30", "yesterday", "2025/02/10"} {
		if _, err := renderChatDayTool(e, "private-chat", "messages", bad, nil, 0, 0, 0, false, nil); err == nil || !strings.Contains(err.Error(), "day must be YYYY-MM-DD") {
			t.Fatalf("bad day %q error = %v", bad, err)
		}
	}

	// Unauthorized chat must fail with ErrNotFound without leaking existence or dates.
	denyAll := func(string) bool { return false }
	for _, targetDay := range []string{"2025-02-10", "2025-02-11"} {
		out, err := renderChatDayTool(e, "private-chat", "messages", targetDay, nil, 0, 0, 0, false, denyAll)
		if !errors.Is(err, kb.ErrNotFound) || out != "" {
			t.Fatalf("denied chat day=%s returned out=%q err=%v; want ErrNotFound", targetDay, out, err)
		}
		if strings.Contains(err.Error(), "2025-02-10") || strings.Contains(err.Error(), "SECRET_CHAT_TOKEN") {
			t.Fatalf("denied chat error leaked details: %v", err)
		}
	}

	// Non-existent chat must also return ErrNotFound.
	if out, err := renderChatDayTool(e, "missing-chat", "messages", "2025-02-10", nil, 0, 0, 0, false, nil); !errors.Is(err, kb.ErrNotFound) || out != "" {
		t.Fatalf("missing chat returned out=%q err=%v; want ErrNotFound", out, err)
	}

	// Outward reader on an allowed chat hides local Path while preserving day content.
	outward, err := renderChatDayTool(e, "private-chat", "messages", "2025-02-10", nil, 0, 0, 0, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(outward, "Path:") || strings.Contains(outward, e.Store.Dir) {
		t.Fatalf("outward reader leaked local path:\n%s", outward)
	}
	if !strings.Contains(outward, "Messages on 2025-02-10:") || !strings.Contains(outward, "SECRET_CHAT_TOKEN") {
		t.Fatalf("outward reader missing day content:\n%s", outward)
	}
}

func TestKBGetChatDayPaginationAndCaps(t *testing.T) {
	e := newChatDayTestEngine(t)
	prevDay := time.Date(2025, 3, 1, 9, 0, 0, 0, time.UTC)
	targetDay := time.Date(2025, 3, 10, 9, 0, 0, 0, time.UTC)
	nextDay := time.Date(2025, 3, 20, 9, 0, 0, 0, time.UTC)

	msgs := []kb.Line{
		{At: prevDay, Sender: "Alice", Text: "PREV_MARKER"},
		{At: nextDay, Sender: "Alice", Text: "NEXT_MARKER"},
	}
	for i := 0; i < 40; i++ {
		msgs = append(msgs, kb.Line{
			At:     targetDay.Add(time.Duration(i) * time.Minute),
			Sender: "Alice",
			Text:   fmt.Sprintf("DAY_MSG_%02d %s", i, strings.Repeat("a", 80)),
		})
	}
	seedChatDayMessages(t, e, "paged-chat", msgs)

	// Line pagination on section=messages.
	page, err := renderChatDayTool(e, "paged-chat", "messages", "2025-03-10", nil, 3, 0, 2, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, "DAY_MSG_02") || !strings.Contains(page, "DAY_MSG_04") ||
		strings.Contains(page, "DAY_MSG_01") || strings.Contains(page, "DAY_MSG_05") {
		t.Fatalf("line pagination mismatch:\n%s", page)
	}
	if !strings.Contains(page, "[showing lines 3-5 of 40; pass offset=5, limit=3 for more]") {
		t.Fatalf("missing pagination footer:\n%s", page)
	}

	// max_bytes cap preserves day/prev/next header and enforces byte ceiling.
	const tinyBudget = 1024
	for _, section := range []string{"", "messages"} {
		bounded, err := renderChatDayTool(e, "paged-chat", section, "2025-03-10", nil, 0, tinyBudget, 0, false, nil)
		if err != nil {
			t.Fatalf("bounded section=%q: %v", section, err)
		}
		if len(bounded) > tinyBudget {
			t.Fatalf("bounded section=%q len=%d > %d", section, len(bounded), tinyBudget)
		}
		if !strings.Contains(bounded, "2025-03-01") || !strings.Contains(bounded, "2025-03-20") {
			t.Fatalf("bounded section=%q dropped adjacent day nav:\n%s", section, bounded)
		}
	}

	// Explicit recent_chars clips the day's messages.
	small := 120
	clipped, err := renderChatDayTool(e, "paged-chat", "messages", "2025-03-10", &small, 0, 0, 0, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(clipped, "DAY_MSG_00") || strings.Contains(clipped, "DAY_MSG_10") {
		t.Fatalf("explicit recent_chars did not clip day messages:\n%s", clipped)
	}

	// Out-of-range offset on a non-empty day must report pagination exhaustion, never "(no messages on ...)".
	for _, section := range []string{"", "messages"} {
		oob, err := renderChatDayTool(e, "paged-chat", section, "2025-03-10", nil, 5, 0, 100, false, nil)
		if err != nil {
			t.Fatalf("out-of-range offset section=%q: %v", section, err)
		}
		if strings.Contains(oob, "(no messages on 2025-03-10)") {
			t.Fatalf("out-of-range offset section=%q falsely claimed empty day:\n%s", section, oob)
		}
		if !strings.Contains(oob, "[lines 100..100 of 40: no more lines]") {
			t.Fatalf("out-of-range offset section=%q missing exhaustion note:\n%s", section, oob)
		}
	}

	// Explicit recent_chars=0 on a non-empty day must not falsely claim "(no messages on ...)".
	zero := 0
	for _, section := range []string{"", "messages"} {
		omitted, err := renderChatDayTool(e, "paged-chat", section, "2025-03-10", &zero, 0, 0, 0, false, nil)
		if err != nil {
			t.Fatalf("recent_chars=0 section=%q: %v", section, err)
		}
		if strings.Contains(omitted, "(no messages on 2025-03-10)") {
			t.Fatalf("recent_chars=0 section=%q falsely claimed empty day:\n%s", section, omitted)
		}
		if !strings.Contains(omitted, "(messages omitted by recent_chars=0)") {
			t.Fatalf("recent_chars=0 section=%q missing omission notice:\n%s", section, omitted)
		}
	}

	// Non-message sections (meta, summary, compact) keep their explicit section rendering when day is passed.
	for _, section := range []string{"meta", "summary", "compact"} {
		nonMsg, err := renderChatDayTool(e, "paged-chat", section, "2025-03-10", nil, 0, 0, 0, false, nil)
		if err != nil {
			t.Fatalf("non-message section=%q with day: %v", section, err)
		}
		if strings.Contains(nonMsg, "Messages on 2025-03-10") {
			t.Fatalf("non-message section=%q unexpectedly rendered day messages:\n%s", section, nonMsg)
		}
	}
}
