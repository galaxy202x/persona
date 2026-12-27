package codexstart

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"
)

// RolloutOpener opens a (possibly zstd-compressed) rollout file for reading and
// returns a close function. The node binds its own compression opener; the
// library cannot import the node package's zstd helper.
type RolloutOpener func(f *os.File) (io.Reader, func(), error)

// LineTime reads the timestamp a rollout line names in its session_meta event.
// It is the node's lineTime rule, moved verbatim: the last timestamp marker on
// the line, parsed as RFC3339 with fractional seconds.
func LineTime(line []byte) time.Time {
	key := []byte(`"timestamp":"`)
	i := bytes.LastIndex(line, key)
	if i < 0 {
		return time.Time{}
	}
	rest := line[i+len(key):]
	j := bytes.IndexByte(rest, '"')
	if j < 0 {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, string(rest[:j]))
	return t
}

// Unused reports that nobody has used the thread of the rollout at path: it holds only what Codex writes when it makes a
// thread, no message and no turn. One that cannot be read whole is not known to be unused.
func Unused(path string, open RolloutOpener) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if open == nil {
		open = func(f *os.File) (io.Reader, func(), error) { return f, func() {}, nil }
	}
	reader, closeReader, err := open(f)
	if err != nil {
		return false
	}
	defer closeReader()
	sc := bufio.NewScanner(reader)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	made := false
	for sc.Scan() {
		var line struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
			} `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &line) != nil {
			return false
		}
		switch {
		case line.Type == "session_meta":
			made = true
		case line.Type == "event_msg" && line.Payload.Type == "thread_settings_applied":
		default:
			return false
		}
	}
	return made && sc.Err() == nil
}

// HasTurn asks Codex itself whether a thread has a turn: a paginated one keeps them in a database too, and may go on in
// another rollout than the one that began it. Only two codes say that there is none to list, seen with the real Codex
// 0.153.4, 0.177.4 and 0.180.0: -32600 before the first message ("not materialized yet") and for a method that it does not
// know, and -32601 while a paginated thread has no turn (only 0.153.4: "list_turns is not supported yet"). -32600 is also a
// thread that is not loaded: its rollout alone tells then, which has the first turn whichever process ran it. Every other
// error, such as -32603 for a history database that it cannot read, and no answer at all mean that nobody knows, so it may
// have one.
func HasTurn(thread string, call func(ctx context.Context, method string, params, reply any) error) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ask := struct {
		Thread string `json:"threadId"`
		Limit  int    `json:"limit"`
	}{thread, 1}
	var page struct {
		Data []json.RawMessage `json:"data"`
	}
	err := call(ctx, "thread/turns/list", ask, &page)
	var said interface {
		error
		RPCCode() int
	}
	if errors.As(err, &said) && (said.RPCCode() == -32600 || said.RPCCode() == -32601) {
		return false
	}
	return err != nil || len(page.Data) > 0
}

// ThreadStart reports when a rollout's thread began (its session_meta) and the
// text of its first user message ("" when there is none yet). It scans at most
// the first 200 lines; a missing or unreadable file yields the zero time and
// empty text, matching the node's previous behaviour.
func ThreadStart(path string, open RolloutOpener) (time.Time, string) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, ""
	}
	defer f.Close()
	if open == nil {
		open = func(f *os.File) (io.Reader, func(), error) { return f, func() {}, nil }
	}
	reader, closeReader, err := open(f)
	if err != nil {
		return time.Time{}, ""
	}
	defer closeReader()
	sc := bufio.NewScanner(reader)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	var began time.Time
	for lines := 0; sc.Scan() && lines < 200; lines++ {
		line := sc.Bytes()
		if lines == 0 {
			began = LineTime(line)
		}
		if !strings.Contains(string(line), `"UserMessage"`) {
			continue
		}
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
				Item struct {
					Type    string `json:"type"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"item"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &l) != nil || l.Payload.Type != "item_completed" || l.Payload.Item.Type != "UserMessage" {
			continue
		}
		var b strings.Builder
		for _, c := range l.Payload.Item.Content {
			b.WriteString(c.Text)
		}
		return began, b.String()
	}
	return began, ""
}
