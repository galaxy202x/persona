package ext

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

// TestEnvPrecedenceBoundedProperty fills all four environment name tiers with
// random empty and non-empty values and checks that Env always reads the first
// non-empty value in precedence order for every scalar field.
func TestEnvPrecedenceBoundedProperty(t *testing.T) {
	clearExtensionAndHubEnv(t)
	fields := []string{"ID", "DIR", "DATA", "SOCKET"}
	prefixes := []string{"PERSONA_EXTENSION_", "PERSONA_PLUGIN_", "JARVIS_EXTENSION_", "JARVIS_PLUGIN_"}
	hubPrefixes := []string{"PERSONA_HUB_", "JARVIS_HUB_"}

	const seeds = 16
	const iterations = 20
	wins := make([]int, len(prefixes)+1) // last bucket: all tiers empty
	hubWins := make([]int, len(hubPrefixes)+1)
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		for iter := 0; iter < iterations; iter++ {
			values := make(map[string][]string, len(fields))
			for _, field := range fields {
				vals := make([]string, len(prefixes))
				for i, prefix := range prefixes {
					if rng.Intn(3) != 0 {
						vals[i] = fmt.Sprintf("s%d-i%d-%s-%d", seed, iter, field, i)
					}
					t.Setenv(prefix+field, vals[i])
				}
				values[field] = vals
			}
			hubValues := make(map[string][]string, 2)
			for _, name := range []string{"URL", "TOKEN"} {
				vals := make([]string, len(hubPrefixes))
				for i, prefix := range hubPrefixes {
					if rng.Intn(3) != 0 {
						vals[i] = fmt.Sprintf("s%d-i%d-%s-%d", seed, iter, name, i)
					}
					t.Setenv(prefix+name, vals[i])
				}
				hubValues[name] = vals
			}

			got := Env()
			firstNonEmpty := func(vals []string) (string, int) {
				for i, v := range vals {
					if v != "" {
						return v, i
					}
				}
				return "", len(vals)
			}
			checkField := func(name, gotValue string, vals []string, bucket *[]int) {
				t.Helper()
				want, winner := firstNonEmpty(vals)
				if gotValue != want {
					t.Fatalf("seed %d iter %d field %s = %q, want %q (tiers=%v)", seed, iter, name, gotValue, want, vals)
				}
				(*bucket)[winner]++
			}
			for i, field := range fields {
				var gotValue string
				switch i {
				case 0:
					gotValue = got.ID
				case 1:
					gotValue = got.Dir
				case 2:
					gotValue = got.Data
				case 3:
					gotValue = got.Socket
				}
				checkField(field, gotValue, values[field], &wins)
			}
			checkField("URL", got.HubURL, hubValues["URL"], &hubWins)
			checkField("TOKEN", got.HubToken, hubValues["TOKEN"], &hubWins)
		}
	}
	for i, count := range wins {
		if count == 0 {
			t.Fatalf("property test never exercised extension tier winner %d", i)
		}
	}
	for i, count := range hubWins {
		if count == 0 {
			t.Fatalf("property test never exercised hub tier winner %d", i)
		}
	}
}

// TestEnvSecretsAndConfigBoundedProperty checks that random JSON secrets maps
// round-trip exactly and that config is preserved as raw bytes (or nil when the
// variable is empty), including malformed config text.
func TestEnvSecretsAndConfigBoundedProperty(t *testing.T) {
	clearExtensionAndHubEnv(t)
	keys := []string{"api_key", "token", "region", "empty"}
	secretValues := []string{"", "secret-1", `a"b`, "line\nbreak", `slash\value`, "a b c", "{}"}
	configValues := []string{"", "{}", `{"interval":30}`, "not-json", "  spaced  ", `[1,2,3]`, `"text"`}

	const seeds = 16
	const iterations = 20
	var secretsEmptyEnv, secretsEmptyMap, secretsNonEmpty, configNil, configNonNil, configInvalid int
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		for iter := 0; iter < iterations; iter++ {
			rawSecrets := ""
			var wantSecrets map[string]string
			if rng.Intn(5) != 0 {
				wantSecrets = map[string]string{}
				n := rng.Intn(len(keys) + 1)
				for _, key := range keys[:n] {
					wantSecrets[key] = secretValues[rng.Intn(len(secretValues))]
				}
				encoded, err := json.Marshal(wantSecrets)
				if err != nil {
					t.Fatal(err)
				}
				rawSecrets = string(encoded)
			}
			rawConfig := configValues[rng.Intn(len(configValues))]
			t.Setenv("PERSONA_EXTENSION_SECRETS", rawSecrets)
			t.Setenv("PERSONA_EXTENSION_CONFIG", rawConfig)

			got := Env()
			if rawSecrets == "" {
				if got.Secrets != nil {
					t.Fatalf("seed %d iter %d: empty SECRETS decoded to %#v, want nil", seed, iter, got.Secrets)
				}
				secretsEmptyEnv++
			} else if !reflect.DeepEqual(got.Secrets, wantSecrets) {
				t.Fatalf("seed %d iter %d: Secrets = %#v, want %#v (raw %q)", seed, iter, got.Secrets, wantSecrets, rawSecrets)
			} else if len(wantSecrets) == 0 {
				secretsEmptyMap++
			} else {
				secretsNonEmpty++
			}

			if rawConfig == "" {
				if got.Config != nil {
					t.Fatalf("seed %d iter %d: empty CONFIG decoded to %q, want nil", seed, iter, got.Config)
				}
				configNil++
			} else {
				if string(got.Config) != rawConfig {
					t.Fatalf("seed %d iter %d: Config = %q, want raw %q", seed, iter, got.Config, rawConfig)
				}
				configNonNil++
				if !json.Valid(got.Config) {
					configInvalid++
				}
			}
		}
	}
	for name, count := range map[string]int{
		"empty SECRETS env": secretsEmptyEnv,
		"empty secrets map": secretsEmptyMap,
		"non-empty secrets": secretsNonEmpty,
		"empty CONFIG env":  configNil,
		"non-empty CONFIG":  configNonNil,
		"malformed CONFIG":  configInvalid,
	} {
		if count == 0 {
			t.Fatalf("property test did not exercise %s", name)
		}
	}
}

// Malformed SECRETS never panic; pure syntax/type failures leave the map nil,
// and a partially decodable object may only keep keys from the input.
func TestEnvMalformedSecretsBoundaries(t *testing.T) {
	t.Run("nil results", func(t *testing.T) {
		for _, raw := range []string{
			`{not-json`, `["a","b"]`, `"str"`, `123`, `true`, `null`, `{"a":"b"} trailing`,
		} {
			clearExtensionAndHubEnv(t)
			t.Setenv("PERSONA_EXTENSION_SECRETS", raw)
			if got := Env().Secrets; got != nil {
				t.Fatalf("SECRETS %q decoded to %#v, want nil", raw, got)
			}
		}
	})

	t.Run("partial object keeps only input keys", func(t *testing.T) {
		clearExtensionAndHubEnv(t)
		t.Setenv("PERSONA_EXTENSION_SECRETS", `{"api_key":1,"ok":"yes"}`)
		got := Env().Secrets
		if got["ok"] != "yes" {
			t.Fatalf("ok = %q, want yes (map %#v)", got["ok"], got)
		}
		for key := range got {
			if key != "api_key" && key != "ok" {
				t.Fatalf("unexpected decoded key %q in %#v", key, got)
			}
		}
		if v, ok := got["api_key"]; ok && v != "" {
			t.Fatalf("api_key = %q, want empty for non-string value", v)
		}
	})

	t.Run("null value and duplicate keys", func(t *testing.T) {
		clearExtensionAndHubEnv(t)
		t.Setenv("PERSONA_EXTENSION_SECRETS", `{"api_key":null}`)
		got := Env().Secrets
		if len(got) > 1 {
			t.Fatalf("null value decoded to %#v", got)
		}
		if v, ok := got["api_key"]; ok && v != "" {
			t.Fatalf("api_key = %q, want empty for null", v)
		}

		t.Setenv("PERSONA_EXTENSION_SECRETS", `{"a":"1","a":"2"}`)
		got = Env().Secrets
		if !reflect.DeepEqual(got, map[string]string{"a": "2"}) {
			t.Fatalf("duplicate key decoded to %#v, want last value", got)
		}
	})

	t.Run("config raw bytes", func(t *testing.T) {
		for _, raw := range []string{"", "{}", "not json", "  ", `{"a":1}`, `"quoted"`} {
			clearExtensionAndHubEnv(t)
			t.Setenv("PERSONA_EXTENSION_CONFIG", raw)
			got := Env().Config
			if raw == "" {
				if got != nil {
					t.Fatalf("empty CONFIG = %q, want nil", got)
				}
				continue
			}
			if string(got) != raw || strings.TrimSpace(string(got)) != strings.TrimSpace(raw) {
				t.Fatalf("CONFIG = %q, want %q", got, raw)
			}
		}
	})
}
