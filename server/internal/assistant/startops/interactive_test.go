package startops

import (
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTurnTargetMachine(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		handoffMain, startMain          bool
		handoff, workspace, start, want string
	}{
		{"main handoff uses current route", true, false, "handoff", "workspace", "explicit", "main-route"},
		{"main start ignores explicit computer", false, true, "", "", "explicit", "default"},
		{"handoff precedes workspace and start", false, false, "handoff", "workspace", "explicit", "handoff"},
		{"workspace precedes start", false, false, "", "workspace", "explicit", "workspace"},
		{"explicit start precedes default", false, false, "", "", "explicit", "explicit"},
		{"fall back to default", false, false, "", "", "", "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := TurnTargetMachine(tc.handoffMain, tc.startMain, tc.handoff, tc.workspace, tc.start, "main-route", "default")
			if got != tc.want {
				t.Fatalf("target machine = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTurnErrorBodyLocalRefusal(t *testing.T) {
	const lang, machine, key = i18n.Ja, "Studio", "assistant-start.main_changed"
	localErr := i18n.Err(key)
	for _, tc := range []struct {
		name   string
		status int
		code   string
	}{
		{"local conflict", 0, "conflict"},
		{"explicit bad request", http.StatusBadRequest, "internal"},
		{"explicit conflict", http.StatusConflict, "internal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := TurnErrorBody(lang, machine, tc.status, localErr)
			if body["code"] != tc.code || body["error"] != i18n.T(lang, key) {
				t.Fatalf("body = %v, want code %q and localized conflict", body, tc.code)
			}
			if _, ok := body["user_message"]; ok {
				t.Fatalf("local refusal has computer failure copy: %v", body)
			}
		})
	}
}

func TestTurnErrorBodyNodeFailure(t *testing.T) {
	const lang, machine = i18n.ZhHans, "Studio"
	for _, tc := range []struct {
		name      string
		err       error
		code, key string
		delivered any
	}{
		{"502 disconnected", rpc.ErrClosed, "node_unreachable", "apierr-apierr.computer_unreachable", nil},
		{"503 offline", apierr.ErrOffline, "node_unreachable", "apierr-apierr.computer_offline", "none"},
		{"504 deadline", &rpc.Error{Code: "deadline", Message: "deadline exceeded"}, "deadline", "apierr-apierr.computer_timeout", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := TurnErrorBody(lang, machine, 0, tc.err)
			want := i18n.T(lang, tc.key, i18n.Args{"machine": machine})
			if body["code"] != tc.code || body["machine_name"] != machine || body["user_message"] != want || body["delivered"] != tc.delivered {
				t.Fatalf("body = %v, want code %q, machine %q, user_message %q and delivered %v", body, tc.code, machine, want, tc.delivered)
			}
		})
	}
}
