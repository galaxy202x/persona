package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func viewingInput(t *testing.T, extra map[string]any) json.RawMessage {
	t.Helper()
	if extra == nil {
		extra = map[string]any{}
	}
	extra["item_id"] = itemID
	raw, err := json.Marshal(extra)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSeriesMissingAndDriftingPagesNeverReturnAnAgenda(t *testing.T) {
	episode := seriesFixtureItem(1, 1, 20, 0, false)
	for _, bad := range []string{"cursor", "empty", "total", "extra", "duplicate", "case", "other_show", "type", "private", "huge", "unknown_count", "absent_list"} {
		t.Run(bad, func(t *testing.T) {
			f := seriesServer(t, func(r *http.Request) any {
				if r.URL.Query().Get("startIndex") == "0" {
					return playPage(0, 2, episode)
				}
				second := seriesFixtureItem(1, 2, 20, 0, false)
				page := playPage(1, 2, second)
				switch bad {
				case "cursor":
					page["StartIndex"] = 0
				case "empty":
					page["Items"] = []any{}
				case "total":
					page["TotalRecordCount"] = 3
				case "extra":
					page["Items"] = []any{second, episode}
				case "duplicate":
					second["Id"] = strings.ToUpper(episode["Id"].(string))
				case "case":
					second["id"] = episode["Id"]
				case "other_show":
					second["SeriesId"] = itemID
				case "type":
					second["Type"] = "Movie"
				case "private":
					second["RunTimeTicks"] = "Private response"
				case "huge":
					page["Items"] = make([]any, seriesPageSize+1)
				case "unknown_count":
					delete(page, "TotalRecordCount")
				case "absent_list":
					delete(page, "Items")
				}
				return page
			})
			raw, err := f.a.callTool(t.Context(), seriesTool, viewingInput(t, map[string]any{"minutes": 60, "include_titles": true}))
			if err == nil || raw != "" || strings.Contains(err.Error(), "Private") || strings.Contains(err.Error(), testToken) {
				t.Fatal(err, raw)
			}
		})
	}
}

func TestSeriesReadLimitsAndRateFailures(t *testing.T) {
	for _, mode := range []string{"limit", "pages", "rate", "auth", "not_found"} {
		f := seriesServer(t, func(r *http.Request) any {
			switch mode {
			case "limit":
				return playPage(0, maxSeriesPages*seriesPageSize+1, seriesFixtureItem(1, 1, 10, 0, false))
			case "pages":
				var index int
				if _, err := fmt.Sscan(r.URL.Query().Get("startIndex"), &index); err != nil {
					t.Error(err)
				}
				return playPage(index, maxSeriesPages+1, seriesFixtureItem(1, index+1, 10, 0, false))
			case "rate":
				return http.StatusTooManyRequests
			case "auth":
				return http.StatusUnauthorized
			default:
				return http.StatusNotFound
			}
		})
		raw, err := f.a.callTool(t.Context(), seriesTool, viewingInput(t, nil))
		if err == nil || raw != "" {
			t.Fatal(mode, err, raw)
		}
		switch mode {
		case "limit", "pages":
			if !errors.Is(err, errSeriesLimit) {
				t.Fatal(mode, err)
			}
		case "rate":
			if err != errRateLimited {
				t.Fatal(err)
			}
		case "auth":
			if err != errToken {
				t.Fatal(err)
			}
		case "not_found":
			if err != errNotFound || f.a.lastErr != nil {
				t.Fatal(err)
			}
		}
	}
}

func seriesDoer(t *testing.T, a *app, respond func(*http.Request) any) {
	t.Helper()
	a.client.doer = fakeDoer(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			t.Error("expected metadata read only")
		}
		content := respond(r)
		raw, err := json.Marshal(content)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	})
}

func TestSeriesRequiresTheSameAccountAndSourceItem(t *testing.T) {
	for _, kind := range []string{"replaced", "user_changed", "duplicate_user", "wrong_seed", "unrelated_type", "season_conflict"} {
		a := &app{client: newClient("https://media.example.com", testToken)}
		users := 0
		seriesDoer(t, a, func(r *http.Request) any {
			switch r.URL.Path {
			case "/Users/Me":
				users++
				if kind == "user_changed" && users == 2 {
					return map[string]string{"Id": sampleSeriesID}
				}
				if kind == "duplicate_user" {
					return map[string]string{"Id": userID, "id": sampleSeriesID}
				}
				return map[string]string{"Id": userID}
			case "/Users/" + userID + "/Items/" + itemID:
				if kind == "wrong_seed" {
					return map[string]any{"Id": sampleSeriesID, "Type": "Series"}
				}
				if kind == "unrelated_type" {
					return map[string]any{"Id": itemID, "Type": "Audio"}
				}
				return map[string]any{"Id": itemID, "Type": "Season", "IndexNumber": 2, "SeriesId": sampleSeriesID}
			case "/Shows/" + sampleSeriesID + "/Episodes":
				if kind == "replaced" {
					a.install(newClient("https://media.example.com", "replacement"), nil, newWriteStore(""))
				}
				return playPage(0, 1, seriesFixtureItem(2, 1, 20, 0, false))
			default:
				t.Error("unexpected endpoint", r.URL.Path)
				return nil
			}
		})
		fields := map[string]any{}
		if kind == "season_conflict" {
			fields["season"] = 3
		}
		text, err := a.callTool(t.Context(), seriesTool, viewingInput(t, fields))
		if text != "" || err == nil || a.lastErr != nil || !a.lastOK.IsZero() {
			t.Fatal(kind, err, text)
		}
	}
}

func TestSelectedSeasonUsesItsNumberWithoutDemandingOtherSeasons(t *testing.T) {
	a := &app{client: newClient("https://media.example.com", testToken)}
	seriesDoer(t, a, func(r *http.Request) any {
		switch r.URL.Path {
		case "/Users/Me":
			return map[string]string{"Id": userID}
		case "/Users/" + userID + "/Items/" + itemID:
			return map[string]any{"Id": itemID, "Type": "Season", "IndexNumber": 4, "SeriesId": sampleSeriesID}
		case "/Shows/" + sampleSeriesID + "/Episodes":
			if r.URL.Query().Get("season") != "4" {
				t.Error("wrong season")
			}
			entry := seriesFixtureItem(4, 1, 10, 2, false)
			entry["Name"] = "Title\n" + testToken + "\u202e"
			return playPage(0, 2, entry, seriesFixtureItem(0, 4, 30, 0, false))
		default:
			t.Error(r.URL.Path)
			return nil
		}
	})
	plan, text := seriesRead(t, a, map[string]any{"item_id": itemID, "minutes": 8, "include_titles": true})
	if plan.Season == nil || *plan.Season != 4 || plan.Specials != 1 || plan.Issues != 0 || plan.Total.Entries != 1 ||
		plan.Plan.Stop != "end_of_visible_list" || !strings.Contains(plan.First.Title, "Title") ||
		strings.ContainsAny(plan.First.Title, "\n\u202e") || strings.Contains(text, testToken) {
		t.Fatal(text)
	}
}

func TestEpisodeWindowEndsAtTheVisibleListAndHonorsTheOutputCap(t *testing.T) {
	empty := sampleWindow(t, []map[string]any{seriesFixtureItem(0, 1, 20, 0, false)}, map[string]any{"minutes": 45})
	if empty.Plan.Stop != "no_visible_entries" || empty.Total.Entries != 0 || empty.Specials != 1 {
		t.Fatal(empty)
	}
	allDone := sampleWindow(t, []map[string]any{seriesFixtureItem(1, 1, 0, 0, true)}, map[string]any{"minutes": 45})
	if allDone.Plan.Stop != "all_visible_played" || allDone.Total.Unmeasured != 0 || allDone.Resume != nil || allDone.First != nil {
		t.Fatal(allDone)
	}
	var entries []map[string]any
	for i := 1; i <= maxWatchItems+1; i++ {
		entries = append(entries, seriesFixtureItem(1, i, 1, 0, false))
	}
	result := sampleWindow(t, entries, map[string]any{"minutes": 60, "include_titles": true})
	if result.Plan.Stop != "entry_limit" || result.Plan.Next.Number != maxWatchItems+1 ||
		len(result.Plan.Items) != maxWatchItems || result.Total.Entries != maxWatchItems+1 {
		t.Fatal(result)
	}
	var records []progressRecord
	for i := 1; i <= maxSeasonRows+1; i++ {
		records = append(records, progressRecord{season: i, number: 1, last: 1, state: "played"})
	}
	if _, err := summarizeSeries(records, seriesQuery{}); err != errSeriesLimit {
		t.Fatal(err)
	}
}
