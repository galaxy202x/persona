// Command deploy-release-file is a reference deployment_verifiers extension that verifies live
// deployments by reading a local JSON release ledger file.
//
//persona:layer application
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	extensionID        = "deploy-release-file"
	contributionID     = "release-file"
	reservedEnvLocal   = "local_hub"
	maxEnvLen          = 64
	maxRepoLen         = 512
	maxHostLen         = 253
	maxRunningVersion  = 128
	maxTargetURLLen    = 2048
	maxLedgerPathBytes = 4096
	ledgerReadChunk    = 32 << 10
)

type config struct {
	LedgerPath string `json:"ledger_path"`
}

type releaseEntry struct {
	Environment     string   `json:"environment"`
	Repository      string   `json:"repository"`
	RunningCommit   string   `json:"running_commit"`
	RunningVersion  string   `json:"running_version,omitempty"`
	IncludedCommits []string `json:"included_commits,omitempty"`
	TargetURL       string   `json:"target_url,omitempty"`
}

type ledgerDoc struct {
	Releases []releaseEntry `json:"releases"`
}

// Verifier reads a release ledger file on each deploy.check request.
type Verifier struct {
	mu         sync.RWMutex
	ledgerPath string
	now        func() time.Time
}

// NewVerifier creates a Verifier reading from ledgerPath.
func NewVerifier(ledgerPath string) *Verifier {
	return &Verifier{ledgerPath: ledgerPath, now: time.Now}
}

func (v *Verifier) nowTime() time.Time {
	if v != nil && v.now != nil {
		return v.now()
	}
	return time.Now()
}

func checkContext(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func normalizeEnv(raw string) (string, bool) {
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return "", false
	}
	env := strings.ToLower(strings.TrimSpace(raw))
	if len(env) == 0 || len(env) > maxEnvLen || env == reservedEnvLocal {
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

func validRepoHost(host string) bool {
	if len(host) == 0 || len(host) > maxHostLen || net.ParseIP(host) != nil {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if !isLowerAlnum(label[0]) || !isLowerAlnum(label[len(label)-1]) {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !isLowerAlnum(c) && c != '-' {
				return false
			}
		}
	}
	// Reject domain labels whose last label looks like a numeric/hex IPv4 tail
	// (matching hub exactHost rules).
	last := labels[len(labels)-1]
	if isAllDigits(last) || isHexPrefixed(last) {
		return false
	}
	return true
}

func isLowerAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

func isAllDigits(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isHexPrefixed(s string) bool {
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

func validRepoSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func normalizeRepo(raw string) (string, bool) {
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return "", false
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 3 || len(trimmed) > maxRepoLen {
		return "", false
	}
	host, rest, ok := strings.Cut(trimmed, "/")
	if !ok || host == "" || rest == "" {
		return "", false
	}
	host = strings.ToLower(host)
	if !validRepoHost(host) {
		return "", false
	}
	for _, seg := range strings.Split(rest, "/") {
		if !validRepoSegment(seg) {
			return "", false
		}
	}
	return host + "/" + rest, true
}

func isFullCommitSHA(s string) bool {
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

func sanitizeRunningVersion(raw string) string {
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > maxRunningVersion {
		return ""
	}
	return trimmed
}

func sanitizeTargetURL(raw string) string {
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > maxTargetURLLen {
		return ""
	}
	if strings.ContainsFunc(trimmed, unicode.IsSpace) {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return trimmed
}

func validPRURL(raw string) bool {
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return false
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > maxTargetURLLen {
		return false
	}
	if strings.ContainsFunc(trimmed, unicode.IsSpace) {
		return false
	}
	u, err := url.Parse(trimmed)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && !strings.Contains(trimmed, "#")
}

func validateLedgerPath(raw string) (string, error) {
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return "", errors.New("invalid release ledger path")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > maxLedgerPathBytes {
		return "", errors.New("invalid release ledger path")
	}
	if !filepath.IsAbs(trimmed) {
		return "", errors.New("invalid release ledger path")
	}
	if strings.HasSuffix(trimmed, "/") || strings.HasSuffix(trimmed, `\`) {
		return "", errors.New("invalid release ledger path")
	}
	for _, part := range strings.FieldsFunc(trimmed, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return "", errors.New("invalid release ledger path")
		}
	}
	clean := filepath.Clean(trimmed)
	if !filepath.IsAbs(clean) || clean == string(os.PathSeparator) {
		return "", errors.New("invalid release ledger path")
	}
	return clean, nil
}

func readLedgerFile(ctx context.Context, path string) ([]byte, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	f, err := openLedgerFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &ext.Error{Code: wire.DeployErrorCodeNotFound, Message: "release ledger not found"}
		}
		if isSymlinkOpenError(err) {
			return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "release ledger must not be a symlink"}
		}
		if isNotRegularOpenError(err) {
			return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "release ledger must be a regular file"}
		}
		return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "cannot read release ledger"}
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "cannot stat release ledger"}
	}
	if !info.Mode().IsRegular() {
		return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "release ledger must be a regular file"}
	}
	if info.Size() > maxLedgerBytes {
		return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "release ledger exceeds size limit"}
	}

	var buf []byte
	if size := info.Size(); size > 0 && size <= maxLedgerBytes {
		buf = make([]byte, 0, int(size))
	}
	chunk := make([]byte, ledgerReadChunk)
	limited := io.LimitReader(f, maxLedgerBytes+1)
	for {
		if err := checkContext(ctx); err != nil {
			return nil, err
		}
		n, rerr := limited.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
			if len(buf) > maxLedgerBytes {
				return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "release ledger exceeds size limit"}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "cannot read release ledger"}
		}
	}
	return buf, nil
}

// Check answers deploy.check from the configured JSON release ledger.
func (v *Verifier) Check(ctx context.Context, p wire.DeployCheckParams) (wire.DeployCheckResult, error) {
	if err := checkContext(ctx); err != nil {
		return wire.DeployCheckResult{}, err
	}
	if p.Contribution != "" && string(p.Contribution) != contributionID {
		return wire.DeployCheckResult{}, ext.NoContribution(string(p.Contribution))
	}
	wantEnv, envOK := normalizeEnv(p.Environment)
	if !envOK {
		return wire.DeployCheckResult{
			State:     wire.DeployStateUnknown,
			CheckedAt: v.nowTime().UTC(),
			Detail:    "invalid deployment environment",
		}, nil
	}
	wantRepo, repoOK := normalizeRepo(p.Repository)
	if !repoOK {
		return wire.DeployCheckResult{
			State:     wire.DeployStateUnknown,
			CheckedAt: v.nowTime().UTC(),
			Detail:    "invalid repository",
		}, nil
	}
	if p.PrURL != "" && !validPRURL(p.PrURL) {
		return wire.DeployCheckResult{
			State:     wire.DeployStateUnknown,
			CheckedAt: v.nowTime().UTC(),
			Detail:    "invalid pr_url",
		}, nil
	}

	v.mu.RLock()
	rawPath := v.ledgerPath
	v.mu.RUnlock()
	path, err := validateLedgerPath(rawPath)
	if err != nil {
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid release ledger path"}
	}
	if path == "" {
		return wire.DeployCheckResult{
			State:     wire.DeployStateUnknown,
			CheckedAt: v.nowTime().UTC(),
			Detail:    "release ledger path is not configured",
		}, nil
	}

	raw, err := readLedgerFile(ctx, path)
	if err != nil {
		return wire.DeployCheckResult{}, err
	}
	ledger, err := decodeLedger(ctx, raw)
	if err != nil {
		if ctxErr := checkContext(ctx); ctxErr != nil {
			return wire.DeployCheckResult{}, ctxErr
		}
		return wire.DeployCheckResult{}, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid release ledger json"}
	}

	var (
		matched    releaseEntry
		matchCount int
	)
	for _, entry := range ledger.Releases {
		if err := checkContext(ctx); err != nil {
			return wire.DeployCheckResult{}, err
		}
		entryEnv, ok := normalizeEnv(entry.Environment)
		if !ok || entryEnv != wantEnv {
			continue
		}
		entryRepo, ok := normalizeRepo(entry.Repository)
		if !ok || entryRepo != wantRepo {
			continue
		}
		matchCount++
		if matchCount > 1 {
			return wire.DeployCheckResult{
				State:     wire.DeployStateUnknown,
				CheckedAt: v.nowTime().UTC(),
				Detail:    "multiple release entries match environment and repository",
			}, nil
		}
		matched = entry
	}

	targetCommit := ""
	if !strings.ContainsFunc(p.Commit, unicode.IsControl) {
		targetCommit = strings.ToLower(strings.TrimSpace(p.Commit))
	}

	if matchCount == 0 {
		if !isFullCommitSHA(targetCommit) {
			return wire.DeployCheckResult{
				State:     wire.DeployStateUnknown,
				CheckedAt: v.nowTime().UTC(),
				Detail:    "target commit is not a full 40-character sha",
			}, nil
		}
		return wire.DeployCheckResult{
			State:     wire.DeployStateUnverified,
			CheckedAt: v.nowTime().UTC(),
			Detail:    "repository not tracked in release ledger",
		}, nil
	}

	runningCommit := ""
	if !strings.ContainsFunc(matched.RunningCommit, unicode.IsControl) {
		rawCommit := strings.ToLower(strings.TrimSpace(matched.RunningCommit))
		if isFullCommitSHA(rawCommit) {
			runningCommit = rawCommit
		}
	}
	runningVersion := sanitizeRunningVersion(matched.RunningVersion)
	targetURL := sanitizeTargetURL(matched.TargetURL)
	if runningCommit == "" && runningVersion == "" {
		return wire.DeployCheckResult{
			State:     wire.DeployStateUnknown,
			CheckedAt: v.nowTime().UTC(),
			Detail:    "release entry missing valid running commit and version",
			TargetURL: targetURL,
		}, nil
	}

	hasValidIncluded := false
	hasInvalidIncluded := false
	inIncluded := false
	for _, c := range matched.IncludedCommits {
		if err := checkContext(ctx); err != nil {
			return wire.DeployCheckResult{}, err
		}
		if strings.ContainsFunc(c, unicode.IsControl) {
			hasInvalidIncluded = true
			continue
		}
		norm := strings.ToLower(strings.TrimSpace(c))
		if !isFullCommitSHA(norm) {
			hasInvalidIncluded = true
			continue
		}
		hasValidIncluded = true
		if norm == targetCommit {
			inIncluded = true
		}
	}

	if !isFullCommitSHA(targetCommit) {
		return wire.DeployCheckResult{
			State:          wire.DeployStateUnknown,
			RunningCommit:  runningCommit,
			RunningVersion: runningVersion,
			CheckedAt:      v.nowTime().UTC(),
			Detail:         "target commit is not a full 40-character sha",
			TargetURL:      targetURL,
		}, nil
	}
	if (runningCommit != "" && runningCommit == targetCommit) || inIncluded {
		return wire.DeployCheckResult{
			State:          wire.DeployStateIn,
			RunningCommit:  runningCommit,
			RunningVersion: runningVersion,
			CheckedAt:      v.nowTime().UTC(),
			Detail:         "commit recorded in release ledger",
			TargetURL:      targetURL,
		}, nil
	}
	if hasInvalidIncluded {
		return wire.DeployCheckResult{
			State:          wire.DeployStateUnknown,
			RunningCommit:  runningCommit,
			RunningVersion: runningVersion,
			CheckedAt:      v.nowTime().UTC(),
			Detail:         "release entry contains invalid commit in included_commits; exclusion not proven",
			TargetURL:      targetURL,
		}, nil
	}
	if !hasValidIncluded {
		detail := "release entry omits included_commits; exclusion not proven"
		if runningCommit == "" {
			detail = "release entry has no full 40-character commit sha to verify inclusion"
		}
		return wire.DeployCheckResult{
			State:          wire.DeployStateUnknown,
			RunningCommit:  runningCommit,
			RunningVersion: runningVersion,
			CheckedAt:      v.nowTime().UTC(),
			Detail:         detail,
			TargetURL:      targetURL,
		}, nil
	}
	return wire.DeployCheckResult{
		State:          wire.DeployStateOut,
		RunningCommit:  runningCommit,
		RunningVersion: runningVersion,
		CheckedAt:      v.nowTime().UTC(),
		Detail:         "commit not yet in release ledger",
		TargetURL:      targetURL,
	}, nil
}

func (v *Verifier) handleDeploy(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if method != "check" {
		return nil, ext.UnknownMethod(method)
	}
	params, hasContrib, err := decodeDeployCheckParams(ctx, raw)
	if err != nil {
		if ctxErr := checkContext(ctx); ctxErr != nil {
			return nil, ctxErr
		}
		if errors.Is(err, errPayloadTooBig) {
			return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "deploy.check params exceed size limit"}
		}
		return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid deploy.check params"}
	}
	if !hasContrib || params.Contribution == "" {
		return nil, &ext.Error{Code: wire.ErrorCodeNoContribution, Message: "missing contribution"}
	}
	if string(params.Contribution) != contributionID {
		return nil, ext.NoContribution(string(params.Contribution))
	}
	return v.Check(ctx, params)
}

// Program wires the deploy.check handler under ext.DeployNamespace.
func Program(v *Verifier) ext.Program {
	if v == nil {
		v = NewVerifier("")
	}
	return ext.Program{
		ID:       extensionID,
		Version:  version,
		Manifest: manifest,
		Init: func(ctx context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
			if err := checkContext(ctx); err != nil {
				return nil, err
			}
			if init == nil {
				return nil, nil
			}
			rawPath, hasPath, err := decodeConfig(ctx, init.InitializeParams.Config)
			if err != nil {
				if ctxErr := checkContext(ctx); ctxErr != nil {
					return nil, ctxErr
				}
				if errors.Is(err, errPayloadTooBig) {
					return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "configuration exceeds size limit"}
				}
				return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid configuration json"}
			}
			if !hasPath {
				return nil, nil
			}
			cleanPath, err := validateLedgerPath(rawPath)
			if err != nil {
				return nil, &ext.Error{Code: wire.DeployErrorCodeFailed, Message: "invalid release ledger path"}
			}
			v.mu.Lock()
			v.ledgerPath = cleanPath
			v.mu.Unlock()
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			ext.DeployNamespace: v.handleDeploy,
		},
	}
}

// Serve runs the stdio extension loop until EOF.
func Serve(ctx context.Context, in io.Reader, out io.Writer, v *Verifier) error {
	if err := ext.Serve(ctx, in, out, Program(v)); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
