package update

import (
	"encoding/hex"
	"fmt"
	"strings"
)

// releasePin is one official stable release whose immutable commit was made on
// an off-main release branch. The pin commit is deliberately absent from the
// next release train's git history, so Ancestors cannot prove continuity even
// when the verified product tree continues (issue #41294).
type releasePin struct {
	Version string `json:"version"` // stable X.Y.Z tag of the pin
	Commit  string `json:"commit"`  // full 40-hex commit the release was peeled to
}

// stableReleasePrefix reads the stable release this build was made from.
// Official release builds carry channel=release and a version that starts with
// X.Y.Z (possibly followed by the build number); beta, master/development and
// git-describe builds with a pre-release suffix do not qualify for the
// release-pin continuity path.
func (b Build) stableReleasePrefix() (version, bool) {
	if b.Channel != Release || b.Number <= 0 {
		return version{}, false
	}
	v, ok := releaseIn(b.Version)
	if !ok || !isCanonicalStableVersion(v) {
		return version{}, false
	}
	return v, true
}

// SupersedesMatchesPlan requires every pin declared in the release plan to
// appear in the manifest with the same commit and semantic version. Extra
// manifest pins are allowed as explicit additions. The compare normalizes the
// optional leading "v" and commit hex case.
func (m *Manifest) SupersedesMatchesPlan(specs []string) error {
	if len(specs) == 0 {
		return nil
	}
	expected, err := ParseReleasePins(specs)
	if err != nil {
		return err
	}
	actual := make(map[string]releasePin, len(m.Supersedes))
	for _, pin := range m.Supersedes {
		actual[strings.ToLower(pin.Commit)] = pin
	}
	for _, want := range expected {
		got, ok := actual[strings.ToLower(want.Commit)]
		if !ok {
			return fmt.Errorf("plan supersedes pin %s is missing from the manifest", want.Commit[:8])
		}
		wantVersion, err := parseStableReleaseVersion(want.Version)
		if err != nil {
			return fmt.Errorf("plan supersedes version %q: %w", want.Version, err)
		}
		gotVersion, err := parseStableReleaseVersion(got.Version)
		if err != nil {
			return fmt.Errorf("manifest supersedes version %q: %w", got.Version, err)
		}
		if !stableVersionEqual(wantVersion, gotVersion) {
			return fmt.Errorf("plan supersedes pin %s version %s differs from manifest %s",
				want.Commit[:8], want.Version, got.Version)
		}
	}
	return nil
}

func checkNext(served *Manifest, build int64, commit string, isAncestor func(older, newer string) (bool, error),
	specs []string, candidateVersion, candidateChannel string) error {
	if served == nil {
		return nil
	}
	if build <= served.Build {
		return fmt.Errorf("build %d is not newer than the one served (%d): is this machine's clock right?", build, served.Build)
	}
	if served.Commit == "" || served.Commit == commit {
		return nil
	}
	ok, err := isAncestor(served.Commit, commit)
	if err != nil {
		return fmt.Errorf("cannot tell whether the served release's commit %.12s comes before this one (git fetch?): %w", served.Commit, err)
	}
	if ok {
		return nil
	}
	if len(specs) == 0 {
		return fmt.Errorf("the served release's commit %.12s is not an ancestor of %.12s: this would publish an older branch as newer", served.Commit, commit)
	}
	return verifyReleaseContinuity(served, build, commit, candidateVersion, candidateChannel, specs)
}

// verifyReleaseContinuity is the publication-side twin of Build.Hold for an
// off-main served pin. It reuses the same strict stable-version and commit
// rules as the client, and additionally requires the served manifest's own
// ancestors list to be present, decodable and to contain its commit.
func verifyReleaseContinuity(served *Manifest, build int64, commit, candidateVersion, candidateChannel string, specs []string) error {
	pins, err := ParseReleasePins(specs)
	if err != nil {
		return fmt.Errorf("invalid --supersedes: %w", err)
	}
	candidate := &Manifest{Version: candidateVersion, Channel: candidateChannel, Commit: commit, Supersedes: pins}
	if err := candidate.ValidateSupersedes(); err != nil {
		return fmt.Errorf("supersedes continuity does not verify: %w", err)
	}
	if served.Channel != "" && served.Channel != ChannelStable {
		return fmt.Errorf("the served release is on channel %q, not stable", served.Channel)
	}
	servedVersion, err := parseStableReleaseVersion(served.Version)
	if err != nil {
		return fmt.Errorf("the served release version %q is not a stable X.Y.Z release", served.Version)
	}
	candidateRelease, _ := parseStableReleaseVersion(candidateVersion)
	if !servedVersion.less(candidateRelease) {
		return fmt.Errorf("candidate %s is not newer than the served %s", candidateVersion, served.Version)
	}
	if !fullCommitID(served.Commit) {
		return fmt.Errorf("the served release commit %q must be a full 40-hex id", served.Commit)
	}
	listed, err := served.Contains(served.Commit)
	if err != nil {
		return fmt.Errorf("the served manifest's ancestors are missing or unreadable (%w); it cannot attest continuity", err)
	}
	if !listed {
		return fmt.Errorf("the served manifest's ancestors do not contain its own commit %.12s", served.Commit)
	}
	for _, pin := range pins {
		if !strings.EqualFold(pin.Commit, served.Commit) {
			continue
		}
		pinVersion, err := parseStableReleaseVersion(pin.Version)
		if err != nil {
			return fmt.Errorf("supersedes pin version %q is invalid: %w", pin.Version, err)
		}
		if !stableVersionEqual(pinVersion, servedVersion) {
			return fmt.Errorf("supersedes pin %.8s version %s does not match served version %s",
				pin.Commit, pin.Version, served.Version)
		}
		return nil
	}
	return fmt.Errorf("the served commit %.12s is not listed in the verified supersedes pins", served.Commit)
}

func fullCommitID(s string) bool {
	if len(s) != 40 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// ParseReleasePins parses explicit publisher attestations of the form
// "version=commit" (one stable pin each). The release owner supplies these
// from the verified tag peels and feed evidence; the hub never derives them.
func ParseReleasePins(specs []string) ([]releasePin, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	pins := make([]releasePin, 0, len(specs))
	for _, spec := range specs {
		version, commit, ok := strings.Cut(strings.TrimSpace(spec), "=")
		if !ok || strings.TrimSpace(version) == "" || strings.TrimSpace(commit) == "" {
			return nil, fmt.Errorf("supersedes entry %q must be version=commit", spec)
		}
		version = strings.TrimSpace(version)
		commit = strings.TrimSpace(commit)
		if _, err := parseStableReleaseVersion(version); err != nil {
			return nil, fmt.Errorf("supersedes version %q is not a stable X.Y.Z release: %w", version, err)
		}
		if !fullCommitID(commit) {
			return nil, fmt.Errorf("supersedes commit %q must be a full 40-hex id", commit)
		}
		pins = append(pins, releasePin{Version: version, Commit: commit})
	}
	return pins, nil
}

func isCanonicalStableVersion(v version) bool {
	if v.pre != "" {
		return false
	}
	for _, seg := range v.n {
		if len(seg) > 1 && seg[0] == '0' {
			return false
		}
	}
	return true
}

func parseStableReleaseVersion(s string) (version, error) {
	v, ok := parseVersion(s)
	if !ok || !isCanonicalStableVersion(v) {
		return version{}, fmt.Errorf("not a stable release version %q", s)
	}
	return v, nil
}

// ValidateSupersedes checks the publisher attestation against the candidate
// manifest at generation and verify time. It is the publication-side twin of
// Build.Hold: it never accepts beta feeds, downgrades, duplicate pins or a pin
// equal to the candidate itself.
func (m *Manifest) ValidateSupersedes() error {
	if m == nil || len(m.Supersedes) == 0 {
		return nil
	}
	if m.Channel != "" && m.Channel != ChannelStable {
		return fmt.Errorf("supersedes is only valid on the stable release channel, not %q", m.Channel)
	}
	candidate, err := parseStableReleaseVersion(m.Version)
	if err != nil {
		return fmt.Errorf("candidate version: %w", err)
	}
	if !fullCommitID(m.Commit) {
		return fmt.Errorf("candidate commit %q must be a full 40-hex id", m.Commit)
	}
	seenCommits := map[string]bool{}
	seenVersions := map[string]bool{}
	for _, pin := range m.Supersedes {
		pv, err := parseStableReleaseVersion(pin.Version)
		if err != nil {
			return fmt.Errorf("supersedes entry version: %w", err)
		}
		if !pv.less(candidate) {
			return fmt.Errorf("supersedes pin %s is not older than candidate %s", pin.Version, m.Version)
		}
		if !fullCommitID(pin.Commit) {
			return fmt.Errorf("supersedes pin %s commit must be a full 40-hex id", pin.Version)
		}
		if strings.EqualFold(pin.Commit, m.Commit) {
			return fmt.Errorf("supersedes pin %s is the candidate commit itself", pin.Version)
		}
		key := strings.ToLower(pin.Commit)
		versionKey := pv.n[0] + "." + pv.n[1] + "." + pv.n[2]
		if seenCommits[key] || seenVersions[versionKey] {
			return fmt.Errorf("duplicate supersedes pin for %s/%s", pin.Version, pin.Commit[:8])
		}
		seenCommits[key] = true
		seenVersions[versionKey] = true
	}
	return nil
}

func stableVersionEqual(a, b version) bool {
	return a.n == b.n && a.pre == "" && b.pre == ""
}

// pinContinuityAllows is the narrow, publisher-attested exception to the
// ancestry check. It only applies when every binding is verified:
//
//   - the running build and the candidate are both stable releases on the
//     official release channel;
//   - the candidate is a strictly newer stable version with a larger build
//     number, so a downgrade or same-version republish cannot pass;
//   - the candidate names its own full commit and carries a well-formed
//     Supersedes list of earlier stable pins;
//   - one listed pin is exactly the running commit and its version is the
//     running release prefix.
//
// Anything malformed, mismatched, prerelease, non-stable, unknown, dirty or
// otherwise unauthorized returns false, leaving the caller's fail-closed hold
// in place. Ancestors is never rewritten or relaxed.
func (b Build) pinContinuityAllows(m *Manifest, commit string) bool {
	if m == nil || len(m.Supersedes) == 0 {
		return false
	}
	// "" is the historical stable feed; an explicit channel must be the
	// stable release channel. Beta and any other channel never use this path.
	if m.Channel != "" && m.Channel != ChannelStable {
		return false
	}
	running, ok := b.stableReleasePrefix()
	if !ok {
		return false
	}
	candidate, err := parseStableReleaseVersion(m.Version)
	if err != nil || !running.less(candidate) {
		return false
	}
	if b.Number <= 0 || m.Build <= b.Number || !fullCommitID(m.Commit) || !fullCommitID(commit) {
		return false
	}

	seenCommits := map[string]bool{}
	seenVersions := map[string]bool{}
	matched := false
	for _, pin := range m.Supersedes {
		pv, err := parseStableReleaseVersion(pin.Version)
		if err != nil || !pv.less(candidate) {
			return false
		}
		if !fullCommitID(pin.Commit) || strings.EqualFold(pin.Commit, m.Commit) {
			return false
		}
		pinKey := strings.ToLower(pin.Commit)
		versionKey := pv.n[0] + "." + pv.n[1] + "." + pv.n[2]
		if seenCommits[pinKey] || seenVersions[versionKey] {
			return false
		}
		seenCommits[pinKey] = true
		seenVersions[versionKey] = true
		if strings.EqualFold(pin.Commit, commit) {
			if !stableVersionEqual(pv, running) {
				return false
			}
			matched = true
		}
	}
	return matched
}
