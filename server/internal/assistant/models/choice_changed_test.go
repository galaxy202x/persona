package models

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// rowStore also reads one setting with its row's revision, as the pins do.
type rowStore struct{ *platformtest.MemStore }

func (s rowStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	revisions, err := s.SettingsWithRevisions(ctx, map[string]any{key: out})
	return revisions[key], revisions[key] > 0, err
}

// Whichever way the default or a direction lead's pin is chosen again, it is announced: messages may wait there for just that,
// up to an hour. What another purpose runs on is nobody's hold.
func TestChoosingTheDefaultOrAPinIsAnnounced(t *testing.T) {
	ctx := t.Context()
	st := rowStore{&platformtest.MemStore{}}
	s := newServiceOnM8(t, newFakeHub().withMachine(), st)
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.claude"})
	heard := make(chan string, 16)
	s.policy = stubConversationPolicyPort{pickChanged: func(_ context.Context, sid string) { heard <- sid }}
	prepare := func(model string) ModelGroupPreparation {
		t.Helper()
		p, err := s.PrepareModelGroupPatch(ctx, "assistant", ModelPatch{Model: []byte(`"` + model + `"`)}, false, false)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, step := range []struct {
		name string
		do   func() error
		want string // "-" for nothing
	}{
		{"another purpose is saved", func() error {
			return s.SaveModelRecord(ctx, "agent.new", 0, assistantwire.ModelBinding{PermissionMode: "plan"})
		}, "-"},
		{"it is saved", func() error {
			return s.SaveModelRecord(ctx, "assistant", modelRecordOf(t, s, "assistant").Revision, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "one"})
		}, ""},
		{"an approved edit", func() error { _, err := s.ApplyModelGroupPatch(ctx, prepare("two")); return err }, ""},
		{"an approved edit among others", func() error {
			req, _, err := settings.ParseBatchRequest([]byte(`{"changes":[{"action":"set","key":"model_config.assistant","value":{"model":"three"}},{"action":"set","key":"model_config.agent.new","value":{"permission_mode":"default"}}]}`))
			if err != nil {
				return err
			}
			batch, err := settings.BeginBatch[struct{}, struct{}](ctx, req, st, BatchRows(req), nil, nil, func(_ map[string]any, write func() error) error { return write() })
			if err != nil {
				return err
			}
			b := settings.BatchFrom[struct{}, struct{}](batch)
			b.Stage("model_config.assistant", prepare("three").Stage, nil, "", nil, false)
			commit, err := b.Prepare(nil, nil, nil)
			if err != nil {
				return err
			}
			_, err = commit(ctx)
			return err
		}, ""},
		{"a lead's pin", func() error {
			_, err := s.writeDirectionPin(ctx, "lead", &assistantwire.ModelDirectionPin{DirectionID: "lead", Provider: "launcher.claude"})
			return err
		}, "lead"},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		wait := 5 * time.Second
		if step.want == "-" {
			wait = 50 * time.Millisecond
		}
		select {
		case sid := <-heard:
			if sid != step.want {
				t.Fatalf("%s: announced for %q, want %q", step.name, sid, step.want)
			}
		case <-time.After(wait):
			if step.want != "-" {
				t.Fatalf("%s: not announced", step.name)
			}
		}
	}
	if len(heard) != 0 {
		t.Fatalf("%d more announcements", len(heard))
	}
}
