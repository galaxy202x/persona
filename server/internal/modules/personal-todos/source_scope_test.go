package personaltodos

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"pgregory.net/rapid"
)

type captureSourcePort struct {
	spyPersonalPort
	lastScope atomic.Value
}

func (p *captureSourcePort) CreateFromSource(_ context.Context, scope string, _ assistantwire.SourceTodoRequest) (assistantwire.SourceTodoReply, error) {
	p.calls.Add(1)
	p.lastScope.Store(scope)
	return assistantwire.SourceTodoReply{TodoID: "todo_source", Created: true}, nil
}

func TestFromSourceRejectsMalformedExtensionHeadersAndOrdersAuthFirst(t *testing.T) {
	port := &captureSourcePort{}
	h := &manifestHost{mux: http.NewServeMux(), todos: stubTodoPort{personal: port}}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	const path = modapi.PersonalTodosPath + "/from-source"
	const validBody = `{"source":"test","source_key":"k1","title":"x"}`

	rejected := []struct {
		name      string
		body      string
		setHeader func(http.Header)
	}{
		{"missing_extension", validBody, func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
		}},
		{"blank_extension", validBody, func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
			hdr.Add(assistantwire.ExtensionHeader, "   \t ")
		}},
		{"duplicate_extension_different", validBody, func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
			hdr.Add(assistantwire.ExtensionHeader, "ext_a")
			hdr.Add(assistantwire.ExtensionHeader, "ext_b")
		}},
		{"duplicate_extension_identical", validBody, func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
			hdr.Add(assistantwire.ExtensionHeader, "ext_a")
			hdr.Add(assistantwire.ExtensionHeader, "ext_a")
		}},
		{"canonical_and_noncanonical_extension", validBody, func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
			hdr[assistantwire.ExtensionHeader] = []string{"ext_a"}
			hdr["x-persona-extension"] = []string{"ext_b"}
		}},
		{"comma_joined_extension", validBody, func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
			hdr.Add(assistantwire.ExtensionHeader, "ext_a, ext_b")
		}},
		{"whitespace_inside_extension", validBody, func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
			hdr.Add(assistantwire.ExtensionHeader, "ext a")
		}},
		{"control_char_in_extension", validBody, func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
			hdr[assistantwire.ExtensionHeader] = []string{"ext_a\x00spoof"}
		}},
		{"contradictory_full_with_extension", validBody, func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "full")
			hdr.Add(assistantwire.ExtensionHeader, "ext_a")
		}},
		{"contradictory_absent_role_with_extension", validBody, func(hdr http.Header) {
			hdr.Add(assistantwire.ExtensionHeader, "ext_a")
		}},
		{"bad_extension_fails_403_before_body_decode", `{not-json`, func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
		}},
	}

	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			before := port.calls.Load()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
			tc.setHeader(req.Header)
			rec := httptest.NewRecorder()
			h.mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status=%d body=%s, want 403", rec.Code, rec.Body.String())
			}
			if got := port.calls.Load(); got != before {
				t.Fatalf("port calls=%d, want 0 new calls", got-before)
			}
		})
	}

	// Verify 403 before 503 when port does not implement personalTodoSource.
	t.Run("reject_403_before_503_without_source_capability", func(t *testing.T) {
		noSourceHost := &manifestHost{mux: http.NewServeMux(), todos: stubTodoPort{personal: &scopeProbePort{}}}
		if err := (Module{}).Register(noSourceHost); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(validBody))
		req.Header.Add(assistantwire.RoleHeader, "extension")
		req.Header.Add(assistantwire.ExtensionHeader, "ext_a")
		req.Header.Add(assistantwire.ExtensionHeader, "ext_b")
		rec := httptest.NewRecorder()
		noSourceHost.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status=%d body=%s, want 403 before 503", rec.Code, rec.Body.String())
		}
	})

	// Valid single extension (including non-canonical key casing and trimmed value) succeeds.
	allowed := []struct {
		name      string
		wantScope string
		setHeader func(http.Header)
	}{
		{"owner_absent_role", "owner", nil},
		{"owner_full_role", "owner", func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "full")
		}},
		{"extension_canonical", "extension:ext-a", func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
			hdr.Add(assistantwire.ExtensionHeader, "  ext-a\t")
		}},
		{"extension_noncanonical_key", "extension:ext-b", func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
			hdr["x-persona-extension"] = []string{"ext-b"}
		}},
		{"extension_with_empty_noncanonical_slice", "extension:ext-c", func(hdr http.Header) {
			hdr.Add(assistantwire.RoleHeader, "extension")
			hdr[assistantwire.ExtensionHeader] = []string{"ext-c"}
			hdr["x-persona-extension"] = []string{}
		}},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(validBody))
			if tc.setHeader != nil {
				tc.setHeader(req.Header)
			}
			rec := httptest.NewRecorder()
			h.mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
			}
			if got, _ := port.lastScope.Load().(string); got != tc.wantScope {
				t.Fatalf("scope=%q, want %q", got, tc.wantScope)
			}
		})
	}
}

func TestRapidSourceScopeExtensionHeaderInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		role := rapid.SampledFrom([]string{"", "full", "extension", "readonly"}).Draw(rt, "role")
		keyCount := rapid.IntRange(0, 3).Draw(rt, "key_count")
		hdr := http.Header{}
		if role != "" {
			hdr.Set(assistantwire.RoleHeader, role)
		}
		keys := []string{assistantwire.ExtensionHeader, "x-persona-extension", "X-PERSONA-EXTENSION"}
		totalVals := 0
		var soleVal string
		for i := 0; i < keyCount; i++ {
			k := keys[i]
			nVals := rapid.IntRange(0, 2).Draw(rt, "nvals")
			vals := make([]string, 0, nVals)
			for j := 0; j < nVals; j++ {
				v := rapid.SampledFrom([]string{
					"ext-alpha", " ext_1 ", "", "   ", "ext_a,ext_b", "ext a", "ext\x00a", "ext\r\nb",
				}).Draw(rt, "val")
				vals = append(vals, v)
				totalVals++
				soleVal = v
			}
			hdr[k] = vals
		}

		req := httptest.NewRequest(http.MethodPost, modapi.PersonalTodosPath+"/from-source", nil)
		req.Header = hdr
		scope, ok := sourceScope(req)

		switch role {
		case "", "full":
			wantOK := totalVals == 0
			if ok != wantOK || (wantOK && scope != "owner") {
				rt.Fatalf("role=%q totalVals=%d: got (%q, %v), want owner/%v", role, totalVals, scope, ok, wantOK)
			}
		case "extension":
			trimmed := strings.TrimSpace(soleVal)
			validVal := totalVals == 1 && trimmed != "" && !strings.ContainsAny(trimmed, ", \t\r\n\x00")
			if ok != validVal || (validVal && scope != "extension:"+trimmed) {
				rt.Fatalf("role=extension hdr=%v: got (%q, %v), want valid=%v", hdr, scope, ok, validVal)
			}
		default:
			if ok {
				rt.Fatalf("role=%q hdr=%v: unexpectedly allowed scope=%q", role, hdr, scope)
			}
		}
	})
}
