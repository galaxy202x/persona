package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func modelAnswer(text string) wire.ModelCompleteResult {
	return wire.ModelCompleteResult{Text: text, Model: "fixture", StopReason: "end_turn", Usage: wire.ModelUsage{Requests: 1}}
}

func TestTruncatedActivityKeepsTheDayAndNamesWhatIsMissing(test *testing.T) {
	cases := map[wire.ActivityReadParamsSelector]struct {
		part   string
		source reviewSource
		fill   func(*wire.ActivityReadResult, time.Time)
	}{
		wire.ActivityReadParamsOwnerWords: {"owner_wrote", reviewSourceConversations, func(result *wire.ActivityReadResult, at time.Time) {
			result.Words = []wire.ActivityOwnerWord{{At: at, Conversation: "Plans", Text: "Partial evidence"}}
		}},
		wire.ActivityReadParamsOwnerAgentWords: {"owner_told_agents", reviewSourceAgents, func(result *wire.ActivityReadResult, at time.Time) {
			result.AgentWords = []wire.ActivityAgentWord{{At: at, Agent: "Design", Text: "Partial evidence"}}
		}},
		wire.ActivityReadParamsAgentConclusions: {"agents_concluded", reviewSourceAgents, func(result *wire.ActivityReadResult, at time.Time) {
			result.Conclusions = []wire.ActivityConclusion{{At: at, Agent: "Design", Line: "Partial evidence"}}
		}},
		wire.ActivityReadParamsChatDays: {"chats", reviewSourceChats, func(result *wire.ActivityReadResult, at time.Time) {
			result.Days = []wire.ActivityChatDay{{Date: at.Format(time.DateOnly), Chat: "Design", Kind: "chat", Lines: []string{"Partial evidence"}}}
		}},
		wire.ActivityReadParamsProjectActivity: {"project_timelines", reviewSourceKnowledge, func(result *wire.ActivityReadResult, _ time.Time) {
			result.Projects = []wire.ActivityProjectLine{{Project: "app", Line: "Partial evidence"}}
		}},
		wire.ActivityReadParamsMeetingMinutes: {"meetings", reviewSourceKnowledge, func(result *wire.ActivityReadResult, at time.Time) {
			result.Meetings = []wire.ActivityMinutes{{Title: "Partial evidence", At: at}}
		}},
	}
	for _, selector := range wire.ActivityReadParamsSelectors {
		test.Run(string(selector), func(test *testing.T) {
			fixture := testService(test, friday)
			ctx := test.Context()
			day := friday.Truncate(24*time.Hour).AddDate(0, 0, -1)
			want, read := cases[selector]
			answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
				result := activityResult(query)
				if query.Selector == selector {
					result.Truncated = true
					if read {
						want.fill(&result, day.Add(10*time.Hour))
					}
				}
				return result, nil
			})
			if !read {
				if fixture.gather(ctx, reviewSettingsSources{Assistant: true}, day, friday).messagesRead() {
					test.Fatal("counted partial hours as complete")
				}
				return
			}
			var prompt string
			answer(fixture.host, "model.complete", func(input wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
				prompt = input.Messages[0].Content
				return modelAnswer("- Partial evidence\n- The record leaves part of the day out"), nil
			})
			on := contentOn{true, true, true, true}
			entry, err := fixture.digestFor(ctx, on, "en", time.UTC, day, friday)
			if err != nil {
				test.Fatalf("a cut-short source failed the day: %v", err)
			}
			if entry.Text == "" || !slices.Equal(entry.Missing, []reviewSource{want.source}) {
				test.Fatalf("lost the day's evidence or its missing source: %+v", entry)
			}
			if !strings.Contains(prompt, "Partial evidence") || !strings.Contains(prompt, `"incomplete":["`+want.part+`"]`) {
				test.Fatalf("the model was not told what is missing: %s", prompt)
			}
			raw, _, err := fixture.load(ctx, digestKey+day.Format(time.DateOnly))
			must(test, err)
			var kept digest
			if json.Unmarshal(raw, &kept) != nil || kept.Text != entry.Text || !slices.Equal(kept.Missing, entry.Missing) {
				test.Fatalf("did not keep the partial day with what it misses: %s", raw)
			}
		})
	}
}

func TestPartialWeekShowsIncompleteCoverage(test *testing.T) {
	fixture := testService(test, friday)
	ctx := test.Context()
	end := friday.Truncate(24 * time.Hour)
	start := end.AddDate(0, 0, -2)
	answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
		result := activityResult(query)
		if query.From.Equal(start) {
			result.Words = []wire.ActivityOwnerWord{{At: start.Add(time.Hour), Text: "Partial evidence"}}
			result.Truncated = true
		}
		return result, nil
	})
	answer(fixture.host, "model.complete", func(wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		return modelAnswer("- Partial evidence"), nil
	})
	inputs := fixture.gather(ctx, reviewSettingsSources{Conversations: true}, start, end)
	if inputs.digestErr != nil || len(inputs.digests) != 2 || !slices.Equal(inputs.digests[0].Missing, []reviewSource{reviewSourceConversations}) || len(inputs.digests[1].Missing) != 0 {
		test.Fatalf("dropped the partial day or lost what it misses: %+v", inputs)
	}
	for _, lang := range []string{"en", "ja", "zh-Hans"} {
		pages, uses := pagesOf(lang, time.UTC, start, end, inputs)
		note := textFor(lang, "source_incomplete")
		if note == "" || !uses[2].Used || uses[2].Count != 1 || uses[2].Note != note || pages[len(pages)-1].Items[2].Detail != note {
			test.Errorf("%s: missing coverage note: %+v", lang, uses[2])
		}
	}
}

func TestReviewAssistantIdentity(test *testing.T) {
	for _, name := range []string{"narrative", "meeting"} {
		original := renderPrompt(name, promptData{Language: "en"})
		custom := renderPrompt(name, promptData{Language: "en", Assistant: "Nova"})
		if strings.Count(original, "Persona") < 2 || strings.ReplaceAll(original, "Persona", "Nova") != custom {
			test.Errorf("%s does not use the assistant's name", name)
		}
	}
}

func TestDigestPrompts(test *testing.T) {
	zone, err := time.LoadLocation("Asia/Shanghai")
	must(test, err)
	_, now, week := weekFacts(zone)
	for lang := range Locales {
		test.Run(lang, func(test *testing.T) {
			fixture := testService(test, now)
			fixture.lang = lang
			fixture.api.HandleFunc("GET /api/v1/todos", func(out http.ResponseWriter, req *http.Request) {
				var result ext.TodoListResult
				for _, item := range week.todos {
					row := ext.Todo{ID: item.ID, Title: item.Title, Project: item.Project, CreatedAt: item.Created, UpdatedAt: item.Updated}
					if !item.Cancelled && !item.Closed.IsZero() {
						row.DoneAt = &item.Closed
					}
					if item.Cancelled {
						row.CancelledAt = &item.Closed
					}
					result.Todos = append(result.Todos, row)
				}
				writeJSON(out, 200, result)
			})
			answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
				result := activityResult(query)
				day := query.From.In(zone)
				switch query.Selector {
				case wire.ActivityReadParamsOwnerActivity:
					result.Hours = week.messages
				case wire.ActivityReadParamsOwnerWords:
					if day.Day() == 1 || day.Day() == 3 {
						result.Words = []wire.ActivityOwnerWord{{At: day.Add(10 * time.Hour), Conversation: "Billing", Text: "Draft the billing proposal outline"}}
					}
				case wire.ActivityReadParamsAgentConclusions:
					if day.Day() == 2 {
						result.Conclusions = []wire.ActivityConclusion{{At: day.Add(15 * time.Hour), Agent: "Design", Line: "Tests pass"}}
					}
				case wire.ActivityReadParamsChatDays:
					if day.Day() == 2 {
						result.Days = []wire.ActivityChatDay{{Date: "2026-12-02", Chat: "Design", Kind: "chat", Lines: []string{"The new mockups are ready"}}}
					}
				case wire.ActivityReadParamsProjectActivity:
					if day.Day() == 2 {
						result.Projects = []wire.ActivityProjectLine{{Project: "app", Line: "Sign-in redesign merged"}}
					}
				case wire.ActivityReadParamsMeetingMinutes:
					if day.Day() == 3 {
						result.Meetings = []wire.ActivityMinutes{{Title: "Weekly sync", At: day.Add(11 * time.Hour), Points: []string{"Proposal"}}}
					}
				}
				return result, nil
			})
			calls := map[string]int{}
			answer(fixture.host, "model.complete", func(input wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
				calls[input.Label]++
				if calls[input.Label] == 1 {
					want, err := os.ReadFile(filepath.Join("testdata", input.Label+"."+lang+".golden"))
					if err != nil {
						return wire.ModelCompleteResult{}, err
					}
					got := input.System + "\n---\n" + input.Messages[0].Content + "\n"
					if got != string(want) {
						test.Errorf("%s prompt mismatch: %s", input.Label, got)
					}
				}
				if input.Label == "digest" {
					if input.MaxTokens != 900 {
						test.Error("digest budget")
					}
					return modelAnswer("- Drafted the billing outline\n- Sign-in redesign done"), nil
				}
				if input.MaxTokens != 2500 {
					test.Error("narrative budget")
				}
				return modelAnswer(digestNarrative), nil
			})
			ctx := test.Context()
			record, err := fixture.begin(ctx, now, false)
			must(test, err)
			must(test, fixture.prepareWaiting(ctx))
			ready, err := fixture.review(ctx, record.ID)
			must(test, err)
			if calls["digest"] != 3 || calls["narrative"] != 1 || len(ready.Pages) != 8 || ready.Pages[1].Kind != reviewPageKindHighlights || ready.Pages[6].Kind != reviewPageKindNext {
				test.Fatalf("calls %v, pages %v", calls, ready.Pages)
			}
			_, err = fixture.begin(ctx, now, false)
			must(test, err)
			must(test, fixture.prepareWaiting(ctx))
			if calls["digest"] != 3 || calls["narrative"] != 2 {
				test.Fatalf("whole-day cache: %v", calls)
			}
		})
	}
}

func TestPrepareDigestsAcrossDST(test *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	must(test, err)
	for _, example := range []struct {
		end      time.Time
		duration time.Duration
	}{
		{time.Date(2026, 11, 7, 0, 0, 0, 0, zone), 25 * time.Hour},
		{time.Date(2026, 3, 13, 17, 0, 0, 0, zone), 23 * time.Hour},
	} {
		fixture := testService(test, example.end)
		ctx := test.Context()
		settings := defaultSettings()
		settings.Sources = reviewSettingsSources{Conversations: true}
		must(test, fixture.save(ctx, settingKey, settings, ""))
		var windows []wire.ActivityReadParams
		answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
			windows = append(windows, query)
			result := activityResult(query)
			if query.To.Sub(query.From) == example.duration {
				result.Words = []wire.ActivityOwnerWord{{At: query.To.Add(-30 * time.Minute), Conversation: "Design", Text: "Late note"}}
			}
			return result, nil
		})
		captured := ""
		answer(fixture.host, "model.complete", func(input wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			if input.Label == "digest" {
				captured = input.Messages[0].Content
			}
			return modelAnswer("Late note"), nil
		})
		_, err := fixture.begin(ctx, example.end, false)
		must(test, err)
		must(test, fixture.prepareWaiting(ctx))
		if len(windows) != 7 || !strings.Contains(captured, `"at":"23:30"`) {
			test.Fatalf("windows=%v digest=%s", windows, captured)
		}
		from, _, _, _ := windowAt(example.end, zone)
		for index, query := range windows {
			end := from.AddDate(0, 0, index+1)
			if end.After(example.end) {
				end = example.end
			}
			if !query.From.Equal(from.AddDate(0, 0, index)) || !query.To.Equal(end) {
				test.Fatalf("day %d: %+v", index, query)
			}
		}
		if _, rev, err := fixture.load(ctx, "digest."+example.end.Format(time.DateOnly)); err != nil || rev != "" {
			test.Fatalf("partial day cached: %s %v", rev, err)
		}
	}
}

func TestDigestDailyRetryRetentionAndSourceChange(test *testing.T) {
	now := time.Date(2026, 12, 4, 2, 59, 0, 0, time.UTC)
	fixture := testService(test, now)
	fixture.now = func() time.Time { return now }
	ctx := test.Context()
	settings := defaultSettings()
	settings.Enabled = true
	settings.Sources = reviewSettingsSources{Agents: true}
	must(test, fixture.save(ctx, settingKey, settings, ""))
	must(test, fixture.save(ctx, "digest.2026-10-20", digest{Date: "2026-10-20"}, ""))
	calls := 0
	answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
		calls++
		if calls == 1 {
			return wire.ActivityReadResult{}, errors.New("temporarily unavailable")
		}
		return activityResult(query), nil
	})
	fixture.digestDaily(ctx)
	if calls != 0 {
		test.Fatal("early daily digest")
	}
	now = now.Add(time.Minute)
	fixture.digestDaily(ctx)
	now = now.Add(59 * time.Minute)
	fixture.digestDaily(ctx)
	if calls != 1 {
		test.Fatal("retry before an hour")
	}
	now = now.Add(time.Minute)
	fixture.digestDaily(ctx)
	fixture.digestDaily(ctx)
	if calls != 3 {
		test.Fatalf("wanted both Agent projections once after retry, got %d calls", calls)
	}
	var kept digest
	_, err := fixture.read(ctx, "digest.2026-12-03", &kept)
	must(test, err)
	if kept.Read != "A" {
		test.Fatalf("%+v", kept)
	}
	if _, rev, _ := fixture.load(ctx, "digest.2026-10-20"); rev != "" {
		test.Fatal("expired digest retained")
	}
	settings.Sources = reviewSettingsSources{Knowledge: true}
	_, err = fixture.updateSettings(ctx, storedSettings(settings))
	must(test, err)
	fixture.digestDaily(ctx)
	if calls != 5 {
		test.Fatal("stale source fingerprint reused")
	}
}

func TestWeeklyReviewSkipsHealthInTheKnowledgeBase(test *testing.T) {
	fixture := testService(test, time.Now())
	var selectors []wire.ActivityReadParamsSelector
	answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
		selectors = append(selectors, query.Selector)
		return wire.ActivityReadResult{}, &ext.Error{Code: "kb_disabled"}
	})
	now := fixture.now()
	input, _, err := fixture.evidence(test.Context(), contentOn{knowledge: true}, now.Add(-time.Hour), now)
	must(test, err)
	if input.any() || len(selectors) != 2 || selectors[0] != wire.ActivityReadParamsProjectActivity || selectors[1] != wire.ActivityReadParamsMeetingMinutes {
		test.Fatalf("unexpected KB access: %v", selectors)
	}
	answer(fixture.host, "activity.read", func(wire.ActivityReadParams) (wire.ActivityReadResult, error) {
		return wire.ActivityReadResult{}, &ext.Error{Code: "permission_denied"}
	})
	if _, _, err = fixture.evidence(test.Context(), contentOn{knowledge: true}, now.Add(-time.Hour), now); err == nil {
		test.Fatal("permission denied treated as empty")
	}
}

func TestDigestsAcrossMidnightDSTNoDriftOrSkip(test *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	must(test, err)
	cairo, err := time.LoadLocation("Africa/Cairo")
	must(test, err)

	for _, tc := range []struct {
		name      string
		loc       *time.Location
		end       time.Time
		dstDate   string
		dstHours  time.Duration
		nextStart string
	}{
		{"Havana", havana, time.Date(2026, 3, 13, 17, 0, 0, 0, havana), "2026-03-08", 23 * time.Hour, "2026-03-09T00:00:00-04:00"},
		{"Cairo", cairo, time.Date(2026, 4, 29, 17, 0, 0, 0, cairo), "2026-04-24", 23 * time.Hour, "2026-04-25T00:00:00+03:00"},
	} {
		test.Run(tc.name, func(test *testing.T) {
			fixture := testService(test, tc.end)
			ctx := test.Context()
			var windows []wire.ActivityReadParams
			answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
				windows = append(windows, query)
				return activityResult(query), nil
			})
			from, to, _, _ := windowAt(tc.end, tc.loc)
			digests, err := fixture.weekDigests(ctx, contentOn{conversations: true}, "en", tc.loc, from, to)
			must(test, err)
			if len(digests) != 7 || len(windows) != 7 {
				test.Fatalf("got %d digests, %d windows, want 7", len(digests), len(windows))
			}
			seen := map[string]bool{}
			for i, d := range digests {
				if seen[d.Date] {
					test.Fatalf("duplicate digest date %s: %+v", d.Date, digests)
				}
				seen[d.Date] = true
				w := windows[i]
				if d.Date == tc.dstDate && w.To.Sub(w.From) != tc.dstHours {
					test.Fatalf("DST day %s span = %v, want %v (%s..%s)", d.Date, w.To.Sub(w.From), tc.dstHours, w.From.Format(time.RFC3339), w.To.Format(time.RFC3339))
				}
				if i > 0 && !w.From.Equal(windows[i-1].To) {
					test.Fatalf("gap or overlap between day %d (%s) and day %d (%s)", i-1, windows[i-1].To.Format(time.RFC3339), i, w.From.Format(time.RFC3339))
				}
			}
			if !seen[tc.dstDate] {
				test.Fatalf("DST day %s skipped: %+v", tc.dstDate, digests)
			}
			if got := windows[2].From.In(tc.loc).Format(time.RFC3339); got != tc.nextStart {
				test.Fatalf("day after DST drifted to %s, want %s", got, tc.nextStart)
			}
		})
	}

	// digestDaily on Havana's spring-forward morning must digest yesterday (2026-03-07), not 2026-03-06 23:00.
	morning := time.Date(2026, 3, 8, 5, 0, 0, 0, havana)
	fixture := testService(test, morning)
	ctx := test.Context()
	settings := defaultSettings()
	settings.Enabled = true
	settings.Sources = reviewSettingsSources{Conversations: true}
	must(test, fixture.save(ctx, settingKey, settings, ""))
	var asked wire.ActivityReadParams
	answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
		asked = query
		return activityResult(query), nil
	})
	fixture.digestDaily(ctx)
	if asked.From.In(havana).Format(time.RFC3339) != "2026-03-07T00:00:00-05:00" || asked.To.In(havana).Format(time.RFC3339) != "2026-03-08T01:00:00-04:00" {
		test.Fatalf("digestDaily window = %s..%s", asked.From.In(havana).Format(time.RFC3339), asked.To.In(havana).Format(time.RFC3339))
	}
	if _, rev, err := fixture.load(ctx, "digest.2026-03-07"); err != nil || rev == "" {
		test.Fatalf("expected digest.2026-03-07 cached, rev=%q err=%v", rev, err)
	}
}

func TestNonMidnightDigestDoesNotPoisonCache(test *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	must(test, err)
	// Simulates a review begun in UTC (2026-11-28T00:00:00Z .. 2026-12-04T17:00:00Z)
	// whose preparation runs after switching timezone to Asia/Shanghai (+08:00).
	fromUTC := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	toUTC := time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC)
	fixture := testService(test, toUTC.In(shanghai))
	ctx := test.Context()

	// Seed a canonical Asia/Shanghai whole-day digest for 2026-11-28; it must not be reused
	// for the shifted 08:00..24:00 span nor overwritten by it.
	canonical := digest{
		Timezone: "Asia/Shanghai", Language: "en", Date: "2026-11-28", Read: "c",
		Text: "Canonical full day", Words: 99,
	}
	must(test, fixture.save(ctx, "digest.2026-11-28", canonical, ""))

	var windows []wire.ActivityReadParams
	answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
		windows = append(windows, query)
		return activityResult(query), nil
	})
	digests, err := fixture.weekDigests(ctx, contentOn{conversations: true}, "en", shanghai, fromUTC, toUTC)
	must(test, err)
	if len(digests) != 8 || len(windows) != 8 {
		test.Fatalf("got %d digests, %d windows, want 8", len(digests), len(windows))
	}
	// First window must cover only 08:00..24:00 on 2026-11-28, never reusing Words=99.
	if windows[0].From.In(shanghai).Format(time.RFC3339) != "2026-11-28T08:00:00+08:00" ||
		windows[0].To.In(shanghai).Format(time.RFC3339) != "2026-11-29T00:00:00+08:00" {
		test.Fatalf("shifted first window = %s..%s", windows[0].From.In(shanghai).Format(time.RFC3339), windows[0].To.In(shanghai).Format(time.RFC3339))
	}
	if digests[0].Words != 0 {
		test.Fatalf("shifted partial day reused canonical cache: %+v", digests[0])
	}
	// Second window must realign to local midnight 2026-11-29 00:00+08:00.
	if windows[1].From.In(shanghai).Format(time.RFC3339) != "2026-11-29T00:00:00+08:00" ||
		windows[1].To.In(shanghai).Format(time.RFC3339) != "2026-11-30T00:00:00+08:00" {
		test.Fatalf("second window did not realign: %s..%s", windows[1].From.In(shanghai).Format(time.RFC3339), windows[1].To.In(shanghai).Format(time.RFC3339))
	}
	// Existing canonical 2026-11-28 cache entry must remain untouched.
	var stored digest
	_, err = fixture.read(ctx, "digest.2026-11-28", &stored)
	must(test, err)
	if stored.Text != canonical.Text || stored.Words != canonical.Words {
		test.Fatalf("canonical cache overwritten: %+v", stored)
	}
	// Partial last day (2026-12-05 00:00..01:00) must not be cached.
	if _, rev, err := fixture.load(ctx, "digest.2026-12-05"); err != nil || rev != "" {
		test.Fatalf("partial final day cached: rev=%q err=%v", rev, err)
	}
}
