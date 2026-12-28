package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDecodeLedgerStrictJSONBoundaries(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	entry := `{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `"}`
	base := `{"releases":[` + entry + `]}`
	deep := func(n int) string {
		return `{"meta":` + strings.Repeat("[", n) + `1` + strings.Repeat("]", n) + `,"releases":[]}`
	}
	cases := []struct {
		name    string
		raw     []byte
		wantErr error
	}{
		{"valid baseline", []byte(base), nil},
		{"valid empty releases", []byte(`{"releases":[]}`), nil},
		{"valid whitespace around document", []byte(" \n\t" + base + " \r\n"), nil},
		{"valid non-colliding metadata", []byte(`{"generated_at":"2026-12-27T00:00:00Z","meta":{"a":1,"b":[true,null]},"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","deployed_by":"ci"}]}`), nil},
		{"duplicate top-level releases", []byte(`{"releases":[],"releases":[]}`), errMalformedJSON},
		{"duplicate top-level releases via unicode escape", []byte(`{"releases":[],"\u0072eleases":[]}`), errMalformedJSON},
		{"duplicate entry key", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","running_commit":"` + shaA + `"}]}`), errMalformedJSON},
		{"duplicate entry key via unicode escape", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","running_\u0063ommit":"` + shaA + `"}]}`), errMalformedJSON},
		{"duplicate entry included_commits", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","included_commits":[],"included_commits":[]}]}`), errMalformedJSON},
		{"duplicate nested unknown metadata key", []byte(`{"meta":{"a":1,"a":2},"releases":[]}`), errMalformedJSON},
		{"duplicate nested unknown metadata key via escape", []byte(`{"meta":{"a":1,"\u0061":2},"releases":[]}`), errMalformedJSON},
		{"duplicate nested array object key", []byte(`{"meta":[{"a":1,"a":2}],"releases":[]}`), errMalformedJSON},
		{"case-folded top-level key", []byte(`{"RELEASES":[]}`), errMalformedJSON},
		{"case-folded entry key", []byte(`{"releases":[{"Running_Commit":"` + shaA + `"}]}`), errMalformedJSON},
		{"unicode-folded top-level long s", []byte(`{"relea\u017fes":[]}`), errMalformedJSON},
		{"unicode-folded entry long s", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_ver\u017fion":"1.0.0"}]}`), errMalformedJSON},
		{"null releases", []byte(`{"releases":null}`), errMalformedJSON},
		{"null entry field", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":null}]}`), errNullValue},
		{"null included_commits", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","included_commits":null}]}`), errNullValue},
		{"null included_commits element", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","included_commits":[null]}]}`), errNullValue},
		{"top-level null", []byte(`null`), errMalformedJSON},
		{"top-level array", []byte(`[]`), errMalformedJSON},
		{"top-level string", []byte(`"x"`), errMalformedJSON},
		{"top-level number", []byte(`1`), errMalformedJSON},
		{"top-level bool", []byte(`true`), errMalformedJSON},
		{"missing releases", []byte(`{}`), errMalformedJSON},
		{"non-array releases object", []byte(`{"releases":{}}`), errMalformedJSON},
		{"non-array releases string", []byte(`{"releases":"x"}`), errMalformedJSON},
		{"null release entry", []byte(`{"releases":[null]}`), errMalformedJSON},
		{"non-object release entry", []byte(`{"releases":[[]]}`), errMalformedJSON},
		{"invalid utf-8 in value", []byte("{\"meta\":\"\xff\",\"releases\":[]}"), errMalformedJSON},
		{"invalid utf-8 in key", []byte("{\"m\xffta\":1,\"releases\":[]}"), errMalformedJSON},
		{"raw control character in string", []byte("{\"meta\":\"a\x01b\",\"releases\":[]}"), errMalformedJSON},
		{"trailing object", []byte(base + `{"extra":1}`), errMalformedJSON},
		{"trailing scalar", []byte(base + ` true`), errMalformedJSON},
		{"trailing bracket", []byte(base + `]`), errMalformedJSON},
		{"utf-8 bom prefix", []byte("\xef\xbb\xbf" + base), errMalformedJSON},
		{"big number in metadata", []byte(`{"meta":123456789012345678901234567890123456789012345678901234567890,"releases":[]}`), nil},
		{"huge exponent in metadata", []byte(`{"meta":1e999999999,"releases":[]}`), nil},
		{"big number in string field", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":123456789012345678901234567890}]}`), errMalformedJSON},
		{"number in included_commits", []byte(`{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","included_commits":[1]}]}`), errMalformedJSON},
		{"object for string field", []byte(`{"releases":[{"environment":{},"repository":"gitlab.com/acme/svc"}]}`), errMalformedJSON},
		{"array for string field", []byte(`{"releases":[{"environment":[],"repository":"gitlab.com/acme/svc"}]}`), errMalformedJSON},
		{"bool for string field", []byte(`{"releases":[{"environment":true,"repository":"gitlab.com/acme/svc"}]}`), errMalformedJSON},
		{"depth boundary accepted", []byte(deep(62)), nil},
		{"depth boundary rejected", []byte(deep(63)), errMalformedJSON},
		{"excessive nesting depth", []byte(deep(maxJSONDepth + 5)), errMalformedJSON},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeLedger(context.Background(), tc.raw)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("decodeLedger(%s) got err=%v, want nil", tc.name, err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("decodeLedger(%s) got err=%v, want %v", tc.name, err, tc.wantErr)
			}
		})
	}
}

func TestDecodeDeployCheckParamsStrictBoundaries(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	valid := `{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","pr_url":"https://gitlab.com/acme/svc/-/merge_requests/1"}`
	cases := []struct {
		name       string
		raw        json.RawMessage
		wantHas    bool
		wantParams wire.DeployCheckParams
		wantErr    error
	}{
		{
			name:    "valid all fields",
			raw:     json.RawMessage(valid),
			wantHas: true,
			wantParams: wire.DeployCheckParams{
				Contribution: contributionID,
				Environment:  "prod",
				Repository:   "gitlab.com/acme/svc",
				Commit:       shaA,
				PrURL:        "https://gitlab.com/acme/svc/-/merge_requests/1",
			},
		},
		{
			name:    "matching contribution without required fields",
			raw:     json.RawMessage(`{"contribution":"release-file"}`),
			wantHas: true,
			wantErr: errMalformedJSON,
		},
		{
			name:       "valid without optional pr_url",
			raw:        json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `"}`),
			wantHas:    true,
			wantParams: wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/svc", Commit: shaA},
		},
		{
			name:       "valid empty pr_url",
			raw:        json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","pr_url":""}`),
			wantHas:    true,
			wantParams: wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/svc", Commit: shaA},
		},
		{
			name:       "valid trailing whitespace",
			raw:        json.RawMessage(valid + " \n"),
			wantHas:    true,
			wantParams: wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/svc", Commit: shaA, PrURL: "https://gitlab.com/acme/svc/-/merge_requests/1"},
		},
		{
			name:    "missing contribution",
			raw:     json.RawMessage(`{"environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `"}`),
			wantHas: false,
		},
		{
			name:       "wrong contribution short-circuits field checks",
			raw:        json.RawMessage(`{"contribution":"other"}`),
			wantHas:    true,
			wantParams: wire.DeployCheckParams{Contribution: "other"},
		},
		{"duplicate contribution", json.RawMessage(`{"contribution":"other","contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `"}`), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"duplicate contribution via unicode escape", json.RawMessage(`{"contribution":"release-file","\u0063ontribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `"}`), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"duplicate commit", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","commit":"` + shaA + `"}`), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"case-folded Commit key", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","Commit":"` + shaA + `"}`), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"unicode-folded repository key", json.RawMessage(`{"contribution":"release-file","environment":"prod","repo\u017fitory":"gitlab.com/acme/svc","commit":"` + shaA + `"}`), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"unknown extra field", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","extra":true}`), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"null params", json.RawMessage(`null`), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"array params", json.RawMessage(`[]`), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"scalar params", json.RawMessage(`"release-file"`), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"empty params", json.RawMessage(``), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"whitespace params", json.RawMessage(" \n\t"), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"trailing garbage", json.RawMessage(valid + `{"extra":1}`), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"explicit null contribution", json.RawMessage(`{"contribution":null}`), false, wire.DeployCheckParams{}, errNullValue},
		{"explicit null environment", json.RawMessage(`{"contribution":"release-file","environment":null,"repository":"gitlab.com/acme/svc","commit":"` + shaA + `"}`), true, wire.DeployCheckParams{}, errNullValue},
		{"explicit null repository", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":null,"commit":"` + shaA + `"}`), true, wire.DeployCheckParams{}, errNullValue},
		{"explicit null commit", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":null}`), true, wire.DeployCheckParams{}, errNullValue},
		{"explicit null pr_url", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","pr_url":null}`), true, wire.DeployCheckParams{}, errNullValue},
		{"missing required commit", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc"}`), true, wire.DeployCheckParams{}, errMalformedJSON},
		{"missing required environment", json.RawMessage(`{"contribution":"release-file","repository":"gitlab.com/acme/svc","commit":"` + shaA + `"}`), true, wire.DeployCheckParams{}, errMalformedJSON},
		{"missing required repository", json.RawMessage(`{"contribution":"release-file","environment":"prod","commit":"` + shaA + `"}`), true, wire.DeployCheckParams{}, errMalformedJSON},
		{"non-string contribution", json.RawMessage(`{"contribution":123}`), false, wire.DeployCheckParams{}, errMalformedJSON},
		{"non-string environment", json.RawMessage(`{"contribution":"release-file","environment":1,"repository":"gitlab.com/acme/svc","commit":"` + shaA + `"}`), true, wire.DeployCheckParams{}, errMalformedJSON},
		{"non-string repository", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":[],"commit":"` + shaA + `"}`), true, wire.DeployCheckParams{}, errMalformedJSON},
		{"non-string commit", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":true}`), true, wire.DeployCheckParams{}, errMalformedJSON},
		{"non-string pr_url", json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","pr_url":{}}`), true, wire.DeployCheckParams{}, errMalformedJSON},
		{"invalid utf-8", json.RawMessage("{\"contribution\":\"release-file\",\"environment\":\"\xff\"}"), false, wire.DeployCheckParams{}, errMalformedJSON},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, has, err := decodeDeployCheckParams(context.Background(), tc.raw)
			if tc.wantErr != nil {
				if has != tc.wantHas {
					t.Fatalf("decodeDeployCheckParams(%s) has=%v, want %v on error", tc.name, has, tc.wantHas)
				}
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("decodeDeployCheckParams(%s) got err=%v, want %v", tc.name, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeDeployCheckParams(%s) got err=%v, want nil", tc.name, err)
			}
			if has != tc.wantHas || got != tc.wantParams {
				t.Fatalf("decodeDeployCheckParams(%s) = (%+v, %v), want (%+v, %v)", tc.name, got, has, tc.wantParams, tc.wantHas)
			}
		})
	}

	t.Run("oversized params", func(t *testing.T) {
		raw := json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","pr_url":"https://gitlab.com/` + strings.Repeat("a", maxRPCParamsBytes) + `"}`)
		if len(raw) <= maxRPCParamsBytes {
			t.Fatal("test payload must exceed limit")
		}
		if _, _, err := decodeDeployCheckParams(context.Background(), raw); !errors.Is(err, errPayloadTooBig) {
			t.Fatalf("oversized params got err=%v, want %v", err, errPayloadTooBig)
		}
	})
}

func TestDecodeConfigStrictBoundaries(t *testing.T) {
	path := "/tmp/releases.json"
	cases := []struct {
		name     string
		raw      json.RawMessage
		wantPath string
		wantHas  bool
		wantErr  error
	}{
		{"empty config", nil, "", false, nil},
		{"object without path", json.RawMessage(`{}`), "", false, nil},
		{"valid path", json.RawMessage(`{"ledger_path":"` + path + `"}`), path, true, nil},
		{"unknown metadata allowed", json.RawMessage(`{"extra":{"a":1},"ledger_path":"` + path + `"}`), path, true, nil},
		{"duplicate path", json.RawMessage(`{"ledger_path":"` + path + `","ledger_path":"` + path + `"}`), "", false, errMalformedJSON},
		{"duplicate path via unicode escape", json.RawMessage(`{"ledger_path":"` + path + `","ledger_\u0070ath":"` + path + `"}`), "", false, errMalformedJSON},
		{"case-folded path key", json.RawMessage(`{"Ledger_Path":"` + path + `"}`), "", false, errMalformedJSON},
		{"null config", json.RawMessage(`null`), "", false, errMalformedJSON},
		{"array config", json.RawMessage(`[]`), "", false, errMalformedJSON},
		{"scalar config", json.RawMessage(`"` + path + `"`), "", false, errMalformedJSON},
		{"null path", json.RawMessage(`{"ledger_path":null}`), "", false, errNullValue},
		{"non-string path", json.RawMessage(`{"ledger_path":123}`), "", false, errMalformedJSON},
		{"trailing garbage", json.RawMessage(`{"ledger_path":"` + path + `"}{"extra":1}`), "", false, errMalformedJSON},
		{"invalid utf-8", json.RawMessage("{\"ledger_path\":\"\xff\"}"), "", false, errMalformedJSON},
		{"duplicate nested unknown metadata key", json.RawMessage(`{"extra":{"a":1,"a":2},"ledger_path":"` + path + `"}`), "", false, errMalformedJSON},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotPath, gotHas, err := decodeConfig(context.Background(), tc.raw)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("decodeConfig(%s) got err=%v, want %v", tc.name, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeConfig(%s) got err=%v, want nil", tc.name, err)
			}
			if gotPath != tc.wantPath || gotHas != tc.wantHas {
				t.Fatalf("decodeConfig(%s) = (%q, %v), want (%q, %v)", tc.name, gotPath, gotHas, tc.wantPath, tc.wantHas)
			}
		})
	}

	t.Run("oversized config", func(t *testing.T) {
		raw := json.RawMessage(`{"pad":"` + strings.Repeat("x", maxConfigBytes+1) + `"}`)
		if len(raw) <= maxConfigBytes {
			t.Fatal("test payload must exceed limit")
		}
		if _, _, err := decodeConfig(context.Background(), raw); !errors.Is(err, errPayloadTooBig) {
			t.Fatalf("oversized config got err=%v, want %v", err, errPayloadTooBig)
		}
	})
}

func TestDecodeNonNullStringAndSliceBoundaries(t *testing.T) {
	t.Run("string values", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			raw     json.RawMessage
			want    string
			wantErr error
		}{
			{"plain", json.RawMessage(`"abc"`), "abc", nil},
			{"empty", json.RawMessage(`""`), "", nil},
			{"escaped", json.RawMessage(`"a\u0062c"`), "abc", nil},
			{"null", json.RawMessage(`null`), "", errNullValue},
			{"number", json.RawMessage(`123`), "", errMalformedJSON},
			{"big number", json.RawMessage(`123456789012345678901234567890`), "", errMalformedJSON},
			{"bool", json.RawMessage(`true`), "", errMalformedJSON},
			{"object", json.RawMessage(`{}`), "", errMalformedJSON},
			{"array", json.RawMessage(`[]`), "", errMalformedJSON},
			{"trailing string", json.RawMessage(`"a" "b"`), "", errMalformedJSON},
			{"trailing scalar", json.RawMessage(`"a" 1`), "", errMalformedJSON},
			{"empty raw", json.RawMessage(``), "", errMalformedJSON},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := decodeNonNullString(tc.raw)
				if tc.wantErr != nil {
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("decodeNonNullString(%s) got err=%v, want %v", tc.name, err, tc.wantErr)
					}
					return
				}
				if err != nil || got != tc.want {
					t.Fatalf("decodeNonNullString(%s) = (%q, %v), want (%q, nil)", tc.name, got, err, tc.want)
				}
			})
		}
	})

	t.Run("string slice values", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			raw     json.RawMessage
			want    []string
			wantErr error
		}{
			{"empty array", json.RawMessage(`[]`), []string{}, nil},
			{"two strings", json.RawMessage(`["a","b"]`), []string{"a", "b"}, nil},
			{"escaped string", json.RawMessage(`["a\u0062c"]`), []string{"abc"}, nil},
			{"null", json.RawMessage(`null`), nil, errNullValue},
			{"null element", json.RawMessage(`["a",null]`), nil, errNullValue},
			{"number element", json.RawMessage(`[1]`), nil, errMalformedJSON},
			{"bool element", json.RawMessage(`[true]`), nil, errMalformedJSON},
			{"object element", json.RawMessage(`[{}]`), nil, errMalformedJSON},
			{"nested array element", json.RawMessage(`[[]]`), nil, errMalformedJSON},
			{"object value", json.RawMessage(`{}`), nil, errMalformedJSON},
			{"string value", json.RawMessage(`"a"`), nil, errMalformedJSON},
			{"trailing token", json.RawMessage(`["a"] "b"`), nil, errMalformedJSON},
			{"trailing comma", json.RawMessage(`["a",]`), nil, errMalformedJSON},
			{"unclosed array", json.RawMessage(`["a"`), nil, errMalformedJSON},
			{"empty raw", json.RawMessage(``), nil, errMalformedJSON},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := decodeNonNullStringSlice(context.Background(), tc.raw, 1)
				if tc.wantErr != nil {
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("decodeNonNullStringSlice(%s) got err=%v, want %v", tc.name, err, tc.wantErr)
					}
					return
				}
				if err != nil || !slices.Equal(got, tc.want) || (tc.want != nil && got == nil) {
					t.Fatalf("decodeNonNullStringSlice(%s) = (%v, %v), want (%v, nil)", tc.name, got, err, tc.want)
				}
			})
		}
		t.Run("depth limit", func(t *testing.T) {
			if _, err := decodeNonNullStringSlice(context.Background(), json.RawMessage(`[]`), maxJSONDepth+1); !errors.Is(err, errMalformedJSON) {
				t.Fatalf("depth limit got err=%v, want %v", err, errMalformedJSON)
			}
		})
	})

	t.Run("validateRawJSON boundaries", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			raw     json.RawMessage
			wantErr error
		}{
			{"scalar", json.RawMessage(`1`), nil},
			{"null", json.RawMessage(`null`), nil},
			{"object", json.RawMessage(`{"a":[1,true,"x",null]}`), nil},
			{"duplicate nested key", json.RawMessage(`{"a":{"b":1,"b":2}}`), errMalformedJSON},
			{"trailing token", json.RawMessage(`{"a":1} {"b":2}`), errMalformedJSON},
			{"deep nesting", json.RawMessage(strings.Repeat("[", maxJSONDepth+1) + `1` + strings.Repeat("]", maxJSONDepth+1)), errMalformedJSON},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := validateRawJSON(context.Background(), tc.raw, 1)
				if tc.wantErr == nil {
					if err != nil {
						t.Fatalf("validateRawJSON(%s) got err=%v, want nil", tc.name, err)
					}
					return
				}
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("validateRawJSON(%s) got err=%v, want %v", tc.name, err, tc.wantErr)
				}
			})
		}
	})
}

func TestStrictDecoderContextCancellation(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := decodeLedger(canceled, []byte(`{"releases":[]}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("decodeLedger canceled got err=%v, want context.Canceled", err)
	}
	if _, _, err := decodeDeployCheckParams(canceled, json.RawMessage(`{"contribution":"release-file"}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("decodeDeployCheckParams canceled got err=%v, want context.Canceled", err)
	}
	if _, _, err := decodeConfig(canceled, json.RawMessage(`{"ledger_path":"/tmp/x"}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("decodeConfig canceled got err=%v, want context.Canceled", err)
	}
	if _, err := decodeReleaseEntries(canceled, json.RawMessage(`[{"environment":"prod"}]`), 2); !errors.Is(err, context.Canceled) {
		t.Fatalf("decodeReleaseEntries canceled got err=%v, want context.Canceled", err)
	}
	if _, err := decodeNonNullStringSlice(canceled, json.RawMessage(`["`+shaA+`"]`), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("decodeNonNullStringSlice canceled got err=%v, want context.Canceled", err)
	}
	if err := validateRawJSON(canceled, json.RawMessage(`{"a":1}`), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("validateRawJSON canceled got err=%v, want context.Canceled", err)
	}
}

func TestMatchesAnyFoldBoundaries(t *testing.T) {
	known := map[string]struct{}{"releases": {}, "repository": {}}
	for _, tc := range []struct {
		key  string
		want bool
	}{
		{"releases", true},
		{"Releases", true},
		{"RELEASES", true},
		{"relea\u017fes", true},
		{"repo\u017fitory", true},
		{"release", false},
		{"other", false},
	} {
		if got := matchesAnyFold(tc.key, known); got != tc.want {
			t.Fatalf("matchesAnyFold(%q) = %v, want %v", tc.key, got, tc.want)
		}
	}
}
