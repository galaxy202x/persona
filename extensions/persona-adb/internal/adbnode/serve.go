package adbnode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

type pingResult struct {
	OK   bool `json:"ok"`
	Pong bool `json:"pong"`
}

func decodeCallParams(raw json.RawMessage, dst *adbwire.Call) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] != '{' {
		return errors.New("call params must be a JSON object")
	}
	if err := adbwire.CheckStrictJSONObject(raw, adbwire.MaxRPCJSONBytes); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing tokens in call params")
	}
	return nil
}

// Serve handles one node-side connector call. The hub forwards a single
// "call" method carrying adbwire.Call; the node answers the matching result.
// It also answers "ping" for the doctor/online check.
func Serve(ctx context.Context, r *Runner, method string, params json.RawMessage) (any, error) {
	if r == nil {
		r = New("")
	}
	switch method {
	case "ping":
		return pingResult{OK: true, Pong: true}, nil
	case "call":
		var c adbwire.Call
		if err := decodeCallParams(params, &c); err != nil {
			return nil, fmt.Errorf("invalid call params: %w", err)
		}
		return Dispatch(ctx, r, c), nil
	default:
		return nil, fmt.Errorf("unknown node method %q", method)
	}
}

// Dispatch executes one adbwire.Call.
func Dispatch(ctx context.Context, r *Runner, c adbwire.Call) any {
	if r == nil {
		r = New("")
	}
	switch c.Op {
	case "ping":
		return adbwire.Result{OK: true, ExitCode: 0, Stdout: "pong"}
	case "devices":
		return r.Devices(ctx)
	case "mdns":
		return r.MDNServices(ctx)
	case "shell":
		return r.Shell(ctx, c.Serial, c.Args, c.TimeoutSeconds, c.MaxOutputBytes)
	case "screenshot":
		return r.Screenshot(ctx, c.Serial)
	case "ui_tree":
		return r.UIXML(ctx, c.Serial)
	case "tap":
		return r.Tap(ctx, c.Serial, c.X, c.Y)
	case "key":
		return r.Key(ctx, c.Serial, c.KeyCode)
	case "swipe":
		return r.Swipe(ctx, c.Serial, c.X, c.Y, c.X2, c.Y2, c.DurationMs)
	case "longpress":
		return r.LongPress(ctx, c.Serial, c.X, c.Y, c.DurationMs)
	case "text":
		useKB := true
		if c.UseADBKeyboard != nil {
			useKB = *c.UseADBKeyboard
		}
		rep := r.InputText(ctx, TextOptions{
			Serial:            c.Serial,
			Text:              c.Text,
			X:                 c.X,
			Y:                 c.Y,
			LongPressMs:       c.DurationMs,
			TryKey279First:    c.TryKey279First,
			UseADBKeyboard:    useKB,
			PasteX:            c.PasteX,
			PasteY:            c.PasteY,
			ClipboardExternal: c.ClipboardExternal,
			TimeoutS:          c.TimeoutSeconds,
		})
		out := adbwire.TextResult{
			Result:    rep.Result,
			Clipboard: rep.Clipboard,
			Path:      rep.Path,
			Readback:  rep.Readback,
		}
		if rep.Menu != nil {
			out.Menu = &adbwire.MenuTarget{
				X: rep.Menu.X, Y: rep.Menu.Y, Label: rep.Menu.Label, Source: rep.Menu.Source,
			}
		}
		for _, s := range rep.Steps {
			out.Steps = append(out.Steps, adbwire.TextStep{Name: s.Name, OK: s.OK, Detail: s.Detail})
		}
		return out
	case "install":
		return r.Install(ctx, c.Serial, c.Path, c.Reinstall, c.TimeoutSeconds)
	case "connect":
		return r.Connect(ctx, c.Address)
	case "disconnect":
		target := c.Address
		if target == "" {
			target = c.Serial
		}
		return r.Disconnect(ctx, target)
	default:
		return adbwire.Result{OK: false, ExitCode: -1, Error: "unknown_op", Message: "unknown op " + c.Op}
	}
}
