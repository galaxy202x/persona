package recording

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestDayAudioPutAddsStableAudioUntilAndKeepsHeld(t *testing.T) {
	h := newHubFixture(t)
	h.upload(meetingRec, 1, map[string]any{"kind": "day", "day": "2026-11-11", "tz": "UTC"})
	t.Setenv("PERSONA_DAY_AUDIO_STAGING", "1")
	t.Setenv("PERSONA_DAY_AUDIO_TTL", "72h")
	route := "/api/v1/recordings/" + meetingRec + "/audio"

	before := time.Now().UTC()
	first := h.do(http.MethodPut, route+"?from_sample=0", "", "abcd", http.StatusOK)
	after := time.Now().UTC()

	held, ok := first["held"].([]any)
	if !ok || len(held) != 1 {
		t.Fatalf("first response held = %#v, want one span: %v", first["held"], first)
	}
	firstUntil, ok := first["audio_until"].(string)
	if !ok || firstUntil == "" {
		t.Fatalf("first response audio_until = %#v: %v", first["audio_until"], first)
	}
	until, err := time.Parse(time.RFC3339Nano, firstUntil)
	if err != nil {
		t.Fatalf("audio_until %q is not RFC3339Nano: %v", firstUntil, err)
	}
	if !strings.HasSuffix(firstUntil, "Z") {
		t.Fatalf("audio_until %q is not UTC", firstUntil)
	}
	if until.Before(before.Add(72*time.Hour)) || until.After(after.Add(72*time.Hour)) {
		t.Fatalf("audio_until %s is outside the first-upload 72h window [%s, %s]", until, before.Add(72*time.Hour), after.Add(72*time.Hour))
	}

	req, err := http.NewRequest(http.MethodPut, h.srv.URL+route+"?from_sample=2", strings.NewReader("efgh"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second PUT status = %d, body %s", resp.StatusCode, raw)
	}
	var current struct {
		Held       [][2]float64 `json:"held"`
		AudioUntil string       `json:"audio_until"`
	}
	if err := json.Unmarshal(raw, &current); err != nil {
		t.Fatal(err)
	}
	if len(current.Held) != 1 {
		t.Fatalf("second response held = %v, want one merged span", current.Held)
	}
	if current.AudioUntil != firstUntil {
		t.Fatalf("later upload changed audio_until from %q to %q", firstUntil, current.AudioUntil)
	}

	// The pre-change client decoded only held. Unknown fields must not affect it.
	var legacy struct {
		Held [][2]float64 `json:"held"`
	}
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatalf("legacy held-only decode failed: %v", err)
	}
	if len(legacy.Held) != 1 || legacy.Held[0][0] != 0 || legacy.Held[0][1] <= 0 {
		t.Fatalf("legacy decode held = %v, want the existing span", legacy.Held)
	}

	logs := dayAudioPutLogs(h)
	if len(logs) != 2 {
		t.Fatalf("day-audio PUT logs = %v, want two outcomes", logs)
	}
	for _, want := range []string{
		"recording_id=33333333", "from_sample=2", "body_bytes=4", "held_spans_count=1",
		"status=200", "error_code=ok", "audio_until=" + firstUntil,
	} {
		if !strings.Contains(logs[1], want) {
			t.Fatalf("success log %q does not contain %q", logs[1], want)
		}
	}
	for _, forbidden := range []string{meetingRec, "abcd", "efgh", "/tmp", "transcript text"} {
		if strings.Contains(logs[1], forbidden) {
			t.Fatalf("success log %q contains forbidden content %q", logs[1], forbidden)
		}
	}

	bad := h.do(http.MethodPut, route+"?from_sample=nope", "", "abcd", http.StatusBadRequest)
	wantCode(t, bad, codeBadAudio)
	logs = dayAudioPutLogs(h)
	last := logs[len(logs)-1]
	for _, want := range []string{
		"from_sample=-1", "body_bytes=4", "held_spans_count=0",
		"status=400", "error_code=bad_audio", "audio_until=-",
	} {
		if !strings.Contains(last, want) {
			t.Fatalf("error log %q does not contain %q", last, want)
		}
	}
}

func dayAudioPutLogs(h *hubFixture) []string {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	var out []string
	for _, line := range h.s.logs {
		if strings.HasPrefix(line, "day_audio_put ") {
			out = append(out, line)
		}
	}
	return out
}
