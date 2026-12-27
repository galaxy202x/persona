// Antigravity quota wire parsing: the RetrieveUserQuotaSummary envelope, the `agy usage --json`
// answer (native and CLI spellings), the local GetUserStatus identity payload and the native HTTP
// port line. The process, HTTP transport, wrapper state and identity cache stay in the node root.

package quota

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// CLIStatus is the tri-state outcome of parsing an `agy usage --json` invocation, returned as a
// plain int so the wire package keeps no exported named-primitive record.
const (
	// CLIStatusFailed means the output carried no usable usage answer and the command was not
	// recognized as an unsupported-subcommand refusal.
	CLIStatusFailed = iota
	// CLIStatusRead means a usage answer was decoded (its windows may be empty).
	CLIStatusRead
	// CLIStatusUnsupported means the installed agy predates the `usage` subcommand.
	CLIStatusUnsupported
)

// unsupportedRE matches how an agy before 1.5.22 refuses the `usage` subcommand.
var unsupportedRE = lazyre.New(`(?i)unexpected argument|unknown (?:sub)?command|unrecognized (?:sub)?command|no such (?:sub)?command`)

// portRE extracts the native HTTP port from an agy native.log line.
var portRE = lazyre.New(`(?m)random port at (\d+) for HTTP(?:\r?\n|$)`)

// list is a JSON array that rejects an explicit null (the quota envelope must be an array).
type list[T any] []T

func (l *list[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("quota collection must be an array")
	}
	return json.Unmarshal(data, (*[]T)(l))
}

// bucket is one quota bucket as either the native or CLI source spells it.
type bucket struct {
	ID                string
	Window            any
	RemainingFraction *float64
	ResetTime         any
	ModelID           string
	Disabled          bool
}

// group is a named group of raw buckets; the top-level buckets are a group without a name.
type group struct {
	Name    string
	Buckets []json.RawMessage
}

// decodeNativeBucket decodes the RetrieveUserQuotaSummary bucket spelling (camelCase).
func decodeNativeBucket(raw json.RawMessage) (bucket, bool) {
	var b struct {
		ID                string   `json:"bucketId"`
		Window            any      `json:"window"`
		RemainingFraction *float64 `json:"remainingFraction"`
		ResetTime         any      `json:"resetTime"`
		ModelID           string   `json:"modelId"`
		Disabled          bool     `json:"disabled"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return bucket{}, false
	}
	return bucket(b), true
}

func firstNonBlank(primary, fallback string) string {
	if strings.TrimSpace(primary) != "" {
		return primary
	}
	return fallback
}

func firstResetTime(primary, fallback any) any {
	if s, ok := primary.(string); ok {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	if s, ok := fallback.(string); ok {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return cmp.Or(primary, fallback)
}

// decodeCLIBucket decodes the `agy usage --json` bucket spelling (snake_case with camelCase fallbacks).
func decodeCLIBucket(raw json.RawMessage) (bucket, bool) {
	var b struct {
		ID                string   `json:"id"`
		BucketID          string   `json:"bucketId"`
		Window            any      `json:"window"`
		RemainingFraction *float64 `json:"remaining_fraction"`
		RemainingCamel    *float64 `json:"remainingFraction"`
		ResetTime         any      `json:"reset_time"`
		ResetCamel        any      `json:"resetTime"`
		ModelID           string   `json:"model_id"`
		ModelCamel        string   `json:"modelId"`
		Disabled          bool     `json:"disabled"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return bucket{}, false
	}
	return bucket{
		ID:                firstNonBlank(b.ID, b.BucketID),
		Window:            b.Window,
		RemainingFraction: cmp.Or(b.RemainingFraction, b.RemainingCamel),
		ResetTime:         firstResetTime(b.ResetTime, b.ResetCamel),
		ModelID:           firstNonBlank(b.ModelID, b.ModelCamel),
		Disabled:          b.Disabled,
	}, true
}

// windows turns buckets into usage windows. An earlier group (the top-level buckets first) wins if a
// later one repeats the same model and window length. An unset or epoch-zero reset is an open window,
// while an elapsed reset drops it. A bucket without a remaining fraction, a disabled one, or one
// with no readable length is skipped.
func windows(groups []group, decode func(json.RawMessage) (bucket, bool), now time.Time) []proto.UsageWindow {
	type windowKey struct {
		minutes int
		model   string
	}
	seen := map[windowKey]bool{}
	var windows []proto.UsageWindow
	for _, group := range groups {
		for _, raw := range group.Buckets {
			bucket, ok := decode(raw)
			if !ok || bucket.RemainingFraction == nil || bucket.Disabled {
				continue
			}
			window, _ := bucket.Window.(string)
			mins := minutes(window, bucket.ID)
			model := cleanText(cmp.Or(bucket.ModelID, group.Name), 256)
			key := windowKey{mins, model}
			if mins == 0 || seen[key] {
				continue
			}
			var resetsAt *time.Time
			if value, ok := bucket.ResetTime.(string); ok {
				if reset, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value)); err == nil && reset.After(time.Unix(0, 0)) {
					if !reset.After(now) {
						continue
					}
					utc := reset.UTC()
					resetsAt = &utc
				}
			}
			seen[key] = true
			windows = append(windows, proto.UsageWindow{
				Label: proto.WindowLabel(mins), WindowMinutes: mins,
				UsedPercent: clampPercent((1 - *bucket.RemainingFraction) * 100), ResetsAt: resetsAt, Model: model,
			})
		}
	}
	return liveWindows(windows, now)
}

// ParseQuotaWindows reads the quota envelope from RetrieveUserQuotaSummary.
func ParseQuotaWindows(payload []byte, now time.Time) []proto.UsageWindow {
	var quota struct {
		Response *struct {
			Buckets list[json.RawMessage] `json:"buckets"`
			Groups  list[struct {
				DisplayName string                `json:"displayName"`
				Buckets     list[json.RawMessage] `json:"buckets"`
			}] `json:"groups"`
		} `json:"response"`
	}
	if json.Unmarshal(payload, &quota) != nil || quota.Response == nil {
		return nil
	}
	groups := []group{{Buckets: []json.RawMessage(quota.Response.Buckets)}}
	for _, g := range quota.Response.Groups {
		groups = append(groups, group{Name: g.DisplayName, Buckets: []json.RawMessage(g.Buckets)})
	}
	return windows(groups, decodeNativeBucket, now)
}

// ParseCLIUsage reads `agy usage --json`. Top-level data.buckets are read too. Shell startup output
// before the JSON line is skipped. An agy before 1.5.22 exits non-zero with `unexpected argument
// "usage"`; any failed exit without a usage answer counts as that.
func ParseCLIUsage(stdout, stderr []byte, exited bool, now time.Time) ([]proto.UsageWindow, int) {
	type cliGroup struct {
		Name        string                `json:"name"`
		DisplayName string                `json:"displayName"`
		Buckets     list[json.RawMessage] `json:"buckets"`
	}
	type cliUsageEnv struct {
		Status  string `json:"status"`
		Command *struct {
			Name string `json:"name"`
			Data *struct {
				Buckets list[json.RawMessage] `json:"buckets"`
				Groups  list[cliGroup]        `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	var env cliUsageEnv
	decoded := false
	for line := range candidates(stdout) {
		var cand cliUsageEnv
		if json.Unmarshal(line, &cand) == nil && cand.Command != nil && cand.Command.Name == "usage" {
			env = cand
			decoded = true
			break
		}
	}
	if !decoded {
		if !exited || unsupportedRE.Match(stdout) || unsupportedRE.Match(stderr) {
			return nil, CLIStatusUnsupported
		}
		return nil, CLIStatusFailed
	}
	if !exited || env.Command.Data == nil || env.Status != "" && !strings.EqualFold(env.Status, "SUCCESS") {
		return nil, CLIStatusFailed
	}
	groups := []group{{Buckets: []json.RawMessage(env.Command.Data.Buckets)}}
	for _, g := range env.Command.Data.Groups {
		groups = append(groups, group{Name: firstNonBlank(g.Name, g.DisplayName), Buckets: []json.RawMessage(g.Buckets)})
	}
	return windows(groups, decodeCLIBucket, now), CLIStatusRead
}

// userStatus is the cleaned identity facts decoded from GetUserStatus. Email is cleaned but not
// length-truncated because it feeds the opaque account key; Name/Plan are display-bounded.
type userStatus struct {
	Email string
	Name  string
	Plan  string
}

// ParseUserStatusJSON decodes the local GetUserStatus payload into cleaned identity facts.
func ParseUserStatusJSON(payload []byte) (userStatus, bool) {
	var env struct {
		UserStatus *struct {
			Email      string `json:"email"`
			Name       string `json:"name"`
			PlanStatus struct {
				PlanInfo struct {
					PlanName string `json:"planName"`
				} `json:"planInfo"`
			} `json:"planStatus"`
			UserTier struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"userTier"`
		} `json:"userStatus"`
		PlanInfo struct {
			PlanName string `json:"planName"`
		} `json:"planInfo"`
	}
	if json.Unmarshal(payload, &env) != nil || env.UserStatus == nil {
		return userStatus{}, false
	}
	us := env.UserStatus
	email := cleanText(us.Email, 0)
	name := cleanText(us.Email, 128)
	if name == "" {
		name = cleanText(us.Name, 128)
	}
	plan := cleanText(us.UserTier.Name, 128)
	if plan == "" {
		plan = cleanText(us.PlanStatus.PlanInfo.PlanName, 128)
	}
	if plan == "" {
		plan = cleanText(env.PlanInfo.PlanName, 128)
	}
	if plan == "" {
		plan = cleanText(us.UserTier.ID, 128)
	}
	if name == "" && email == "" {
		return userStatus{}, false
	}
	return userStatus{Email: email, Name: name, Plan: plan}, true
}

// httpPort extracts the latest valid native HTTP port from an agy native.log blob, returning 0 when absent or invalid.
func httpPort(log []byte) int {
	matches := portRE.FindAllSubmatch(log, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		port, err := strconv.Atoi(string(matches[i][1]))
		if err == nil && port > 0 && port <= 65535 {
			return port
		}
	}
	return 0
}

// clampPercent maps a parsed percentage onto [0,100]; NaN and negative values become zero.
func clampPercent(p float64) float64 {
	if p != p || p < 0 {
		return 0
	}
	if p > 100 {
		return 100
	}
	return p
}

// liveWindows drops already-reset windows and orders the rest shortest-first (stable).
func liveWindows(in []proto.UsageWindow, now time.Time) []proto.UsageWindow {
	var out []proto.UsageWindow
	for _, w := range in {
		if w.ResetsAt != nil && !w.ResetsAt.After(now) {
			continue
		}
		out = append(out, w)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].WindowMinutes < out[j].WindowMinutes })
	return out
}

// cleanText collapses control/whitespace runs to single spaces and truncates on a UTF-8 boundary to
// maxBytes (0 means no byte cap).
func cleanText(s string, maxBytes int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if r <= 0x1f || r == 0x7f || r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if maxBytes <= 0 || len(cleaned) <= maxBytes {
		return cleaned
	}
	n := 0
	for i := range cleaned {
		_, w := utf8.DecodeRuneInString(cleaned[i:])
		if i+w > maxBytes {
			break
		}
		n = i + w
	}
	return strings.TrimSpace(cleaned[:n])
}
