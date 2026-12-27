package codexmodel_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
)

func probeConfig(client *http.Client) codexmodel.CatalogProbeConfig {
	return codexmodel.CatalogProbeConfig{
		Paths:      []string{"/models", "/codex/models"},
		Timeout:    time.Second,
		MaxBytes:   32 << 20,
		SessionEnv: "PERSONA_OPENCODE_SESSION",
		NewClient:  func(map[string]string) *http.Client { return client },
	}
}

func TestProbeGatewayCatalogFindsFirstCatalog(t *testing.T) {
	var gotAuth, gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			gotAuth = r.Header.Get("Authorization")
			gotVersion = r.URL.Query().Get("client_version")
			_, _ = io.WriteString(w, codexCatalogBody)
		case "/codex/models":
			_, _ = io.WriteString(w, openAIModelsBody)
		}
	}))
	defer srv.Close()

	cfg := probeConfig(srv.Client())
	cfg.SessionEnv = "PERSONA_OPENCODE_SESSION"
	got, sure := codexmodel.ProbeGatewayCatalog(context.Background(), cfg, srv.URL, "secret-key", "0.172.0",
		map[string]string{"PERSONA_OPENCODE_SESSION": "sess-1"})
	if got != srv.URL+"/models" || !sure {
		t.Fatalf("probe = (%q, %v), want %q true", got, sure, srv.URL+"/models")
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if gotVersion != "0.172.0" {
		t.Fatalf("client_version = %q", gotVersion)
	}
}

func TestProbeGatewayCatalogUnsurePathStillFindsLaterCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, codexCatalogBody)
	}))
	defer srv.Close()

	got, sure := codexmodel.ProbeGatewayCatalog(context.Background(), probeConfig(srv.Client()), srv.URL, "k", "0.172.0", nil)
	if got != srv.URL+"/codex/models" || !sure {
		t.Fatalf("probe = (%q, %v), want later catalog found=true", got, sure)
	}
}

func TestProbeGatewayCatalogAllAnswersAreNonCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, openAIModelsBody)
	}))
	defer srv.Close()

	got, sure := codexmodel.ProbeGatewayCatalog(context.Background(), probeConfig(srv.Client()), srv.URL, "k", "0.172.0", nil)
	if got != "" || !sure {
		t.Fatalf("probe = (%q, %v), want empty sure=true", got, sure)
	}
}

func TestProbeGatewayCatalogUnreachableIsUnsure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	got, sure := codexmodel.ProbeGatewayCatalog(context.Background(), probeConfig(http.DefaultClient), url, "k", "0.172.0", nil)
	if got != "" || sure {
		t.Fatalf("probe = (%q, %v), want empty sure=false", got, sure)
	}
}

func TestProbeGatewayCatalogNilClientAndEmptyPathsAreUnsure(t *testing.T) {
	cfg := codexmodel.CatalogProbeConfig{
		Paths:   []string{"/models"},
		Timeout: time.Second,
	}
	if got, sure := codexmodel.ProbeGatewayCatalog(context.Background(), cfg, "http://127.0.0.1:1", "k", "0.172.0", nil); got != "" || sure {
		t.Fatalf("nil NewClient = (%q, %v), want empty sure=false", got, sure)
	}

	cfg.NewClient = func(map[string]string) *http.Client { return nil }
	if got, sure := codexmodel.ProbeGatewayCatalog(context.Background(), cfg, "http://127.0.0.1:1", "k", "0.172.0", nil); got != "" || sure {
		t.Fatalf("NewClient returning nil = (%q, %v), want empty sure=false", got, sure)
	}

	emptyPaths := probeConfig(http.DefaultClient)
	emptyPaths.Paths = nil
	if got, sure := codexmodel.ProbeGatewayCatalog(context.Background(), emptyPaths, "http://127.0.0.1:1", "k", "0.172.0", nil); got != "" || sure {
		t.Fatalf("empty Paths = (%q, %v), want empty sure=false", got, sure)
	}
}
