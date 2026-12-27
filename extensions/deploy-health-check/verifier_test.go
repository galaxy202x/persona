package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func assertExtError(t *testing.T, err error, wantCode, wantMessage string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected *ext.Error (%q / %q), got nil", wantCode, wantMessage)
	}
	var extErr *ext.Error
	if !errors.As(err, &extErr) {
		t.Fatalf("expected *ext.Error, got %T: %v", err, err)
	}
	if extErr.Code != wantCode {
		t.Fatalf("error code = %q, want %q (message=%q)", extErr.Code, wantCode, extErr.Message)
	}
	if wantMessage != "" && extErr.Message != wantMessage {
		t.Fatalf("error message = %q, want %q", extErr.Message, wantMessage)
	}
}

func assertValidWireResult(t *testing.T, res wire.DeployCheckResult) {
	t.Helper()
	if !res.State.Valid() {
		t.Fatalf("invalid state: %q", res.State)
	}
	if res.RunningCommit != "" && !isFullCommitSHA(res.RunningCommit) {
		t.Fatalf("invalid running_commit: %q", res.RunningCommit)
	}
	if strings.ContainsFunc(res.RunningVersion, unicode.IsControl) || utf8.RuneCountInString(res.RunningVersion) > maxVersionRunes {
		t.Fatalf("invalid running_version: %q", res.RunningVersion)
	}
	if res.TargetURL != "" {
		if !strings.HasPrefix(res.TargetURL, "https://") || len(res.TargetURL) > maxURLBytes || strings.ContainsFunc(res.TargetURL, unicode.IsControl) {
			t.Fatalf("unsafe target_url: %q", res.TargetURL)
		}
		if u, err := url.Parse(res.TargetURL); err != nil || u.User != nil {
			t.Fatalf("target_url contains userinfo or failed parse: %q (%v)", res.TargetURL, err)
		}
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	if err := wire.ValidateJSON("DeployCheckResult", raw); err != nil {
		t.Fatalf("wire schema validation failed: %v (%s)", err, raw)
	}
}

func TestTimeoutCancellationAndBodyBounds(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"

	t.Run("canceled context fails fast without dialing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		var dialed atomic.Bool
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				dialed.Store(true)
				return nil, errors.New("must not run")
			}),
		}
		v := NewVerifier(map[string]target{
			"prod:github.com/acme/api": {EndpointURL: "https://api.acme.test/health"},
		}, client)

		_, err := v.Check(ctx, wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/unknown",
			Commit:       sha,
		})
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health check canceled")

		_, err = v.Check(ctx, wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health check canceled")
		if dialed.Load() {
			t.Fatal("canceled context must not reach transport")
		}
	})

	t.Run("expired context fails fast with timeout message", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		v := NewVerifier(nil, nil)
		_, err := v.Check(ctx, wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/unknown",
			Commit:       sha,
		})
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health endpoint timed out")
	})

	t.Run("injected client without Timeout is bounded by fallback deadline", func(t *testing.T) {
		reqStarted := make(chan struct{})
		reqDone := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			close(reqStarted)
			<-r.Context().Done()
			close(reqDone)
		}))
		defer srv.Close()

		// srv.Client() has Timeout == 0.
		v := NewVerifier(map[string]target{
			"prod:github.com/acme/api": {EndpointURL: srv.URL},
		}, srv.Client())
		v.fallbackTimeout = 40 * time.Millisecond

		_, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health endpoint timed out")
		<-reqStarted
		select {
		case <-reqDone:
		case <-time.After(2 * time.Second):
			t.Fatal("server request context was not canceled on fallback timeout")
		}
	})

	t.Run("response body exact bound succeeds and bound+1 fails while closing body", func(t *testing.T) {
		prefix := `{"commit":"` + sha + `","version":"1.2.3"}`
		exactBody := prefix + strings.Repeat(" ", maxResponseBytes-len(prefix))
		oversizedBody := exactBody + " "

		var mode atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if mode.Load() == 0 {
				_, _ = io.WriteString(w, exactBody)
			} else {
				_, _ = io.WriteString(w, oversizedBody)
			}
		}))
		defer srv.Close()

		var bodyClosed atomic.Bool
		client := &http.Client{
			Transport: &closeTrackingTransport{base: srv.Client().Transport, closed: &bodyClosed},
		}
		v := NewVerifier(map[string]target{
			"prod:github.com/acme/api": {EndpointURL: srv.URL},
		}, client)

		res, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		if err != nil || res.State != wire.DeployStateIn {
			t.Fatalf("exact maxResponseBytes payload must succeed, got res=%+v err=%v", res, err)
		}
		if !bodyClosed.Load() {
			t.Fatal("response body not closed on exact-size response")
		}
		assertValidWireResult(t, res)

		bodyClosed.Store(false)
		mode.Store(1)
		_, err = v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health response body too large")
		if !bodyClosed.Load() {
			t.Fatal("response body not closed on oversized response")
		}
	})

	t.Run("mid-body stall times out cleanly and closes response body", func(t *testing.T) {
		bodyStarted := make(chan struct{})
		bodyDone := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"commit":"`)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(bodyStarted)
			<-r.Context().Done()
			close(bodyDone)
		}))
		defer srv.Close()

		var bodyClosed atomic.Bool
		client := &http.Client{
			Transport: &closeTrackingTransport{base: srv.Client().Transport, closed: &bodyClosed},
		}
		v := NewVerifier(map[string]target{
			"prod:github.com/acme/api": {EndpointURL: srv.URL},
		}, client)
		v.fallbackTimeout = 40 * time.Millisecond

		_, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health endpoint timed out")
		<-bodyStarted
		if !bodyClosed.Load() {
			t.Fatal("response body was not closed after mid-body timeout")
		}
		select {
		case <-bodyDone:
		case <-time.After(2 * time.Second):
			t.Fatal("server handler context was not canceled after mid-body timeout")
		}
	})
}

func TestProtocolContractWireSchemaAndTargetIsolation(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"

	t.Run("non-object JSON payloads rejected as invalid health json", func(t *testing.T) {
		for _, payload := range []string{"", "   ", "null", " null \n", "[]", `"ok"`, "123", `{"commit":123}`} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, payload)
			}))
			v := NewVerifier(map[string]target{
				"prod:github.com/acme/api": {EndpointURL: srv.URL},
			}, srv.Client())
			_, err := v.Check(context.Background(), wire.DeployCheckParams{
				Contribution: contributionID,
				Environment:  "prod",
				Repository:   "github.com/acme/api",
				Commit:       sha,
			})
			srv.Close()
			assertExtError(t, err, wire.DeployErrorCodeFailed, "invalid health json")
		}
	})

	t.Run("HTTP 401/403 map to not_signed_in and 5xx map to failed", func(t *testing.T) {
		for _, tc := range []struct {
			status int
			code   string
		}{
			{http.StatusUnauthorized, wire.DeployErrorCodeNotSignedIn},
			{http.StatusForbidden, wire.DeployErrorCodeNotSignedIn},
			{http.StatusInternalServerError, wire.DeployErrorCodeFailed},
			{http.StatusNotFound, wire.DeployErrorCodeFailed},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			}))
			v := NewVerifier(map[string]target{
				"prod:github.com/acme/api": {EndpointURL: srv.URL},
			}, srv.Client())
			_, err := v.Check(context.Background(), wire.DeployCheckParams{
				Contribution: contributionID,
				Environment:  "prod",
				Repository:   "github.com/acme/api",
				Commit:       sha,
			})
			srv.Close()
			assertExtError(t, err, tc.code, "")
		}
	})

	t.Run("invalid running_version and target_url are sanitized to preserve wire validity", func(t *testing.T) {
		cases := []struct {
			name        string
			body        string
			targetURL   string
			commit      string
			wantState   wire.DeployState
			wantCommit  string
			wantVersion string
			wantTarget  string
			wantDetail  string
		}{
			{
				name:        "valid commit with oversized control version keeps in state",
				body:        `{"commit":"` + sha + `","version":"` + strings.Repeat("v", 200) + `\r\n\u001b[31m"}`,
				targetURL:   "https://alice:s3cr3t-token@dash.acme.test/deploy",
				commit:      sha,
				wantState:   wire.DeployStateIn,
				wantCommit:  sha,
				wantVersion: "",
				wantTarget:  "",
				wantDetail:  "running commit matches target commit",
			},
			{
				name:        "only invalid control version fails closed to unknown",
				body:        `{"commit":"","version":"1.0\r\nFAKE"}`,
				targetURL:   "javascript:alert(1)",
				commit:      sha,
				wantState:   wire.DeployStateUnknown,
				wantCommit:  "",
				wantVersion: "",
				wantTarget:  "",
				wantDetail:  "health payload version is invalid",
			},
			{
				name:        "valid version without commit preserves https SPA fragment target_url",
				body:        `{"version":"2.4.0"}`,
				targetURL:   "https://status.acme.test/app#/deployments/42",
				commit:      sha,
				wantState:   wire.DeployStateUnknown,
				wantCommit:  "",
				wantVersion: "2.4.0",
				wantTarget:  "https://status.acme.test/app#/deployments/42",
				wantDetail:  "health payload omitted commit; exclusion not proven",
			},
			{
				name:        "non-40-char target commit reports explicit detail",
				body:        `{"commit":"` + sha + `","version":"2.4.0"}`,
				targetURL:   "http://insecure.acme.test/dash",
				commit:      "0123456",
				wantState:   wire.DeployStateUnknown,
				wantCommit:  sha,
				wantVersion: "2.4.0",
				wantTarget:  "",
				wantDetail:  "target commit is not a full 40-character sha",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, tc.body)
				}))
				defer srv.Close()

				v := NewVerifier(map[string]target{
					"prod:github.com/acme/api": {EndpointURL: srv.URL, TargetURL: tc.targetURL},
				}, srv.Client())
				res, err := v.Check(context.Background(), wire.DeployCheckParams{
					Contribution: contributionID,
					Environment:  "prod",
					Repository:   "github.com/acme/api",
					Commit:       tc.commit,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if res.State != tc.wantState || res.RunningCommit != tc.wantCommit ||
					res.RunningVersion != tc.wantVersion || res.TargetURL != tc.wantTarget ||
					res.Detail != tc.wantDetail {
					t.Fatalf("got %+v, want state=%q commit=%q version=%q target=%q detail=%q",
						res, tc.wantState, tc.wantCommit, tc.wantVersion, tc.wantTarget, tc.wantDetail)
				}
				assertValidWireResult(t, res)
			})
		}
	})

	t.Run("parameter validation, key isolation, deterministic normalization, and zero-value safety", func(t *testing.T) {
		srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"commit":"` + sha + `","version":"canonical"}`))
		}))
		defer srvA.Close()

		srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"commit":"` + sha + `","version":"duplicate"}`))
		}))
		defer srvB.Close()

		// Repeated runs verify canonical key deterministically wins over padded/mixed-case duplicate.
		for range 10 {
			v := NewVerifier(map[string]target{
				" Prod : GitHub.com/acme/api ": {EndpointURL: srvB.URL},
				"prod:github.com/acme/api":     {EndpointURL: srvA.URL},
			}, srvA.Client())
			res, err := v.Check(context.Background(), wire.DeployCheckParams{
				Contribution: contributionID,
				Environment:  "prod",
				Repository:   "github.com/acme/api",
				Commit:       sha,
			})
			if err != nil || res.RunningVersion != "canonical" {
				t.Fatalf("expected deterministic canonical target, got res=%+v err=%v", res, err)
			}
		}

		v := NewVerifier(map[string]target{
			"prod:a:b/c": {EndpointURL: srvA.URL},
		}, srvA.Client())
		_, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod:a",
			Repository:   "b/c",
			Commit:       sha,
		})
		assertExtError(t, err, wire.DeployErrorCodeFailed, "invalid or reserved deployment environment")

		_, err = v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "local_hub",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		assertExtError(t, err, wire.DeployErrorCodeFailed, "invalid or reserved deployment environment")

		for _, badRepo := range []string{"", "no-slash", "github.com/acme/../secret", "github.com//api", "github.com/acme/api/", "github.com/acme/api\r\n", "github.com/" + strings.Repeat("a", maxRepoBytes)} {
			_, err = v.Check(context.Background(), wire.DeployCheckParams{
				Contribution: contributionID,
				Environment:  "prod",
				Repository:   badRepo,
				Commit:       sha,
			})
			assertExtError(t, err, wire.DeployErrorCodeFailed, "invalid repository")
		}

		_, err = v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: wire.DeploymentVerifierContributionID("evil\r\ns3cr3t-token"),
			Environment:  "prod",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		assertExtError(t, err, wire.ErrorCodeNoContribution, "unknown deployment verifier contribution")
		if strings.Contains(err.Error(), "s3cr3t-token") {
			t.Fatalf("contribution error leaked untrusted input: %q", err.Error())
		}

		// Zero-value Verifier must not panic on Check or Init.
		var zero Verifier
		res, err := zero.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		if err != nil || res.State != wire.DeployStateUnverified {
			t.Fatalf("zero-value Check failed: res=%+v err=%v", res, err)
		}
		assertValidWireResult(t, res)

		prog := Program(&zero)
		cfgJSON, _ := json.Marshal(map[string]string{
			"environment":  "prod",
			"repository":   "github.com/acme/api",
			"endpoint_url": srvA.URL,
		})
		if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: cfgJSON}}, nil); err != nil {
			t.Fatalf("zero-value Init failed: %v", err)
		}
	})

	t.Run("Init rejects malformed JSON and invalid full target configs while tolerating partial configs", func(t *testing.T) {
		prog := Program(NewVerifier(nil, nil))
		for _, raw := range []string{
			`{"endpoint_url":123}`,
			`{"environment":"local_hub","repository":"github.com/acme/api","endpoint_url":"https://api.acme.test/health"}`,
			`{"environment":"prod","repository":"github.com/../escape","endpoint_url":"https://api.acme.test/health"}`,
			`{"environment":"prod","repository":"github.com/acme/api","endpoint_url":"http://prod.acme.test/health"}`,
			`{"environment":"prod","repository":"github.com/acme/api","endpoint_url":"https://user:pass@prod.acme.test/health"}`,
			`{"environment":"prod","repository":"github.com/acme/api","endpoint_url":"https://169.254.169.254/latest/meta-data/"}`,
			`{"environment":"prod","repository":"github.com/acme/api","endpoint_url":"https://api.acme.test/health\r\n"}`,
		} {
			if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(raw)}}, nil); err == nil {
				t.Errorf("Init must reject invalid config %s", raw)
			}
		}

		for _, okRaw := range []string{`{}`, `{"environment":"prod"}`, `{"environment":"prod","repository":"github.com/acme/api"}`} {
			if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(okRaw)}}, nil); err != nil {
				t.Errorf("Init must accept empty/partial config %s, got %v", okRaw, err)
			}
		}
	})
}

// TestVerifierConcurrentSeededProperty exercises bounded concurrent Check and Init
// interleavings across a seeded randomized workload and checks wire-schema,
// credential-redaction, SSRF fail-closed, and anti-vacuity invariants.
func TestVerifierConcurrentSeededProperty(t *testing.T) {
	const (
		seed       = int64(20261227)
		workers    = 6
		opsPerWork = 40
		matchSHA   = "0123456789abcdef0123456789abcdef01234567"
		otherSHA   = "fedcba9876543210fedcba9876543210fedcba98"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/in":
			_, _ = w.Write([]byte(`{"commit":"` + matchSHA + `","version":"1.0.0"}`))
		case "/other":
			_, _ = w.Write([]byte(`{"commit":"` + otherSHA + `","version":"1.0.1"}`))
		case "/dirty-version":
			_, _ = w.Write([]byte(`{"commit":"` + matchSHA + `","version":"` + strings.Repeat("v", 160) + `\r\n"}`))
		case "/oversized":
			_, _ = w.Write([]byte(`{"commit":"` + matchSHA + `"}` + strings.Repeat(" ", maxResponseBytes)))
		case "/null":
			_, _ = w.Write([]byte(`null`))
		case "/redirect":
			w.Header().Set("Location", "https://evil.acme.test/health")
			w.WriteHeader(http.StatusFound)
		case "/unauth":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	v := NewVerifier(map[string]target{
		"prod:github.com/acme/in":       {EndpointURL: srv.URL + "/in", TargetURL: "https://status.acme.test/in"},
		"prod:github.com/acme/other":    {EndpointURL: srv.URL + "/other", TargetURL: "https://alice:s3cr3t-token@status.acme.test/other"},
		"prod:github.com/acme/dirty":    {EndpointURL: srv.URL + "/dirty-version", TargetURL: "javascript:alert(1)"},
		"prod:github.com/acme/oversize": {EndpointURL: srv.URL + "/oversized"},
		"prod:github.com/acme/null":     {EndpointURL: srv.URL + "/null"},
		"prod:github.com/acme/redirect": {EndpointURL: srv.URL + "/redirect"},
		"prod:github.com/acme/unauth":   {EndpointURL: srv.URL + "/unauth"},
		"prod:github.com/acme/blocked":  {EndpointURL: "https://169.254.169.254/latest/meta-data/"},
		"prod:github.com/acme/creds":    {EndpointURL: "https://alice:s3cr3t-token@api.acme.test/health"},
		"staging:github.com/acme/dyn":   {EndpointURL: srv.URL + "/in"},
	}, srv.Client())
	prog := Program(v)

	var (
		hitIn          atomic.Int64
		hitUnknown     atomic.Int64
		hitUnverified  atomic.Int64
		hitOversized   atomic.Int64
		hitInvalidJSON atomic.Int64
		hitRedirect    atomic.Int64
		hitUnauth      atomic.Int64
		hitBlocked     atomic.Int64
		hitCanceled    atomic.Int64
		hitInitOK      atomic.Int64
		hitInitErr     atomic.Int64
	)

	var wg sync.WaitGroup
	errCh := make(chan string, workers*opsPerWork)

	for w := range workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed + int64(workerID)*997))
			for step := range opsPerWork {
				// Ensure deterministic coverage of every action class in early steps, then randomized mix.
				op := step
				if step >= 12 {
					op = rng.Intn(12)
				}
				switch op {
				case 0: // in
					res, err := v.Check(context.Background(), wire.DeployCheckParams{
						Contribution: contributionID, Environment: "prod", Repository: "github.com/acme/in", Commit: matchSHA,
					})
					if err != nil || res.State != wire.DeployStateIn || res.RunningCommit != matchSHA {
						errCh <- "expected DeployStateIn for /in"
						return
					}
					if err := validateWireInvariants(res, matchSHA); err != "" {
						errCh <- err
						return
					}
					hitIn.Add(1)
				case 1: // unknown (mismatch + stripped credentialed target_url)
					res, err := v.Check(context.Background(), wire.DeployCheckParams{
						Contribution: contributionID, Environment: "prod", Repository: "github.com/acme/other", Commit: matchSHA,
					})
					if err != nil || res.State != wire.DeployStateUnknown || res.TargetURL != "" {
						errCh <- "expected sanitized DeployStateUnknown for /other"
						return
					}
					if err := validateWireInvariants(res, matchSHA); err != "" {
						errCh <- err
						return
					}
					hitUnknown.Add(1)
				case 2: // dirty version with matching commit must stay schema-valid in
					res, err := v.Check(context.Background(), wire.DeployCheckParams{
						Contribution: contributionID, Environment: "prod", Repository: "github.com/acme/dirty", Commit: matchSHA,
					})
					if err != nil || res.State != wire.DeployStateIn || res.RunningVersion != "" || res.TargetURL != "" {
						errCh <- "expected sanitized DeployStateIn for /dirty-version"
						return
					}
					if err := validateWireInvariants(res, matchSHA); err != "" {
						errCh <- err
						return
					}
					hitIn.Add(1)
				case 3: // unverified
					res, err := v.Check(context.Background(), wire.DeployCheckParams{
						Contribution: contributionID, Environment: "prod", Repository: "github.com/acme/missing", Commit: matchSHA,
					})
					if err != nil || res.State != wire.DeployStateUnverified {
						errCh <- "expected DeployStateUnverified"
						return
					}
					if err := validateWireInvariants(res, matchSHA); err != "" {
						errCh <- err
						return
					}
					hitUnverified.Add(1)
				case 4: // oversized body
					_, err := v.Check(context.Background(), wire.DeployCheckParams{
						Contribution: contributionID, Environment: "prod", Repository: "github.com/acme/oversize", Commit: matchSHA,
					})
					if msg := validateRedactedExtError(err, wire.DeployErrorCodeFailed, "health response body too large"); msg != "" {
						errCh <- msg
						return
					}
					hitOversized.Add(1)
				case 5: // JSON null
					_, err := v.Check(context.Background(), wire.DeployCheckParams{
						Contribution: contributionID, Environment: "prod", Repository: "github.com/acme/null", Commit: matchSHA,
					})
					if msg := validateRedactedExtError(err, wire.DeployErrorCodeFailed, "invalid health json"); msg != "" {
						errCh <- msg
						return
					}
					hitInvalidJSON.Add(1)
				case 6: // redirect refused
					_, err := v.Check(context.Background(), wire.DeployCheckParams{
						Contribution: contributionID, Environment: "prod", Repository: "github.com/acme/redirect", Commit: matchSHA,
					})
					if msg := validateRedactedExtError(err, wire.DeployErrorCodeFailed, "endpoint returned 302"); msg != "" {
						errCh <- msg
						return
					}
					hitRedirect.Add(1)
				case 7: // unauthorized
					_, err := v.Check(context.Background(), wire.DeployCheckParams{
						Contribution: contributionID, Environment: "prod", Repository: "github.com/acme/unauth", Commit: matchSHA,
					})
					if msg := validateRedactedExtError(err, wire.DeployErrorCodeNotSignedIn, "endpoint returned 401"); msg != "" {
						errCh <- msg
						return
					}
					hitUnauth.Add(1)
				case 8: // SSRF / credential URL blocked without leaks
					repo := "github.com/acme/blocked"
					wantMsg := "endpoint url host is not allowed"
					if rng.Intn(2) == 1 {
						repo = "github.com/acme/creds"
						wantMsg = "endpoint url must not contain credentials"
					}
					_, err := v.Check(context.Background(), wire.DeployCheckParams{
						Contribution: contributionID, Environment: "prod", Repository: repo, Commit: matchSHA,
					})
					if msg := validateRedactedExtError(err, wire.DeployErrorCodeFailed, wantMsg); msg != "" {
						errCh <- msg
						return
					}
					hitBlocked.Add(1)
				case 9: // canceled context
					ctx, cancel := context.WithCancel(context.Background())
					cancel()
					_, err := v.Check(ctx, wire.DeployCheckParams{
						Contribution: contributionID, Environment: "prod", Repository: "github.com/acme/in", Commit: matchSHA,
					})
					if msg := validateRedactedExtError(err, wire.DeployErrorCodeFailed, "health check canceled"); msg != "" {
						errCh <- msg
						return
					}
					hitCanceled.Add(1)
				case 10: // concurrent valid Init update + read
					path := "/in"
					if rng.Intn(2) == 1 {
						path = "/other"
					}
					cfgRaw, _ := json.Marshal(map[string]string{
						"environment":  "staging",
						"repository":   "github.com/acme/dyn",
						"endpoint_url": srv.URL + path,
						"target_url":   "https://status.acme.test/staging",
					})
					if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: cfgRaw}}, nil); err != nil {
						errCh <- "valid concurrent Init failed: " + err.Error()
						return
					}
					res, err := v.Check(context.Background(), wire.DeployCheckParams{
						Contribution: contributionID, Environment: "staging", Repository: "github.com/acme/dyn", Commit: matchSHA,
					})
					if err != nil {
						errCh <- "concurrent Check after Init failed: " + err.Error()
						return
					}
					if err := validateWireInvariants(res, matchSHA); err != "" {
						errCh <- err
						return
					}
					hitInitOK.Add(1)
				case 11: // concurrent invalid Init rejected cleanly
					badCfg := json.RawMessage(`{"environment":"staging","repository":"github.com/acme/dyn","endpoint_url":"https://alice:s3cr3t-token@169.254.169.254/health"}`)
					_, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: badCfg}}, nil)
					if msg := validateRedactedExtError(err, wire.DeployErrorCodeFailed, "endpoint url must not contain credentials"); msg != "" {
						errCh <- msg
						return
					}
					hitInitErr.Add(1)
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}

	// Anti-vacuity gates: prove every branch was actually exercised under concurrency.
	checks := map[string]int64{
		"in":           hitIn.Load(),
		"unknown":      hitUnknown.Load(),
		"unverified":   hitUnverified.Load(),
		"oversized":    hitOversized.Load(),
		"invalid_json": hitInvalidJSON.Load(),
		"redirect":     hitRedirect.Load(),
		"not_signed":   hitUnauth.Load(),
		"blocked":      hitBlocked.Load(),
		"canceled":     hitCanceled.Load(),
		"init_ok":      hitInitOK.Load(),
		"init_err":     hitInitErr.Load(),
	}
	for name, count := range checks {
		if count < int64(workers) {
			t.Fatalf("anti-vacuity failure: branch %q hit %d times, want >= %d", name, count, workers)
		}
	}
}

func validateWireInvariants(res wire.DeployCheckResult, targetCommit string) string {
	if !res.State.Valid() {
		return "invalid deploy state"
	}
	if res.State == wire.DeployStateIn && res.RunningCommit != targetCommit {
		return "DeployStateIn without matching full running_commit"
	}
	if res.RunningCommit != "" && !isFullCommitSHA(res.RunningCommit) {
		return "non-40-char running_commit emitted"
	}
	if strings.ContainsFunc(res.RunningVersion, unicode.IsControl) || utf8.RuneCountInString(res.RunningVersion) > maxVersionRunes {
		return "invalid running_version emitted"
	}
	if res.TargetURL != "" {
		if !strings.HasPrefix(res.TargetURL, "https://") || strings.Contains(res.TargetURL, "s3cr3t-token") || strings.ContainsFunc(res.TargetURL, unicode.IsControl) {
			return "unsafe target_url emitted"
		}
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return "marshal DeployCheckResult failed: " + err.Error()
	}
	if err := wire.ValidateJSON("DeployCheckResult", raw); err != nil {
		return "wire.ValidateJSON failed: " + err.Error()
	}
	return ""
}

func validateRedactedExtError(err error, wantCode, wantMessage string) string {
	if err == nil {
		return "expected error, got nil"
	}
	var extErr *ext.Error
	if !errors.As(err, &extErr) {
		return "expected *ext.Error"
	}
	if extErr.Code != wantCode {
		return "unexpected error code: " + extErr.Code
	}
	if extErr.Message != wantMessage {
		return "unexpected error message: " + extErr.Message
	}
	if strings.Contains(extErr.Message, "s3cr3t-token") ||
		strings.Contains(extErr.Message, "169.254.169.254") ||
		strings.ContainsFunc(extErr.Message, unicode.IsControl) {
		return "error message leaked sensitive or control content: " + extErr.Message
	}
	return ""
}
