package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	checklistPageSize  = 25
	maxChecklistPages  = 4
	maxChecklistSource = 1 << 20
)

// The normal note list can omit inaccessible results. A missing note
// during a checklist review could change a count or a page of tasks.
type checklistNote struct {
	Name    string  `json:"name"`
	Creator string  `json:"creator"`
	Content *string `json:"content"`
	State   string  `json:"state"`
	Pinned  bool    `json:"pinned"`
	Updated string  `json:"updateTime"`
}

type checklistPage struct {
	Memos json.RawMessage `json:"memos"`
	Next  string          `json:"nextPageToken"`
}

type noteTasks struct {
	ID     string          `json:"memo_id"`
	Pinned bool            `json:"pinned"`
	Totals checklistCounts `json:"counts"`
}

type taskScan struct {
	Pages     int             `json:"source_pages"`
	Notes     int             `json:"notes_checked"`
	WithTasks int             `json:"notes_with_tasks"`
	More      bool            `json:"more_notes"`
	Totals    checklistCounts `json:"counts"`
	Revision  string          `json:"revision"`
	notes     []noteTasks
	tasks     []taskLine
}

type checklistReader struct {
	app  *app
	snap appSnapshot
}

func (r checklistReader) current(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	live := r.app.snapshot()
	if live.gen != r.snap.gen || live.client != r.snap.client || live.creator != r.snap.creator {
		return errChecklistChanged
	}
	return nil
}

func (r checklistReader) fetch(ctx context.Context, q checklistQuery, token string) ([]json.RawMessage, string, error) {
	if err := r.current(ctx); err != nil {
		return nil, "", err
	}
	path := "/api/memos"
	var params url.Values
	if q.MemoID != "" {
		path = memoPath(q.MemoID)
	} else {
		filter := "creator == " + quoteCEL(r.snap.creator) + " && has_task_list == true"
		if q.Pinned {
			filter += " && pinned == true"
		}
		if q.Query != "" {
			filter += " && content.contains(" + quoteCEL(q.Query) + ")"
		}
		params = url.Values{"filter": {filter}, "pageSize": {strconv.Itoa(checklistPageSize)}, "state": {"NORMAL"},
			"orderBy": {"pinned desc, create_time desc, name asc"}}
		if token != "" {
			params.Set("pageToken", token)
		}
	}
	var data json.RawMessage
	if err := r.snap.client.do(ctx, http.MethodGet, path, params, nil, &data); err != nil {
		return nil, "", err
	}
	if err := r.current(ctx); err != nil {
		return nil, "", err
	}
	if !utf8.Valid(data) || len(data) == 0 {
		return nil, "", errChecklistData
	}
	if q.MemoID != "" {
		return []json.RawMessage{data}, "", nil
	}
	var page checklistPage
	opts := strictJSONOpts{maxBytes: maxResponseBytes, allowUnknown: true, caseFoldTopKeys: true}
	if decodeStrictObject(data, &page, opts) != nil || validPageToken(page.Next) != nil {
		return nil, "", errChecklistData
	}
	// Count the array before retaining an unbounded number of records.
	batch, err := decodeTaskBatch(page.Memos)
	if err != nil || len(batch) == 0 && page.Next != "" {
		return nil, "", errChecklistData
	}
	return batch, page.Next, nil
}

func decodeTaskBatch(raw json.RawMessage) ([]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, err := d.Token(); err != nil || first != json.Delim('[') {
		return nil, errChecklistData
	}
	var out []json.RawMessage
	for d.More() {
		if len(out) >= checklistPageSize {
			return nil, errChecklistData
		}
		var item json.RawMessage
		if err := d.Decode(&item); err != nil {
			return nil, errChecklistData
		}
		out = append(out, item)
	}
	if end, err := d.Token(); err != nil || end != json.Delim(']') {
		return nil, errChecklistData
	}
	return out, nil
}

func (r checklistReader) observe(ctx context.Context, q checklistQuery, parse bool) (taskScan, error) {
	var none taskScan
	if r.snap.creator == "" || !strings.HasPrefix(r.snap.creator, "users/") || validUsername(strings.TrimPrefix(r.snap.creator, "users/")) != nil {
		return none, errChecklistInput
	}
	var scan taskScan
	h := sha256.New()
	enc := json.NewEncoder(h)
	if enc.Encode([]any{"memos-checklist-v1", r.snap.client.base, r.snap.creator, q.MemoID, q.Pinned, q.Query, q.Pages, q.Section, q.Show}) != nil {
		return none, errChecklistInput
	}
	visited := map[string]bool{}
	seen := map[string]bool{}
	token := ""
	bytesLeft := maxChecklistSource
	for i := 0; i < q.Pages; i++ {
		batch, next, err := r.fetch(ctx, q, token)
		if err != nil {
			return none, err
		}
		scan.Pages++
		for _, raw := range batch {
			if err := r.current(ctx); err != nil {
				return none, err
			}
			var note checklistNote
			opts := strictJSONOpts{maxBytes: maxResponseBytes, allowUnknown: true, caseFoldTopKeys: true}
			if decodeStrictObject(raw, &note, opts) != nil || note.Creator != r.snap.creator || note.State != "NORMAL" ||
				note.Content == nil || q.Pinned && !note.Pinned {
				return none, errChecklistData
			}
			id := memoID(note.Name)
			if id == "" || seen[id] || q.MemoID != "" && id != q.MemoID {
				return none, errChecklistData
			}
			seen[id] = true
			if len(*note.Content) > maxTaskNoteBytes || len(*note.Content) > bytesLeft {
				return none, errChecklistLimit
			}
			bytesLeft -= len(*note.Content)
			if enc.Encode(note) != nil {
				return none, errChecklistData
			}
			scan.Notes++
			if !parse {
				continue
			}
			entries, err := checklistMarkdown(ctx, *note.Content, q.Show)
			if err != nil {
				return none, err
			}
			if len(scan.tasks)+len(entries) > maxChecklistTasks {
				return none, errChecklistLimit
			}
			summary := noteTasks{ID: id, Pinned: note.Pinned}
			for _, item := range entries {
				item.MemoID = id
				scan.Totals.count(item)
				summary.Totals.count(item)
				scan.tasks = append(scan.tasks, item)
			}
			if len(entries) != 0 {
				scan.WithTasks++
			}
			scan.notes = append(scan.notes, summary)
		}
		scan.More = next != ""
		if next == "" {
			break
		}
		if visited[next] {
			return none, errChecklistData
		}
		visited[next] = true
		token = next
	}
	if enc.Encode([]any{scan.More, scan.Pages, scan.Notes}) != nil {
		return none, errChecklistData
	}
	scan.Revision = hex.EncodeToString(h.Sum(nil))
	return scan, nil
}
