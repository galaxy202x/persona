package feishubot

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"pgregory.net/rapid"
)

func TestRapidClampPingInterval(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var sec int
		switch rapid.IntRange(0, 5).Draw(t, "bucket") {
		case 0:
			sec = rapid.IntRange(math.MinInt, 0).Draw(t, "nonPositive")
		case 1:
			sec = rapid.IntRange(1, minPingSec-1).Draw(t, "belowMin")
		case 2:
			sec = rapid.IntRange(minPingSec, maxPingSec).Draw(t, "inRange")
		case 3:
			sec = rapid.IntRange(maxPingSec+1, math.MaxInt).Draw(t, "aboveMax")
		case 4:
			sec = rapid.SampledFrom([]int{
				math.MinInt, -1, 0, 1, minPingSec - 1, minPingSec,
				maxPingSec, maxPingSec + 1, math.MaxInt32, math.MaxInt,
				int(math.MaxInt64/int64(time.Second)) + 1,
			}).Draw(t, "boundary")
		default:
			sec = rapid.Int().Draw(t, "anyInt")
		}

		d, ok := clampPingInterval(sec)
		if sec <= 0 {
			if ok || d != 0 {
				t.Fatalf("clampPingInterval(%d) = (%s, %v), want (0, false)", sec, d, ok)
			}
			return
		}
		if !ok {
			t.Fatalf("clampPingInterval(%d) returned ok=false for positive seconds", sec)
		}
		minDur := minPingSec * time.Second
		maxDur := maxPingSec * time.Second
		if d < minDur || d > maxDur {
			t.Fatalf("clampPingInterval(%d) = %s, outside [%s, %s]", sec, d, minDur, maxDur)
		}
		if d%time.Second != 0 {
			t.Fatalf("clampPingInterval(%d) = %s, not whole seconds", sec, d)
		}
		if sec >= minPingSec && sec <= maxPingSec && d != time.Duration(sec)*time.Second {
			t.Fatalf("clampPingInterval(%d) = %s, want %ds", sec, d, sec)
		}
		if 2*d+pongGrace <= 0 {
			t.Fatalf("clampPingInterval(%d) = %s overflowed read deadline", sec, d)
		}
	})
}

func TestRapidSanitizeDialErrorStripsSignedQueries(t *testing.T) {
	schemes := []string{"http", "https", "ws", "wss", "HTTP", "HTTPS", "WS", "WSS"}
	hosts := []string{
		"msg-frontier.feishu.cn",
		"msg-frontier.larksuite.com:443",
		"127.0.0.1:8080",
		"[::1]:8080",
	}
	paths := []string{"", "/", "/ws", "/ws/v2", "/callback/ws/v2"}
	secretKeys := []string{"ticket", "access_key", "service_id", "device_id", "sig", "token"}

	rapid.Check(t, func(t *rapid.T) {
		scheme := rapid.SampledFrom(schemes).Draw(t, "scheme")
		host := rapid.SampledFrom(hosts).Draw(t, "host")
		path := rapid.SampledFrom(paths).Draw(t, "path")

		var secrets []string
		userPrefix := ""
		if rapid.Bool().Draw(t, "hasUserinfo") {
			user := "u" + rapid.StringMatching(`[a-z0-9]{6,12}`).Draw(t, "user")
			pass := "p" + rapid.StringMatching(`[a-z0-9]{6,12}`).Draw(t, "pass")
			userPrefix = user + ":" + pass + "@"
			secrets = append(secrets, user, pass)
		}

		paramCount := rapid.IntRange(1, 5).Draw(t, "paramCount")
		params := make([]string, 0, paramCount)
		for i := range paramCount {
			k := rapid.SampledFrom(secretKeys).Draw(t, fmt.Sprintf("key%d", i))
			v := "sec_" + rapid.StringMatching(`[a-zA-Z0-9_-]{8,16}`).Draw(t, fmt.Sprintf("val%d", i))
			if rapid.Bool().Draw(t, fmt.Sprintf("badEsc%d", i)) {
				v = "%ZZ" + v
			}
			params = append(params, k+"="+v)
			secrets = append(secrets, v, k+"=")
		}

		frag := ""
		if rapid.Bool().Draw(t, "hasFragment") {
			f := "frag_" + rapid.StringMatching(`[a-zA-Z0-9]{6,12}`).Draw(t, "frag")
			frag = "#" + f
			secrets = append(secrets, f)
		}

		rawURL := scheme + "://" + userPrefix + host + path + "?" + strings.Join(params, "&") + frag
		wantClean := strings.ToLower(scheme) + "://" + host + path

		var sentinel error
		switch rapid.IntRange(0, 2).Draw(t, "sentinel") {
		case 1:
			sentinel = context.Canceled
		case 2:
			sentinel = context.DeadlineExceeded
		}
		leaf := sentinel
		if leaf == nil {
			leaf = errors.New("connection reset by peer")
		}

		var orig error
		switch rapid.IntRange(0, 3).Draw(t, "shape") {
		case 0:
			orig = &url.Error{Op: "Get", URL: rawURL, Err: leaf}
		case 1:
			orig = fmt.Errorf("failed to WebSocket dial: %w", &url.Error{Op: "Get", URL: rawURL, Err: leaf})
		case 2:
			orig = fmt.Errorf("dial (%s): %w", rawURL, leaf)
		default:
			orig = fmt.Errorf("redirect from %q to %s: %w", rawURL, rawURL, leaf)
		}

		var resp *http.Response
		var statusCode int
		if rapid.Bool().Draw(t, "hasResp") {
			statusCode = rapid.SampledFrom([]int{400, 401, 403, 429, 500, 502, 503}).Draw(t, "status")
			resp = &http.Response{StatusCode: statusCode}
		}

		got := sanitizeDialError(orig, resp)
		if got == nil {
			t.Fatal("sanitizeDialError returned nil for non-nil error")
		}
		msg := got.Error()
		for _, secret := range secrets {
			if strings.Contains(msg, secret) {
				t.Fatalf("sanitized error %q leaked %q (rawURL=%q)", msg, secret, rawURL)
			}
		}
		if strings.ContainsAny(msg, "?#") {
			t.Fatalf("sanitized error %q still contains query/fragment delimiter", msg)
		}
		if !strings.Contains(strings.ToLower(msg), wantClean) {
			t.Fatalf("sanitized error %q lost clean URL %q", msg, wantClean)
		}
		if statusCode > 0 && !strings.Contains(msg, fmt.Sprintf("%d", statusCode)) {
			t.Fatalf("sanitized error %q lost HTTP status %d", msg, statusCode)
		}
		if sentinel != nil && !errors.Is(got, sentinel) {
			t.Fatalf("sanitized error %q lost errors.Is(%v)", msg, sentinel)
		}
		var ue *url.Error
		if errors.As(got, &ue) {
			for _, secret := range secrets {
				if strings.Contains(ue.URL, secret) {
					t.Fatalf("unwrapped url.Error.URL %q leaked %q", ue.URL, secret)
				}
			}
			if strings.ContainsAny(ue.URL, "?#@") {
				t.Fatalf("unwrapped url.Error.URL %q retained sensitive delimiter", ue.URL)
			}
		}
	})
}

func TestRapidSanitizeHandshakeHeaders(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		token := "tok_" + rapid.StringMatching(`[a-zA-Z0-9]{8,16}`).Draw(t, "token")
		ctrl := rapid.SampledFrom([]string{"", "\r", "\n", "\r\n", "\t", "\x00", "\x1b", "\x7f"}).Draw(t, "ctrl")
		pad := strings.Repeat(rapid.SampledFrom([]string{"a", "中", "x "}).Draw(t, "padUnit"), rapid.IntRange(0, 90).Draw(t, "padCount"))
		status := rapid.SampledFrom([]string{"514", "403", "1000040343"}).Draw(t, "status") + ctrl
		sep := ctrl
		if sep == "" {
			sep = " "
		}
		msg := fmt.Sprintf("err%swss://u:p@frontier.feishu.cn/ws?ticket=%s /rel?access_key=%s %s", sep, token, token, pad)

		resp := &http.Response{
			StatusCode: http.StatusForbidden,
			Header: http.Header{
				"Handshake-Status": []string{status},
				"Handshake-Msg":    []string{msg},
			},
		}
		got := sanitizeDialError(errors.New("handshake rejected"), resp)
		text := got.Error()
		if !strings.HasPrefix(text, "handshake: ") {
			t.Fatalf("got %q, want handshake prefix", text)
		}
		detail := strings.TrimPrefix(text, "handshake: ")
		if len(detail) > maxHandshakeHeaderBytes {
			t.Fatalf("detail len = %d > %d: %q", len(detail), maxHandshakeHeaderBytes, detail)
		}
		if !utf8.ValidString(detail) {
			t.Fatalf("detail is not valid UTF-8: %q", detail)
		}
		for _, r := range text {
			if unicode.IsControl(r) {
				t.Fatalf("text contains control char %U: %q", r, text)
			}
		}
		for _, forbidden := range []string{token, "ticket=", "access_key=", "u:p", "?"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("handshake error %q leaked %q", text, forbidden)
			}
		}
		canceled := sanitizeDialError(context.DeadlineExceeded, resp)
		if !errors.Is(canceled, context.DeadlineExceeded) {
			t.Fatalf("handshake error lost context.DeadlineExceeded")
		}
	})
}

func TestRapidConfigureAndReconnectBounds(t *testing.T) {
	intBoundaries := []int{
		math.MinInt, -100, -1, 0, 1, 4, 5, 9, 10, 30, 60, 61, 600, 601, math.MaxInt32, math.MaxInt,
	}
	authCodes := []int{1000040345, 10003, 10014, 99991660, 99991665}

	rapid.Check(t, func(t *rapid.T) {
		c, _ := newTestConn()
		drawInt := func(label string) int {
			if rapid.Bool().Draw(t, label+"_b") {
				return rapid.SampledFrom(intBoundaries).Draw(t, label+"_val")
			}
			return rapid.Int().Draw(t, label+"_any")
		}

		steps := rapid.IntRange(1, 6).Draw(t, "steps")
		for i := range steps {
			prevPing := c.pingEvery()
			prevInterval, prevNonce := c.reconnectPolicy()
			cfg := &clientConfig{
				PingInterval:      drawInt(fmt.Sprintf("ping_%d", i)),
				ReconnectInterval: drawInt(fmt.Sprintf("interval_%d", i)),
				ReconnectNonce:    drawInt(fmt.Sprintf("nonce_%d", i)),
			}
			c.configure(cfg)

			gotPing := c.pingEvery()
			if cfg.PingInterval <= 0 && gotPing != prevPing {
				t.Fatalf("non-positive PingInterval %d overwrote ping %s -> %s", cfg.PingInterval, prevPing, gotPing)
			}
			if gotPing < minPingSec*time.Second || gotPing > maxPingSec*time.Second {
				t.Fatalf("ping %s outside [%ds, %ds]", gotPing, minPingSec, maxPingSec)
			}

			gotInterval, gotNonce := c.reconnectPolicy()
			if cfg.ReconnectInterval <= 0 && gotInterval != prevInterval {
				t.Fatalf("non-positive ReconnectInterval %d overwrote interval %s -> %s", cfg.ReconnectInterval, prevInterval, gotInterval)
			}
			if cfg.ReconnectInterval <= 0 && cfg.ReconnectNonce <= 0 && gotNonce != prevNonce {
				t.Fatalf("non-positive reconnect config overwrote nonce %s -> %s", prevNonce, gotNonce)
			}
			if gotInterval != 0 && (gotInterval < botcodec.WSMinReconnectInterval || gotInterval > botcodec.WSMaxReconnectInterval) {
				t.Fatalf("reconnectInterval %s outside [%s, %s]", gotInterval, botcodec.WSMinReconnectInterval, botcodec.WSMaxReconnectInterval)
			}
			if gotNonce < 0 || gotNonce > botcodec.WSMaxReconnectNonce {
				t.Fatalf("reconnectNonce %s outside [0, %s]", gotNonce, botcodec.WSMaxReconnectNonce)
			}
		}

		rawRand := rapid.Int64().Draw(t, "rand")
		c.randInt64N = func(int64) int64 { return rawRand }
		backoff := time.Duration(rapid.Int64().Draw(t, "backoff"))

		var retryAfter time.Duration
		var err error
		switch rapid.IntRange(0, 3).Draw(t, "errKind") {
		case 0:
			err = errors.New("disconnect")
		case 1:
			code := rapid.SampledFrom(authCodes).Draw(t, "authCode")
			err = &APIError{Op: "endpoint", Code: code, Msg: "rejected"}
		case 2:
			retryAfter = time.Duration(rapid.Int64().Draw(t, "retryAfter"))
			err = errors.New("429")
		default:
			code := rapid.Int().Draw(t, "anyCode")
			retryAfter = time.Duration(rapid.Int64().Draw(t, "anyRetryAfter"))
			err = &APIError{Op: "endpoint", Code: code, Msg: "err"}
		}

		wait := c.nextReconnectWait(backoff, retryAfter, err)
		if wait < 0 || wait > botcodec.WSMaxReconnectDelay {
			t.Fatalf("nextReconnectWait = %s outside [0, %s]", wait, botcodec.WSMaxReconnectDelay)
		}
		if botcodec.WSEndpointAuthRejected(errorCode(err)) && wait < botcodec.WSAuthRejectionCooldown {
			t.Fatalf("auth rejection wait = %s < %s", wait, botcodec.WSAuthRejectionCooldown)
		}
	})
}
