// Wave 12-3b Codex queue edit execution: apply a validated keep plan by
// deleting omitted entries and re-adding the reordered suffix with their
// original inputs. The node owns the connection, cache refresh and session
// notification behind CodexEditQueueDeps.
package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

// CodexEditQueueDeps are the node-side operations the edit execution needs.
type CodexEditQueueDeps interface {
	RefreshQueue(thread string)
	RememberQueue(ctx context.Context, thread string)
	NotifySessions()
}

// CodexEditQueue lists the queue, validates keep and applies the edit,
// returning the projected answer and a coded refusal or wire error.
func CodexEditQueue(ctx context.Context, call CodexQueueCallFunc, d CodexEditQueueDeps, thread string, keep []int, expected []string, newID func() string) (proto.QueueEdit, error) {
	entries, err := ListCodexQueue(ctx, call, thread)
	if err != nil {
		return proto.QueueEdit{}, queueRefusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	texts, images, drop, again, planOK := PlanCodexQueueEdit(entries, keep)
	if len(texts) == 0 {
		return proto.QueueEdit{}, queueRefusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	answer := proto.QueueEdit{Queue: texts, Images: images}
	if !planOK || QueueChanged(expected, texts) {
		return answer, QueueChangedRefusal()
	}
	deleted := map[int]bool{}
	for _, i := range drop {
		var result struct {
			Deleted bool `json:"deleted"`
		}
		params, _ := json.Marshal(map[string]any{
			"threadId":           thread,
			"queuedSubmissionId": entries[i].ID(),
		})
		if err := call(ctx, "thread/queue/delete", params, &result); err != nil {
			return answer, err
		}
		if !result.Deleted {
			// Codex already took the entry: the queue moved under us.
			d.RefreshQueue(thread)
			return answer, queueRefusal("queue_changed", "the Codex queue changed meanwhile: look again", nil)
		}
		deleted[i] = true
	}
	for _, i := range again {
		if !deleted[i] {
			continue // it went in already: never re-add twice
		}
		params, _ := json.Marshal(map[string]any{
			"threadId":            thread,
			"clientUserMessageId": newID(),
			"input":               entries[i].Inputs(),
		})
		if err := call(ctx, "thread/queue/add", params, nil); err != nil {
			return answer, err
		}
	}
	d.RememberQueue(ctx, thread)
	d.NotifySessions()
	return answer, nil
}
