package kb

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestEventEffectiveEndAtAndURLParsing(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC) // 2026-12-21 16:30 PST

	t.Run("explicit end_at takes precedence", func(t *testing.T) {
		explicit := start.Add(2 * time.Hour)
		it := &Item{
			Kind:    KindEvent,
			ID:      "ev-explicit",
			Title:   "Team sync",
			At:      start,
			EndAt:   explicit,
			Content: "开始：2026-12-21 16:30 PST；结束：2026-12-21 18:00 PST（America/Los_Angeles）",
		}
		if got := it.EffectiveEndAt(time.UTC); !got.Equal(explicit) {
			t.Fatalf("got %v, want %v", got, explicit)
		}
	})

	t.Run("chinese header with IANA zone and join link", func(t *testing.T) {
		it := &Item{
			Kind:    KindEvent,
			ID:      "ev-zh",
			Title:   "Weekly planning",
			At:      start,
			Where:   "calendar",
			Content: "开始：2026-12-21 16:30 PST；结束：2026-12-21 18:00 PST（America/Los_Angeles）；全天：否；地点：Room 4B\n\n https://meetings.example.com/j/123456",
		}
		wantEnd := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC) // 18:00 PST
		if got := it.EffectiveEndAt(time.UTC); !got.Equal(wantEnd) {
			t.Fatalf("EffectiveEndAt = %v, want %v", got, wantEnd)
		}
		if got := it.EffectiveURL(); got != "https://meetings.example.com/j/123456" {
			t.Fatalf("EffectiveURL = %q", got)
		}
		if got := it.EffectiveWhere(); got != "Room 4B" {
			t.Fatalf("EffectiveWhere = %q, want %q", got, "Room 4B")
		}
	})

	t.Run("english header with IANA zone and trailing punctuation on link", func(t *testing.T) {
		it := &Item{
			Kind:    KindEvent,
			ID:      "ev-en",
			Title:   "Architecture sync",
			At:      start,
			Content: "Start: 2026-12-21 16:30 PST; End: 2026-12-21 18:00 PST (America/Los_Angeles); Location: Bridge A\nJoin at https://vc.example.org/room/abc123.",
		}
		wantEnd := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
		if got := it.EffectiveEndAt(time.UTC); !got.Equal(wantEnd) {
			t.Fatalf("EffectiveEndAt = %v, want %v", got, wantEnd)
		}
		if got := it.EffectiveURL(); got != "https://vc.example.org/room/abc123" {
			t.Fatalf("EffectiveURL = %q", got)
		}
		if got := it.EffectiveWhere(); got != "Bridge A" {
			t.Fatalf("EffectiveWhere = %q, want %q", got, "Bridge A")
		}
	})

	t.Run("RFC3339 end timestamp", func(t *testing.T) {
		it := &Item{
			Kind:    KindEvent,
			ID:      "ev-rfc",
			Title:   "Design review",
			At:      start,
			Content: "End: 2026-12-21T18:00:00-08:00",
		}
		wantEnd := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
		if got := it.EffectiveEndAt(time.UTC); !got.Equal(wantEnd) {
			t.Fatalf("EffectiveEndAt = %v, want %v", got, wantEnd)
		}
	})

	t.Run("zoneless end timestamp uses store zone", func(t *testing.T) {
		it := &Item{
			Kind:    KindEvent,
			ID:      "ev-local",
			Title:   "Standup",
			At:      start,
			Content: "结束：2026-12-21 17:15",
		}
		wantEnd := time.Date(2026, 12, 21, 17, 15, 0, 0, la).UTC()
		if got := it.EffectiveEndAt(la); !got.Equal(wantEnd) {
			t.Fatalf("EffectiveEndAt = %v, want %v", got, wantEnd)
		}
	})

	t.Run("ambiguous CST infers offset from start", func(t *testing.T) {
		shanghaiStart := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC) // 09:00 +08:00
		it := &Item{
			Kind:    KindEvent,
			ID:      "ev-cst",
			Title:   "Morning check-in",
			At:      shanghaiStart,
			Content: "开始：2026-12-21 09:00 CST；结束：2026-12-21 10:30 CST",
		}
		wantEnd := time.Date(2026, 12, 21, 2, 30, 0, 0, time.UTC)
		if got := it.EffectiveEndAt(time.UTC); !got.Equal(wantEnd) {
			t.Fatalf("EffectiveEndAt = %v, want %v", got, wantEnd)
		}
	})

	t.Run("end not after start is ignored", func(t *testing.T) {
		it := &Item{
			Kind:    KindEvent,
			ID:      "ev-bad-end",
			Title:   "Broken event",
			At:      start,
			Content: "结束：2026-12-21 16:00 PST（America/Los_Angeles）",
		}
		if got := it.EffectiveEndAt(la); !got.IsZero() {
			t.Fatalf("expected zero end for reversed span, got %v", got)
		}
	})

	t.Run("unsafe URLs are rejected", func(t *testing.T) {
		cases := []struct {
			name string
			url  string
			body string
		}{
			{"javascript explicit", "javascript:alert(1)", "https://meetings.example.com/j/1"},
			{"data explicit", "data:text/html,<script>alert(1)</script>", ""},
			{"vbscript explicit", "vbscript:msgbox(1)", ""},
			{"control char explicit", "https://meetings.example.com/j/1\nfoo", ""},
			{"javascript in content", "", "Join: javascript:alert(1)"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				it := &Item{Kind: KindEvent, ID: "u", Title: "T", URL: tc.url, Content: tc.body}
				if got := it.EffectiveURL(); got != "" {
					t.Fatalf("got unsafe URL %q, want empty", got)
				}
			})
		}
	})
}

func TestEventMetadataCacheMatchesFullReadWithDerivedMeta(t *testing.T) {
	st := metaCacheTestStore(t)
	start := time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC)
	ev := &Item{
		Kind:    KindEvent,
		ID:      "ev-cache-1",
		Title:   "Project sync",
		At:      start,
		Where:   "calendar",
		Content: "开始：2026-12-21 16:30 PST；结束：2026-12-21 18:00 PST（America/Los_Angeles）；地点：Room 2\n\nhttps://meetings.example.com/j/555\n" + strings.Repeat("多字节内容", 1200),
	}
	if err := st.PutItem(ev); err != nil {
		t.Fatal(err)
	}
	list := st.Items(KindEvent)
	if len(list) != 1 {
		t.Fatalf("got %d events, want 1", len(list))
	}
	cached := list[0]
	full, ok := st.Item(KindEvent, ev.ID)
	if !ok {
		t.Fatal("full read missing")
	}
	full.Content = ""
	full.contentOmitted = true
	if !reflect.DeepEqual(cached, full) {
		t.Fatalf("cached event differs from full read:\ncached: %#v\nfull:   %#v", cached, full)
	}
	wantEnd := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
	if got := cached.EffectiveEndAt(time.UTC); !got.Equal(wantEnd) {
		t.Fatalf("cached EffectiveEndAt = %v, want %v", got, wantEnd)
	}
	if got := cached.EffectiveURL(); got != "https://meetings.example.com/j/555" {
		t.Fatalf("cached EffectiveURL = %q", got)
	}
	if got := cached.EffectiveWhere(); got != "Room 2" {
		t.Fatalf("cached EffectiveWhere = %q", got)
	}
	// Verify file on disk still matches clean JSON without leaking derived fields.
	raw, err := os.ReadFile(filepath.Join(st.Dir, KindEvent, SafeID(ev.ID)+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "derived") {
		t.Fatalf("derived fields leaked into JSON: %s", raw)
	}
}

func TestEventJoinURLWrappedFormatsAndMinutePrecisionISOEnd(t *testing.T) {
	start := time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC)

	urlCases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "chinese label with fullwidth colon",
			content: "地点：Room 4B\n会议链接：https://meetings.example.com/j/123456",
			want:    "https://meetings.example.com/j/123456",
		},
		{
			name:    "ascii label without space",
			content: "URL:https://meetings.example.com/j/654321?pwd=abc",
			want:    "https://meetings.example.com/j/654321?pwd=abc",
		},
		{
			name:    "markdown link",
			content: "Please click [Join Meeting](https://meetings.example.com/j/777888) on time.",
			want:    "https://meetings.example.com/j/777888",
		},
		{
			name:    "parenthesized and CJK bracketed links",
			content: "会议室（https://meetings.example.com/j/999000）",
			want:    "https://meetings.example.com/j/999000",
		},
		{
			name:    "markdown link with balanced parentheses in URL",
			content: "[Room Doc](https://docs.example.com/wiki/Room_(4B))",
			want:    "https://docs.example.com/wiki/Room_(4B)",
		},
	}
	for _, tc := range urlCases {
		t.Run(tc.name, func(t *testing.T) {
			it := &Item{Kind: KindEvent, ID: "ev-url", Title: "Sync", At: start, Content: tc.content}
			if got := it.EffectiveURL(); got != tc.want {
				t.Fatalf("EffectiveURL() = %q, want %q", got, tc.want)
			}
		})
	}

	isoCases := []struct {
		name    string
		content string
		want    time.Time
	}{
		{
			name:    "minute precision ISO with numeric offset",
			content: "End: 2026-12-21T18:00-08:00",
			want:    time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC),
		},
		{
			name:    "minute precision ISO with Z",
			content: "End: 2026-12-22T02:15Z",
			want:    time.Date(2026, 12, 22, 2, 15, 0, 0, time.UTC),
		},
	}
	for _, tc := range isoCases {
		t.Run(tc.name, func(t *testing.T) {
			it := &Item{Kind: KindEvent, ID: "ev-iso", Title: "Sync", At: start, Content: tc.content}
			if got := it.EffectiveEndAt(time.UTC); !got.Equal(tc.want) {
				t.Fatalf("EffectiveEndAt() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRapidEventJoinURLAndISOEndExtraction(t *testing.T) {
	wrappers := [][2]string{
		{"会议链接：", ""},
		{"URL:", ""},
		{"[Join](", ")"},
		{"(", ")"},
		{"（", "）"},
		{"【", "】"},
		{"<", ">"},
		{"Join at ", "."},
	}
	paths := []string{"/j/123", "/room/abc-1", "/wiki/Room_(4B)", "/call?id=42&mode=hd"}
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https"}).Draw(rt, "scheme")
		host := rapid.SampledFrom([]string{"meet.example.com", "vc.example.org"}).Draw(rt, "host")
		path := rapid.SampledFrom(paths).Draw(rt, "path")
		wrap := rapid.SampledFrom(wrappers).Draw(rt, "wrapper")
		wantURL := scheme + "://" + host + path

		start := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		addMin := rapid.IntRange(1, 480).Draw(rt, "add_min")
		offHours := rapid.IntRange(-11, 12).Draw(rt, "off_hours")
		loc := time.FixedZone("OFF", offHours*3600)
		wantEnd := start.Add(time.Duration(addMin) * time.Minute)
		endStr := wantEnd.In(loc).Format("2006-01-02T15:04Z07:00")

		it := &Item{
			Kind:    KindEvent,
			ID:      "ev-rapid",
			Title:   "Sync",
			At:      start,
			Content: "End: " + endStr + "\n" + wrap[0] + wantURL + wrap[1],
		}
		if got := it.EffectiveURL(); got != wantURL {
			rt.Fatalf("EffectiveURL() = %q, want %q (content=%q)", got, wantURL, it.Content)
		}
		if got := it.EffectiveEndAt(time.UTC); !got.Equal(wantEnd) {
			rt.Fatalf("EffectiveEndAt() = %v, want %v (endStr=%q)", got, wantEnd, endStr)
		}
	})
}

func TestEventEndTimeZonePrecedenceAndCrossAbbrevInference(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC) // 2026-12-21 16:30 PST

	t.Run("explicit known abbrev on End overrides header IANA zone from Start", func(t *testing.T) {
		cases := []struct {
			name    string
			content string
			want    time.Time
		}{
			{
				name:    "UTC end with America/Los_Angeles start header",
				content: "Start: 2026-12-21 16:30 PST (America/Los_Angeles)\nEnd: 2026-12-22 02:00 UTC",
				want:    time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC),
			},
			{
				name:    "EST end with America/Los_Angeles start header",
				content: "Start: 2026-12-21 16:30 PST (America/Los_Angeles); End: 2026-12-21 21:00 EST",
				want:    time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC),
			},
			{
				name:    "JST end with America/Los_Angeles start header",
				content: "Start: 2026-12-21 16:30 PST (America/Los_Angeles)\nEnd: 2026-12-22 11:00 JST",
				want:    time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				it := &Item{Kind: KindEvent, ID: "ev-tz-prec", Title: "Sync", At: start, Content: tc.content}
				if got := it.EffectiveEndAt(la); !got.Equal(tc.want) {
					t.Fatalf("EffectiveEndAt() = %v, want %v", got, tc.want)
				}
			})
		}
	})

	t.Run("ambiguous CST on End uses matching header IANA zone", func(t *testing.T) {
		shStart := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC) // 2026-12-21 09:00 CST (+08:00)
		it := &Item{
			Kind:    KindEvent,
			ID:      "ev-cst-header",
			Title:   "Morning check-in",
			At:      shStart,
			Content: "Start: 2026-12-21 09:00 CST (Asia/Shanghai)\nEnd: 2026-12-21 10:30 CST",
		}
		want := time.Date(2026, 12, 21, 2, 30, 0, 0, time.UTC)
		if got := it.EffectiveEndAt(la); !got.Equal(want) {
			t.Fatalf("EffectiveEndAt() = %v, want %v", got, want)
		}
	})

	t.Run("matching header IANA zone and matching start abbrev disambiguate Manila PST (+08:00)", func(t *testing.T) {
		manilaStart := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC) // 2026-12-21 09:00 PST (Asia/Manila, +08:00)
		want := time.Date(2026, 12, 21, 2, 30, 0, 0, time.UTC)
		cases := []struct {
			name    string
			content string
		}{
			{
				name:    "with Asia/Manila header IANA zone",
				content: "Start: 2026-12-21 09:00 PST (Asia/Manila)\nEnd: 2026-12-21 10:30 PST",
			},
			{
				name:    "without IANA zone inferred from matching Start PST",
				content: "Start: 2026-12-21 09:00 PST\nEnd: 2026-12-21 10:30 PST",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				it := &Item{Kind: KindEvent, ID: "ev-manila-pst", Title: "Manila sync", At: manilaStart, Content: tc.content}
				if got := it.EffectiveEndAt(la); !got.Equal(want) {
					t.Fatalf("EffectiveEndAt() = %v, want %v", got, want)
				}
			})
		}
	})

	t.Run("zoneless End still inherits header IANA zone from Start", func(t *testing.T) {
		it := &Item{
			Kind:    KindEvent,
			ID:      "ev-zoneless-header",
			Title:   "Sync",
			At:      start,
			Content: "Start: 2026-12-21 16:30 PST (America/Los_Angeles)\nEnd: 2026-12-21 18:00",
		}
		want := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
		if got := it.EffectiveEndAt(time.UTC); !got.Equal(want) {
			t.Fatalf("EffectiveEndAt() = %v, want %v", got, want)
		}
	})

	t.Run("unknown mismatched abbrev on End does not inherit Start offset or headerLoc or store zone", func(t *testing.T) {
		cases := []struct {
			name    string
			content string
		}{
			{
				name:    "IST end with PST start and no IANA zone",
				content: "Start: 2026-12-21 16:30 PST\nEnd: 2026-12-21 18:00 IST",
			},
			{
				name:    "IST end with PST America/Los_Angeles start header",
				content: "Start: 2026-12-21 16:30 PST (America/Los_Angeles)\nEnd: 2026-12-21 18:00 IST",
			},
			{
				name:    "standalone unknown abbrev without start",
				content: "End: 2026-12-21 18:00 IST",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				it := &Item{Kind: KindEvent, ID: "ev-mismatch", Title: "Sync", At: start, Content: tc.content}
				if got := it.EffectiveEndAt(la); !got.IsZero() {
					t.Fatalf("EffectiveEndAt() = %v, want zero for unresolved explicit zone", got)
				}
			})
		}
	})

	t.Run("12-hour AM/PM suffix is not stripped as a timezone abbreviation", func(t *testing.T) {
		earlyStart := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC) // 2026-12-21 05:00 PST
		cases := []struct {
			name    string
			content string
		}{
			{
				name:    "PM with header IANA zone",
				content: "Start: 2026-12-21 05:00 PST (America/Los_Angeles)\nEnd: 2026-12-21 06:00 PM",
			},
			{
				name:    "PM with same-field IANA zone",
				content: "End: 2026-12-21 06:00 PM (America/Los_Angeles)",
			},
			{
				name:    "PM without IANA zone",
				content: "Start: 2026-12-21 05:00 PM\nEnd: 2026-12-21 06:00 PM",
			},
			{
				name:    "AM without IANA zone",
				content: "End: 2026-12-21 06:00 AM",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				it := &Item{Kind: KindEvent, ID: "ev-ampm", Title: "Sync", At: earlyStart, Content: tc.content}
				if got := it.EffectiveEndAt(la); !got.IsZero() {
					t.Fatalf("EffectiveEndAt() = %v, want zero for unsupported 12-hour AM/PM format", got)
				}
			})
		}
	})
}

func TestRapidEventEndExplicitZonePrecedence(t *testing.T) {
	headerZones := []string{
		"America/Los_Angeles",
		"America/New_York",
		"Europe/London",
		"Asia/Tokyo",
		"Australia/Sydney",
	}
	knownAbbrevs := []string{"UTC", "GMT", "PST", "PDT", "EST", "EDT", "JST", "CET", "CEST", "SGT", "AEST"}

	rapid.Check(t, func(rt *rapid.T) {
		headerZoneName := rapid.SampledFrom(headerZones).Draw(rt, "header_zone")
		headerLoc, err := time.LoadLocation(headerZoneName)
		if err != nil {
			rt.Fatal(err)
		}
		endAbbrev := rapid.SampledFrom(knownAbbrevs).Draw(rt, "end_abbrev")
		endLoc := time.FixedZone(endAbbrev, eventZoneAbbrevs[endAbbrev])

		start := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		addMin := rapid.IntRange(15, 360).Draw(rt, "add_min")
		wantEnd := start.Add(time.Duration(addMin) * time.Minute)

		startStr := start.In(headerLoc).Format("2006-01-02 15:04") + " (" + headerZoneName + ")"
		endStr := wantEnd.In(endLoc).Format("2006-01-02 15:04") + " " + endAbbrev

		it := &Item{
			Kind:    KindEvent,
			ID:      "ev-rapid-tz",
			Title:   "Sync",
			At:      start,
			Content: "Start: " + startStr + "\nEnd: " + endStr,
		}
		if got := it.EffectiveEndAt(headerLoc); !got.Equal(wantEnd) {
			rt.Fatalf("EffectiveEndAt() = %v, want %v (content=%q)", got, wantEnd, it.Content)
		}
	})
}
