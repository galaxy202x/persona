package tuisubmit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// The bridge and the node share a journal. Keep the numeric .stop readable by
// older bridges and pair it with the hub cutoff for inputs carrying both times.
type hubStop struct {
	Local time.Time `json:"local"`
	Hub   time.Time `json:"hub"`
}

func readHubStop(path string) (hubStop, error) {
	var mark hubStop
	raw, err := os.ReadFile(path + ".stop-hub")
	if errors.Is(err, os.ErrNotExist) {
		return mark, nil
	}
	if err != nil {
		return mark, err
	}
	// A damaged pair cannot establish order. Keep the independent local
	// cutoff usable and let the next hub Stop replace this file.
	if json.Unmarshal(raw, &mark) != nil || mark.Hub.IsZero() || mark.Local.IsZero() {
		return hubStop{}, nil
	}
	return mark, nil
}

var stopMu sync.Mutex

// StopInputsAtHub records the owner's Stop even before the first bridge starts.
// Concurrent interrupts can reach the node in either order. Advance each clock
// independently and publish the pair first so recovery can repeat the local mark.
func StopInputsAtHub(path string, local, hub time.Time) error {
	if path == "" || hub.IsZero() {
		return StopInputs(path, local)
	}
	stopMu.Lock()
	defer stopMu.Unlock()
	mark, err := readHubStop(path)
	if err != nil {
		return err
	}
	if local.After(mark.Local) {
		mark.Local = local
	}
	if hub.After(mark.Hub) {
		mark.Hub = hub
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	raw, err := json.Marshal(mark)
	if err != nil {
		return err
	}
	if err := writeTUIInputFile(path+".stop-hub", raw); err != nil {
		return err
	}
	return raiseInputMark(path+".stop", mark.Local)
}

// InputStopped says that a Stop came after the hub received an owner message the node is about to write.
func InputStopped(path string, hub time.Time) bool {
	return path != "" && inputStopped(path, tuiPendingInput{Sent: time.Now(), HubAt: hub})
}

// CancelInput settles a stopped owner message that no process gets. Its text goes nowhere. A bridge holds the journal
// until it ends (held), and the recovery after it reports the message.
func CancelInput(ctx context.Context, path, id string, hub time.Time, held bool) error {
	at := time.Now()
	line, err := json.Marshal(map[string]any{"client_msg_id": id, "uuid": "stopped-" + at.UTC().Format(time.RFC3339Nano), "sent_at": at, "hub_input_at": hub})
	if err != nil || held {
		return errors.Join(err, AcceptInput(path, line))
	}
	j, err := OpenInputJournalContext(ctx, path)
	if err != nil {
		return err
	}
	defer j.Close()
	_, err = j.Settle([][]byte{line})
	return err
}

// skipStopped checks a tracked input before a fallback would bypass StageLine.
// Without a journal the accepted file remains for recovery.
func (s *Submitter) skipStopped(line []byte) bool {
	in, ok := ownedInput(line)
	if !ok || s.path() == "" || !inputStopped(s.path(), in) {
		return false
	}
	if s.journal != nil {
		s.GiveUp([][]byte{line})
	} else {
		in.Status = tuiInputCancelled
		s.outcomes([]devicewire.ModelInputReport{in.report()})
	}
	s.undelivered(ErrInputStopped, 1)
	return true
}

// ForwardFallback hands the print process pending messages first, except those stopped before they reached it.
func (s *Submitter) ForwardFallback(ctx context.Context, w io.WriteCloser, pending [][]byte, lines <-chan []byte) {
	write := func(l []byte) error {
		if !s.waiting.take(l) || s.skipStopped(l) {
			return nil
		}
		ReleaseInput(s.file, l) // it tracks none
		_, err := w.Write(l)
		if err != nil {
			_ = AcceptInput(s.file, l)
		}
		return err
	}

	defer w.Close()
	for _, l := range pending {
		if write(l) != nil {
			return
		}
	}
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				return
			}
			if write(l) != nil {
				return
			}
		case <-ctx.Done():
			return // the node stops us: the group's signal reaches claude -p too
		}
	}
}
