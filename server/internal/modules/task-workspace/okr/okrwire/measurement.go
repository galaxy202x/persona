package okrwire

import "time"

// Measurement definition bounds match the owned-schedule script and interval
// limits without importing internal/proto into the pure contract package.
const (
	MeasurementMinCadence        = 5 * time.Minute
	MeasurementMaxCadence        = 7 * 24 * time.Hour
	MeasurementScriptMaxBytes    = 64 << 10
	MeasurementManifestMaxBytes  = 32 << 10
	MeasurementReadScopeMaxCount = 32
	MeasurementReadScopeMaxBytes = 512
	MeasurementMaxArgs           = 32
	MeasurementArgMaxBytes       = 4096
	MeasurementArgsTotalMaxBytes = 16 << 10
	MeasurementDirMaxBytes       = 4096
	MeasurementMachineMaxBytes   = 256
	MeasurementTimeoutMaxSeconds = 120
)

// MeasurementMachineID identifies the optional pinned node for scheduled script execution. It is the module
// contract's own name for the machine identity because the task-workspace module reaches Persona only through
// internal/modapi and cannot import internal/wireids directly.
type MeasurementMachineID string

// MeasurementScript describes the POSIX shell collector program drafted by the
// direction lead and pinned on owner approval.
type MeasurementScript struct {
	MachineID      MeasurementMachineID `json:"machine_id,omitempty"`
	Interpreter    string               `json:"interpreter"`
	Source         string               `json:"source"`
	Args           []string             `json:"args,omitempty"`
	Directory      string               `json:"directory"`
	TimeoutSeconds int                  `json:"timeout_seconds"`
}

// MeasurementDefinition is the single versioned measurement definition for a
// direction's OKR cycle: collector script, declared read scope, fact columns,
// deterministic reductions, and update cadence (reusing ExpectedCadence).
//
// DeclaredReadScope lists the files, directories or inputs the script declares
// it will read. It is a human-reviewable declaration shown on the owner
// approval card and pinned into the approval digest, not a sandbox boundary.
type MeasurementDefinition struct {
	Version           string            `json:"version"`
	ExpectedCadence   time.Duration     `json:"expected_cadence"`
	DeclaredReadScope []string          `json:"declared_read_scope"`
	Script            MeasurementScript `json:"script"`
	FactSpec          FactSpec          `json:"fact_spec"`
}

// MeasurementManifest is the non-script portion of a MeasurementDefinition
// rendered into the owner approval card's Manifest text and parsed back from
// the scheduler's approved Manifest as the single authoritative fact contract.
type MeasurementManifest struct {
	Version           string        `json:"version"`
	ExpectedCadence   time.Duration `json:"expected_cadence"`
	DeclaredReadScope []string      `json:"declared_read_scope"`
	FactSpec          FactSpec      `json:"fact_spec"`
}
