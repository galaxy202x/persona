package codexhistory

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"hash/fnv"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

// ErrChanged means a turn the file already has is not in the database as it
// was (the App rolled the chat back).
var ErrChanged = errors.New("a written turn changed")

// WriteResult reports the last turn written (history_ordinal; the mark's when
// none was), its turn_id and status in the database, and any open-turn prefix
// cursor carried into <file>.mark for incremental append.
type WriteResult = writeResult

type writeResult struct {
	Turn       int64
	TurnID     string
	Status     string
	Open       bool
	ItemOrd    int64
	ItemCount  int
	ItemHash   string
	TurnAtMs   int64
	PrevTurnID string
	PrevStatus string
}

// ProjectItem returns the rollout item JSON, or nil for an item the transcript omits.
type ProjectItem func(kind string, raw []byte, recordedTime bool) json.RawMessage

// Program resolves the sqlite3 executable the writer runs.
type Program func() (string, error)

// WriteDeps are the node-provided capabilities the writer needs.
type WriteDeps = writeDeps

type writeDeps struct {
	ResolveProgram Program
	OpenRollout    RolloutOpener
	ProjectItem    ProjectItem
}

// envelope is the outer rollout line. encoding/json sorts map keys, so the
// historical map envelope serialized payload,timestamp,type; the struct fields
// are declared in that exact order to keep bytes identical.
type envelope struct {
	Payload   any    `json:"payload"`
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
}

type sessionMetaPayload struct {
	Cwd        string `json:"cwd"`
	ID         string `json:"id"`
	Originator string `json:"originator"`
	Source     string `json:"source"`
}

type taskStartedPayload struct {
	TurnID string `json:"turn_id"`
	Type   string `json:"type"`
}

type closingPayload struct {
	DurationMs *int64 `json:"duration_ms,omitempty"`
	Error      any    `json:"error,omitempty"`
	TurnID     string `json:"turn_id"`
	Type       string `json:"type"`
}

type itemCompletedPayload struct {
	Item json.RawMessage `json:"item"`
	Type string          `json:"type"`
}

type errorMessage struct {
	Message string `json:"message"`
}

// Write writes thread t's turns to path: when grow, new turns (or new items and
// completion of an open running turn when mark.Open) are appended in place
// after verifying the mark's boundary (else ErrChanged with no bytes written);
// otherwise all turns are written as a new file through a temp rename beginning
// with session_meta, and no file when no turn is written.
func Write(ctx context.Context, db string, t Thread, path string, mark Mark, grow bool, deps WriteDeps) (WriteResult, error) {
	res := WriteResult{Turn: -1}
	if grow {
		res = WriteResult{
			Turn: mark.Turn, TurnID: mark.TurnID, Status: mark.Status,
			Open: mark.Open, ItemOrd: mark.ItemOrd, ItemCount: mark.ItemCount,
			ItemHash: mark.ItemHash, TurnAtMs: mark.TurnAtMs,
			PrevTurnID: mark.PrevTurnID, PrevStatus: mark.PrevStatus,
		}
		if mark.Open && !t.IncludeRunning {
			return res, ErrChanged
		}
	}
	sqlite, err := deps.ResolveProgram()
	if err != nil {
		return res, err
	}
	if !nodeclient.ValidSessionID(t.ID) {
		return res, fmt.Errorf("bad thread id")
	}
	// The output first: a process once started is always waited for.
	var file *os.File
	if grow {
		file, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	} else {
		file, err = os.CreateTemp(filepath.Dir(path), ".write-*")
	}
	if err != nil {
		return res, err
	}
	defer func() {
		file.Close()
		if !grow {
			os.Remove(file.Name()) // close first: Windows cannot remove the open temporary file
		}
	}()
	w := bufio.NewWriterSize(file, 256<<10)
	marshalLine := func(at time.Time, typ string, payload any) []byte {
		b, _ := json.Marshal(envelope{Payload: payload, Timestamp: at.UTC().Format(time.RFC3339Nano), Type: typ})
		return b
	}
	writeRaw := func(b []byte) {
		w.Write(b)
		w.WriteByte('\n')
	}
	line := func(at time.Time, typ string, payload any) {
		writeRaw(marshalLine(at, typ, payload))
	}
	var ordBuf [24]byte
	feedHash := func(h hash.Hash64, itemOrd int64, raw []byte) {
		h.Write(strconv.AppendInt(ordBuf[:0], itemOrd, 10))
		h.Write([]byte{'\x1f'})
		h.Write(raw)
		h.Write([]byte{'\n'})
	}
	hashHex := func(h hash.Hash64, count int) string {
		if count == 0 {
			return ""
		}
		return fmt.Sprintf("%016x", h.Sum64())
	}

	from, joinFrom := int64(-1), int64(-1)
	joinOp := ">"
	checkPrev := false
	if grow {
		from = mark.Turn // read again: it must still be the turn written
		joinFrom = mark.Turn
		if mark.Open {
			joinOp = ">="
		}
		if mark.PrevStatus != "" && mark.Turn > 0 {
			checkPrev = true
			from = mark.Turn - 1
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// One query, one snapshot: each turn (in order) with its items (in order); a closed mark turn (and any unsettled
	// predecessor) is read without its items, while an open mark turn reads its items so already-written prefix items
	// can be verified before appending new ones. Every value is one line: JSON escapes control characters within its
	// strings, so neither the separator nor a newline appears in one, and line breaks between values are blanked.
	oneLine := func(col string) string {
		return `REPLACE(REPLACE(COALESCE(` + col + `, ''), char(10), ' '), char(13), ' ')`
	}
	cte, err := TurnsSQL(filepath.Dir(db), t, deps.OpenRollout)
	if err != nil {
		return res, err
	}
	q := cte + fmt.Sprintf(`SELECT t.history_ordinal, t.turn_id, t.status, COALESCE(t.duration_ms, -1), `+oneLine("t.error_json")+`, `+
		`COALESCE(i.created_at_ms, 0), COALESCE(i.item_type, ''), `+oneLine("i.item_json")+`, COALESCE(i.rollout_ordinal, -1) FROM history t `+
		`LEFT JOIN thread_items i ON i.thread_id = t.thread_id AND i.turn_id = t.turn_id AND t.history_ordinal %s %d `+
		`WHERE t.history_ordinal >= %d ORDER BY t.history_ordinal, i.rollout_ordinal`, joinOp, joinFrom, from)
	cmd := exec.CommandContext(ctx, sqlite, "-readonly", "-bail", "-noheader", "-list", "-separator", "\x1f", "-cmd", ".timeout 2000", sqlitecli.Target(db), q)
	sqlitecli.HideWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return res, err
	}
	if err := cmd.Start(); err != nil {
		return res, err
	}

	type heldItem struct {
		ord  int64
		at   time.Time
		item json.RawMessage
	}
	type turn struct {
		ordinal        int64
		id, status     string
		durationMs     int64
		errJSON        string
		last           time.Time
		final, done    bool        // done: written before (closed mark turn or verified predecessor)
		resumed        bool        // grow && mark.Open: task_started + prefix items are already in the file
		prefixVerified bool        // for resumed: prefix items matched mark.ItemCount + mark.ItemHash
		prefixCount    int         // for resumed: projected items seen with ord <= mark.ItemOrd
		itemOrd        int64       // highest projected item rollout_ordinal seen in this turn (-1 when none)
		itemCount      int         // total projected items in this turn
		hasher         hash.Hash64 // rolling FNV-64a digest of projected items for resumed open turn
		held           []heldItem  // a turn not finished: its items, written at EOF (if IncludeRunning) or once a later turn shows it ended
		heldStart      time.Time
	}
	isFinal := func(status string) bool {
		return status == "completed" || status == "failed" || status == "interrupted"
	}
	unsettledOrd := int64(-1)
	unsettledID, unsettledStatus := "", ""
	if checkPrev {
		unsettledOrd, unsettledID, unsettledStatus = mark.Turn-1, mark.PrevTurnID, mark.PrevStatus
	}
	applyUnsettledPrev := func(r *WriteResult) {
		if unsettledOrd == r.Turn-1 {
			r.PrevTurnID, r.PrevStatus = unsettledID, unsettledStatus
		}
	}
	metaWritten := grow
	startTurn := func(c *turn, at time.Time) {
		if !metaWritten {
			line(at, "session_meta", sessionMetaPayload{Cwd: t.Cwd, ID: t.ID, Originator: "Codex Desktop", Source: "vscode"})
			metaWritten = true
		}
		line(at, "event_msg", taskStartedPayload{TurnID: c.id, Type: "task_started"})
	}
	closeTurn := func(c *turn, aborted bool) {
		closing := closingPayload{TurnID: c.id, Type: "task_complete"}
		switch {
		case aborted || c.status == "interrupted":
			closing.Type = "turn_aborted"
		case c.status == "failed":
			if json.Valid([]byte(c.errJSON)) {
				closing.Error = json.RawMessage(c.errJSON)
			} else {
				closing.Error = errorMessage{Message: "The turn failed."}
			}
		}
		if c.durationMs >= 0 && closing.Type == "task_complete" {
			d := c.durationMs
			closing.DurationMs = &d
		}
		line(c.last, "event_msg", closing)
		if aborted {
			unsettledOrd, unsettledID, unsettledStatus = c.ordinal, c.id, c.status
		}
		res = WriteResult{Turn: c.ordinal, TurnID: c.id, Status: c.status}
		applyUnsettledPrev(&res)
	}
	changed := false
	verifyResumed := func(c *turn) bool {
		if !c.resumed || c.prefixVerified {
			return true
		}
		if c.prefixCount != mark.ItemCount || hashHex(c.hasher, c.prefixCount) != mark.ItemHash {
			changed = true
			return false
		}
		c.prefixVerified = true
		return true
	}
	// ended: c is followed by a later turn, so it is over.
	ended := func(c *turn) bool {
		switch {
		case c == nil || c.done:
			return true
		case c.resumed:
			if !verifyResumed(c) {
				return false
			}
			closeTurn(c, !c.final)
			return true
		case c.final:
			closeTurn(c, false)
			return true
		default:
			startTurn(c, c.heldStart)
			for _, it := range c.held {
				line(it.at, "event_msg", itemCompletedPayload{Item: it.item, Type: "item_completed"})
			}
			closeTurn(c, true)
			return true
		}
	}
	at := time.UnixMilli(t.UpdatedAtMs)
	if t.Paginated && !grow {
		originator := "Codex"
		if t.Source == "vscode" {
			originator = "Codex Desktop"
		}
		line(at, "session_meta", sessionMetaPayload{Cwd: t.Cwd, ID: t.ID, Originator: originator, Source: t.Source})
		metaWritten = true
	}
	var cur *turn
	sawMark := !grow
	r := bufio.NewReaderSize(stdout, 1<<20)
	var readErr error
	for !changed {
		row, err := r.ReadBytes('\n')
		if parts := strings.SplitN(strings.TrimSuffix(string(row), "\n"), "\x1f", 9); len(parts) == 9 {
			ordinal, _ := strconv.ParseInt(parts[0], 10, 64)
			if grow && !sawMark && mark.Open && ordinal == mark.Turn && mark.TurnAtMs > 0 {
				at = time.UnixMilli(mark.TurnAtMs)
			}
			ms, _ := strconv.ParseInt(parts[5], 10, 64)
			if ms > 0 {
				at = time.UnixMilli(ms)
			}
			if cur == nil || cur.ordinal != ordinal {
				switch {
				case checkPrev && cur == nil:
					if ordinal != mark.Turn-1 || parts[1] != mark.PrevTurnID || parts[2] != mark.PrevStatus {
						changed = true
						continue
					}
					cur = &turn{ordinal: ordinal, id: parts[1], status: parts[2], done: true}
				case grow && !sawMark:
					if ordinal != mark.Turn || parts[1] != mark.TurnID || (!mark.Open && parts[2] != mark.Status) {
						changed = true
						continue
					}
					sawMark = true
					dur, _ := strconv.ParseInt(parts[3], 10, 64)
					status := parts[2]
					if mark.Open {
						heldStart := at
						if mark.TurnAtMs > 0 {
							heldStart = time.UnixMilli(mark.TurnAtMs)
						}
						cur = &turn{
							ordinal: ordinal, id: parts[1], status: status, durationMs: dur, errJSON: parts[4],
							last: at, heldStart: heldStart, final: isFinal(status),
							resumed: true, itemOrd: -1, hasher: fnv.New64a(),
						}
					} else {
						cur = &turn{ordinal: ordinal, id: parts[1], status: status, done: true}
					}
				default:
					if !ended(cur) {
						continue
					}
					dur, _ := strconv.ParseInt(parts[3], 10, 64)
					status := parts[2]
					cur = &turn{
						ordinal: ordinal, id: parts[1], status: status, durationMs: dur, errJSON: parts[4],
						last: at, heldStart: at, final: isFinal(status), itemOrd: -1,
					}
					if cur.final {
						startTurn(cur, at)
					}
				}
			}
			cur.last = at
			if item := deps.ProjectItem(parts[6], []byte(parts[7]), ms > 0); item != nil && !cur.done {
				itemOrd, _ := strconv.ParseInt(parts[8], 10, 64)
				switch {
				case cur.resumed:
					raw := marshalLine(at, "event_msg", itemCompletedPayload{Item: item, Type: "item_completed"})
					if mark.ItemCount > 0 && itemOrd <= mark.ItemOrd {
						feedHash(cur.hasher, itemOrd, raw)
						cur.prefixCount++
						cur.itemCount++
						cur.itemOrd = itemOrd
					} else {
						if !verifyResumed(cur) {
							continue
						}
						feedHash(cur.hasher, itemOrd, raw)
						cur.itemCount++
						cur.itemOrd = itemOrd
						writeRaw(raw)
					}
				case cur.final:
					line(at, "event_msg", itemCompletedPayload{Item: item, Type: "item_completed"})
				default:
					cur.held = append(cur.held, heldItem{ord: itemOrd, at: at, item: item})
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				readErr = err
			}
			break
		}
	}
	if changed || readErr != nil {
		cancel() // the rest of the query is not needed
	}
	waitErr := cmd.Wait()
	switch {
	case changed:
		return res, ErrChanged
	case readErr != nil:
		return res, readErr
	case waitErr != nil:
		return res, fmt.Errorf("%v: %s", waitErr, strings.TrimSpace(stderr.String()))
	case grow && !sawMark:
		return res, ErrChanged // the mark's turn is gone
	}
	switch {
	case cur == nil || cur.done:
	case cur.resumed:
		if !verifyResumed(cur) {
			return res, ErrChanged
		}
		if cur.final {
			closeTurn(cur, false)
		} else {
			itemOrd := cur.itemOrd
			if cur.itemCount == 0 {
				itemOrd = 0
			}
			res = WriteResult{
				Turn: cur.ordinal, TurnID: cur.id, Status: cur.status,
				Open: true, ItemOrd: itemOrd, ItemCount: cur.itemCount,
				ItemHash: hashHex(cur.hasher, cur.itemCount), TurnAtMs: cur.heldStart.UnixMilli(),
			}
			applyUnsettledPrev(&res)
		}
	case cur.final:
		closeTurn(cur, false)
	case t.IncludeRunning:
		// Project completed items of the trailing inProgress turn without inventing a completion,
		// recording the open-turn prefix cursor so later items and turn completion append in place.
		startTurn(cur, cur.heldStart)
		h := fnv.New64a()
		itemOrd := int64(0)
		for _, it := range cur.held {
			raw := marshalLine(it.at, "event_msg", itemCompletedPayload{Item: it.item, Type: "item_completed"})
			feedHash(h, it.ord, raw)
			itemOrd = it.ord
			writeRaw(raw)
		}
		res = WriteResult{
			Turn: cur.ordinal, TurnID: cur.id, Status: cur.status,
			Open: true, ItemOrd: itemOrd, ItemCount: len(cur.held),
			ItemHash: hashHex(h, len(cur.held)), TurnAtMs: cur.heldStart.UnixMilli(),
		}
		applyUnsettledPrev(&res)
	}
	if err := w.Flush(); err != nil {
		return res, err
	}
	if err := file.Close(); err != nil {
		return res, err
	}
	switch {
	case grow: // appended
		return res, nil
	case res.Turn < 0 && !t.Paginated: // an App-only chat without a completed turn keeps its previous behavior
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return res, err
		}
		return res, nil
	}
	return res, os.Rename(file.Name(), path)
}
