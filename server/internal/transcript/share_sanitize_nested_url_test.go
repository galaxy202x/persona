package transcript

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestSanitizeShareTextRedactsNestedAndEncodedURLSecrets(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		want     string
		secrets  []string
		nfkcOnly bool
	}{
		{
			name:    "unencoded_nested_url_userinfo_in_query",
			in:      `https://app.example.com/cb?next=https://admin:synthetic-pw-1@internal.db:5432/prod&page=2`,
			want:    `https://app.example.com/cb?next=https://[REDACTED]@internal.db:5432/prod&page=2`,
			secrets: []string{"admin", "synthetic-pw-1"},
		},
		{
			name:    "unencoded_nested_url_sig_in_query",
			in:      `https://app.example.com/cb?next=https://api.example.com/dl?sig=synthetic-sig-1&page=2`,
			want:    `https://app.example.com/cb?next=https://api.example.com/dl?sig=[REDACTED]&page=2`,
			secrets: []string{"synthetic-sig-1"},
		},
		{
			name:    "percent_encoded_nested_url_userinfo_and_params",
			in:      `https://sso.example.com/login?next=https%3A%2F%2Fadmin%3Asynthetic-pw-2%40internal.db%2Fprod%3Ftoken%3Dsynthetic-tok-2%26sig%3Dsynthetic-sig-2%26page%3D2&ref=home`,
			want:    `https://sso.example.com/login?next=https%3A%2F%2F[REDACTED]%40internal.db%2Fprod%3Ftoken%3D[REDACTED]%26sig%3D[REDACTED]%26page%3D2&ref=home`,
			secrets: []string{"admin", "synthetic-pw-2", "synthetic-tok-2", "synthetic-sig-2"},
		},
		{
			name:    "double_encoded_chained_sso_redirect",
			in:      `https://sso1.example.com/in?next=https%3A%2F%2Fsso2.example.com%2Fin%3Fnext%3Dhttps%253A%252F%252Fadmin%253Asynthetic-pw-3%2540app.internal%252F%253Fsig%253Dsynthetic-sig-3%2526ok%253D1`,
			want:    `https://sso1.example.com/in?next=https%3A%2F%2Fsso2.example.com%2Fin%3Fnext%3Dhttps%253A%252F%252F[REDACTED]%2540app.internal%252F%253Fsig%253D[REDACTED]%2526ok%253D1`,
			secrets: []string{"admin", "synthetic-pw-3", "synthetic-sig-3"},
		},
		{
			name:    "percent_encoded_relative_redirect_query",
			in:      `https://sso.example.com/login?next=%2Fcallback%3Ftoken%3Dsynthetic-tok-4%26sig%3Dsynthetic-sig-4%26page%3D2`,
			want:    `https://sso.example.com/login?next=%2Fcallback%3Ftoken%3D[REDACTED]%26sig%3D[REDACTED]%26page%3D2`,
			secrets: []string{"synthetic-tok-4", "synthetic-sig-4"},
		},
		{
			name:    "unencoded_relative_redirect_sig",
			in:      `https://sso.example.com/login?next=/callback?sig=synthetic-sig-5&page=2`,
			want:    `https://sso.example.com/login?next=/callback?sig=[REDACTED]&page=2`,
			secrets: []string{"synthetic-sig-5"},
		},
		{
			name:    "protocol_relative_unencoded_and_encoded",
			in:      `https://sso.example.com/a?next=//alice:synthetic-pw-6@internal.db/dl?sig=synthetic-sig-6 and https://sso.example.com/b?next=%2F%2Fbob%3Asynthetic-pw-7%40internal.db%2Fdl%3Fsig%3Dsynthetic-sig-7`,
			want:    `https://sso.example.com/a?next=//[REDACTED]@internal.db/dl?sig=[REDACTED] and https://sso.example.com/b?next=%2F%2F[REDACTED]%40internal.db%2Fdl%3Fsig%3D[REDACTED]`,
			secrets: []string{"alice", "synthetic-pw-6", "synthetic-sig-6", "bob", "synthetic-pw-7", "synthetic-sig-7"},
		},
		{
			name:    "spa_hash_route_fragment_sig",
			in:      `https://app.example.com/#/callback?sig=synthetic-sig-8&page=2`,
			want:    `https://app.example.com/#/callback?sig=[REDACTED]&page=2`,
			secrets: []string{"synthetic-sig-8"},
		},
		{
			name:    "fragment_embedded_raw_url_and_encoded_url",
			in:      `https://app.example.com/#https://alice:synthetic-pw-9@internal.db/prod and https://app.example.com/#next=https%3A%2F%2Fbob%3Asynthetic-pw-10%40internal.db%2F%3Fsig%3Dsynthetic-sig-10`,
			want:    `https://app.example.com/#https://[REDACTED]@internal.db/prod and https://app.example.com/#next=https%3A%2F%2F[REDACTED]%40internal.db%2F%3Fsig%3D[REDACTED]`,
			secrets: []string{"alice", "synthetic-pw-9", "bob", "synthetic-pw-10", "synthetic-sig-10"},
		},
		{
			name:    "embedded_url_in_path_unencoded_and_encoded",
			in:      `https://proxy.example.com/fetch/https://alice:synthetic-pw-11@internal.db/prod and https://proxy.example.com/fetch/https%3A%2F%2Fbob%3Asynthetic-pw-12%40internal.db%2Fprod%3Ftoken%3Dsynthetic-tok-12`,
			want:    `https://proxy.example.com/fetch/https://[REDACTED]@internal.db/prod and https://proxy.example.com/fetch/https%3A%2F%2F[REDACTED]%40internal.db%2Fprod%3Ftoken%3D[REDACTED]`,
			secrets: []string{"alice", "synthetic-pw-11", "bob", "synthetic-pw-12", "synthetic-tok-12"},
		},
		{
			name:    "percent_encoded_fragment_in_query_value",
			in:      `https://app.example.com/cb?next=https%3A%2F%2Fapp.example.com%2F%23access_token%3Dsynthetic-tok-13%26state%3Dok`,
			want:    `https://app.example.com/cb?next=https%3A%2F%2Fapp.example.com%2F%23access_token%3D[REDACTED]%26state%3Dok`,
			secrets: []string{"synthetic-tok-13"},
		},
		{
			name:    "percent_encoded_nested_query_params_in_state",
			in:      `https://app.example.com/cb?state=token%3Dsynthetic-tok-14%26sig%3Dsynthetic-sig-14%26page%3D2`,
			want:    `https://app.example.com/cb?state=token%3D[REDACTED]%26sig%3D[REDACTED]%26page%3D2`,
			secrets: []string{"synthetic-tok-14", "synthetic-sig-14"},
		},
		{
			name:     "percent_encoded_fullwidth_sensitive_param_nfkc",
			in:       `https://sso.example.com/login?next=https%3A%2F%2Fapi.example.com%2Fdl%3F%EF%BD%93%EF%BD%89%EF%BD%87%3Dsynthetic-sig-15%26page%3D2`,
			want:     `https://sso.example.com/login?next=https%3A%2F%2Fapi.example.com%2Fdl%3F%EF%BD%93%EF%BD%89%EF%BD%87%3D[REDACTED]%26page%3D2`,
			secrets:  []string{"synthetic-sig-15"},
			nfkcOnly: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SanitizeShareText(tc.in)
			if err != nil {
				t.Fatalf("SanitizeShareText error: %v", err)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("SanitizeShareText produced invalid UTF-8: %q", got)
			}
			for _, sec := range tc.secrets {
				if strings.Contains(got, sec) {
					t.Errorf("SanitizeShareText leaked %q in %q", sec, got)
				}
			}
			if got != tc.want {
				t.Errorf("SanitizeShareText:\n got: %q\nwant: %q", got, tc.want)
			}
			if tc.nfkcOnly {
				return
			}
			maskGot := MaskSecrets(tc.in)
			if !utf8.ValidString(maskGot) {
				t.Fatalf("MaskSecrets produced invalid UTF-8: %q", maskGot)
			}
			for _, sec := range tc.secrets {
				if strings.Contains(maskGot, sec) {
					t.Errorf("MaskSecrets leaked %q in %q", sec, maskGot)
				}
			}
			if maskGot != tc.want {
				t.Errorf("MaskSecrets:\n got: %q\nwant: %q", maskGot, tc.want)
			}
		})
	}
}

func TestSanitizeShareTextPreservesBenignNestedURLsVerbatim(t *testing.T) {
	cases := []string{
		`https://sso.example.com/login?next=https://docs.example.com/guide?b=2&a=1`,
		`https://sso.example.com/login?next=https%3A%2F%2Fdocs.example.com%2Fguide%3Fb%3D2%26a%3D1&ref=nav`,
		`https://sso1.example.com/in?next=https%3A%2F%2Fsso2.example.com%2Fin%3Fnext%3Dhttps%253A%252F%252Fdocs.example.com%252F%253Fp%253D1`,
		`https://app.example.com/#/docs/intro?page=2&lang=en`,
		`https://proxy.example.com/fetch/https%3A%2F%2Fdocs.example.com%2F%40author%2Fpost%3Fb%3D2`,
		`https://www.example.com/search?q=a%3D1%26b%3D2&raw=50%`,
	}
	for _, in := range cases {
		got, err := SanitizeShareText(in)
		if err != nil {
			t.Fatalf("SanitizeShareText(%q) error: %v", in, err)
		}
		if got != in {
			t.Errorf("SanitizeShareText modified benign URL:\n got: %q\nwant: %q", got, in)
		}
		if maskGot := MaskSecrets(in); maskGot != in {
			t.Errorf("MaskSecrets modified benign URL:\n got: %q\nwant: %q", maskGot, in)
		}
	}
}

func TestSanitizeNestedURLRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		user := rapid.StringMatching(`[a-z]{4,8}`).Draw(t, "user")
		pass := rapid.StringMatching(`sec[a-z0-9]{8,14}`).Draw(t, "pass")
		sigVal := rapid.StringMatching(`val[a-z0-9]{8,14}`).Draw(t, "sigVal")
		benignVal := rapid.StringMatching(`pub[a-z0-9]{4,8}`).Draw(t, "benignVal")
		paramKey := rapid.SampledFrom([]string{"sig", "token", "api_key", "access_token", "client_secret"}).Draw(t, "paramKey")
		outerParam := rapid.SampledFrom([]string{"next", "redirect", "return_to", "url", "callback"}).Draw(t, "outerParam")
		includeUserinfo := rapid.Bool().Draw(t, "includeUserinfo")
		includeSecretParam := rapid.Bool().Draw(t, "includeSecretParam")
		layers := rapid.IntRange(0, 2).Draw(t, "layers")
		inFragment := rapid.Bool().Draw(t, "inFragment")

		var inner string
		if includeUserinfo {
			inner = fmt.Sprintf("https://%s:%s@internal.example.test/item?page=%s", user, pass, benignVal)
		} else {
			inner = fmt.Sprintf("https://internal.example.test/item?page=%s", benignVal)
		}
		if includeSecretParam {
			inner += fmt.Sprintf("&%s=%s", paramKey, sigVal)
		}
		encoded := inner
		for i := 0; i < layers; i++ {
			encoded = url.QueryEscape(encoded)
		}
		sep := "?"
		if inFragment {
			sep = "#"
		}
		full := fmt.Sprintf("https://sso.example.test/auth%s%s=%s&keep=%s", sep, outerParam, encoded, benignVal)

		gotShare, err := SanitizeShareText(full)
		if err != nil {
			t.Fatalf("SanitizeShareText error: %v", err)
		}
		gotMask := MaskSecrets(full)

		for _, res := range []struct {
			name string
			out  string
		}{{"SanitizeShareText", gotShare}, {"MaskSecrets", gotMask}} {
			if !utf8.ValidString(res.out) {
				t.Fatalf("%s produced invalid UTF-8: %q", res.name, res.out)
			}
			if includeUserinfo && (strings.Contains(res.out, pass) || strings.Contains(res.out, user)) {
				t.Fatalf("%s leaked userinfo (%s:%s) in %q from %q", res.name, user, pass, res.out, full)
			}
			if includeSecretParam && strings.Contains(res.out, sigVal) {
				t.Fatalf("%s leaked %s=%s in %q from %q", res.name, paramKey, sigVal, res.out, full)
			}
			if !includeUserinfo && !includeSecretParam && res.out != full {
				t.Fatalf("%s mutated benign nested URL:\n got: %q\nwant: %q", res.name, res.out, full)
			}
			if !strings.Contains(res.out, "keep="+benignVal) {
				t.Fatalf("%s corrupted outer benign param in %q", res.name, res.out)
			}
		}

		// Idempotency.
		gotShare2, err := SanitizeShareText(gotShare)
		if err != nil || gotShare2 != gotShare {
			t.Fatalf("SanitizeShareText not idempotent:\nfirst:  %q\nsecond: %q (err=%v)", gotShare, gotShare2, err)
		}
		if gotMask2 := MaskSecrets(gotMask); gotMask2 != gotMask {
			t.Fatalf("MaskSecrets not idempotent:\nfirst:  %q\nsecond: %q", gotMask, gotMask2)
		}
	})
}
