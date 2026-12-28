package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	propCheckMatchSHA = "0123456789abcdef0123456789abcdef01234567"
	propCheckOtherSHA = "fedcba9876543210fedcba9876543210fedcba98"
)

type propCheckHealth struct {
	Commit  string `json:"commit"`
	Version string `json:"version"`
}

func propCheckOracleSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func propCheckOracleVersion(raw string) (string, bool) {
	if !utf8.ValidString(raw) {
		return "", false
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return "", false
		}
	}
	v := strings.TrimSpace(raw)
	if v == "" || utf8.RuneCountInString(v) > maxVersionRunes {
		return "", false
	}
	return v, true
}

type propCheckResult struct {
	state   wire.DeployState
	commit  string
	version string
	target  string
	detail  string
}

func propCheckOracleResult(payloadCommit, payloadVersion, targetCommit, targetURL string) propCheckResult {
	rawCommit := strings.ToLower(strings.TrimSpace(payloadCommit))
	runningCommit := ""
	if propCheckOracleSHA(rawCommit) {
		runningCommit = rawCommit
	}
	rawVersion := strings.TrimSpace(payloadVersion)
	runningVersion, validVersion := propCheckOracleVersion(payloadVersion)
	normTarget := ""
	if targetURL == "https://status.acme.test/app" {
		normTarget = targetURL
	}
	if rawCommit == "" && rawVersion == "" {
		return propCheckResult{
			state:  wire.DeployStateUnknown,
			target: normTarget,
			detail: "health payload reported neither commit nor version",
		}
	}
	if runningCommit == "" && !validVersion {
		detail := "health payload version is invalid"
		if rawCommit != "" {
			detail = "health payload commit is not a full 40-character sha; exclusion not proven"
		}
		return propCheckResult{state: wire.DeployStateUnknown, target: normTarget, detail: detail}
	}
	state := wire.DeployStateUnknown
	detail := "running commit does not match target commit; exclusion not proven"
	targetLower := strings.ToLower(strings.TrimSpace(targetCommit))
	switch {
	case runningCommit != "" && propCheckOracleSHA(targetLower) && runningCommit == targetLower:
		state = wire.DeployStateIn
		detail = "running commit matches target commit"
	case !propCheckOracleSHA(targetLower):
		detail = "target commit is not a full 40-character sha"
	case runningCommit == "" && rawCommit != "":
		detail = "health payload commit is not a full 40-character sha; exclusion not proven"
	case runningCommit == "":
		detail = "health payload omitted commit; exclusion not proven"
	}
	return propCheckResult{
		state:   state,
		commit:  runningCommit,
		version: runningVersion,
		target:  normTarget,
		detail:  detail,
	}
}

func propCheckPayload(mode int) (body string, commit string, version string, invalidJSON bool) {
	switch mode {
	case 0:
		commit, version = propCheckMatchSHA, "1.2.3"
	case 1:
		commit, version = propCheckOtherSHA, "1.2.4"
	case 2:
		commit, version = "  "+strings.ToUpper(propCheckMatchSHA)+"  ", "  2.0.0  "
	case 3:
		commit, version = "0123456", "2.0.1"
	case 4:
		commit, version = "", "2.0.2"
	case 5:
		commit, version = propCheckMatchSHA, "1.0\nBAD"
	case 6:
		commit, version = propCheckMatchSHA, strings.Repeat("v", maxVersionRunes+1)
	case 7:
		commit, version = "", "1.0\u2060BAD"
	case 8:
		return "null", "", "", true
	case 9:
		return `{"commit":123}`, "", "", true
	case 10:
		return `{}`, "", "", false
	default:
		commit, version = "", "\u2060"
	}
	raw, err := json.Marshal(propCheckHealth{Commit: commit, Version: version})
	if err != nil {
		panic("marshal property payload: " + err.Error())
	}
	return string(raw), commit, version, false
}

func propCheckTargetURL(mode int) string {
	switch mode % 6 {
	case 0:
		return "https://status.acme.test/app"
	case 1:
		return "https://alice:s3cr3t-token@status.acme.test/app"
	case 2:
		return "http://status.acme.test/app"
	case 3:
		return "javascript:alert(1)"
	case 4:
		return "https://status.acme.test/" + strings.Repeat("a", maxURLBytes)
	default:
		return ""
	}
}

type checkPropertyObservations struct {
	totalChecks       int
	stateIn           int
	stateUnknown      int
	detailMatch       int
	detailMismatch    int
	detailCommitShort int
	detailOmitted     int
	detailTargetShort int
	detailVersionBad  int
	detailNeither     int
	targetKept        int
	targetDropped     int
	errNotSignedIn    int
	errStatusFailed   int
	errInvalidJSON    int
	errUnreachable    int
	errCanceled       int
	redirectStatus    int
	bodyClosed        int
	transportErrCount int
	canceledCount     int
}

// TestCheckSeededProperties verifies Check result construction, error redaction,
// wire validity, redirect refusal and cancellation over 16 deterministic seeds.
// Observation counters are checked after all calls to prove branch coverage.
func TestCheckSeededProperties(t *testing.T) {
	const (
		seeds      = 16
		iterations = 32
		total      = seeds * iterations
	)

	statuses := []int{
		http.StatusOK, http.StatusOK, http.StatusOK,
		http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusInternalServerError,
		http.StatusFound, http.StatusTemporaryRedirect,
		http.StatusMovedPermanently, http.StatusSeeOther, http.StatusPermanentRedirect,
	}
	deterministicTargets := []string{
		propCheckMatchSHA, propCheckMatchSHA, strings.ToUpper(propCheckMatchSHA),
		propCheckMatchSHA, propCheckMatchSHA, propCheckOtherSHA,
		propCheckMatchSHA, propCheckMatchSHA, propCheckMatchSHA,
		propCheckMatchSHA, propCheckMatchSHA, propCheckMatchSHA,
		"0123456",
	}
	randomTargets := []string{propCheckMatchSHA, propCheckOtherSHA, strings.ToUpper(propCheckMatchSHA), "0123456"}

	var obs checkPropertyObservations
	for seedIdx := 0; seedIdx < seeds; seedIdx++ {
		seed := int64(20261229) + int64(seedIdx)*7919
		rng := rand.New(rand.NewSource(seed))

		for iter := 0; iter < iterations; iter++ {
			status := http.StatusOK
			payloadMode := iter % 12
			targetCommit := propCheckMatchSHA
			targetURLMode := iter % 6
			if iter <= 12 {
				targetCommit = deterministicTargets[iter]
				if iter == 12 {
					payloadMode = 0
				}
			} else {
				status = statuses[(iter-13)%len(statuses)]
				payloadMode = rng.Intn(12)
				targetCommit = randomTargets[rng.Intn(len(randomTargets))]
				targetURLMode = rng.Intn(6)
			}
			body, payloadCommit, payloadVersion, invalidJSON := propCheckPayload(payloadMode)
			targetURL := propCheckTargetURL(targetURLMode)

			canceled := iter%16 == 15
			transportErr := iter%16 == 14

			var transportCalls atomic.Int32
			var bodyClosed atomic.Bool
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				transportCalls.Add(1)
				if transportErr {
					return nil, errors.New("dial s3cr3t-token 169.254.169.254 failed")
				}
				header := make(http.Header)
				if status >= 300 && status < 400 {
					header.Set("Location", "https://169.254.169.254/latest/meta-data/")
				}
				return &http.Response{
					StatusCode: status,
					Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
					Header:     header,
					Body:       &closeTrackingBody{ReadCloser: io.NopCloser(strings.NewReader(body)), closed: &bodyClosed},
					Request:    req,
				}, nil
			})}
			v := NewVerifier(map[string]target{
				"prod:github.com/acme/api": {EndpointURL: "https://health.acme.test/health", TargetURL: targetURL},
			}, client)

			ctx := context.Background()
			var cancel context.CancelFunc
			if canceled {
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}

			res, err := v.Check(ctx, boundsParams("prod", "github.com/acme/api", targetCommit))
			obs.totalChecks++

			// Oracle for the expected outcome.
			wantErrCode, wantErrMsg := "", ""
			var want propCheckResult
			switch {
			case canceled:
				wantErrCode, wantErrMsg = wire.DeployErrorCodeFailed, "health check canceled"
				obs.errCanceled++
				obs.canceledCount++
			case transportErr:
				wantErrCode, wantErrMsg = wire.DeployErrorCodeFailed, "health endpoint unreachable"
				obs.errUnreachable++
				obs.transportErrCount++
			case status == http.StatusUnauthorized || status == http.StatusForbidden:
				wantErrCode = wire.DeployErrorCodeNotSignedIn
				wantErrMsg = fmt.Sprintf("endpoint returned %d", status)
				obs.errNotSignedIn++
			case status != http.StatusOK:
				wantErrCode = wire.DeployErrorCodeFailed
				wantErrMsg = fmt.Sprintf("endpoint returned %d", status)
				obs.errStatusFailed++
				if status >= 300 && status < 400 {
					obs.redirectStatus++
				}
			case invalidJSON:
				wantErrCode, wantErrMsg = wire.DeployErrorCodeFailed, "invalid health json"
				obs.errInvalidJSON++
			default:
				want = propCheckOracleResult(payloadCommit, payloadVersion, targetCommit, targetURL)
			}

			wantCalls := int32(1)
			if canceled {
				wantCalls = 0
			}
			if got := transportCalls.Load(); got != wantCalls {
				t.Fatalf("seed %d iter %d: transport calls = %d, want %d (status=%d mode=%d canceled=%v transportErr=%v)",
					seed, iter, got, wantCalls, status, payloadMode, canceled, transportErr)
			}

			if wantErrCode != "" {
				assertExtError(t, err, wantErrCode, wantErrMsg)
				if res != (wire.DeployCheckResult{}) {
					t.Fatalf("seed %d iter %d: error result not zero: %+v", seed, iter, res)
				}
				for _, leak := range []string{"s3cr3t-token", "169.254.169.254", "health.acme.test", "status.acme.test"} {
					if strings.Contains(err.Error(), leak) {
						t.Fatalf("seed %d iter %d: error leaked %q: %q", seed, iter, leak, err.Error())
					}
				}
				if !canceled && !transportErr {
					if !bodyClosed.Load() {
						t.Fatalf("seed %d iter %d: response body not closed on error path", seed, iter)
					}
					obs.bodyClosed++
				}
				continue
			}

			if err != nil {
				t.Fatalf("seed %d iter %d: unexpected error: %v", seed, iter, err)
			}
			if !bodyClosed.Load() {
				t.Fatalf("seed %d iter %d: response body not closed on success path", seed, iter)
			}
			obs.bodyClosed++
			if res.State != want.state || res.RunningCommit != want.commit || res.RunningVersion != want.version ||
				res.TargetURL != want.target || res.Detail != want.detail {
				t.Fatalf("seed %d iter %d: result = %+v, want state=%q commit=%q version=%q target=%q detail=%q",
					seed, iter, res, want.state, want.commit, want.version, want.target, want.detail)
			}
			assertValidWireResult(t, res)
			if res.CheckedAt.IsZero() || res.CheckedAt.Location() != time.UTC {
				t.Fatalf("seed %d iter %d: CheckedAt = %v, want non-zero UTC timestamp", seed, iter, res.CheckedAt)
			}
			normalizedTargetCommit := strings.ToLower(strings.TrimSpace(targetCommit))
			if msg := validateWireInvariants(res, normalizedTargetCommit); msg != "" {
				t.Fatalf("seed %d iter %d: wire invariant failed: %s", seed, iter, msg)
			}

			switch res.State {
			case wire.DeployStateIn:
				obs.stateIn++
			default:
				obs.stateUnknown++
			}
			switch res.Detail {
			case "running commit matches target commit":
				obs.detailMatch++
			case "running commit does not match target commit; exclusion not proven":
				obs.detailMismatch++
			case "health payload commit is not a full 40-character sha; exclusion not proven":
				obs.detailCommitShort++
			case "health payload omitted commit; exclusion not proven":
				obs.detailOmitted++
			case "target commit is not a full 40-character sha":
				obs.detailTargetShort++
			case "health payload version is invalid":
				obs.detailVersionBad++
			case "health payload reported neither commit nor version":
				obs.detailNeither++
			default:
				t.Fatalf("seed %d iter %d: unexpected detail %q", seed, iter, res.Detail)
			}
			if res.TargetURL == "" {
				obs.targetDropped++
			} else {
				obs.targetKept++
			}
		}
	}

	if obs.totalChecks != total {
		t.Fatalf("total checks = %d, want %d", obs.totalChecks, total)
	}
	if obs.bodyClosed != total-obs.canceledCount-obs.transportErrCount {
		t.Fatalf("body closed = %d, want %d", obs.bodyClosed, total-obs.canceledCount-obs.transportErrCount)
	}
	required := map[string]int{
		"state_in":          obs.stateIn,
		"state_unknown":     obs.stateUnknown,
		"detail_match":      obs.detailMatch,
		"detail_mismatch":   obs.detailMismatch,
		"detail_commit_sha": obs.detailCommitShort,
		"detail_omitted":    obs.detailOmitted,
		"detail_target_sha": obs.detailTargetShort,
		"detail_version":    obs.detailVersionBad,
		"detail_neither":    obs.detailNeither,
		"target_kept":       obs.targetKept,
		"target_dropped":    obs.targetDropped,
		"err_not_signed":    obs.errNotSignedIn,
		"err_status":        obs.errStatusFailed,
		"err_invalid_json":  obs.errInvalidJSON,
		"err_unreachable":   obs.errUnreachable,
		"err_canceled":      obs.errCanceled,
		"redirect_status":   obs.redirectStatus,
		"body_closed":       obs.bodyClosed,
	}
	for name, count := range required {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: branch %q was not observed: %+v", name, obs)
		}
	}
}
