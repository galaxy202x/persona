package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	seriesPageSize   = 50
	maxSeriesPages   = 12
	maxSeriesBytes   = 12 << 20
	maxEpisodeNumber = 1000000
	maxEpisodeTicks  = 7 * 24 * 60 * seriesMinute
)

type seriesSeed struct {
	ID     string `json:"Id"`
	Kind   string `json:"Type"`
	Series string `json:"SeriesId"`
	Index  *int   `json:"IndexNumber"`
}

type episodeData struct {
	ID       string `json:"Id"`
	Kind     string `json:"Type"`
	Series   string `json:"SeriesId"`
	Name     string `json:"Name"`
	Season   *int   `json:"ParentIndexNumber"`
	Number   *int   `json:"IndexNumber"`
	Through  *int   `json:"IndexNumberEnd"`
	Runtime  *int64 `json:"RunTimeTicks"`
	UserData *struct {
		Played   *bool  `json:"Played"`
		Position *int64 `json:"PlaybackPositionTicks"`
		Last     string `json:"LastPlayedDate"`
	} `json:"UserData"`
}

type episodePage struct {
	Start *int         `json:"StartIndex"`
	Count *int         `json:"TotalRecordCount"`
	Items episodeBatch `json:"Items"`
}

type episodeBatch []episodeData

func (list *episodeBatch) UnmarshalJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, err := d.Token(); err != nil || first != json.Delim('[') {
		return errSeriesSource
	}
	batch := episodeBatch{}
	for d.More() {
		if len(batch) >= seriesPageSize {
			return errSeriesLimit
		}
		var entry episodeData
		if d.Decode(&entry) != nil {
			return errSeriesSource
		}
		batch = append(batch, entry)
	}
	if last, err := d.Token(); err != nil || last != json.Delim(']') {
		return errSeriesSource
	}
	*list = batch
	return nil
}

type seriesSource struct {
	app    *app
	client *client
	bytes  int
}

func (s *seriesSource) active(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	current, _, _ := s.app.snapshot()
	if current != s.client {
		return errSeriesChanged
	}
	return nil
}

func (s *seriesSource) get(ctx context.Context, path string, query url.Values, out any) error {
	if err := s.active(ctx); err != nil {
		return err
	}
	var data json.RawMessage
	if err := s.client.do(ctx, http.MethodGet, path, query, &data); err != nil {
		return err
	}
	if err := s.active(ctx); err != nil {
		return err
	}
	s.bytes += len(data)
	if s.bytes > maxSeriesBytes {
		return errSeriesLimit
	}
	opts := strictJSONOptions{exactStructKeys: true, allowUnknown: true}
	if decodeStrictJSONObject(data, out, 4<<20, opts) != nil {
		return errSeriesSource
	}
	return nil
}

func mediaKey(id string) string {
	if !validMediaID(id) {
		return ""
	}
	key := strings.ToLower(strings.ReplaceAll(id, "-", ""))
	if key == "00000000000000000000000000000000" {
		return ""
	}
	return key
}

func (s *seriesSource) account(ctx context.Context) (string, error) {
	var who struct {
		ID string `json:"Id"`
	}
	if err := s.get(ctx, "/Users/Me", nil, &who); err != nil {
		return "", err
	}
	if mediaKey(who.ID) == "" {
		return "", errSeriesSource
	}
	return who.ID, nil
}

func (s *seriesSource) resolve(ctx context.Context, userID string, q seriesQuery) (string, *int, error) {
	var seed seriesSeed
	if err := s.get(ctx, "/Users/"+userID+"/Items/"+q.ID, nil, &seed); err != nil {
		return "", nil, err
	}
	if mediaKey(seed.ID) == "" || mediaKey(seed.ID) != mediaKey(q.ID) {
		return "", nil, errSeriesSource
	}
	series := seed.Series
	season := q.Season
	switch seed.Kind {
	case "Series":
		series = seed.ID
	case "Season":
		if seed.Index == nil || *seed.Index < 0 || *seed.Index > maxSeasonNumber {
			return "", nil, errSeriesSource
		}
		if season != nil && *season != *seed.Index {
			return "", nil, errSeriesInput
		}
		season = seed.Index
	case "Episode":
		// The episode is an entry point. The caller may want another
		// season or the complete series, including earlier open gaps.
	default:
		return "", nil, errSeriesInput
	}
	if mediaKey(series) == "" {
		return "", nil, errSeriesSource
	}
	return series, season, nil
}

func shortEpisodeName(text, token string) string {
	if len(text) > 4096 || !utf8.ValidString(text) {
		return ""
	}
	text = redactSecrets(text, token)
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || isBidiControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text)
	return clipText(strings.Join(strings.Fields(clean), " "), 100)
}

type progressRecord struct {
	season, number, last int
	title                string
	state                string
	runtime, position    int64
	playedAt             time.Time
}

func (e *episodeData) record(titles bool, token string) progressRecord {
	row := progressRecord{season: -1, state: "unknown"}
	if e.Season != nil && *e.Season >= 0 && *e.Season <= maxSeasonNumber {
		row.season = *e.Season
	}
	if e.Number != nil && *e.Number > 0 && *e.Number <= maxEpisodeNumber {
		row.number, row.last = *e.Number, *e.Number
		if e.Through != nil {
			if *e.Through < row.number || *e.Through > maxEpisodeNumber {
				row.number, row.last = 0, 0
			} else {
				row.last = *e.Through
			}
		}
	}
	if titles {
		row.title = shortEpisodeName(e.Name, token)
	}
	if e.Runtime != nil && *e.Runtime > 0 && *e.Runtime <= maxEpisodeTicks {
		row.runtime = *e.Runtime
	}
	u := e.UserData
	switch {
	case u == nil || u.Played == nil:
		return row
	case *u.Played:
		// A completed item may still have a resume offset after a rewatch.
		row.state = "played"
	case u.Position == nil || *u.Position < 0 || *u.Position > maxEpisodeTicks:
		return row
	case row.runtime != 0 && *u.Position >= row.runtime:
		return row
	case *u.Position == 0:
		row.state = "not_started"
	default:
		row.state = "in_progress"
		row.position = *u.Position
		if at, err := time.Parse(time.RFC3339, u.Last); err == nil {
			row.playedAt = at
		}
	}
	return row
}

func (s *seriesSource) read(ctx context.Context, q seriesQuery) ([]progressRecord, *int, error) {
	if mediaKey(q.ID) == "" {
		return nil, nil, errSeriesInput
	}
	if err := s.active(ctx); err != nil {
		return nil, nil, err
	}
	me, err := s.account(ctx)
	if err != nil {
		return nil, nil, err
	}
	series, season, err := s.resolve(ctx, me, q)
	if err != nil {
		return nil, nil, err
	}
	expected := -1
	seen := map[string]bool{}
	var records []progressRecord
	for pageNo := 0; pageNo < maxSeriesPages; pageNo++ {
		start := len(records)
		fields := url.Values{
			"userId": {me}, "startIndex": {strconv.Itoa(start)}, "limit": {strconv.Itoa(seriesPageSize)},
			"isMissing": {"false"}, "enableUserData": {"true"}, "enableImages": {"false"},
		}
		if season != nil {
			fields.Set("season", strconv.Itoa(*season))
		}
		var page episodePage
		if err := s.get(ctx, "/Shows/"+series+"/Episodes", fields, &page); err != nil {
			return nil, nil, err
		}
		if page.Count == nil || *page.Count < 0 || page.Items == nil || page.Start == nil {
			return nil, nil, errSeriesSource
		}
		if *page.Start != start || expected >= 0 && *page.Count != expected {
			return nil, nil, errSeriesChanged
		}
		expected = *page.Count
		if expected > seriesPageSize*maxSeriesPages {
			return nil, nil, errSeriesLimit
		}
		if start+len(page.Items) > expected || len(page.Items) == 0 && start < expected {
			return nil, nil, errSeriesChanged
		}
		for i := range page.Items {
			entry := &page.Items[i]
			key := mediaKey(entry.ID)
			if key == "" || entry.Kind != "Episode" || mediaKey(entry.Series) != mediaKey(series) {
				return nil, nil, errSeriesSource
			}
			if seen[key] {
				return nil, nil, errSeriesChanged
			}
			seen[key] = true
			record := entry.record(q.Titles, s.client.token)
			// A regular season can contain interleaved special features.
			if season != nil && record.season >= 0 && record.season != *season && record.season != 0 {
				return nil, nil, errSeriesSource
			}
			records = append(records, record)
		}
		if len(records) == expected {
			if err := s.active(ctx); err != nil {
				return nil, nil, err
			}
			current, err := s.account(ctx)
			if err != nil {
				return nil, nil, err
			}
			if mediaKey(current) != mediaKey(me) {
				return nil, nil, errSeriesChanged
			}
			if err := s.active(ctx); err != nil {
				return nil, nil, err
			}
			return records, season, nil
		}
	}
	return nil, nil, errSeriesLimit
}
