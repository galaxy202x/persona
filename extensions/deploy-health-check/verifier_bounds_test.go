package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func boundsParams(env, repo, commit string) wire.DeployCheckParams {
	return wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  env,
		Repository:   repo,
		Commit:       commit,
	}
}

func TestNormalizeEnvRepoAndTargetKeyBoundaries(t *testing.T) {
	envCases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{raw: "prod", want: "prod", ok: true},
		{raw: "staging", want: "staging", ok: true},
		{raw: " Prod ", want: "prod", ok: true},
		{raw: "STAGING", want: "staging", ok: true},
		{raw: "a", want: "a", ok: true},
		{raw: "a1", want: "a1", ok: true},
		{raw: "a_b-c9", want: "a_b-c9", ok: true},
		{raw: strings.Repeat("a", maxEnvBytes), want: strings.Repeat("a", maxEnvBytes), ok: true},
		{raw: ""},
		{raw: "   "},
		{raw: "1prod"},
		{raw: "_prod"},
		{raw: "-prod"},
		{raw: "prod!"},
		{raw: "pro d"},
		{raw: "prod\n"},
		{raw: "prod\t"},
		{raw: "prod\u200b"},
		{raw: "prod\u0085"},
		{raw: "local_hub"},
		{raw: " Local_Hub "},
		{raw: "LOCAL_HUB"},
		{raw: strings.Repeat("a", maxEnvBytes+1)},
		{raw: string([]byte{'a', 0xff})},
		{raw: "prod:prod"},
		{raw: "prod/prod"},
	}
	envOK, envBad := 0, 0
	for _, tc := range envCases {
		got, ok := normalizeEnv(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("normalizeEnv(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
		if ok {
			envOK++
		} else {
			envBad++
		}
	}
	if envOK == 0 || envBad == 0 || envOK+envBad != len(envCases) {
		t.Fatalf("normalizeEnv observation mismatch: ok=%d bad=%d total=%d", envOK, envBad, len(envCases))
	}

	repo512 := "github.com/" + strings.Repeat("a", 512-len("github.com/"))
	repoCases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{raw: "github.com/acme/api", want: "github.com/acme/api", ok: true},
		{raw: " GitHub.com/acme/api ", want: "github.com/acme/api", ok: true},
		{raw: "GitHub.com/Acme/API", want: "github.com/Acme/API", ok: true},
		{raw: "a/b", want: "a/b", ok: true},
		{raw: "gitlab.example.com/group/sub/repo", want: "gitlab.example.com/group/sub/repo", ok: true},
		{raw: "github.com/a@b", want: "github.com/a@b", ok: true},
		{raw: repo512, want: repo512, ok: true},
		{raw: ""},
		{raw: "   "},
		{raw: "no-slash"},
		{raw: "ab"},
		{raw: "/x"},
		{raw: "host/"},
		{raw: "github.com//api"},
		{raw: "github.com/a//b"},
		{raw: "github.com/a/./b"},
		{raw: "github.com/a/../b"},
		{raw: "github.com/."},
		{raw: "github.com/.."},
		{raw: "github.com/acme/api/"},
		{raw: "github.com/acme/a b"},
		{raw: "github.com/acme/a\tb"},
		{raw: "github.com/acme/a\\b"},
		{raw: "github.com/acme/a?b"},
		{raw: "github.com/acme/a#b"},
		{raw: "git hub.com/a/b"},
		{raw: "git\\hub.com/a/b"},
		{raw: "git@hub.com/a/b"},
		{raw: "github.com/a/\r\nb"},
		{raw: "github.com/a/\u200bb"},
		{raw: "github.com/" + strings.Repeat("a", 512-len("github.com/")+1)},
		{raw: "github.com/a/\xff"},
	}
	repoOK, repoBad := 0, 0
	for _, tc := range repoCases {
		got, ok := normalizeRepo(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("normalizeRepo(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
		if ok {
			repoOK++
		} else {
			repoBad++
		}
	}
	if repoOK == 0 || repoBad == 0 || repoOK+repoBad != len(repoCases) {
		t.Fatalf("normalizeRepo observation mismatch: ok=%d bad=%d total=%d", repoOK, repoBad, len(repoCases))
	}

	keyCases := []struct {
		raw  string
		want targetID
		ok   bool
	}{
		{raw: "prod:github.com/acme/api", want: targetID{env: "prod", repo: "github.com/acme/api"}, ok: true},
		{raw: " Prod : GitHub.com/acme/api ", want: targetID{env: "prod", repo: "github.com/acme/api"}, ok: true},
		{raw: "staging:gitlab.example.com/group/sub", want: targetID{env: "staging", repo: "gitlab.example.com/group/sub"}, ok: true},
		{raw: "prod"},
		{raw: ":github.com/acme/api"},
		{raw: "local_hub:github.com/acme/api"},
		{raw: "prod:"},
		{raw: "prod:bad"},
		{raw: "prod:github.com/../x"},
		{raw: "prod:github.com/a/b\r\n"},
		{raw: "prod:github.com/a/\xff"},
	}
	keyOK, keyBad := 0, 0
	for _, tc := range keyCases {
		got, ok := parseTargetKey(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("parseTargetKey(%q) = (%+v, %v), want (%+v, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
		if ok {
			keyOK++
		} else {
			keyBad++
		}
	}
	if keyOK == 0 || keyBad == 0 || keyOK+keyBad != len(keyCases) {
		t.Fatalf("parseTargetKey observation mismatch: ok=%d bad=%d total=%d", keyOK, keyBad, len(keyCases))
	}
}

func TestSanitizeRunningVersionAndCommitBoundaries(t *testing.T) {
	validSHA := "0123456789abcdef0123456789abcdef01234567"
	shaCases := []struct {
		raw string
		ok  bool
	}{
		{raw: validSHA, ok: true},
		{raw: strings.Repeat("a", 40), ok: true},
		{raw: strings.Repeat("0", 40), ok: true},
		{raw: strings.Repeat("A", 40)},
		{raw: validSHA[:39]},
		{raw: validSHA + "a"},
		{raw: strings.Repeat("g", 40)},
		{raw: ""},
		{raw: validSHA + " "},
	}
	shaOK, shaBad := 0, 0
	for _, tc := range shaCases {
		if got := isFullCommitSHA(tc.raw); got != tc.ok {
			t.Fatalf("isFullCommitSHA(%q) = %v, want %v", tc.raw, got, tc.ok)
		}
		if tc.ok {
			shaOK++
		} else {
			shaBad++
		}
	}
	if shaOK == 0 || shaBad == 0 || shaOK+shaBad != len(shaCases) {
		t.Fatalf("isFullCommitSHA observation mismatch: ok=%d bad=%d", shaOK, shaBad)
	}

	versionCases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{raw: "v1.2.3", want: "v1.2.3", ok: true},
		{raw: "  v1.2.3  ", want: "v1.2.3", ok: true},
		{raw: strings.Repeat("a", maxVersionRunes), want: strings.Repeat("a", maxVersionRunes), ok: true},
		{raw: strings.Repeat("é", maxVersionRunes), want: strings.Repeat("é", maxVersionRunes), ok: true},
		{raw: "版本-1.0", want: "版本-1.0", ok: true},
		{raw: ""},
		{raw: "   "},
		{raw: "\t\n"},
		{raw: "v1\r"},
		{raw: "v1\x00"},
		{raw: "v1\x7f"},
		{raw: "v1\u200b"},
		{raw: "v1\ufeff"},
		{raw: "v1\u2060"},
		{raw: strings.Repeat("a", maxVersionRunes+1)},
		{raw: strings.Repeat("é", maxVersionRunes+1)},
		{raw: string([]byte{'v', '1', 0xff})},
		{raw: "\u00a0"},
		{raw: " v1 \u200b "},
	}
	verOK, verBad := 0, 0
	for _, tc := range versionCases {
		got, ok := sanitizeRunningVersion(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("sanitizeRunningVersion(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
		if ok {
			verOK++
		} else {
			verBad++
		}
	}
	if verOK == 0 || verBad == 0 || verOK+verBad != len(versionCases) {
		t.Fatalf("sanitizeRunningVersion observation mismatch: ok=%d bad=%d", verOK, verBad)
	}
}

func TestCheckTargetInitReplacementAndPreservation(t *testing.T) {
	const shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	var hitsA, hitsB atomic.Int32
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitsA.Add(1)
		_, _ = io.WriteString(w, `{"commit":"`+shaA+`","version":"a"}`)
	}))
	defer srvA.Close()
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitsB.Add(1)
		_, _ = io.WriteString(w, `{"commit":"`+shaB+`","version":"b"}`)
	}))
	defer srvB.Close()

	v := NewVerifier(map[string]target{
		"prod:github.com/acme/api": {EndpointURL: srvA.URL, TargetURL: "https://status.acme.test/a"},
	}, srvA.Client())
	prog := Program(v)

	res, err := v.Check(nil, boundsParams("prod", "github.com/acme/api", shaA))
	if err != nil || res.State != wire.DeployStateIn || res.RunningCommit != shaA || res.RunningVersion != "a" {
		t.Fatalf("nil context check = (%+v, %v), want in with a", res, err)
	}
	if hitsA.Load() != 1 || hitsB.Load() != 0 {
		t.Fatalf("initial hits = a:%d b:%d, want 1/0", hitsA.Load(), hitsB.Load())
	}

	initOK, initErr := 0, 0
	initConfig := func(raw json.RawMessage) error {
		_, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: raw}}, nil)
		return err
	}

	cfgB, err := json.Marshal(map[string]string{
		"environment":  "prod",
		"repository":   "github.com/acme/api",
		"endpoint_url": srvB.URL,
		"target_url":   "https://status.acme.test/b",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := initConfig(cfgB); err != nil {
		t.Fatalf("valid Init replacement failed: %v", err)
	}
	initOK++

	res, err = v.Check(context.Background(), boundsParams("prod", "github.com/acme/api", shaA))
	if err != nil || res.State != wire.DeployStateUnknown || res.RunningCommit != shaB || res.RunningVersion != "b" || res.TargetURL != "https://status.acme.test/b" {
		t.Fatalf("check after replacement = (%+v, %v), want unknown with b", res, err)
	}
	if hitsA.Load() != 1 || hitsB.Load() != 1 {
		t.Fatalf("hits after replacement = a:%d b:%d, want 1/1", hitsA.Load(), hitsB.Load())
	}

	badCfg := json.RawMessage(`{"environment":"prod","repository":"github.com/acme/api","endpoint_url":"https://alice:s3cr3t-token@169.254.169.254/health"}`)
	err = initConfig(badCfg)
	assertExtError(t, err, wire.DeployErrorCodeFailed, "endpoint url must not contain credentials")
	if strings.Contains(err.Error(), "s3cr3t-token") || strings.Contains(err.Error(), "169.254.169.254") {
		t.Fatalf("invalid Init error leaked sensitive details: %q", err.Error())
	}
	initErr++

	res, err = v.Check(context.Background(), boundsParams("prod", "github.com/acme/api", shaA))
	if err != nil || res.State != wire.DeployStateUnknown || res.RunningCommit != shaB || res.RunningVersion != "b" {
		t.Fatalf("invalid Init must preserve previous target, got (%+v, %v)", res, err)
	}

	partials := []json.RawMessage{
		json.RawMessage(`{}`),
		json.RawMessage(`{"environment":"prod"}`),
		json.RawMessage(`{"environment":"prod","repository":"github.com/acme/api"}`),
		json.RawMessage(`{"environment":"prod","repository":"github.com/acme/api","endpoint_url":"   "}`),
		json.RawMessage(`{"environment":"   ","repository":"github.com/acme/api","endpoint_url":"https://api.acme.test/health"}`),
	}
	for _, raw := range partials {
		if err := initConfig(raw); err != nil {
			t.Fatalf("partial Init %s failed: %v", raw, err)
		}
		initOK++
	}
	res, err = v.Check(context.Background(), boundsParams("prod", "github.com/acme/api", shaA))
	if err != nil || res.State != wire.DeployStateUnknown || res.RunningCommit != shaB || res.RunningVersion != "b" {
		t.Fatalf("partial Init must preserve previous target, got (%+v, %v)", res, err)
	}
	if hitsA.Load() != 1 || hitsB.Load() != 3 {
		t.Fatalf("final hits = a:%d b:%d, want 1/3", hitsA.Load(), hitsB.Load())
	}
	if initOK != 6 || initErr != 1 {
		t.Fatalf("init observation = ok:%d err:%d, want 6/1", initOK, initErr)
	}
}

type boundsErrorReader struct{ err error }

func (r boundsErrorReader) Read([]byte) (int, error) { return 0, r.err }

type boundsResponseCase struct {
	name          string
	status        int
	body          string
	location      string
	readErr       error
	transportErr  error
	targetURL     string
	targetCommit  string
	wantCode      string
	wantMessage   string
	wantState     wire.DeployState
	wantCommit    string
	wantVersion   string
	wantTarget    string
	wantDetail    string
	wantTransport int
}

func TestCheckResponseContractAndErrorRedaction(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const otherSHA = "fedcba9876543210fedcba9876543210fedcba98"
	secretTransportErr := errors.New("dial https://alice:s3cr3t-token@169.254.169.254 failed at 198.51.100.10")
	secretReadErr := errors.New("read s3cr3t-token 100.100.100.200 failed")

	cases := []boundsResponseCase{
		{name: "empty object", status: 200, body: `{}`, wantCode: "", wantState: wire.DeployStateUnknown, wantTarget: "https://status.acme.test/app", wantDetail: "health payload reported neither commit nor version"},
		{name: "commit only match", status: 200, body: `{"commit":"` + sha + `"}`, wantState: wire.DeployStateIn, wantCommit: sha, wantTarget: "https://status.acme.test/app", wantDetail: "running commit matches target commit"},
		{name: "commit uppercase and padded", status: 200, body: `{"commit":"  ` + strings.ToUpper(sha) + `  "}`, wantState: wire.DeployStateIn, wantCommit: sha, wantTarget: "https://status.acme.test/app", wantDetail: "running commit matches target commit"},
		{name: "commit mismatch", status: 200, body: `{"commit":"` + otherSHA + `","version":"9.9.9"}`, wantState: wire.DeployStateUnknown, wantCommit: otherSHA, wantVersion: "9.9.9", wantTarget: "https://status.acme.test/app", wantDetail: "running commit does not match target commit; exclusion not proven"},
		{name: "version only padded", status: 200, body: `{"version":"  2.0.0  "}`, wantState: wire.DeployStateUnknown, wantVersion: "2.0.0", wantTarget: "https://status.acme.test/app", wantDetail: "health payload omitted commit; exclusion not proven"},
		{name: "short commit with valid version", status: 200, body: `{"commit":"0123456","version":"2.0.0"}`, wantState: wire.DeployStateUnknown, wantVersion: "2.0.0", wantTarget: "https://status.acme.test/app", wantDetail: "health payload commit is not a full 40-character sha; exclusion not proven"},
		{name: "short commit only", status: 200, body: `{"commit":"0123456"}`, wantState: wire.DeployStateUnknown, wantTarget: "https://status.acme.test/app", wantDetail: "health payload commit is not a full 40-character sha; exclusion not proven"},
		{name: "invalid version only", status: 200, body: `{"version":"1.0\nFAKE"}`, wantState: wire.DeployStateUnknown, wantTarget: "https://status.acme.test/app", wantDetail: "health payload version is invalid"},
		{name: "invalid version keeps matching commit", status: 200, body: `{"commit":"` + sha + `","version":"1.0\nFAKE"}`, wantState: wire.DeployStateIn, wantCommit: sha, wantTarget: "https://status.acme.test/app", wantDetail: "running commit matches target commit"},
		{name: "oversized version keeps matching commit", status: 200, body: `{"commit":"` + sha + `","version":"` + strings.Repeat("v", maxVersionRunes+1) + `"}`, wantState: wire.DeployStateIn, wantCommit: sha, wantTarget: "https://status.acme.test/app", wantDetail: "running commit matches target commit"},
		{name: "uppercase target commit matches", status: 200, body: `{"commit":"` + sha + `"}`, targetCommit: strings.ToUpper(sha), wantState: wire.DeployStateIn, wantCommit: sha, wantTarget: "https://status.acme.test/app", wantDetail: "running commit matches target commit"},
		{name: "short target commit", status: 200, body: `{"commit":"` + sha + `"}`, targetCommit: "0123456", wantState: wire.DeployStateUnknown, wantCommit: sha, wantTarget: "https://status.acme.test/app", wantDetail: "target commit is not a full 40-character sha"},
		{name: "non sha target commit", status: 200, body: `{"commit":"` + sha + `"}`, targetCommit: "none", wantState: wire.DeployStateUnknown, wantCommit: sha, wantTarget: "https://status.acme.test/app", wantDetail: "target commit is not a full 40-character sha"},
		{name: "surrounding whitespace json", status: 200, body: " \n\t{\"commit\":\"" + sha + "\"}\t\n ", wantState: wire.DeployStateIn, wantCommit: sha, wantTarget: "https://status.acme.test/app", wantDetail: "running commit matches target commit"},
		{name: "credentialed target url dropped", status: 200, body: `{"commit":"` + sha + `"}`, targetURL: "https://alice:s3cr3t-token@status.acme.test/app", wantState: wire.DeployStateIn, wantCommit: sha, wantDetail: "running commit matches target commit"},
		{name: "http target url dropped", status: 200, body: `{"commit":"` + sha + `"}`, targetURL: "http://status.acme.test/app", wantState: wire.DeployStateIn, wantCommit: sha, wantDetail: "running commit matches target commit"},
		{name: "spa fragment target url kept", status: 200, body: `{"version":"2.4.0"}`, targetURL: "https://status.acme.test/app#/deployments/42", wantState: wire.DeployStateUnknown, wantVersion: "2.4.0", wantTarget: "https://status.acme.test/app#/deployments/42", wantDetail: "health payload omitted commit; exclusion not proven"},
		{name: "unauthorized status", status: 401, body: `{"commit":"` + sha + `"}`, wantCode: wire.DeployErrorCodeNotSignedIn, wantMessage: "endpoint returned 401", wantTransport: 1},
		{name: "forbidden status", status: 403, body: `{"commit":"` + sha + `"}`, wantCode: wire.DeployErrorCodeNotSignedIn, wantMessage: "endpoint returned 403", wantTransport: 1},
		{name: "not found status", status: 404, body: `{"commit":"` + sha + `"}`, wantCode: wire.DeployErrorCodeFailed, wantMessage: "endpoint returned 404", wantTransport: 1},
		{name: "server error status", status: 500, body: `{"commit":"` + sha + `"}`, wantCode: wire.DeployErrorCodeFailed, wantMessage: "endpoint returned 500", wantTransport: 1},
		{name: "no content status", status: 204, body: "", wantCode: wire.DeployErrorCodeFailed, wantMessage: "endpoint returned 204", wantTransport: 1},
		{name: "redirect to metadata refused", status: 302, location: "https://169.254.169.254/latest/meta-data/", wantCode: wire.DeployErrorCodeFailed, wantMessage: "endpoint returned 302", wantTransport: 1},
		{name: "temporary redirect refused", status: 307, location: "https://169.254.169.254/latest/meta-data/", wantCode: wire.DeployErrorCodeFailed, wantMessage: "endpoint returned 307", wantTransport: 1},
		{name: "null json", status: 200, body: "null", wantCode: wire.DeployErrorCodeFailed, wantMessage: "invalid health json", wantTransport: 1},
		{name: "array json", status: 200, body: "[]", wantCode: wire.DeployErrorCodeFailed, wantMessage: "invalid health json", wantTransport: 1},
		{name: "string json", status: 200, body: `"ok"`, wantCode: wire.DeployErrorCodeFailed, wantMessage: "invalid health json", wantTransport: 1},
		{name: "number json", status: 200, body: "123", wantCode: wire.DeployErrorCodeFailed, wantMessage: "invalid health json", wantTransport: 1},
		{name: "wrong field type", status: 200, body: `{"commit":123}`, wantCode: wire.DeployErrorCodeFailed, wantMessage: "invalid health json", wantTransport: 1},
		{name: "truncated json", status: 200, body: `{`, wantCode: wire.DeployErrorCodeFailed, wantMessage: "invalid health json", wantTransport: 1},
		{name: "trailing garbage json", status: 200, body: `{"commit":"` + sha + `"} garbage`, wantCode: wire.DeployErrorCodeFailed, wantMessage: "invalid health json", wantTransport: 1},
		{name: "empty body", status: 200, body: "", wantCode: wire.DeployErrorCodeFailed, wantMessage: "invalid health json", wantTransport: 1},
		{name: "whitespace body", status: 200, body: "   ", wantCode: wire.DeployErrorCodeFailed, wantMessage: "invalid health json", wantTransport: 1},
		{name: "body read error redacted", status: 200, readErr: secretReadErr, wantCode: wire.DeployErrorCodeFailed, wantMessage: "read health body failed", wantTransport: 1},
		{name: "transport error redacted", transportErr: secretTransportErr, wantCode: wire.DeployErrorCodeFailed, wantMessage: "health endpoint unreachable", wantTransport: 1},
		{name: "transport blocked host redacted", transportErr: fmt.Errorf("wrapped s3cr3t-token: %w", errEndpointHostBlocked), wantCode: wire.DeployErrorCodeFailed, wantMessage: "endpoint url host is not allowed", wantTransport: 1},
	}

	counts := map[string]int{}
	responsesClosed, transportErrCases := 0, 0
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var transportCalls atomic.Int32
			var bodyClosed atomic.Bool
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				transportCalls.Add(1)
				if tc.transportErr != nil {
					return nil, tc.transportErr
				}
				var reader io.Reader
				if tc.readErr != nil {
					reader = boundsErrorReader{err: tc.readErr}
				} else {
					reader = strings.NewReader(tc.body)
				}
				header := make(http.Header)
				if tc.location != "" {
					header.Set("Location", tc.location)
				}
				return &http.Response{
					StatusCode: tc.status,
					Status:     fmt.Sprintf("%d %s", tc.status, http.StatusText(tc.status)),
					Header:     header,
					Body:       &closeTrackingBody{ReadCloser: io.NopCloser(reader), closed: &bodyClosed},
					Request:    req,
				}, nil
			})}

			commit := sha
			if tc.targetCommit != "" {
				commit = tc.targetCommit
			}
			tgt := target{EndpointURL: "https://health.acme.test/health", TargetURL: "https://status.acme.test/app"}
			if tc.targetURL != "" {
				tgt.TargetURL = tc.targetURL
			}
			v := NewVerifier(map[string]target{"prod:github.com/acme/api": tgt}, client)
			res, err := v.Check(context.Background(), boundsParams("prod", "github.com/acme/api", commit))
			wantTransport := tc.wantTransport
			if wantTransport == 0 {
				wantTransport = 1
			}
			if got := int(transportCalls.Load()); got != wantTransport {
				t.Fatalf("transport calls = %d, want %d", got, wantTransport)
			}
			if tc.wantCode != "" {
				assertExtError(t, err, tc.wantCode, tc.wantMessage)
				for _, leak := range []string{"s3cr3t-token", "alice", "169.254.169.254", "100.100.100.200", "198.51.100.10", "health.acme.test"} {
					if strings.Contains(err.Error(), leak) {
						t.Fatalf("error message leaked %q: %q", leak, err.Error())
					}
				}
				counts["error_"+tc.wantCode]++
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if res.State != tc.wantState || res.RunningCommit != tc.wantCommit || res.RunningVersion != tc.wantVersion ||
					res.TargetURL != tc.wantTarget || res.Detail != tc.wantDetail {
					t.Fatalf("result = %+v, want state=%q commit=%q version=%q target=%q detail=%q",
						res, tc.wantState, tc.wantCommit, tc.wantVersion, tc.wantTarget, tc.wantDetail)
				}
				assertValidWireResult(t, res)
				if res.CheckedAt.IsZero() || res.CheckedAt.Location() != time.UTC {
					t.Fatalf("result CheckedAt = %v, want non-zero UTC timestamp", res.CheckedAt)
				}
				if res.TargetURL == "" && tc.wantTarget == "" {
					counts["target_dropped"]++
				} else {
					counts["target_kept"]++
				}
				if res.State == wire.DeployStateIn {
					counts["state_in"]++
				} else {
					counts["state_unknown"]++
				}
			}
			if tc.transportErr == nil {
				if !bodyClosed.Load() {
					t.Fatal("response body was not closed")
				}
				responsesClosed++
			} else {
				transportErrCases++
			}
		})
	}

	if responsesClosed != len(cases)-transportErrCases || transportErrCases == 0 {
		t.Fatalf("closed response bodies = %d, want %d (transport errors=%d)", responsesClosed, len(cases)-transportErrCases, transportErrCases)
	}
	for _, key := range []string{
		"state_in", "state_unknown", "target_kept", "target_dropped",
		"error_" + wire.DeployErrorCodeFailed, "error_" + wire.DeployErrorCodeNotSignedIn,
	} {
		if counts[key] == 0 {
			t.Fatalf("anti-vacuity failure: branch %q was not observed (%v)", key, counts)
		}
	}

	t.Run("lookup error is redacted by default client", func(t *testing.T) {
		var dials atomic.Int32
		v := NewVerifier(map[string]target{
			"prod:github.com/acme/api": {EndpointURL: "https://health.acme.test/health"},
		}, nil)
		v.proxyFunc = func(*http.Request) (*url.URL, error) { return nil, nil }
		v.lookupIP = func(context.Context, string) ([]netip.Addr, error) {
			return nil, errors.New("s3cr3t-token resolved 169.254.169.254")
		}
		v.dialRaw = func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			return nil, errors.New("must not dial")
		}
		_, err := v.Check(context.Background(), boundsParams("prod", "github.com/acme/api", sha))
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health endpoint unreachable")
		if dials.Load() != 0 {
			t.Fatalf("lookup error dialed %d time(s)", dials.Load())
		}
		if strings.Contains(err.Error(), "s3cr3t-token") || strings.Contains(err.Error(), "169.254.169.254") {
			t.Fatalf("lookup error leaked details: %q", err.Error())
		}
	})

	t.Run("invalid target url errors are redacted and never reach transport", func(t *testing.T) {
		for _, tc := range []struct {
			url     string
			wantMsg string
		}{
			{url: "https://alice:s3cr3t-token@health.acme.test/health", wantMsg: "endpoint url must not contain credentials"},
			{url: "https://169.254.169.254/latest/meta-data/", wantMsg: "endpoint url host is not allowed"},
			{url: "http://health.acme.test/health", wantMsg: "endpoint url must use https"},
		} {
			var calls atomic.Int32
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				return nil, errors.New("must not run")
			})}
			v := NewVerifier(map[string]target{"prod:github.com/acme/api": {EndpointURL: tc.url}}, client)
			_, err := v.Check(context.Background(), boundsParams("prod", "github.com/acme/api", sha))
			assertExtError(t, err, wire.DeployErrorCodeFailed, tc.wantMsg)
			if calls.Load() != 0 {
				t.Fatalf("invalid endpoint %q reached transport", tc.url)
			}
			for _, leak := range []string{"s3cr3t-token", "alice", "169.254.169.254", "health.acme.test"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("invalid endpoint error leaked %q: %q", leak, err.Error())
				}
			}
		}
	})
}

type boundsContextBody struct {
	ctx     context.Context
	started chan struct{}
	once    sync.Once
	closed  atomic.Bool
}

func (b *boundsContextBody) Read([]byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *boundsContextBody) Close() error {
	b.closed.Store(true)
	return nil
}

type boundsTimeoutError struct{}

func (boundsTimeoutError) Error() string   { return "timeout s3cr3t-token 169.254.169.254" }
func (boundsTimeoutError) Timeout() bool   { return true }
func (boundsTimeoutError) Temporary() bool { return true }

func TestCheckCancellationAndTimeoutClassification(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	observed := map[string]int{}

	t.Run("nil context uses background", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"commit":"`+sha+`","version":"1.0.0"}`)
		}))
		defer srv.Close()
		v := NewVerifier(map[string]target{"prod:github.com/acme/api": {EndpointURL: srv.URL}}, srv.Client())
		res, err := v.Check(nil, boundsParams("prod", "github.com/acme/api", sha))
		if err != nil || res.State != wire.DeployStateIn || res.RunningCommit != sha {
			t.Fatalf("nil context check = (%+v, %v)", res, err)
		}
		observed["nil_context"]++
	})

	t.Run("expired deadline fails fast without transport", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		var calls atomic.Int32
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return nil, errors.New("must not run")
		})}
		v := NewVerifier(map[string]target{"prod:github.com/acme/api": {EndpointURL: "https://health.acme.test/health"}}, client)
		_, err := v.Check(ctx, boundsParams("prod", "github.com/acme/api", sha))
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health endpoint timed out")
		if calls.Load() != 0 {
			t.Fatalf("expired context reached transport %d time(s)", calls.Load())
		}
		observed["expired_deadline"]++
	})

	t.Run("parent cancellation during body read propagates and closes body", func(t *testing.T) {
		started := make(chan struct{})
		var bodyRef atomic.Pointer[boundsContextBody]
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body := &boundsContextBody{ctx: req.Context(), started: started}
			bodyRef.Store(body)
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     make(http.Header),
				Body:       body,
				Request:    req,
			}, nil
		})}
		v := NewVerifier(map[string]target{"prod:github.com/acme/api": {EndpointURL: "https://health.acme.test/health"}}, client)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		type checkResult struct {
			res wire.DeployCheckResult
			err error
		}
		resultCh := make(chan checkResult, 1)
		go func() {
			res, err := v.Check(ctx, boundsParams("prod", "github.com/acme/api", sha))
			resultCh <- checkResult{res: res, err: err}
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("body read never started")
		}
		cancel()
		var got checkResult
		select {
		case got = <-resultCh:
		case <-time.After(2 * time.Second):
			t.Fatal("check did not return after cancellation")
		}
		assertExtError(t, got.err, wire.DeployErrorCodeFailed, "health check canceled")
		if got.res.State != "" {
			t.Fatalf("canceled check returned state %q", got.res.State)
		}
		if body := bodyRef.Load(); body == nil || !body.closed.Load() {
			t.Fatal("response body was not closed after cancellation")
		}
		observed["canceled_body"]++
	})

	t.Run("transport timeout error classified as timeout without leaking", func(t *testing.T) {
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, boundsTimeoutError{}
		})}
		v := NewVerifier(map[string]target{"prod:github.com/acme/api": {EndpointURL: "https://health.acme.test/health"}}, client)
		_, err := v.Check(context.Background(), boundsParams("prod", "github.com/acme/api", sha))
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health endpoint timed out")
		if strings.Contains(err.Error(), "s3cr3t-token") || strings.Contains(err.Error(), "169.254.169.254") {
			t.Fatalf("timeout error leaked details: %q", err.Error())
		}
		observed["transport_timeout"]++
	})

	t.Run("wrapped deadline error classified as timeout", func(t *testing.T) {
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("wrapped: %w", context.DeadlineExceeded)
		})}
		v := NewVerifier(map[string]target{"prod:github.com/acme/api": {EndpointURL: "https://health.acme.test/health"}}, client)
		_, err := v.Check(context.Background(), boundsParams("prod", "github.com/acme/api", sha))
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health endpoint timed out")
		observed["wrapped_deadline"]++
	})

	for _, key := range []string{"nil_context", "expired_deadline", "canceled_body", "transport_timeout", "wrapped_deadline"} {
		if observed[key] == 0 {
			t.Fatalf("anti-vacuity failure: branch %q not observed", key)
		}
	}
}

func TestVerifierConcurrentCheckAndInit(t *testing.T) {
	const shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	t.Run("concurrent same target checks share client safely", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			_, _ = io.WriteString(w, `{"commit":"`+shaA+`","version":"a"}`)
		}))
		defer srv.Close()

		v := NewVerifier(map[string]target{
			"prod:github.com/acme/api": {EndpointURL: srv.URL, TargetURL: "https://status.acme.test/a"},
		}, srv.Client())

		const (
			workers    = 8
			iterations = 16
		)
		var (
			wg         sync.WaitGroup
			validCount atomic.Int32
			errCh      = make(chan string, workers)
		)
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range iterations {
					res, err := v.Check(context.Background(), boundsParams("prod", "github.com/acme/api", shaA))
					if err != nil {
						errCh <- "check failed: " + err.Error()
						return
					}
					if res.State != wire.DeployStateIn || res.RunningCommit != shaA || res.RunningVersion != "a" {
						errCh <- "unexpected result"
						return
					}
					if msg := validateWireInvariants(res, shaA); msg != "" {
						errCh <- msg
						return
					}
					validCount.Add(1)
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for msg := range errCh {
			t.Fatal(msg)
		}
		want := int32(workers * iterations)
		if validCount.Load() != want {
			t.Fatalf("valid concurrent checks = %d, want %d", validCount.Load(), want)
		}
		if hits.Load() != want {
			t.Fatalf("server hits = %d, want %d", hits.Load(), want)
		}
	})

	t.Run("zero value lazy client init races with concurrent checks and init updates", func(t *testing.T) {
		var hitsA, hitsB atomic.Int32
		srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hitsA.Add(1)
			_, _ = io.WriteString(w, `{"commit":"`+shaA+`","version":"a"}`)
		}))
		defer srvA.Close()
		srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hitsB.Add(1)
			_, _ = io.WriteString(w, `{"commit":"`+shaB+`","version":"b"}`)
		}))
		defer srvB.Close()

		var zero Verifier
		prog := Program(&zero)
		initCfg := func(srvURL, version string) error {
			raw, err := json.Marshal(map[string]string{
				"environment":  "prod",
				"repository":   "github.com/acme/api",
				"endpoint_url": srvURL,
				"target_url":   "https://status.acme.test/" + version,
			})
			if err != nil {
				return err
			}
			_, err = prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: raw}}, nil)
			return err
		}
		if err := initCfg(srvA.URL, "a"); err != nil {
			t.Fatalf("initial Init failed: %v", err)
		}

		const (
			workers    = 8
			iterations = 12
		)
		var (
			wg          sync.WaitGroup
			initOK      atomic.Int32
			checkCount  atomic.Int32
			missingSeen atomic.Int32
			errCh       = make(chan string, workers*4)
		)
		for w := range workers {
			wg.Add(1)
			go func(workerID int) {
				defer wg.Done()
				for step := range iterations {
					if step%3 == 0 {
						url, version := srvA.URL, "a"
						if (workerID+step)%2 == 1 {
							url, version = srvB.URL, "b"
						}
						if err := initCfg(url, version); err != nil {
							errCh <- "concurrent Init failed: " + err.Error()
							return
						}
						initOK.Add(1)
					}
					res, err := zero.Check(context.Background(), boundsParams("prod", "github.com/acme/api", shaA))
					if err != nil {
						errCh <- "concurrent Check failed: " + err.Error()
						return
					}
					switch res.State {
					case wire.DeployStateIn:
						if res.RunningCommit != shaA || res.RunningVersion != "a" {
							errCh <- "in state with wrong running identity"
							return
						}
					case wire.DeployStateUnknown:
						if res.RunningCommit != shaB || res.RunningVersion != "b" {
							errCh <- "unknown state with wrong running identity"
							return
						}
					default:
						errCh <- "unexpected state: " + string(res.State)
						return
					}
					if msg := validateWireInvariants(res, shaA); msg != "" {
						errCh <- msg
						return
					}
					checkCount.Add(1)

					if step%4 == 0 {
						missing, err := zero.Check(context.Background(), boundsParams("prod", "github.com/acme/missing", shaA))
						if err != nil || missing.State != wire.DeployStateUnverified {
							errCh <- "missing target did not return unverified"
							return
						}
						missingSeen.Add(1)
					}
				}
			}(w)
		}
		wg.Wait()
		close(errCh)
		for msg := range errCh {
			t.Fatal(msg)
		}

		wantChecks := int32(workers * iterations)
		wantMissing := int32(workers * 3)
		wantInit := int32(workers * 4)
		if checkCount.Load() != wantChecks || missingSeen.Load() != wantMissing || initOK.Load() != wantInit {
			t.Fatalf("concurrency observations = checks:%d/%d missing:%d/%d init:%d/%d",
				checkCount.Load(), wantChecks, missingSeen.Load(), wantMissing, initOK.Load(), wantInit)
		}
		if hitsA.Load() == 0 || hitsB.Load() == 0 {
			t.Fatalf("concurrent endpoints were not both exercised: a=%d b=%d", hitsA.Load(), hitsB.Load())
		}
	})
}

func TestNewVerifierClientCopyAndRedirectPolicy(t *testing.T) {
	base := &http.Client{}
	v := NewVerifier(nil, base)
	if base.CheckRedirect != nil {
		t.Fatal("NewVerifier mutated caller CheckRedirect")
	}
	if v.client == base {
		t.Fatal("NewVerifier must copy a client without CheckRedirect")
	}
	if v.client.CheckRedirect == nil {
		t.Fatal("copied client is missing no-redirect policy")
	}
	if err := v.client.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}

	defaultClient := NewVerifier(nil, nil).client
	if defaultClient.Timeout <= 0 || defaultClient.CheckRedirect == nil {
		t.Fatalf("default client missing timeout or redirect policy: timeout=%v", defaultClient.Timeout)
	}
	tr, ok := defaultClient.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("default transport type = %T, want *http.Transport", defaultClient.Transport)
	}
	if tr.DialContext == nil || tr.Proxy == nil || tr.ResponseHeaderTimeout <= 0 || tr.TLSHandshakeTimeout <= 0 || tr.IdleConnTimeout <= 0 {
		t.Fatalf("default transport missing bounded settings: %+v", tr)
	}
}
