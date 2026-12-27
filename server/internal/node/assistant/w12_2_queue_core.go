package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// Wave 12-2 typed-ahead queue decisions. The node root owns assistantInput,
// its mutex and the control channel; these functions hold the edit ordering,
// cancel-supervision and urgent requeue logic behind W122Queue* ports.

// W122QueueText is the display-text surface queuedTexts projects.
type W122QueueText interface {
	W122QueueText() string
}

// W122QueueTexts returns the queue strip words in order.
func W122QueueTexts[T W122QueueText](q []T) []string {
	if len(q) == 0 {
		return nil
	}
	out := make([]string, len(q))
	for i, w := range q {
		out[i] = w.W122QueueText()
	}
	return out
}

// W122QueueItem is the portable projection of one queued input. Raw carries
// the root assistantInput for writes that must preserve its full content.
type W122QueueItem struct {
	id     string
	text   string
	images []proto.Image
	urgent bool
	raw    any
}

// NewW122QueueItem builds a queue-item projection.
func NewW122QueueItem(id, text string, images []proto.Image, urgent bool, raw any) W122QueueItem {
	return W122QueueItem{id: id, text: text, images: images, urgent: urgent, raw: raw}
}

// ID returns the message id.
func (q W122QueueItem) ID() string { return q.id }

// Text returns the user-written text.
func (q W122QueueItem) Text() string { return q.text }

// Images returns the message images.
func (q W122QueueItem) Images() []proto.Image { return q.images }

// Urgent reports whether the item was inserted through the urgent channel.
func (q W122QueueItem) Urgent() bool { return q.urgent }

// Raw returns the original root input value.
func (q W122QueueItem) Raw() any { return q.raw }

// W122QueueProc is the process queue surface the decisions use.
type W122QueueProc interface {
	Raw() any
	ID() string
	ShortID() string
	Agent() string
	Alive() bool
	Queued() []W122QueueItem
	Supervision() []W122QueueItem
	Cancel(ctx context.Context, id string) (bool, error)
	WriteUrgent(ctx context.Context, raw any) error
}

// W122QueueDeps supplies node-level locks, process lookup and Codex dispatch.
type W122QueueDeps interface {
	W122WritesTake(id string) func()
	W122LifeTake(id string) func()
	W122QueueProc(id string) (W122QueueProc, error)
	W122Process(id string) (any, bool)
	W122ProcFor(process any) W122QueueProc
	W122CodexEdit(ctx context.Context, process any, keep []int, expected []string) (proto.QueueEdit, error)
	W122WriteAgain(ctx context.Context, process any, item W122QueueItem) error
	W122NotifySessions()
	W122Logf(format string, args ...any)
	W122Refusal(code, message string) error
}

func w122QueueItemTexts(q []W122QueueItem) []string {
	if len(q) == 0 {
		return nil
	}
	out := make([]string, len(q))
	for i, w := range q {
		out[i] = w.text
	}
	return out
}

func w122QueueHasImages(images [][]proto.Image) bool {
	for _, im := range images {
		if len(im) > 0 {
			return true
		}
	}
	return false
}

// QueueChanged says that keep was chosen on another queue than now. An app that names none (nil) is not checked.
func QueueChanged(expected, now []string) bool {
	return expected != nil && !slices.Equal(expected, now)
}

// QueueChangedRefusal answers an edit chosen on another queue. The hub words it by its reason.
func QueueChangedRefusal() error {
	return queueRefusal("queue_changed", "the queue changed meanwhile: look again", map[string]any{"reason": "queue_changed"})
}

// W122QueueEdit leaves the listed indexes queued in order and cancels the rest. The queue is read, compared with
// expected and edited under the lock a message goes in with.
func W122QueueEdit(d W122QueueDeps, ctx context.Context, id string, keep []int, expected []string) (proto.QueueEdit, error) {
	defer d.W122WritesTake(id)() // not while a message is on its way in
	// Nor while the process is taken or let go (assistantLife: a round's process retiring, assistant_round.go
	// roundSettled): between the last cancel and the first write again nothing is queued and it may look settled, and
	// the messages cancelled would be written into a process let go.
	defer d.W122LifeTake(id)()
	p, err := d.W122QueueProc(id)
	if err != nil {
		return proto.QueueEdit{}, err
	}
	if p.Agent() == "codex" {
		return d.W122CodexEdit(ctx, p.Raw(), keep, expected)
	}
	queue := p.Queued()
	if len(queue) == 0 {
		return proto.QueueEdit{}, d.W122Refusal("nothing_queued", "nothing is queued for the conversation any more")
	}
	answer := proto.QueueEdit{Queue: w122QueueItemTexts(queue), Images: make([][]proto.Image, len(queue))}
	for i, w := range queue {
		answer.Images[i] = w.Images()
	}
	if !w122QueueHasImages(answer.Images) {
		answer.Images = nil
	}
	if QueueChanged(expected, answer.Queue) {
		return answer, QueueChangedRefusal()
	}
	seen := map[int]bool{}
	for _, k := range keep {
		if k < 0 || k >= len(queue) || seen[k] {
			return answer, d.W122Refusal("queue_changed", "the queue changed meanwhile: look again")
		}
		seen[k] = true
	}
	same := 0 // kept where they are
	for same < len(keep) && keep[same] == same {
		same++
	}
	var drop, again []int
	if slices.IsSorted(keep[same:]) { // nothing moves: only the ones left out go
		for i := same; i < len(queue); i++ {
			if !seen[i] {
				drop = append(drop, i)
			}
		}
	} else {
		for i := same; i < len(queue); i++ {
			drop = append(drop, i)
		}
		again = keep[same:]
	}
	cancelled := map[int]bool{}
	taken := false
	mutated := false
	var cancelErr, writeErr error
	defer func() {
		if mutated || (cancelErr == nil && writeErr == nil) {
			d.W122NotifySessions()
		}
	}()
	for _, i := range drop {
		ok, err := p.Cancel(ctx, queue[i].ID())
		if err != nil {
			cancelErr = err
			break
		}
		cancelled[i] = ok
		if ok {
			mutated = true
		} else if !seen[i] {
			taken = true
		}
	}
	for _, i := range again {
		if !cancelled[i] {
			continue // it went in already: never twice
		}
		if err := d.W122WriteAgain(ctx, p.Raw(), queue[i]); err != nil {
			writeErr = err
			break
		}
		mutated = true
	}
	if cancelErr != nil {
		return answer, cancelErr
	}
	if writeErr != nil {
		return answer, writeErr
	}
	if taken {
		return answer, d.W122Refusal("queue_taken", "Persona has taken that message in already")
	}
	return answer, nil
}

// W122QueueCancelSupervision takes back unstarted supervision messages.
func W122QueueCancelSupervision(d W122QueueDeps, ctx context.Context, id string) (int, error) {
	defer d.W122WritesTake(id)() // not while a message is on its way in
	defer d.W122LifeTake(id)()
	raw, ok := d.W122Process(id)
	if !ok {
		return 0, nil
	}
	p := d.W122ProcFor(raw)
	if p == nil || !p.Alive() || p.Agent() != "claude" {
		return 0, nil
	}
	waiting := p.Supervision()
	cancelled := 0
	defer func() {
		if cancelled > 0 {
			d.W122NotifySessions()
		}
	}()
	for _, w := range waiting {
		ok, err := p.Cancel(ctx, w.ID())
		if err != nil {
			return cancelled, err
		}
		if ok {
			cancelled++
		}
	}
	return cancelled, nil
}

// W122QueueWriteUrgent writes an urgent input ahead of normal queued inputs,
// restoring displaced normal inputs behind it.
func W122QueueWriteUrgent(d W122QueueDeps, ctx context.Context, q W122QueueProc, in any) error {
	queue := q.Queued()
	firstNormal := -1
	for i, w := range queue {
		if !w.Urgent() {
			firstNormal = i
			break
		}
	}
	if firstNormal < 0 {
		return q.WriteUrgent(ctx, in)
	}
	var displaced []W122QueueItem
	for i := firstNormal; i < len(queue); i++ {
		ok, err := q.Cancel(ctx, queue[i].ID())
		if err != nil {
			// Best-effort restore any already cancelled inputs before reporting the error.
			for _, w := range displaced {
				_ = d.W122WriteAgain(ctx, q.Raw(), w)
			}
			return err
		}
		if ok {
			displaced = append(displaced, queue[i])
		}
	}
	if err := q.WriteUrgent(ctx, in); err != nil {
		for _, w := range displaced {
			_ = d.W122WriteAgain(ctx, q.Raw(), w)
		}
		return err
	}
	for _, w := range displaced {
		if err := d.W122WriteAgain(ctx, q.Raw(), w); err != nil {
			d.W122Logf("assistant %s: re-queue displaced normal input: %v", q.ShortID(), err)
		}
	}
	d.W122NotifySessions()
	return nil
}
