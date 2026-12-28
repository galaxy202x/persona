package kbwire

import (
	"encoding/json"
	"errors"
	"time"
	"unicode"
	"unicode/utf8"
)

// ProjectSource identifies a source shared by project views. Delivery is the
// source's own state. Environment verification requires separate evidence.
type ProjectSource struct {
	ID                      string     `json:"id"`
	URL                     string     `json:"url,omitempty"`
	Refs                    []string   `json:"refs,omitempty"`
	DeliveryState           string     `json:"delivery_state,omitempty"`
	DeliveryAt              *time.Time `json:"delivery_at,omitempty"`
	EnvironmentVerification string     `json:"environment_verification,omitempty"`
}

// ProjectEvidenceRef identifies one input and the revision of it used in a rewrite.
type ProjectEvidenceRef struct {
	Ref      string `json:"ref"`
	Position string `json:"position"`
	SourceID string `json:"source_id,omitempty"`
}

// ProjectCutoff describes the exact evidence window supplied to the rewrite.
// Timeline offsets are byte positions in log.md, starting at zero and ending exclusively.
type ProjectCutoff struct {
	TimelineFrom      int64                `json:"timeline_from"`
	TimelineThrough   int64                `json:"timeline_through"`
	TimelineTruncated bool                 `json:"timeline_truncated,omitempty"`
	Sources           []ProjectEvidenceRef `json:"sources,omitempty"`
}

// ProjectFieldFreshness describes a conclusion independently of the project's update time.
type ProjectFieldFreshness struct {
	Writer                 string         `json:"writer,omitempty"`
	Source                 string         `json:"source,omitempty"`
	Cutoff                 *ProjectCutoff `json:"cutoff,omitempty"`
	LockReason             string         `json:"lock_reason,omitempty"`
	ReviewBy               string         `json:"review_by"`
	NeedsReview            bool           `json:"needs_review"`
	ReviewReason           string         `json:"review_reason,omitempty"`
	UncoveredEvidenceCount *int           `json:"uncovered_evidence_count,omitempty"`
}

// ProjectFreshness is the common projection for project list and detail reads.
type ProjectFreshness struct {
	NeedsReview  bool                             `json:"needs_review"`
	TimelineEnd  int64                            `json:"timeline_end"`
	TimelineHash string                           `json:"timeline_hash,omitempty"`
	Evidence     []ProjectEvidenceRef             `json:"evidence,omitempty"`
	Fields       map[string]ProjectFieldFreshness `json:"fields"`
}

var (
	// ErrInvalidWorkspaceID reports a workspace identifier that is empty,
	// untrimmed, or outside the provider's canonical identifier grammar.
	ErrInvalidWorkspaceID = errors.New("invalid workspace_id")
	// ErrInvalidProjectID reports a project identifier that is empty,
	// untrimmed, or not a canonical KB project slug.
	ErrInvalidProjectID = errors.New("invalid project_id")
)

// WorkspaceID names one workspace in the active provider. The zero value is
// invalid; construct canonical values via ParseWorkspaceID or JSON decoding.
type WorkspaceID struct {
	value string
}

// ParseWorkspaceID validates and wraps a canonical workspace identifier
// (ASCII alphanumeric followed by up to 95 ASCII alphanumeric, '_' or '-').
func ParseWorkspaceID(raw string) (WorkspaceID, error) {
	if !isValidWorkspaceID(raw) {
		return WorkspaceID{}, ErrInvalidWorkspaceID
	}
	return WorkspaceID{value: raw}, nil
}

// String returns the canonical workspace identifier, or "" for the zero value.
func (id WorkspaceID) String() string { return id.value }

// Valid reports whether id holds a canonical workspace identifier.
func (id WorkspaceID) Valid() bool { return isValidWorkspaceID(id.value) }

// MarshalJSON encodes a valid WorkspaceID as a JSON string.
func (id WorkspaceID) MarshalJSON() ([]byte, error) {
	if !id.Valid() {
		return nil, ErrInvalidWorkspaceID
	}
	return json.Marshal(id.value)
}

// UnmarshalJSON decodes and validates a canonical WorkspaceID from a JSON string.
func (id *WorkspaceID) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseWorkspaceID(raw)
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}

func isValidWorkspaceID(raw string) bool {
	if len(raw) == 0 || len(raw) > 96 {
		return false
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !alnum {
				return false
			}
			continue
		}
		if !alnum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// ProjectID is the canonical slug of a KB project. The zero value is invalid;
// construct canonical values via ParseProjectID or JSON decoding.
type ProjectID struct {
	value string
}

// ParseProjectID validates and wraps a canonical KB project identifier.
// Canonical KB project IDs are non-empty, valid UTF-8, at most 120 bytes,
// contain only Unicode letters/digits or "._@+-", and do not start or end
// with "." or "_" (matching kb.SafeID).
func ParseProjectID(raw string) (ProjectID, error) {
	if !isValidProjectID(raw) {
		return ProjectID{}, ErrInvalidProjectID
	}
	return ProjectID{value: raw}, nil
}

// String returns the canonical project identifier, or "" for the zero value.
func (id ProjectID) String() string { return id.value }

// Valid reports whether id holds a canonical project identifier.
func (id ProjectID) Valid() bool { return isValidProjectID(id.value) }

// MarshalJSON encodes a valid ProjectID as a JSON string.
func (id ProjectID) MarshalJSON() ([]byte, error) {
	if !id.Valid() {
		return nil, ErrInvalidProjectID
	}
	return json.Marshal(id.value)
}

// UnmarshalJSON decodes and validates a canonical ProjectID from a JSON string.
func (id *ProjectID) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseProjectID(raw)
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}

func isValidProjectID(raw string) bool {
	if len(raw) == 0 || len(raw) > 120 || !utf8.ValidString(raw) {
		return false
	}
	if raw[0] == '.' || raw[0] == '_' || raw[len(raw)-1] == '.' || raw[len(raw)-1] == '_' {
		return false
	}
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			continue
		}
		switch r {
		case '.', '_', '@', '+', '-':
		default:
			return false
		}
	}
	return true
}

// WorkspaceBinding identifies a single incarnation of a workspace's project link.
type WorkspaceBinding struct {
	WorkspaceID     WorkspaceID `json:"workspace_id"`
	ProjectID       ProjectID   `json:"project_id"`
	BindingRevision int         `json:"binding_revision"`
}

// Valid reports whether b holds canonical workspace and project identifiers
// and a positive binding revision.
func (b WorkspaceBinding) Valid() bool {
	return b.WorkspaceID.Valid() && b.ProjectID.Valid() && b.BindingRevision > 0
}

// UnmarshalJSON decodes a WorkspaceBinding and requires canonical workspace and
// project identifiers so omitted JSON fields cannot bypass validation.
func (b *WorkspaceBinding) UnmarshalJSON(data []byte) error {
	type rawWorkspaceBinding WorkspaceBinding
	var decoded rawWorkspaceBinding
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if !decoded.WorkspaceID.Valid() {
		return ErrInvalidWorkspaceID
	}
	if !decoded.ProjectID.Valid() {
		return ErrInvalidProjectID
	}
	*b = WorkspaceBinding(decoded)
	return nil
}

// WorkspacePublication is the experimental provider response. The publication
// stamp is captured at approval, independently of the live binding.
type WorkspacePublication struct {
	Binding    WorkspaceBinding    `json:"binding"`
	Published  WorkspaceBinding    `json:"published"`
	Authorized bool                `json:"authorized"`
	Brief      string              `json:"brief"`
	Decisions  []WorkspaceDecision `json:"decisions"`
	Artifacts  []WorkspaceArtifact `json:"artifacts"`
}

// WorkspaceDecision carries the current status of a selected decision.
type WorkspaceDecision struct {
	Text   string `json:"text"`
	Status string `json:"status"`
}

// WorkspaceArtifact carries only the visibility and summary of a selected item.
type WorkspaceArtifact struct {
	Summary string `json:"summary"`
	Public  bool   `json:"public"`
}

// ProjectDetail adds owner-only context to the HTTP response. Keep the
// extension protocol's shared Detail independent of these publications.
type ProjectDetail struct {
	*Detail
	WorkspaceContext []WorkspaceContext `json:"workspace_context,omitempty"`
}

// WorkspaceContext is the approved, read-only projection for a project reader.
type WorkspaceContext struct {
	WorkspaceBinding
	Brief     string   `json:"brief"`
	Decisions []string `json:"decisions,omitempty"`
	Artifacts []string `json:"artifacts,omitempty"`
}

// UnmarshalJSON decodes a WorkspaceContext with its flattened binding fields
// and requires canonical workspace and project identifiers.
func (c *WorkspaceContext) UnmarshalJSON(data []byte) error {
	var decoded struct {
		WorkspaceID     WorkspaceID `json:"workspace_id"`
		ProjectID       ProjectID   `json:"project_id"`
		BindingRevision int         `json:"binding_revision"`
		Brief           string      `json:"brief"`
		Decisions       []string    `json:"decisions,omitempty"`
		Artifacts       []string    `json:"artifacts,omitempty"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if !decoded.WorkspaceID.Valid() {
		return ErrInvalidWorkspaceID
	}
	if !decoded.ProjectID.Valid() {
		return ErrInvalidProjectID
	}
	*c = WorkspaceContext{
		WorkspaceBinding: WorkspaceBinding{
			WorkspaceID:     decoded.WorkspaceID,
			ProjectID:       decoded.ProjectID,
			BindingRevision: decoded.BindingRevision,
		},
		Brief:     decoded.Brief,
		Decisions: decoded.Decisions,
		Artifacts: decoded.Artifacts,
	}
	return nil
}
