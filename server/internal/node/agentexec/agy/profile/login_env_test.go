package profile

import (
	"bytes"
	"net/url"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestAgyLoginOutputANSIAndPunctuatedOAuthURL(t *testing.T) {
	t.Parallel()

	baseURL := "https://accounts.google.com/o/oauth2/v2/auth?client_id=12345.apps.googleusercontent.com&response_type=code&state=abc_123"
	cases := []struct {
		name string
		line string
	}{
		{"ANSI SGR underline around URL", "\x1b[4m" + baseURL + "\x1b[0m\n"},
		{"ANSI SGR color ending at response_type=code", "\x1b[36mhttps://accounts.google.com/o/oauth2/v2/auth?client_id=12345.apps.googleusercontent.com&state=abc_123&response_type=code\x1b[0m\n"},
		{"OSC 8 BEL-terminated hyperlink", "\x1b]8;;" + baseURL + "\x07Open Google\x1b]8;;\x07\n"},
		{"OSC 8 ST-terminated hyperlink", "\x1b]8;;" + baseURL + "\x1b\\Open Google\x1b]8;;\x1b\\\n"},
		{"parenthesized URL with trailing period", "Visit (" + baseURL + ").\n"},
		{"bracketed URL with trailing semicolon", "[" + baseURL + "];\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			w := &agyLoginOutput{out: &out}
			if _, err := w.Write([]byte(tc.line)); err != nil {
				t.Fatalf("Write: %v", err)
			}
			w.flush()
			got := out.String()
			if !strings.Contains(got, "https://accounts.google.com/o/oauth2/v2/auth?") {
				t.Fatalf("expected OAuth URL to be printed for %q, got %q", tc.line, got)
			}
			lines := strings.Split(strings.TrimSpace(got), "\n")
			parsed, err := url.Parse(lines[len(lines)-1])
			if err != nil {
				t.Fatalf("printed URL invalid: %v (got %q)", err, got)
			}
			if parsed.Query().Get("state") != "abc_123" {
				t.Fatalf("state = %q, want %q (url=%q)", parsed.Query().Get("state"), "abc_123", parsed.String())
			}
			if parsed.Query().Get("response_type") != "code" {
				t.Fatalf("response_type = %q, want %q", parsed.Query().Get("response_type"), "code")
			}
		})
	}
}

func TestAgyOAuthAuthorizationURLRejectsWrongSchemePathAndControlBytes(t *testing.T) {
	t.Parallel()

	bad := []string{
		"http://accounts.google.com/o/oauth2/v2/auth?client_id=1.apps.googleusercontent.com&response_type=code",
		"https://accounts.google.com/other?client_id=1.apps.googleusercontent.com&response_type=code",
		"https://accounts.google.com/o/oauth2/v2/auth?client_id=1.apps.googleusercontent.com&response_type=code&state=bad%1bval",
		"https://accounts.google.com/o/oauth2/v2/auth?client_id=1.apps.googleusercontent.com&response_type=code&state=bad%07val",
	}
	for _, raw := range bad {
		if got := agyOAuthAuthorizationURL(raw); got != "" {
			t.Fatalf("agyOAuthAuthorizationURL(%q) = %q, want empty", raw, got)
		}
	}
}

func TestWithoutEnvForOSWindowsCaseInsensitive(t *testing.T) {
	t.Parallel()

	environ := []string{
		"UserProfile=C:\\Users\\Alice",
		"Gemini_Api_Key=secret",
		"AGY_EXTRA_FLAG=1",
		"agy_extra_other=2",
		"KEEP_VAR=ok",
	}
	clear := []string{"USERPROFILE", "GEMINI_API_KEY", "AGY_EXTRA_*"}

	gotWin := withoutEnvForOS(environ, clear, true)
	if len(gotWin) != 1 || gotWin[0] != "KEEP_VAR=ok" {
		t.Fatalf("Windows withoutEnvForOS = %v, want [KEEP_VAR=ok]", gotWin)
	}

	gotPosix := withoutEnvForOS(environ, clear, false)
	if len(gotPosix) != 4 {
		t.Fatalf("POSIX withoutEnvForOS = %v, want 4 entries (only exact AGY_EXTRA_FLAG removed)", gotPosix)
	}
}

func TestRapidAgyLoginOutputExtractsCleanOAuthURL(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		clientPrefix := rapid.StringMatching(`[a-z0-9-]{3,16}`).Draw(rt, "client")
		state := rapid.StringMatching(`[A-Za-z0-9_-]{4,20}`).Draw(rt, "state")
		prefix := rapid.SampledFrom([]string{"", "Open ", "\x1b[4m", "\x1b]8;;", "("}).Draw(rt, "prefix")
		suffix := rapid.SampledFrom([]string{"", "\x1b[0m", "\x07click\x1b]8;;\x07", ").", "];", ","}).Draw(rt, "suffix")

		rawURL := "https://accounts.google.com/o/oauth2/v2/auth?client_id=" + clientPrefix + ".apps.googleusercontent.com&response_type=code&state=" + state
		line := prefix + rawURL + suffix + "\n"

		var out bytes.Buffer
		w := &agyLoginOutput{out: &out}
		_, _ = w.Write([]byte(line))
		w.flush()
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) < 2 {
			rt.Fatalf("no URL emitted for line %q", line)
		}
		u, err := url.Parse(lines[len(lines)-1])
		if err != nil {
			rt.Fatalf("invalid emitted URL %q: %v", lines[len(lines)-1], err)
		}
		if u.Query().Get("state") != state || u.Query().Get("response_type") != "code" {
			rt.Fatalf("corrupted query in %q (want state=%q)", u.String(), state)
		}
	})
}
