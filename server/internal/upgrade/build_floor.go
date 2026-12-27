package upgrade

import "strings"

// NormalizeBuildPlatform canonicalizes a client platform token for floor lookup.
// Apple surfaces report "ios-app"/"macos-app"/"watchos-app"/"visionos-app"; the
// floor table and the client inventory are keyed by the bare platform.
func NormalizeBuildPlatform(platform string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(platform)), "-app")
}

// NormalizeBuildChannel canonicalizes a release channel. An empty or "stable"
// channel is the platform default unit; beta is a distinct, lower unit so a
// same-source beta build can sit below its stable successor.
func NormalizeBuildChannel(channel string) string {
	channel = strings.ToLower(strings.TrimSpace(channel))
	if channel == "stable" || channel == "release" {
		return ""
	}
	return channel
}

// BuildUnitKey returns the floor-table key for a unit. The default channel uses
// the platform alone, so a legacy platform floor keeps matching every channel
// that does not declare its own.
func BuildUnitKey(platform, channel string) string {
	platform = NormalizeBuildPlatform(platform)
	if channel = NormalizeBuildChannel(channel); channel == "" {
		return platform
	}
	return platform + "/" + channel
}

// IsNativeBuildPlatform reports whether a platform carries a comparable native
// build number. Web serves the hub-selected build and the CLI sends no app
// build; both are exempt from the native build comparison. An unknown or empty
// platform is treated as native and fails closed, matching the historical
// single-floor behavior.
func IsNativeBuildPlatform(platform string) bool {
	switch NormalizeBuildPlatform(platform) {
	case "web", "cli":
		return false
	default:
		return true
	}
}

// ClientIdentity is the admission vocabulary for one client connection. It is
// the same identity HTTP headers, the WebSocket handshake/query and the
// post-hello re-check all evaluate, so they cannot disagree on a build value.
// Its fields stay unexported; NewClientIdentity is the only construction path.
type ClientIdentity struct {
	identity clientIdentity
}

type clientIdentity struct {
	platform       string
	channel        string
	build          int64
	clientProtocol int
	minHubProtocol int
}

// NewClientIdentity builds the identity a connection presents. The platform
// and channel are canonicalized for floor lookup here; build stays int64
// because Apple's 12-digit builds exceed int32.
func NewClientIdentity(platform, channel string, build int64, clientProtocol, minHubProtocol int) ClientIdentity {
	return ClientIdentity{identity: clientIdentity{
		platform:       NormalizeBuildPlatform(platform),
		channel:        NormalizeBuildChannel(channel),
		build:          build,
		clientProtocol: clientProtocol,
		minHubProtocol: minHubProtocol,
	}}
}

// BuildFloor resolves the int64 floor for a client unit. A specific
// platform/channel entry wins, then the platform default, then the legacy
// global MinAppBuild projection. A zero result means no build floor applies.
func (c clientRule) BuildFloor(platform, channel string) int64 {
	if key := BuildUnitKey(platform, channel); key != "" {
		if floor, ok := c.BuildFloors[key]; ok {
			return floor
		}
		if channel = NormalizeBuildChannel(channel); channel != "" {
			if floor, ok := c.BuildFloors[NormalizeBuildPlatform(platform)]; ok {
				return floor
			}
		}
	}
	return int64(c.MinAppBuild)
}

// HasBuildFloor reports whether any native build floor (global or per-unit) is
// declared. The protocol-presence requirement is triggered by either kind.
func (c clientRule) HasBuildFloor() bool {
	if c.MinAppBuild > 0 {
		return true
	}
	for _, floor := range c.BuildFloors {
		if floor > 0 {
			return true
		}
	}
	return false
}

// validBuildFloorKey validates a declared "platform" or "platform/channel" key.
// Tokens stay bounded and lowercase so a declaration cannot carry injection or
// ambiguous aliases into the lookup.
func validBuildFloorKey(key string) bool {
	if key == "" || len(key) > 64 {
		return false
	}
	platform, channel, hasChannel := strings.Cut(key, "/")
	if !validBuildToken(platform) || strings.Contains(channel, "/") {
		return false
	}
	if hasChannel && !validBuildToken(channel) {
		return false
	}
	return true
}

func validBuildToken(token string) bool {
	if token == "" || len(token) > 32 {
		return false
	}
	for _, r := range token {
		if r < 'a' || r > 'z' {
			if !(r >= '0' && r <= '9') && r != '_' && r != '-' {
				return false
			}
		}
	}
	return true
}
