package taskapp

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestCriterionArtifactsRejectUnsafeEvidence(t *testing.T) {
	linkedMachine := func(wireids.MachineID) bool { return false }
	for _, bad := range []assistantwire.CriterionArtifact{
		{Kind: assistantwire.CriterionArtifactKindURL, URL: "javascript:alert(1)"},
		{Kind: assistantwire.CriterionArtifactKindURL, URL: "https://user:secret@example.com"},
		{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "unrelated", Path: "/tmp/export.html"},
		{Kind: assistantwire.CriterionArtifactKindDeploy},
		{Kind: assistantwire.CriterionArtifactKind("future")},
	} {
		if _, err := CleanCriterionArtifacts([]assistantwire.CriterionArtifact{bad}, "", nil, linkedMachine); err == nil {
			t.Fatalf("accepted unsafe evidence: %+v", bad)
		}
	}
}

func TestCriterionArtifactValidationFields(t *testing.T) {
	unlinked := func(wireids.MachineID) bool { return false }
	for _, tc := range []struct {
		artifact assistantwire.CriterionArtifact
		want     string
	}{
		{assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindDeploy}, `checked deployment build required: set the "build" field (for example, {"kind":"deploy","build":"<version>"})`},
		{assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "v1", HeadOid: "abc"}, `40-character hex SHA in "head_oid"`},
		{assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "v1", HeadOid: strings.Repeat("z", 40)}, `40-character hex SHA in "head_oid"`},
		{assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindFile, Path: "relative.txt"}, `"path"`},
		{assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindImage}, `"path"`},
		{assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindFile, Path: "/tmp/report.txt"}, `"machine_id" is required`},
		{assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindImage, Path: "/tmp/report.png", MachineID: "other"}, `"machine_id" is not linked`},
		{assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindURL}, `"url"`},
		{assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindURL, URL: "file:///tmp/report.txt"}, `"url"`},
	} {
		_, err := CleanCriterionArtifacts([]assistantwire.CriterionArtifact{tc.artifact}, "", nil, unlinked)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: got %v, want error containing %q", tc.artifact, err, tc.want)
		}
	}
}

func TestCriterionArtifactsNodePaths(t *testing.T) {
	linkedMachine := func(machine wireids.MachineID) bool { return machine == "node" }
	for _, kind := range []assistantwire.CriterionArtifactKind{assistantwire.CriterionArtifactKindFile, assistantwire.CriterionArtifactKindImage} {
		for _, path := range []string{`C:\reports\result.html`, `d:/reports/result.png`, `\\server\share\result.png`, `/tmp/result.html`} {
			a := assistantwire.CriterionArtifact{Kind: kind, MachineID: "node", Path: path}
			got, err := CleanCriterionArtifacts([]assistantwire.CriterionArtifact{a}, "", nil, linkedMachine)
			if err != nil || len(got) != 1 || got[0].Path != path {
				t.Errorf("%s %q: %+v %v", kind, path, got, err)
			}
			a.MachineID = "unrelated"
			if _, err := CleanCriterionArtifacts([]assistantwire.CriterionArtifact{a}, "", nil, linkedMachine); err == nil {
				t.Errorf("accepted unrelated computer: %q", path)
			}
		}
		for _, path := range []string{`C:result.html`, `reports/result.png`, `\\server`, ""} {
			if _, err := CleanCriterionArtifacts([]assistantwire.CriterionArtifact{{Kind: kind, MachineID: "node", Path: path}}, "", nil, linkedMachine); err == nil {
				t.Errorf("accepted relative/incomplete path %q", path)
			}
		}
	}
}

func TestDeployArtifactDropsForgedFactsAndProvesCriterion(t *testing.T) {
	input := []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "local-build", Stale: true, CurrentBuild: "forged"}}
	got, err := CleanCriterionArtifacts(input, "", nil, nil)
	if err != nil || got[0].Stale || got[0].CurrentBuild != "" {
		t.Fatalf("registered: %+v, %v", got, err)
	}
	if !input[0].Stale || input[0].CurrentBuild != "forged" {
		t.Fatal("mutated caller evidence")
	}
	if err := CompleteReviewCriteriaError([]string{"Preview"}, []assistantwire.ReviewCheck{{Criterion: "Preview", Met: true, Artifacts: got}}); err != nil {
		t.Fatal(err)
	}
}

func TestCriterionDeploymentPinValidation(t *testing.T) {
	for _, pin := range []string{"", strings.Repeat("A", 40), "short", "not-a-commit"} {
		got, err := CleanCriterionArtifacts([]assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "checked-build", HeadOid: pin, CurrentBuild: "forged"}}, "", nil, nil)
		valid := pin == "" || len(pin) == 40
		if (err == nil) != valid {
			t.Fatalf("pin=%q: %v", pin, err)
		}
		if valid && (got[0].HeadOid != strings.ToLower(pin) || got[0].CurrentBuild != "") {
			t.Fatalf("checked pin or forged observation: %+v", got)
		}
	}
}

// TestCleanCriterionArtifactsDefaultMachine pins the caller-machine fallback and the error locators.
func TestCleanCriterionArtifactsDefaultMachine(t *testing.T) {
	linked := func(machine wireids.MachineID) bool { return machine == "agent-machine" }
	tests := []struct {
		name        string
		kind        assistantwire.CriterionArtifactKind
		machine     wireids.MachineID
		path        string
		defMachine  wireids.MachineID
		wantErr     string
		wantMachine wireids.MachineID
	}{
		{
			name:        "missing machine defaults to caller and passes link check",
			kind:        assistantwire.CriterionArtifactKindFile,
			path:        "/tmp/evidence.png",
			defMachine:  "agent-machine",
			wantMachine: "agent-machine",
		},
		{
			name:        "image kind also defaults",
			kind:        assistantwire.CriterionArtifactKindImage,
			path:        "/tmp/shot.jpg",
			defMachine:  "agent-machine",
			wantMachine: "agent-machine",
		},
		{
			name:        "explicit linked machine is kept",
			kind:        assistantwire.CriterionArtifactKindFile,
			machine:     "agent-machine",
			path:        "/tmp/evidence.png",
			defMachine:  "agent-machine",
			wantMachine: "agent-machine",
		},
		{
			name:       "explicit unlinked machine is rejected",
			kind:       assistantwire.CriterionArtifactKindFile,
			machine:    "other-machine",
			path:       "/tmp/evidence.png",
			defMachine: "agent-machine",
			wantErr:    "artifacts[0]",
		},
		{
			name:       "forged machine is rejected even with a default available",
			kind:       assistantwire.CriterionArtifactKindImage,
			machine:    "forged-machine",
			path:       "/tmp/shot.png",
			defMachine: "agent-machine",
			wantErr:    "not linked",
		},
		{
			name:    "missing machine and no caller machine is rejected",
			kind:    assistantwire.CriterionArtifactKindFile,
			path:    "/tmp/evidence.png",
			wantErr: `"machine_id" is required`,
		},
		{
			name:       "relative path is rejected before machine fill",
			kind:       assistantwire.CriterionArtifactKindFile,
			path:       "reports/evidence.png",
			defMachine: "agent-machine",
			wantErr:    "absolute file path required",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := []assistantwire.CriterionArtifact{{Kind: tc.kind, MachineID: tc.machine, Path: tc.path}}
			got, err := CleanCriterionArtifacts(in, tc.defMachine, nil, linked)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got[0].MachineID != tc.wantMachine {
				t.Fatalf("machine = %q, want %q", got[0].MachineID, tc.wantMachine)
			}
			if tc.machine == "" && in[0].MachineID != "" {
				t.Fatal("default machine must not mutate the caller's input slice element")
			}
		})
	}
}

// TestCleanCriterionArtifactsSecondArtifactLocator proves the j index and kind name the failing object.
func TestCleanCriterionArtifactsSecondArtifactLocator(t *testing.T) {
	linked := func(machine wireids.MachineID) bool { return machine == "agent-machine" }
	in := []assistantwire.CriterionArtifact{
		{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "agent-machine", Path: "/tmp/ok.png"},
		{Kind: assistantwire.CriterionArtifactKindImage, Path: "/tmp/second.png"},
	}
	_, err := CleanCriterionArtifacts(in, "", nil, linked)
	if err == nil {
		t.Fatal("expected second artifact without machine to fail")
	}
	msg := err.Error()
	for _, want := range []string{"artifacts[1]", "image", `"machine_id" is required`} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q lacks %q", msg, want)
		}
	}
}

// TestCleanCriterionArtifactsErrorNeverLeaksPath keeps real path content out of every file/image
// rejection reason. The unique marker is placed in the path and must never appear in the error.
func TestCleanCriterionArtifactsErrorNeverLeaksPath(t *testing.T) {
	const secret = "/secret/real/home/path/do-not-leak-4242/evidence.png"
	linkedFalse := func(wireids.MachineID) bool { return false }
	linkedTrue := func(wireids.MachineID) bool { return true }
	cases := []struct {
		name        string
		machine     wireids.MachineID
		defMachine  wireids.MachineID
		path        string
		linked      func(wireids.MachineID) bool
		wantErrPart string
	}{
		{"unlinked explicit machine", "bad", "agent-machine", secret, linkedFalse, "not linked"},
		{"unlinked caller default", "", "rogue-machine", secret, linkedFalse, "not linked"},
		{"missing machine and no caller", "", "", secret, linkedTrue, `"machine_id" is required`},
		{"relative path rejected before machine", "agent-machine", "agent-machine", "reports/do-not-leak-4242.png", linkedTrue, "absolute file path required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CleanCriterionArtifacts(
				[]assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindFile, MachineID: tc.machine, Path: tc.path}},
				tc.defMachine, nil, tc.linked)
			if err == nil {
				t.Fatal("expected rejection")
			}
			if !strings.Contains(err.Error(), tc.wantErrPart) {
				t.Fatalf("error %q does not contain %q", err, tc.wantErrPart)
			}
			if strings.Contains(err.Error(), "do-not-leak-4242") || strings.Contains(err.Error(), "/secret/") {
				t.Fatalf("error leaked path content: %v", err)
			}
		})
	}
}

func TestCleanCriterionArtifactsWithBase(t *testing.T) {
	linkedTrue := func(wireids.MachineID) bool { return true }

	t.Run("resolves clean POSIX relative path inside verified workspace", func(t *testing.T) {
		got, err := CleanCriterionArtifactsWithBase(
			[]assistantwire.CriterionArtifact{{Kind: " FILE ", Path: "./reports/summary.txt"}},
			"box-a", "/workspace/project", nil, linkedTrue,
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].Kind != assistantwire.CriterionArtifactKindFile || got[0].Path != "/workspace/project/reports/summary.txt" || got[0].MachineID != "box-a" {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("resolves clean Windows relative path inside verified workspace", func(t *testing.T) {
		got, err := CleanCriterionArtifactsWithBase(
			[]assistantwire.CriterionArtifact{{Kind: " Image ", Path: `reports\shot.png`}},
			"win-box", `C:\workspace\project`, nil, linkedTrue,
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].Kind != assistantwire.CriterionArtifactKindImage || got[0].Path != `C:\workspace\project\reports\shot.png` {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("strictly refuses traversal, home, root, cross-machine, and unanchored relative paths without leaking path", func(t *testing.T) {
		const secretToken = "secret-marker-9988"
		cases := []struct {
			name        string
			machine     wireids.MachineID
			defMachine  wireids.MachineID
			baseDir     string
			path        string
			wantErrPart string
		}{
			{"parent traversal", "", "box-a", "/workspace/project", "../" + secretToken + ".txt", "absolute file path required"},
			{"nested traversal", "", "box-a", "/workspace/project", "sub/../../" + secretToken + ".txt", "absolute file path required"},
			{"tilde home", "", "box-a", "/workspace/project", "~/" + secretToken + ".txt", "absolute file path required"},
			{"drive relative", "", "box-a", `C:\workspace\project`, `C:` + secretToken + `.txt`, "absolute file path required"},
			{"posix backslash", "", "box-a", "/workspace/project", `sub\` + secretToken + `.txt`, "absolute file path required"},
			{"control char", "", "box-a", "/workspace/project", "sub/" + secretToken + "\x00.txt", "control characters"},
			{"dot only", "", "box-a", "/workspace/project", ".", "absolute file path required"},
			{"root POSIX anchor rejected", "", "box-a", "/", "reports/" + secretToken + ".txt", "absolute file path required"},
			{"root Windows anchor rejected", "", "win-box", `C:\`, "reports/" + secretToken + ".txt", "absolute file path required"},
			{"empty base dir rejected", "", "box-a", "", "reports/" + secretToken + ".txt", "absolute file path required"},
			{"cross-machine relative rejected", "box-b", "box-a", "/workspace/project", "reports/" + secretToken + ".txt", `"machine_id" is omitted`},
			{"explicit same-machine relative rejected", "box-a", "box-a", "/workspace/project", "reports/" + secretToken + ".txt", `"machine_id" is omitted`},
			{"leading whitespace POSIX absolute rejected", "", "box-a", "/workspace/project", " /etc/" + secretToken, "absolute file path required"},
			{"leading whitespace Windows absolute rejected", "", "win-box", `C:\workspace\project`, ` C:\Windows\` + secretToken, "absolute file path required"},
			{"Windows single-backslash root-relative rejected", "", "win-box", `C:\workspace\project`, `\reports\` + secretToken + `.png`, "absolute file path required"},
			{"leading whitespace Windows root-relative rejected", "", "win-box", `C:\workspace\project`, ` \reports\` + secretToken + `.png`, "absolute file path required"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := CleanCriterionArtifactsWithBase(
					[]assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindFile, MachineID: tc.machine, Path: tc.path}},
					tc.defMachine, tc.baseDir, nil, linkedTrue,
				)
				if err == nil {
					t.Fatal("expected rejection")
				}
				if !strings.Contains(err.Error(), tc.wantErrPart) {
					t.Errorf("error %q missing %q", err.Error(), tc.wantErrPart)
				}
				if strings.Contains(err.Error(), secretToken) {
					t.Errorf("error leaked caller path: %v", err)
				}
			})
		}
	})
}

func TestResolveAgentArtifactBase(t *testing.T) {
	type agentRow struct {
		machine, session, cwd string
		active                bool
	}
	resolve := func(machine, session string, rows []agentRow) string {
		return ResolveAgentArtifactBase(machine, session, len(rows), func(i int) (string, string, string, bool) {
			r := rows[i]
			return r.machine, r.session, r.cwd, r.active
		})
	}
	if got := resolve("box-a", "s1", []agentRow{{machine: "box-a", session: "s1", cwd: "/work/repo", active: true}}); got != "/work/repo" {
		t.Fatalf("unique active = %q, want /work/repo", got)
	}
	if got := resolve("box-a", "s1", []agentRow{{machine: "box-a", session: "s1", cwd: "/work/repo", active: false}}); got != "" {
		t.Fatalf("inactive = %q, want empty", got)
	}
	if got := resolve("box-a", "s1", []agentRow{{machine: "box-a", session: "s1", cwd: "/", active: true}}); got != "" {
		t.Fatalf("root cwd = %q, want empty", got)
	}
	if got := resolve("box-a", "", []agentRow{{machine: "box-a", session: "s1", cwd: "/work/repo", active: true}}); got != "" {
		t.Fatalf("empty session = %q, want empty", got)
	}
	if got := resolve("box-a", "s1", []agentRow{
		{machine: "box-a", session: "s1", cwd: "/work/repo-a", active: true},
		{machine: "box-a", session: "s1", cwd: "/work/repo-b", active: true},
	}); got != "" {
		t.Fatalf("conflicting cwds = %q, want empty", got)
	}
}

func TestCleanCriterionReportsNormalizationAndErrors(t *testing.T) {
	doneWhen := []string{"Tests pass", "Docs updated"}
	got, err := CleanCriterionReports([]assistantwire.CriterionReport{
		{Number: 1, State: " MET ", Evidence: "  go test ok  "},
	}, doneWhen)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 1 || got[0].State != "met" || got[0].Evidence != "go test ok" {
		t.Fatalf("got = %+v", got)
	}

	if _, err := CleanCriterionReports([]assistantwire.CriterionReport{{Number: 1, State: "met", Evidence: "ok"}}, nil); err == nil || !strings.Contains(err.Error(), "no done_when") {
		t.Fatalf("empty done_when err = %v", err)
	}
	if _, err := CleanCriterionReports([]assistantwire.CriterionReport{{Number: 3, State: "met", Evidence: "ok"}}, doneWhen); err == nil ||
		!strings.Contains(err.Error(), "between 1 and 2") || !strings.Contains(err.Error(), "criteria[1]") {
		t.Fatalf("out-of-range err = %v", err)
	}
	if _, err := CleanCriterionReports([]assistantwire.CriterionReport{{Number: 1, State: "met"}}, doneWhen); err == nil || !strings.Contains(err.Error(), "needs evidence") {
		t.Fatalf("missing evidence err = %v", err)
	}
}

// TestCleanCriterionArtifactsPRBindLocator pins the criterion artifact index wrapped around
// PR binder failures (the binder owns observed-head facts and its "head_oid required" message).
func TestCleanCriterionArtifactsPRBindLocator(t *testing.T) {
	linkedTrue := func(wireids.MachineID) bool { return true }
	headless := errors.New("head_oid required when no PR head has been observed")
	_, err := CleanCriterionArtifactsWithBase(
		[]assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/o/r/pull/1"}},
		"", "", func(*assistantwire.CriterionArtifact) error { return headless }, linkedTrue,
	)
	if err == nil || !strings.Contains(err.Error(), "artifacts[0] (pr): head_oid required") {
		t.Fatalf("expected located PR bind error, got %v", err)
	}

	// Normal control: the binder fills an observed head and cleaning preserves it.
	got, err := CleanCriterionArtifactsWithBase(
		[]assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/o/r/pull/1"}},
		"", "", func(a *assistantwire.CriterionArtifact) error {
			a.HeadOid = "0123456789abcdef0123456789abcdef01234567"
			return nil
		}, linkedTrue,
	)
	if err != nil || len(got) != 1 || got[0].HeadOid != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("observed head should be preserved: %+v, %v", got, err)
	}
}
