package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// nodeWorker runs on a user-selected Linux/macOS computer (`model-vitals node`).
// It reads local Codex, Claude Code, and Antigravity traces incrementally and returns only
// derived numeric aggregates over read-only RPC methods:
//
//   - vitals.sync      run a bounded incremental scan and return the updated 30-day Snapshot
//   - vitals.snapshot  return the latest Snapshot (running a scan if none cached yet)
//
// It makes no external network calls and never returns raw prompts, message text, or file paths.
type nodeWorker struct {
	mu       sync.Mutex
	home     string
	stateDir string
	tz       string
	budget   int64
	parsers  map[string]ParserFunc
	now      func() time.Time
	lastSnap *Snapshot
}

type nodeSyncParams struct {
	Timezone  string `json:"timezone,omitempty"`
	BudgetMiB int64  `json:"budget_mib,omitempty"`
}

func newNodeWorker(home, dataDir string, cfg configSpec) *nodeWorker {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	stateDir := filepath.Join(dataDir, "node-state")
	if dataDir == "" {
		stateDir = filepath.Join(home, ".persona", "model-vitals-node")
	}
	return &nodeWorker{
		home:     home,
		stateDir: stateDir,
		tz:       cfg.Timezone,
		budget:   DefaultBudget,
		parsers:  DefaultParsers(),
		now:      time.Now,
	}
}

func nodeProgram() ext.Program {
	var mu sync.Mutex
	var worker *nodeWorker
	return ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init: func(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
			var cfg configSpec
			if err := in.Config(&cfg); err != nil {
				return nil, err
			}
			home, _ := os.UserHomeDir()
			mu.Lock()
			worker = newNodeWorker(home, in.Info().DataDir, cfg)
			mu.Unlock()
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			"vitals": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				mu.Lock()
				w := worker
				mu.Unlock()
				if w == nil {
					return nil, errors.New("node worker not initialized")
				}
				return w.rpc(ctx, method, params)
			},
		},
	}
}

func (w *nodeWorker) rpc(_ context.Context, method string, params json.RawMessage) (any, error) {
	var p nodeSyncParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	switch method {
	case "sync":
		return w.sync(p)
	case "snapshot":
		return w.snapshot(p)
	default:
		return nil, ext.UnknownMethod("vitals." + method)
	}
}

func (w *nodeWorker) sync(p nodeSyncParams) (*Snapshot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	tz := w.tz
	if p.Timezone != "" {
		tz = p.Timezone
	}
	budget := w.budget
	if p.BudgetMiB > 0 {
		capped := min(p.BudgetMiB, 512)
		budget = capped << 20
	}

	summary, err := RunLocalScan(w.home, w.stateDir, w.parsers, w.now(), tz, budget)
	if err != nil {
		if errors.Is(err, ErrScanBusy) && w.lastSnap != nil {
			cp := *w.lastSnap
			return &cp, nil
		}
		return nil, sanitizeNodeError(err)
	}
	cp := summary.Snapshot
	w.lastSnap = &cp
	return &summary.Snapshot, nil
}

func (w *nodeWorker) snapshot(p nodeSyncParams) (*Snapshot, error) {
	w.mu.Lock()
	if w.lastSnap != nil {
		tz := w.tz
		if p.Timezone != "" {
			tz = p.Timezone
		}
		now := w.now()
		wantLoc, wantZone := resolveLocationAt(tz, now)
		wantToday := now.In(wantLoc).Format("2006-01-02")
		if w.lastSnap.Zone == wantZone && w.lastSnap.Today == wantToday {
			cp := *w.lastSnap
			w.mu.Unlock()
			return &cp, nil
		}
	}
	w.mu.Unlock()
	return w.sync(p)
}

var (
	safeOperationRe = regexp.MustCompile(`^[a-z_]{1,24}$`)
	safeReasonRe    = regexp.MustCompile(`^[a-z0-9 .'-]{1,80}$`)
)

// sanitizeNodeError removes host filesystem paths from errors returned over the node RPC.
// Only the filesystem operation and a generic errno reason are forwarded; wrapped PathError,
// LinkError, SyscallError and Errno values are all covered. Unknown error text is never echoed
// because it may embed a local path.
func sanitizeNodeError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrScanBusy) {
		return err
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return fmt.Errorf("local scan failed (%s): %s", safeFileOp(pathErr.Op), safeErrReason(pathErr.Err))
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return fmt.Errorf("local scan failed (%s): %s", safeFileOp(linkErr.Op), safeErrReason(linkErr.Err))
	}
	var sysErr *os.SyscallError
	if errors.As(err, &sysErr) {
		return fmt.Errorf("local scan failed (%s): %s", safeFileOp(sysErr.Syscall), safeErrReason(sysErr.Err))
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Errorf("local scan failed: %s", safeErrReason(errno))
	}
	return errors.New("local scan failed")
}

func safeFileOp(op string) string {
	if safeOperationRe.MatchString(op) {
		return op
	}
	return "filesystem"
}

func safeErrReason(err error) string {
	if err == nil {
		return "filesystem error"
	}
	reason := strings.TrimSpace(err.Error())
	if safeReasonRe.MatchString(reason) {
		return reason
	}
	return "filesystem error"
}
