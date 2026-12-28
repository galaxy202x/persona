package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const sampleSeriesID = "323e4567e89b42d3a456426614174000"

func seriesFixtureItem(season, index int, minutes, position int64, played bool) map[string]any {
	return map[string]any{
		"Id":       fmt.Sprintf("423e4567e89b42d3a456%012d", season*10000+index),
		"SeriesId": sampleSeriesID, "Type": "Episode", "Name": fmt.Sprintf("Private title %d", index),
		"Overview": "Private overview", "Path": "private-folder/episode", "ParentIndexNumber": season, "IndexNumber": index,
		"RunTimeTicks": minutes * seriesMinute,
		"UserData":     map[string]any{"Played": played, "PlaybackPositionTicks": position * seriesMinute},
	}
}

type seriesFixture struct {
	a     *app
	mu    sync.Mutex
	paths []string
}

func seriesServer(t *testing.T, respond func(*http.Request) any) *seriesFixture {
	t.Helper()
	f := &seriesFixture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != `MediaBrowser Token="`+testToken+`"` || r.URL.Query().Has("api_key") {
			t.Error("unexpected operation or authentication")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/Users/Me":
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": userID, "Name": "Private account"})
		case "/Users/" + userID + "/Items/" + itemID:
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": itemID, "Type": "Episode", "SeriesId": sampleSeriesID, "ParentIndexNumber": 1})
		case "/Shows/" + sampleSeriesID + "/Episodes":
			q := r.URL.Query()
			if q.Get("userId") != userID || q.Get("enableUserData") != "true" || q.Get("isMissing") != "false" ||
				q.Get("enableImages") != "false" || q.Get("limit") != strconv.Itoa(seriesPageSize) || !q.Has("startIndex") {
				t.Error("episode query lost its scope", q)
			}
			data := respond(r)
			if status, ok := data.(int); ok {
				w.WriteHeader(status)
				return
			}
			_ = json.NewEncoder(w).Encode(data)
		default:
			t.Error("unexpected media route", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	f.a = &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	return f
}

func playPage(start, count int, items ...map[string]any) map[string]any {
	return map[string]any{"Items": items, "StartIndex": start, "TotalRecordCount": count}
}

func seriesRead(t *testing.T, a *app, args map[string]any) (seriesReport, string) {
	t.Helper()
	input, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	text, err := a.callTool(t.Context(), seriesTool, input)
	if err != nil {
		t.Fatal(err)
	}
	var result seriesReport
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	return result, text
}

func TestWatchWindowUsesPlaybackTicksOnceForCombinedEpisodes(t *testing.T) {
	joined := seriesFixtureItem(1, 3, 40, 0, false)
	joined["IndexNumberEnd"] = 4
	f := seriesServer(t, func(*http.Request) any {
		return playPage(0, 5, seriesFixtureItem(2, 1, 30, 0, false), joined, seriesFixtureItem(0, 1, 20, 0, false),
			seriesFixtureItem(1, 2, 30, 10, false), seriesFixtureItem(1, 1, 30, 12, true))
	})
	r, raw := seriesRead(t, f.a, map[string]any{"item_id": itemID, "minutes": 65, "break_minutes": 5})
	if r.Specials != 1 || len(r.Seasons) != 2 || r.Total.Entries != 4 || r.Total.Played != 1 || r.Total.Started != 1 ||
		r.Total.Unstarted != 2 || r.Total.Combined != 1 || r.Total.KnownSeconds != 5400 || r.First.Number != 2 ||
		r.Resume.Number != 2 || r.Resume.Position != 600 {
		t.Fatal(raw)
	}
	plan := r.Plan
	if plan == nil || len(plan.Items) != 2 || plan.Items[0].Number != 2 || plan.Items[1].Number != 3 || plan.Items[1].Through != 4 ||
		plan.Stop != "budget" || plan.Next.Season != 2 || plan.UsedSeconds != 3900 || plan.FreeSeconds != 0 || plan.Breaks != 300 {
		t.Fatal(raw)
	}
	for _, secret := range []string{"Private", "private-folder", userID, testToken, sampleSeriesID} {
		if strings.Contains(raw, secret) {
			t.Fatal("spoiler or private identifier in report")
		}
	}
}

func sampleWindow(t *testing.T, entries []map[string]any, args map[string]any) seriesReport {
	t.Helper()
	f := seriesServer(t, func(*http.Request) any { return playPage(0, len(entries), entries...) })
	if args == nil {
		args = map[string]any{}
	}
	args["item_id"] = itemID
	result, _ := seriesRead(t, f.a, args)
	return result
}

func TestWatchWindowStopsAtGapsEvenIfLaterEntriesFit(t *testing.T) {
	for _, tc := range []struct {
		records            []map[string]any
		stop               string
		admitted, overlaps int
	}{
		{[]map[string]any{seriesFixtureItem(1, 1, 15, 0, false), seriesFixtureItem(1, 3, 10, 0, false)}, "episode_gap", 1, 0},
		{[]map[string]any{seriesFixtureItem(2, 1, 15, 0, false)}, "season_gap", 0, 0},
		{[]map[string]any{seriesFixtureItem(1, 0, 15, 0, false), seriesFixtureItem(1, 1, 15, 0, false)}, "unnumbered_entries", 0, 0},
		{[]map[string]any{seriesFixtureItem(1, 1, 0, 0, false), seriesFixtureItem(1, 2, 15, 0, false)}, "unknown_runtime", 0, 0},
		{[]map[string]any{seriesFixtureItem(1, 1, 30, 31, false), seriesFixtureItem(1, 2, 15, 0, false)}, "unknown_progress", 0, 0},
	} {
		out := sampleWindow(t, tc.records, map[string]any{"minutes": 60})
		if !out.Incomplete || out.Plan.Stop != tc.stop || len(out.Plan.Items) != tc.admitted || out.Total.Ambiguous != tc.overlaps {
			t.Fatal(tc.stop, out)
		}
		if (tc.stop == "season_gap" || tc.stop == "unknown_progress" || tc.stop == "unnumbered_entries") && out.First != nil {
			t.Fatal("guessed next episode", out)
		}
	}
}

func TestOverlappingEpisodeRangesAreOneAmbiguousGroup(t *testing.T) {
	first := seriesFixtureItem(1, 1, 40, 0, false)
	first["IndexNumberEnd"] = 3
	second := seriesFixtureItem(1, 3, 35, 5, false)
	second["IndexNumberEnd"] = 5
	third := seriesFixtureItem(1, 5, 20, 0, true)
	last := seriesFixtureItem(1, 6, 15, 0, false)
	out := sampleWindow(t, []map[string]any{third, first, last, second}, map[string]any{"minutes": 100})
	if !out.Incomplete || out.Total.Ambiguous != 3 || out.Total.Combined != 2 || out.Total.KnownSeconds != 900 ||
		out.First != nil || !out.UnclearResume || out.Resume != nil || out.Plan.Stop != "overlapping_numbers" ||
		len(out.Plan.Items) != 0 || len(out.Examples) != 1 || out.Examples[0].From != 1 || out.Examples[0].Through != 5 {
		t.Fatal(out)
	}
}

func TestEarliestUnfinishedAndLastResumeUseDifferentEvidence(t *testing.T) {
	first := seriesFixtureItem(1, 1, 12, 0, false)
	older := seriesFixtureItem(1, 2, 30, 2, false)
	latest := seriesFixtureItem(1, 3, 20, 19, false)
	older["UserData"].(map[string]any)["LastPlayedDate"] = "2028-02-24T20:00:00+02:00"
	latest["UserData"].(map[string]any)["LastPlayedDate"] = "2028-02-24T19:00:00Z"
	inputs := []map[string]any{older, latest, first}
	out := sampleWindow(t, inputs, map[string]any{"include_titles": true, "minutes": 12})
	if out.First.Number != 1 || out.First.Title != "Private title 1" || out.Resume.Number != 3 || out.Resume.Position != 19*60 ||
		out.UnclearResume || out.Plan.Stop != "budget" || out.Plan.Next.Number != 2 || len(out.Plan.Items) != 1 {
		t.Fatal(out)
	}
	latest["UserData"].(map[string]any)["LastPlayedDate"] = "2028-02-24T18:00:00Z"
	if tied := sampleWindow(t, inputs, nil); !tied.UnclearResume || tied.Resume != nil || tied.Plan != nil {
		t.Fatal(tied)
	}
	delete(older["UserData"].(map[string]any), "LastPlayedDate")
	if missing := sampleWindow(t, inputs, nil); !missing.UnclearResume || missing.Resume != nil {
		t.Fatal(missing)
	}
}

func TestEpisodeQueryFollowsActualOffsetsAndScopesSpecials(t *testing.T) {
	f := seriesServer(t, func(r *http.Request) any {
		values := r.URL.Query()
		if values.Get("season") != "0" {
			t.Error("lost specials selection")
		}
		switch values.Get("startIndex") {
		case "0":
			return playPage(0, 3, seriesFixtureItem(0, 3, 10, 0, true))
		case "1":
			return playPage(1, 3, seriesFixtureItem(0, 2, 11, 0, false), seriesFixtureItem(0, 1, 10, 0, false))
		default:
			t.Error("wrong cursor")
			return 500
		}
	})
	result, _ := seriesRead(t, f.a, map[string]any{"item_id": itemID, "season": 0, "minutes": 30})
	if result.Specials != 0 || result.Season == nil || *result.Season != 0 || len(result.Seasons) != 1 ||
		result.Total.Entries != 3 || result.Total.Played != 1 || result.Plan.Stop != "end_of_visible_list" ||
		result.Plan.UsedSeconds != 21*60 || result.Plan.Items[0].Number != 1 {
		t.Fatal(result)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.paths) != 5 || f.paths[0] != "/Users/Me" || f.paths[len(f.paths)-1] != "/Users/Me" {
		t.Fatal(f.paths)
	}
}

func TestSeriesBudgetUsesExactTicksAndNeverSkipsALongEntry(t *testing.T) {
	a := seriesFixtureItem(1, 1, 1, 0, false)
	b := seriesFixtureItem(1, 2, 1, 0, false)
	a["RunTimeTicks"] = seriesMinute - 1
	b["RunTimeTicks"] = seriesMinute + 1
	result := sampleWindow(t, []map[string]any{a, b}, map[string]any{"minutes": 3, "break_minutes": 1})
	if result.Total.KnownSeconds != 120 || result.Plan.UsedSeconds != 180 || result.Plan.Breaks != 60 ||
		len(result.Plan.Items) != 2 || *result.Plan.Items[1].Seconds != 61 {
		t.Fatal(result)
	}
	b["RunTimeTicks"] = seriesMinute + 2
	result = sampleWindow(t, []map[string]any{a, b}, map[string]any{"minutes": 3, "break_minutes": 1})
	if result.Plan.ExtraSeconds != 1 || result.Plan.Breaks != 0 || result.Plan.UsedSeconds != 60 ||
		result.Plan.Next.Number != 2 || len(result.Plan.Items) != 1 {
		t.Fatal(result.Plan)
	}
	long := seriesFixtureItem(1, 1, 61, 0, false)
	result = sampleWindow(t, []map[string]any{long, b}, map[string]any{"minutes": 60})
	if result.Plan.ExtraSeconds != 60 || result.Plan.Stop != "budget" || len(result.Plan.Items) != 0 {
		t.Fatal(result.Plan)
	}
}

func TestMissingUserDataAndPositionAreNotZero(t *testing.T) {
	for _, entry := range []any{nil, map[string]any{"Played": false}, map[string]any{"PlaybackPositionTicks": 0}, map[string]any{"Played": false, "PlaybackPositionTicks": -1}} {
		data := seriesFixtureItem(1, 1, 30, 0, false)
		data["UserData"] = entry
		out := sampleWindow(t, []map[string]any{data}, map[string]any{"minutes": 60})
		if out.Total.Unknown != 1 || out.Total.KnownSeconds != 0 || out.First != nil || out.Plan.Stop != "unknown_progress" {
			t.Fatal(out)
		}
	}
}

func TestSeriesQueryRejectsUnknownOrAmbiguousInputsBeforeReads(t *testing.T) {
	f := seriesServer(t, func(*http.Request) any { t.Error("unexpected episode query"); return 500 })
	for _, raw := range []string{
		`{}`, `{"item_id":"bad"}`, `{"item_id":"00000000000000000000000000000000"}`,
		`{"item_id":"ID","season":-1}`, `{"item_id":"ID","season":null}`, `{"item_id":"ID","season":10000}`,
		`{"item_id":"ID","break_minutes":5}`, `{"item_id":"ID","minutes":0}`, `{"item_id":"ID","minutes":1441}`,
		`{"item_id":"ID","minutes":30,"break_minutes":61}`, `{"item_id":"ID","minutes":2,"minutes":3}`,
		`{"item_id":"ID","include_titles":null}`, `{"item_id":"ID","user_id":"other"}`,
		`{"item_id":"ID","Season":1}`, `{"item_id":"ID","season":1.0}`,
	} {
		body := json.RawMessage(strings.ReplaceAll(raw, "ID", itemID))
		if result, err := f.a.callTool(t.Context(), seriesTool, body); result != "" || err != errSeriesInput {
			t.Fatal(raw, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	raw := json.RawMessage(fmt.Sprintf(`{"item_id":%q}`, itemID))
	if _, err := f.a.callTool(ctx, seriesTool, raw); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(readTools, func(d tool) bool { return d.Name == seriesTool }) ||
		slices.ContainsFunc(actionTools, func(d tool) bool { return d.Name == seriesTool }) {
		t.Fatal("unexpected tool registration")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.paths) != 0 {
		t.Fatal(f.paths)
	}
}
