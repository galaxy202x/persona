package assistantwire

import (
	"strings"
	"testing"
)

func TestGatewayQuotaPoolSourceIDs(t *testing.T) {
	longest := strings.Repeat("a", 32)
	for source, want := range map[string]bool{
		"gateway-1":                                true,
		"Test.gateway_1":                           true,
		strings.Repeat("a", 128):                   true,
		"extension:example-usage/team_pool":        true,
		"extension:0/1":                            true,
		"extension:" + longest + "/" + longest:     true,
		"":                                         false,
		strings.Repeat("a", 129):                   false,
		" gateway-1":                               false,
		"gateway-1\n":                              false,
		"gateway/1":                                false,
		"gateway:1":                                false,
		"https://gateway.example.test":             false,
		"extension:":                               false,
		"extension:/":                              false,
		"extension:example-usage":                  false,
		"extension:example-usage/":                 false,
		"extension:/team_pool":                     false,
		"extension:example-usage/team_pool/x":      false,
		"extension:example-usage/team_pool:x":      false,
		"extension:example-usage/team pool":        false,
		"extension: example-usage/team_pool":       false,
		"extension:example-usage/team_pool\n":      false,
		"extension:Example/team_pool":              false,
		"extension:example.usage/team_pool":        false,
		"extension:_example/team_pool":             false,
		"extension:example-usage/-pool":            false,
		"extension:" + longest + "a/team_pool":     false,
		"extension:example-usage/" + longest + "a": false,
		"Extension:example-usage/team_pool":        false,
		"extension:extension:example-usage/pool":   false,
	} {
		if got := (GatewayQuotaPool{Source: source, Provider: "claude"}).Valid(); got != want {
			t.Errorf("source %q valid = %v, want %v", source, got, want)
		}
	}
	if (GatewayQuotaPool{Source: "extension:example-usage/team_pool", Provider: "other"}).Valid() {
		t.Error("an extension source still needs a known provider")
	}
}
