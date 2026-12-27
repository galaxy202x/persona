package recordingext

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

const (
	doneMeeting = "0f8fad5b-d9cb-469f-a165-70867728950f"
	liveMeeting = "0f8fad5b-d9cb-469f-a165-708677289510"
	morningPart = "0f8fad5b-d9cb-469f-a165-708677289511"
	eveningPart = "0f8fad5b-d9cb-469f-a165-708677289512"

	secretWords    = "The secret plan is to buy the harbour"
	noticedMinutes = `{"title":"Release review","headline":"` + secretWords + `",
		"points":[{"text":"` + secretWords + `","line":1}],"decisions":[{"text":"Keep the limit","line":1}],
		"actions":[{"what":"Write the test","line":1},{"what":"Send the notes","line":2}],"topics":[],"open":[],"debates":[]}`
)

// meetingUpload is a phone's upload of a meeting nobody named, with enough text for a title.
func meetingUpload(complete bool) map[string]any {
	start := time.Now().Add(-time.Hour).UTC()
	u := map[string]any{
		"revision": 1, "started_at": start.Format(time.RFC3339), "duration": 1800, "device": "phone", "kind": "meeting",
		"language": "en-US", "complete": complete,
		"segments": []any{
			map[string]any{"start": 1, "end": 30, "text": strings.Repeat(secretWords+". ", 12)},
			map[string]any{"start": 31, "end": 60, "text": "Send the notes"},
		},
	}
	if complete {
		u["ended_at"] = start.Add(30 * time.Minute).Format(time.RFC3339)
	}
	return u
}

func (h *captureHost) notices() []sessionport.DeliverRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.delivered)
}

// one is the only notice there is.
func (h *captureHost) one(t *testing.T) sessionport.DeliverRequest {
	t.Helper()
	all := h.notices()
	if len(all) != 1 {
		t.Fatalf("notices = %+v, want one", all)
	}
	return all[0]
}

func TestNoticesSpeakTheOwnersLanguageAndOpenTheRecording(t *testing.T) {
	type words struct{ title, body string }
	for language, want := range map[string]struct{ ready, failed, quiet, long, recap words }{
		"en": {
			ready:  words{"Meeting minutes are ready", "Release review · decisions: 1 · suggested to-dos: 2"},
			failed: words{"Couldn’t write meeting minutes", "Weekly · Model declined the request. Open the recording to regenerate them."},
			quiet:  words{"Still recording?", "“Weekly” is still recording, but no one has spoken for 20 minutes. End it?"},
			long:   words{"Still recording?", "“Weekly” has been recording for 3 hours. End it?"},
			recap:  words{"Your day recap is ready", "2026-12-01 · meetings: 2 · suggested to-dos: 3"},
		},
		"zh-Hans": {
			ready:  words{"会议纪要整理好了", "Release review · 决定 1 条 · 建议待办 2 条"},
			failed: words{"会议纪要生成失败", "Weekly · 模型拒绝生成纪要，可在录音详情页重新生成。"},
			quiet:  words{"会议还在录", "「Weekly」还在录，已经 20 分钟没人说话了。要结束吗？"},
			long:   words{"会议还在录", "「Weekly」已经录了 3 小时。要结束吗？"},
			recap:  words{"今天的全天回顾整理好了", "2026-12-01 · 会议 2 场 · 建议待办 3 条"},
		},
		"ja": {
			ready:  words{"議事録ができました", "Release review · 決定 1 件 · 提案された ToDo 2 件"},
			failed: words{"議事録を作成できませんでした", "Weekly · モデルが作成を拒否しました。録音の詳細ページから再生成できます。"},
			quiet:  words{"まだ録音中です", "「Weekly」はまだ録音中ですが、20 分間だれも話していません。終了しますか？"},
			long:   words{"まだ録音中です", "「Weekly」は 3 時間録音しています。終了しますか？"},
			recap:  words{"今日の 1 日のまとめができました", "2026-12-01 · 会議 2 件 · 提案された ToDo 3 件"},
		},
	} {
		check := func(t *testing.T, host *captureHost, want words, link string) {
			t.Helper()
			got := host.one(t)
			if got.Title != want.title || got.Body != want.body {
				t.Errorf("notice %q, %q; want %q, %q", got.Title, got.Body, want.title, want.body)
			}
			if got.Link != link {
				t.Errorf("link %q, want %q", got.Link, link)
			}
			if strings.Contains(got.Title+got.Body+got.Link, secretWords) {
				t.Errorf("the notice says what was said: %+v", got)
			}
		}
		t.Run(language, func(t *testing.T) {
			t.Run("minutes ready", func(t *testing.T) {
				host := newCaptureHost(t)
				host.language = language
				host.answers = func(string) string { return noticedMinutes }
				app := host.start(t)
				upload(t, app, doneMeeting, meetingUpload(true))
				app.background.run(t.Context())
				app.background.run(t.Context())
				check(t, host, want.ready, "/kb/recordings/"+doneMeeting)
			})
			t.Run("minutes failed", func(t *testing.T) {
				host := newCaptureHost(t)
				host.language = language
				app := host.start(t)
				u := meetingUpload(true)
				u["title"] = "Weekly"
				upload(t, app, doneMeeting, u)
				(summaryNotifier{app: app}).OnMinutesFailed(t.Context(), summarywriter.MinutesFailedEvent{ID: doneMeeting, Revision: 1, Reason: "refused"})
				check(t, host, want.failed, "/kb/recordings/"+doneMeeting)
			})
			t.Run("reminders", func(t *testing.T) {
				for reason, started := range map[string]time.Duration{"quiet": time.Hour, "long": 3 * time.Hour} {
					host := newCaptureHost(t)
					host.language = language
					app := host.start(t)
					u := botUpload(1, "listener", map[string]any{"started_at": time.Now().Add(-started).UTC().Format(time.RFC3339)})
					if reason == "long" { // somebody speaks all along
						host.audio[botMeeting] = started.Seconds()
						u["segments"] = []any{map[string]any{"start": 1, "end": started.Seconds(), "text": secretWords}}
					}
					upload(t, app, botMeeting, u)
					app.maintenance.run(t.Context())
					var got []sessionport.DeliverRequest
					for _, n := range host.notices() {
						if strings.Contains(n.OccurrenceKey, ":"+reason+":") {
							got = append(got, n)
						}
					}
					host.mu.Lock()
					host.delivered = got
					host.mu.Unlock()
					check(t, host, map[string]words{"quiet": want.quiet, "long": want.long}[reason], "/meetings")
				}
			})
			t.Run("day recap", func(t *testing.T) {
				host := newCaptureHost(t)
				host.language = language
				app := host.start(t)
				shared := `{"from":1,"to":2,"kind":"meeting","title":"` + secretWords + `","meeting":{"kind":"events","id":"e1"}}`
				host.day(morningPart, "2026-12-01", `{"day":"2026-12-01","summary":"`+secretWords+`","timeline":[`+shared+`,
					{"from":3,"to":4,"kind":"meeting","title":"Unmatched"},{"from":5,"to":6,"kind":"outside","title":"Lunch"}],
					"actions":[{"what":"`+secretWords+`","at":1},{"what":"b","at":2}]}`)
				host.day(eveningPart, "2026-12-01", `{"day":"2026-12-01","timeline":[`+shared+`,
					{"from":3,"to":4,"kind":"meeting","title":"Other","meeting":{"kind":"meetings","id":"m1"}}],"actions":[{"what":"c","at":1}]}`)
				host.day(liveMeeting, "2026-11-30", `{"day":"2026-11-30","actions":[{"what":"another day's","at":1}]}`)
				took, err := (summaryNotifier{app: app}).OnDayRecapWritten(t.Context(), summarywriter.DayRecapWrittenEvent{
					ID: morningPart, PendingChannels: []string{"app", "feishu", "channels"},
				})
				if err != nil || !slices.Equal(took, []string{"app", "feishu", "channels"}) {
					t.Fatalf("took %q, %v", took, err)
				}
				check(t, host, want.recap, "/kb/recordings/"+morningPart)
			})
		})
	}
}

func TestANoticeSaysOnlyWhatCouldBeRead(t *testing.T) {
	t.Run("minutes", func(t *testing.T) {
		host := newCaptureHost(t)
		app := host.start(t)
		u := meetingUpload(true)
		u["title"] = "Weekly"
		upload(t, app, doneMeeting, u) // no minutes are stored
		(summaryNotifier{app: app}).OnMinutesWritten(t.Context(), summarywriter.MinutesWrittenEvent{ID: doneMeeting, Version: 1})
		if got := host.one(t); got.Body != "Weekly" {
			t.Errorf("body %q, want the recording's name", got.Body)
		}
	})
	t.Run("day recap", func(t *testing.T) {
		host := newCaptureHost(t)
		app := host.start(t)
		host.day(morningPart, "2026-12-01", `{"day":"2026-12-01","actions":[{"what":"a","at":1}]}`)
		host.broken = "/list"
		if _, err := (summaryNotifier{app: app}).OnDayRecapWritten(t.Context(), summarywriter.DayRecapWrittenEvent{
			ID: morningPart, PendingChannels: []string{"app"}}); err != nil {
			t.Fatal(err)
		}
		if got := host.one(t); got.Title == "" || got.Body != "" {
			t.Errorf("notice %q, %q; want the title alone", got.Title, got.Body)
		}
	})
}

// day stores an all-day recording's part with its recap.
func (h *captureHost) day(id, day, recap string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	meta, _ := json.Marshal(map[string]any{"id": id, "kind": "day", "day": day, "revision": 1, "recap_version": 1})
	h.recs[kbdoc.DomainID(id)] = &hostRecord{rev: 1, files: map[string][]byte{},
		parts: map[kbdoc.DocKind][]byte{kbdoc.DocMeta: meta, kbdoc.DocRecap: []byte(recap)}}
}

func TestEveryNoticeWordIsInEveryLanguage(t *testing.T) {
	english := noticeWords["en"]
	for language, words := range noticeWords {
		keys := func(m map[string]string) []string {
			return slices.DeleteFunc(slices.Sorted(maps.Keys(m)), func(k string) bool { return strings.HasSuffix(k, "_one") })
		}
		if got, want := keys(words), keys(english); !slices.Equal(got, want) {
			t.Errorf("%s has %q, want %q", language, got, want)
		}
		for key, text := range words {
			if text == "" {
				t.Errorf("%s %s is empty", language, key)
			}
		}
	}
	if len(noticeWords) != 3 {
		t.Errorf("%d languages, want 3", len(noticeWords))
	}
}

// The program as production builds it: while the model is still at a finished meeting's minutes, a meeting that goes on
// gets its title, and both cost the one call each that they did one after the other.
func TestALiveTitleComesWhileMinutesAreWritten(t *testing.T) {
	host := newCaptureHost(t)
	started, finish := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	asked := map[string]int{}
	host.answers = func(slot string) string {
		mu.Lock()
		asked[slot]++
		first := asked[slot] == 1
		mu.Unlock()
		if slot == sessionport.ModelSlotTitle {
			return `{"title":"Harbour talk","keep":false}`
		}
		if first {
			close(started)
		}
		<-finish
		return noticedMinutes
	}
	end := sync.OnceFunc(func() { close(finish) })
	defer end()
	app := host.start(t)
	upload(t, app, doneMeeting, meetingUpload(true))
	app.background.start(t.Context())
	waitBackgroundSignal(t, started, "the minutes")
	upload(t, app, liveMeeting, meetingUpload(false))
	app.background.wakeUp()
	within(t, "the live title", func() bool { return host.doc(t, liveMeeting, kbdoc.DocMeta)["ai_title"] == "Harbour talk" })
	if host.doc(t, doneMeeting, kbdoc.DocMeta)["minutes_state"] == "ready" {
		t.Fatal("the minutes did not take their time")
	}
	end()
	within(t, "the minutes", func() bool { return host.doc(t, doneMeeting, kbdoc.DocMeta)["minutes_state"] == "ready" })
	for range 3 {
		app.background.wakeUp()
	}
	if err := app.background.drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := map[string]int{sessionport.ModelSlotTitle: 1, sessionport.ModelSlotMinutes: 1}; !maps.Equal(asked, want) {
		t.Errorf("model calls %v, want %v", asked, want)
	}
}

func within(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); <-time.After(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}
