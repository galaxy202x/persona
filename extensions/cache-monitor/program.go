//persona:layer library
package main

import (
	"context"
	"embed"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed locales l10n
var resources embed.FS

type monitorConfig struct {
	machine wire.UsageMachineID
	granted bool
}

type monitor struct {
	config atomic.Pointer[monitorConfig]
}

func Program() ext.Program {
	service := &monitor{}
	return ext.Program{ID: "cache-monitor", Version: version, Manifest: manifest,
		Init: func(_ context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
			if init == nil {
				return nil, errors.New("cache-monitor: nil init params")
			}
			var config struct {
				Machine wire.UsageMachineID `json:"usage_machine"`
			}
			if err := init.Config(&config); err != nil {
				return nil, err
			}
			machine := config.Machine
			if strings.TrimSpace(string(machine)) == "" {
				machine = ""
			}
			service.config.Store(&monitorConfig{
				machine: machine,
				granted: slices.Contains(init.Granted.Hub, "machines.usage.read"),
			})
			return nil, nil
		},
		UI: map[string]ext.Page{
			PageID:     {Render: service.render, Action: service.action},
			OverviewID: {Render: service.render},
		},
	}
}

func Run(ctx context.Context, _ string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	err := ext.Serve(ctx, os.Stdin, os.Stdout, Program())
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (service *monitor) currentConfig() monitorConfig {
	if cfg := service.config.Load(); cfg != nil {
		return *cfg
	}
	return monitorConfig{}
}

func (service *monitor) render(ctx context.Context, request *ext.UIRequest) (*wire.View, error) {
	if request == nil {
		return nil, errors.New("cache-monitor: nil UI request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg := service.currentConfig()
	if !cfg.granted {
		return view(request.UIParams, nil, "review_access"), nil
	}
	if cfg.machine == "" {
		return view(request.UIParams, nil, "choose_machine"), nil
	}
	if request.Hub == nil {
		return view(request.UIParams, nil, "unavailable"), nil
	}
	snapshot, err := request.Hub.MachineUsageSnapshot(ctx, wire.MachineUsageParams{MachineID: cfg.machine})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ext.ErrClosed) {
			return nil, err
		}
		return view(request.UIParams, nil, "unavailable"), nil
	}
	return view(request.UIParams, &snapshot, ""), nil
}

func (service *monitor) action(ctx context.Context, request *ext.UIRequest) (*wire.ActionResult, error) {
	result, err := service.render(ctx, request)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: result}, nil
}
