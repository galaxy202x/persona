package placement

import (
	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/loadadmit"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ResolveWorkload normalizes raw through admissionline.NormalizePlatformConstraints
// and defaults an omitted or invalid workload to loadadmit.WorkloadStandard.
func ResolveWorkload(raw string) string {
	_, norm, _, err := admissionline.NormalizePlatformConstraints("", raw, nil, 0, 0)
	if err != nil || norm == "" {
		return loadadmit.WorkloadStandard
	}
	return norm
}

// ResolveWorkloadArg normalizes the first optional variadic workload argument,
// defaulting to loadadmit.WorkloadStandard when omitted or empty.
func ResolveWorkloadArg(workload ...string) string {
	if len(workload) == 0 {
		return loadadmit.WorkloadStandard
	}
	return ResolveWorkload(workload[0])
}

// TaskWorkload returns the normalized effective workload declared on c,
// defaulting to loadadmit.WorkloadStandard when c is nil or Workload is omitted.
func TaskWorkload(c *assistantwire.PlacementConstraints) string {
	if c == nil {
		return loadadmit.WorkloadStandard
	}
	return ResolveWorkload(c.Workload)
}
