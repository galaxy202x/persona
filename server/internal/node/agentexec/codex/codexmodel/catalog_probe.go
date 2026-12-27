package codexmodel

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
)

// CatalogProbeConfig is the node-owned tuning and HTTP seam for the gateway
// catalog probe. The underlying type stays unexported behind this alias so the
// library adds no exported-field record; the node builds it as a keyed literal.
type CatalogProbeConfig = catalogProbeConfig

type catalogProbeConfig struct {
	// Paths are the gateway-relative paths tried below the provider base URL,
	// most likely first.
	Paths []string
	// Timeout bounds the whole probe (all paths at once).
	Timeout time.Duration
	// MaxBytes is the most of one answer the probe reads; a larger body is not
	// taken for a catalog.
	MaxBytes int64
	// SessionEnv is the proxy session header env key passed to the gateway.
	SessionEnv string
	// NewClient builds the HTTP client with the node's proxy/redirect policy.
	NewClient func(env map[string]string) *http.Client
}

// ProbeGatewayCatalog asks each configured path below base at once, as Codex
// would ask its model_catalog_url, and returns the first that answers with a
// catalog. With none, sure reports whether every path answered (an answer that
// is no catalog), not an error, no answer in time, a body that did not arrive
// whole in time, or a status that may pass (5xx, 408, 429).
func ProbeGatewayCatalog(ctx context.Context, cfg CatalogProbeConfig, base, key, version string, env map[string]string) (catalog string, sure bool) {
	const (
		none = iota
		found
		unsure
	)
	if len(cfg.Paths) == 0 || cfg.NewClient == nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	client := cfg.NewClient(env) // no redirect: Codex follows none for a catalog either
	if client == nil {
		return "", false
	}
	maxBytes := cfg.MaxBytes
	if maxBytes < 0 {
		maxBytes = 0
	}
	got := make([]chan int, len(cfg.Paths))
	for i, path := range cfg.Paths {
		got[i] = make(chan int, 1)
		go func() {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path+"?"+url.Values{"client_version": {ClientVersion(version)}}.Encode(), nil)
			if err != nil {
				got[i] <- none
				return
			}
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("Accept", "application/json")
			modelhttp.SetDefaultUserAgent(req.Header) // Persona's own request, as its other gateway requests (#8775)
			modelhttp.SetOpenCodeSession(req.Header, req.URL.String(), env[cfg.SessionEnv])
			resp, err := client.Do(req)
			switch {
			case err != nil:
				got[i] <- unsure
				return
			case resp.StatusCode >= 500, resp.StatusCode == http.StatusRequestTimeout, resp.StatusCode == http.StatusTooManyRequests:
				resp.Body.Close()
				got[i] <- unsure
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				got[i] <- none
				return
			}
			body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
			switch {
			case err != nil: // cut off, or past the probe's time: an answer that did not arrive says nothing
				got[i] <- unsure
			case int64(len(body)) <= maxBytes && IsCatalog(body):
				got[i] <- found
			default:
				got[i] <- none
			}
		}()
	}
	sure = true
	for i, path := range cfg.Paths {
		switch <-got[i] {
		case found:
			return base + path, true
		case unsure:
			sure = false
		}
	}
	return "", sure
}
