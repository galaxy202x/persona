package runtimeextras

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestObservedModes(t *testing.T) {
	params := json.RawMessage(`{"sessions":[
		{"session_id":"agy-one","observed_mode":"acceptEdits"},
		{"session_id":"agy-two","observed_mode":" default "},
		{"session_id":"agy-three","observed_mode":""},
		{"session_id":"agy-four"}
	]}`)
	got := ObservedModes(params)
	want := map[string]string{"agy-one": "acceptEdits", "agy-two": "default"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("observed modes = %#v, want %#v", got, want)
	}
	for _, raw := range []string{`{}`, `{"sessions":null}`, `{"sessions":{}}`, `[`, `{"sessions":[{"observed_mode":7}]}`} {
		if got := ObservedModes(json.RawMessage(raw)); got != nil {
			t.Errorf("%s: observed modes = %#v, want nil", raw, got)
		}
	}
}

func TestModeBaselineTracksRecoveryBeforeRepeatedDrift(t *testing.T) {
	var b ModeBaseline
	check := func(name, id, requested, observed string, fallback, wantReport bool, wantFrom string) {
		t.Helper()
		from, report := b.Observe(id, requested, observed, fallback)
		if report != wantReport || from != wantFrom {
			t.Fatalf("%s: Observe = (%q, %v), want (%q, %v)", name, from, report, wantFrom, wantReport)
		}
	}
	check("first drift", "s1", "bypassPermissions", "acceptEdits", false, true, "")
	check("unchanged drift", "s1", "bypassPermissions", "acceptEdits", false, false, "acceptEdits")
	check("recovery", "s1", "bypassPermissions", "bypassPermissions", false, false, "acceptEdits")
	check("same value after recovery", "s1", "bypassPermissions", "bypassPermissions", false, false, "bypassPermissions")
	check("repeated drift", "s1", "bypassPermissions", "acceptEdits", false, true, "bypassPermissions")
	check("second recovery", "s1", "bypassPermissions", "bypassPermissions", false, false, "acceptEdits")
	check("different drift after recovery", "s1", "bypassPermissions", "default", false, true, "bypassPermissions")
	check("another session", "s2", "plan", "default", false, true, "")
	check("known auto fallback", "s3", "auto", "bypassPermissions", true, false, "")
	check("unchanged auto fallback", "s3", "auto", "bypassPermissions", true, false, "bypassPermissions")
}

func TestResumeArgvs(t *testing.T) {
	validID := func(id string) bool { return id == "good" }
	params := json.RawMessage(`{"sessions":[
		{"session_id":"good","resume_argv":["pi","--session","one"]},
		{"session_id":"bad-id","resume_argv":["pi"]},
		{"session_id":"good","resume_argv":[]},
		{"session_id":"good","resume_argv":["pi","bad\nword"]}
	]}`)
	got := ResumeArgvs(params, validID)
	want := map[string][]string{"good": {"pi", "--session", "one"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resume argvs = %#v, want %#v", got, want)
	}
	if !Resumable("good", []string{"pi"}, validID) || Resumable("other", []string{"pi"}, validID) {
		t.Fatal("Resumable did not apply the node's session-id rule")
	}
}

func TestCleanBackgroundHeldAndRowExtras(t *testing.T) {
	if got := CleanBackgroundHeld(nil); got == nil || len(got) != 0 {
		t.Fatalf("nil -> %#v, want empty slice", got)
	}
	if got := CleanBackgroundHeld([]string{" b1 ", "", "b1", "has space", "b2"}); !slices.Equal(got, []string{"b1", "b2"}) {
		t.Fatalf("got %q", got)
	}
	many := make([]string, BackgroundHeldMost+5)
	for i := range many {
		many[i] = "b" + strings.Repeat("x", i+1)
	}
	if got := CleanBackgroundHeld(many); len(got) != BackgroundHeldMost {
		t.Fatalf("kept %d, want %d", len(got), BackgroundHeldMost)
	}
	const tr = `"0e000000-0000-4000-8000-0000000000ff"`
	isID := func(s string) bool { return s != "" && !strings.Contains(s, " ") }
	namesTr := func(id, v string) bool { return isID(id) && isID(v) }
	_, _, _, _, _, _, _, held, ok := ParseSessionRowExtras([]byte(`{"sessions":[`+
		`{"session_id":"t3code-a","transcript":`+tr+`,"background_held":["b1"]},`+
		`{"session_id":"t3code-b","transcript":`+tr+`,"background_held":[]},`+
		`{"session_id":"t3code-c","transcript":`+tr+`},`+
		`{"session_id":"t3code-d","background_held":["b2"]}]}`), 4, isID, isID,
		func([]string) map[string]bool { return nil }, namesTr,
		func(string, string) bool { return false }, func(string, string) (string, bool) { return "", false }, CleanBackgroundHeld)
	if !ok {
		t.Fatal("ParseSessionRowExtras returned ok=false")
	}
	if !slices.Equal(held["t3code-a"], []string{"b1"}) {
		t.Errorf("a: %q", held["t3code-a"])
	}
	if b, has := held["t3code-b"]; !has || b == nil || len(b) != 0 {
		t.Errorf("b: %#v %v, want empty non-nil list", b, has)
	}
	for _, id := range []string{"t3code-c", "t3code-d"} {
		if _, has := held[id]; has {
			t.Errorf("%s is in held: %q", id, held[id])
		}
	}
}

func TestLineageOutermostEnvAndBackgroundHelpers(t *testing.T) {
	parents := map[int]int{40: 30, 30: 20, 20: 10, 10: 1}
	parent := func(pid int) (int, error) { return parents[pid], nil }
	line := Lineage(40, 64, parent)
	if !slices.Equal(line, []int{40, 30, 20, 10}) {
		t.Fatalf("Lineage = %v", line)
	}
	if !StrictDescendant(40, 10, 64, parent) || StrictDescendant(10, 10, 64, parent) || StrictDescendant(10, 40, 64, parent) {
		t.Fatal("StrictDescendant mismatch")
	}
	envs := map[int]map[string]string{40: {"CODEX_THREAD_ID": "inner"}, 20: {"CODEX_THREAD_ID": "outer"}}
	if got := OutermostEnv(line, "CODEX_THREAD_ID", func(pid int) map[string]string { return envs[pid] }); got != "outer" {
		t.Fatalf("OutermostEnv = %q, want outer", got)
	}
	if id, ok := FirstMapMatch(line, map[int]string{30: "mid", 10: "root"}); !ok || id != "mid" {
		t.Fatalf("FirstMapMatch = %q %v", id, ok)
	}
	at := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	s := &proto.Session{Status: proto.StatusIdle, Background: []proto.BackgroundTask{
		{ID: "t1", Kind: proto.BackgroundTaskKindShell, StartedAt: at.Add(-time.Minute)},
		{ID: "t2", Kind: proto.BackgroundTaskKindMonitor, StartedAt: at.Add(-time.Minute)},
	}}
	gone := UnheldBackgroundEndTimes(s, []string{"t2"}, at, func([]proto.BackgroundTask) time.Time { return time.Time{} })
	if len(gone) != 1 || !gone["t1"].Equal(at) {
		t.Fatalf("UnheldBackgroundEndTimes = %v", gone)
	}
	merged := MergeUniqueBackground(s.Background, []proto.BackgroundTask{{ID: "t1"}, {ID: "t3"}})
	if len(merged) != 3 || merged[2].ID != "t3" {
		t.Fatalf("MergeUniqueBackground = %+v", merged)
	}
	if got := FirstMatchingPaneSession([]string{"p1", "p2"}, "p2", func(p string) string { return "s-" + p }); got != "s-p2" {
		t.Fatalf("FirstMatchingPaneSession req = %q", got)
	}
	if got := FirstMatchingPaneSession([]string{"p1", "p2"}, "p3", func(p string) string { return "s-" + p }); got != "" {
		t.Fatalf("FirstMatchingPaneSession missing = %q", got)
	}
	if got := FirstMatchingPaneSession([]string{"p1", "p2"}, "", func(p string) string { return map[string]string{"p2": "s2"}[p] }); got != "s2" {
		t.Fatalf("FirstMatchingPaneSession any = %q", got)
	}
	if got := VerifiedSessionRequiredMsg("a2a_get"); got != "A2A requires a verified local session" {
		t.Fatalf("VerifiedSessionRequiredMsg a2a = %q", got)
	}
	if got := VerifiedSessionRequiredMsg("secret_store"); got != "secret_store requires a verified local Persona session" {
		t.Fatalf("VerifiedSessionRequiredMsg other = %q", got)
	}
}

func TestOtherAssistantWorker(t *testing.T) {
	rt, otherRT := new(int), new(int)
	workers := []AssistantWorkerEntry{
		NewAssistantWorkerEntry(rt, 10, 0, "session-a"),
		NewAssistantWorkerEntry(rt, 20, 0, "session-b"),
		NewAssistantWorkerEntry(otherRT, 30, 0, "session-c"),
	}
	same := func(session string) func(string) bool {
		return func(worker string) bool { return worker == session || strings.TrimSuffix(worker, "-round") == session }
	}
	for _, c := range []struct {
		name    string
		session string
		line    []int
		want    bool
	}{
		{"its own worker", "session-a", []int{99, 10, 5}, false},
		{"another conversation's worker", "session-a", []int{99, 20, 5}, true},
		{"no reported worker above it", "session-a", []int{99, 7, 5}, false},
		{"another runtime's worker", "session-a", []int{99, 30}, false},
		{"its own worker under another's", "session-a", []int{99, 10, 20}, false},
		{"a round of its own conversation", "session-b", []int{99, 20}, false},
	} {
		if c.name == "a round of its own conversation" {
			workers[1] = NewAssistantWorkerEntry(rt, 20, 0, "session-b-round")
		}
		if got := OtherAssistantWorker(workers, rt, 0, c.line, same(c.session)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRuntimeFileRuleScopeHardening(t *testing.T) {
	home := t.TempDir()
	base := t.TempDir()
	workDir := filepath.Join(base, "work")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	liveEscape := filepath.Join(workDir, "escape.txt")
	if err := os.Symlink(outsideFile, liveEscape); err != nil {
		t.Fatal(err)
	}
	danglingEscape := filepath.Join(workDir, "dangling.txt")
	if err := os.Symlink(filepath.Join(outsideDir, "new-secret.txt"), danglingEscape); err != nil {
		t.Fatal(err)
	}
	linkedWorkspace := filepath.Join(base, "linked-work")
	if err := os.Symlink(workDir, linkedWorkspace); err != nil {
		t.Fatal(err)
	}
	healthDir := filepath.Join(home, ".persona", "health")
	if err := os.MkdirAll(healthDir, 0o755); err != nil {
		t.Fatal(err)
	}
	healthLink := filepath.Join(workDir, "health-link")
	if err := os.Symlink(healthDir, healthLink); err != nil {
		t.Fatal(err)
	}
	rootLink := filepath.Join(workDir, "root-link")
	if err := os.Symlink(string(os.PathSeparator), rootLink); err != nil {
		t.Fatal(err)
	}
	raw := func(field, p string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{field: p})
		return b
	}
	realPath := func(p string) string { return localpath.ResolveExisting(p, filepath.EvalSymlinks) }
	for _, tc := range []struct {
		name  string
		input json.RawMessage
		want  string
	}{
		{"dotdot root escape", raw("file_path", "/tmp/.."), ""},
		{"dotdot parent escape", raw("file_path", workDir+"/.."), ""},
		{"existing directory path", raw("file_path", workDir), ""},
		{"dotdot mid-segment", raw("file_path", workDir+"/../outside/secret.txt"), ""},
		{"dotdot symlink parent escape", raw("file_path", linkedWorkspace+"/../outside/secret.txt"), ""},
		{"dotdot windows backslash", raw("file_path", `C:\work\..\secret.txt`), ""},
		{"trailing slash", raw("file_path", workDir+"/"), ""},
		{"trailing dot segment", raw("file_path", workDir+"/sub/."), ""},
		{"trailing backslash", raw("file_path", `C:\work\`), ""},
		{"bare dot", raw("file_path", "."), ""},
		{"bare tilde", raw("file_path", "~"), ""},
		{"bare tilde slash", raw("file_path", "~/"), ""},
		{"bare home dir", raw("file_path", home), ""},
		{"file directly in home dir", raw("file_path", filepath.Join(home, "direct.txt")), ""},
		{"posix root file", raw("file_path", "/foo.txt"), ""},
		{"windows drive root file", raw("file_path", `C:\foo.txt`), ""},
		{"windows drive root slash file", raw("file_path", "C:/foo.txt"), ""},
		{"windows unc share root file", raw("file_path", `\\server\share\foo.txt`), ""},
		{"direct live file symlink escape", raw("file_path", liveEscape), ""},
		{"direct dangling file symlink escape", raw("file_path", danglingEscape), ""},
		{"space target direct", raw("file_path", filepath.Join(healthDir, "labs.md")), ""},
		{"space target via symlink dir", raw("file_path", filepath.Join(healthLink, "labs.md")), ""},
		{"symlink dir pointing to filesystem root", raw("file_path", filepath.Join(rootLink, "foo.txt")), ""},
		{
			"legitimate symlinked workspace preserves lexical key",
			raw("file_path", filepath.Join(linkedWorkspace, "note.md")),
			"//" + strings.TrimPrefix(filepath.ToSlash(linkedWorkspace), "/") + "/**",
		},
		{
			"windows non-root directory allowed",
			raw("file_path", `C:\work\sub\note.md`),
			"//C:/work/sub/**",
		},
		{
			"notebook_path supported",
			raw("notebook_path", filepath.Join(workDir, "analysis.ipynb")),
			"//" + strings.TrimPrefix(filepath.ToSlash(workDir), "/") + "/**",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := FileRuleScope(tc.input, home, IsTruncatedCommandNote, realPath); got != tc.want {
				t.Fatalf("FileRuleScope(%s) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestParseSessionRowExtrasMatchesIndividualParsers(t *testing.T) {
	const id, tr = `"0e000000-0000-4000-8000-000000000001"`, `"0e000000-0000-4000-8000-0000000000ff"`
	const e1, e2 = `"0e000000-0000-4000-8000-0000000000e1"`, `"0e000000-0000-4000-8000-0000000000e2"`
	const agyUpper = `"2586FBD7-0A15-45B4-88D9-C9900C30A2F1"`
	isRuntimeID := func(s string) bool { return s != "" && !strings.Contains(s, " ") }
	isUUID := func(s string) bool { return len(s) == 36 && strings.Count(s, "-") == 4 }
	namesTr := func(sid, v string) bool { return isRuntimeID(sid) && isUUID(v) }
	parseAgy := func(sid, conv string) (string, bool) {
		if !isRuntimeID(sid) || !isUUID(conv) {
			return "", false
		}
		norm := strings.ToLower(conv)
		if sid == "agy-"+norm {
			return "", false
		}
		return norm, true
	}
	type extras struct {
		resume           map[string][]string
		transcripts      map[string]string
		earlier          map[string][]string
		threads          map[string]string
		agyConversations map[string]string
		unlisted         map[string]bool
		unlistedSaid     bool
		held             map[string][]string
	}
	parseAll := func(raw json.RawMessage, rows int) extras {
		resume, transcripts, earlier, threads, agyConversations, unlisted, said, held, ok := ParseSessionRowExtras(
			raw, rows, isRuntimeID, isUUID, func(u []string) map[string]bool { return runtimereg.UnlistedSet(u, isUUID) },
			namesTr, namesTr, parseAgy, CleanBackgroundHeld)
		if ok {
			return extras{resume, transcripts, earlier, threads, agyConversations, unlisted, said, held}
		}
		unlisted, said = runtimereg.ParseUnlistedTranscripts(raw, isUUID)
		return extras{ResumeArgvs(raw, isRuntimeID), Transcripts(raw, namesTr), EarlierTranscripts(raw, namesTr, isUUID),
			runtimereg.ParseCodexThreads(raw, namesTr), AgyConversations(raw, parseAgy), unlisted, said, nil}
	}
	for _, params := range []string{
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `,"earlier_transcripts":[` + e1 + `,` + tr + `,"not an id",` + e1 + `,` + e2 + `]}]}`,
		`{"sessions":[{"session_id":` + id + `,"earlier_transcripts":[` + e1 + `]}]}`,
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `,"earlier_transcripts":` + e1 + `}]}`,
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `,"earlier_transcripts":[7]},{"session_id":"paseo-c1","transcript":` + e2 + `,"earlier_transcripts":[` + e1 + `]}]}`,
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `,"earlier_transcripts":null}]}`,
		`{"sessions":[{"session_id":` + id + `,"resume_argv":["pi","--resume"],"transcript":` + tr + `},{"session_id":"bad id","transcript":` + tr + `}]}`,
		`{"sessions":[{"session_id":` + id + `,"resume_argv":"pi","transcript":` + tr + `}]}`,
		`{"sessions":[{"session_id":` + id + `,"resume_argv":["pi"],"transcript":7}]}`,
		`{"sessions":[{"session_id":` + id + `,"resume_argv":["pi",""]},{"session_id":` + id + `,"resume_argv":["pi","x"]}]}`,
		`{"sessions":[{"session_id":"paseo-c1","codex_thread":` + tr + `},{"session_id":"bad id","codex_thread":` + tr + `},{"session_id":"paseo-c2","codex_thread":"not a thread"}]}`,
		`{"sessions":[{"session_id":"paseo-c1","codex_thread":7,"transcript":` + tr + `}]}`,
		`{"sessions":[{"session_id":"paseo-c1","codex_thread":` + tr + `,"resume_argv":"pi"}]}`,
		`{"sessions":[{"session_id":"paseo-a1","agy_conversation":` + agyUpper + `},{"session_id":"bad id","agy_conversation":` + agyUpper + `},{"session_id":"paseo-a2","agy_conversation":"not a uuid"},{"session_id":"agy-2586fbd7-0a15-45b4-88d9-c9900c30a2f1","agy_conversation":` + agyUpper + `}]}`,
		`{"sessions":[{"session_id":"paseo-a1","agy_conversation":7,"codex_thread":` + tr + `}]}`,
		`{"sessions":[{"session_id":"paseo-a1","agy_conversation":` + agyUpper + `,"resume_argv":"pi"}]}`,
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `}],"unlisted_transcripts":[` + tr + `,"not an id",` + id + `]}`,
		`{"sessions":[{"session_id":` + id + `,"transcript":` + tr + `}],"unlisted_transcripts":` + tr + `}`,
		`{"sessions":[{"session_id":` + id + `,"resume_argv":"pi"}],"unlisted_transcripts":[` + tr + `]}`,
		`{"sessions":[{"session_id":` + id + `}],"unlisted_transcripts":[]}`,
		`{"sessions":[{"session_id":` + id + `}],"unlisted_transcripts":null}`,
		`{"sessions":null}`, `{"sessions":{}}`, `{}`, `[`,
	} {
		raw := json.RawMessage(params)
		got := parseAll(raw, 4)
		unlisted, said := runtimereg.ParseUnlistedTranscripts(raw, isUUID)
		each := extras{ResumeArgvs(raw, isRuntimeID), Transcripts(raw, namesTr), EarlierTranscripts(raw, namesTr, isUUID),
			runtimereg.ParseCodexThreads(raw, namesTr), AgyConversations(raw, parseAgy), unlisted, said, nil}
		if !reflect.DeepEqual(got, each) {
			t.Errorf("%s:\nread %+v\nwas  %+v", params, got, each)
		}
	}
	for params, want := range map[string]bool{`{"unlisted_transcripts":[]}`: true, `{"unlisted_transcripts":["x"]}`: true, `{}`: false,
		`{"unlisted_transcripts":null}`: false, `{"unlisted_transcripts":"x"}`: false} {
		if _, said := runtimereg.ParseUnlistedTranscripts(json.RawMessage(params), isUUID); said != want {
			t.Errorf("%s: said %v, want %v", params, said, want)
		}
	}
	if got := runtimereg.ParseCodexThreads(json.RawMessage(`{"sessions":[{"session_id":"paseo-c1","codex_thread":`+tr+`},{"session_id":"paseo-c2","codex_thread":"x"}]}`), namesTr); len(got) != 1 || got["paseo-c1"] != "0e000000-0000-4000-8000-0000000000ff" {
		t.Errorf("codex threads read as %v", got)
	}
	if got := AgyConversations(json.RawMessage(`{"sessions":[{"session_id":"paseo-a1","agy_conversation":`+agyUpper+`},{"session_id":"paseo-a2","agy_conversation":"x"},{"session_id":"agy-2586fbd7-0a15-45b4-88d9-c9900c30a2f1","agy_conversation":`+agyUpper+`}]}`), parseAgy); len(got) != 1 || got["paseo-a1"] != "2586fbd7-0a15-45b4-88d9-c9900c30a2f1" {
		t.Errorf("agy conversations read as %v", got)
	}
	got := parseAll(json.RawMessage(`{"sessions":[{"session_id":`+id+`,"transcript":`+tr+`,"earlier_transcripts":[`+e1+`,`+tr+`,"not an id",`+e1+`,`+e2+`]},{"session_id":"paseo-c1","earlier_transcripts":[`+e1+`]}]}`), 2).earlier
	if want := map[string][]string{"0e000000-0000-4000-8000-000000000001": {"0e000000-0000-4000-8000-0000000000e1", "0e000000-0000-4000-8000-0000000000e2"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("earlier transcripts read as %v, want %v", got, want)
	}
}
