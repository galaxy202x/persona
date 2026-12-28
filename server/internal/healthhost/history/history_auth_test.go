package history

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func relayedHistoryRequest(
	mux http.Handler,
	target string,
	role string,
	extHeaders []string,
	relayed bool,
	scopesKnown bool,
	scopes []string,
) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	for _, ext := range extHeaders {
		req.Header.Add(assistantwire.ExtensionHeader, ext)
	}
	if relayed {
		req = req.WithContext(assistantwire.WithHTTPRelayPrincipal(req.Context(), assistantwire.HTTPRelayPrincipal{
			Scopes:      scopes,
			ScopesKnown: scopesKnown,
		}))
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func TestHistoryRejectsRelayedMissingRoleAndUnscopedSamples(t *testing.T) {
	mux := historyMux(&fakeHistoryStore{})
	allPaths := []string{
		"/api/v1/assistant/health/history/intake",
		"/api/v1/assistant/health/history/intake/export",
		"/api/v1/assistant/health/history/strength",
		"/api/v1/assistant/health/history/strength/export",
		"/api/v1/assistant/health/history/samples",
		"/api/v1/assistant/health/history/samples/export",
	}

	// A hub-relayed request with no role header must never inherit in-process trust.
	for _, path := range allPaths {
		if w := relayedHistoryRequest(mux, path, "", nil, true, true, []string{extwire.ScopeHealthArchiveRead}); w.Code != http.StatusForbidden {
			t.Errorf("relayed missing role %s = %d, want 403", path, w.Code)
		}
		// Multi-value extension header with leading empty string must not bypass extension checks.
		if w := relayedHistoryRequest(mux, path, "full", []string{"", "forged-ext"}, true, true, nil); w.Code != http.StatusForbidden {
			t.Errorf("full role with extension header %s = %d, want 403", path, w.Code)
		}
	}

	samplePaths := []string{
		"/api/v1/assistant/health/history/samples",
		"/api/v1/assistant/health/history/samples/export",
	}
	for _, path := range samplePaths {
		for _, role := range []string{"scoped", "extension"} {
			extHeaders := []string(nil)
			if role == "extension" {
				extHeaders = []string{"other-ext"}
			}
			// Known scopes without health.archive.read must be refused.
			if w := relayedHistoryRequest(mux, path, role, extHeaders, true, true, []string{extwire.ScopeAgentsRead}); w.Code != http.StatusForbidden {
				t.Errorf("%s %s with unrelated scope = %d, want 403", role, path, w.Code)
			}
			if w := relayedHistoryRequest(mux, path, role, extHeaders, true, true, nil); w.Code != http.StatusForbidden {
				t.Errorf("%s %s with empty known scopes = %d, want 403", role, path, w.Code)
			}
			// Direct non-relayed requests cannot assert scoped/extension grants via raw headers.
			if w := relayedHistoryRequest(mux, path, role, extHeaders, false, false, nil); w.Code != http.StatusForbidden {
				t.Errorf("%s %s without relay context = %d, want 403", role, path, w.Code)
			}
			// Rolling upgrade from an N-1 hub (relayed, scopes unknown) stays allowed for sample routes.
			if w := relayedHistoryRequest(mux, path, role, extHeaders, true, false, nil); w.Code != http.StatusOK {
				t.Errorf("%s %s from N-1 hub = %d, want 200", role, path, w.Code)
			}
			// Current hub carrying exact health.archive.read scope is allowed for sample routes.
			if w := relayedHistoryRequest(mux, path, role, extHeaders, true, true, []string{extwire.ScopeHealthArchiveRead}); w.Code != http.StatusOK {
				t.Errorf("%s %s with health.archive.read = %d, want 200", role, path, w.Code)
			}
		}
	}
}

func TestHistoryAuthMatrixProperty(t *testing.T) {
	mux := historyMux(&fakeHistoryStore{})
	ownerPaths := []string{
		"/api/v1/assistant/health/history/intake",
		"/api/v1/assistant/health/history/intake/export",
		"/api/v1/assistant/health/history/strength",
		"/api/v1/assistant/health/history/strength/export",
	}
	samplePaths := []string{
		"/api/v1/assistant/health/history/samples",
		"/api/v1/assistant/health/history/samples/export",
	}
	roles := []string{"", "full", "scoped", "extension", "answer", "readonly", "link", "unknown"}
	scopePool := []string{extwire.ScopeHealthArchiveRead, extwire.ScopeAgentsRead, extwire.ScopeKBRead}

	rapid.Check(t, func(rt *rapid.T) {
		isSample := rapid.Bool().Draw(rt, "is_sample")
		var path string
		if isSample {
			path = rapid.SampledFrom(samplePaths).Draw(rt, "sample_path")
		} else {
			path = rapid.SampledFrom(ownerPaths).Draw(rt, "owner_path")
		}
		role := rapid.SampledFrom(roles).Draw(rt, "role")
		relayed := rapid.Bool().Draw(rt, "relayed")
		scopesKnown := rapid.Bool().Draw(rt, "scopes_known")
		scopes := rapid.SliceOfN(rapid.SampledFrom(scopePool), 0, 3).Draw(rt, "scopes")
		extHeaders := rapid.SliceOfN(rapid.SampledFrom([]string{"", " ", "health-reader"}), 0, 2).Draw(rt, "ext_headers")

		hasExt := slices.ContainsFunc(extHeaders, func(v string) bool { return strings.TrimSpace(v) != "" })
		wantAllow := false
		switch role {
		case "":
			wantAllow = !relayed && !hasExt
		case "full":
			wantAllow = !hasExt
		case "scoped", "extension":
			wantAllow = isSample && relayed && (!scopesKnown || slices.Contains(scopes, extwire.ScopeHealthArchiveRead))
		}

		w := relayedHistoryRequest(mux, path, role, extHeaders, relayed, scopesKnown, scopes)
		gotAllow := w.Code == http.StatusOK
		if gotAllow != wantAllow {
			rt.Fatalf("path=%s role=%q ext=%v relayed=%v scopesKnown=%v scopes=%v: status=%d wantAllow=%v",
				path, role, extHeaders, relayed, scopesKnown, scopes, w.Code, wantAllow)
		}
		if !gotAllow && w.Code != http.StatusForbidden {
			rt.Fatalf("denied request returned %d, want 403", w.Code)
		}
	})
}
