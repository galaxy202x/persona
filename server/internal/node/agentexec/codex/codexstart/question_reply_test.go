package codexstart

import (
	"context"
	"errors"
	"testing"
)

func TestSubmitQuestionReply(t *testing.T) {
	blocked := errors.New("blocked")
	unknown := errors.New("unknown delivery")
	refused := errors.New("refused")
	possiblyDelivered := errors.New("possibly delivered")
	for _, tc := range []struct {
		name, pane    string
		hostErr, want error
		prompt, paste int
	}{
		{"core", "herdr-core:t1", nil, nil, 1, 0},
		{"core refusal", "herdr-core:t1", blocked, refused, 1, 0},
		{"core uncertain", "herdr-core:t1", unknown, possiblyDelivered, 1, 0},
		{"classic", "herdr:w1:p1", nil, nil, 0, 1},
		{"classic failure", "herdr:w1:p1", unknown, unknown, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const text = "question reply"
			var promptCalls, pasteCalls int
			check := func(c context.Context, pane, got string) {
				if c != ctx || pane != tc.pane || got != text {
					t.Fatalf("unexpected submission: %v %q %q", c, pane, got)
				}
			}
			got := SubmitQuestionReply(ctx, tc.pane, text,
				func(c context.Context, pane, got string, shows func(string, string) bool) error {
					check(c, pane, got)
					pasteCalls++
					if !shows(text, text) || shows("different", text) {
						t.Fatal("paste verification changed")
					}
					return tc.hostErr
				},
				func(c context.Context, pane, got string) error { check(c, pane, got); promptCalls++; return tc.hostErr },
				func(err error) error {
					if errors.Is(err, blocked) {
						return refused
					}
					return nil
				},
				func(err error) error {
					if err != nil {
						return possiblyDelivered
					}
					return nil
				})
			if got != tc.want || promptCalls != tc.prompt || pasteCalls != tc.paste {
				t.Fatalf("got %v, prompt/paste %d/%d, want %v %d/%d", got, promptCalls, pasteCalls, tc.want, tc.prompt, tc.paste)
			}
		})
	}
}
