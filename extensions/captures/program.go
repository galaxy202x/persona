package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Program is the standalone capture entry point. Init publishes the real
// record-backed Service before page or shortcut callbacks can use it. Without
// the capability, exact grants and trusted bindings the UI stays honestly
// unavailable; there is no process-memory fallback.
func Program() ext.Program { return programWithService(nil) }

func programWithService(service *Service) ext.Program {
	var current atomic.Pointer[Service]
	if service != nil {
		current.Store(service)
	}
	var quickCap quickCapability
	var runOnce sync.Once
	start := func(ctx context.Context, svc *Service) {
		if svc == nil {
			return
		}
		runOnce.Do(func() { go svc.Run(ctx) })
	}
	ui := newPageFromPointer(&current)
	return ext.Program{
		ID:       "captures",
		Version:  version,
		Manifest: manifest,
		Init: func(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			if init != nil {
				quickCap.record(init.Hub.Capabilities)
			}
			if injected := current.Load(); injected != nil {
				if init != nil {
					start(ctx, injected)
				}
				return nil, nil
			}
			if init == nil || hub == nil || !recordsInitialized(init) {
				return nil, nil
			}
			scope := Scope{Owner: init.Hub.OwnerRef, Installation: init.Hub.InstallationRef}
			store, err := newHubRecordStore(hub, scope)
			if err != nil {
				return nil, nil
			}
			created, err := NewService(scope, store, grantedOptions(init, hub)...)
			if err != nil {
				return nil, nil
			}
			current.Store(created)
			start(ctx, created)
			return nil, nil
		},
		UI: map[string]ext.Page{
			InboxPage:  {Render: ui.renderInbox, Action: ui.actionInbox},
			ActiveCard: {Render: ui.renderCard},
		},
		Shortcuts: quickCaptureShortcuts(&current, &quickCap),
		RoutineFacts: map[string]ext.RoutineFactsCollector{
			routineFactsID: func(ctx context.Context, request wire.RoutineFactsParams) (wire.RoutineFactsResult, error) {
				return current.Load().RoutineFacts(ctx, request)
			},
		},
	}
}

// grantedOptions turns on sorting, filing and notices only for the permissions the owner agreed to. An installation that has not
// agreed to them keeps saving captures as before.
func grantedOptions(init *ext.Init, hub *ext.Hub) []Option {
	var options []Option
	if slices.Contains(init.Granted.Hub, "models") {
		options = append(options, WithClassifier(newModelClassifier(hub)))
	}
	if slices.Contains(init.Granted.Hub, scopeKBWrite) {
		options = append(options, WithFiler(&kbFiler{kb: hub, locale: init.Hub.Locale}))
	}
	if slices.Contains(init.Granted.Hub, "notify") {
		if client, err := init.HubHTTPClient(); err == nil {
			options = append(options, WithNotifier(&hubNotifier{hub: hub, client: client}))
		}
	}
	return options
}

func recordsInitialized(init *ext.Init) bool {
	if !slices.Contains(init.Hub.Capabilities, wire.HubCapabilityStorageRecords) ||
		init.Hub.OwnerRef == "" || init.Hub.InstallationRef == "" ||
		init.Granted.Storage == nil {
		return false
	}
	for _, collection := range []string{
		recordCollectionCaptures, recordCollectionOperations, recordCollectionActive,
		recordCollectionPending, recordCollectionFiled,
	} {
		if !slices.Contains(init.Granted.Storage.Records, collection) {
			return false
		}
	}
	return true
}

// Run serves the stdio protocol and answers the source manifest command used by packaging checks.
func Run(ctx context.Context, _ string) error {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, err := os.Stdout.Write(manifest)
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := ext.Serve(ctx, os.Stdin, os.Stdout, Program())
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
