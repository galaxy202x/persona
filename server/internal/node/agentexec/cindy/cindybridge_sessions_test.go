package cindy

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestReadCindySQLiteMessagesPagesFullHistoryWithStableCursors(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 not available in PATH")
	}
	dbPath := filepath.Join(t.TempDir(), "cindy.db")

	runSQL := func(stmt string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), sqlite, dbPath)
		cmd.Stdin = strings.NewReader(stmt)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sqlite exec: %v: %s", err, out)
		}
	}

	var sql strings.Builder
	sql.WriteString(`CREATE TABLE messages (
		id TEXT,
		session_id TEXT,
		role TEXT,
		content TEXT,
		tool_use_id TEXT,
		created_at INTEGER,
		rewind_at INTEGER
	);
	BEGIN TRANSACTION;`)
	// Row 1 is a hidden system role; rows 2..521 are visible user messages.
	sql.WriteString("INSERT INTO messages (id, session_id, role, content, tool_use_id, created_at, rewind_at) VALUES ('sys-001', 'sess-1', 'system', 'hidden', '', 1700000000000, NULL);\n")
	const visible = 520
	for i := 1; i <= visible; i++ {
		fmt.Fprintf(&sql,
			"INSERT INTO messages (id, session_id, role, content, tool_use_id, created_at, rewind_at) VALUES ('m-%03d', 'sess-1', 'user', 'msg-%03d', '', %d, NULL);\n",
			i, i, 1700000000000+int64(i)*1000,
		)
	}
	// Also add a rewound newest row and another session's row that must be excluded.
	// Note: rewound row gets seq 522 in ordered (total 522, rewound 1 -> history "cindy:sess-1.r1").
	sql.WriteString("INSERT INTO messages (id, session_id, role, content, tool_use_id, created_at, rewind_at) VALUES ('rewound', 'sess-1', 'user', 'dropped', '', 1700009999000, 1700009999500);\n")
	sql.WriteString("INSERT INTO messages (id, session_id, role, content, tool_use_id, created_at, rewind_at) VALUES ('other', 'sess-2', 'user', 'other', '', 1700009999000, NULL);\n")
	sql.WriteString("COMMIT;\n")
	runSQL(sql.String())

	b := newCindyBridge(&cindyEndpoint{DBPath: dbPath}, nil, nil)
	fetch := func(limit int, before *int) ([]proto.Item, int, bool, string) {
		t.Helper()
		raw, err := b.sessionItems(context.Background(), "sess-1", limit, before)
		if err != nil {
			t.Fatalf("sessionItems: %v", err)
		}
		page := raw.(agentjson.Object)
		return page["items"].([]proto.Item), page["to_seq"].(int), page["has_more"].(bool), page["history"].(string)
	}

	// Page 1 (latest 200): m-321..m-520 at stable seq 322..521, has_more=true, to_seq=522, history=cindy:sess-1.r1.
	p1, to1, more1, hist1 := fetch(200, nil)
	if len(p1) != 200 || to1 != 522 || !more1 || hist1 != "cindy:sess-1.r1" {
		t.Fatalf("page1: len=%d to_seq=%d has_more=%v history=%q, want 200/522/true/cindy:sess-1.r1", len(p1), to1, more1, hist1)
	}
	if p1[0].ID != "m-321" || p1[0].Seq != 322 || p1[199].ID != "m-520" || p1[199].Seq != 521 {
		t.Fatalf("page1 bounds: first=(%s,%d) last=(%s,%d)", p1[0].ID, p1[0].Seq, p1[199].ID, p1[199].Seq)
	}

	// Append 5 new messages while a client holds cursor before_seq=322: existing seqs stay stable!
	var appendSQL strings.Builder
	appendSQL.WriteString("BEGIN TRANSACTION;\n")
	for i := visible + 1; i <= visible+5; i++ {
		fmt.Fprintf(&appendSQL,
			"INSERT INTO messages (id, session_id, role, content, tool_use_id, created_at, rewind_at) VALUES ('m-%03d', 'sess-1', 'user', 'msg-%03d', '', %d, NULL);\n",
			i, i, 1700000000000+int64(i)*1000,
		)
	}
	appendSQL.WriteString("COMMIT;\n")
	runSQL(appendSQL.String())

	// Page 2 using the pre-append cursor before_seq=322 must still return m-121..m-320 at seq 122..321.
	cursor2 := p1[0].Seq
	p2, to2, more2, hist2 := fetch(200, &cursor2)
	if len(p2) != 200 || to2 != 527 || !more2 || hist2 != "cindy:sess-1.r1" {
		t.Fatalf("page2: len=%d to_seq=%d has_more=%v history=%q, want 200/527/true/cindy:sess-1.r1", len(p2), to2, more2, hist2)
	}
	if p2[0].ID != "m-121" || p2[0].Seq != 122 || p2[199].ID != "m-320" || p2[199].Seq != 321 {
		t.Fatalf("page2 bounds: first=(%s,%d) last=(%s,%d)", p2[0].ID, p2[0].Seq, p2[199].ID, p2[199].Seq)
	}

	// Rewind an earlier message (m-010 at seq 11): later messages must keep their exact seqs and history bumps to .r2.
	runSQL("UPDATE messages SET rewind_at = 1700010000000 WHERE session_id = 'sess-1' AND id = 'm-010';\n")

	// Page 3 reaches all the way back to m-001 (seq 2), skipping rewound m-010 (seq 11) and system row (seq 1), with has_more=false.
	cursor3 := p2[0].Seq
	p3, to3, more3, hist3 := fetch(200, &cursor3)
	if len(p3) != 119 || to3 != 527 || more3 || hist3 != "cindy:sess-1.r2" {
		t.Fatalf("page3: len=%d to_seq=%d has_more=%v history=%q, want 119/527/false/cindy:sess-1.r2", len(p3), to3, more3, hist3)
	}
	if p3[0].ID != "m-001" || p3[0].Seq != 2 || p3[len(p3)-1].ID != "m-120" || p3[len(p3)-1].Seq != 121 {
		t.Fatalf("page3 bounds: first=(%s,%d) last=(%s,%d)", p3[0].ID, p3[0].Seq, p3[len(p3)-1].ID, p3[len(p3)-1].Seq)
	}

	// Cursor before the first visible message returns an empty non-nil slice and still preserves to_seq and history.
	cursor4 := p3[0].Seq
	p4, to4, more4, hist4 := fetch(200, &cursor4)
	if p4 == nil || len(p4) != 0 || to4 != 527 || more4 || hist4 != "cindy:sess-1.r2" {
		t.Fatalf("page4: items=%#v to_seq=%d has_more=%v history=%q, want []/527/false/cindy:sess-1.r2", p4, to4, more4, hist4)
	}
}

func TestCindySessionItemsToSeqAndNonNilEmptyPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/sessions/messages" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"messages": []cindyMessageRow{
				{ID: "sys-1", Role: "system", Content: "ignored", CreatedAt: json.RawMessage(`1700000001000`)},
				{ID: "u-1", Role: "user", Content: `{"text":"."}`, CreatedAt: json.RawMessage(`1700000002000`)},
				{ID: "a-1", Role: "assistant", Content: "\xef\xbb\xbf" + `{"text":"/"}`, CreatedAt: json.RawMessage(`1700000003000`)},
			},
		})
	}))
	defer srv.Close()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
	b.http = srv.Client()

	raw, err := b.sessionItems(context.Background(), "cindy-1", 50, nil)
	if err != nil {
		t.Fatalf("sessionItems: %v", err)
	}
	page := raw.(agentjson.Object)
	items := page["items"].([]proto.Item)
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if items[0].Seq != 2 || items[1].Seq != 3 {
		t.Fatalf("seqs = [%d, %d], want [2, 3]", items[0].Seq, items[1].Seq)
	}
	if page["to_seq"] != 3 {
		t.Fatalf("to_seq = %v, want 3 (must cover skipped leading system role)", page["to_seq"])
	}
	if items[0].Text != "." || items[1].Text != "/" {
		t.Fatalf("texts = [%q, %q], want [\".\", \"/\"]", items[0].Text, items[1].Text)
	}

	// An empty beforeSeq page must encode "items" as [] rather than JSON null.
	before := 1
	emptyRaw, err := b.sessionItems(context.Background(), "cindy-1", 50, &before)
	if err != nil {
		t.Fatalf("sessionItems empty page: %v", err)
	}
	encoded, err := json.Marshal(emptyRaw)
	if err != nil {
		t.Fatalf("marshal empty page: %v", err)
	}
	if !strings.Contains(string(encoded), `"items":[]`) {
		t.Fatalf("empty beforeSeq page marshaled as %s, want \"items\":[]", encoded)
	}
}

func TestUnwrapCindyMessageContentDotSlashAndBOM(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "dot text", raw: `{"text":"."}`, want: "."},
		{name: "slash text", raw: `{"text":"/"}`, want: "/"},
		{name: "slash message fallback", raw: `{"text":"","message":"/"}`, want: "/"},
		{name: "bom object", raw: "\xef\xbb\xbf" + `{"text":"hello"}`, want: "hello"},
		{name: "bom parts array", raw: "\xef\xbb\xbf" + `[{"type":"text","text":"a"},{"type":"text","text":"b"}]`, want: "a\nb"},
		{name: "plain text preserved", raw: "plain text", want: "plain text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := unwrapCindyMessageContent(tc.raw); got != tc.want {
				t.Fatalf("unwrapCindyMessageContent(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParseCindyTimeNormalizesEpochsAndStrings(t *testing.T) {
	const fallback = int64(1700000000123)
	cases := []struct {
		name       string
		raw        json.RawMessage
		fallbackMs int64
		wantMs     int64
	}{
		{name: "unix seconds int", raw: json.RawMessage(`1700000000`), fallbackMs: fallback, wantMs: 1700000000000},
		{name: "unix millis int", raw: json.RawMessage(`1700000000123`), fallbackMs: fallback, wantMs: 1700000000123},
		{name: "unix float seconds", raw: json.RawMessage(`1700000000.5`), fallbackMs: fallback, wantMs: 1700000000500},
		{name: "unix float millis", raw: json.RawMessage(`1700000000123.0`), fallbackMs: fallback, wantMs: 1700000000123},
		{name: "numeric string seconds", raw: json.RawMessage(`"1700000000"`), fallbackMs: fallback, wantMs: 1700000000000},
		{name: "numeric string millis", raw: json.RawMessage(`" 1700000000456 "`), fallbackMs: fallback, wantMs: 1700000000456},
		{name: "padded rfc3339", raw: json.RawMessage(`" 2023-11-14T22:13:20.789Z "`), fallbackMs: fallback, wantMs: 1700000000789},
		{name: "max rfc3339 ms accepted", raw: json.RawMessage(`253402300799999`), fallbackMs: fallback, wantMs: 253402300799999},
		{name: "year 10000 int falls back", raw: json.RawMessage(`253402300800000`), fallbackMs: fallback, wantMs: fallback},
		{name: "year 10000 string falls back", raw: json.RawMessage(`"253402300800000"`), fallbackMs: fallback, wantMs: fallback},
		{name: "year 10000 float falls back", raw: json.RawMessage(`253402300800000.0`), fallbackMs: fallback, wantMs: fallback},
		{name: "huge float falls back", raw: json.RawMessage(`1e20`), fallbackMs: fallback, wantMs: fallback},
		{name: "huge int falls back", raw: json.RawMessage(`9223372036854775807`), fallbackMs: fallback, wantMs: fallback},
		{name: "fallback unix seconds normalized", raw: json.RawMessage(`null`), fallbackMs: 1700000005, wantMs: 1700000005000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotTime, gotMs := parseCindyTime(tc.raw, tc.fallbackMs)
			if gotMs != tc.wantMs || !gotTime.Equal(time.UnixMilli(tc.wantMs).UTC()) {
				t.Fatalf("parseCindyTime(%s, %d) = (%v, %d), want (%v, %d)",
					tc.raw, tc.fallbackMs, gotTime, gotMs, time.UnixMilli(tc.wantMs).UTC(), tc.wantMs)
			}
			if _, err := json.Marshal(gotTime); err != nil {
				t.Fatalf("parseCindyTime(%s, %d) returned non-JSON-marshalable time %v: %v", tc.raw, tc.fallbackMs, gotTime, err)
			}
		})
	}

	// Out-of-range fallback must fall back to current UTC time rather than returning an extreme year.
	before := time.Now().UTC().Add(-time.Second)
	gotTime, gotMs := parseCindyTime(json.RawMessage(`"not-a-date"`), math.MaxInt64)
	after := time.Now().UTC().Add(time.Second)
	if gotTime.Before(before) || gotTime.After(after) || gotMs != gotTime.UnixMilli() {
		t.Fatalf("out-of-range fallback returned (%v, %d), expected current time", gotTime, gotMs)
	}
}

func TestCindySessionHelpersProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Property 1: JSON object message content unwraps any non-empty text verbatim (including "." and "/"),
		// with or without a leading UTF-8 BOM.
		text := rapid.OneOf(
			rapid.SampledFrom([]string{".", "/", "..", "//", "hello", "line1\nline2"}),
			rapid.StringMatching(`[^\x00]{1,40}`),
		).Draw(rt, "text")
		payload, err := json.Marshal(map[string]string{"text": text})
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		prefix := ""
		if rapid.Bool().Draw(rt, "bom") {
			prefix = "\xef\xbb\xbf"
		}
		if got := unwrapCindyMessageContent(prefix + string(payload)); got != text {
			rt.Fatalf("unwrapCindyMessageContent(%q) = %q, want %q", prefix+string(payload), got, text)
		}

		// Property 2: Valid epoch seconds (1..99_999_999_999) and milliseconds (100_000_000_000..maxCindyEpochMs)
		// parse identically whether encoded as JSON number or numeric string.
		if rapid.Bool().Draw(rt, "seconds") {
			sec := rapid.Int64Range(1, 99_999_999_999).Draw(rt, "sec")
			wantMs := sec * 1000
			numRaw := json.RawMessage(strconv.FormatInt(sec, 10))
			strRaw, _ := json.Marshal(strconv.FormatInt(sec, 10))
			tNum, msNum := parseCindyTime(numRaw, 0)
			tStr, msStr := parseCindyTime(strRaw, 0)
			if msNum != wantMs || msStr != wantMs || !tNum.Equal(tStr) {
				rt.Fatalf("sec=%d: num=(%v,%d) str=(%v,%d) want=%d", sec, tNum, msNum, tStr, msStr, wantMs)
			}
		} else {
			ms := rapid.Int64Range(100_000_000_000, maxCindyEpochMs).Draw(rt, "ms")
			numRaw := json.RawMessage(strconv.FormatInt(ms, 10))
			strRaw, _ := json.Marshal(strconv.FormatInt(ms, 10))
			tNum, msNum := parseCindyTime(numRaw, 0)
			tStr, msStr := parseCindyTime(strRaw, 0)
			if msNum != ms || msStr != ms || !tNum.Equal(tStr) {
				rt.Fatalf("ms=%d: num=(%v,%d) str=(%v,%d)", ms, tNum, msNum, tStr, msStr)
			}
			if _, err := json.Marshal(tNum); err != nil {
				rt.Fatalf("ms=%d produced non-JSON-marshalable time %v: %v", ms, tNum, err)
			}
		}
	})
}

func TestCindySessionItemsPropagatesErrors(t *testing.T) {
	t.Run("http returns error when both endpoints fail", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"db busy"}`))
		}))
		defer srv.Close()

		b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
		b.http = srv.Client()

		if _, err := b.sessionItems(t.Context(), "cindy-1", 50, nil); err == nil {
			t.Fatal("sessionItems returned nil error when both HTTP endpoints failed; would wipe UI history")
		}
	})

	t.Run("http falls back to legacy /api/messages/list", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/sessions/messages":
				http.NotFound(w, r)
			case "/api/messages/list":
				_ = json.NewEncoder(w).Encode([]cindyMessageRow{
					{ID: "m-1", Role: "user", Content: "hi", CreatedAt: json.RawMessage(`1700000001000`)},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
		b.http = srv.Client()

		raw, err := b.sessionItems(t.Context(), "cindy-1", 50, nil)
		if err != nil {
			t.Fatalf("legacy fallback failed: %v", err)
		}
		items := raw.(agentjson.Object)["items"].([]proto.Item)
		if len(items) != 1 || items[0].Text != "hi" {
			t.Fatalf("items = %+v, want 1 item 'hi'", items)
		}
	})

	t.Run("sqlite rejects unsafe session id with non-nil error", func(t *testing.T) {
		for _, bad := range []string{"bad'id", `bad"id`, "bad\x00id"} {
			if _, _, _, _, err := readCindySQLiteMessages(t.Context(), filepath.Join(t.TempDir(), "cindy.db"), bad, 50, nil); err == nil {
				t.Fatalf("readCindySQLiteMessages(%q) returned nil error, want error", bad)
			}
		}
	})

	t.Run("sqlite propagates database error", func(t *testing.T) {
		if _, err := exec.LookPath("sqlite3"); err != nil {
			t.Skip("sqlite3 not available in PATH")
		}
		b := newCindyBridge(&cindyEndpoint{DBPath: filepath.Join(t.TempDir(), "missing.db")}, nil, nil)
		if _, err := b.sessionItems(t.Context(), "cindy-1", 50, nil); err == nil {
			t.Fatal("sessionItems returned nil error on unreadable SQLite db")
		}
	})

	t.Run("unavailable endpoint returns error", func(t *testing.T) {
		b := newCindyBridge(&cindyEndpoint{}, nil, nil)
		if _, err := b.sessionItems(t.Context(), "cindy-1", 50, nil); err == nil {
			t.Fatal("sessionItems returned nil error when neither HTTP nor DB is configured")
		}
	})
}

func TestRapidCindySessionMetadataInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		title := rapid.SampledFrom([]string{"", "   ", "New Maker", "  New Maker  ", "Feature Work"}).Draw(rt, "title")
		cwd := rapid.SampledFrom([]string{"", ".", "/", "/repo/app", "/wt/branch"}).Draw(rt, "cwd")
		gotTitle := cindySessionTitle(title, cwd)
		if gotTitle == "" || gotTitle == "." || gotTitle == "/" || gotTitle == "New Maker" {
			rt.Fatalf("cindySessionTitle(%q, %q) = %q, must be non-empty, non-placeholder, and not '.'/'/'", title, cwd, gotTitle)
		}

		agent := rapid.SampledFrom([]string{"claude", "codex", "pi"}).Draw(rt, "agent")
		sdk := rapid.SampledFrom([]string{"", "not-a-uuid", "11111111-2222-3333-4444-555555555555"}).Draw(rt, "sdk")
		resume := rapid.SampledFrom([]string{"", "cindy-s1", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}).Draw(rt, "resume")
		gotTr := cindyResumedTranscript(agent, sdk, resume)
		if agent != "claude" && gotTr != "" {
			rt.Fatalf("cindyResumedTranscript(%q, %q, %q) = %q, want empty for non-claude", agent, sdk, resume, gotTr)
		}
		if gotTr != "" && !validID(gotTr) {
			rt.Fatalf("cindyResumedTranscript(%q, %q, %q) = %q, must satisfy validID", agent, sdk, resume, gotTr)
		}
		if agent == "claude" && validID(sdk) && gotTr != sdk {
			rt.Fatalf("cindyResumedTranscript(%q, %q, %q) = %q, want sdk %q", agent, sdk, resume, gotTr, sdk)
		}
	})
}
