package update

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// The v0.25.0 stable release peel is an off-main release pin (#41294). Its
// parent de45022e and the equivalent mainline change c294378e are reachable
// from the v0.26.0 candidate, but the pin commit itself is not: git ancestry
// stays faithful to rev-list and the shipped hub held the automatic update.
const (
	pinV0250Commit = "6db17b5246b53ab56bfcf13290a33c09bcc5ce15"
	v0260Commit    = "badd1b9f41a3e9be5fb6036108e12cb892a41aa4"
	v0250Build     = int64(202612220501)
	v0260Build     = int64(202612230118)
)

func pinTrainAncestors(t *testing.T, extra ...string) string {
	t.Helper()
	commits := append([]string{
		v0260Commit,
		"1bdcf35a2623ce0c5aea44ef703c39dc3e464052",
		"de45022edfd1",
		"c294378eac3d",
		"2800467cbef9",
	}, extra...)
	enc, err := EncodeAncestors(commits)
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

func v0250HubBuild() Build {
	return Build{Version: "0.25.0", Channel: Release, Number: v0250Build, Commit: pinV0250Commit}
}

func v0260Manifest(t *testing.T, pins ...releasePin) *Manifest {
	t.Helper()
	return &Manifest{
		Version:    "0.26.0",
		Build:      v0260Build,
		Commit:     v0260Commit,
		Channel:    ChannelStable,
		Ancestors:  pinTrainAncestors(t),
		Supersedes: pins,
	}
}

// manifestWithWireSupersedes injects the declaration as JSON, proving the
// field decodes from latest.json (and that older readers ignore an unknown key).
func manifestWithWireSupersedes(t *testing.T, m *Manifest, pins []map[string]string) *Manifest {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if len(pins) > 0 {
		decl, err := json.Marshal(pins)
		if err != nil {
			t.Fatal(err)
		}
		wire["supersedes"] = decl
	}
	out, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Manifest
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatal(err)
	}
	return &decoded
}

// The real v0.25.0 -> v0.26.0 pair: ancestry omits the pin commit but the
// publisher attests the exact stable predecessor.
func TestHoldAcceptsStablePinContinuity(t *testing.T) {
	m := v0260Manifest(t, releasePin{Version: "0.25.0", Commit: pinV0250Commit})
	wire := manifestWithWireSupersedes(t, m, []map[string]string{
		{"version": "0.25.0", "commit": pinV0250Commit},
	})
	if got := v0250HubBuild().Hold(wire); got != "" {
		t.Fatalf("Hold() = %q, want the verified stable pin upgrade to proceed", got)
	}
	if len(wire.Supersedes) != 1 || wire.Supersedes[0].Commit != pinV0250Commit {
		t.Fatalf("supersedes did not decode: %+v", wire.Supersedes)
	}
}

func TestHoldAcceptsStablePinWithDescribeVersionAndSkip(t *testing.T) {
	// The release binary records git describe plus the build time suffix.
	describe := v0250HubBuild()
	describe.Version = "v0.25.0-" + fmt.Sprint(v0250Build)
	if got := describe.Hold(v0260Manifest(t, releasePin{Version: "v0.25.0", Commit: pinV0250Commit})); got != "" {
		t.Fatalf("describe build Hold() = %q", got)
	}

	// A hub that skipped v0.26.0 to reach a later train: the declaration may
	// list both pins and only the exact running one must match.
	oldPin := "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	skipBuild := Build{Version: "0.24.0", Channel: Release, Number: 202612200000, Commit: oldPin}
	later := &Manifest{
		Version:    "0.27.0",
		Build:      202612250000,
		Commit:     "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1",
		Channel:    ChannelStable,
		Ancestors:  pinTrainAncestors(t, "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"),
		Supersedes: []releasePin{{Version: "0.24.0", Commit: oldPin}, {Version: "0.25.0", Commit: pinV0250Commit}},
	}
	if got := skipBuild.Hold(later); got != "" {
		t.Fatalf("skip-version hub Hold() = %q, want it to proceed", got)
	}

	// An omitted channel is the historical stable feed.
	noChannel := v0260Manifest(t, releasePin{Version: "0.25.0", Commit: pinV0250Commit})
	noChannel.Channel = ""
	if got := v0250HubBuild().Hold(noChannel); got != "" {
		t.Fatalf("stable feed without channel field Hold() = %q", got)
	}
}

func TestHoldBlocksUnauthorizedPinContinuity(t *testing.T) {
	otherCommit := "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	validPin := releasePin{Version: "0.25.0", Commit: pinV0250Commit}

	cases := []struct {
		name string
		b    Build
		m    *Manifest
	}{
		{
			name: "older stable candidate",
			b:    v0250HubBuild(),
			m: func() *Manifest {
				m := v0260Manifest(t, validPin)
				m.Version, m.Build = "0.24.0", 202612200000
				return m
			}(),
		},
		{
			name: "same stable version",
			b:    v0250HubBuild(),
			m: func() *Manifest {
				m := v0260Manifest(t, validPin)
				m.Version = "0.25.0"
				return m
			}(),
		},
		{
			name: "same build number",
			b:    v0250HubBuild(),
			m: func() *Manifest {
				m := v0260Manifest(t, validPin)
				m.Build = v0250Build
				return m
			}(),
		},
		{
			name: "beta candidate channel",
			b:    v0250HubBuild(),
			m: func() *Manifest {
				m := v0260Manifest(t, validPin)
				m.Channel, m.Version = ChannelBeta, "0.26.0-beta.1"
				return m
			}(),
		},
		{
			name: "prerelease candidate version",
			b:    v0250HubBuild(),
			m: func() *Manifest {
				m := v0260Manifest(t, validPin)
				m.Version = "0.26.0-rc1"
				return m
			}(),
		},
		{
			name: "beta running build",
			b:    Build{Version: "0.26.0-beta.3", Channel: Release, Number: v0260Build, Commit: otherCommit},
			m: func() *Manifest {
				return v0260Manifest(t, releasePin{Version: "0.26.0-beta.3", Commit: otherCommit})
			}(),
		},
		{
			name: "development running version",
			b:    Build{Version: "master-abc1234-202612220501", Channel: Release, Number: v0250Build, Commit: pinV0250Commit},
			m:    v0260Manifest(t, validPin),
		},
		{
			name: "mainline describe build without its pin",
			b:    Build{Version: "v0.25.0-12-gc294378e-202612220501", Channel: Release, Number: v0250Build, Commit: otherCommit},
			m:    v0260Manifest(t, validPin),
		},
		{
			name: "pin names a different commit",
			b:    v0250HubBuild(),
			m:    v0260Manifest(t, releasePin{Version: "0.25.0", Commit: otherCommit}),
		},
		{
			name: "pin version does not match running release",
			b:    v0250HubBuild(),
			m:    v0260Manifest(t, releasePin{Version: "0.24.0", Commit: pinV0250Commit}),
		},
		{
			name: "pin commit too short",
			b:    v0250HubBuild(),
			m:    v0260Manifest(t, releasePin{Version: "0.25.0", Commit: "6db17b52"}),
		},
		{
			name: "pin commit not hex",
			b:    v0250HubBuild(),
			m:    v0260Manifest(t, releasePin{Version: "0.25.0", Commit: "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"}),
		},
		{
			name: "duplicate pin commit",
			b:    v0250HubBuild(),
			m:    v0260Manifest(t, validPin, validPin),
		},
		{
			name: "duplicate pin version",
			b:    v0250HubBuild(),
			m: v0260Manifest(t,
				releasePin{Version: "0.25.0", Commit: pinV0250Commit},
				releasePin{Version: "0.25.0", Commit: otherCommit}),
		},
		{
			name: "pin newer than candidate",
			b:    v0250HubBuild(),
			m:    v0260Manifest(t, releasePin{Version: "0.27.0", Commit: otherCommit}),
		},
		{
			name: "candidate commit too short",
			b:    v0250HubBuild(),
			m: func() *Manifest {
				m := v0260Manifest(t, validPin)
				m.Commit = "badd1b9f"
				return m
			}(),
		},
		{
			name: "unknown channel",
			b:    v0250HubBuild(),
			m: func() *Manifest {
				m := v0260Manifest(t, validPin)
				m.Channel = "nightly"
				return m
			}(),
		},
		{
			name: "abbreviated running commit",
			b: func() Build {
				b := v0250HubBuild()
				b.Commit = "6db17b5246b5"
				return b
			}(),
			m: v0260Manifest(t, validPin),
		},
		{
			name: "no continuity declaration",
			b:    v0250HubBuild(),
			m:    v0260Manifest(t),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.b.Hold(tc.m); got == "" {
				t.Fatalf("Hold() = empty, want the upgrade held")
			}
		})
	}
}

func TestHoldKeepsAncestorsFailClosedWithContinuity(t *testing.T) {
	pin := releasePin{Version: "0.25.0", Commit: pinV0250Commit}

	// A manifest without an ancestors list (old publisher) cannot be checked,
	// and the continuity field must not substitute for that missing proof.
	noAncestors := &Manifest{
		Version: "0.26.0", Build: v0260Build, Commit: v0260Commit, Channel: ChannelStable,
		Supersedes: []releasePin{pin},
	}
	if got := v0250HubBuild().Hold(noAncestors); got == "" {
		t.Fatal("missing ancestors must still hold even with supersedes")
	}

	// A corrupt ancestors list is unreadable and stays closed.
	corrupt := v0260Manifest(t, pin)
	corrupt.Ancestors = "@@not-base64@@"
	if got := v0250HubBuild().Hold(corrupt); got == "" {
		t.Fatal("corrupt ancestors must still hold even with supersedes")
	}

	// Unknown or dirty running commits are rejected before continuity.
	unknown := v0250HubBuild()
	unknown.Commit = ""
	if got := unknown.Hold(v0260Manifest(t, pin)); got == "" {
		t.Fatal("unknown running commit must hold")
	}
	dirty := v0250HubBuild()
	dirty.Commit = pinV0250Commit + "-dirty"
	if got := dirty.Hold(v0260Manifest(t, pin)); got == "" {
		t.Fatal("dirty running build must hold")
	}
}

func TestStableAndBetaChannelsStaySeparate(t *testing.T) {
	beta := &Manifest{
		Version:    "0.26.0-beta.1",
		Build:      202612230118,
		Commit:     v0260Commit,
		Channel:    ChannelBeta,
		Ancestors:  pinTrainAncestors(t),
		Supersedes: []releasePin{{Version: "0.25.0", Commit: pinV0250Commit}},
	}
	if err := beta.ValidateChannel(ChannelStable); err == nil {
		t.Fatal("a beta manifest must not validate on the stable feed")
	}
	if err := beta.ValidateChannel(ChannelBeta); err != nil {
		t.Fatalf("beta manifest on beta feed: %v", err)
	}
	if got := v0250HubBuild().Hold(beta); got == "" {
		t.Fatal("Hold must not relax a beta-channel candidate on a stable hub")
	}
}

// A well-formed stable train must pass for every randomly chosen version and
// commit combination.
func TestPinContinuityAcceptsWellFormedTrains(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		major := rapid.IntRange(0, 5).Draw(t, "major")
		minor := rapid.IntRange(0, 8).Draw(t, "minor")
		patch := rapid.IntRange(2, 20).Draw(t, "patch")
		runVersion := fmt.Sprintf("%d.%d.%d", major, minor, patch-1)
		candidateVersion := fmt.Sprintf("%d.%d.%d", major, minor, patch)

		runBuild := int64(202601010000 + rapid.IntRange(0, 3600).Draw(t, "runBuildOffset"))
		candidateBuild := runBuild + int64(rapid.IntRange(1, 5000).Draw(t, "buildGap"))
		pinCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "pinCommit")
		candidateCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "candidateCommit")
		parentCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "parentCommit")

		runStyle := rapid.IntRange(0, 2).Draw(t, "runStyle")
		var runVersionWire string
		switch runStyle {
		case 0:
			runVersionWire = runVersion
		case 1:
			runVersionWire = "v" + runVersion
		default:
			runVersionWire = "v" + runVersion + "-" + fmt.Sprint(runBuild)
		}

		m := &Manifest{
			Version:   candidateVersion,
			Build:     candidateBuild,
			Commit:    candidateCommit,
			Channel:   ChannelStable,
			Ancestors: encodeForTest(t, candidateCommit, parentCommit),
			Supersedes: []releasePin{
				{Version: runVersion, Commit: pinCommit},
				{Version: fmt.Sprintf("%d.%d.%d", major, minor, patch-2), Commit: parentCommit},
			},
		}
		b := Build{Version: runVersionWire, Channel: Release, Number: runBuild, Commit: pinCommit}
		if got := b.Hold(m); got != "" {
			t.Fatalf("valid train held: %q (run=%s candidate=%s)", got, runVersionWire, candidateVersion)
		}
	})
}

// Every one of these single mutations must keep the upgrade held.
func TestPinContinuityRejectsMutatedTrains(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		major := rapid.IntRange(0, 5).Draw(t, "major")
		minor := rapid.IntRange(0, 8).Draw(t, "minor")
		patch := rapid.IntRange(2, 20).Draw(t, "patch")
		runVersion := fmt.Sprintf("%d.%d.%d", major, minor, patch-1)
		candidateVersion := fmt.Sprintf("%d.%d.%d", major, minor, patch)
		runBuild := int64(202601010000 + rapid.IntRange(0, 3600).Draw(t, "runBuildOffset"))
		candidateBuild := runBuild + int64(rapid.IntRange(1, 5000).Draw(t, "buildGap"))
		pinCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "pinCommit")
		candidateCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "candidateCommit")
		parentCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "parentCommit")
		randomCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "randomCommit")

		m := &Manifest{
			Version:    candidateVersion,
			Build:      candidateBuild,
			Commit:     candidateCommit,
			Channel:    ChannelStable,
			Ancestors:  encodeForTest(t, candidateCommit, parentCommit),
			Supersedes: []releasePin{{Version: runVersion, Commit: pinCommit}},
		}
		b := Build{Version: runVersion, Channel: Release, Number: runBuild, Commit: pinCommit}

		mutation := rapid.IntRange(0, 9).Draw(t, "mutation")
		switch mutation {
		case 0:
			m.Version = runVersion // same version
		case 1:
			m.Build = runBuild // same build
		case 2:
			m.Channel = ChannelBeta
			m.Version = candidateVersion + "-beta.1"
		case 3:
			m.Version = candidateVersion + "-rc1"
		case 4:
			m.Commit = candidateCommit[:12]
		case 5:
			m.Supersedes[0].Commit = pinCommit[:12]
		case 6:
			m.Supersedes[0].Version = fmt.Sprintf("%d.%d.%d", major, minor, patch) // pin equals candidate
		case 7:
			m.Supersedes = append(m.Supersedes, releasePin{Version: runVersion, Commit: pinCommit})
		case 8:
			b.Version = "master-" + pinCommit[:12] + "-" + fmt.Sprint(runBuild)
		case 9:
			b.Commit = randomCommit // running commit is not listed or in ancestors
		}
		if got := b.Hold(m); got == "" {
			t.Fatalf("mutated train allowed: mutation=%d run=%s candidate=%s commit=%s", mutation, runVersion, m.Version, b.Commit[:12])
		}
	})
}

func encodeForTest(t *rapid.T, commits ...string) string {
	t.Helper()
	enc, err := EncodeAncestors(commits)
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

func TestCheckNextContinuity(t *testing.T) {
	served := &Manifest{
		Version:   "0.25.0",
		Build:     v0250Build,
		Commit:    pinV0250Commit,
		Channel:   ChannelStable,
		Ancestors: pinTrainAncestors(t, pinV0250Commit),
	}
	notAncestor := func(string, string) (bool, error) { return false, nil }
	spec := "0.25.0=" + pinV0250Commit

	// Default CheckNext keeps the strict ancestry gate: an off-main pin is rejected.
	if err := CheckNext(served, v0260Build, v0260Commit, notAncestor); err == nil {
		t.Fatal("default check-next must reject a non-ancestor served commit")
	}
	if err := CheckNextContinuity(served, v0260Build, v0260Commit, "0.26.0", ChannelStable,
		notAncestor, []string{spec}); err != nil {
		t.Fatalf("verified continuity rejected: %v", err)
	}

	cases := []struct {
		name    string
		served  *Manifest
		build   int64
		version string
		channel string
		specs   []string
	}{
		{"no specs", served, v0260Build, "0.26.0", ChannelStable, nil},
		{"wrong pin version", served, v0260Build, "0.26.0", ChannelStable, []string{"0.24.0=" + pinV0250Commit}},
		{"unknown served commit", func() *Manifest {
			m := *served
			m.Commit = commitD
			return &m
		}(), v0260Build, "0.26.0", ChannelStable, []string{spec}},
		{"malformed spec", served, v0260Build, "0.26.0", ChannelStable, []string{"0.25.0"}},
		{"candidate beta channel", served, v0260Build, "0.26.0", ChannelBeta, []string{spec}},
		{"same or older candidate version", served, v0260Build, "0.25.0", ChannelStable, []string{spec}},
		{"build not newer", served, v0250Build, "0.26.0", ChannelStable, []string{spec}},
		{"unreadable served ancestors", func() *Manifest {
			m := *served
			m.Ancestors = "@@"
			return &m
		}(), v0260Build, "0.26.0", ChannelStable, []string{spec}},
		{"served commit absent from readable ancestors", func() *Manifest {
			m := *served
			m.Ancestors = pinTrainAncestors(t) // valid list, but omits the served pin
			return &m
		}(), v0260Build, "0.26.0", ChannelStable, []string{spec}},
		{"beta served channel", func() *Manifest {
			m := *served
			m.Channel = ChannelBeta
			return &m
		}(), v0260Build, "0.26.0", ChannelStable, []string{spec}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckNextContinuity(tc.served, tc.build, v0260Commit, tc.version, tc.channel,
				notAncestor, tc.specs); err == nil {
				t.Fatal("continuity check accepted an invalid release pair")
			}
		})
	}
}

func TestCheckNextContinuityRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		major := rapid.IntRange(0, 5).Draw(t, "major")
		minor := rapid.IntRange(0, 8).Draw(t, "minor")
		patch := rapid.IntRange(1, 20).Draw(t, "patch")
		servedVersion := fmt.Sprintf("%d.%d.%d", major, minor, patch-1)
		candidateVersion := fmt.Sprintf("%d.%d.%d", major, minor, patch)
		servedCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "servedCommit")
		candidateCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "candidateCommit")
		servedBuild := int64(202601010000 + rapid.IntRange(0, 3600).Draw(t, "buildOffset"))
		candidateBuild := servedBuild + int64(rapid.IntRange(1, 5000).Draw(t, "buildGap"))

		enc, err := EncodeAncestors([]string{servedCommit})
		if err != nil {
			t.Fatal(err)
		}
		served := &Manifest{Version: servedVersion, Build: servedBuild, Commit: servedCommit,
			Channel: ChannelStable, Ancestors: enc}
		notAncestor := func(string, string) (bool, error) { return false, nil }

		validSpec := servedVersion + "=" + servedCommit
		if err := CheckNextContinuity(served, candidateBuild, candidateCommit, candidateVersion,
			ChannelStable, notAncestor, []string{validSpec}); err != nil {
			t.Fatalf("valid random train rejected: %v", err)
		}

		// One mutation must close the exception.
		mutation := rapid.IntRange(0, 5).Draw(t, "mutation")
		var specs []string
		version, channel := candidateVersion, ChannelStable
		build := candidateBuild
		switch mutation {
		case 0:
			specs = nil
		case 1:
			specs = []string{servedVersion + "=" + strings.Repeat("0", 40)}
		case 2:
			version = servedVersion
		case 3:
			channel = ChannelBeta
		case 4:
			build = servedBuild
		case 5:
			specs = []string{"bad-spec"}
		}
		if err := CheckNextContinuity(served, build, candidateCommit, version, channel,
			notAncestor, specs); err == nil {
			t.Fatalf("mutation %d was accepted", mutation)
		}
	})
}

func TestCheckNextContinuityVersionPrefix(t *testing.T) {
	notAncestor := func(string, string) (bool, error) { return false, nil }
	base := &Manifest{
		Version: "0.25.0", Build: v0250Build, Commit: pinV0250Commit,
		Channel: ChannelStable, Ancestors: pinTrainAncestors(t, pinV0250Commit),
	}
	for _, tc := range []struct{ pin, served string }{
		{"v0.25.0", "0.25.0"},
		{"0.25.0", "v0.25.0"},
		{"v0.25.0", "v0.25.0"},
	} {
		served := *base
		served.Version = tc.served
		err := CheckNextContinuity(&served, v0260Build, v0260Commit, "0.26.0",
			ChannelStable, notAncestor, []string{tc.pin + "=" + pinV0250Commit})
		if err != nil {
			t.Fatalf("pin %s vs served %s: %v", tc.pin, tc.served, err)
		}
	}
	served := *base
	if err := CheckNextContinuity(&served, v0260Build, v0260Commit, "0.26.0",
		ChannelStable, notAncestor, []string{"v0.24.0=" + pinV0250Commit}); err == nil {
		t.Fatal("a semantic version mismatch must stay rejected")
	}
}

func TestCheckNextContinuityVersionPrefixRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		major := rapid.IntRange(0, 5).Draw(t, "major")
		minor := rapid.IntRange(0, 8).Draw(t, "minor")
		patch := rapid.IntRange(1, 20).Draw(t, "patch")
		number := fmt.Sprintf("%d.%d.%d", major, minor, patch)
		candidateNumber := fmt.Sprintf("%d.%d.%d", major, minor, patch+1)
		commit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "commit")
		enc, err := EncodeAncestors([]string{commit})
		if err != nil {
			t.Fatal(err)
		}
		prefixServed := rapid.IntRange(0, 1).Draw(t, "servedPrefix") == 1
		prefixPin := rapid.IntRange(0, 1).Draw(t, "pinPrefix") == 1
		version := number
		pinVersion := number
		if prefixServed {
			version = "v" + number
		}
		if prefixPin {
			pinVersion = "v" + number
		}
		served := &Manifest{Version: version, Build: v0250Build, Commit: commit,
			Channel: ChannelStable, Ancestors: enc}
		notAncestor := func(string, string) (bool, error) { return false, nil }
		err = CheckNextContinuity(served, v0260Build, v0260Commit, candidateNumber,
			ChannelStable, notAncestor, []string{pinVersion + "=" + commit})
		if err != nil {
			t.Fatalf("prefix-equivalent versions rejected: served=%q pin=%q: %v", version, pinVersion, err)
		}
	})
}

func TestManifestSupersedesMatchesPlan(t *testing.T) {
	commit := pinV0250Commit
	manifest := &Manifest{Supersedes: []releasePin{
		{Version: "v0.25.0", Commit: commit},
		{Version: "0.24.0", Commit: strings.Repeat("a", 40)}, // explicit extra pin is allowed
	}}
	if err := manifest.SupersedesMatchesPlan([]string{"0.25.0=" + commit}); err != nil {
		t.Fatalf("normalized plan pin should match: %v", err)
	}
	if err := manifest.SupersedesMatchesPlan(nil); err != nil {
		t.Fatalf("empty plan must not constrain extras: %v", err)
	}
	if err := manifest.SupersedesMatchesPlan([]string{"v0.25.0=" + strings.ToUpper(commit)}); err != nil {
		t.Fatalf("v prefix and hex case should normalize: %v", err)
	}
	for _, specs := range [][]string{
		{"0.25.0=" + strings.Repeat("b", 40)}, // missing commit
		{"v0.24.0=" + commit},                 // version mismatch
	} {
		if err := manifest.SupersedesMatchesPlan(specs); err == nil {
			t.Fatalf("accepted non-matching plan pin %v", specs)
		}
	}
}

func TestParseReleasePins(t *testing.T) {
	pins, err := ParseReleasePins([]string{
		" 0.25.0=" + pinV0250Commit + " ",
		"0.26.0=badd1b9f41a3e9be5fb6036108e12cb892a41aa4",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pins) != 2 || pins[0].Version != "0.25.0" || pins[0].Commit != pinV0250Commit {
		t.Fatalf("parsed pins: %+v", pins)
	}
	for _, spec := range []string{
		"0.25.0",
		"=6db17b5246b53ab56bfcf13290a33c09bcc5ce15",
		"0.25.0=6db17b52",
		"0.25.0=zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz",
		"0.25.0-beta.1=" + pinV0250Commit,
	} {
		if _, err := ParseReleasePins([]string{spec}); err == nil {
			t.Errorf("ParseReleasePins(%q) = nil, want an error", spec)
		}
	}
}

func TestManifestValidateSupersedes(t *testing.T) {
	valid := func() *Manifest {
		return &Manifest{
			Version:    "0.26.0",
			Build:      v0260Build,
			Commit:     v0260Commit,
			Channel:    ChannelStable,
			Supersedes: []releasePin{{Version: "0.25.0", Commit: pinV0250Commit}},
		}
	}
	if err := valid().ValidateSupersedes(); err != nil {
		t.Fatalf("valid attestation rejected: %v", err)
	}
	cases := []struct {
		name string
		m    *Manifest
	}{
		{"beta channel", func() *Manifest { m := valid(); m.Channel = ChannelBeta; return m }()},
		{"prerelease candidate", func() *Manifest { m := valid(); m.Version = "0.26.0-beta.1"; return m }()},
		{"pin not older", func() *Manifest { m := valid(); m.Supersedes[0].Version = "0.27.0"; return m }()},
		{"duplicate version", func() *Manifest {
			m := valid()
			m.Supersedes = append(m.Supersedes, releasePin{Version: "0.25.0", Commit: v0260Commit})
			return m
		}()},
		{"candidate commit short", func() *Manifest { m := valid(); m.Commit = "badd1b9f"; return m }()},
		{"pin equals candidate", func() *Manifest {
			m := valid()
			m.Supersedes[0].Commit = v0260Commit
			return m
		}()},
		{"pin commit short", func() *Manifest { m := valid(); m.Supersedes[0].Commit = "6db17b52"; return m }()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.m.ValidateSupersedes(); err == nil {
				t.Fatal("ValidateSupersedes accepted an invalid attestation")
			}
		})
	}
}

func TestHoldAndValidateSupersedesRejectSelfCommitAndLeadingZeroVersions(t *testing.T) {
	otherCommit := strings.Repeat("d", 40)

	// A manifest listing m.Commit itself in Supersedes alongside a valid pin must be rejected by both
	// ValidateSupersedes and client-side Build.Hold.
	selfCommitManifest := v0260Manifest(t,
		releasePin{Version: "0.25.0", Commit: pinV0250Commit},
		releasePin{Version: "0.24.0", Commit: v0260Commit},
	)
	if err := selfCommitManifest.ValidateSupersedes(); err == nil {
		t.Fatal("ValidateSupersedes accepted a pin equal to m.Commit")
	}
	if got := v0250HubBuild().Hold(selfCommitManifest); got == "" {
		t.Fatal("Hold() allowed pin continuity on a manifest whose Supersedes contains m.Commit")
	}

	// Leading-zero numeric segments must be rejected so "0.025.0" cannot masquerade as distinct from "0.25.0".
	leadingZeroCases := []struct {
		name string
		pins []releasePin
	}{
		{
			name: "leading zero minor duplicate",
			pins: []releasePin{
				{Version: "0.25.0", Commit: pinV0250Commit},
				{Version: "0.025.0", Commit: otherCommit},
			},
		},
		{
			name: "leading zero major",
			pins: []releasePin{{Version: "00.25.0", Commit: pinV0250Commit}},
		},
		{
			name: "leading zero patch",
			pins: []releasePin{{Version: "0.25.00", Commit: pinV0250Commit}},
		},
	}
	for _, tc := range leadingZeroCases {
		t.Run(tc.name, func(t *testing.T) {
			m := v0260Manifest(t, tc.pins...)
			if err := m.ValidateSupersedes(); err == nil {
				t.Fatalf("ValidateSupersedes accepted non-canonical leading-zero pins: %+v", tc.pins)
			}
			if got := v0250HubBuild().Hold(m); got == "" {
				t.Fatalf("Hold() accepted non-canonical leading-zero pins: %+v", tc.pins)
			}
		})
	}
	if _, err := ParseReleasePins([]string{"0.025.0=" + pinV0250Commit}); err == nil {
		t.Fatal("ParseReleasePins accepted leading-zero version 0.025.0")
	}
}

func TestPinContinuityNeverAllowsInvalidSupersedesRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		candCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "candCommit")
		runCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "runCommit")
		if strings.EqualFold(runCommit, candCommit) {
			return
		}
		extraCommit := rapid.StringMatching(`^[0-9a-f]{40}$`).Draw(t, "extraCommit")
		validPin := releasePin{Version: "0.25.0", Commit: runCommit}
		var badPin releasePin
		switch rapid.IntRange(0, 4).Draw(t, "badKind") {
		case 0:
			badPin = releasePin{Version: "0.24.0", Commit: candCommit}
		case 1:
			badPin = releasePin{Version: "0.025.0", Commit: extraCommit}
		case 2:
			badPin = releasePin{Version: "00.24.0", Commit: extraCommit}
		case 3:
			badPin = releasePin{Version: "0.24.00", Commit: extraCommit}
		default:
			badPin = releasePin{Version: "0.26.0", Commit: extraCommit}
		}
		m := &Manifest{
			Version:    "0.26.0",
			Build:      v0260Build,
			Commit:     candCommit,
			Channel:    ChannelStable,
			Ancestors:  encodeForTest(t, candCommit),
			Supersedes: []releasePin{validPin, badPin},
		}
		b := Build{Version: "0.25.0", Channel: Release, Number: v0250Build, Commit: runCommit}
		if err := m.ValidateSupersedes(); err == nil {
			t.Fatalf("ValidateSupersedes unexpectedly accepted invalid manifest: %+v", m.Supersedes)
		}
		if got := b.Hold(m); got == "" {
			t.Fatalf("Hold() allowed pin continuity while ValidateSupersedes rejected %+v", m.Supersedes)
		}
	})
}
