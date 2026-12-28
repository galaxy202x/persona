package main

import (
	"context"
	"encoding/json"
	"math/rand"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

type seededBranch string

const (
	seededInHead             seededBranch = "in_by_head"
	seededInIncluded         seededBranch = "in_by_included"
	seededOut                seededBranch = "out"
	seededUnverified         seededBranch = "unverified"
	seededUnknownBadEnv      seededBranch = "unknown_bad_env"
	seededUnknownBadRepo     seededBranch = "unknown_bad_repo"
	seededUnknownBadPRURL    seededBranch = "unknown_bad_pr_url"
	seededUnknownBadCommit   seededBranch = "unknown_bad_commit"
	seededUnknownDup         seededBranch = "unknown_duplicate_entry"
	seededUnknownMissingMeta seededBranch = "unknown_missing_meta"
	seededUnknownBadIncluded seededBranch = "unknown_invalid_included"
	seededUnknownNoIncluded  seededBranch = "unknown_no_included"
)

var seededAllBranches = []seededBranch{
	seededInHead,
	seededInIncluded,
	seededOut,
	seededUnverified,
	seededUnknownBadEnv,
	seededUnknownBadRepo,
	seededUnknownBadPRURL,
	seededUnknownBadCommit,
	seededUnknownDup,
	seededUnknownMissingMeta,
	seededUnknownBadIncluded,
	seededUnknownNoIncluded,
}

func seededBranchState(b seededBranch) wire.DeployState {
	switch b {
	case seededInHead, seededInIncluded:
		return wire.DeployStateIn
	case seededOut:
		return wire.DeployStateOut
	case seededUnverified:
		return wire.DeployStateUnverified
	default:
		return wire.DeployStateUnknown
	}
}

type seededObservations struct {
	normalizedEnvMatch          bool
	normalizedRepoMatch         bool
	normalizedCommitMatch       bool
	strippedVersion             bool
	strippedURL                 bool
	keptVersion                 bool
	keptURL                     bool
	duplicateEntry              bool
	invalidEntryIgnored         bool
	headProofDespiteInvalid     bool
	includedProofDespiteInvalid bool
	invalidTargetCommit         bool
}

type seededExpectation struct {
	branch         seededBranch
	runningCommit  string
	runningVersion string
	targetURL      string
	obs            seededObservations
}

const (
	oracleMaxEnvLen   = 64
	oracleReservedEnv = "local_hub"
	oracleMaxRepoLen  = 512
	oracleMaxHostLen  = 253
	oracleMaxVersion  = 128
	oracleMaxURL      = 2048
)

func oracleHasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }

func oracleLowerAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

func oracleAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func oracleHexPrefixed(s string) bool {
	if !strings.HasPrefix(s, "0x") {
		return false
	}
	for i := 2; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func oracleNormalizeEnv(raw string) (string, bool) {
	if oracleHasControl(raw) {
		return "", false
	}
	env := strings.ToLower(strings.TrimSpace(raw))
	if env == "" || len(env) > oracleMaxEnvLen || env == oracleReservedEnv {
		return "", false
	}
	if env[0] < 'a' || env[0] > 'z' {
		return "", false
	}
	for i := 1; i < len(env); i++ {
		c := env[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return "", false
		}
	}
	return env, true
}

func oracleValidHost(host string) bool {
	if host == "" || len(host) > oracleMaxHostLen || net.ParseIP(host) != nil {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return false
		}
		if !oracleLowerAlnum(label[0]) || !oracleLowerAlnum(label[len(label)-1]) {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !oracleLowerAlnum(c) && c != '-' {
				return false
			}
		}
	}
	last := labels[len(labels)-1]
	return !oracleAllDigits(last) && !oracleHexPrefixed(last)
}

func oracleNormalizeRepo(raw string) (string, bool) {
	if oracleHasControl(raw) {
		return "", false
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 3 || len(trimmed) > oracleMaxRepoLen {
		return "", false
	}
	host, rest, ok := strings.Cut(trimmed, "/")
	if !ok || host == "" || rest == "" {
		return "", false
	}
	host = strings.ToLower(host)
	if !oracleValidHost(host) {
		return "", false
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
				return "", false
			}
		}
	}
	return host + "/" + rest, true
}

func oracleFullSHA(s string) bool {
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

func oracleSanitizeVersion(raw string) string {
	if oracleHasControl(raw) {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > oracleMaxVersion {
		return ""
	}
	return trimmed
}

func oracleSanitizeURL(raw string) string {
	if oracleHasControl(raw) {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > oracleMaxURL || strings.ContainsFunc(trimmed, unicode.IsSpace) {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return trimmed
}

func oracleValidPRURL(raw string) bool {
	if oracleHasControl(raw) {
		return false
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > oracleMaxURL || strings.ContainsFunc(trimmed, unicode.IsSpace) {
		return false
	}
	u, err := url.Parse(trimmed)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && !strings.Contains(trimmed, "#")
}

func seededExpected(entries []releaseEntry, p wire.DeployCheckParams) seededExpectation {
	wantEnv, envOK := oracleNormalizeEnv(p.Environment)
	if !envOK {
		return seededExpectation{branch: seededUnknownBadEnv}
	}
	wantRepo, repoOK := oracleNormalizeRepo(p.Repository)
	if !repoOK {
		return seededExpectation{branch: seededUnknownBadRepo}
	}
	if p.PrURL != "" && !oracleValidPRURL(p.PrURL) {
		return seededExpectation{branch: seededUnknownBadPRURL}
	}

	var matches []releaseEntry
	var obs seededObservations
	for _, e := range entries {
		ee, okEnv := oracleNormalizeEnv(e.Environment)
		er, okRepo := oracleNormalizeRepo(e.Repository)
		if !okEnv || !okRepo {
			obs.invalidEntryIgnored = true
			continue
		}
		if ee == wantEnv && er == wantRepo {
			matches = append(matches, e)
		}
	}
	if len(matches) > 1 {
		obs.duplicateEntry = true
		return seededExpectation{branch: seededUnknownDup, obs: obs}
	}

	targetCommit := ""
	if !strings.ContainsFunc(p.Commit, unicode.IsControl) {
		targetCommit = strings.ToLower(strings.TrimSpace(p.Commit))
	}
	commitOK := oracleFullSHA(targetCommit)
	if len(matches) == 0 {
		if !commitOK {
			obs.invalidTargetCommit = true
			return seededExpectation{branch: seededUnknownBadCommit, obs: obs}
		}
		return seededExpectation{branch: seededUnverified, obs: obs}
	}

	m := matches[0]
	if m.Environment != wantEnv {
		obs.normalizedEnvMatch = true
	}
	if m.Repository != wantRepo {
		obs.normalizedRepoMatch = true
	}
	runningCommit := ""
	if !strings.ContainsFunc(m.RunningCommit, unicode.IsControl) {
		rawCommit := strings.ToLower(strings.TrimSpace(m.RunningCommit))
		if oracleFullSHA(rawCommit) {
			runningCommit = rawCommit
			if m.RunningCommit != runningCommit {
				obs.normalizedCommitMatch = true
			}
		}
	}
	runningVersion := oracleSanitizeVersion(m.RunningVersion)
	if m.RunningVersion != "" && runningVersion == "" {
		obs.strippedVersion = true
	}
	if runningVersion != "" {
		obs.keptVersion = true
	}
	targetURL := oracleSanitizeURL(m.TargetURL)
	if m.TargetURL != "" && targetURL == "" {
		obs.strippedURL = true
	}
	if targetURL != "" {
		obs.keptURL = true
	}
	exp := seededExpectation{
		runningCommit:  runningCommit,
		runningVersion: runningVersion,
		targetURL:      targetURL,
		obs:            obs,
	}
	if runningCommit == "" && runningVersion == "" {
		exp.branch = seededUnknownMissingMeta
		return exp
	}
	if !commitOK {
		obs.invalidTargetCommit = true
		exp.obs = obs
		exp.branch = seededUnknownBadCommit
		return exp
	}

	hasValidIncluded := false
	hasInvalidIncluded := false
	inIncluded := false
	for _, c := range m.IncludedCommits {
		if strings.ContainsFunc(c, unicode.IsControl) {
			hasInvalidIncluded = true
			continue
		}
		norm := strings.ToLower(strings.TrimSpace(c))
		if !oracleFullSHA(norm) {
			hasInvalidIncluded = true
			continue
		}
		hasValidIncluded = true
		if c != norm {
			obs.normalizedCommitMatch = true
		}
		if norm == targetCommit {
			inIncluded = true
		}
	}
	exp.obs = obs
	switch {
	case runningCommit != "" && runningCommit == targetCommit:
		if hasInvalidIncluded {
			obs.headProofDespiteInvalid = true
			exp.obs = obs
		}
		exp.branch = seededInHead
	case inIncluded:
		if hasInvalidIncluded {
			obs.includedProofDespiteInvalid = true
			exp.obs = obs
		}
		exp.branch = seededInIncluded
	case hasInvalidIncluded:
		exp.branch = seededUnknownBadIncluded
	case !hasValidIncluded:
		exp.branch = seededUnknownNoIncluded
	default:
		exp.branch = seededOut
	}
	return exp
}

// TestVerifierSeededPropertyObservations runs Verifier.Check over sixteen fixed
// seeds with bounded iterations, checks every result against the contract oracle
// and wire schema, and requires post-call observation counters for every branch
// and normalization/sanitization path so the test cannot pass vacuously.
func TestVerifierSeededPropertyObservations(t *testing.T) {
	const (
		seedBase   = 2026122810
		seedCount  = 16
		iterations = 64
	)
	const (
		shaA = "0123456789abcdef0123456789abcdef01234567"
		shaB = "fedcba9876543210fedcba9876543210fedcba98"
		shaC = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)

	validEnvs := []string{"prod", "prod", " Prod ", "PROD", "canary"}
	validRepos := []string{"gitlab.com/acme/svc", "gitlab.com/acme/svc", "GitLab.com/acme/svc", "gitlab.com/acme/other"}
	reqCommits := []string{shaA, shaA, strings.ToUpper(shaA), " " + shaA + " ", shaB, shaB, shaC, "", "0123456", shaA + "\n", strings.ToUpper(shaB)}
	validPRURLs := []string{"", "", "", "https://gitlab.com/acme/svc/-/merge_requests/1"}
	badEnvs := []string{"local_hub", "", "1bad", "prod\n"}
	badRepos := []string{"", "no-slash", "gitlab.com/acme/../svc", "127.0.0.1/acme/svc", "gitlab.com:443/acme/svc"}
	badPRURLs := []string{"http://gitlab.com/mr/1", "https://u:p@gitlab.com/mr/1", "https://gitlab.com/mr/1?q=1", "https://gitlab.com/mr/1#frag"}
	entryEnvs := []string{"prod", "Prod", "PROD", "canary", "local_hub", "", "prod\n", "1bad"}
	entryRepos := []string{
		"gitlab.com/acme/svc", "GitLab.com/acme/svc", "gitlab.com/acme/other",
		"gitlab.com/acme/../svc", "127.0.0.1/acme/svc",
	}
	entryCommits := []string{"", "0123456", shaA, strings.ToUpper(shaB), " " + shaA + " ", shaB + "\n"}
	entryVersions := []string{"", "1.2.3", " 1.2.3 ", "bad\nver", strings.Repeat("v", maxRunningVersion+1), strings.Repeat("e", maxRunningVersion)}
	entryURLs := []string{
		"", "https://releases.acme.test/1.2.3", " http://insecure.test/1",
		"https://u:p@releases.acme.test/1", "javascript:alert(1)",
		"https://releases.acme.test/" + strings.Repeat("x", maxTargetURLLen),
		" https://releases.acme.test/2 ",
	}
	includedSets := [][]string{
		nil,
		{},
		{shaA},
		{shaB},
		{shaA, shaB},
		{shaA, "shortsha"},
		{"shortsha"},
		{strings.ToUpper(shaB)},
		{" " + shaA + " "},
		{shaB, "bad"},
		{strings.ToUpper(shaA), "bad"},
		{shaC},
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "seeded-releases.json")
	fixedNow := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	v := NewVerifier(path)
	v.now = func() time.Time { return fixedNow }

	branchCounts := make(map[seededBranch]int, len(seededAllBranches))
	perSeedBranches := make([]map[seededBranch]int, seedCount)
	var (
		totalCalls                 int
		obsNormalizedEnvMatch      int
		obsNormalizedRepoMatch     int
		obsNormalizedCommitMatch   int
		obsStrippedVersion         int
		obsStrippedURL             int
		obsKeptVersion             int
		obsKeptURL                 int
		obsDuplicateEntry          int
		obsInvalidEntryIgnored     int
		obsHeadProofDespiteInvalid int
		obsIncludedProofDespiteBad int
		obsInvalidTargetCommit     int
		obsResultCommitPresent     int
		obsResultVersionPresent    int
		obsResultURLPresent        int
	)

	for seedIdx := 0; seedIdx < seedCount; seedIdx++ {
		rng := rand.New(rand.NewSource(int64(seedBase + seedIdx)))
		perSeedBranches[seedIdx] = make(map[seededBranch]int, len(seededAllBranches))
		for i := range iterations {
			numEntries := rng.Intn(4)
			entries := make([]releaseEntry, 0, numEntries)
			for range numEntries {
				entries = append(entries, releaseEntry{
					Environment:     entryEnvs[rng.Intn(len(entryEnvs))],
					Repository:      entryRepos[rng.Intn(len(entryRepos))],
					RunningCommit:   entryCommits[rng.Intn(len(entryCommits))],
					RunningVersion:  entryVersions[rng.Intn(len(entryVersions))],
					IncludedCommits: includedSets[rng.Intn(len(includedSets))],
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
				Environment:  validEnvs[rng.Intn(len(validEnvs))],
				Repository:   validRepos[rng.Intn(len(validRepos))],
				Commit:       reqCommits[rng.Intn(len(reqCommits))],
				PrURL:        validPRURLs[rng.Intn(len(validPRURLs))],
			}
			switch i % 8 {
			case 2:
				params.Environment = badEnvs[rng.Intn(len(badEnvs))]
			case 3:
				params.Repository = badRepos[rng.Intn(len(badRepos))]
			case 4:
				params.PrURL = badPRURLs[rng.Intn(len(badPRURLs))]
			}

			res, err := v.Check(context.Background(), params)
			if err != nil {
				t.Fatalf("seed %d: unexpected error on valid ledger: %v (params=%+v)", seedIdx, err, params)
			}
			assertValidWireResult(t, res)

			exp := seededExpected(entries, params)
			branchCounts[exp.branch]++
			perSeedBranches[seedIdx][exp.branch]++
			totalCalls++
			if res.State != seededBranchState(exp.branch) {
				t.Fatalf("seed %d: branch %s: got state %q (%+v), want %q", seedIdx, exp.branch, res.State, res, seededBranchState(exp.branch))
			}
			if res.RunningCommit != exp.runningCommit || res.RunningVersion != exp.runningVersion || res.TargetURL != exp.targetURL {
				t.Fatalf("seed %d: branch %s: got (%q, %q, %q), want (%q, %q, %q)", seedIdx, exp.branch,
					res.RunningCommit, res.RunningVersion, res.TargetURL,
					exp.runningCommit, exp.runningVersion, exp.targetURL)
			}
			if res.RunningCommit != "" && !oracleFullSHA(res.RunningCommit) {
				t.Fatalf("seed %d: non-canonical running_commit emitted: %+v", seedIdx, res)
			}
			if res.RunningVersion != "" && (utf8.RuneCountInString(res.RunningVersion) > oracleMaxVersion || strings.ContainsFunc(res.RunningVersion, unicode.IsControl)) {
				t.Fatalf("seed %d: unsanitized running_version emitted: %+v", seedIdx, res)
			}
			if res.TargetURL != "" && oracleSanitizeURL(res.TargetURL) != res.TargetURL {
				t.Fatalf("seed %d: unsanitized target_url emitted: %+v", seedIdx, res)
			}
			if res.Detail == "" {
				t.Fatalf("seed %d: empty detail: %+v", seedIdx, res)
			}
			if strings.ContainsFunc(res.Detail, unicode.IsControl) || utf8.RuneCountInString(res.Detail) > 200 {
				t.Fatalf("seed %d: unsanitized detail: %q", seedIdx, res.Detail)
			}
			if !res.CheckedAt.Equal(fixedNow) {
				t.Fatalf("seed %d: checked_at = %v, want %v", seedIdx, res.CheckedAt, fixedNow)
			}
			if res.RunningCommit != "" {
				obsResultCommitPresent++
			}
			if res.RunningVersion != "" {
				obsResultVersionPresent++
			}
			if res.TargetURL != "" {
				obsResultURLPresent++
			}
			if exp.obs.normalizedEnvMatch {
				obsNormalizedEnvMatch++
			}
			if exp.obs.normalizedRepoMatch {
				obsNormalizedRepoMatch++
			}
			if exp.obs.normalizedCommitMatch {
				obsNormalizedCommitMatch++
			}
			if exp.obs.strippedVersion {
				obsStrippedVersion++
			}
			if exp.obs.strippedURL {
				obsStrippedURL++
			}
			if exp.obs.keptVersion {
				obsKeptVersion++
			}
			if exp.obs.keptURL {
				obsKeptURL++
			}
			if exp.obs.duplicateEntry {
				obsDuplicateEntry++
			}
			if exp.obs.invalidEntryIgnored {
				obsInvalidEntryIgnored++
			}
			if exp.obs.headProofDespiteInvalid {
				obsHeadProofDespiteInvalid++
			}
			if exp.obs.includedProofDespiteInvalid {
				obsIncludedProofDespiteBad++
			}
			if exp.obs.invalidTargetCommit {
				obsInvalidTargetCommit++
			}
		}
	}

	// Anti-vacuity gate: observe every contract branch and every normalization or
	// sanitization path after the calls, across all seeds and per seed.
	if totalCalls != seedCount*iterations {
		t.Fatalf("total calls = %d, want %d", totalCalls, seedCount*iterations)
	}
	for _, branch := range seededAllBranches {
		if branchCounts[branch] == 0 {
			t.Fatalf("anti-vacuity gate failed: branch %q was never observed", branch)
		}
	}
	for seedIdx, branches := range perSeedBranches {
		if len(branches) < 6 {
			t.Fatalf("anti-vacuity gate failed: seed %d observed only %d distinct branches (%v)", seedIdx, len(branches), branches)
		}
	}
	observations := []struct {
		name  string
		count int
	}{
		{"normalized_env_match", obsNormalizedEnvMatch},
		{"normalized_repo_match", obsNormalizedRepoMatch},
		{"normalized_commit_match", obsNormalizedCommitMatch},
		{"stripped_version", obsStrippedVersion},
		{"stripped_url", obsStrippedURL},
		{"kept_version", obsKeptVersion},
		{"kept_url", obsKeptURL},
		{"duplicate_entry", obsDuplicateEntry},
		{"invalid_entry_ignored", obsInvalidEntryIgnored},
		{"head_proof_despite_invalid", obsHeadProofDespiteInvalid},
		{"included_proof_despite_invalid", obsIncludedProofDespiteBad},
		{"invalid_target_commit", obsInvalidTargetCommit},
		{"result_commit_present", obsResultCommitPresent},
		{"result_version_present", obsResultVersionPresent},
		{"result_url_present", obsResultURLPresent},
	}
	for _, o := range observations {
		if o.count == 0 {
			t.Fatalf("anti-vacuity gate failed: observation %q was never observed", o.name)
		}
	}
}
