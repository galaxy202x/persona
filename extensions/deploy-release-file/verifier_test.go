package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type rpcFrame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Event  string          `json:"event,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ext.Error      `json:"error,omitempty"`
}

type rpcHarness struct {
	t      *testing.T
	in     io.WriteCloser
	frames chan rpcFrame
	done   chan error
	cancel context.CancelFunc
	seq    int
}

func startRPCHarness(t *testing.T, v *Verifier) *rpcHarness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	progR, hubW := io.Pipe()
	hubR, progW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, progR, progW, v)
		_ = progW.Close()
	}()
	frames := make(chan rpcFrame, 64)
	go func() {
		sc := bufio.NewScanner(hubR)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		for sc.Scan() {
			var f rpcFrame
			if json.Unmarshal(sc.Bytes(), &f) == nil {
				frames <- f
			}
		}
		close(frames)
	}()
	h := &rpcHarness{t: t, in: hubW, frames: frames, done: done, cancel: cancel}
	t.Cleanup(func() {
		cancel()
		_ = hubW.Close()
		_ = progR.Close()
		_ = progW.Close()
		_ = hubR.Close()
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			t.Error("Serve did not exit on cleanup")
		}
	})
	return h
}

func (h *rpcHarness) callRaw(method string, rawParams json.RawMessage) rpcFrame {
	h.t.Helper()
	h.seq++
	id := "r" + strconv.Itoa(h.seq)
	b, err := json.Marshal(rpcFrame{ID: id, Method: method, Params: rawParams})
	if err != nil {
		h.t.Fatalf("marshal frame: %v", err)
	}
	if _, err := h.in.Write(append(b, '\n')); err != nil {
		h.t.Fatalf("write frame %s: %v", method, err)
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case f, ok := <-h.frames:
			if !ok {
				h.t.Fatalf("%s: output closed before response", method)
			}
			if f.ID == id {
				return f
			}
		case <-timer.C:
			h.t.Fatalf("%s: timed out waiting for response", method)
		}
	}
}

func assertValidWireResult(t *testing.T, res wire.DeployCheckResult) {
	t.Helper()
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal DeployCheckResult: %v", err)
	}
	if err := wire.ValidateJSON("DeployCheckResult", raw); err != nil {
		t.Fatalf("invalid DeployCheckResult wire JSON: %v (%s)", err, raw)
	}
}

func TestLedgerPathValidationAndFileBounds(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	dir := t.TempDir()
	params := wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       shaA,
	}

	t.Run("invalid paths fail closed", func(t *testing.T) {
		badPaths := []struct {
			name string
			path string
		}{
			{"relative path", "releases.json"},
			{"relative traversal", "../releases.json"},
			{"embedded traversal", dir + "/sub/../releases.json"},
			{"backslash traversal", dir + `\..\releases.json`},
			{"trailing slash", dir + "/"},
			{"root directory", "/"},
			{"nul byte", filepath.Join(dir, "releases\x00.json")},
			{"newline control char", filepath.Join(dir, "releases.json\n")},
			{"tab only", "\t"},
			{"overlong path", filepath.Join(dir, strings.Repeat("a", maxLedgerPathBytes+1))},
		}
		for _, tc := range badPaths {
			t.Run(tc.name, func(t *testing.T) {
				v := NewVerifier(tc.path)
				_, err := v.Check(context.Background(), params)
				var extErr *ext.Error
				if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed {
					t.Fatalf("%s: got err=%v, want failed ext.Error", tc.name, err)
				}
			})
		}
	})

	t.Run("directory path fails closed", func(t *testing.T) {
		v := NewVerifier(dir)
		_, err := v.Check(context.Background(), params)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed {
			t.Fatalf("directory path got err=%v, want failed ext.Error", err)
		}
	})

	t.Run("missing file returns not_found", func(t *testing.T) {
		v := NewVerifier(filepath.Join(dir, "does-not-exist.json"))
		_, err := v.Check(context.Background(), params)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeNotFound {
			t.Fatalf("missing file got err=%v, want not_found ext.Error", err)
		}
	})

	t.Run("oversized file fails closed", func(t *testing.T) {
		bigPath := filepath.Join(dir, "oversized.json")
		prefix := `{"releases":[],"pad":"`
		suffix := `"}`
		padLen := maxLedgerBytes + 1 - len(prefix) - len(suffix)
		payload := make([]byte, 0, maxLedgerBytes+1)
		payload = append(payload, prefix...)
		payload = append(payload, bytes.Repeat([]byte("x"), padLen)...)
		payload = append(payload, suffix...)
		if err := os.WriteFile(bigPath, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		v := NewVerifier(bigPath)
		_, err := v.Check(context.Background(), params)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed {
			t.Fatalf("oversized ledger got err=%v, want failed ext.Error", err)
		}
	})

	t.Run("exact size limit succeeds", func(t *testing.T) {
		exactPath := filepath.Join(dir, "exact-limit.json")
		prefix := `{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","running_version":"1.0.0"}],"pad":"`
		suffix := `"}`
		padLen := maxLedgerBytes - len(prefix) - len(suffix)
		payload := make([]byte, 0, maxLedgerBytes)
		payload = append(payload, prefix...)
		payload = append(payload, bytes.Repeat([]byte("y"), padLen)...)
		payload = append(payload, suffix...)
		if len(payload) != maxLedgerBytes {
			t.Fatalf("payload len = %d, want %d", len(payload), maxLedgerBytes)
		}
		if err := os.WriteFile(exactPath, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		v := NewVerifier(exactPath)
		res, err := v.Check(context.Background(), params)
		if err != nil || res.State != wire.DeployStateIn {
			t.Fatalf("exact-limit ledger got res=%+v err=%v, want in", res, err)
		}
		assertValidWireResult(t, res)
	})
}

func TestLedgerStrictJSONRejectsMalformedAmbiguousPayloads(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	const shaB = "fedcba9876543210fedcba9876543210fedcba98"
	dir := t.TempDir()
	params := wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       shaA,
	}

	deep := strings.Repeat(`{"a":`, maxJSONDepth+5) + `1` + strings.Repeat(`}`, maxJSONDepth+5)
	cases := []struct {
		name string
		raw  []byte
	}{
		{"top-level null", []byte(`null`)},
		{"top-level array", []byte(`[]`)},
		{"empty object missing releases", []byte(`{}`)},
		{"typo release key", []byte(`{"release":[]}`)},
		{"null releases", []byte(`{"releases":null}`)},
		{"non-array releases", []byte(`{"releases":{}}`)},
		{"null entry in releases", []byte(`{"releases":[null]}`)},
		{"duplicate top-level releases", []byte(`{"releases":[],"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `"}]}`)},
		{"case-folded RELEASES", []byte(`{"RELEASES":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `"}]}`)},
		{"duplicate entry running_commit", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaB + `","running_commit":"` + shaA + `"}]}`)},
		{"case-folded Running_Commit", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","Running_Commit":"` + shaA + `"}]}`)},
		{"unicode folded key long-s", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","running_ver\u017fion":"1.0.0"}]}`)},
		{"explicit null running_commit", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":null,"running_version":"1.0.0"}]}`)},
		{"explicit null included_commits", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","included_commits":null}]}`)},
		{"null element in included_commits", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","included_commits":["` + shaA + `",null]}]}`)},
		{"duplicate key in unknown nested metadata", []byte(`{"meta":{"a":1,"a":2},"releases":[]}`)},
		{"trailing json object", []byte(`{"releases":[]}{"extra":1}`)},
		{"invalid utf-8 bytes", []byte("{\"releases\":[],\"meta\":\"\xff\"}")},
		{"excessive nesting depth", []byte(`{"meta":` + deep + `,"releases":[]}`)},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, "case-"+strconv.Itoa(i)+".json")
			if err := os.WriteFile(path, tc.raw, 0o600); err != nil {
				t.Fatal(err)
			}
			v := NewVerifier(path)
			res, err := v.Check(context.Background(), params)
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed {
				t.Fatalf("%s: got res=%+v err=%v, want failed ext.Error", tc.name, res, err)
			}
		})
	}

	t.Run("non-colliding unknown metadata is allowed", func(t *testing.T) {
		path := filepath.Join(dir, "meta-ok.json")
		body := `{"generated_at":"2026-12-27T00:00:00Z","releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","deployed_by":"ci"}]}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		v := NewVerifier(path)
		res, err := v.Check(context.Background(), params)
		if err != nil || res.State != wire.DeployStateIn || res.RunningCommit != shaA {
			t.Fatalf("valid ledger with metadata got res=%+v err=%v, want in", res, err)
		}
		assertValidWireResult(t, res)
	})
}

func TestVerificationBypassesAndSanitizationFailClosed(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	const shaB = "fedcba9876543210fedcba9876543210fedcba98"
	const shaC = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	dir := t.TempDir()
	path := filepath.Join(dir, "releases.json")
	ledger := `{
  "releases": [
    {
      "environment": "prod",
      "repository": "gitlab.com/acme/short-head-no-version",
      "running_commit": "0123456",
      "included_commits": ["` + shaB + `"]
    },
    {
      "environment": "prod",
      "repository": "gitlab.com/acme/corrupt-included",
      "running_commit": "` + shaA + `",
      "running_version": "1.2.0",
      "included_commits": ["` + shaA + `", "fedcba9"]
    },
    {
      "environment": "prod",
      "repository": "gitlab.com/acme/dup-repo",
      "running_commit": "` + shaA + `",
      "running_version": "1.0.0",
      "included_commits": ["` + shaA + `"]
    },
    {
      "environment": " Prod ",
      "repository": "GitLab.com/acme/dup-repo",
      "running_commit": "` + shaB + `",
      "running_version": "2.0.0",
      "included_commits": ["` + shaA + `", "` + shaB + `"]
    },
    {
      "environment": "local_hub",
      "repository": "gitlab.com/acme/reserved",
      "running_commit": "` + shaA + `",
      "running_version": "1.0.0",
      "included_commits": ["` + shaA + `"]
    },
    {
      "environment": "prod",
      "repository": "gitlab.com/acme/noisy-fields",
      "running_commit": "` + shaA + `",
      "running_version": "1.2.0\nforged",
      "included_commits": ["` + shaA + `"],
      "target_url": "https://user:secret@releases.acme.test/svc"
    },
    {
      "environment": "prod",
      "repository": "gitlab.com/acme/overlong-fields",
      "running_commit": "` + shaA + `",
      "running_version": "` + strings.Repeat("v", maxRunningVersion+10) + `",
      "included_commits": ["` + shaA + `"],
      "target_url": "https://releases.acme.test/` + strings.Repeat("a", maxTargetURLLen) + `"
    },
    {
      "environment": "prod",
      "repository": "gitlab.com/acme/bad-version-only",
      "running_version": "bad\u001b[31mversion",
      "included_commits": ["` + shaA + `"],
      "target_url": "javascript:alert(1)"
    }
  ]
}`
	if err := os.WriteFile(path, []byte(ledger), 0o600); err != nil {
		t.Fatal(err)
	}
	v := NewVerifier(path)

	t.Run("short running_commit with empty version must not return invalid in or out", func(t *testing.T) {
		for _, commit := range []string{shaB, shaC} {
			res, err := v.Check(context.Background(), wire.DeployCheckParams{
				Contribution: contributionID,
				Environment:  "prod",
				Repository:   "gitlab.com/acme/short-head-no-version",
				Commit:       commit,
			})
			if err != nil {
				t.Fatal(err)
			}
			if res.State != wire.DeployStateUnknown || res.RunningCommit != "" || res.RunningVersion != "" {
				t.Fatalf("commit=%s: got %+v, want unknown with empty commit/version", commit, res)
			}
			assertValidWireResult(t, res)
		}
	})

	t.Run("corrupt included_commits entry prevents false out", func(t *testing.T) {
		res, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "gitlab.com/acme/corrupt-included",
			Commit:       shaB,
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.State != wire.DeployStateUnknown || res.RunningCommit != shaA {
			t.Fatalf("corrupt included_commits must fail closed to unknown, not out: %+v", res)
		}
		assertValidWireResult(t, res)
	})

	t.Run("duplicate matching ledger entries fail closed to unknown", func(t *testing.T) {
		for _, commit := range []string{shaA, shaB, shaC} {
			res, err := v.Check(context.Background(), wire.DeployCheckParams{
				Contribution: contributionID,
				Environment:  "prod",
				Repository:   "gitlab.com/acme/dup-repo",
				Commit:       commit,
			})
			if err != nil {
				t.Fatal(err)
			}
			if res.State != wire.DeployStateUnknown {
				t.Fatalf("duplicate entries must fail closed to unknown, got %+v", res)
			}
			assertValidWireResult(t, res)
		}
	})

	t.Run("reserved local_hub and invalid request parameters fail closed to unknown", func(t *testing.T) {
		badRequests := []struct {
			name   string
			params wire.DeployCheckParams
		}{
			{"reserved local_hub", wire.DeployCheckParams{Contribution: contributionID, Environment: "local_hub", Repository: "gitlab.com/acme/reserved", Commit: shaA}},
			{"empty env", wire.DeployCheckParams{Contribution: contributionID, Environment: "", Repository: "gitlab.com/acme/svc", Commit: shaA}},
			{"invalid env syntax", wire.DeployCheckParams{Contribution: contributionID, Environment: "1prod", Repository: "gitlab.com/acme/svc", Commit: shaA}},
			{"control char env", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod\n", Repository: "gitlab.com/acme/svc", Commit: shaA}},
			{"empty repo", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "", Commit: shaA}},
			{"repo without slash", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com", Commit: shaA}},
			{"repo with traversal", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/../svc", Commit: shaA}},
			{"repo with ip host", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "127.0.0.1/acme/svc", Commit: shaA}},
			{"repo with scheme", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "https://gitlab.com/acme/svc", Commit: shaA}},
			{"invalid pr_url credentials", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/svc", Commit: shaA, PrURL: "https://user:pass@gitlab.com/mr/1"}},
			{"invalid pr_url query", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/svc", Commit: shaA, PrURL: "https://gitlab.com/mr/1?token=1"}},
			{"invalid pr_url fragment", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/svc", Commit: shaA, PrURL: "https://gitlab.com/mr/1#"}},
			{"invalid pr_url http", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/svc", Commit: shaA, PrURL: "http://gitlab.com/mr/1"}},
			{"invalid commit on untracked repo", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/untracked", Commit: "0123456"}},
			{"empty commit on untracked repo", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/untracked", Commit: ""}},
		}
		for _, tc := range badRequests {
			t.Run(tc.name, func(t *testing.T) {
				res, err := v.Check(context.Background(), tc.params)
				if err != nil {
					t.Fatalf("%s: unexpected err %v", tc.name, err)
				}
				if res.State != wire.DeployStateUnknown {
					t.Fatalf("%s: got state=%q, want unknown (%+v)", tc.name, res.State, res)
				}
				assertValidWireResult(t, res)
			})
		}
	})

	t.Run("noisy and overlong version/target_url sanitized to valid wire payload", func(t *testing.T) {
		for _, repo := range []string{"gitlab.com/acme/noisy-fields", "gitlab.com/acme/overlong-fields"} {
			res, err := v.Check(context.Background(), wire.DeployCheckParams{
				Contribution: contributionID,
				Environment:  "prod",
				Repository:   repo,
				Commit:       shaA,
			})
			if err != nil {
				t.Fatalf("%s: %v", repo, err)
			}
			if res.State != wire.DeployStateIn || res.RunningCommit != shaA || res.RunningVersion != "" || res.TargetURL != "" {
				t.Fatalf("%s: expected sanitized in result, got %+v", repo, res)
			}
			assertValidWireResult(t, res)
		}

		res, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "gitlab.com/acme/bad-version-only",
			Commit:       shaA,
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.State != wire.DeployStateUnknown || res.RunningVersion != "" || res.TargetURL != "" {
			t.Fatalf("invalid version-only entry must fail closed to unknown: %+v", res)
		}
		assertValidWireResult(t, res)
	})
}

func TestContextCancellationPropagation(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	path := filepath.Join(t.TempDir(), "releases.json")
	if err := os.WriteFile(path, []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"`+shaA+`"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	v := NewVerifier(path)

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := v.Check(canceledCtx, wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       shaA,
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Check with canceled ctx got err=%v, want context.Canceled", err)
	}

	expiredCtx, expireCancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer expireCancel()
	if _, err := v.Check(expiredCtx, wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       shaA,
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Check with expired ctx got err=%v, want context.DeadlineExceeded", err)
	}

	prog := Program(v)
	initCfgRaw, err := json.Marshal(config{LedgerPath: filepath.Join(t.TempDir(), "other.json")})
	if err != nil {
		t.Fatal(err)
	}
	initCfg := json.RawMessage(initCfgRaw)
	if _, err := prog.Init(canceledCtx, &ext.Init{InitializeParams: wire.InitializeParams{Config: initCfg}}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Init with canceled ctx got err=%v, want context.Canceled", err)
	}
	if v.ledgerPath != path {
		t.Fatalf("canceled Init mutated ledgerPath to %q, want %q", v.ledgerPath, path)
	}
}

func TestRPCStrictDecodingInitConfigAndManifestParity(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	dir := t.TempDir()
	path := filepath.Join(dir, "releases.json")
	if err := os.WriteFile(path, []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"`+shaA+`","running_version":"1.0.0","included_commits":["`+shaA+`"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("embedded manifest ID, version, and stripped metadata", func(t *testing.T) {
		var embedded struct {
			ID      string `json:"id"`
			Version string `json:"version"`
		}
		if err := json.Unmarshal(authorManifest, &embedded); err != nil {
			t.Fatal(err)
		}
		h := startRPCHarness(t, NewVerifier(path))
		mResp := h.callRaw("manifest", nil)
		if mResp.Error != nil {
			t.Fatalf("manifest RPC failed: %+v", mResp.Error)
		}
		var mFields map[string]json.RawMessage
		if err := json.Unmarshal(mResp.Result, &mFields); err != nil {
			t.Fatal(err)
		}
		for _, stripped := range []string{"tags", "replaces", "icon"} {
			if _, ok := mFields[stripped]; ok {
				t.Fatalf("manifest RPC must strip %q", stripped)
			}
		}
		initResp := h.callRaw("initialize", json.RawMessage(`{"protocol":1,"config":{}}`))
		if initResp.Error != nil {
			t.Fatalf("initialize failed: %+v", initResp.Error)
		}
		var initRes wire.InitializeResult
		if err := json.Unmarshal(initResp.Result, &initRes); err != nil {
			t.Fatal(err)
		}
		if initRes.ID != embedded.ID || initRes.Version != embedded.Version {
			t.Fatalf("initialize metadata = (%q, %q), want (%q, %q)", initRes.ID, initRes.Version, embedded.ID, embedded.Version)
		}
	})

	t.Run("Init rejects malformed, ambiguous, oversized, and bad-path config without mutating state", func(t *testing.T) {
		quotedPath, err := json.Marshal(path)
		if err != nil {
			t.Fatal(err)
		}
		quotedTraversal, err := json.Marshal(dir + "/../releases.json")
		if err != nil {
			t.Fatal(err)
		}
		badConfigs := []struct {
			name string
			raw  json.RawMessage
		}{
			{"null config", json.RawMessage(`null`)},
			{"array config", json.RawMessage(`[]`)},
			{"scalar config", json.RawMessage(`"path"`)},
			{"non-string ledger_path", json.RawMessage(`{"ledger_path":123}`)},
			{"null ledger_path", json.RawMessage(`{"ledger_path":null}`)},
			{"duplicate ledger_path", json.RawMessage(`{"ledger_path":` + string(quotedPath) + `,"ledger_path":` + string(quotedPath) + `}`)},
			{"case-folded Ledger_Path", json.RawMessage(`{"Ledger_Path":` + string(quotedPath) + `}`)},
			{"relative ledger_path", json.RawMessage(`{"ledger_path":"../releases.json"}`)},
			{"traversal ledger_path", json.RawMessage(`{"ledger_path":` + string(quotedTraversal) + `}`)},
			{"oversized config", json.RawMessage(`{"pad":"` + strings.Repeat("x", maxConfigBytes+1) + `"}`)},
		}
		for _, tc := range badConfigs {
			t.Run(tc.name, func(t *testing.T) {
				v := NewVerifier(path)
				prog := Program(v)
				if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: tc.raw}}, nil); err == nil {
					t.Fatalf("%s: expected Init error, got nil", tc.name)
				}
				if v.ledgerPath != path {
					t.Fatalf("%s: Init mutated ledgerPath to %q", tc.name, v.ledgerPath)
				}
			})
		}

		// Explicit empty ledger_path clears a previously configured path.
		v := NewVerifier(path)
		prog := Program(v)
		if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(`{"ledger_path":""}`)}}, nil); err != nil {
			t.Fatalf("clearing ledger_path failed: %v", err)
		}
		res, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "gitlab.com/acme/svc",
			Commit:       shaA,
		})
		if err != nil || res.State != wire.DeployStateUnknown {
			t.Fatalf("cleared ledger_path expected unknown, got res=%+v err=%v", res, err)
		}
	})

	t.Run("deploy.check RPC strict param decoding", func(t *testing.T) {
		h := startRPCHarness(t, NewVerifier(""))
		cfgJSON, err := json.Marshal(config{LedgerPath: path})
		if err != nil {
			t.Fatal(err)
		}
		initParams, err := json.Marshal(wire.InitializeParams{Protocol: ext.Protocol, Config: cfgJSON})
		if err != nil {
			t.Fatal(err)
		}
		if f := h.callRaw("initialize", initParams); f.Error != nil {
			t.Fatalf("initialize: %+v", f.Error)
		}

		// Valid call succeeds.
		goodParams := json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","pr_url":"https://gitlab.com/acme/svc/-/merge_requests/1"}`)
		goodResp := h.callRaw("deploy.check", goodParams)
		if goodResp.Error != nil {
			t.Fatalf("valid deploy.check failed: %+v", goodResp.Error)
		}
		var res wire.DeployCheckResult
		if err := json.Unmarshal(goodResp.Result, &res); err != nil || res.State != wire.DeployStateIn {
			t.Fatalf("valid deploy.check result = %s (%v)", goodResp.Result, err)
		}
		assertValidWireResult(t, res)

		// Unknown method fails with unknown_method.
		if f := h.callRaw("deploy.status", goodParams); f.Error == nil || f.Error.Code != wire.ErrorCodeUnknownMethod {
			t.Fatalf("unknown method got %+v, want unknown_method", f.Error)
		}

		badRPC := []struct {
			name     string
			params   json.RawMessage
			wantCode string
		}{
			{"missing contribution", json.RawMessage(`{"environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `"}`), wire.ErrorCodeNoContribution},
			{"empty contribution", json.RawMessage(`{"contribution":"","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `"}`), wire.ErrorCodeNoContribution},
			{"wrong contribution", json.RawMessage(`{"contribution":"other"}`), wire.ErrorCodeNoContribution},
			{"null params", json.RawMessage(`null`), wire.DeployErrorCodeFailed},
			{"array params", json.RawMessage(`[]`), wire.DeployErrorCodeFailed},
			{"missing required commit", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc"}`), wire.DeployErrorCodeFailed},
			{"unknown field additionalProperties false", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","extra":true}`), wire.DeployErrorCodeFailed},
			{"duplicate contribution key", json.RawMessage(`{"contribution":"other","contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `"}`), wire.DeployErrorCodeFailed},
			{"duplicate commit key", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","commit":"` + shaA + `"}`), wire.DeployErrorCodeFailed},
			{"case-folded Commit key", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","Commit":"` + shaA + `"}`), wire.DeployErrorCodeFailed},
			{"explicit null pr_url", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","pr_url":null}`), wire.DeployErrorCodeFailed},
			{"explicit null commit", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":null}`), wire.DeployErrorCodeFailed},
			{"oversized params", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","pr_url":"https://gitlab.com/` + strings.Repeat("a", maxRPCParamsBytes) + `"}`), wire.DeployErrorCodeFailed},
		}
		for _, tc := range badRPC {
			t.Run(tc.name, func(t *testing.T) {
				f := h.callRaw("deploy.check", tc.params)
				if f.Error == nil || f.Error.Code != tc.wantCode {
					t.Fatalf("%s: got error=%+v result=%s, want code=%q", tc.name, f.Error, f.Result, tc.wantCode)
				}
			})
		}

		// Direct strict decoder trailing-data checks (beyond JSON-lines frame boundaries).
		if _, _, err := decodeDeployCheckParams(context.Background(), json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"`+shaA+`"}{"extra":1}`)); err == nil {
			t.Fatal("decodeDeployCheckParams must reject trailing JSON data")
		}
		cfgRaw, err := json.Marshal(config{LedgerPath: path})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := decodeConfig(context.Background(), json.RawMessage(string(cfgRaw)+`{"extra":1}`)); err == nil {
			t.Fatal("decodeConfig must reject trailing JSON data")
		}
	})
}

func TestStrictDecoderFieldParity(t *testing.T) {
	assertParity := func(t *testing.T, typ reflect.Type, known map[string]struct{}) {
		t.Helper()
		expected := make(map[string]struct{}, typ.NumField())
		for i := range typ.NumField() {
			tag := typ.Field(i).Tag.Get("json")
			name, _, _ := strings.Cut(tag, ",")
			if name == "" || name == "-" {
				continue
			}
			expected[name] = struct{}{}
		}
		if !reflect.DeepEqual(expected, known) {
			t.Fatalf("field parity mismatch for %s: struct=%v known=%v", typ.Name(), expected, known)
		}
	}
	assertParity(t, reflect.TypeOf(wire.DeployCheckParams{}), knownDeployCheckParamFields)
	assertParity(t, reflect.TypeOf(config{}), knownConfigFields)
	assertParity(t, reflect.TypeOf(ledgerDoc{}), knownLedgerFields)
	assertParity(t, reflect.TypeOf(releaseEntry{}), knownReleaseEntryFields)
}

func TestConcurrentChecksAndAtomicLedgerRotation(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	const shaB = "fedcba9876543210fedcba9876543210fedcba98"
	dir := t.TempDir()
	path := filepath.Join(dir, "releases.json")
	docA := []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","running_version":"1.0.0","included_commits":["` + shaA + `"]}]}`)
	docB := []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaB + `","running_version":"2.0.0","included_commits":["` + shaA + `","` + shaB + `"]}]}`)
	if err := os.WriteFile(path, docA, 0o600); err != nil {
		t.Fatal(err)
	}

	v := NewVerifier(path)
	var wg sync.WaitGroup
	errCh := make(chan error, 64)

	// Concurrently rotate the ledger file atomically via rename.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 30 {
			tmp := filepath.Join(dir, "tmp-"+strconv.Itoa(i)+".json")
			data := docA
			if i%2 == 1 {
				data = docB
			}
			if err := os.WriteFile(tmp, data, 0o600); err != nil {
				errCh <- err
				return
			}
			if err := os.Rename(tmp, path); err != nil {
				errCh <- err
				return
			}
		}
	}()

	// Concurrently execute Check calls across multiple goroutines (some canceled).
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 40 {
				if (worker+i)%7 == 0 {
					cctx, cancel := context.WithCancel(context.Background())
					cancel()
					if _, err := v.Check(cctx, wire.DeployCheckParams{
						Contribution: contributionID,
						Environment:  "prod",
						Repository:   "gitlab.com/acme/svc",
						Commit:       shaA,
					}); !errors.Is(err, context.Canceled) {
						errCh <- errors.New("canceled check did not return context.Canceled")
						return
					}
					continue
				}
				res, err := v.Check(context.Background(), wire.DeployCheckParams{
					Contribution: contributionID,
					Environment:  "prod",
					Repository:   "gitlab.com/acme/svc",
					Commit:       shaA,
				})
				if err != nil {
					errCh <- err
					return
				}
				if res.State != wire.DeployStateIn {
					errCh <- errors.New("unexpected non-in state during atomic rotation: " + string(res.State))
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

// TestVerifierInvariantsSeededProperty exercises Verifier.Check over deterministic
// seeded combinations of ledger entries and request parameters to verify all
// fail-closed, wire-contract, and sanitization invariants with anti-vacuity counters.
func TestVerifierInvariantsSeededProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(20261227))
	dir := t.TempDir()
	path := filepath.Join(dir, "seeded-releases.json")

	const (
		shaA = "0123456789abcdef0123456789abcdef01234567"
		shaB = "fedcba9876543210fedcba9876543210fedcba98"
		shaC = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)

	reqEnvs := []string{"prod", "prod", " Prod ", "canary", "local_hub", "", "1bad", "prod\n"}
	reqRepos := []string{"gitlab.com/acme/svc", "gitlab.com/acme/svc", "GitLab.com/acme/svc", "gitlab.com/acme/other", "", "no-slash", "gitlab.com/acme/../svc", "127.0.0.1/acme/svc"}
	reqCommits := []string{shaA, shaA, strings.ToUpper(shaA), shaB, shaB, shaC, "", "0123456", shaA + "\n"}
	reqPRURLs := []string{"", "", "", "https://gitlab.com/acme/svc/-/merge_requests/1", "http://gitlab.com/mr/1", "https://u:p@gitlab.com/mr/1", "https://gitlab.com/mr/1?q=1"}

	entryCommits := []string{"", "0123456", shaA, strings.ToUpper(shaB)}
	entryVersions := []string{"", "1.2.3", "1.2.3", "bad\nver", strings.Repeat("v", maxRunningVersion+1)}
	entryURLs := []string{"", "https://releases.acme.test/1.2.3", "http://insecure.test/1", "https://u:p@releases.acme.test/1", "javascript:alert(1)", "https://releases.acme.test/" + strings.Repeat("x", maxTargetURLLen)}
	includedSets := [][]string{
		nil,
		{},
		{shaA},
		{shaB},
		{shaA, shaB},
		{shaA, "shortsha"},
		{"shortsha"},
	}

	var (
		seenInByHead           int
		seenInByIncluded       int
		seenOut                int
		seenUnverified         int
		seenUnknownBadEnv      int
		seenUnknownBadRepo     int
		seenUnknownBadPRURL    int
		seenUnknownBadCommit   int
		seenUnknownDup         int
		seenUnknownMissingMeta int
		seenUnknownBadIncluded int
		seenUnknownNoIncluded  int
		seenStrippedBadVersion int
		seenStrippedBadURL     int
	)

	v := NewVerifier(path)
	fixedNow := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	v.now = func() time.Time { return fixedNow }

	const iterations = 1500
	for range iterations {
		numEntries := rng.Intn(4)
		entries := make([]releaseEntry, 0, numEntries)
		for range numEntries {
			envChoice := []string{"prod", "Prod", "canary", "local_hub"}[rng.Intn(4)]
			repoChoice := []string{"gitlab.com/acme/svc", "GitLab.com/acme/svc", "gitlab.com/acme/other"}[rng.Intn(3)]
			inc := includedSets[rng.Intn(len(includedSets))]
			entries = append(entries, releaseEntry{
				Environment:     envChoice,
				Repository:      repoChoice,
				RunningCommit:   entryCommits[rng.Intn(len(entryCommits))],
				RunningVersion:  entryVersions[rng.Intn(len(entryVersions))],
				IncludedCommits: inc,
				TargetURL:       entryURLs[rng.Intn(len(entryURLs))],
			})
		}
		rawLedger, err := json.Marshal(ledgerDoc{Releases: entries})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, rawLedger, 0o600); err != nil {
			t.Fatal(err)
		}

		params := wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  reqEnvs[rng.Intn(len(reqEnvs))],
			Repository:   reqRepos[rng.Intn(len(reqRepos))],
			Commit:       reqCommits[rng.Intn(len(reqCommits))],
			PrURL:        reqPRURLs[rng.Intn(len(reqPRURLs))],
		}

		res, err := v.Check(context.Background(), params)
		if err != nil {
			t.Fatalf("unexpected error on valid ledger: %v (params=%+v)", err, params)
		}

		// Invariant 1: Every result must be valid DeployCheckResult wire JSON.
		assertValidWireResult(t, res)

		// Invariant 2: Sanitized output fields obey schema/hub constraints.
		if res.RunningCommit != "" && !isFullCommitSHA(res.RunningCommit) {
			t.Fatalf("non-canonical running_commit emitted: %+v", res)
		}
		if res.RunningVersion != "" && (utf8.RuneCountInString(res.RunningVersion) > maxRunningVersion || strings.ContainsFunc(res.RunningVersion, unicode.IsControl)) {
			t.Fatalf("unsanitized running_version emitted: %+v", res)
		}
		if res.TargetURL != "" && sanitizeTargetURL(res.TargetURL) == "" {
			t.Fatalf("unsanitized target_url emitted: %+v", res)
		}

		// Compute expected ground truth from inputs.
		wantEnv, envOK := normalizeEnv(params.Environment)
		wantRepo, repoOK := normalizeRepo(params.Repository)
		prOK := params.PrURL == "" || validPRURL(params.PrURL)
		targetCommit := ""
		if !strings.ContainsFunc(params.Commit, unicode.IsControl) {
			targetCommit = strings.ToLower(strings.TrimSpace(params.Commit))
		}
		commitOK := isFullCommitSHA(targetCommit)

		if !envOK {
			seenUnknownBadEnv++
			if res.State != wire.DeployStateUnknown {
				t.Fatalf("invalid env must fail closed to unknown: params=%+v res=%+v", params, res)
			}
			continue
		}
		if !repoOK {
			seenUnknownBadRepo++
			if res.State != wire.DeployStateUnknown {
				t.Fatalf("invalid repo must fail closed to unknown: params=%+v res=%+v", params, res)
			}
			continue
		}
		if !prOK {
			seenUnknownBadPRURL++
			if res.State != wire.DeployStateUnknown {
				t.Fatalf("invalid pr_url must fail closed to unknown: params=%+v res=%+v", params, res)
			}
			continue
		}

		var matches []releaseEntry
		for _, e := range entries {
			ee, ok1 := normalizeEnv(e.Environment)
			er, ok2 := normalizeRepo(e.Repository)
			if ok1 && ok2 && ee == wantEnv && er == wantRepo {
				matches = append(matches, e)
			}
		}

		if len(matches) > 1 {
			seenUnknownDup++
			if res.State != wire.DeployStateUnknown {
				t.Fatalf("duplicate entries must fail closed to unknown: res=%+v", res)
			}
			continue
		}
		if len(matches) == 0 {
			if !commitOK {
				seenUnknownBadCommit++
				if res.State != wire.DeployStateUnknown {
					t.Fatalf("invalid commit on untracked repo must fail closed to unknown: res=%+v", res)
				}
			} else {
				seenUnverified++
				if res.State != wire.DeployStateUnverified {
					t.Fatalf("untracked repo with valid params must be unverified: res=%+v", res)
				}
			}
			continue
		}

		m := matches[0]
		mCommit := ""
		if !strings.ContainsFunc(m.RunningCommit, unicode.IsControl) {
			c := strings.ToLower(strings.TrimSpace(m.RunningCommit))
			if isFullCommitSHA(c) {
				mCommit = c
			}
		}
		mVersion := sanitizeRunningVersion(m.RunningVersion)
		mURL := sanitizeTargetURL(m.TargetURL)
		if m.RunningVersion != "" && mVersion == "" {
			seenStrippedBadVersion++
		}
		if m.TargetURL != "" && mURL == "" {
			seenStrippedBadURL++
		}
		if mCommit == "" && mVersion == "" {
			seenUnknownMissingMeta++
			if res.State != wire.DeployStateUnknown {
				t.Fatalf("missing valid commit and version must fail closed to unknown: entry=%+v res=%+v", m, res)
			}
			continue
		}
		if !commitOK {
			seenUnknownBadCommit++
			if res.State != wire.DeployStateUnknown {
				t.Fatalf("invalid target commit must fail closed to unknown: res=%+v", res)
			}
			continue
		}

		hasValidInc, hasInvalidInc, inInc := false, false, false
		for _, c := range m.IncludedCommits {
			norm := strings.ToLower(strings.TrimSpace(c))
			if strings.ContainsFunc(c, unicode.IsControl) || !isFullCommitSHA(norm) {
				hasInvalidInc = true
				continue
			}
			hasValidInc = true
			if norm == targetCommit {
				inInc = true
			}
		}

		switch {
		case mCommit != "" && mCommit == targetCommit:
			seenInByHead++
			if res.State != wire.DeployStateIn || (res.RunningCommit == "" && res.RunningVersion == "") {
				t.Fatalf("expected valid in by head: entry=%+v res=%+v", m, res)
			}
		case inInc:
			seenInByIncluded++
			if res.State != wire.DeployStateIn || (res.RunningCommit == "" && res.RunningVersion == "") {
				t.Fatalf("expected valid in by included: entry=%+v res=%+v", m, res)
			}
		case hasInvalidInc:
			seenUnknownBadIncluded++
			if res.State != wire.DeployStateUnknown {
				t.Fatalf("invalid included_commits entry must fail closed to unknown: entry=%+v res=%+v", m, res)
			}
		case !hasValidInc:
			seenUnknownNoIncluded++
			if res.State != wire.DeployStateUnknown {
				t.Fatalf("missing valid included_commits must fail closed to unknown: entry=%+v res=%+v", m, res)
			}
		default:
			seenOut++
			if res.State != wire.DeployStateOut {
				t.Fatalf("expected out: entry=%+v res=%+v", m, res)
			}
		}
	}

	// Anti-vacuity assertions: ensure every verification branch and fail-closed path was exercised.
	counters := []struct {
		name  string
		count int
	}{
		{"in_by_head", seenInByHead},
		{"in_by_included", seenInByIncluded},
		{"out", seenOut},
		{"unverified", seenUnverified},
		{"unknown_bad_env", seenUnknownBadEnv},
		{"unknown_bad_repo", seenUnknownBadRepo},
		{"unknown_bad_pr_url", seenUnknownBadPRURL},
		{"unknown_bad_commit", seenUnknownBadCommit},
		{"unknown_duplicate_entry", seenUnknownDup},
		{"unknown_missing_meta", seenUnknownMissingMeta},
		{"unknown_invalid_included", seenUnknownBadIncluded},
		{"unknown_no_included", seenUnknownNoIncluded},
		{"stripped_bad_version", seenStrippedBadVersion},
		{"stripped_bad_url", seenStrippedBadURL},
	}
	for _, c := range counters {
		if c.count == 0 {
			t.Fatalf("anti-vacuity gate failed: branch %q was never exercised", c.name)
		}
	}
}
