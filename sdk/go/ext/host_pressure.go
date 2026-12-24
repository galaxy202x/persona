package ext

import (
	"context"
	"errors"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Host pressure (docs/extensions/extensions.md, "Host pressure: host.pressure"): how busy the foreground of the
// machine running the hub's manager is, graded and debounced, for background work that wants to step aside. Every
// extension may ask; it needs no scope. Call it with Hub.HostPressure, which fails open to L0, or raw with Hub.Call
// and MethodHostPressure and ReadPressure.

// MethodHostPressure is the host RPC that answers a Pressure; it takes {}.
const MethodHostPressure = "host.pressure"

// PressureTier is a host pressure grade.
type PressureTier string

const (
	PressureL0 PressureTier = "L0" // normal: run at your own pace
	PressureL1 PressureTier = "L1" // elevated: stretch the gaps between background steps
	PressureL2 PressureTier = "L2" // high: yield, and ask again after RetryAfterMS
)

// PressureReasonUnsupported is the reason ReadPressure gives when the hub does not answer host.pressure.
const PressureReasonUnsupported = "unsupported"

// PressureReasonUnknownTier is the reason ReadPressure adds when a newer hub sends a tier this SDK does not know;
// the tier is then read as L0, like a hub that cannot say: a caller never holds back on a grade it cannot read.
const PressureReasonUnknownTier = "unknown_tier"

// Pressure is host.pressure's answer. Reasons are stable short strings (db_fg_wait, io_psi, load, …); ignore one
// you do not know. The readings are the raw values behind the tier; zero means the hub's machine does not expose
// that signal.
type Pressure struct {
	Version         int          `json:"version"`
	Tier            PressureTier `json:"tier"`
	Reasons         []string     `json:"reasons"`
	RetryAfterMS    int64        `json:"retry_after_ms"`
	SampledAt       string       `json:"sampled_at"` // RFC 3339, UTC
	SampledAtUnix   int64        `json:"sampled_at_unix"`
	SampledAtUnixMS int64        `json:"sampled_at_unix_ms"`

	ForegroundKnown          bool    `json:"foreground_known"`
	ForegroundActive         int64   `json:"foreground_active"`
	DBFgWaiting              int64   `json:"db_fg_waiting"`
	DBFgUtilization          float64 `json:"db_fg_utilization"` // 0-1
	DBSaturatedDelta         int64   `json:"db_saturated_delta"`
	DBLockContentionDelta    int64   `json:"db_lock_contention_delta"`
	IOSomeAvg10              float64 `json:"io_some_avg10"`
	IOFullAvg10              float64 `json:"io_full_avg10"`
	CPUSomeAvg10             float64 `json:"cpu_some_avg10"`
	LoadPerCPU               float64 `json:"load_per_cpu"`
	ManagerMemBytes          uint64  `json:"manager_mem_bytes"`
	ManagerMemSoftLimitBytes uint64  `json:"manager_mem_soft_limit_bytes"`
	ManagerMemRatio          float64 `json:"manager_mem_ratio"`
}

// HostPressure asks the hub for the current host pressure and returns the grade to act on, failing open like
// ReadPressure: a hub from before host.pressure (unknown_method or method_not_found), an empty tier and a tier from
// a newer hub this SDK does not know all read as PressureL0, the last with reason "unknown_tier" and no
// RetryAfterMS. Any other failure returns PressureL0 and the error; L0 is still safe to act on. Reasons are never
// nil.
func (h *Hub) HostPressure(ctx context.Context) (Pressure, error) {
	var p Pressure
	err := h.Call(ctx, MethodHostPressure, struct{}{}, &p)
	return ReadPressure(p, err)
}

// ReadPressure turns the outcome of a raw host.pressure call into a grade to act on, failing open:
//
//	var p ext.Pressure
//	err := hub.Call(ctx, ext.MethodHostPressure, struct{}{}, &p)
//	p, err = ext.ReadPressure(p, err)
//
// A hub from before host.pressure answers unknown_method (or method_not_found); that is L0 with reason
// "unsupported" and no error, so a caller never holds back on an older hub. Any other failure (the call timed out,
// ctx ended, an answer that does not decode) is L0 and the error: L0 is still safe to act on. An empty tier, and a
// tier from a newer hub this SDK does not know, read as L0 with no RetryAfterMS (the latter with reason
// "unknown_tier"). Reasons are never nil.
func ReadPressure(p Pressure, err error) (Pressure, error) {
	var e *Error
	switch {
	case errors.As(err, &e) && (e.Code == wire.ErrorCodeUnknownMethod || e.Code == "method_not_found"):
		return Pressure{Tier: PressureL0, Reasons: []string{PressureReasonUnsupported}}, nil
	case err != nil:
		return Pressure{Tier: PressureL0, Reasons: []string{}}, err
	}
	if p.Reasons == nil {
		p.Reasons = []string{}
	}
	switch p.Tier {
	case PressureL0, PressureL1, PressureL2:
	case "":
		p.Tier, p.RetryAfterMS = PressureL0, 0
	default:
		p.Tier, p.RetryAfterMS, p.Reasons = PressureL0, 0, append(p.Reasons, PressureReasonUnknownTier)
	}
	return p, nil
}
