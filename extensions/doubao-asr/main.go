package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = packagedManifest(authorManifest)

type app struct {
	mu            sync.RWMutex
	active        atomic.Bool
	slots         chan struct{}
	clientFactory func() *Client
	appKey        string
	dataDir       string
	vocabLines    []string
}

func (a *app) configSnapshot() (appKey, dataDir string, vocabLines []string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.appKey, a.dataDir, slices.Clone(a.vocabLines)
}

type extensionConfig struct {
	Vocabulary []string `json:"vocabulary"`
}

func main() {
	ext.Main(program())
}

func program() ext.Program {
	var spec struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &spec); err != nil {
		panic(err)
	}
	a := &app{slots: make(chan struct{}, maxProviderJobs)}
	return ext.Program{
		HTTP:     a.handler(),
		ID:       spec.ID,
		Version:  spec.Version,
		Manifest: manifest,
		Init: func(ctx context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
			appKey := resolveAppKey(init.Secrets["app_key"])
			dataDir := init.Info().DataDir
			if dataDir == "" {
				dataDir = ext.Env().Data
			}
			var cfg extensionConfig
			if err := init.Config(&cfg); err != nil {
				return nil, fmt.Errorf("扩展配置无效: %w", err)
			}
			a.mu.Lock()
			a.appKey = appKey
			a.dataDir = dataDir
			a.vocabLines = slices.Clone(cfg.Vocabulary)
			a.mu.Unlock()
			a.active.Store(init.Active == nil || slices.Contains(init.Active["transcription"], providerID))
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			ext.MCPToolsNamespace: ext.Methods{
				"call":     a.callMCP,
				"describe": a.describeLearn,
				"do":       a.doLearn,
			}.For(),
		},
	}
}
