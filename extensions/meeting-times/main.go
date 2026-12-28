// Meeting Times compares only the schedules supplied with the current
// request. It has no calendar, network, storage or messaging privileges.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

//go:embed locales/*.json
var messages embed.FS

type service struct {
	now    func() time.Time
	labels map[string]string
}

func (s *service) init(_ context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
	locale := "en"
	if init != nil {
		lang := strings.ToLower(strings.Split(strings.ReplaceAll(init.Hub.Locale, "_", "-"), "-")[0])
		switch lang {
		case "", "zh":
			locale = "zh-Hans"
		case "ja":
			locale = "ja"
		}
	}
	data, err := messages.ReadFile("locales/" + locale + ".json")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &s.labels); err != nil {
		return nil, err
	}
	return nil, nil
}

func (s *service) call(ctx context.Context, p wire.MCPToolCallParams) (wire.MCPToolCallResult, error) {
	name := string(p.Contribution)
	var result any
	var err error
	if name == individualTool || name == individualCalendarTool {
		result, err = calculateIndividuals(ctx, name, p.Args, s.now())
	} else if name == busyTool {
		result, err = convertBusy(ctx, p.Args)
	} else if name == seriesTool || name == seriesCalendarTool {
		result, err = calculateSeries(ctx, name, p.Args, s.now())
	} else {
		result, err = calculate(ctx, name, p.Args, s.now())
	}
	if err != nil {
		if ctx.Err() != nil {
			return wire.MCPToolCallResult{}, ctx.Err()
		}
		code := "invalid_params"
		if errors.Is(err, errSelection) || errors.Is(err, errSeriesSelection) || errors.Is(err, errIndividualSelection) {
			code = "conflict"
		}
		message := s.labels[err.Error()]
		if message == "" {
			message = s.labels[errScope.Error()]
		}
		return wire.MCPToolCallResult{}, &ext.Error{Code: code, Message: message}
	}
	raw, err := json.Marshal(result)
	if err != nil || len(raw) > 48<<10 {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "failed", Message: s.labels[errScope.Error()]}
	}
	return wire.MCPToolCallResult{Text: string(raw)}, nil
}

func program(now func() time.Time) ext.Program {
	var about struct{ ID, Version string }
	if err := json.Unmarshal(manifest, &about); err != nil {
		panic(err)
	}
	svc := &service{now: now}
	return ext.Program{
		ID: about.ID, Version: about.Version, Manifest: manifest, Init: svc.init,
		Namespaces: map[string]ext.Handler{
			ext.MCPToolsNamespace: ext.Methods{"call": ext.Method(svc.call)}.For(findTool, checkTool, calendarTool, seriesTool, seriesCalendarTool, busyTool, individualTool, individualCalendarTool),
		},
	}
}

func main() { ext.Main(program(time.Now)) }
