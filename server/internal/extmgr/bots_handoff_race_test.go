package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func doHandoffHTTP(w *botWorld, body string) (int, map[string]any) {
	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/bots/feishu/handoffs", strings.NewReader(body)))
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestHandoffConcurrentRefIdempotencyAndConflict(t *testing.T) {
	needsLarkModule(t)

	t.Run("same_ref_replays_once", func(t *testing.T) {
		w := newBotWorld(t)
		w.pair(t)
		shortInboundWait(t)
		w.api.inChat("om_dup", "oc_group")

		var assistantCalls atomic.Int32
		w.a.on(assistantwire.MethodFeishuHandoff, func(json.RawMessage) (any, error) {
			assistantCalls.Add(1)
			return map[string]any{}, nil
		})

		entered := make(chan struct{}, 2)
		release := make(chan struct{})
		w.api.mu.Lock()
		w.api.beforeRead = func(ctx context.Context, id string) {
			if id != "om_dup" {
				return
			}
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		w.api.mu.Unlock()

		type resp struct {
			code int
			out  map[string]any
		}
		body := `{"chat_id":"oc_group","message_id":"om_dup","ref":"r-dup","question":"Same question?"}`
		results := make([]resp, 2)
		var wg sync.WaitGroup
		for i := range results {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				code, out := doHandoffHTTP(w, body)
				results[idx] = resp{code: code, out: out}
			}(i)
		}
		<-entered
		<-entered
		close(release)
		wg.Wait()

		var freshCount, replayCount int
		ids := map[string]int{}
		for i, r := range results {
			if r.code != http.StatusOK {
				t.Fatalf("req %d: status=%d body=%v", i, r.code, r.out)
			}
			if replayed, _ := r.out["replayed"].(bool); replayed {
				replayCount++
			} else {
				freshCount++
			}
			ho, _ := r.out["handoff"].(map[string]any)
			id, _ := ho["id"].(string)
			ids[id]++
		}
		if freshCount != 1 || replayCount != 1 {
			t.Fatalf("want 1 fresh and 1 replay, got fresh=%d replay=%d results=%+v", freshCount, replayCount, results)
		}
		if len(ids) != 1 {
			t.Fatalf("concurrent identical ref produced multiple handoff ids: %v", ids)
		}
		if got := assistantCalls.Load(); got != 1 {
			t.Fatalf("assistant handoff RPC called %d times, want 1", got)
		}
		if _, set := w.h.botAPI(); len(set.AISources) != 1 {
			t.Fatalf("want 1 stored handoff source, got %d: %+v", len(set.AISources), set.AISources)
		}
	})

	t.Run("same_ref_different_payload_conflicts", func(t *testing.T) {
		w := newBotWorld(t)
		w.pair(t)
		shortInboundWait(t)
		w.api.inChat("om_conf", "oc_group")

		var assistantCalls atomic.Int32
		w.a.on(assistantwire.MethodFeishuHandoff, func(json.RawMessage) (any, error) {
			assistantCalls.Add(1)
			return map[string]any{}, nil
		})

		entered := make(chan struct{}, 2)
		release := make(chan struct{})
		w.api.mu.Lock()
		w.api.beforeRead = func(ctx context.Context, id string) {
			if id != "om_conf" {
				return
			}
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		w.api.mu.Unlock()

		bodies := []string{
			`{"chat_id":"oc_group","message_id":"om_conf","ref":"r-conf","question":"Question A?"}`,
			`{"chat_id":"oc_group","message_id":"om_conf","ref":"r-conf","question":"Question B?"}`,
		}
		type resp struct {
			code int
			out  map[string]any
		}
		results := make([]resp, 2)
		var wg sync.WaitGroup
		for i := range bodies {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				code, out := doHandoffHTTP(w, bodies[idx])
				results[idx] = resp{code: code, out: out}
			}(i)
		}
		<-entered
		<-entered
		close(release)
		wg.Wait()

		var okCount, conflictCount int
		for _, r := range results {
			switch r.code {
			case http.StatusOK:
				okCount++
			case http.StatusConflict:
				if r.out["code"] == "handoff_conflict" {
					conflictCount++
				}
			}
		}
		if okCount != 1 || conflictCount != 1 {
			t.Fatalf("want 1 ok and 1 handoff_conflict, got ok=%d conflict=%d results=%+v", okCount, conflictCount, results)
		}
		if got := assistantCalls.Load(); got != 1 {
			t.Fatalf("assistant handoff RPC called %d times, want 1", got)
		}
		if _, set := w.h.botAPI(); len(set.AISources) != 1 {
			t.Fatalf("want 1 stored handoff source, got %d", len(set.AISources))
		}
	})
}

func TestHandoffConcurrentRunningLimitEnforced(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	shortInboundWait(t)
	w.api.inChat("om_cap", "oc_group")

	var assistantCalls atomic.Int32
	w.a.on(assistantwire.MethodFeishuHandoff, func(json.RawMessage) (any, error) {
		assistantCalls.Add(1)
		return map[string]any{}, nil
	})

	total := botHandoffRunning + 3
	entered := make(chan struct{}, total)
	release := make(chan struct{})
	w.api.mu.Lock()
	w.api.beforeRead = func(ctx context.Context, id string) {
		if id != "om_cap" {
			return
		}
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	w.api.mu.Unlock()

	type resp struct {
		code int
		out  map[string]any
	}
	results := make([]resp, total)
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"chat_id":"oc_group","message_id":"om_cap","question":"q%d"}`, idx)
			code, out := doHandoffHTTP(w, body)
			results[idx] = resp{code: code, out: out}
		}(i)
	}
	for i := 0; i < total; i++ {
		<-entered
	}
	close(release)
	wg.Wait()

	var okCount, limitedCount int
	for _, r := range results {
		switch r.code {
		case http.StatusOK:
			okCount++
		case http.StatusTooManyRequests:
			if r.out["code"] == "handoff_rate_limited" {
				limitedCount++
			}
		}
	}
	if okCount != botHandoffRunning || limitedCount != total-botHandoffRunning {
		t.Fatalf("want %d accepted and %d rate_limited, got ok=%d limited=%d results=%+v",
			botHandoffRunning, total-botHandoffRunning, okCount, limitedCount, results)
	}
	if got := assistantCalls.Load(); int(got) != botHandoffRunning {
		t.Fatalf("assistant called %d times, want %d", got, botHandoffRunning)
	}
	if _, set := w.h.botAPI(); len(set.AISources) != botHandoffRunning {
		t.Fatalf("stored %d handoffs, want <= %d", len(set.AISources), botHandoffRunning)
	}
}

func TestHandoffConcurrentPolicyChangeDuringAnchorCheck(t *testing.T) {
	needsLarkModule(t)

	t.Run("handoff_off", func(t *testing.T) {
		w := newBotWorld(t)
		w.pair(t)
		shortInboundWait(t)
		w.api.inChat("om_off", "oc_group")

		var assistantCalls atomic.Int32
		w.a.on(assistantwire.MethodFeishuHandoff, func(json.RawMessage) (any, error) {
			assistantCalls.Add(1)
			return map[string]any{}, nil
		})

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		w.api.mu.Lock()
		w.api.beforeRead = func(ctx context.Context, id string) {
			if id == "om_off" {
				entered <- struct{}{}
				<-release
			}
		}
		w.api.mu.Unlock()

		var code int
		var out map[string]any
		done := make(chan struct{})
		go func() {
			defer close(done)
			code, out = doHandoffHTTP(w, `{"chat_id":"oc_group","message_id":"om_off","question":"q"}`)
		}()
		<-entered
		if putCode, _ := w.putHandoff(t, `{"off":true}`); putCode != http.StatusOK {
			t.Fatalf("putHandoff off: %d", putCode)
		}
		close(release)
		<-done

		if code != http.StatusForbidden || out["code"] != "handoff_off" {
			t.Fatalf("want 403 handoff_off after policy toggle, got %d %v", code, out)
		}
		if assistantCalls.Load() != 0 {
			t.Fatalf("assistant should not be called after handoff_off")
		}
		if _, set := w.h.botAPI(); len(set.AISources) != 0 {
			t.Fatalf("expected 0 stored sources, got %d", len(set.AISources))
		}
	})

	t.Run("chat_blocked", func(t *testing.T) {
		w := newBotWorld(t)
		w.pair(t)
		shortInboundWait(t)
		w.api.inChat("om_blk", "oc_group")

		var assistantCalls atomic.Int32
		w.a.on(assistantwire.MethodFeishuHandoff, func(json.RawMessage) (any, error) {
			assistantCalls.Add(1)
			return map[string]any{}, nil
		})

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		w.api.mu.Lock()
		w.api.beforeRead = func(ctx context.Context, id string) {
			if id == "om_blk" {
				entered <- struct{}{}
				<-release
			}
		}
		w.api.mu.Unlock()

		var code int
		var out map[string]any
		done := make(chan struct{})
		go func() {
			defer close(done)
			code, out = doHandoffHTTP(w, `{"chat_id":"oc_group","message_id":"om_blk","question":"q"}`)
		}()
		<-entered
		if putCode, _ := w.putHandoff(t, `{"blocked_chats":["oc_group"]}`); putCode != http.StatusOK {
			t.Fatalf("putHandoff blocked: %d", putCode)
		}
		close(release)
		<-done

		if code != http.StatusForbidden || out["code"] != "chat_blocked" {
			t.Fatalf("want 403 chat_blocked after policy update, got %d %v", code, out)
		}
		if assistantCalls.Load() != 0 {
			t.Fatalf("assistant should not be called for blocked chat")
		}
	})

	t.Run("direct_revoked_to_confirm", func(t *testing.T) {
		w := newBotWorld(t)
		w.pair(t)
		shortInboundWait(t)
		w.api.inChat("om_dir", "oc_group")
		if putCode, _ := w.putHandoff(t, `{"direct_chats":["oc_group"]}`); putCode != http.StatusOK {
			t.Fatalf("putHandoff direct: %d", putCode)
		}

		var gotPayload assistantwire.FeishuHandoff
		w.a.on(assistantwire.MethodFeishuHandoff, func(raw json.RawMessage) (any, error) {
			_ = json.Unmarshal(raw, &gotPayload)
			return map[string]any{}, nil
		})

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		w.api.mu.Lock()
		w.api.beforeRead = func(ctx context.Context, id string) {
			if id == "om_dir" {
				entered <- struct{}{}
				<-release
			}
		}
		w.api.mu.Unlock()

		var code int
		var out map[string]any
		done := make(chan struct{})
		go func() {
			defer close(done)
			code, out = doHandoffHTTP(w, `{"chat_id":"oc_group","message_id":"om_dir","question":"q"}`)
		}()
		<-entered
		if putCode, _ := w.putHandoff(t, `{"direct_chats":[]}`); putCode != http.StatusOK {
			t.Fatalf("putHandoff clear direct: %d", putCode)
		}
		close(release)
		<-done

		if code != http.StatusOK {
			t.Fatalf("want 200, got %d %v", code, out)
		}
		ho, _ := out["handoff"].(map[string]any)
		if ho["delivery"] != string(botHandoffDeliveryConfirm) {
			t.Fatalf("delivery = %v, want confirm after direct_chats revocation", ho["delivery"])
		}
		if !gotPayload.Confirm {
			t.Fatalf("assistant payload Confirm=false, want true after direct_chats revocation")
		}
		_, set := w.h.botAPI()
		if len(set.AISources) != 1 || !set.AISources[0].Confirm {
			t.Fatalf("stored source Confirm must be true, got %+v", set.AISources)
		}
	})
}

func TestRapidHandoffConcurrentBatchInvariants(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	shortInboundWait(t)
	w.api.inChat("om_prop", "oc_group")

	var assistantCalls atomic.Int32
	w.a.on(assistantwire.MethodFeishuHandoff, func(json.RawMessage) (any, error) {
		assistantCalls.Add(1)
		return map[string]any{}, nil
	})

	rapid.Check(t, func(rt *rapid.T) {
		w.h.bots.mu.Lock()
		w.h.bots.set.AISources = nil
		w.h.bots.set.Handoff = nil
		_ = w.h.saveBotSettingsLocked()
		w.h.bots.mu.Unlock()
		assistantCalls.Store(0)

		n := rapid.IntRange(2, 6).Draw(rt, "n")
		disableMidFlight := rapid.Bool().Draw(rt, "disableMidFlight")
		type reqSpec struct {
			ref      string
			question string
		}
		specs := make([]reqSpec, n)
		for i := range specs {
			refChoice := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("ref_%d", i))
			qChoice := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("q_%d", i))
			ref := ""
			if refChoice > 0 {
				ref = fmt.Sprintf("ref_%d", refChoice)
			}
			specs[i] = reqSpec{ref: ref, question: fmt.Sprintf("question_%d", qChoice)}
		}

		entered := make(chan struct{}, n)
		release := make(chan struct{})
		w.api.mu.Lock()
		w.api.beforeRead = func(ctx context.Context, id string) {
			if id == "om_prop" {
				entered <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		}
		w.api.mu.Unlock()

		type resp struct {
			code int
			out  map[string]any
		}
		results := make([]resp, n)
		var wg sync.WaitGroup
		for i, sp := range specs {
			wg.Add(1)
			go func(idx int, s reqSpec) {
				defer wg.Done()
				body, _ := json.Marshal(map[string]any{
					"chat_id":    "oc_group",
					"message_id": "om_prop",
					"ref":        s.ref,
					"question":   s.question,
				})
				code, out := doHandoffHTTP(w, string(body))
				results[idx] = resp{code: code, out: out}
			}(i, sp)
		}
		for i := 0; i < n; i++ {
			<-entered
		}
		if disableMidFlight {
			if putCode, _ := w.putHandoff(t, `{"off":true}`); putCode != http.StatusOK {
				rt.Fatalf("putHandoff off: %d", putCode)
			}
		}
		close(release)
		wg.Wait()

		_, set := w.h.botAPI()
		if disableMidFlight {
			if len(set.AISources) != 0 {
				rt.Fatalf("handoff off mid-flight admitted %d sources", len(set.AISources))
			}
			if assistantCalls.Load() != 0 {
				rt.Fatalf("handoff off mid-flight called assistant %d times", assistantCalls.Load())
			}
			return
		}

		if len(set.AISources) > botHandoffRunning {
			rt.Fatalf("admitted %d concurrent running handoffs, cap is %d", len(set.AISources), botHandoffRunning)
		}
		if int(assistantCalls.Load()) != len(set.AISources) {
			rt.Fatalf("assistant calls %d != stored sources %d", assistantCalls.Load(), len(set.AISources))
		}
		seenRefs := map[string]string{}
		for _, src := range set.AISources {
			if src.Ref == "" {
				continue
			}
			if prev, exists := seenRefs[src.Ref]; exists {
				rt.Fatalf("duplicate stored handoff for ref %q: %s and %s", src.Ref, prev, src.HandoffID)
			}
			seenRefs[src.Ref] = src.HandoffID
		}
		var fresh int
		for _, r := range results {
			if r.code == http.StatusOK {
				if replayed, _ := r.out["replayed"].(bool); !replayed {
					fresh++
				}
			}
		}
		if fresh != len(set.AISources) {
			rt.Fatalf("fresh 200 responses %d != stored sources %d", fresh, len(set.AISources))
		}
	})
}
