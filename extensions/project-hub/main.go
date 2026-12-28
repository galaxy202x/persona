package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/desk"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/mcpserver"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

//go:embed persona-extension.json
var authorManifest []byte

// Matches the runtime projection in marketplace scripts/manifest.py; the install package exports this same manifest from the binary.
var manifest = packagedManifest(authorManifest)

// watchEvery is the interval at which the extension checks for external host writes from `project-hub mcp` to state.json/usage.json.
const watchEvery = 2 * time.Second

// usage help output must include all tokens listed in manifest contributes.mcp_servers[].requires (mcp).
const usage = `project-hub: Persona 项目工作台扩展程序（0.9.0）。

Usage:
  project-hub mcp [--data DIR]   以 stdio JSON-RPC 2.0 提供纯本地非破坏性 MCP 工具（无 Hub 凭据）
  project-hub manifest           输出扩展运行时清单 JSON
  project-hub help               显示此帮助信息

数据目录解析优先级：
  1. --data DIR
  2. 环境变量 PERSONA_PROJECT_HUB_DATA
  3. 运行中扩展记录的定位文件（~/.config/persona-project-hub/data-dir，仅当目录存在）
  4. 默认宿主机 Persona 扩展数据目录（$PERSONA_HOME/extensions/data/project-hub 或 ~/.persona/extensions/data/project-hub）
`

func packagedManifest(raw []byte) []byte {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		panic(err)
	}
	for _, k := range []string{"icon", "tags", "replaces"} {
		delete(m, k)
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		panic(err)
	}
	return out
}

// dispatch handles standalone subcommands (help, mcp); all other arguments (including empty args and manifest) delegate to ext.Main.
func dispatch(args []string, in io.Reader, out io.Writer) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "help", "-h", "--help":
		_, err := io.WriteString(out, usage)
		return true, err
	case "mcp":
		return true, runMCP(args[1:], in, out)
	}
	return false, nil
}

func runMCP(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("project-hub mcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	data := fs.String("data", "", "扩展数据目录（默认自动发现 ~/.persona/extensions/data/project-hub）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("project-hub mcp: unexpected argument %q", fs.Arg(0))
	}
	dir, err := store.DataDir(*data)
	if err != nil {
		return err
	}
	return mcpserver.Serve(context.Background(), in, out, dir, time.Now)
}

func watchExternal(ctx context.Context, d *desk.Desk, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.CheckExternalChanges()
		}
	}
}

func program() ext.Program {
	var (
		d         *desk.Desk
		watchMu   sync.Mutex
		stopWatch context.CancelFunc
	)
	ui := ext.Page{Render: func(ctx context.Context, r *ext.UIRequest) (*wire.View, error) { return d.Render(ctx, r) }, Action: func(ctx context.Context, r *ext.UIRequest) (*ext.ActionResult, error) { return d.Action(ctx, r) }}
	run := func(ctx context.Context, _ *ext.Hub, p wire.ScheduleRunParams) (wire.ScheduleRunResult, error) {
		return wire.ScheduleRunResult{}, d.Schedule(ctx, p)
	}
	board := ext.Page{Render: ui.Render,
		Query: func(ctx context.Context, r *ext.QueryRequest) (*wire.UIQueryResult, error) { return d.Query(ctx, r) },
		BundleAction: func(ctx context.Context, r *ext.UIRequest) (*wire.UIBundleActionResult, error) {
			return d.BundleAction(ctx, r)
		},
	}
	var spec struct{ ID, Version string }
	if err := json.Unmarshal(manifest, &spec); err != nil {
		panic(err)
	}
	return ext.Program{ID: spec.ID, Version: spec.Version, Manifest: manifest,
		Init: func(ctx context.Context, i *ext.Init, h *ext.Hub) (map[string]any, error) {
			cfg := desk.Config{MeetingEvents: true}
			if e := i.Config(&cfg); e != nil {
				return nil, e
			}
			c, e := hub.New(h, i.Hub.URL, i.Hub.Token)
			if e != nil {
				return nil, e
			}
			dataDir := i.Info().DataDir
			store.Remember(dataDir)
			d, e = desk.New(c, dataDir, i.Hub.Timezone, cfg, func() {
				for _, k := range []string{"board", "declarative", "overview", "panel"} {
					if i.On("ui", k) {
						_ = h.Invalidate(k)
					}
				}
			})
			if e != nil {
				return nil, e
			}
			watchMu.Lock()
			if stopWatch != nil {
				stopWatch()
				stopWatch = nil
			}
			if ctx != nil {
				wctx, cancel := context.WithCancel(ctx)
				stopWatch = cancel
				go watchExternal(wctx, d, watchEvery)
			}
			watchMu.Unlock()
			return nil, nil
		}, UI: map[string]ext.Page{"board": board, "declarative": ui, "overview": {Render: ui.Render}, "panel": {Render: ui.Render, Action: ui.Action}}, Schedules: map[string]ext.ScheduleRunner{"pulse": run},
		Namespaces: map[string]ext.Handler{"event": func(ctx context.Context, topic string, data json.RawMessage) (any, error) {
			return nil, d.Event(ctx, topic, data)
		}, ext.MCPToolsNamespace: ext.Methods{
			"call":     func(ctx context.Context, data json.RawMessage) (any, error) { return d.Tool(ctx, "call", data) },
			"describe": func(ctx context.Context, data json.RawMessage) (any, error) { return d.Tool(ctx, "describe", data) },
			"do":       func(ctx context.Context, data json.RawMessage) (any, error) { return d.Tool(ctx, "do", data) },
		}.For()}}
}

func main() {
	log.SetFlags(0)
	handled, err := dispatch(os.Args[1:], os.Stdin, os.Stdout)
	if err != nil {
		log.Fatal(err)
	}
	if !handled {
		ext.Main(program())
	}
}
