package main

import (
	"errors"
	"math/rand"
	"net/netip"
	"strconv"
	"strings"
	"testing"
)

var propMetadataV4 = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"),
	netip.MustParseAddr("100.100.100.200"),
	netip.MustParseAddr("168.63.129.16"),
	netip.MustParseAddr("192.0.0.192"),
}

var propMetadataV6 = []netip.Addr{
	netip.MustParseAddr("fd00:ec2::254"),
	netip.MustParseAddr("fd00:ec2::23"),
	netip.MustParseAddr("fd20:ce::254"),
	netip.MustParseAddr("fd00:c1::a9fe:a9fe"),
	netip.MustParseAddr("fd00:42::42"),
	netip.MustParseAddr("fd00:a9fe:a9fe::1"),
	netip.MustParseAddr("fd00:100::100:200"),
}

func propOracleBlockedV4(a netip.Addr) bool {
	if !a.IsValid() || !a.Is4() {
		return true
	}
	b := a.As4()
	if a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsMulticast() || a.IsUnspecified() {
		return true
	}
	if b[0] == 0 || b == [4]byte{255, 255, 255, 255} {
		return true
	}
	for _, meta := range propMetadataV4 {
		if a == meta {
			return true
		}
	}
	return false
}

func propOracleBlockedV6Native(a netip.Addr) bool {
	if !a.IsValid() || !a.Is6() || a.Is4In6() {
		return true
	}
	if a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return true
	}
	for _, meta := range propMetadataV6 {
		if a == meta {
			return true
		}
	}
	return false
}

func propOracleExplicitLoopback(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" || a.Is4In6() {
		return false
	}
	if a.Is4() {
		return a == netip.MustParseAddr("127.0.0.1")
	}
	return a == netip.MustParseAddr("::1")
}

func propOracleStrictPort(port string) bool {
	if len(port) == 0 || len(port) > 5 || port[0] == '0' {
		return false
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func propOracleIsTransitionAddr(a netip.Addr) bool {
	if !a.IsValid() || !a.Is6() {
		return false
	}
	if a.Is4In6() {
		return true
	}
	b := a.As16()
	if b[0] == 0x20 && b[1] == 0x02 {
		return true
	}
	if b[0] == 0x20 && b[1] == 0x01 && b[2] == 0 && b[3] == 0 {
		return true
	}
	if b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b {
		allZero := true
		for i := 4; i < 12; i++ {
			if b[i] != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			return true
		}
	}
	zeroFirst12 := true
	for i := 0; i < 12; i++ {
		if b[i] != 0 {
			zeroFirst12 = false
			break
		}
	}
	if zeroFirst12 {
		return true
	}
	zeroFirst8 := true
	for i := 0; i < 8; i++ {
		if b[i] != 0 {
			zeroFirst8 = false
			break
		}
	}
	return zeroFirst8 && b[8] == 0xff && b[9] == 0xff && b[10] == 0 && b[11] == 0
}

type guardPropertyObservations struct {
	v4Blocked                 int
	v4Allowed                 int
	v4Private                 int
	v4CGNAT                   int
	v4Metadata                int
	v4ExplicitLoopbackAllowed int
	v6NativeBlocked           int
	v6NativeAllowed           int
	v6NativeSkippedTransition int
	v6NativeExplicitLoopback  int
	v6LinkLocalBlocked        int
	v6MetadataBlocked         int
	v6ULAAllowed              int
	embeddedMappedBlocked     int
	embeddedMappedAllowed     int
	embeddedTransitionBlocked int
	embeddedTransitionAllowed int
	portAccepted              int
	portRejected              int
	dnsAccepted               int
	dnsRejected               int
	credentialRejected        int
	controlRejected           int
	targetURLKept             int
	targetURLDropped          int
}

func propRandomBytes(rng *rand.Rand, b []byte) {
	for i := range b {
		b[i] = byte(rng.Intn(256))
	}
}

func propIPv4ForClass(rng *rand.Rand, class int, q int) netip.Addr {
	var b [4]byte
	switch class {
	case 0:
		propRandomBytes(rng, b[:])
	case 1:
		if q%3 == 0 {
			return netip.MustParseAddr("127.0.0.1")
		}
		b = [4]byte{127, byte(rng.Intn(256)), byte(rng.Intn(256)), byte(rng.Intn(256))}
	case 2:
		b = [4]byte{169, 254, byte(rng.Intn(256)), byte(rng.Intn(256))}
	case 3:
		b = [4]byte{10, byte(rng.Intn(256)), byte(rng.Intn(256)), byte(rng.Intn(256))}
	case 4:
		b = [4]byte{172, byte(16 + rng.Intn(16)), byte(rng.Intn(256)), byte(rng.Intn(256))}
	case 5:
		b = [4]byte{192, 168, byte(rng.Intn(256)), byte(rng.Intn(256))}
	case 6:
		b = [4]byte{100, byte(64 + rng.Intn(64)), byte(rng.Intn(256)), byte(rng.Intn(256))}
	default:
		switch q % 6 {
		case 0:
			return propMetadataV4[0]
		case 1:
			return propMetadataV4[1]
		case 2:
			return propMetadataV4[2]
		case 3:
			return propMetadataV4[3]
		case 4:
			return netip.AddrFrom4([4]byte{224, byte(rng.Intn(256)), byte(rng.Intn(256)), byte(rng.Intn(256))})
		default:
			b = [4]byte{198, 51, 100, byte(rng.Intn(256))}
		}
	}
	return netip.AddrFrom4(b)
}

func propIPv6ForClass(rng *rand.Rand, class int, q int) (netip.Addr, bool) {
	var b [16]byte
	switch class {
	case 0:
		propRandomBytes(rng, b[:])
		return netip.AddrFrom16(b), true
	case 1:
		b[15] = 1
		return netip.AddrFrom16(b), false
	case 2:
		b[0] = 0xfe
		b[1] = byte(0x80 | rng.Intn(0x40))
		propRandomBytes(rng, b[2:])
		return netip.AddrFrom16(b), false
	case 3:
		b[0] = byte(0xfc | rng.Intn(2))
		propRandomBytes(rng, b[1:])
		return netip.AddrFrom16(b), false
	case 4:
		return propMetadataV6[q%len(propMetadataV6)], false
	default:
		if q%2 == 0 {
			return netip.MustParseAddr("::"), false
		}
		b[0] = 0xff
		b[1] = byte(rng.Intn(16))
		propRandomBytes(rng, b[2:])
		return netip.AddrFrom16(b), false
	}
}

func propEmbeddedIPv4(rng *rand.Rand, class int, q int) netip.Addr {
	switch class {
	case 0:
		var b [4]byte
		propRandomBytes(rng, b[:])
		return netip.AddrFrom4(b)
	case 1:
		if q%3 == 0 {
			return netip.MustParseAddr("127.0.0.1")
		}
		return netip.AddrFrom4([4]byte{127, byte(rng.Intn(256)), byte(rng.Intn(256)), byte(rng.Intn(256))})
	case 2:
		return propMetadataV4[0]
	case 3:
		return propMetadataV4[1]
	case 4:
		switch q % 3 {
		case 0:
			return netip.AddrFrom4([4]byte{10, byte(rng.Intn(256)), byte(rng.Intn(256)), byte(rng.Intn(256))})
		case 1:
			return netip.AddrFrom4([4]byte{192, 168, byte(rng.Intn(256)), byte(rng.Intn(256))})
		default:
			return netip.AddrFrom4([4]byte{100, byte(64 + rng.Intn(64)), byte(rng.Intn(256)), byte(rng.Intn(256))})
		}
	default:
		return netip.AddrFrom4([4]byte{198, 51, 100, byte(rng.Intn(256))})
	}
}

func propEmbedTransition(kind int, v4 netip.Addr) netip.Addr {
	b4 := v4.As4()
	var b [16]byte
	switch kind % 6 {
	case 0: // ::ffff:a.b.c.d
		b[10], b[11] = 0xff, 0xff
		copy(b[12:], b4[:])
	case 1: // ::a.b.c.d
		copy(b[12:], b4[:])
	case 2: // ::ffff:0:a.b.c.d
		b[8], b[9] = 0xff, 0xff
		copy(b[12:], b4[:])
	case 3: // 64:ff9b::a.b.c.d
		b[0], b[1], b[2], b[3] = 0x00, 0x64, 0xff, 0x9b
		copy(b[12:], b4[:])
	case 4: // 2002:a.b.c.d::
		b[0], b[1] = 0x20, 0x02
		copy(b[2:6], b4[:])
	default: // 2001:0:192.0.2.1:flags:^a.^b.^c.^d
		b[0], b[1] = 0x20, 0x01
		b[4], b[5], b[6], b[7] = 192, 0, 2, 1
		for i := 0; i < 4; i++ {
			b[12+i] = ^b4[i]
		}
	}
	return netip.AddrFrom16(b)
}

func propRandomLabel(rng *rand.Rand, maxLen int) string {
	length := 1 + rng.Intn(maxLen)
	b := make([]byte, length)
	for i := range b {
		switch n := rng.Intn(37); {
		case n < 26:
			b[i] = byte('a' + n)
		case n < 36:
			b[i] = byte('0' + (n - 26))
		default:
			b[i] = '-'
		}
	}
	if b[0] == '-' {
		b[0] = 'a'
	}
	if b[length-1] == '-' {
		b[length-1] = 'z'
	}
	return string(b)
}

func propValidHost(rng *rand.Rand) string {
	labelCount := 2 + rng.Intn(3)
	labels := make([]string, labelCount)
	for i := 0; i < labelCount-1; i++ {
		labels[i] = propRandomLabel(rng, 20)
	}
	lastLen := 1 + rng.Intn(12)
	last := make([]byte, lastLen)
	for i := range last {
		last[i] = byte('a' + rng.Intn(26))
	}
	labels[labelCount-1] = string(last)
	return strings.Join(labels, ".")
}

func propInvalidHost(rng *rand.Rand, class int) string {
	host63 := strings.Repeat("a", 63)
	switch class % 8 {
	case 0:
		return "api." + strconv.Itoa(1000+rng.Intn(90000))
	case 1:
		return "api.0x" + strconv.FormatInt(int64(1+rng.Intn(0xffff)), 16)
	case 2:
		return "api_" + strconv.Itoa(rng.Intn(100)) + ".acme.test"
	case 3:
		return "-" + propRandomLabel(rng, 12) + ".acme.test"
	case 4:
		return propRandomLabel(rng, 12) + "-.acme.test"
	case 5:
		return strings.Repeat("a", 64) + ".acme.test"
	case 6:
		return host63 + "." + host63 + "." + host63 + "." + strings.Repeat("a", 62)
	default:
		return "api..acme.test"
	}
}

func propRandomToken(rng *rand.Rand) string {
	length := 8 + rng.Intn(9)
	b := make([]byte, length)
	for i := range b {
		if rng.Intn(2) == 0 {
			b[i] = byte('a' + rng.Intn(26))
		} else {
			b[i] = byte('0' + rng.Intn(10))
		}
	}
	return string(b)
}

// TestURLGuardSeededProperties verifies the endpoint URL and dial address guards
// against independent address-class oracles over 16 deterministic seeds. Every
// property evaluation is counted and checked for branch coverage after the calls.
func TestURLGuardSeededProperties(t *testing.T) {
	const (
		seeds      = 16
		iterations = 48
		total      = seeds * iterations
	)

	var obs guardPropertyObservations
	mutations := []string{"\r", "\n", "\t", "\x00", "\u0085", "\u200b", "\ufeff", "\u2060", "\\", "#", " ", "\u00a0"}

	for seedIdx := 0; seedIdx < seeds; seedIdx++ {
		seed := int64(20261228) + int64(seedIdx)*7919
		rng := rand.New(rand.NewSource(seed))

		for iter := 0; iter < iterations; iter++ {
			// 1. IPv4 literal address class.
			class := iter % 8
			q := iter / 8
			a4 := propIPv4ForClass(rng, class, q)
			wantBlocked := propOracleBlockedV4(a4)
			if got := isBlockedIP(a4); got != wantBlocked {
				t.Fatalf("seed %d iter %d: isBlockedIP(%s) = %v, want %v", seed, iter, a4, got, wantBlocked)
			}
			_, err := validateEndpointURL("https://" + a4.String() + "/health")
			wantReject := wantBlocked && !propOracleExplicitLoopback(a4)
			if wantReject {
				if !errors.Is(err, errEndpointHostBlocked) {
					t.Fatalf("seed %d iter %d: validateEndpointURL(%s) error = %v, want blocked", seed, iter, a4, err)
				}
			} else if err != nil {
				t.Fatalf("seed %d iter %d: validateEndpointURL(%s) unexpected error = %v", seed, iter, a4, err)
			}
			if wantBlocked {
				obs.v4Blocked++
			} else {
				obs.v4Allowed++
			}
			if a4.Is4() {
				b := a4.As4()
				switch {
				case b[0] == 10 || (b[0] == 172 && b[1] >= 16 && b[1] <= 31) || (b[0] == 192 && b[1] == 168):
					obs.v4Private++
				case b[0] == 100 && b[1] >= 64 && b[1] <= 127 && !wantBlocked:
					obs.v4CGNAT++
				}
			}
			for _, meta := range propMetadataV4 {
				if a4 == meta {
					obs.v4Metadata++
				}
			}
			if a4 == netip.MustParseAddr("127.0.0.1") && err == nil {
				obs.v4ExplicitLoopbackAllowed++
			}

			// 2. IPv6 native literal address class.
			v6Class := iter % 6
			v6Q := iter / 6
			a6, randomNative := propIPv6ForClass(rng, v6Class, v6Q)
			skipNative := randomNative && propOracleIsTransitionAddr(a6)
			if skipNative {
				obs.v6NativeSkippedTransition++
			} else {
				wantBlocked6 := propOracleBlockedV6Native(a6)
				if got := isBlockedIP(a6); got != wantBlocked6 {
					t.Fatalf("seed %d iter %d: isBlockedIP(%s) = %v, want %v", seed, iter, a6, got, wantBlocked6)
				}
				_, err6 := validateEndpointURL("https://[" + a6.String() + "]/health")
				wantReject6 := wantBlocked6 && !propOracleExplicitLoopback(a6)
				if wantReject6 {
					if !errors.Is(err6, errEndpointHostBlocked) {
						t.Fatalf("seed %d iter %d: validateEndpointURL([%s]) error = %v, want blocked", seed, iter, a6, err6)
					}
				} else if err6 != nil {
					t.Fatalf("seed %d iter %d: validateEndpointURL([%s]) unexpected error = %v", seed, iter, a6, err6)
				}
				if wantBlocked6 {
					obs.v6NativeBlocked++
				} else {
					obs.v6NativeAllowed++
				}
				if a6 == netip.MustParseAddr("::1") && err6 == nil {
					obs.v6NativeExplicitLoopback++
				}
				if a6.IsLinkLocalUnicast() {
					obs.v6LinkLocalBlocked++
				}
				for _, meta := range propMetadataV6 {
					if a6 == meta {
						obs.v6MetadataBlocked++
					}
				}
				if a6.Is6() && (a6.As16()[0] == 0xfc || a6.As16()[0] == 0xfd) && !wantBlocked6 {
					obs.v6ULAAllowed++
				}
			}

			// 3. IPv4-mapped and IPv6 transition encodings carrying an IPv4 address.
			embClass := v6Q % 6
			emb := propEmbeddedIPv4(rng, embClass, v6Q)
			kind := iter % 6
			transition := propEmbedTransition(kind, emb)
			wantBlockedEmb := propOracleBlockedV4(emb)
			if got := isBlockedIP(transition); got != wantBlockedEmb {
				t.Fatalf("seed %d iter %d: isBlockedIP(%s embedded %s kind %d) = %v, want %v",
					seed, iter, transition, emb, kind, got, wantBlockedEmb)
			}
			_, errEmb := validateEndpointURL("https://[" + transition.String() + "]/health")
			wantRejectEmb := wantBlockedEmb && !propOracleExplicitLoopback(transition)
			if wantRejectEmb {
				if !errors.Is(errEmb, errEndpointHostBlocked) {
					t.Fatalf("seed %d iter %d: validateEndpointURL([%s]) error = %v, want blocked", seed, iter, transition, errEmb)
				}
			} else if errEmb != nil {
				t.Fatalf("seed %d iter %d: validateEndpointURL([%s]) unexpected error = %v", seed, iter, transition, errEmb)
			}
			if kind == 0 {
				if wantBlockedEmb {
					obs.embeddedMappedBlocked++
				} else {
					obs.embeddedMappedAllowed++
				}
			} else {
				if wantBlockedEmb {
					obs.embeddedTransitionBlocked++
				} else {
					obs.embeddedTransitionAllowed++
				}
			}

			// 4. Port canonicalization and URL port validation.
			var port string
			switch iter % 8 {
			case 0:
				port = strconv.Itoa(1 + rng.Intn(65535))
			case 1:
				port = strconv.Itoa(rng.Intn(65536))
			case 2:
				port = "0"
			case 3:
				port = strconv.Itoa(65536 + rng.Intn(1000))
			case 4:
				port = "0" + strconv.Itoa(1+rng.Intn(999))
			case 5:
				port = "+" + strconv.Itoa(1+rng.Intn(65535))
			case 6:
				port = "-" + strconv.Itoa(1+rng.Intn(65535))
			default:
				port = strings.Repeat("9", 6+rng.Intn(3))
			}
			wantPortOK := propOracleStrictPort(port)
			if got := parseStrictPort(port); got != wantPortOK {
				t.Fatalf("seed %d iter %d: parseStrictPort(%q) = %v, want %v", seed, iter, port, got, wantPortOK)
			}
			_, errPort := validateEndpointURL("https://api.acme.test:" + port + "/health")
			if wantPortOK {
				if errPort != nil {
					t.Fatalf("seed %d iter %d: valid port %q rejected: %v", seed, iter, port, errPort)
				}
				obs.portAccepted++
			} else {
				if !errors.Is(errPort, errInvalidEndpointURL) {
					t.Fatalf("seed %d iter %d: invalid port %q error = %v, want invalid endpoint url", seed, iter, port, errPort)
				}
				obs.portRejected++
			}

			// 5. Valid and invalid DNS hostnames.
			validHost := propValidHost(rng)
			if _, err := validateEndpointURL("https://" + validHost + "/health"); err != nil {
				t.Fatalf("seed %d iter %d: valid host %q rejected: %v", seed, iter, validHost, err)
			}
			obs.dnsAccepted++
			invalidHost := propInvalidHost(rng, iter)
			if _, err := validateEndpointURL("https://" + invalidHost + "/health"); !errors.Is(err, errInvalidEndpointURL) {
				t.Fatalf("seed %d iter %d: invalid host %q error = %v, want invalid endpoint url", seed, iter, invalidHost, err)
			}
			obs.dnsRejected++

			// 6. Credentials embedded in URL userinfo are refused without leaking them.
			token := propRandomToken(rng)
			_, errCred := validateEndpointURL("https://alice:" + token + "@api.acme.test/health")
			if !errors.Is(errCred, errEndpointCredentials) {
				t.Fatalf("seed %d iter %d: credential URL error = %v, want credentials rejection", seed, iter, errCred)
			}
			if errCred != nil && (strings.Contains(errCred.Error(), token) || strings.Contains(errCred.Error(), "alice")) {
				t.Fatalf("seed %d iter %d: credential error leaked userinfo: %q", seed, iter, errCred.Error())
			}
			obs.credentialRejected++

			// 7. Control, format, space, backslash and fragment mutations are refused.
			mutated := "https://api.acme.test/health" + mutations[iter%len(mutations)] + "x"
			if _, err := validateEndpointURL(mutated); !errors.Is(err, errInvalidEndpointURL) {
				t.Fatalf("seed %d iter %d: mutated URL %q error = %v, want invalid endpoint url", seed, iter, mutated, err)
			}
			obs.controlRejected++

			// 8. Dashboard target URL normalization keeps safe HTTPS links and drops unsafe ones.
			if got := normalizeTargetURL("https://" + validHost + "/dash"); got != "https://"+validHost+"/dash" {
				t.Fatalf("seed %d iter %d: normalizeTargetURL valid host %q = %q", seed, iter, validHost, got)
			}
			obs.targetURLKept++
			if got := normalizeTargetURL("https://alice:" + token + "@api.acme.test/dash"); got != "" {
				t.Fatalf("seed %d iter %d: normalizeTargetURL credential URL = %q, want empty", seed, iter, got)
			}
			if got := normalizeTargetURL("http://" + validHost + "/dash"); got != "" {
				t.Fatalf("seed %d iter %d: normalizeTargetURL http URL = %q, want empty", seed, iter, got)
			}
			obs.targetURLDropped += 2
		}
	}

	// Post-call observation coverage gates prevent vacuous or silently skipped properties.
	if obs.v4Blocked == 0 || obs.v4Allowed == 0 || obs.v4Private == 0 || obs.v4CGNAT == 0 || obs.v4Metadata == 0 || obs.v4ExplicitLoopbackAllowed == 0 {
		t.Fatalf("ipv4 coverage incomplete: %+v", obs)
	}
	if obs.v4Blocked+obs.v4Allowed != total {
		t.Fatalf("ipv4 total = %d, want %d", obs.v4Blocked+obs.v4Allowed, total)
	}
	if obs.v6NativeBlocked == 0 || obs.v6NativeAllowed == 0 || obs.v6LinkLocalBlocked == 0 || obs.v6MetadataBlocked == 0 || obs.v6ULAAllowed == 0 || obs.v6NativeExplicitLoopback == 0 {
		t.Fatalf("ipv6 coverage incomplete: %+v", obs)
	}
	if obs.v6NativeBlocked+obs.v6NativeAllowed+obs.v6NativeSkippedTransition != total {
		t.Fatalf("ipv6 total = %d, want %d", obs.v6NativeBlocked+obs.v6NativeAllowed+obs.v6NativeSkippedTransition, total)
	}
	if obs.embeddedMappedBlocked == 0 || obs.embeddedMappedAllowed == 0 || obs.embeddedTransitionBlocked == 0 || obs.embeddedTransitionAllowed == 0 {
		t.Fatalf("transition coverage incomplete: %+v", obs)
	}
	if obs.embeddedMappedBlocked+obs.embeddedMappedAllowed+obs.embeddedTransitionBlocked+obs.embeddedTransitionAllowed != total {
		t.Fatalf("transition total = %d, want %d", obs.embeddedMappedBlocked+obs.embeddedMappedAllowed+obs.embeddedTransitionBlocked+obs.embeddedTransitionAllowed, total)
	}
	if obs.portAccepted == 0 || obs.portRejected == 0 || obs.portAccepted+obs.portRejected != total {
		t.Fatalf("port coverage incomplete: accepted=%d rejected=%d total=%d want=%d", obs.portAccepted, obs.portRejected, obs.portAccepted+obs.portRejected, total)
	}
	if obs.dnsAccepted != total || obs.dnsRejected != total {
		t.Fatalf("dns coverage = accepted:%d rejected:%d, want %d each", obs.dnsAccepted, obs.dnsRejected, total)
	}
	if obs.credentialRejected != total || obs.controlRejected != total {
		t.Fatalf("mutation coverage = credential:%d control:%d, want %d each", obs.credentialRejected, obs.controlRejected, total)
	}
	if obs.targetURLKept != total || obs.targetURLDropped != total*2 {
		t.Fatalf("target url coverage = kept:%d dropped:%d, want %d/%d", obs.targetURLKept, obs.targetURLDropped, total, total*2)
	}
}
