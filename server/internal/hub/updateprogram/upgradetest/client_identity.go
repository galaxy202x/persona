package upgradetest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/nwverse/persona/server/internal/proto"
)

// ClientFloors are the admission rules a fixture Hub starts with: the global floors and those of single build units.
type ClientFloors struct {
	Build, Protocol int
	Units           map[string]int64
}

// ClientIdentityHub is a running Hub that admits clients by the floors it was started with.
type ClientIdentityHub struct {
	URL, Token string
	// MAC authenticates a signed URL's payload for a target.
	MAC func(payload, target string) []byte
	// VoiceFallback passes the signed URL's verdict from a primary Hub to a member and returns the member's refusal.
	VoiceFallback func(signed string) string
}

type clientDeclaration struct {
	client, channel, build string
	protocol, minHub       int
}

func (c clientDeclaration) header() http.Header {
	h := http.Header{}
	for name, value := range map[string]string{
		"X-Persona-Client": c.client, "X-Persona-Channel": c.channel, "X-Persona-App-Build": c.build,
		"X-Persona-Client-Protocol": strconv.Itoa(c.protocol), "X-Persona-Min-Hub-Protocol": strconv.Itoa(c.minHub),
	} {
		if value != "" && value != "0" {
			h.Set(name, value)
		}
	}
	return h
}

func android(channel, build string) clientDeclaration {
	return clientDeclaration{"android/1.0", channel, build, proto.MinClientProtocol, proto.Protocol}
}

// clientHello is the part of a client_hello that says which build is connected.
type clientHello struct {
	Type     string `json:"type"`
	Platform string `json:"platform"`
	Channel  string `json:"channel"`
	Version  string `json:"version"`
	Build    string `json:"build"`
}

const identityTarget = "/api/v1/machines"

func (h ClientIdentityHub) request(t *testing.T, method, target string, header http.Header, body any) (string, []byte) {
	t.Helper()
	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	r, err := http.NewRequestWithContext(t.Context(), method, h.URL+target, &payload)
	if err != nil {
		t.Fatal(err)
	}
	r.Header = header
	response, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var refusal struct{ Code string }
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusConflict:
		if err := json.Unmarshal(raw, &refusal); err != nil || refusal.Code == "" {
			t.Fatalf("%s %s: conflict without a code: %s", method, target, raw)
		}
	default:
		t.Fatalf("%s %s: %d %s", method, target, response.StatusCode, raw)
	}
	return refusal.Code, raw
}

func (h ClientIdentityHub) authorized(c clientDeclaration) http.Header {
	header := c.header()
	header.Set("Authorization", "Bearer "+h.Token)
	return header
}

// socket connects with header and query, and then sends hello if there is one. It returns the refusal's code.
func (h ClientIdentityHub) socket(t *testing.T, header http.Header, query url.Values, hello *clientHello) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.URL, "http")+"/api/v1/ws?"+query.Encode(), &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	for {
		var event map[string]any
		if err := wsjson.Read(ctx, conn, &event); err != nil {
			t.Fatalf("socket ended without a verdict: %v", err)
		}
		switch event["type"] {
		case "error":
			code, _ := event["code"].(string)
			return code
		case "hello":
			if event["client_id"] == nil {
				continue // the refusal follows
			}
			if hello == nil {
				return ""
			}
			if err := wsjson.Write(ctx, conn, hello); err != nil {
				t.Fatal(err)
			}
		case "client_hello_ack":
			return ""
		}
	}
}

// signClaims signs target with exactly these claims, as an earlier Hub would have.
func (h ClientIdentityHub) signClaims(t *testing.T, target string, claims map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return target + "?sig=v1." + payload + "." + base64.RawURLEncoding.EncodeToString(h.MAC(payload, target))
}

func (h ClientIdentityHub) sign(t *testing.T, c clientDeclaration) string {
	t.Helper()
	code, raw := h.request(t, http.MethodPost, "/api/v1/auth/url-sign", h.authorized(c), map[string]any{"urls": []string{identityTarget}})
	var signed struct{ URLs []string }
	if code != "" || json.Unmarshal(raw, &signed) != nil || len(signed.URLs) != 1 {
		t.Fatalf("sign: %q %s", code, raw)
	}
	return signed.URLs[0]
}

// CheckClientIdentity checks that a running Hub gives one client one answer at every entry point.
func CheckClientIdentity(t *testing.T, start func(*testing.T, ClientFloors) ClientIdentityHub) {
	unit := func(floors map[string]int64) ClientFloors {
		return ClientFloors{Protocol: proto.MinClientProtocol, Units: floors}
	}
	t.Run("one answer everywhere", func(t *testing.T) {
		h := start(t, unit(map[string]int64{"android": 10, "android/beta": 100}))
		open := start(t, unit(nil)) // signs for clients the other one refuses, with the same key
		for _, test := range []struct{ name, channel, build, want string }{
			{"beta below its floor", "beta", "50", "app_too_old"},
			{"beta at its floor", "beta", "100", ""},
			{"stable between the two floors", "", "50", ""},
			{"named stable", "stable", "50", ""},
			{"stable below its floor", "", "9", "app_too_old"},
		} {
			t.Run(test.name, func(t *testing.T) {
				client := android(test.channel, test.build)
				check := func(entry, got string) {
					t.Helper()
					if got != test.want {
						t.Errorf("%s = %q, want %q", entry, got, test.want)
					}
				}
				code, _ := h.request(t, http.MethodGet, identityTarget, h.authorized(client), nil)
				check("HTTP", code)
				check("WebSocket headers", h.socket(t, h.authorized(client), nil, nil))
				noUnit := client
				noUnit.channel, noUnit.build = "", ""
				check("WebSocket query", h.socket(t, h.authorized(noUnit), url.Values{"channel": {test.channel}, "app_build": {test.build}}, nil))
				// Admitted as a current stable build; the hello says what it really is. A channel left out would keep
				// what the connection said.
				check("client_hello", h.socket(t, h.authorized(android("", "1000")), nil, &clientHello{
					Type: "client_hello", Platform: "android", Channel: cmp.Or(test.channel, "stable"), Version: "1.0", Build: test.build}))
				signed := open.sign(t, client)
				code, _ = h.request(t, http.MethodGet, signed, http.Header{}, nil)
				check("signed URL", code)
				check("voice fallback", h.VoiceFallback(signed))
			})
		}
	})
	t.Run("a signature without a platform", func(t *testing.T) {
		legacy := map[string]any{"e": time.Now().Add(time.Minute).Unix(), "r": "full", "app_build": 5,
			"client_protocol": proto.MinClientProtocol, "min_hub_protocol": proto.Protocol}
		get := func(h ClientIdentityHub, claims map[string]any, header http.Header, want string) {
			t.Helper()
			signed := h.signClaims(t, identityTarget, claims)
			if code, _ := h.request(t, http.MethodGet, signed, header, nil); code != want {
				t.Errorf("headers %v = %q, want %q", header, code, want)
			}
			if code := h.VoiceFallback(signed); code != want {
				t.Errorf("voice fallback = %q, want %q", code, want)
			}
		}
		// Build 5 is below both Android floors, but nothing signed says it is Android's, and headers cannot say so.
		h := start(t, unit(map[string]int64{"android": 10, "android/beta": 100}))
		get(h, legacy, http.Header{}, "")
		get(h, legacy, android("beta", "5").header(), "")
		// The global floor still applies, whatever the headers claim. Web stays exempt from it.
		h = start(t, ClientFloors{Build: 10, Protocol: proto.MinClientProtocol})
		get(h, legacy, android("", "1000").header(), "app_too_old")
		web := map[string]any{"e": legacy["e"], "r": "full", "web": true,
			"client_protocol": proto.MinClientProtocol, "min_hub_protocol": proto.Protocol}
		get(h, web, http.Header{}, "")
	})
	t.Run("global build floor", func(t *testing.T) {
		loose, strict := start(t, ClientFloors{Build: 10}), start(t, ClientFloors{Build: 10, Protocol: 2})
		web := func(minHub string) url.Values {
			q := url.Values{"platform": {"web"}, "client_protocol": {"1"}}
			if minHub != "" {
				q.Set("min_hub_protocol", minHub)
			}
			return q
		}
		for _, test := range []struct {
			name   string
			hub    ClientIdentityHub
			query  url.Values
			socket bool
			client clientDeclaration
			want   string
		}{
			{"web HTTP", loose, nil, false, clientDeclaration{"Web/1", "", "", 1, 1}, ""},
			{"web socket", loose, web("1"), true, clientDeclaration{}, ""},
			{"cli skips build floor", loose, nil, false, clientDeclaration{"cli/dev", "", "", 1, 1}, ""},
			{"old native app", loose, nil, false, clientDeclaration{"ios/1", "", "9", 1, 1}, "app_too_old"},
			{"native header wins", loose, web("1"), true, clientDeclaration{"android/1", "", "9", 0, 0}, "app_too_old"},
			{"no HTTP query exemption", loose, web("1"), false, clientDeclaration{"", "", "", 1, 1}, "app_too_old"},
			{"old tab", strict, web("1"), true, clientDeclaration{}, "app_too_old"},
			{"old hub", loose, web(strconv.Itoa(proto.Protocol + 1)), true, clientDeclaration{}, "hub_too_old"},
			{"missing protocol", loose, web(""), true, clientDeclaration{}, "app_too_old"},
		} {
			t.Run(test.name, func(t *testing.T) {
				var code string
				if test.socket {
					code = test.hub.socket(t, test.hub.authorized(test.client), test.query, nil)
				} else {
					code, _ = test.hub.request(t, http.MethodGet, identityTarget+"?"+test.query.Encode(), test.hub.authorized(test.client), nil)
				}
				if code != test.want {
					t.Fatalf("code = %q, want %q", code, test.want)
				}
			})
		}
	})
}
