package kb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"pgregory.net/rapid"
)

func TestModelImportanceReadsWhatModelsWrite(t *testing.T) {
	cases := map[string]string{
		`"P0"`: "P0", `"P1"`: "P1", `"P2"`: "P2", `"P3"`: "P3",
		`"p0"`: "P0", `"p1"`: "P1", `" P2 "`: "P2", `"\tp3\n"`: "P3",
		`"\u00501"`: "P1",
		`0`:         "P0", `1`: "P1", `2`: "P2", `3`: "P3",
		`"0"`: "P0", `"1"`: "P1", `" 2 "`: "P2", `"3"`: "P3",
		`0.0`: "P0", `1.0`: "P1", `2.0`: "P2", `3.0`: "P3", `"2.0"`: "P2", `2e0`: "P2",
		`4`: "", `80`: "", `100`: "", `-1`: "", `-0`: "", `1.5`: "",
		`"80"`: "", `"-1"`: "", `"+1"`: "", `"4"`: "", `"0_1"`: "", `"0x1p0"`: "",
		`"NaN"`: "", `"Inf"`: "", `"high"`: "", `"P4"`: "", `"P-1"`: "", `""`: "",
		`true`: "", `false`: "", `{}`: "", `[]`: "", `null`: "",
	}
	for in, want := range cases {
		var v struct {
			Importance modelImportance `json:"importance"`
		}
		if err := json.Unmarshal([]byte(`{"importance":`+in+`}`), &v); err != nil {
			t.Errorf("%s: unexpected error: %v", in, err)
			continue
		}
		if got := v.Importance.String(); got != want {
			t.Errorf("%s: importance = %q, want %q", in, got, want)
		}
	}

	// Absent field leaves zero value.
	var absent struct {
		Importance modelImportance `json:"importance"`
	}
	if err := json.Unmarshal([]byte(`{}`), &absent); err != nil || absent.Importance.String() != "" {
		t.Errorf("absent: importance = %q, %v; want empty", absent.Importance.String(), err)
	}

	// Reusing a populated struct with null or out-of-range value clears the prior value.
	reused := struct {
		Importance modelImportance `json:"importance"`
	}{Importance: modelImportance{value: "P1"}}
	if err := json.Unmarshal([]byte(`{"importance":null}`), &reused); err != nil || reused.Importance.String() != "" {
		t.Errorf("reused null: importance = %q, %v; want empty", reused.Importance.String(), err)
	}
	reused.Importance = modelImportance{value: "P2"}
	if err := json.Unmarshal([]byte(`{"importance":80}`), &reused); err != nil || reused.Importance.String() != "" {
		t.Errorf("reused 80: importance = %q, %v; want empty", reused.Importance.String(), err)
	}

	// MarshalJSON round-trips cleanly as a JSON string.
	raw, err := json.Marshal(struct {
		Importance modelImportance `json:"importance"`
	}{Importance: modelImportance{value: "P1"}})
	if err != nil || string(raw) != `{"importance":"P1"}` {
		t.Errorf("MarshalJSON = %s, %v; want %s", raw, err, `{"importance":"P1"}`)
	}
}

func TestModelImportancePropertyRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var raw []byte
		switch rapid.IntRange(0, 6).Draw(t, "kind") {
		case 0:
			// Arbitrary integer (both in-range and out-of-range).
			n := rapid.IntRange(-200, 200).Draw(t, "int")
			raw = []byte(strconv.Itoa(n))
			var m modelImportance
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("int %d returned error: %v", n, err)
			}
			if n >= 0 && n <= 3 {
				want := "P" + strconv.Itoa(n)
				if m.String() != want {
					t.Fatalf("int %d = %q, want %q", n, m.String(), want)
				}
			} else if m.String() != "" {
				t.Fatalf("out-of-range int %d = %q, want empty", n, m.String())
			}
			return
		case 1:
			// Valid P0-P3 with random case and whitespace.
			tier := rapid.IntRange(0, 3).Draw(t, "tier")
			prefix := rapid.SampledFrom([]string{"P", "p"}).Draw(t, "p")
			padL := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(t, "padL")
			padR := rapid.SampledFrom([]string{"", " ", "\n"}).Draw(t, "padR")
			raw, _ = json.Marshal(padL + prefix + strconv.Itoa(tier) + padR)
			var m modelImportance
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("valid string %s returned error: %v", raw, err)
			}
			want := "P" + strconv.Itoa(tier)
			if m.String() != want {
				t.Fatalf("valid string %s = %q, want %q", raw, m.String(), want)
			}
			return
		case 2:
			// Arbitrary float.
			f := rapid.Float64Range(-1000, 1000).Draw(t, "float")
			if math.IsNaN(f) || math.IsInf(f, 0) {
				raw = []byte("null")
			} else {
				raw = []byte(strconv.FormatFloat(f, 'f', -1, 64))
			}
		case 3:
			// Arbitrary string.
			raw, _ = json.Marshal(rapid.String().Draw(t, "str"))
		case 4:
			raw = []byte(rapid.SampledFrom([]string{"null", "true", "false", "{}", "[]", `{"level":1}`, `["P1"]`}).Draw(t, "other"))
		case 5:
			// Quoted integer.
			n := rapid.IntRange(-200, 200).Draw(t, "qint")
			raw, _ = json.Marshal(strconv.Itoa(n))
		case 6:
			// Numeric string with tricky punctuation/prefixes.
			raw, _ = json.Marshal(rapid.SampledFrom([]string{"+0", "+1", "-0", "0_1", "0x1p0", "1.5", "2.00", "3e0", "P00", "P 1"}).Draw(t, "tricky"))
		}
		var m modelImportance
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("json %s returned error: %v", raw, err)
		}
		got := m.String()
		if got != "" && !importanceRe.MatchString(got) {
			t.Fatalf("json %s decoded to invalid importance %q", raw, got)
		}
	})
}

func inMemoryModelReplying(text string) *ai.Client {
	return ai.NewDelegate(ai.Config{Model: "m"}, func(context.Context, ai.Request) (ai.Reply, error) {
		return ai.Reply{Text: text}, nil
	})
}

func TestDigestsTolerateNonStringImportance(t *testing.T) {
	t.Run("chatDigest numeric 1 normalizes to P1", func(t *testing.T) {
		e := testEngine(t, inMemoryModelReplying(`{"summary":"Release discussion.","one_line":"Release","importance":1,"relevance":80,"tags":["release"],"projects":[],"people":[]}`))
		c := dueChat(t, e)
		if err := e.Compress(context.Background(), c); err != nil {
			t.Fatalf("Compress: %v", err)
		}
		got, _ := e.Store.Chat(c.ID)
		if got.Importance != "P1" || got.Relevance != 80 || got.Pending != 0 || got.CompressFailures != 0 {
			t.Errorf("chat = imp %q rel %d pending %d failures %d; want P1 / 80 / 0 / 0", got.Importance, got.Relevance, got.Pending, got.CompressFailures)
		}
		if e.Store.Summary(KindChat, c.ID) == "" {
			t.Error("summary was not written")
		}
	})

	t.Run("chatDigest out-of-range numeric 80 keeps existing importance and summary", func(t *testing.T) {
		e := testEngine(t, inMemoryModelReplying(`{"summary":"Routine sync.","one_line":"Sync","importance":80,"relevance":55,"tags":["sync"],"projects":[],"people":[]}`))
		c := dueChat(t, e)
		c.Importance = "P2"
		if err := e.Store.PutChat(c); err != nil {
			t.Fatal(err)
		}
		if err := e.Compress(context.Background(), c); err != nil {
			t.Fatalf("Compress: %v", err)
		}
		got, _ := e.Store.Chat(c.ID)
		if got.Importance != "P2" || got.Relevance != 55 || got.Pending != 0 || got.CompressFailures != 0 {
			t.Errorf("chat = imp %q rel %d pending %d failures %d; want P2 / 55 / 0 / 0", got.Importance, got.Relevance, got.Pending, got.CompressFailures)
		}
		if e.Store.Summary(KindChat, c.ID) == "" {
			t.Error("summary was not written")
		}
	})

	t.Run("projectDigest numeric and out-of-range importance", func(t *testing.T) {
		now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		e := testEngine(t, inMemoryModelReplying(`{"summary":"Alpha progress.","one_line":"Alpha","goal":"Ship","kind":"short","status":"active","importance":2,"relevance":70,"tags":["alpha"],"keywords":["alpha"]}`))
		if err := e.Store.PutProject(&Project{Slug: "alpha", Name: "Alpha", Kind: "short", Status: "active", Dirty: true, Created: now, Updated: now}); err != nil {
			t.Fatal(err)
		}
		if n := e.RefreshProjects(context.Background(), 2); n != 1 {
			t.Fatalf("RefreshProjects = %d, want 1", n)
		}
		p, _ := e.Store.Project("alpha")
		if p.Importance != "P2" || p.Relevance != 70 {
			t.Errorf("project alpha = %q / %d, want P2 / 70", p.Importance, p.Relevance)
		}

		e.Model = inMemoryModelReplying(`{"summary":"Beta progress.","one_line":"Beta","goal":"Ship","kind":"short","status":"active","importance":80,"relevance":65,"tags":["beta"],"keywords":["beta"]}`)
		if err := e.Store.PutProject(&Project{Slug: "beta", Name: "Beta", Kind: "short", Status: "active", Dirty: true, Created: now, Updated: now, Tagging: Tagging{Importance: "P1"}}); err != nil {
			t.Fatal(err)
		}
		if n := e.RefreshProjects(context.Background(), 2); n != 1 {
			t.Fatalf("RefreshProjects beta = %d, want 1", n)
		}
		pb, _ := e.Store.Project("beta")
		if pb.Importance != "P1" || pb.Relevance != 65 {
			t.Errorf("project beta = %q / %d, want preserved P1 / 65", pb.Importance, pb.Relevance)
		}
	})

	t.Run("itemTags batch tolerates numeric, lowercase, and out-of-range importance", func(t *testing.T) {
		now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		e := testEngine(t, inMemoryModelReplying(`{"items":[
			{"id":"docs/d1","importance":1,"relevance":80,"tags":["spec"],"project":"","note":"important"},
			{"id":"docs/d2","importance":" p2 ","relevance":50,"tags":["notes"],"project":"","note":"normal"},
			{"id":"docs/d3","importance":80,"relevance":30,"tags":["misc"],"project":"","note":"bad num"}
		]}`))
		for _, it := range []*Item{
			{Kind: KindDoc, ID: "d1", Title: "Doc 1", Content: "Body 1", At: now},
			{Kind: KindDoc, ID: "d2", Title: "Doc 2", Content: "Body 2", At: now},
			{Kind: KindDoc, ID: "d3", Title: "Doc 3", Content: "Body 3", At: now, Tagging: Tagging{Importance: "P3"}},
		} {
			if err := e.Store.PutItem(it); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.TagItems(context.Background(), 2); err != nil {
			t.Fatalf("TagItems: %v", err)
		}
		d1, _ := e.Store.Item(KindDoc, "d1")
		d2, _ := e.Store.Item(KindDoc, "d2")
		d3, _ := e.Store.Item(KindDoc, "d3")
		if d1.Importance != "P1" || d1.TaggedAt.IsZero() {
			t.Errorf("d1 = imp %q tagged %v; want P1 and tagged", d1.Importance, d1.TaggedAt)
		}
		if d2.Importance != "P2" || d2.TaggedAt.IsZero() {
			t.Errorf("d2 = imp %q tagged %v; want P2 and tagged", d2.Importance, d2.TaggedAt)
		}
		if d3.Importance != "P3" || d3.Relevance != 30 || d3.TaggedAt.IsZero() {
			t.Errorf("d3 = imp %q rel %d tagged %v; want preserved P3 / 30 and tagged", d3.Importance, d3.Relevance, d3.TaggedAt)
		}
	})

	t.Run("recordingSummary tolerates numeric importance", func(t *testing.T) {
		e := testEngine(t, inMemoryModelReplying(`{"title":"Weekly sync","summary":"Release on Friday.","one_line":"Friday","importance":1,"relevance":80,"tags":["sync"]}`))
		now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
		if _, err := e.PutRecording(recID, recUpload(1, now.Add(-time.Hour), true, "release first", "Friday rollout"), now); err != nil {
			t.Fatal(err)
		}
		if n := e.SummarizeRecordings(context.Background(), 3); n != 1 {
			t.Fatalf("summarized %d, want 1", n)
		}
		r, _ := e.Store.Recording(recID)
		if r.Importance != "P1" || r.Relevance != 80 || r.AITitle != "Weekly sync" {
			t.Errorf("recording = %q / %d / %q, want P1 / 80 / \"Weekly sync\"", r.Importance, r.Relevance, r.AITitle)
		}
	})
}

func TestCompressFormatErrorUsesBoundedBackoffAndClearsOnRestart(t *testing.T) {
	cases := []struct {
		name  string
		reply string
	}{
		{name: "unmarshal_type_error", reply: `{"summary":123,"one_line":"x"}`},
		{name: "syntax_error", reply: `{"summary": broken}`},
		{name: "no_object", reply: `I cannot produce JSON right now.`},
		{name: "unterminated", reply: `{"summary":"still open`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
			e := testEngine(t, inMemoryModelReplying(tc.reply))
			e.SetClock(func() time.Time { return now })
			at := now.Add(-time.Hour)
			c := &Chat{ID: "lark-chat-" + tc.name, Source: "lark", SourceID: tc.name, Kind: "dm", Name: "Example", Created: at.Add(-time.Hour), LastAt: at}
			if err := e.Store.PutChat(c); err != nil {
				t.Fatal(err)
			}
			if err := e.Store.AppendMessages(c, []Line{{At: at, Sender: "Example", Text: "Synthetic message"}}); err != nil {
				t.Fatal(err)
			}
			c.Pending = 1
			if err := e.Store.PutChat(c); err != nil {
				t.Fatal(err)
			}

			wantWaits := []time.Duration{
				5 * time.Minute,
				10 * time.Minute,
				20 * time.Minute,
				30 * time.Minute,
				30 * time.Minute,
			}
			for i, want := range wantWaits {
				err := e.Compress(context.Background(), c)
				if err == nil {
					t.Fatalf("attempt %d: expected error", i+1)
				}
				got, _ := e.Store.Chat(c.ID)
				if got.CompressFailReason != compressFailFormat {
					t.Fatalf("attempt %d: reason = %q, want %q (err=%v)", i+1, got.CompressFailReason, compressFailFormat, err)
				}
				if got.CompressBackoffRev != compressBackoffRev {
					t.Fatalf("attempt %d: rev = %d, want %d", i+1, got.CompressBackoffRev, compressBackoffRev)
				}
				if got.CompressFailures != i+1 {
					t.Fatalf("attempt %d: failures = %d, want %d", i+1, got.CompressFailures, i+1)
				}
				if wait := got.CompressRetryAt.Sub(now); wait != want {
					t.Fatalf("attempt %d: wait = %s, want %s", i+1, wait, want)
				}
				// Advance clock to next retry time so Compress runs again.
				now = got.CompressRetryAt
			}

			// Even after many consecutive format failures, wait never exceeds compressFormatRetryMax.
			got, _ := e.Store.Chat(c.ID)
			got.CompressFailures = 40
			if err := e.Store.PutChat(got); err != nil {
				t.Fatal(err)
			}
			if err := e.Compress(context.Background(), got); err == nil {
				t.Fatal("expected error at high failure count")
			}
			got, _ = e.Store.Chat(c.ID)
			if wait := got.CompressRetryAt.Sub(now); wait != compressFormatRetryMax {
				t.Fatalf("high failure count wait = %s, want %s", wait, compressFormatRetryMax)
			}

			// Restart clears format-classified backoff immediately and idempotently.
			if isDue(e, c.ID, now) {
				t.Fatal("chat should wait during bounded format backoff before restart")
			}
			if n := e.ClearStaleCompressBackoff(); n != 1 {
				t.Fatalf("ClearStaleCompressBackoff = %d, want 1", n)
			}
			if n := e.ClearStaleCompressBackoff(); n != 0 {
				t.Fatalf("second ClearStaleCompressBackoff = %d, want 0", n)
			}
			cleared, _ := e.Store.Chat(c.ID)
			if cleared.CompressFailures != 0 || !cleared.CompressRetryAt.IsZero() || cleared.CompressFailReason != "" || cleared.CompressBackoffRev != compressBackoffRev {
				t.Fatalf("cleared chat = %+v", cleared)
			}
			if !isDue(e, c.ID, now) {
				t.Fatal("chat should be due immediately after ClearStaleCompressBackoff")
			}
		})
	}
}

func TestClearStaleCompressBackoffClearsRev1StuckAndFormatWhilePreservingOtherAndRefused(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	e := &Engine{Store: store, Model: &fakeModel{}}
	e.SetClock(func() time.Time { return now })

	seed := func(id string, c *Chat) {
		t.Helper()
		c.ID = id
		c.Source = "lark"
		c.SourceID = id
		c.Name = id
		c.Kind = "group"
		c.Created = now.Add(-4 * time.Hour)
		c.LastAt = now.Add(-time.Hour)
		if err := store.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}

	// Pre-fix rev 1 chat stuck in 6h backoff with empty CompressFailReason (the numeric importance regression).
	seed("rev1-stuck", &Chat{
		Pending:            5,
		CompressFailures:   7,
		CompressRetryAt:    now.Add(6 * time.Hour),
		CompressFailReason: "",
		CompressBackoffRev: 1,
	})
	// Current rev chat backed off on a deterministic format error: cleared on restart.
	seed("rev-current-format", &Chat{
		Pending:            3,
		CompressFailures:   2,
		CompressRetryAt:    now.Add(10 * time.Minute),
		CompressFailReason: compressFailFormat,
		CompressBackoffRev: compressBackoffRev,
	})
	// Current rev chat backed off on a transient provider/network error (empty reason): must be preserved.
	seed("rev-current-transient", &Chat{
		Pending:            3,
		CompressFailures:   4,
		CompressRetryAt:    now.Add(80 * time.Minute),
		CompressFailReason: "",
		CompressBackoffRev: compressBackoffRev,
	})

	if n := e.ClearStaleCompressBackoff(); n != 2 {
		t.Fatalf("ClearStaleCompressBackoff = %d, want 2", n)
	}
	if n := e.ClearStaleCompressBackoff(); n != 0 {
		t.Fatalf("second ClearStaleCompressBackoff = %d, want 0", n)
	}

	stuck, _ := store.Chat("rev1-stuck")
	if stuck.CompressFailures != 0 || !stuck.CompressRetryAt.IsZero() || stuck.CompressBackoffRev != compressBackoffRev {
		t.Fatalf("rev1-stuck after clear = %+v", stuck)
	}
	fmtChat, _ := store.Chat("rev-current-format")
	if fmtChat.CompressFailures != 0 || !fmtChat.CompressRetryAt.IsZero() || fmtChat.CompressFailReason != "" {
		t.Fatalf("rev-current-format after clear = %+v", fmtChat)
	}
	transient, _ := store.Chat("rev-current-transient")
	if transient.CompressFailures != 4 || !transient.CompressRetryAt.Equal(now.Add(80*time.Minute)) {
		t.Fatalf("rev-current-transient should keep backoff, got %+v", transient)
	}

	// Verify wrapped format errors are classified while refusal still settles cleanly without backoff.
	wrappedTypeErr := fmt.Errorf("decode digest: %w", &json.UnmarshalTypeError{Value: "number", Field: "importance"})
	if err := e.compressFailed(context.Background(), stuck, compressWindow{}, wrappedTypeErr); err == nil {
		t.Fatal("expected error from compressFailed")
	}
	stuck, _ = store.Chat("rev1-stuck")
	if stuck.CompressFailReason != compressFailFormat || stuck.CompressRetryAt.Sub(now) != compressFormatRetry {
		t.Fatalf("wrapped type error state = %+v", stuck)
	}

	if err := e.compressFailed(context.Background(), stuck, compressWindow{}, ai.ErrRefused); !errors.Is(err, ai.ErrRefused) {
		t.Fatalf("refusal err = %v, want ErrRefused", err)
	}
	stuck, _ = store.Chat("rev1-stuck")
	if stuck.Pending != 0 || stuck.CompressFailures != 0 || !stuck.CompressRetryAt.IsZero() || stuck.CompressFailReason != "" {
		t.Fatalf("refusal should settle without backoff, got %+v", stuck)
	}
}

func TestCompressBackoffStateRapid(t *testing.T) {
	baseDir := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp(baseDir, "rapid-*")
		if err != nil {
			t.Fatal(err)
		}
		store, err := NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		e := &Engine{Store: store}
		e.SetClock(func() time.Time { return now })
		c := &Chat{
			ID:                 "lark-rapid",
			Source:             "lark",
			SourceID:           "rapid",
			Kind:               "group",
			Name:               "Rapid",
			Pending:            2,
			Created:            now.Add(-2 * time.Hour),
			LastAt:             now.Add(-time.Hour),
			CompressBackoffRev: rapid.IntRange(0, compressBackoffRev).Draw(t, "initial_rev"),
		}
		if err := store.PutChat(c); err != nil {
			t.Fatal(err)
		}

		steps := rapid.IntRange(1, 12).Draw(t, "steps")
		for i := range steps {
			cur, _ := store.Chat(c.ID)
			if cur.Pending == 0 {
				cur.Pending = 1
				if err := store.PutChat(cur); err != nil {
					t.Fatal(err)
				}
			}
			op := rapid.SampledFrom([]string{"format_type", "format_syntax", "format_noobj", "truncated", "transient", "refused", "restart"}).Draw(t, fmt.Sprintf("op_%d", i))
			switch op {
			case "format_type", "format_syntax", "format_noobj":
				var err error
				switch op {
				case "format_type":
					err = &json.UnmarshalTypeError{Value: "number", Field: "importance"}
				case "format_syntax":
					err = json.Unmarshal([]byte("{"), &chatDigest{})
				case "format_noobj":
					err = ai.ErrNoObject
				}
				_ = e.compressFailed(context.Background(), cur, compressWindow{}, err)
				after, _ := store.Chat(c.ID)
				if after.CompressFailReason != compressFailFormat {
					t.Fatalf("%s: reason = %q, want %q", op, after.CompressFailReason, compressFailFormat)
				}
				wait := after.CompressRetryAt.Sub(now)
				if wait < compressFormatRetry || wait > compressFormatRetryMax {
					t.Fatalf("%s: wait %s outside [%s, %s]", op, wait, compressFormatRetry, compressFormatRetryMax)
				}
			case "truncated":
				_ = e.compressFailed(context.Background(), cur, compressWindow{}, ai.ErrTruncated)
				after, _ := store.Chat(c.ID)
				if after.CompressFailReason != compressFailTruncated {
					t.Fatalf("truncated: reason = %q", after.CompressFailReason)
				}
			case "transient":
				_ = e.compressFailed(context.Background(), cur, compressWindow{}, errors.New("http 503"))
				after, _ := store.Chat(c.ID)
				if after.CompressFailReason != "" {
					t.Fatalf("transient: reason = %q, want empty", after.CompressFailReason)
				}
				wait := after.CompressRetryAt.Sub(now)
				if wait < compressRetry || wait > compressRetryMax {
					t.Fatalf("transient: wait %s outside [%s, %s]", wait, compressRetry, compressRetryMax)
				}
			case "refused":
				_ = e.compressFailed(context.Background(), cur, compressWindow{}, ai.ErrRefused)
				after, _ := store.Chat(c.ID)
				if after.Pending != 0 || after.CompressFailures != 0 || !after.CompressRetryAt.IsZero() || after.CompressFailReason != "" {
					t.Fatalf("refused: state = %+v", after)
				}
			case "restart":
				before, _ := store.Chat(c.ID)
				expectClear := shouldClearCompressBackoff(before)
				n := e.ClearStaleCompressBackoff()
				if expectClear && n != 1 || !expectClear && n != 0 {
					t.Fatalf("restart: cleared = %d, expectClear = %v (before=%+v)", n, expectClear, before)
				}
				if n2 := e.ClearStaleCompressBackoff(); n2 != 0 {
					t.Fatalf("second restart cleared = %d, want 0", n2)
				}
			}
			now = now.Add(time.Minute)
		}
	})
}

func TestCompressPromptClarifiesStringImportanceFormat(t *testing.T) {
	// Ensure the English compress prompt explicitly documents JSON string importance values.
	m := &captureModel{reply: `{}`}
	ge := goldenEngine(t, m)
	setKnowledgeLanguage(ge, m, "en")
	at := time.Date(2026, 10, 30, 10, 0, 0, 0, goldenZone)
	ch := &Chat{ID: "lark-imp-prompt", Source: "lark", SourceID: "imp", Kind: "group", Name: "Test", Created: at, LastAt: at, Pending: 1}
	if err := ge.Store.PutChat(ch); err != nil {
		t.Fatal(err)
	}
	if err := ge.Store.AppendMessages(ch, []Line{{At: at, Sender: "A", Text: "hello"}}); err != nil {
		t.Fatal(err)
	}
	if err := ge.Compress(context.Background(), ch); err != nil {
		t.Fatal(err)
	}
	if len(m.calls) != 1 || !strings.Contains(m.calls[0][0], `"P0"|"P1"|"P2"|"P3"`) {
		t.Fatalf("english compress system prompt missing explicit string importance format: %v", m.calls)
	}
}
