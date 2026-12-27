package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/aiwire"
)

// What is told of a judgment that could not be made is the same whether the manager that asked tells it, or one that
// reads what the first one kept.
func TestJudgeErrorKeepsWhatIsToldOfIt(t *testing.T) {
	answered := func(status int, body string) error {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, body, status) }))
		defer srv.Close()
		_, err := ai.New(ai.Config{BaseURL: srv.URL, APIKey: "synthetic", Model: "judge"}).Complete(t.Context(), "", "judge this", 10)
		if err == nil {
			t.Fatalf("HTTP %d was no failure", status)
		}
		return err
	}
	exhausted := errors.New("judgment service failed")
	held := &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota, Until: time.Now().Add(23 * time.Minute)}}
	for name, tc := range map[string]struct {
		err    error
		outage bool
	}{
		"held":                          {held, true},
		"held, said by its caller":      {fmt.Errorf("the judge: %w", held), true},
		"out of time":                   {context.DeadlineExceeded, true},
		"out of time, tried often":      {fmt.Errorf("%w after 4 deferred retries: %w", exhausted, context.DeadlineExceeded), true},
		"cut off":                       {io.ErrUnexpectedEOF, true},
		"a gateway's 502":               {answered(http.StatusBadGateway, "bad gateway"), true},
		"no account, only in words":     {errors.New("503 Service Unavailable: no eligible upstream account"), true},
		"503 for a model it has not":    {answered(http.StatusServiceUnavailable, `{"error":{"code":"model_not_found","message":"no such model"}}`), false},
		"no judge is set up":            {aiwire.ErrNotConfigured, false},
		"no verdict in what it said":    {errors.New("no verdict in the reply"), false},
		"no verdict in it, tried often": {fmt.Errorf("%w after 4 deferred retries: %w", exhausted, errors.New("no verdict in the reply")), false},
	} {
		t.Run(name, func(t *testing.T) {
			text, outage, paused := KeepJudgeError(tc.err)
			var stored *ai.Pause // as the ledger's JSON has it
			if raw, err := json.Marshal(paused); err != nil || json.Unmarshal(raw, &stored) != nil {
				t.Fatalf("the pause is kept as %s: %v", raw, err)
			}
			told := JudgeError(text, outage, stored, aiwire.ErrNotConfigured, exhausted)
			if OutageCaused(tc.err) != tc.outage || OutageCaused(told) != tc.outage {
				t.Errorf("an outage's: %v, kept %v; want %v", OutageCaused(tc.err), OutageCaused(told), tc.outage)
			}
			for _, kind := range []error{aiwire.ErrNotConfigured, exhausted} {
				if errors.Is(told, kind) != errors.Is(tc.err, kind) {
					t.Errorf("kept as %q: %v", kind, errors.Is(told, kind))
				}
			}
			var was, is *ai.PausedError
			if errors.As(tc.err, &was) != errors.As(told, &is) || was != nil && (!was.Until.Equal(is.Until) || was.Reason != is.Reason) {
				t.Errorf("held %v, kept %v", was, is)
			}
			if told.Error() != tc.err.Error() {
				t.Errorf("kept as %q", told)
			}
		})
	}
	if err := JudgeError("", nil, nil, exhausted); err != nil {
		t.Fatalf("nothing failed: %v", err)
	}
	for text, outage := range map[string]bool{"503 Service Unavailable: no eligible upstream account": true, "no verdict in the reply": false} {
		if older := JudgeError(text, nil, nil, exhausted); OutageCaused(older) != outage { // kept by a manager that noted the words alone
			t.Errorf("%q kept by an older manager: an outage's %v", text, !outage)
		}
	}
}
