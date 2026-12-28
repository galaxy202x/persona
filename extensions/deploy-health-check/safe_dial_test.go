package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

type recordingAddr string

func (a recordingAddr) Network() string { return "tcp" }
func (a recordingAddr) String() string  { return string(a) }

type recordingConn struct {
	name   string
	closed atomic.Bool
}

func (c *recordingConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *recordingConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c *recordingConn) Close() error                     { c.closed.Store(true); return nil }
func (c *recordingConn) LocalAddr() net.Addr              { return recordingAddr("local") }
func (c *recordingConn) RemoteAddr() net.Addr             { return recordingAddr(c.name) }
func (c *recordingConn) SetDeadline(time.Time) error      { return nil }
func (c *recordingConn) SetReadDeadline(time.Time) error  { return nil }
func (c *recordingConn) SetWriteDeadline(time.Time) error { return nil }

func dialPolicyContext(policy dialTargetPolicy) context.Context {
	return context.WithValue(context.Background(), dialContextKey{}, policy)
}

func TestSafeDialFailsOverAcrossValidatedAddresses(t *testing.T) {
	var dialed []string
	firstErr := errors.New("first dial failed")
	v := &Verifier{
		lookupIP: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("198.51.100.10"), netip.MustParseAddr("198.51.100.11")}, nil
		},
		dialRaw: func(_ context.Context, _ string, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			if len(dialed) == 1 {
				return nil, firstErr
			}
			return &recordingConn{name: addr}, nil
		},
	}

	conn, err := v.safeDialContext(dialPolicyContext(dialTargetPolicy{}), "tcp", "health.acme.test:8443")
	if err != nil {
		t.Fatalf("safeDialContext unexpected error: %v", err)
	}
	if conn == nil {
		t.Fatal("safeDialContext returned nil connection after failover")
	}
	rc, ok := conn.(*recordingConn)
	if !ok || rc.name != "198.51.100.11:8443" {
		t.Fatalf("safeDialContext returned %#v, want connection to second validated address", conn)
	}
	if rc.closed.Load() {
		t.Fatal("returned connection must stay open")
	}
	if len(dialed) != 2 || dialed[0] != "198.51.100.10:8443" || dialed[1] != "198.51.100.11:8443" {
		t.Fatalf("dial order = %v, want both validated addresses in order", dialed)
	}
}

func TestSafeDialReturnsLastErrorWhenAllAttemptsFail(t *testing.T) {
	var dialed []string
	firstErr := errors.New("first dial failed")
	secondErr := errors.New("second dial failed")
	v := &Verifier{
		lookupIP: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("198.51.100.20"), netip.MustParseAddr("198.51.100.21")}, nil
		},
		dialRaw: func(_ context.Context, _ string, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			if len(dialed) == 1 {
				return nil, firstErr
			}
			return nil, secondErr
		},
	}

	conn, err := v.safeDialContext(dialPolicyContext(dialTargetPolicy{}), "tcp", "health.acme.test:443")
	if conn != nil {
		t.Fatalf("expected nil connection, got %#v", conn)
	}
	if !errors.Is(err, secondErr) {
		t.Fatalf("safeDialContext error = %v, want last dial error %v", err, secondErr)
	}
	if errors.Is(err, errEndpointHostBlocked) {
		t.Fatalf("dial failure must not be misreported as blocked host: %v", err)
	}
	if len(dialed) != 2 || dialed[0] != "198.51.100.20:443" || dialed[1] != "198.51.100.21:443" {
		t.Fatalf("dialed = %v, want both validated addresses", dialed)
	}
}

func TestSafeDialStopsOnContextCancelBetweenAttempts(t *testing.T) {
	t.Run("cancel after first dial failure", func(t *testing.T) {
		ctx, cancel := context.WithCancel(dialPolicyContext(dialTargetPolicy{}))
		defer cancel()
		var dialed []string
		v := &Verifier{
			lookupIP: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("198.51.100.30"), netip.MustParseAddr("198.51.100.31")}, nil
			},
			dialRaw: func(_ context.Context, _ string, addr string) (net.Conn, error) {
				dialed = append(dialed, addr)
				cancel()
				return nil, errors.New("first dial failed")
			},
		}
		conn, err := v.safeDialContext(ctx, "tcp", "health.acme.test:443")
		if conn != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("safeDialContext = (%#v, %v), want (nil, context.Canceled)", conn, err)
		}
		if len(dialed) != 1 || dialed[0] != "198.51.100.30:443" {
			t.Fatalf("dialed = %v, want only first address before cancellation", dialed)
		}
	})

	t.Run("pre-canceled context never resolves or dials", func(t *testing.T) {
		ctx, cancel := context.WithCancel(dialPolicyContext(dialTargetPolicy{}))
		cancel()
		var lookups atomic.Int32
		var dials atomic.Int32
		v := &Verifier{
			lookupIP: func(context.Context, string) ([]netip.Addr, error) {
				lookups.Add(1)
				return []netip.Addr{netip.MustParseAddr("198.51.100.32")}, nil
			},
			dialRaw: func(context.Context, string, string) (net.Conn, error) {
				dials.Add(1)
				return nil, errors.New("must not dial")
			},
		}
		conn, err := v.safeDialContext(ctx, "tcp", "health.acme.test:443")
		if conn != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("safeDialContext = (%#v, %v), want (nil, context.Canceled)", conn, err)
		}
		if lookups.Load() != 0 || dials.Load() != 0 {
			t.Fatalf("pre-canceled dial performed lookup=%d dial=%d, want 0/0", lookups.Load(), dials.Load())
		}
	})
}

func TestSafeDialRejectsBadLookupResults(t *testing.T) {
	lookupErr := errors.New("lookup failed s3cr3t-token")
	cases := []struct {
		name      string
		addrs     []netip.Addr
		lookupErr error
		wantErr   error
		wantMsg   string
	}{
		{
			name:    "empty resolution",
			wantMsg: "no resolved addresses",
		},
		{
			name:    "zoned ipv6 resolution",
			addrs:   []netip.Addr{netip.MustParseAddr("fe80::1").WithZone("eth0")},
			wantErr: errEndpointHostBlocked,
		},
		{
			name:    "invalid zero address",
			addrs:   []netip.Addr{{}},
			wantErr: errEndpointHostBlocked,
		},
		{
			name:    "mixed public and metadata",
			addrs:   []netip.Addr{netip.MustParseAddr("198.51.100.10"), netip.MustParseAddr("169.254.169.254")},
			wantErr: errEndpointHostBlocked,
		},
		{
			name:    "mapped loopback",
			addrs:   []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.1")},
			wantErr: errEndpointHostBlocked,
		},
		{
			name:      "lookup error propagates",
			lookupErr: lookupErr,
			wantErr:   lookupErr,
		},
	}
	var blocked, empty, lookupFailures int
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dials atomic.Int32
			v := &Verifier{
				lookupIP: func(context.Context, string) ([]netip.Addr, error) {
					if tc.lookupErr != nil {
						return nil, tc.lookupErr
					}
					return tc.addrs, nil
				},
				dialRaw: func(context.Context, string, string) (net.Conn, error) {
					dials.Add(1)
					return nil, errors.New("must not dial")
				},
			}
			conn, err := v.safeDialContext(dialPolicyContext(dialTargetPolicy{}), "tcp", "health.acme.test:443")
			if conn != nil {
				t.Fatalf("expected nil conn, got %#v", conn)
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
			} else if err == nil || err.Error() != tc.wantMsg {
				t.Fatalf("error = %v, want message %q", err, tc.wantMsg)
			}
			if dials.Load() != 0 {
				t.Fatalf("blocked lookup result dialed %d time(s)", dials.Load())
			}
			switch {
			case tc.wantErr == errEndpointHostBlocked:
				blocked++
			case tc.wantErr == lookupErr:
				lookupFailures++
			default:
				empty++
			}
		})
	}
	if blocked == 0 || empty == 0 || lookupFailures == 0 || blocked+empty+lookupFailures != len(cases) {
		t.Fatalf("observation mismatch: blocked=%d empty=%d lookupFailures=%d cases=%d", blocked, empty, lookupFailures, len(cases))
	}
}

func TestSafeDialLiteralAddressPolicies(t *testing.T) {
	privDial := netip.AddrFrom4([4]byte{10, 0, 0, 1}).String()
	privDialPort := privDial + ":443"
	privMappedAddr := "[::ffff:" + privDial + "]:443"
	privMappedSpec := "::ffff:" + privDial
	cases := []struct {
		name     string
		addr     string
		policy   dialTargetPolicy
		lookup   []netip.Addr
		wantErr  error
		wantDial string
	}{
		{name: "public ipv4 literal", addr: "198.51.100.40:443", wantDial: "198.51.100.40:443"},
		{name: "public ipv6 literal", addr: "[2001:db8::1]:443", wantDial: "[2001:db8::1]:443"},
		{name: "mapped private unmaps to ipv4", addr: privMappedAddr, wantDial: privDialPort},
		{name: "mapped cgnat unmaps to ipv4", addr: "[::ffff:100.64.0.1]:443", wantDial: "100.64.0.1:443"},
		{name: "loopback allowed when policy permits", addr: "127.0.0.1:8080", policy: dialTargetPolicy{allowDirectLoopback: true}, wantDial: "127.0.0.1:8080"},
		{name: "loopback denied by default", addr: "127.0.0.1:8080", wantErr: errEndpointHostBlocked},
		{name: "loopback ipv6 allowed when policy permits", addr: "[::1]:8080", policy: dialTargetPolicy{allowDirectLoopback: true}, wantDial: "[::1]:8080"},
		{name: "loopback ipv6 denied by default", addr: "[::1]:8080", wantErr: errEndpointHostBlocked},
		{name: "mapped loopback denied even when loopback permitted", addr: "[::ffff:127.0.0.1]:8080", policy: dialTargetPolicy{allowDirectLoopback: true}, wantErr: errEndpointHostBlocked},
		{name: "metadata denied even when loopback permitted", addr: "169.254.169.254:443", policy: dialTargetPolicy{allowDirectLoopback: true}, wantErr: errEndpointHostBlocked},
		{name: "alibaba metadata denied", addr: "100.100.100.200:443", wantErr: errEndpointHostBlocked},
		{name: "link local ipv6 denied", addr: "[fe80::1]:443", wantErr: errEndpointHostBlocked},
		{name: "zoned ipv6 literal denied", addr: "[fe80::1%eth0]:443", wantErr: errEndpointHostBlocked},
		{name: "multicast denied", addr: "224.0.0.1:443", wantErr: errEndpointHostBlocked},
		{name: "unspecified denied", addr: "0.0.0.0:443", wantErr: errEndpointHostBlocked},
		{name: "nat64 metadata denied", addr: "[64:ff9b::a9fe:a9fe]:443", wantErr: errEndpointHostBlocked},
		{name: "6to4 loopback denied", addr: "[2002:7f00:1::]:443", wantErr: errEndpointHostBlocked},
		{name: "port zero denied", addr: "198.51.100.40:0", wantErr: errEndpointHostBlocked},
		{name: "port leading zero denied", addr: "198.51.100.40:0443", wantErr: errEndpointHostBlocked},
		{name: "port overflow denied", addr: "198.51.100.40:65536", wantErr: errEndpointHostBlocked},
		{name: "missing port denied", addr: "198.51.100.40", wantErr: errEndpointHostBlocked},
		{name: "non numeric port denied", addr: "198.51.100.40:https", wantErr: errEndpointHostBlocked},
		{name: "localhost resolution explicit loopback", addr: "localhost:8080", policy: dialTargetPolicy{allowDirectLoopback: true}, lookup: []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")}, wantDial: "127.0.0.1:8080"},
		{name: "localhost resolution metadata denied", addr: "localhost:8080", policy: dialTargetPolicy{allowDirectLoopback: true}, lookup: []netip.Addr{netip.MustParseAddr("169.254.169.254")}, wantErr: errEndpointHostBlocked},
		{name: "localhost mixed loopback and public denied", addr: "localhost:8080", policy: dialTargetPolicy{allowDirectLoopback: true}, lookup: []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("198.51.100.10")}, wantErr: errEndpointHostBlocked},
		{name: "localhost mapped loopback denied", addr: "localhost:8080", policy: dialTargetPolicy{allowDirectLoopback: true}, lookup: []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.1")}, wantErr: errEndpointHostBlocked},
		{name: "localhost denied without loopback policy", addr: "localhost:8080", lookup: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, wantErr: errEndpointHostBlocked},
		{name: "dns public ipv6 literal dial", addr: "health.acme.test:443", lookup: []netip.Addr{netip.MustParseAddr("2001:db8::42")}, wantDial: "[2001:db8::42]:443"},
		{name: "dns mapped private dials unmapped ipv4", addr: "health.acme.test:443", lookup: []netip.Addr{netip.MustParseAddr(privMappedSpec)}, wantDial: privDialPort},
		{name: "dns mapped loopback denied", addr: "health.acme.test:443", lookup: []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.1")}, wantErr: errEndpointHostBlocked},
	}

	var dialedCount, blockedCount, lookupCount int
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dialed []string
			var lookups atomic.Int32
			v := &Verifier{
				lookupIP: func(context.Context, string) ([]netip.Addr, error) {
					lookups.Add(1)
					return tc.lookup, nil
				},
				dialRaw: func(_ context.Context, _ string, addr string) (net.Conn, error) {
					dialed = append(dialed, addr)
					return &recordingConn{name: addr}, nil
				},
			}
			conn, err := v.safeDialContext(dialPolicyContext(tc.policy), "tcp", tc.addr)
			if tc.wantErr != nil {
				if conn != nil || !errors.Is(err, tc.wantErr) {
					t.Fatalf("safeDialContext(%q) = (%#v, %v), want (nil, %v)", tc.addr, conn, err, tc.wantErr)
				}
				if len(dialed) != 0 {
					t.Fatalf("blocked address %q dialed %v", tc.addr, dialed)
				}
				blockedCount++
				return
			}
			if err != nil || conn == nil {
				t.Fatalf("safeDialContext(%q) = (%#v, %v), want success", tc.addr, conn, err)
			}
			if len(dialed) != 1 || dialed[0] != tc.wantDial {
				t.Fatalf("dialed = %v, want [%s]", dialed, tc.wantDial)
			}
			dialedCount++
			if lookups.Load() > 0 {
				lookupCount++
			}
		})
	}
	if dialedCount == 0 || blockedCount == 0 || lookupCount == 0 || dialedCount+blockedCount != len(cases) {
		t.Fatalf("observation mismatch: dialed=%d blocked=%d lookups=%d cases=%d", dialedCount, blockedCount, lookupCount, len(cases))
	}
}

func TestSafeDialProxyPolicyBypass(t *testing.T) {
	cases := []struct {
		name     string
		addr     string
		policy   dialTargetPolicy
		wantErr  error
		wantDial string
	}{
		{
			name:     "proxy loopback dials directly",
			addr:     "127.0.0.1:8080",
			policy:   dialTargetPolicy{viaProxy: true, proxyHostPort: "127.0.0.1:8080"},
			wantDial: "127.0.0.1:8080",
		},
		{
			name:     "proxy host comparison is case insensitive",
			addr:     "localhost:8080",
			policy:   dialTargetPolicy{viaProxy: true, proxyHostPort: "LOCALHOST:8080"},
			wantDial: "localhost:8080",
		},
		{
			name:    "different port is not treated as proxy",
			addr:    "127.0.0.1:8081",
			policy:  dialTargetPolicy{viaProxy: true, proxyHostPort: "127.0.0.1:8080"},
			wantErr: errEndpointHostBlocked,
		},
		{
			name:    "empty proxy host port disables bypass",
			addr:    "127.0.0.1:8080",
			policy:  dialTargetPolicy{viaProxy: true},
			wantErr: errEndpointHostBlocked,
		},
		{
			name:    "non proxy policy does not bypass loopback",
			addr:    "127.0.0.1:8080",
			policy:  dialTargetPolicy{proxyHostPort: "127.0.0.1:8080"},
			wantErr: errEndpointHostBlocked,
		},
		{
			name:     "non proxy destination still validates and dials",
			addr:     "198.51.100.40:443",
			policy:   dialTargetPolicy{viaProxy: true, proxyHostPort: "127.0.0.1:8080"},
			wantDial: "198.51.100.40:443",
		},
	}
	var bypass, blocked int
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dialed []string
			var lookups atomic.Int32
			v := &Verifier{
				lookupIP: func(context.Context, string) ([]netip.Addr, error) {
					lookups.Add(1)
					return nil, errors.New("lookup must not run for literal proxy address")
				},
				dialRaw: func(_ context.Context, _ string, addr string) (net.Conn, error) {
					dialed = append(dialed, addr)
					return &recordingConn{name: addr}, nil
				},
			}
			conn, err := v.safeDialContext(dialPolicyContext(tc.policy), "tcp", tc.addr)
			if tc.wantErr != nil {
				if conn != nil || !errors.Is(err, tc.wantErr) {
					t.Fatalf("safeDialContext(%q) = (%#v, %v), want (nil, %v)", tc.addr, conn, err, tc.wantErr)
				}
				if len(dialed) != 0 {
					t.Fatalf("blocked address dialed: %v", dialed)
				}
				blocked++
				return
			}
			if err != nil || conn == nil {
				t.Fatalf("safeDialContext(%q) = (%#v, %v), want success", tc.addr, conn, err)
			}
			if len(dialed) != 1 || dialed[0] != tc.wantDial {
				t.Fatalf("dialed = %v, want [%s]", dialed, tc.wantDial)
			}
			if lookups.Load() != 0 {
				t.Fatalf("literal address performed %d lookup(s)", lookups.Load())
			}
			bypass++
		})
	}
	if bypass == 0 || blocked == 0 || bypass+blocked != len(cases) {
		t.Fatalf("observation mismatch: bypass=%d blocked=%d cases=%d", bypass, blocked, len(cases))
	}
}
