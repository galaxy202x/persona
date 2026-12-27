// Package deploymentwake holds the pure routing and validation rules for
// deployment-failure wakes: who may be woken, what makes two reports the same
// failure and how long one holds back the next. The root assistant package
// keeps the durable relay, its locks and prompt rendering.
//
//persona:layer library
package deploymentwake

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TargetMain is the only non-default wake target.
const TargetMain = assistantwire.DeploymentFailureTargetMain

// FromMain is the fixed server-side relay attribution for a whole-batch wake.
// It is never taken from the script payload.
const FromMain = "deployment_batch"

// FromTitleMain labels the relay message in the main chat.
const FromTitleMain = "Deployment batch"

const (
	maxBatchLen       = 200
	maxStageLen       = 200
	maxLogLen         = 2000
	maxFingerprintLen = 256
	maxSummaryLen     = 4000
	maxPRs            = 50
	maxPRLen          = 500
)

// ValidTarget reports whether target is the default task route or the main route.
func ValidTarget(target string) bool { return target == "" || target == TargetMain }

// Check validates the target and the wire bounds shared by both routes.
func Check(f assistantwire.DeploymentFailure) error {
	if !ValidTarget(f.Target) {
		return errors.New("invalid deployment failure target")
	}
	return Validate(f)
}

// Validate enforces the wire bounds shared by the task and main routes.
func Validate(f assistantwire.DeploymentFailure) error {
	if f.Batch == "" || f.Stage == "" || f.Log == "" || f.Fingerprint == "" || f.Summary == "" ||
		len(f.Batch) > maxBatchLen || len(f.Stage) > maxStageLen || len(f.Log) > maxLogLen ||
		len(f.Fingerprint) > maxFingerprintLen || len(f.Summary) > maxSummaryLen || len(f.PRs) > maxPRs {
		return errors.New("invalid deployment failure report")
	}
	for _, pr := range f.PRs {
		if len(pr) > maxPRLen {
			return errors.New("deployment PR reference is too long")
		}
	}
	return nil
}

// ResolveMain applies the machine gate: the recipient is always the
// server-configured main conversation, and only the machine that routes it
// may address it. sameMachine is supplied by the root Service.
func ResolveMain(main, routeMachine, machine string, sameMachine func(a, b string) bool) (string, bool) {
	if main == "" || sameMachine == nil || !sameMachine(machine, routeMachine) {
		return "", false
	}
	return main, true
}

// window is how long an admitted failure holds back another wake for it.
const window = 24 * time.Hour

// Key identifies one failure: what fingerprint names on route, reported by
// machine. Equal fingerprints on the task and main routes never collide.
func Key(machine, route, fingerprint string) string {
	identity, _ := json.Marshal([]string{machine, route, fingerprint})
	sum := sha256.Sum256(identity)
	return hex.EncodeToString(sum[:])
}

// Admit decides whether the failure key wakes anyone at now, given when each
// failure in seen was last admitted. An admitted one gets the table to save,
// without the entries past the window, and a delivery ID of its own, so the
// same failure is delivered again once the window has passed. seen is never
// changed.
func Admit(seen map[string]time.Time, key string, now time.Time) (next map[string]time.Time, deliveryID string, admitted bool) {
	if at, ok := seen[key]; ok && now.Sub(at) < window {
		return nil, "", false
	}
	next = map[string]time.Time{key: now}
	for id, at := range seen {
		if id != key && now.Sub(at) < window {
			next[id] = at
		}
	}
	return next, "deployment-" + key + "-" + now.Format("20060102T150405.000000000"), true
}
