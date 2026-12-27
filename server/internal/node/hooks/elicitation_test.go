package hooks

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestElicitationInteraction(t *testing.T) {
	cases := []struct {
		name     string
		server   string
		in       hookwire.Input
		wantOK   bool
		wantMode string
	}{
		{
			name:   "form default mode plain object",
			server: "mcp-a",
			in: hookwire.Input{
				Message:         "Choose an option",
				RequestedSchema: hookwire.Payload(`{"type":"object","properties":{"choice":{"type":"string"}}}`),
			},
			wantOK:   true,
			wantMode: "form",
		},
		{
			name:   "form explicit mode with unicode escaped object type",
			server: "mcp-a",
			in: hookwire.Input{
				Mode:            "form",
				Message:         "Enter details",
				RequestedSchema: hookwire.Payload(`{"type":"\u006fbject","properties":{"x":{"type":"string"}}}`),
			},
			wantOK:   true,
			wantMode: "form",
		},
		{
			name:   "form mode with fully unicode escaped object type and spaces",
			server: "mcp-a",
			in: hookwire.Input{
				Mode:            "form",
				Message:         "Enter details",
				RequestedSchema: hookwire.Payload(" { \"type\" : \"\\u006f\\u0062\\u006a\\u0065\\u0063\\u0074\" } "),
			},
			wantOK:   true,
			wantMode: "form",
		},
		{
			name:   "form mode rejects non-object string type",
			server: "mcp-a",
			in: hookwire.Input{
				Mode:            "form",
				RequestedSchema: hookwire.Payload(`{"type":"string"}`),
			},
			wantOK: false,
		},
		{
			name:   "form mode rejects non-string type",
			server: "mcp-a",
			in: hookwire.Input{
				Mode:            "form",
				RequestedSchema: hookwire.Payload(`{"type":["object"]}`),
			},
			wantOK: false,
		},
		{
			name:   "form mode rejects null schema",
			server: "mcp-a",
			in: hookwire.Input{
				Mode:            "form",
				RequestedSchema: hookwire.Payload(`null`),
			},
			wantOK: false,
		},
		{
			name:   "rejects missing mcp server name",
			server: "",
			in: hookwire.Input{
				Mode:            "form",
				RequestedSchema: hookwire.Payload(`{"type":"object"}`),
			},
			wantOK: false,
		},
		{
			name:   "url mode valid https",
			server: "mcp-a",
			in: hookwire.Input{
				Mode:          "url",
				Message:       "Sign in",
				URL:           "https://example.com/auth",
				ElicitationID: "elicit-1",
			},
			wantOK:   true,
			wantMode: "url",
		},
		{
			name:   "url mode rejects non-http scheme",
			server: "mcp-a",
			in: hookwire.Input{
				Mode:          "url",
				URL:           "javascript:alert(1)",
				ElicitationID: "elicit-1",
			},
			wantOK: false,
		},
		{
			name:   "url mode rejects missing elicitation id",
			server: "mcp-a",
			in: hookwire.Input{
				Mode: "url",
				URL:  "https://example.com/auth",
			},
			wantOK: false,
		},
		{
			name:   "unknown mode rejected",
			server: "mcp-a",
			in: hookwire.Input{
				Mode:            "other",
				RequestedSchema: hookwire.Payload(`{"type":"object"}`),
			},
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix := proto.Interaction{MCPServerName: tc.server}
			got := ElicitationInteraction(tc.in, &ix)
			if got != tc.wantOK {
				t.Fatalf("ElicitationInteraction() = %v, want %v", got, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if ix.Kind != proto.IxElicitation || ix.Elicitation == nil || ix.Elicitation.Mode != tc.wantMode {
				t.Fatalf("unexpected interaction: %+v", ix)
			}
			if tc.wantMode == "form" && string(ix.Elicitation.RequestedSchema) != string(tc.in.RequestedSchema) {
				t.Fatalf("schema = %s, want %s", ix.Elicitation.RequestedSchema, tc.in.RequestedSchema)
			}
			if tc.wantMode == "url" && ix.Elicitation.URL != tc.in.URL {
				t.Fatalf("url = %q, want %q", ix.Elicitation.URL, tc.in.URL)
			}
		})
	}
}

func encodeJSONStringWithEscapes(s string, mask uint) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		if (mask>>uint(i))&1 == 1 {
			fmt.Fprintf(&b, `\u%04x`, s[i])
		} else {
			b.WriteByte(s[i])
		}
	}
	b.WriteByte('"')
	return b.String()
}

func TestElicitationInteractionFormTypeRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		val := rapid.SampledFrom([]string{"object", "Object", "string", "array", "number", ""}).Draw(t, "typeVal")
		mask := rapid.UintRange(0, (1<<6)-1).Draw(t, "escapeMask")
		encodedType := encodeJSONStringWithEscapes(val, mask)
		schema := hookwire.Payload(fmt.Sprintf(`{"type": %s, "properties": {}}`, encodedType))

		// Sanity-check that our generated JSON decodes to val.
		var check struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(schema, &check); err != nil || check.Type != val {
			t.Fatalf("invalid generated schema %s: %v", schema, err)
		}

		ix := proto.Interaction{MCPServerName: "test-mcp"}
		got := ElicitationInteraction(hookwire.Input{
			Mode:            "form",
			Message:         "fill form",
			RequestedSchema: schema,
		}, &ix)
		want := val == "object"
		if got != want {
			t.Fatalf("ElicitationInteraction(%s) = %v, want %v", schema, got, want)
		}
	})
}
