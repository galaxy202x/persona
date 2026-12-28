package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
)

// A missing grant preserves the old host contract. An explicit null or
// empty grant must never fall back to include_assistant_only.
type audience string

func (a *audience) UnmarshalJSON(raw []byte) error {
	var grant string
	if json.Unmarshal(raw, &grant) != nil || grant == "" {
		return errDenied
	}
	*a = audience(grant)
	return nil
}

// The host reserves guest- spaces for guests. Keep the existing bank IDs.
func scopeSpace(grant, space string) (string, error) {
	switch grant {
	case "owner", "worker":
		if space == "" || space == "main" {
			return "main", nil
		}
	default:
		kind, id, ok := strings.Cut(grant, ":")
		if !ok || !validCoordinate(id) {
			return "", errDenied
		}
		switch kind {
		case "space":
			if spacePattern.MatchString(id) && id != "main" && !strings.HasPrefix(id, "guest-") && (space == "" || space == id) {
				return id, nil
			}
		case "guest":
			guest := "guest-" + id
			if spacePattern.MatchString(guest) && (space == "" || space == "main" || space == guest) {
				return guest, nil
			}
		}
	}
	return "", errDenied
}

// Decode the wire grant separately so legacy object scopes keep their exact
// retry fingerprints and the persisted ledger never accepts a string scope.
func (e *engine) retainRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		retainRequest
		Space string          `json:"space"`
		Scope json.RawMessage `json:"scope"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return nil, errDenied
	}
	p := in.retainRequest
	p.fromRPC = true
	if in.Space != "" {
		if p.SpaceID != "" && p.SpaceID != in.Space {
			return nil, errDenied
		}
		p.SpaceID = in.Space
	}
	if len(in.Scope) == 0 || in.Scope[0] == '{' {
		if p.SpaceID == "" {
			p.SpaceID = "main"
		}
	}
	cfg := e.currentConfig()
	if len(in.Scope) == 0 {
		if p.DatasetID != cfg.DatasetID {
			return nil, errDenied
		}
		p.Scope = scope{"global", "main"}
	} else if in.Scope[0] == '{' {
		if json.Unmarshal(in.Scope, &p.Scope) != nil || !spacePattern.MatchString(p.SpaceID) {
			return nil, errDenied
		}
	} else {
		var grant string
		if json.Unmarshal(in.Scope, &grant) != nil || p.DatasetID != cfg.DatasetID || (grant == "worker" && canonicalVisibility(p.Visibility) != "shared") {
			return nil, errDenied
		}
		space, err := scopeSpace(grant, p.SpaceID)
		if err != nil {
			return nil, err
		}
		p.SpaceID = space
		p.Scope = scope{Kind: "global", ID: "main"}
	}
	// The old host repeated the source slug in topic. Keep that fingerprint
	// for retries, but never collapse an independent topic from the new host.
	if len(in.Scope) != 0 && in.Space == "" && p.Project == "" && p.Visibility != canonicalVisibility(p.Visibility) {
		legacy := documentRecord{Scope: p.Scope, Source: p.Source, Visibility: p.Visibility}
		if p.Topic == legacy.knowledgeTopic() {
			p.Topic = ""
		}
		legacy.Topic = p.Topic
		p.legacyProject = legacy.projectID()
	}
	if sourceProject := projectSource(p.Source); sourceProject != "" {
		if !validCoordinate(sourceProject) || p.Project != "" && p.Project != sourceProject {
			return nil, errDenied
		}
		p.legacyProject = sourceProject
	}
	if p.Scope.Kind == "project" && (p.Project != "" && p.Project != p.Scope.ID || p.legacyProject != "" && p.legacyProject != p.Scope.ID) {
		return nil, errDenied
	}
	return e.retain(ctx, p)
}

// Preserve the exact JSON fingerprint of an old in-flight operation or
// applied revision. Fresh RPC writes use the two canonical visibility tags.
func (b *bank) normalizeRetain(p retainRequest, key, id string) retainRequest {
	d := b.state.Documents[id]
	if in := b.state.Intent; in != nil && in.Kind == "retain" && in.ID == key && in.DocumentID == id && in.Document != nil {
		d = *in.Document
	}
	fingerprint := digest(p)
	if fingerprint == d.Digest || fingerprint == b.state.Receipts[key].Fingerprint ||
		(b.state.Intent != nil && b.state.Intent.ID == key && b.state.Intent.Fingerprint == fingerprint) {
		return p
	}
	if d.Visibility != "" && d.Visibility != canonicalVisibility(d.Visibility) &&
		canonicalVisibility(p.Visibility) == canonicalVisibility(d.Visibility) && p.Project == d.projectID() &&
		(p.Topic == d.Topic || p.Topic == "" && d.Topic == p.Project || p.Topic == d.knowledgeTopic()) {
		legacy := p
		legacy.Project, legacy.Topic, legacy.Visibility = "", d.Topic, d.Visibility
		if digest(legacy) == d.Digest {
			return legacy
		}
	}
	if p.Project == "" && p.Scope.Kind == "project" {
		p.Project = p.Scope.ID
	}
	if p.Project == "" {
		p.Project = p.legacyProject
	}
	p.Visibility = canonicalVisibility(p.Visibility)
	return p
}

func projectTag(project string) string { return "persona-project:" + digest(project) }

func topicTag(topic string) string { return "persona-topic:" + digest(topic) }

// sharedOnly reports the worker/shared read grant, which can see
// shared_with_workers records but never assistant_only or owner_only ones.
func (a access) sharedOnly() bool {
	return len(a.Visibility) == 1 && canonicalVisibility(a.Visibility[0]) == "shared"
}

func (a access) allowsDocument(d documentRecord) bool {
	if !d.committed() || !a.permits(d.Scope, d.Visibility) {
		return false
	}
	if !a.separate && a.topic == "" && !a.allTopics && d.projectID() != "" && !slices.Contains(a.Scopes, scope{"project", d.projectID()}) {
		return false
	}
	if a.globalOnly && d.projectID() != "" {
		return false
	}
	if a.separate && a.sharedOnly() && len(d.Categories) > 0 {
		return false
	}
	return a.topicAllows(d)
}

// Independent project and topic constraints intersect. Only legacy calls
// overload topic with the project binding and admit topic-less shares.
func (a access) topicAllows(d documentRecord) bool {
	project := d.projectID()
	if len(a.projects) > 0 && !slices.Contains(a.projects, project) {
		if project != "" || !a.sharedOnly() || d.Scope != (scope{"global", "main"}) || canonicalVisibility(d.Visibility) != "shared" {
			return false
		}
	}
	if a.separate {
		return a.topic == "" || d.knowledgeTopic() == a.topic
	}
	if a.topic == "" || (project == "" || project == a.topic) && d.knowledgeTopic() == a.topic {
		return true
	}
	return a.sharedOnly() && d.globalSharedWithoutTopic()
}

// globalSharedWithoutTopic reports the authoritative global/main records that
// carry no project or direction coordinate and are explicitly shared with
// workers. Private global records and records derived from a project, topic,
// task or personal source do not qualify.
func (d documentRecord) globalSharedWithoutTopic() bool {
	return d.knowledgeTopic() == "" &&
		d.Scope.Kind == "global" && d.Scope.ID == "main" &&
		canonicalVisibility(d.Visibility) == "shared" && d.projectID() == ""
}

// 0.1.17 overloaded topic with the project slug. Never interpret a new
// topic-only record as a project or a legacy project as a global share.
func (d documentRecord) projectID() string {
	if d.Project != "" {
		return d.Project
	}
	if d.Scope.Kind == "project" {
		return d.Scope.ID
	}
	if validVisibility(d.Visibility) && d.Visibility == canonicalVisibility(d.Visibility) {
		return ""
	}
	if project := projectSource(d.Source); project != "" {
		return project
	}
	return d.Topic
}

func projectSource(source sourceRef) string {
	ref := portableSource(source.ID)
	for _, prefix := range []string{"project:", "entity:projects:", "entity:project:"} {
		if slug, ok := strings.CutPrefix(ref, prefix); ok {
			return slug
		}
	}
	return ""
}

func (d documentRecord) knowledgeTopic() string {
	if d.Topic != "" {
		return d.Topic
	}
	if validVisibility(d.Visibility) && d.Visibility == canonicalVisibility(d.Visibility) {
		return ""
	}
	if d.Scope.Kind == "project" || d.Scope.Kind == "direction" {
		return d.Scope.ID
	}
	ref := portableSource(d.Source.ID)
	for _, prefix := range []string{"project:", "topic:", "entity:projects:", "entity:topics:", "entity:project:", "entity:topic:"} {
		if slug, ok := strings.CutPrefix(ref, prefix); ok {
			return slug
		}
	}
	return ""
}
