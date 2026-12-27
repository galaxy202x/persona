package turnresume

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type fakeDeps struct {
	cause       proto.StopCause
	alive       bool
	disabled    bool
	busy        bool
	slot        bool
	slotDone    chan struct{}
	slotFin     bool
	file        *transcript.File
	refreshErr  error
	echo        []proto.Item
	refusalCode string
	refusalErr  error
}

func (f *fakeDeps) StopCause(string) proto.StopCause { return f.cause }
func (f *fakeDeps) ProcState(string) (bool, bool, bool) {
	return f.alive, f.disabled, f.busy
}
func (f *fakeDeps) RunnerSlot(string) (<-chan struct{}, bool, bool) {
	return f.slotDone, f.slotFin, f.slot
}
func (f *fakeDeps) Transcript(string) (*transcript.File, error) { return f.file, nil }
func (f *fakeDeps) Refresh(string, *transcript.File) error      { return f.refreshErr }
func (f *fakeDeps) EchoTag(_ string, items []proto.Item) []proto.Item {
	if f.echo != nil {
		return f.echo
	}
	return items
}
func (f *fakeDeps) Refusal(code, _ string) error {
	f.refusalCode = code
	if f.refusalErr != nil {
		return f.refusalErr
	}
	return errors.New("changed:" + code)
}

func writeTranscript(t *testing.T, lines ...string) *transcript.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(p, []byte(joinLines(lines)), 0o600); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(p)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	return f
}

func joinLines(lines []string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	return out
}

func TestCurrentRefusesLiveProcessAndUserStop(t *testing.T) {
	req := &Request{ownerID: "o", after: "a", checkpoint: 1, claimToken: "t"}
	d := &fakeDeps{alive: true}
	if err := Current(context.Background(), d, "s", req); err == nil || d.refusalCode != assistantwire.CodeAnswerAgainChanged {
		t.Fatalf("live process err=%v code=%q", err, d.refusalCode)
	}
	d = &fakeDeps{cause: proto.StopUser}
	if err := Current(context.Background(), d, "s", req); err == nil {
		t.Fatal("user stop must refuse")
	}
}

func TestCurrentRefusesBusyRunner(t *testing.T) {
	req := &Request{ownerID: "o", after: "a", checkpoint: 1, claimToken: "t"}
	done := make(chan struct{})
	d := &fakeDeps{slot: true, slotFin: false, slotDone: done}
	if err := Current(context.Background(), d, "s", req); err == nil {
		t.Fatal("a live runner slot must refuse")
	}
}

func TestScopeItemsPagesAndSorts(t *testing.T) {
	// Two plain owner text lines are enough to prove paging/order plumbing is
	// exercised; boundary qualification itself is covered in transcript tests.
	f := writeTranscript(t,
		`{"type":"user","uuid":"u1","message":{"role":"user","content":"hi"}}`,
		`{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}}`)
	items, _ := ScopeItems(f)
	if len(items) == 0 {
		t.Fatal("expected items from transcript")
	}
	for i := 1; i < len(items); i++ {
		if items[i-1].Seq > items[i].Seq {
			t.Fatal("items not sorted by seq")
		}
	}
}

func TestCurrentRestartNoticeCheckpoint(t *testing.T) {
	d := &fakeDeps{file: writeTranscript(t), cause: proto.StopRestart, echo: []proto.Item{
		{ID: "owner", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "o", Text: "Check logs"},
		{ID: "abort", Seq: 2, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice},
	}}
	req := &Request{ownerID: "o", after: "abort", checkpoint: 2, claimToken: "t"}
	if err := Current(t.Context(), d, "s", req); err != nil {
		t.Fatal(err)
	}
	d.echo = append(d.echo, proto.Item{ID: "meta", Seq: 3, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice})
	if err := Current(t.Context(), d, "s", req); err != nil {
		t.Fatalf("maintenance moved the restart checkpoint: %v", err)
	}
	for _, cause := range []proto.StopCause{proto.StopUser, proto.StopExit, proto.StopUnknown, proto.StopIdle} {
		d.cause = cause
		if Current(t.Context(), d, "s", req) == nil {
			t.Fatalf("accepted %v", cause)
		}
	}
	d.cause = proto.StopRestart
	req.checkpoint--
	if Current(t.Context(), d, "s", req) == nil {
		t.Fatal("accepted a moved checkpoint")
	}
}

func TestTurnResumeNilTranscriptAndFinishedNilDoneSlot(t *testing.T) {
	if items, more := ScopeItems(nil); items != nil || more {
		t.Fatalf("ScopeItems(nil) = (%v, %v), want (nil, false)", items, more)
	}

	req := &Request{ownerID: "o", after: "abort", checkpoint: 2, claimToken: "t"}
	// Nil transcript returned with nil error must refuse cleanly rather than panic.
	dNilFile := &fakeDeps{cause: proto.StopRestart, file: nil}
	if err := Current(context.Background(), dNilFile, "s", req); err == nil || dNilFile.refusalCode != assistantwire.CodeAnswerAgainChanged {
		t.Fatalf("Current with nil file = (%v, %q), want refusal", err, dNilFile.refusalCode)
	}
	if err := AnswerAgainCurrent(context.Background(), dNilFile, "s", "a1"); err == nil || dNilFile.refusalCode != assistantwire.CodeAnswerAgainChanged {
		t.Fatalf("AnswerAgainCurrent with nil file = (%v, %q), want refusal", err, dNilFile.refusalCode)
	}

	// A finished RunnerSlot with nil done channel must not stall for 2s or refuse.
	dFinNilDone := &fakeDeps{
		file:    writeTranscript(t),
		cause:   proto.StopRestart,
		slot:    true,
		slotFin: true,
		echo: []proto.Item{
			{ID: "owner", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "o", Text: "Check logs"},
			{ID: "abort", Seq: 2, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice},
		},
	}
	start := time.Now()
	if err := Current(context.Background(), dFinNilDone, "s", req); err != nil {
		t.Fatalf("finished slot with nil done channel failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("finished slot with nil done channel stalled for %v", elapsed)
	}
}

func TestTurnResumeNilGuardsAndOwnerHashClone(t *testing.T) {
	var nilReq *Request
	if nilReq.OwnerID() != "" || nilReq.After() != "" || nilReq.Checkpoint() != 0 || nilReq.OwnerHash() != nil || nilReq.ClaimToken() != "" {
		t.Fatal("nil Request accessors must return zero values")
	}
	orig := []byte{1, 2, 3, 4}
	req := &Request{ownerID: "o", after: "a", checkpoint: 1, claimToken: "t", ownerHash: append([]byte(nil), orig...)}
	gotHash := req.OwnerHash()
	gotHash[0] = 99
	if !bytes.Equal(req.OwnerHash(), orig) {
		t.Fatalf("OwnerHash() exposed internal slice: got %v, want %v", req.OwnerHash(), orig)
	}

	if From(nil) != nil || AnswerAgainFrom(nil) != "" {
		t.Fatal("nil ctx lookup must return zero value")
	}
	if From(With(nil, req)) != req {
		t.Fatal("With(nil, req) must attach request")
	}
	if AnswerAgainFrom(WithAnswerAgain(nil, "a1")) != "a1" {
		t.Fatal("WithAnswerAgain(nil, a1) must attach after")
	}
	var dis, org bool
	ArmFlags(nil, &dis, &org)
	if dis || org {
		t.Fatal("ArmFlags(nil) must leave flags untouched")
	}
	if BeforeWriteHook(nil, nil, "s") != nil {
		t.Fatal("BeforeWriteHook(nil) must return nil")
	}
	if reason, deny := PreToolDeny(nil, "s"); reason != "" || deny {
		t.Fatalf("PreToolDeny(nil) = (%q, %v), want empty/false", reason, deny)
	}
	if err := Current(nil, nil, "s", req); err == nil {
		t.Fatal("Current(nil deps) must return error")
	}
	if err := AnswerAgainCurrent(nil, nil, "s", "a1"); err == nil {
		t.Fatal("AnswerAgainCurrent(nil deps) must return error")
	}
	if err := SendGate(nil, nil, "s"); err != nil {
		t.Fatalf("SendGate(nil ctx, nil deps) with no resume/after = %v, want nil", err)
	}
	if _, err := HandleSendRPC(nil, nil, assistantwire.DeviceAssistantResumeTurn, json.RawMessage(`{"owner_client_msg_id":"o","answer_again_after":"a","checkpoint_seq":1,"claim_token":"t"}`), "s", ""); err == nil {
		t.Fatal("HandleSendRPC(nil deps) must return error")
	}
}
