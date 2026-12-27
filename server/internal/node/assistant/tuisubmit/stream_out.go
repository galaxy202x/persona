package tuisubmit

import (
	"encoding/json"
	"io"
	"sync"
)

// Stream writes the bridge's stream-json lines, one writer at a time.
type Stream struct {
	mu sync.Mutex
	w  io.Writer
}

func NewStream(w io.Writer) *Stream { return &Stream{w: w} }

func (o *Stream) Emit(v map[string]any) {
	line, _ := json.Marshal(v)
	o.mu.Lock()
	defer o.mu.Unlock()
	_, _ = o.w.Write(append(line, '\n'))
}

// Answer answers a control request: nil err is success.
func (o *Stream) Answer(id string, err error) { o.AnswerWith(id, nil, err) }

// AnswerWith is Answer with what a successful request says.
func (o *Stream) AnswerWith(id string, response map[string]any, err error) {
	r := map[string]any{"subtype": "success", "request_id": id}
	if response != nil {
		r["response"] = response
	}
	if err != nil {
		r = map[string]any{"subtype": "error", "request_id": id, "error": err.Error()}
	}
	o.Emit(map[string]any{"type": "control_response", "response": r})
}

// EmitWaiting is NewWaiting's changed.
func (o *Stream) EmitWaiting(waiting []string, withdrawn string) {
	o.Emit(map[string]any{"type": WaitingType, "waiting": waiting, "withdrawn": withdrawn})
}
