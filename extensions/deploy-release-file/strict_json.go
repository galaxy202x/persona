package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// maxLedgerBytes bounds the release ledger JSON file read to prevent OOM.
	maxLedgerBytes = 4 << 20
	// maxRPCParamsBytes bounds a single deploy.check RPC params payload.
	maxRPCParamsBytes = 64 << 10
	// maxConfigBytes bounds the initialize config payload.
	maxConfigBytes = 64 << 10
	// maxJSONDepth bounds nested container validation to prevent stack/CPU exhaustion.
	maxJSONDepth = 64
)

var (
	errMalformedJSON = errors.New("malformed json")
	errNullValue     = errors.New("unexpected null value")
	errPayloadTooBig = errors.New("payload exceeds size limit")
)

var knownDeployCheckParamFields = map[string]struct{}{
	"contribution": {},
	"environment":  {},
	"repository":   {},
	"commit":       {},
	"pr_url":       {},
}

var knownConfigFields = map[string]struct{}{
	"ledger_path": {},
}

var knownLedgerFields = map[string]struct{}{
	"releases": {},
}

var knownReleaseEntryFields = map[string]struct{}{
	"environment":      {},
	"repository":       {},
	"running_commit":   {},
	"running_version":  {},
	"included_commits": {},
	"target_url":       {},
}

func decodeDeployCheckParams(ctx context.Context, raw json.RawMessage) (wire.DeployCheckParams, bool, error) {
	var params wire.DeployCheckParams
	if err := checkContext(ctx); err != nil {
		return params, false, err
	}
	if len(raw) > maxRPCParamsBytes {
		return params, false, errPayloadTooBig
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return params, false, errMalformedJSON
	}
	// DeployCheckParams declares additionalProperties: false in deployment.schema.json.
	fields, err := decodeStrictObject(ctx, raw, knownDeployCheckParamFields, false, "", 1)
	if err != nil {
		return params, false, err
	}
	rawContrib, hasContrib := fields["contribution"]
	if !hasContrib {
		return params, false, nil
	}
	contrib, err := decodeNonNullString(rawContrib)
	if err != nil {
		return params, false, err
	}
	params.Contribution = wire.DeploymentVerifierContributionID(contrib)
	if contrib != contributionID {
		return params, true, nil
	}
	rawEnv, hasEnv := fields["environment"]
	rawRepo, hasRepo := fields["repository"]
	rawCommit, hasCommit := fields["commit"]
	if !hasEnv || !hasRepo || !hasCommit {
		return params, true, errMalformedJSON
	}
	env, err := decodeNonNullString(rawEnv)
	if err != nil {
		return params, true, err
	}
	repo, err := decodeNonNullString(rawRepo)
	if err != nil {
		return params, true, err
	}
	commit, err := decodeNonNullString(rawCommit)
	if err != nil {
		return params, true, err
	}
	params.Environment = env
	params.Repository = repo
	params.Commit = commit
	if rawPRURL, ok := fields["pr_url"]; ok {
		prURL, err := decodeNonNullString(rawPRURL)
		if err != nil {
			return params, true, err
		}
		params.PrURL = prURL
	}
	return params, true, nil
}

func decodeConfig(ctx context.Context, raw json.RawMessage) (ledgerPath string, hasPath bool, err error) {
	if err := checkContext(ctx); err != nil {
		return "", false, err
	}
	if len(raw) > maxConfigBytes {
		return "", false, errPayloadTooBig
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", false, nil
	}
	fields, err := decodeStrictObject(ctx, raw, knownConfigFields, true, "", 1)
	if err != nil {
		return "", false, err
	}
	rawPath, ok := fields["ledger_path"]
	if !ok {
		return "", false, nil
	}
	path, err := decodeNonNullString(rawPath)
	if err != nil {
		return "", false, err
	}
	return path, true, nil
}

func decodeLedger(ctx context.Context, raw []byte) (ledgerDoc, error) {
	var doc ledgerDoc
	if err := checkContext(ctx); err != nil {
		return doc, err
	}
	fields, err := decodeStrictObject(ctx, raw, knownLedgerFields, true, "releases", 1)
	if err != nil {
		return doc, err
	}
	rawReleases, ok := fields["releases"]
	if !ok {
		return doc, errMalformedJSON
	}
	releases, err := decodeReleaseEntries(ctx, rawReleases, 2)
	if err != nil {
		return doc, err
	}
	doc.Releases = releases
	return doc, nil
}

func decodeReleaseEntries(ctx context.Context, raw json.RawMessage, depth int) ([]releaseEntry, error) {
	if depth > maxJSONDepth {
		return nil, errMalformedJSON
	}
	dec := newStrictDecoder(raw)
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('[') {
		return nil, errMalformedJSON
	}
	entries := []releaseEntry{}
	for dec.More() {
		if err := checkContext(ctx); err != nil {
			return nil, err
		}
		var itemRaw json.RawMessage
		if err := dec.Decode(&itemRaw); err != nil {
			return nil, errMalformedJSON
		}
		entry, err := decodeReleaseEntry(ctx, itemRaw, depth+1)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim(']') {
		return nil, errMalformedJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errMalformedJSON
	}
	return entries, nil
}

func decodeReleaseEntry(ctx context.Context, raw json.RawMessage, depth int) (releaseEntry, error) {
	var entry releaseEntry
	fields, err := decodeStrictObject(ctx, raw, knownReleaseEntryFields, true, "included_commits", depth)
	if err != nil {
		return entry, err
	}
	if v, ok := fields["environment"]; ok {
		s, err := decodeNonNullString(v)
		if err != nil {
			return entry, err
		}
		entry.Environment = s
	}
	if v, ok := fields["repository"]; ok {
		s, err := decodeNonNullString(v)
		if err != nil {
			return entry, err
		}
		entry.Repository = s
	}
	if v, ok := fields["running_commit"]; ok {
		s, err := decodeNonNullString(v)
		if err != nil {
			return entry, err
		}
		entry.RunningCommit = s
	}
	if v, ok := fields["running_version"]; ok {
		s, err := decodeNonNullString(v)
		if err != nil {
			return entry, err
		}
		entry.RunningVersion = s
	}
	if v, ok := fields["target_url"]; ok {
		s, err := decodeNonNullString(v)
		if err != nil {
			return entry, err
		}
		entry.TargetURL = s
	}
	if v, ok := fields["included_commits"]; ok {
		commits, err := decodeNonNullStringSlice(ctx, v, depth+1)
		if err != nil {
			return entry, err
		}
		entry.IncludedCommits = commits
	}
	return entry, nil
}

// decodeStrictObject parses a single JSON object with no trailing data. It
// rejects invalid UTF-8, duplicate keys at any depth, case/Unicode-folded
// collisions against knownFields, excessive nesting depth, and (when
// allowUnknown is false) any unknown top-level field.
func decodeStrictObject(ctx context.Context, data []byte, knownFields map[string]struct{}, allowUnknown bool, deferKey string, depth int) (map[string]json.RawMessage, error) {
	if depth > maxJSONDepth {
		return nil, errMalformedJSON
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, errMalformedJSON
	}
	dec := newStrictDecoder(data)
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errMalformedJSON
	}
	seen := make(map[string]struct{})
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		if err := checkContext(ctx); err != nil {
			return nil, err
		}
		ktok, err := dec.Token()
		if err != nil {
			return nil, errMalformedJSON
		}
		key, ok := ktok.(string)
		if !ok {
			return nil, errMalformedJSON
		}
		if _, dup := seen[key]; dup {
			return nil, errMalformedJSON
		}
		seen[key] = struct{}{}

		if _, known := knownFields[key]; known {
			var rawVal json.RawMessage
			if err := dec.Decode(&rawVal); err != nil {
				return nil, errMalformedJSON
			}
			if key != deferKey {
				if err := validateRawJSON(ctx, rawVal, depth+1); err != nil {
					return nil, err
				}
			}
			fields[key] = rawVal
			continue
		}
		if !allowUnknown || matchesAnyFold(key, knownFields) {
			return nil, errMalformedJSON
		}
		if err := walkJSONValue(ctx, dec, depth+1); err != nil {
			return nil, err
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return nil, errMalformedJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errMalformedJSON
	}
	return fields, nil
}

func newStrictDecoder(data []byte) *json.Decoder {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec
}

func matchesAnyFold(key string, known map[string]struct{}) bool {
	for k := range known {
		if strings.EqualFold(key, k) {
			return true
		}
	}
	return false
}

func validateRawJSON(ctx context.Context, raw json.RawMessage, depth int) error {
	dec := newStrictDecoder(raw)
	if err := walkJSONValue(ctx, dec, depth); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errMalformedJSON
	}
	return nil
}

func walkJSONValue(ctx context.Context, dec *json.Decoder, depth int) error {
	if depth > maxJSONDepth {
		return errMalformedJSON
	}
	if err := checkContext(ctx); err != nil {
		return err
	}
	tok, err := dec.Token()
	if err != nil {
		return errMalformedJSON
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			if err := checkContext(ctx); err != nil {
				return err
			}
			ktok, err := dec.Token()
			if err != nil {
				return errMalformedJSON
			}
			key, ok := ktok.(string)
			if !ok {
				return errMalformedJSON
			}
			if _, dup := seen[key]; dup {
				return errMalformedJSON
			}
			seen[key] = struct{}{}
			if err := walkJSONValue(ctx, dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return errMalformedJSON
		}
	case '[':
		for dec.More() {
			if err := walkJSONValue(ctx, dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return errMalformedJSON
		}
	default:
		return errMalformedJSON
	}
	return nil
}

func decodeNonNullString(raw json.RawMessage) (string, error) {
	dec := newStrictDecoder(raw)
	tok, err := dec.Token()
	if err != nil {
		return "", errMalformedJSON
	}
	if tok == nil {
		return "", errNullValue
	}
	s, ok := tok.(string)
	if !ok {
		return "", errMalformedJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", errMalformedJSON
	}
	return s, nil
}

func decodeNonNullStringSlice(ctx context.Context, raw json.RawMessage, depth int) ([]string, error) {
	if depth > maxJSONDepth {
		return nil, errMalformedJSON
	}
	dec := newStrictDecoder(raw)
	tok, err := dec.Token()
	if err != nil {
		return nil, errMalformedJSON
	}
	if tok == nil {
		return nil, errNullValue
	}
	if tok != json.Delim('[') {
		return nil, errMalformedJSON
	}
	out := []string{}
	for dec.More() {
		if err := checkContext(ctx); err != nil {
			return nil, err
		}
		etok, err := dec.Token()
		if err != nil {
			return nil, errMalformedJSON
		}
		if etok == nil {
			return nil, errNullValue
		}
		s, ok := etok.(string)
		if !ok {
			return nil, errMalformedJSON
		}
		out = append(out, s)
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim(']') {
		return nil, errMalformedJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errMalformedJSON
	}
	return out, nil
}
