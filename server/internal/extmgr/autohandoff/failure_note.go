package autohandoff

type failureNoteFacts struct {
	// InstalledVersion is the record's current version.
	InstalledVersion string
	// Running says the extension's process is in the running state.
	Running bool
	// HasProgram says the manager holds a process for the extension.
	HasProgram bool
	// ProgramOnDemand says a process-less extension is started on demand (on-call activation) or declares no
	// program at all, so the hub does not expect a resident process.
	ProgramOnDemand bool
	// StartError is the current start or program error ("" when none).
	StartError string
}

// FailureNoteFacts are the runtime facts the manager has about the installed version.
type FailureNoteFacts = failureNoteFacts

// FailureNoteCleared reports whether a failed-upgrade note for noteTo is stale. The note is dropped when the
// installed version is no longer the failed one (the owner moved to another build), or when that very version is
// healthy: its program is running, or it has no program, is started on demand and reports no error. An error, a
// program still starting, or an on-demand program that is merely stopped while its start is unverified keeps the
// note until a later check observes health.
func FailureNoteCleared(noteTo string, f FailureNoteFacts) bool {
	if f.InstalledVersion != noteTo {
		return true
	}
	if f.StartError != "" {
		return false
	}
	if f.Running {
		return true
	}
	return !f.HasProgram && f.ProgramOnDemand
}
