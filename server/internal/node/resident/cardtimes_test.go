package resident

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// When the hub answers a waiting card but the reply cannot be written to the runtime (its connection broke before it
// received the outcome), CardTimes keeps the creation time so the runtime's next ask reaches the hub as the same card
// and gets the recorded answer. Once a reply is written, the time is forgotten.
func TestCardTimesKeepsTimeWhenAnswerReplyFails(t *testing.T) {
	dir := t.TempDir()
	times := NewCardTimes(dir)
	var auth hooks.Authorizer

	hubEnd, linkEnd := net.Pipe()
	hub, link := rpc.New("h", hubEnd), rpc.New("l", linkEnd)
	var mu sync.Mutex
	var seen []time.Time
	asked := make(chan struct{}, 2)
	answer := make(chan proto.Resolution, 2)
	hub.OnRequest = func(ctx context.Context, _ string, params json.RawMessage) (any, error) {
		var p struct {
			Interaction proto.Interaction `json:"interaction"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		seen = append(seen, p.Interaction.CreatedAt)
		mu.Unlock()
		asked <- struct{}{}
		select {
		case res := <-answer:
			return res, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	var served sync.WaitGroup
	served.Go(func() { _ = hub.Serve(context.Background(), hubEnd) })
	served.Go(func() { _ = link.Serve(context.Background(), linkEnd) })
	t.Cleanup(func() {
		_ = hubEnd.Close()
		_ = linkEnd.Close()
		served.Wait()
	})

	startRuntime := func(times *CardTimes, at time.Time) (runtimeEnd net.Conn, returned, replied chan struct{}, stop func()) {
		runtimeEnd, nodeEnd := net.Pipe()
		node := rpc.New("n", nodeEnd)
		node.TrackReplies = true
		returned, replied = make(chan struct{}, 1), make(chan struct{}, 1)
		node.OnRequest = func(ctx context.Context, _ string, params json.RawMessage) (any, error) {
			var ix proto.Interaction
			if err := json.Unmarshal(params, &ix); err != nil {
				return nil, err
			}
			ix.Resumable, ix.ExpiresAt = true, time.Now().Add(time.Hour)
			ctx, done := times.Ask(ctx, link, "example", &ix, at, node.Done())
			res, _, err := auth.Authorize(ctx, link, ix, "")
			done()
			rpc.AfterReply(ctx, func() { replied <- struct{}{} })
			returned <- struct{}{}
			return res, err
		}
		var wg sync.WaitGroup
		wg.Go(func() { _ = node.Serve(context.Background(), nodeEnd) })
		return runtimeEnd, returned, replied, func() { _ = runtimeEnd.Close(); _ = nodeEnd.Close(); wg.Wait() }
	}

	reqLine := []byte(`{"id":"r1","method":"interaction.create","params":{"id":"ix-1","session_id":"s1","kind":"permission","tool_name":"shell","tool_input":{"command":"make"}}}` + "\n")
	t1 := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Millisecond)
	rt1, returned1, replied1, stop1 := startRuntime(times, t1)

	// Write the request without reading any reply so the node's reply write blocks on net.Pipe.
	if _, err := rt1.Write(reqLine); err != nil {
		stop1()
		t.Fatalf("write request: %v", err)
	}
	<-asked
	answer <- proto.Resolution{Allow: proto.Bool(true)}
	<-returned1
	// Close the runtime end while the node is writing the reply; the write fails before the runtime reads the outcome.
	_ = rt1.Close()
	<-replied1
	stop1()

	// The time must still be remembered in memory and on disk (for a restarted node too).
	reloaded := NewCardTimes(dir)
	var probe proto.Interaction
	probe.ID, probe.SessionID, probe.Kind, probe.ToolName, probe.ToolInput, probe.Resumable =
		"ix-1", "s1", proto.IxPermission, "shell", json.RawMessage(`{"command":"make"}`), true
	_, _ = reloaded.Ask(context.Background(), link, "example", &probe, t1.Add(time.Minute), nil)
	if !probe.CreatedAt.Equal(t1) {
		t.Fatalf("reloaded time after failed reply write = %s, want %s", probe.CreatedAt, t1)
	}

	// On reconnect, the runtime asks again and reads the reply; the hub sees the original time, and then the node forgets it.
	rt2, _, replied2, stop2 := startRuntime(reloaded, t1.Add(2*time.Minute))
	defer stop2()
	rtPeer := rpc.New("rt", rt2)
	var rtWG sync.WaitGroup
	rtWG.Go(func() { _ = rtPeer.Serve(context.Background(), rt2) })
	defer func() { _ = rt2.Close(); rtWG.Wait() }()

	answer <- proto.Resolution{Allow: proto.Bool(true)}
	var got proto.Resolution
	if err := rtPeer.Call(context.Background(), "interaction.create", map[string]any{
		"id": "ix-1", "session_id": "s1", "kind": proto.IxPermission, "tool_name": "shell", "tool_input": map[string]any{"command": "make"},
	}, &got); err != nil || got.Allow == nil || !*got.Allow {
		t.Fatalf("second ask got %+v, %v", got, err)
	}
	<-replied2

	mu.Lock()
	timesSeen := append([]time.Time(nil), seen...)
	mu.Unlock()
	if len(timesSeen) != 2 || !timesSeen[0].Equal(t1) || !timesSeen[1].Equal(t1) {
		t.Fatalf("hub saw creation times %v, want [%s %s]", timesSeen, t1, t1)
	}
	var kept map[string]time.Time
	raw, err := os.ReadFile(filepath.Join(dir, "run", "runtime-cards.json"))
	if err != nil || json.Unmarshal(raw, &kept) != nil || len(kept) != 0 {
		t.Fatalf("kept after delivered answer = %q (%v), want empty map", raw, err)
	}
}

func TestCardTimesDamagedFileStartsClean(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run", "runtime-cards.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not valid json"), 0o600); err != nil {
		t.Fatal(err)
	}

	t1 := time.Unix(1_700_000_000, 0).UTC()
	times := newCardTimes(dir, func() time.Time { return t1 })
	ix := proto.Interaction{ID: "ix-1", SessionID: "s1", Kind: proto.IxPermission, Summary: "make", Resumable: true, ExpiresAt: time.Now().Add(time.Hour)}
	ctx, done := times.Ask(context.Background(), nil, "example", &ix, t1, nil)
	if !ix.CreatedAt.Equal(t1) {
		t.Fatalf("CreatedAt = %s, want %s", ix.CreatedAt, t1)
	}
	// Trigger Up (remember) without ending the card: drop the hub link while the ask waits.
	hubEnd, linkEnd := net.Pipe()
	hub, link := rpc.New("h", hubEnd), rpc.New("l", linkEnd)
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		_ = hubEnd.Close()
		return nil, context.Canceled
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = hub.Serve(context.Background(), hubEnd) })
	wg.Go(func() { _ = link.Serve(context.Background(), linkEnd) })
	_, _, _ = (&hooks.Authorizer{}).Authorize(ctx, link, ix, "")
	done()
	_ = hubEnd.Close()
	_ = linkEnd.Close()
	wg.Wait()

	reloaded := newCardTimes(dir, func() time.Time { return t1.Add(time.Minute) })
	again := ix
	_, _ = reloaded.Ask(context.Background(), nil, "example", &again, t1.Add(time.Minute), nil)
	if !again.CreatedAt.Equal(t1) {
		t.Fatalf("reloaded CreatedAt = %s, want %s", again.CreatedAt, t1)
	}
}

func TestCardTimesBoundAndExpiry(t *testing.T) {
	dir := t.TempDir()
	clock := time.Unix(1_700_000_000, 0).UTC()
	times := newCardTimes(dir, func() time.Time { return clock })

	const extra = 25
	total := occurrenceMax + extra
	for i := range total {
		at := clock.Add(time.Duration(i) * time.Second)
		ix := proto.Interaction{ID: fmt.Sprintf("ix-%d", i), SessionID: "s1", Kind: proto.IxPermission, Summary: "make", Resumable: true}
		times.first.remember(cardKey("example", ix), at)
	}

	var kept map[string]time.Time
	raw, err := os.ReadFile(filepath.Join(dir, "run", "runtime-cards.json"))
	if err != nil || json.Unmarshal(raw, &kept) != nil {
		t.Fatalf("read persisted times: %v", err)
	}
	if len(kept) != occurrenceMax {
		t.Fatalf("persisted entries = %d, want %d", len(kept), occurrenceMax)
	}
	for i := range extra {
		ix := proto.Interaction{ID: fmt.Sprintf("ix-%d", i), SessionID: "s1", Kind: proto.IxPermission, Summary: "make", Resumable: true}
		if _, ok := times.first.recall(cardKey("example", ix)); ok {
			t.Fatalf("evicted oldest entry %d was still recalled", i)
		}
	}
	newest := proto.Interaction{ID: fmt.Sprintf("ix-%d", total-1), SessionID: "s1", Kind: proto.IxPermission, Summary: "make", Resumable: true}
	newestAt := clock.Add(time.Duration(total-1) * time.Second)
	if got, ok := times.first.recall(cardKey("example", newest)); !ok || !got.Equal(newestAt) {
		t.Fatalf("newest entry recall = (%s, %v), want (%s, true)", got, ok, newestAt)
	}

	// Just before cardTimeKeep, still recalled; at cardTimeKeep, expired and compacted out.
	clock = newestAt.Add(cardTimeKeep - time.Second)
	if _, ok := times.first.recall(cardKey("example", newest)); !ok {
		t.Fatal("entry expired before retention window")
	}
	clock = newestAt.Add(cardTimeKeep)
	if _, ok := times.first.recall(cardKey("example", newest)); ok {
		t.Fatal("entry recalled at retention boundary")
	}
	reloaded := newCardTimes(dir, func() time.Time { return clock })
	if _, ok := reloaded.first.recall(cardKey("example", newest)); ok {
		t.Fatal("expired entry survived reload")
	}
}

func TestCardTimesIgnoresNonResumableCard(t *testing.T) {
	dir := t.TempDir()
	times := NewCardTimes(dir)
	t1 := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Millisecond)
	t2 := t1.Add(time.Minute)

	hubEnd, linkEnd := net.Pipe()
	hub, link := rpc.New("h", hubEnd), rpc.New("l", linkEnd)
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		return proto.Resolution{Allow: proto.Bool(true)}, nil
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = hub.Serve(context.Background(), hubEnd) })
	wg.Go(func() { _ = link.Serve(context.Background(), linkEnd) })
	defer func() { _ = hubEnd.Close(); _ = linkEnd.Close(); wg.Wait() }()

	ix := proto.Interaction{ID: "ix-ephemeral", SessionID: "s1", Kind: proto.IxPermission, Summary: "make", Resumable: false, ExpiresAt: time.Now().Add(time.Hour)}
	ctx, done := times.Ask(context.Background(), link, "example", &ix, t1, nil)
	if !ix.CreatedAt.Equal(t1) {
		t.Fatalf("first CreatedAt = %s, want %s", ix.CreatedAt, t1)
	}
	if _, ok, err := (&hooks.Authorizer{}).Authorize(ctx, link, ix, ""); err != nil || !ok {
		t.Fatalf("Authorize = (%v, %v), want (true, nil)", ok, err)
	}
	done()
	if _, err := os.Stat(filepath.Join(dir, "run", "runtime-cards.json")); !os.IsNotExist(err) {
		t.Fatalf("non-resumable card wrote hint file: %v", err)
	}

	ix2 := ix
	_, done2 := times.Ask(context.Background(), link, "example", &ix2, t2, nil)
	done2()
	if !ix2.CreatedAt.Equal(t2) {
		t.Fatalf("second CreatedAt = %s, want %s", ix2.CreatedAt, t2)
	}
}

func TestCardKeyDistinguishesContentAndNullToolInput(t *testing.T) {
	base := proto.Interaction{ID: "ix-1", SessionID: "s1", Kind: proto.IxPermission, ToolName: "shell", ToolInput: json.RawMessage(`null`), Summary: "make"}
	otherSummary := base
	otherSummary.Summary = "make deploy"
	if cardKey("example", base) == cardKey("example", otherSummary) {
		t.Fatal("null tool_input ignored summary")
	}
	withInput := base
	withInput.ToolInput = json.RawMessage(`{"command":"make"}`)
	otherInput := base
	otherInput.ToolInput = json.RawMessage(`{"command":"make deploy"}`)
	if cardKey("example", withInput) == cardKey("example", otherInput) {
		t.Fatal("different tool_input collided")
	}
}

func TestCardKeyWithoutFieldsMatchesPre41683Constant(t *testing.T) {
	// Pre-#41683 sha256 of %q over the 9-part slice without input fields:
	// ["example" "s1" "ix-1" "permission" "shell" "{\"command\":\"make\"}" "" "null" "null"].
	const wantPre41683 = "ad7e25fbf0b675dbafb7eeb97ab2e2442b902b235137120bbe5bcf45e6f10a2e"

	base := proto.Interaction{
		ID:        "ix-1",
		SessionID: "s1",
		Kind:      proto.IxPermission,
		ToolName:  "shell",
		ToolInput: json.RawMessage(`{"command":"make"}`),
	}
	if got := cardKey("example", base); got != wantPre41683 {
		t.Fatalf("cardKey without fields = %s, want pre-#41683 constant %s", got, wantPre41683)
	}
	empty := base
	empty.Fields = []proto.Field{}
	if got := cardKey("example", empty); got != wantPre41683 {
		t.Fatalf("cardKey with empty fields = %s, want pre-#41683 constant %s", got, wantPre41683)
	}
}

func TestCardKeyDistinguishesFieldSchema(t *testing.T) {
	base := proto.Interaction{ID: "ix-1", SessionID: "s1", Kind: proto.IxPermission, ToolName: "shell", ToolInput: json.RawMessage(`{"command":"make"}`)}
	emptySlice := base
	emptySlice.Fields = []proto.Field{}
	if cardKey("example", base) != cardKey("example", emptySlice) {
		t.Fatal("nil and empty Fields produced different keys")
	}

	token := proto.Field{Key: "token", Label: "API token", Placeholder: "sk-...", Secret: true, Optional: false}
	withField := base
	withField.Fields = []proto.Field{token}
	if cardKey("example", base) == cardKey("example", withField) {
		t.Fatal("card with field collided with card without fields")
	}

	for _, tc := range []struct {
		name   string
		fields []proto.Field
	}{
		{"key", []proto.Field{{Key: "passphrase", Label: token.Label, Placeholder: token.Placeholder, Secret: token.Secret, Optional: token.Optional}}},
		{"label", []proto.Field{{Key: token.Key, Label: "Deploy token", Placeholder: token.Placeholder, Secret: token.Secret, Optional: token.Optional}}},
		{"placeholder", []proto.Field{{Key: token.Key, Label: token.Label, Placeholder: "other", Secret: token.Secret, Optional: token.Optional}}},
		{"secret", []proto.Field{{Key: token.Key, Label: token.Label, Placeholder: token.Placeholder, Secret: false, Optional: token.Optional}}},
		{"optional", []proto.Field{{Key: token.Key, Label: token.Label, Placeholder: token.Placeholder, Secret: token.Secret, Optional: true}}},
		{"extra field", []proto.Field{token, {Key: "note", Label: "Note", Optional: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := base
			other.Fields = tc.fields
			if cardKey("example", withField) == cardKey("example", other) {
				t.Fatalf("fields differing only in %s collided", tc.name)
			}
		})
	}
}

func TestCardTimesLocalExitForgetsAndKeepsOnReplyWriteFailure(t *testing.T) {
	dir := t.TempDir()
	times := NewCardTimes(dir)
	t1 := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Millisecond)

	// First attempt is cut off at the hub, leaving t1 persisted on disk.
	ix := proto.Interaction{ID: "ix-local", SessionID: "s1", Kind: proto.IxPermission, ToolName: "shell", ToolInput: json.RawMessage(`{"command":"make"}`), Resumable: true, ExpiresAt: time.Now().Add(time.Hour)}
	hubEnd, linkEnd := net.Pipe()
	hub, link := rpc.New("h", hubEnd), rpc.New("l", linkEnd)
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		_ = hubEnd.Close()
		return nil, context.Canceled
	}
	var hubWG sync.WaitGroup
	hubWG.Go(func() { _ = hub.Serve(context.Background(), hubEnd) })
	hubWG.Go(func() { _ = link.Serve(context.Background(), linkEnd) })
	ctx, done := times.Ask(context.Background(), link, "example", &ix, t1, nil)
	_, _, _ = (&hooks.Authorizer{}).Authorize(ctx, link, ix, "")
	done()
	_ = hubEnd.Close()
	_ = linkEnd.Close()
	hubWG.Wait()

	// Bring a live hub link up to observe interaction.cancel notices.
	type cancelNotice struct {
		ID        string    `json:"id"`
		CreatedAt time.Time `json:"created_at"`
	}
	hub2End, link2End := net.Pipe()
	hub2, link2 := rpc.New("h2", hub2End), rpc.New("l2", link2End)
	var cancelMu sync.Mutex
	var cancels []cancelNotice
	hub2.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	hub2.OnEvent = func(event string, params json.RawMessage) {
		if event != "interaction.cancel" {
			return
		}
		var n cancelNotice
		if json.Unmarshal(params, &n) == nil {
			cancelMu.Lock()
			cancels = append(cancels, n)
			cancelMu.Unlock()
		}
	}
	var hub2WG sync.WaitGroup
	hub2WG.Go(func() { _ = hub2.Serve(context.Background(), hub2End) })
	hub2WG.Go(func() { _ = link2.Serve(context.Background(), link2End) })
	defer func() { _ = hub2End.Close(); _ = link2End.Close(); hub2WG.Wait() }()

	startLocalRuntime := func(times *CardTimes, peer *rpc.Peer, at time.Time) (runtimeEnd net.Conn, returned, replied chan struct{}, stop func()) {
		runtimeEnd, nodeEnd := net.Pipe()
		node := rpc.New("n", nodeEnd)
		node.TrackReplies = true
		returned, replied = make(chan struct{}, 1), make(chan struct{}, 1)
		node.OnRequest = func(ctx context.Context, _ string, params json.RawMessage) (any, error) {
			var req proto.Interaction
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
			req.Resumable, req.ExpiresAt = true, time.Now().Add(time.Hour)
			_, finish := times.Ask(ctx, peer, "example", &req, at, node.Done())
			// Settle locally without calling hooks.Authorize.
			finish()
			finish() // idempotent
			rpc.AfterReply(ctx, func() { replied <- struct{}{} })
			returned <- struct{}{}
			return proto.Resolution{Allow: proto.Bool(true)}, nil
		}
		var wg sync.WaitGroup
		wg.Go(func() { _ = node.Serve(context.Background(), nodeEnd) })
		return runtimeEnd, returned, replied, func() { _ = runtimeEnd.Close(); _ = nodeEnd.Close(); wg.Wait() }
	}

	reqLine := []byte(`{"id":"r1","method":"interaction.create","params":{"id":"ix-local","session_id":"s1","kind":"permission","tool_name":"shell","tool_input":{"command":"make"}}}` + "\n")

	// When the local outcome's reply write fails, t1 stays remembered and no cancel is sent yet.
	rt1, returned1, replied1, stop1 := startLocalRuntime(times, link2, t1.Add(time.Minute))
	if _, err := rt1.Write(reqLine); err != nil {
		stop1()
		t.Fatalf("write request: %v", err)
	}
	<-returned1
	_ = rt1.Close()
	<-replied1
	stop1()
	_ = link2.Call(context.Background(), "ping", nil, nil)
	cancelMu.Lock()
	gotBefore := len(cancels)
	cancelMu.Unlock()
	if gotBefore != 0 {
		t.Fatalf("sent %d interaction.cancel notices after failed local reply write, want 0", gotBefore)
	}

	reloaded := NewCardTimes(dir)
	probe := ix
	_, _ = reloaded.Ask(context.Background(), link2, "example", &probe, t1.Add(2*time.Minute), nil)
	if !probe.CreatedAt.Equal(t1) {
		t.Fatalf("reloaded time after failed local reply write = %s, want %s", probe.CreatedAt, t1)
	}

	// Once the local outcome reaches the runtime, the waiting hub card is withdrawn with (id, t1) and t1 is forgotten.
	rt2, _, replied2, stop2 := startLocalRuntime(reloaded, link2, t1.Add(3*time.Minute))
	defer stop2()
	rtPeer := rpc.New("rt", rt2)
	var rtWG sync.WaitGroup
	rtWG.Go(func() { _ = rtPeer.Serve(context.Background(), rt2) })
	defer func() { _ = rt2.Close(); rtWG.Wait() }()

	var got proto.Resolution
	if err := rtPeer.Call(context.Background(), "interaction.create", map[string]any{
		"id": "ix-local", "session_id": "s1", "kind": proto.IxPermission, "tool_name": "shell", "tool_input": map[string]any{"command": "make"},
	}, &got); err != nil || got.Allow == nil || !*got.Allow {
		t.Fatalf("local ask got %+v, %v", got, err)
	}
	<-replied2
	_ = link2.Call(context.Background(), "ping", nil, nil)

	cancelMu.Lock()
	gotCancels := append([]cancelNotice(nil), cancels...)
	cancelMu.Unlock()
	if len(gotCancels) != 1 || gotCancels[0].ID != "ix-local" || !gotCancels[0].CreatedAt.Equal(t1) {
		t.Fatalf("interaction.cancel notices = %+v, want [{ID:ix-local CreatedAt:%s}]", gotCancels, t1)
	}

	var kept map[string]time.Time
	raw, err := os.ReadFile(filepath.Join(dir, "run", "runtime-cards.json"))
	if err != nil || json.Unmarshal(raw, &kept) != nil || len(kept) != 0 {
		t.Fatalf("kept after delivered local outcome = %q (%v), want empty map", raw, err)
	}
	tNext := t1.Add(4 * time.Minute)
	fresh := ix
	_, doneFresh := reloaded.Ask(context.Background(), link2, "example", &fresh, tNext, nil)
	doneFresh()
	if !fresh.CreatedAt.Equal(tNext) {
		t.Fatalf("next ask CreatedAt = %s, want %s", fresh.CreatedAt, tNext)
	}
}

func TestCardTimesLocalSettlementWhileHubAwayFlushesAfterRestart(t *testing.T) {
	dir := t.TempDir()
	t1 := time.Unix(1_700_000_000, 123_000_000).UTC()
	clock := t1
	times := newCardTimes(dir, func() time.Time { return clock })

	ix := proto.Interaction{
		ID:        "ix-away",
		SessionID: "s1",
		Kind:      proto.IxPermission,
		ToolName:  "shell",
		ToolInput: json.RawMessage(`{"command":"make"}`),
		Resumable: true,
		ExpiresAt: time.Now().Add(time.Hour),
	}

	// 1. First ask reaches hub and is cut off.
	hub1End, link1End := net.Pipe()
	hub1, link1 := rpc.New("h1", hub1End), rpc.New("l1", link1End)
	hub1.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		_ = hub1End.Close()
		return nil, context.Canceled
	}
	var wg1 sync.WaitGroup
	wg1.Go(func() { _ = hub1.Serve(context.Background(), hub1End) })
	wg1.Go(func() { _ = link1.Serve(context.Background(), link1End) })
	ctx, done := times.Ask(context.Background(), link1, "example", &ix, t1, nil)
	_, _, _ = (&hooks.Authorizer{}).Authorize(ctx, link1, ix, "")
	done()
	_ = hub1End.Close()
	_ = link1End.Close()
	wg1.Wait()

	var kept map[string]time.Time
	rawCards, err := os.ReadFile(filepath.Join(dir, "run", "runtime-cards.json"))
	if err != nil || json.Unmarshal(rawCards, &kept) != nil || len(kept) != 1 {
		t.Fatalf("after cut-off ask, runtime-cards.json = %q (%v), want 1 kept card", rawCards, err)
	}

	// 2. Retry settles locally while the hub is away (peer == nil) and also when a hub peer fails mid-write.
	clock = t1.Add(time.Minute)
	retry := ix
	_, finish := times.Ask(context.Background(), nil, "example", &retry, clock, nil)
	finish()

	kept = nil
	rawCards, err = os.ReadFile(filepath.Join(dir, "run", "runtime-cards.json"))
	if err != nil || json.Unmarshal(rawCards, &kept) != nil || len(kept) != 0 {
		t.Fatalf("runtime-cards.json = %q (%v), want empty map", rawCards, err)
	}
	var pending map[string]time.Time
	rawCancels, err := os.ReadFile(filepath.Join(dir, "run", "runtime-card-cancels.json"))
	if err != nil || json.Unmarshal(rawCancels, &pending) != nil || len(pending) != 1 {
		t.Fatalf("runtime-card-cancels.json = %q (%v), want 1 pending cancel", rawCancels, err)
	}

	// Also verify a second card settled locally against an already-closed hub peer queues its cancel durably.
	t2 := t1.Add(30 * time.Second)
	ix2 := proto.Interaction{
		ID:        "ix-closed-peer",
		SessionID: "s1",
		Kind:      proto.IxPermission,
		ToolName:  "shell",
		ToolInput: json.RawMessage(`{"command":"make deploy"}`),
		Resumable: true,
	}
	times.first.remember(cardKey("example", ix2), t2)
	closedA, closedB := net.Pipe()
	closedPeer := rpc.New("closed", closedB)
	closedPeer.Close(rpc.ErrClosed)
	_ = closedA.Close()
	_ = closedB.Close()
	retry2 := ix2
	_, finish2 := times.Ask(context.Background(), closedPeer, "example", &retry2, clock, nil)
	finish2()

	// 3. Node restarts over the same dataDir; a Flush on a closed peer preserves both entries.
	clock = t1.Add(2 * time.Minute)
	reloaded := newCardTimes(dir, func() time.Time { return clock })
	reloaded.Flush(closedPeer)
	pending = nil
	rawCancels, err = os.ReadFile(filepath.Join(dir, "run", "runtime-card-cancels.json"))
	if err != nil || json.Unmarshal(rawCancels, &pending) != nil || len(pending) != 2 {
		t.Fatalf("after failed flush, runtime-card-cancels.json = %q (%v), want 2 pending cancels", rawCancels, err)
	}

	// 4. Returning hub connects; SetPeer + Flush delivers both interaction.cancel notices in creation order and clears disk.
	type cancelNotice struct {
		ID        string    `json:"id"`
		CreatedAt time.Time `json:"created_at"`
	}
	hub2End, link2End := net.Pipe()
	hub2, link2 := rpc.New("h2", hub2End), rpc.New("l2", link2End)
	var mu sync.Mutex
	var got []cancelNotice
	hub2.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	hub2.OnEvent = func(event string, params json.RawMessage) {
		if event != "interaction.cancel" {
			return
		}
		var n cancelNotice
		if json.Unmarshal(params, &n) == nil {
			mu.Lock()
			got = append(got, n)
			mu.Unlock()
		}
	}
	var wg2 sync.WaitGroup
	wg2.Go(func() { _ = hub2.Serve(context.Background(), hub2End) })
	wg2.Go(func() { _ = link2.Serve(context.Background(), link2End) })
	defer func() { _ = hub2End.Close(); _ = link2End.Close(); wg2.Wait() }()

	reloaded.SetPeer(link2)
	reloaded.Flush(link2)
	_ = link2.Call(context.Background(), "ping", nil, nil)

	mu.Lock()
	notices := append([]cancelNotice(nil), got...)
	mu.Unlock()
	if len(notices) != 2 ||
		notices[0].ID != "ix-away" || !notices[0].CreatedAt.Equal(t1) ||
		notices[1].ID != "ix-closed-peer" || !notices[1].CreatedAt.Equal(t2) {
		t.Fatalf("flushed notices = %+v, want [{ID:ix-away CreatedAt:%s} {ID:ix-closed-peer CreatedAt:%s}]", notices, t1, t2)
	}
	pending = nil
	rawCancels, err = os.ReadFile(filepath.Join(dir, "run", "runtime-card-cancels.json"))
	if err != nil || json.Unmarshal(rawCancels, &pending) != nil || len(pending) != 0 {
		t.Fatalf("after flush, runtime-card-cancels.json = %q (%v), want empty map", rawCancels, err)
	}
}

func TestCardTimesFirstAskLocalSettlementSendsNoCancel(t *testing.T) {
	dir := t.TempDir()
	times := NewCardTimes(dir)

	hubEnd, linkEnd := net.Pipe()
	hub, link := rpc.New("h", hubEnd), rpc.New("l", linkEnd)
	var mu sync.Mutex
	cancels := 0
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	hub.OnEvent = func(event string, _ json.RawMessage) {
		if event == "interaction.cancel" {
			mu.Lock()
			cancels++
			mu.Unlock()
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = hub.Serve(context.Background(), hubEnd) })
	wg.Go(func() { _ = link.Serve(context.Background(), linkEnd) })
	defer func() { _ = hubEnd.Close(); _ = linkEnd.Close(); wg.Wait() }()

	ix := proto.Interaction{
		ID:        "ix-first-local",
		SessionID: "s1",
		Kind:      proto.IxPermission,
		ToolName:  "shell",
		ToolInput: json.RawMessage(`{"command":"make"}`),
		Resumable: true,
	}
	_, finish := times.Ask(context.Background(), link, "example", &ix, time.Now().UTC(), nil)
	finish()
	_ = link.Call(context.Background(), "ping", nil, nil)

	mu.Lock()
	got := cancels
	mu.Unlock()
	if got != 0 {
		t.Fatalf("first-ask local settlement sent %d interaction.cancel notices, want 0", got)
	}
	for _, name := range []string{"runtime-cards.json", "runtime-card-cancels.json"} {
		if _, err := os.Stat(filepath.Join(dir, "run", name)); !os.IsNotExist(err) {
			t.Fatalf("first-ask local settlement created %s: %v", name, err)
		}
	}
}

func TestCardTimesDamagedCancelsFileAndExpiry(t *testing.T) {
	dir := t.TempDir()
	cancelPath := filepath.Join(dir, "run", "runtime-card-cancels.json")
	if err := os.MkdirAll(filepath.Dir(cancelPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cancelPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}

	t1 := time.Unix(1_700_000_000, 0).UTC()
	clock := t1
	times := newCardTimes(dir, func() time.Time { return clock })

	// Queue an entry while hub is away, then advance past cardTimeKeep: Flush drops it without sending.
	times.withdraw(nil, "ix-old", t1)
	clock = t1.Add(cardTimeKeep)

	hubEnd, linkEnd := net.Pipe()
	hub, link := rpc.New("h", hubEnd), rpc.New("l", linkEnd)
	var mu sync.Mutex
	cancels := 0
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	hub.OnEvent = func(event string, _ json.RawMessage) {
		if event == "interaction.cancel" {
			mu.Lock()
			cancels++
			mu.Unlock()
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = hub.Serve(context.Background(), hubEnd) })
	wg.Go(func() { _ = link.Serve(context.Background(), linkEnd) })
	defer func() { _ = hubEnd.Close(); _ = linkEnd.Close(); wg.Wait() }()

	times.Flush(link)
	_ = link.Call(context.Background(), "ping", nil, nil)

	mu.Lock()
	got := cancels
	mu.Unlock()
	if got != 0 {
		t.Fatalf("expired pending cancel sent %d notices, want 0", got)
	}
	var kept map[string]time.Time
	raw, err := os.ReadFile(cancelPath)
	if err != nil || json.Unmarshal(raw, &kept) != nil || len(kept) != 0 {
		t.Fatalf("after expiry compaction, runtime-card-cancels.json = %q (%v), want empty map", raw, err)
	}
}

// A request can need two cards (hooks.SecondCard). When the second waits and a retry through the next node settles
// without asking for it again, that card is withdrawn, under the id the hub has for it, and no other is.
func TestCardTimesWithdrawsTheSecondCard(t *testing.T) {
	t1 := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	first := proto.Interaction{ID: "ix-two", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"make"}`), Resumable: true, ExpiresAt: time.Now().Add(time.Hour)}
	secondID := hooks.SecondCard(first).ID
	for _, tc := range []struct {
		name string
		asks []string // the cards the runtime's retry asks the hub for
		want []string
	}{
		{"settled with no card", nil, []string{secondID}},
		{"only the first asked again", []string{"ix-two"}, []string{secondID}},
		{"both asked again", []string{"ix-two", secondID}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			hubEnd, linkEnd := net.Pipe()
			hub, link := rpc.New("h", hubEnd), rpc.New("l", linkEnd)
			var mu sync.Mutex
			var cancels []string
			hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
				return proto.Resolution{Allow: proto.Bool(true)}, nil
			}
			hub.OnEvent = func(_ string, params json.RawMessage) {
				var ix proto.Interaction
				_ = json.Unmarshal(params, &ix)
				mu.Lock()
				defer mu.Unlock()
				if ix.ID == secondID && !ix.CreatedAt.Equal(t1) {
					t.Errorf("the second card was withdrawn as of %s, want %s", ix.CreatedAt, t1)
				}
				cancels = append(cancels, ix.ID)
			}
			var served sync.WaitGroup
			served.Go(func() { _ = hub.Serve(context.Background(), hubEnd) })
			served.Go(func() { _ = link.Serve(context.Background(), linkEnd) })
			defer func() { _ = hubEnd.Close(); _ = linkEnd.Close(); served.Wait() }()

			request := func(times *CardTimes, at time.Time, cutOff bool, ids ...string) {
				ix := first
				ctx, done := times.Ask(context.Background(), link, "example", &ix, at, nil)
				defer done()
				if !ix.CreatedAt.Equal(t1) {
					t.Errorf("asked as of %s, want %s", ix.CreatedAt, t1)
				}
				for i, id := range ids {
					card := ix
					card.ID = id
					peer := link
					if cutOff && i == len(ids)-1 { // it went up, and then its hub went away
						peer = rpc.New("gone", nil)
						peer.Close(rpc.ErrClosed)
					}
					if _, _, err := (&hooks.Authorizer{}).Authorize(ctx, peer, card, ""); (err != nil) != (peer != link) {
						t.Errorf("ask %s: %v", id, err)
					}
				}
			}
			request(NewCardTimes(dir), t1, true, "ix-two", secondID)
			request(NewCardTimes(dir), t1.Add(time.Second), false, tc.asks...) // through the next node
			_ = link.Call(context.Background(), "ping", nil, nil)              // every notice sent before it has arrived
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(cancels, tc.want) {
				t.Fatalf("withdrew %v, want %v", cancels, tc.want)
			}
			if kept := NewCardTimes(dir).first.snapshot(); len(kept) != 0 {
				t.Fatalf("%d times are kept after the request ended", len(kept))
			}
		})
	}
}

func TestOccurrenceStoreTieEvictionNilClockSortPermsAndBoundedFoundDirs(t *testing.T) {
	// newOccurrenceStore with nil clock must default to time.Now without panicking.
	sNilClock := newOccurrenceStore("", time.Hour, nil)
	sNilClock.remember("k1", time.Now())
	if _, ok := sNilClock.recall("k1"); !ok {
		t.Fatal("newOccurrenceStore(nil clock) failed to recall remembered entry")
	}

	// Nil *occurrenceStore methods must be safe no-ops.
	var nilStore *occurrenceStore
	if _, ok := nilStore.recall("k1"); ok {
		t.Fatal("nil occurrenceStore.recall returned true")
	}
	nilStore.remember("k1", time.Now())
	nilStore.forget("k1")
	nilStore.forgetAt("k1", time.Now())
	if snap := nilStore.snapshot(); len(snap) != 0 {
		t.Fatalf("nil occurrenceStore.snapshot = %v, want empty", snap)
	}

	// Eviction at occurrenceMax with tied timestamps must deterministically drop the lexicographically smallest key.
	t0 := time.Unix(1_700_000_000, 0)
	for iter := 0; iter < 8; iter++ {
		s := newOccurrenceStore("", time.Hour, func() time.Time { return t0 })
		for i := 0; i < occurrenceMax; i++ {
			s.mem[fmt.Sprintf("k-%04d", i)] = t0
		}
		s.remember("k-9999", t0)
		if _, ok := s.mem["k-0000"]; ok {
			t.Fatalf("iteration %d: occurrenceStore did not deterministically evict k-0000 on tied timestamps", iter)
		}
	}

	// sortPermsByCreated must produce identical deterministic order for tied timestamps regardless of input order.
	p1 := &Perm{id: NewPermID("s1", 10, "a"), createdAt: t0}
	p2 := &Perm{id: NewPermID("s1", 10, "b"), createdAt: t0}
	p3 := &Perm{id: NewPermID("s2", 5, "a"), createdAt: t0}
	listA := []*Perm{p3, p2, p1}
	listB := []*Perm{p1, p3, p2}
	sortPermsByCreated(listA)
	sortPermsByCreated(listB)
	for i := range listA {
		if listA[i].id != listB[i].id {
			t.Fatalf("sortPermsByCreated non-deterministic at %d: %+v vs %+v", i, listA[i].id, listB[i].id)
		}
	}

	// RecordFoundClaudeDirs must shift in-place at maxFoundDirs without reallocating the backing array.
	sd := NewStateDirty()
	for i := 0; i < maxFoundDirs; i++ {
		sd.RecordFoundClaudeDirs([]string{fmt.Sprintf("/dir/%04d", i)})
	}
	firstElemPtr := &sd.dirs[0]
	for i := maxFoundDirs; i < maxFoundDirs*2; i++ {
		sd.RecordFoundClaudeDirs([]string{fmt.Sprintf("/dir/%04d", i)})
	}
	if len(sd.dirs) != maxFoundDirs {
		t.Fatalf("len(dirs) = %d, want %d", len(sd.dirs), maxFoundDirs)
	}
	if &sd.dirs[0] != firstElemPtr {
		t.Fatal("RecordFoundClaudeDirs shifted slice header instead of shifting in place")
	}
}

func TestRapidOccurrenceStoreAndPermSortDeterminism(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	rapid.Check(t, func(rt *rapid.T) {
		// Perm sorting across shuffled copies with duplicate timestamps must always match.
		n := rapid.IntRange(2, 12).Draw(rt, "n")
		base := make([]*Perm, n)
		for i := range base {
			off := time.Duration(rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("ts-%d", i))) * time.Second
			sid := rapid.SampledFrom([]string{"s1", "s2"}).Draw(rt, fmt.Sprintf("sid-%d", i))
			pid := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("pid-%d", i))
			req := fmt.Sprintf("r-%02d", i)
			base[i] = &Perm{id: NewPermID(sid, pid, req), createdAt: t0.Add(off)}
		}
		a := slices.Clone(base)
		b := slices.Clone(base)
		slices.Reverse(b)
		sortPermsByCreated(a)
		sortPermsByCreated(b)
		for i := range a {
			if a[i].id != b[i].id {
				rt.Fatalf("sortPermsByCreated order mismatch at %d: %+v vs %+v", i, a[i].id, b[i].id)
			}
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		extra := rapid.IntRange(1, 5).Draw(rt, "extra")
		s := newOccurrenceStore("", time.Hour, func() time.Time { return t0 })
		for i := 0; i < occurrenceMax; i++ {
			s.mem[fmt.Sprintf("k-%04d", i)] = t0
		}
		for i := 0; i < extra; i++ {
			s.remember(fmt.Sprintf("z-%04d", i), t0)
		}
		if len(s.mem) != occurrenceMax {
			rt.Fatalf("len(mem) = %d, want %d", len(s.mem), occurrenceMax)
		}
		for i := 0; i < extra; i++ {
			evicted := fmt.Sprintf("k-%04d", i)
			if _, ok := s.mem[evicted]; ok {
				rt.Fatalf("expected smallest tied key %s to be evicted", evicted)
			}
		}
	})
}
