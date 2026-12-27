package runtimeextras

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgyCompanionModeHelpersFallbackAware(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rowMode   string
		savedMode string
		wantShown string
		wantSend  string
	}{
		{"live auto-to-bypass fallback omits send mode", proto.ModeBypass, "auto", proto.ModeBypass, ""},
		{"normal auto with auto row replays auto", "auto", "auto", "auto", "auto"},
		{"normal auto survives empty row after restart", "", "auto", "auto", "auto"},
		{"normal auto survives default row after restart", proto.ModeDefault, "auto", "auto", "auto"},
		{"normal auto survives acceptEdits row after restart", "acceptEdits", "auto", "auto", "auto"},
		{"normal auto survives plan row after restart", "plan", "auto", "auto", "auto"},
		{"saved bypassPermissions always replays", "", proto.ModeBypass, proto.ModeBypass, proto.ModeBypass},
		{"saved bypassPermissions with bypass row replays", proto.ModeBypass, proto.ModeBypass, proto.ModeBypass, proto.ModeBypass},
		{"saved acceptEdits never escalated by bypass row", proto.ModeBypass, "acceptEdits", "acceptEdits", "acceptEdits"},
		{"saved plan never escalated by bypass row", proto.ModeBypass, "plan", "plan", "plan"},
		{"saved default never escalated by bypass row", proto.ModeBypass, proto.ModeDefault, proto.ModeDefault, proto.ModeDefault},
		{"unset saved mode omits send mode", proto.ModeBypass, "", proto.ModeBypass, ""},
		{"unset saved mode with empty row", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AgyShownMode(tc.rowMode, tc.savedMode); got != tc.wantShown {
				t.Errorf("AgyShownMode(%q, %q) = %q, want %q", tc.rowMode, tc.savedMode, got, tc.wantShown)
			}
			if got := AgySendMode(tc.rowMode, tc.savedMode); got != tc.wantSend {
				t.Errorf("AgySendMode(%q, %q) = %q, want %q", tc.rowMode, tc.savedMode, got, tc.wantSend)
			}
		})
	}
}

func TestStartRefused(t *testing.T) {
	for err, want := range map[error]bool{
		rpc.ErrNotSent: true, &rpc.Error{Code: "invalid_params"}: true, context.DeadlineExceeded: false, nil: false, rpc.ErrClosed: false,
		&rpc.Error{Code: proto.CodeStartOutcomeUnknown}: false, &rpc.Error{Code: "x", Data: []byte(`{"delivered":"unknown"}`)}: false,
	} {
		if got := StartRefused(err); got != want {
			t.Errorf("%v: %v", err, got)
		}
	}
}

func TestSendSeenChecksTurn(t *testing.T) {
	row := proto.Session{SourceKind: proto.SourceRuntime, Status: proto.StatusDone, Hierarchy: &proto.SessionHierarchy{RuntimeReadTurn: "current"}}
	lookup := func(id string) (proto.Session, bool) { return row, id == "chat" }
	var sent []proto.RuntimeSeen
	send := func(method string, params any) (json.RawMessage, error) {
		if method != "session.seen" {
			t.Fatal(method)
		}
		sent = append(sent, params.(proto.RuntimeSeen))
		return nil, nil
	}
	for _, receipt := range []proto.RuntimeSeen{
		{SessionID: "gone", Turn: "current"}, {SessionID: "chat", Turn: "previous"},
		{SessionID: "chat", Turn: "current"}, {SessionID: "legacy"},
	} {
		if err := SendSeen(receipt, lookup, send); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 2 || sent[0].Turn != "current" || sent[0].SessionID != "chat" || sent[1].SessionID != "legacy" || sent[1].Turn != "" {
		t.Fatalf("sent %+v", sent)
	}
}

func TestCancelMetaCloseAndSendNowParams(t *testing.T) {
	if s, r := CloseCancelMeta(false, false, false, "", ""); s != "session_close" || r != "close" {
		t.Fatalf("default close = (%q, %q)", s, r)
	}
	if s, r := CloseCancelMeta(true, false, false, "", ""); s != "session_close" || r != "force_close" {
		t.Fatalf("force close = (%q, %q)", s, r)
	}
	if s, r := CloseCancelMeta(false, true, true, "", ""); s != "session_close" || r != "idle_retire" {
		t.Fatalf("idle retire close = (%q, %q)", s, r)
	}
	if s, r := CloseCancelMeta(false, true, false, "", ""); s != "session_close" || r != "close" {
		t.Fatalf("unallowed idle retire close = (%q, %q)", s, r)
	}
	if s, r := CloseCancelMeta(false, false, false, "startup_rollback", "unattested\nsession"); s != "startup_rollback" || r != "unattested_session" {
		t.Fatalf("custom close = (%q, %q)", s, r)
	}

	legacyClose := RuntimeCloseParams("agy-1", false, false, false, nil, "", "", nil)
	if legacyClose["source"] != nil || legacyClose["reason"] != nil {
		t.Fatalf("legacy close params should omit source/reason: %v", legacyClose)
	}
	taggedClose := RuntimeCloseParams("agy-1", false, false, false, nil, "", "", nil, "startup_rollback", "unattested_session")
	if taggedClose["source"] != "startup_rollback" || taggedClose["reason"] != "unattested_session" {
		t.Fatalf("tagged close params = %v", taggedClose)
	}

	stopBg, s1, r1 := RuntimeSendNowParams("agy-1", true, "", "")
	if s1 != "send_now_stop_background" || r1 != "stop_background" || stopBg["source"] != s1 || stopBg["reason"] != r1 || stopBg["stop_background"] != true {
		t.Fatalf("stop_background send_now = %v (%q, %q)", stopBg, s1, r1)
	}
	promote, s2, r2 := RuntimeSendNowParams("agy-1", false, "", "")
	if s2 != "send_now" || r2 != "promote_queued" || promote["source"] != s2 || promote["reason"] != r2 || promote["stop_background"] != false {
		t.Fatalf("promote send_now = %v (%q, %q)", promote, s2, r2)
	}
	custom, s3, r3 := RuntimeSendNowParams("agy-1", false, "agy_resume_observe", "resume queued")
	if s3 != "agy_resume_observe" || r3 != "resume_queued" || custom["source"] != s3 || custom["reason"] != r3 {
		t.Fatalf("custom send_now = %v (%q, %q)", custom, s3, r3)
	}
}
