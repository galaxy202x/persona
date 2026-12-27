// Package manifests holds the cross-extension platform contract gate.
//
// manifests_test.go checks one extension's manifest against the SDK schema. This file checks invariants that only the
// whole extensions/ tree can satisfy: ids and directories, source-only "replaces" claims, icon asset containment,
// global contribution namespaces and the local Go module replace contract. Every check is a pure function of the
// repository root so the same code guards nwverse/persona itself and runs on synthetic trees under t.TempDir().
package manifests

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// ecoFinding is one broken ecosystem invariant. Rule is a stable machine-readable id; Path is repository-relative
// when the violation belongs to one file; Detail explains what was found.
type ecoFinding struct {
	Rule   string `json:"rule"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail"`
}

func (f ecoFinding) String() string {
	if f.Path == "" {
		return f.Rule + ": " + f.Detail
	}
	return f.Rule + ": " + f.Path + ": " + f.Detail
}

// ecoManifest is the subset of persona-extension.json the ecosystem gate reads.
type ecoManifest struct {
	ID          string                     `json:"id"`
	Icon        string                     `json:"icon"`
	Replaces    string                     `json:"replaces"`
	Contributes map[string]json.RawMessage `json:"contributes"`
}

type ecoExtension struct {
	dir      string // absolute extensions/<id> directory
	name     string // directory name
	rel      string // repository-relative directory
	manifest ecoManifest
}

// ecoIDPattern is the schema's ID pattern (schema/extension/manifest.schema.json $defs/ID).
var ecoIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ecoWindowsDrivePattern matches a Windows drive-letter prefix, e.g. C:\ or D:/.
var ecoWindowsDrivePattern = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

// ecoGlobalPoints are the contributes keys whose item id is an exclusive namespace the hub enforces across installed
// extensions (server/internal/extension/points.go plus the per-point init() registrations, and the matching keys in
// schema/extension/manifest.schema.json $defs/Contributes.properties).
//
// Two schema points are handled outside this table:
//   - "ui": the hub skips cross-extension id checks for UI routes because every route already names its owning
//     extension; the catalog ships repeated ids such as "home" and "status".
//   - "prompts": only the additive "instructions" kind is allowed to share an id across extensions (the hub merges
//     each extension's instructions into the assistant context). Every other prompt kind (quick, project_context,
//     inbox_context) is a global namespace and is checked in ecoCheckPromptIDs.
//
// Secret reference schemes, repository provider hosts and deployment verifier scopes are claimed by value rather than
// item id and are checked separately.
var ecoGlobalPoints = []string{
	"agent_filters",
	"agent_sources",
	"api",
	"assistant",
	"auth_relay",
	"browser",
	"channel",
	"cloud_hosts",
	"code_intelligence",
	"computer",
	"connectors",
	"deployment_verifiers",
	"disk_offload",
	"error_reports",
	"events",
	"inbox_scopes",
	"iphone",
	"lark_token_providers",
	"looks",
	"mcp_servers",
	"mcp_tools",
	"meeting_audio",
	"memory_sources",
	"messaging",
	"model_channels",
	"notification_categories",
	"outbound",
	"prompt_sections",
	"providers",
	"quota",
	"repository_providers",
	"routine_facts",
	"schedules",
	"secret_providers",
	"shortcuts",
	"skills",
	"speech",
	"terminal_sessions",
	"text_lookup",
	"themes",
	"track_kinds",
	"transcription",
	"triage_templates",
	"tunnels",
	"usage",
	"voice",
	"web_shells",
	"web_surfaces",
}

// ecoCheckEcosystem runs every cross-extension invariant against the repository at root. It reads only files
// under root and never mutates the tree.
func ecoCheckEcosystem(root string) []ecoFinding {
	root = filepath.Clean(root)
	var findings []ecoFinding

	knownPoints, schemaErr := ecoSchemaPoints(root)
	if schemaErr != nil {
		findings = append(findings, ecoFinding{Rule: "schema_unreadable", Path: filepath.ToSlash(filepath.Join("schema", "extension", "manifest.schema.json")), Detail: schemaErr.Error()})
	} else {
		for _, point := range ecoGlobalPoints {
			if !knownPoints[point] {
				findings = append(findings, ecoFinding{
					Rule:   "contribution_point_unknown",
					Detail: "global point " + point + " is not declared in schema/extension/manifest.schema.json",
				})
			}
		}
	}

	exts, loadFindings := ecoLoadExtensions(root)
	findings = append(findings, loadFindings...)
	if len(exts) == 0 {
		findings = append(findings, ecoFinding{Rule: "no_extensions", Detail: "extensions/*/persona-extension.json not found"})
	} else {
		findings = append(findings, ecoCheckIDs(exts)...)
		findings = append(findings, ecoCheckReplaces(exts)...)
		findings = append(findings, ecoCheckIcons(root, exts)...)
		findings = append(findings, ecoCheckContributionIDs(exts)...)
		findings = append(findings, ecoCheckGlobalClaims(exts)...)
		findings = append(findings, ecoCheckDeploymentScopes(exts)...)
	}

	findings = append(findings, ecoCheckGoMods(root)...)

	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Rule != findings[j].Rule {
			return findings[i].Rule < findings[j].Rule
		}
		if findings[i].Path != findings[j].Path {
			return findings[i].Path < findings[j].Path
		}
		return findings[i].Detail < findings[j].Detail
	})
	return findings
}

// ecoSchemaPoints returns the explicit contributes property names from the copied manifest schema.
func ecoSchemaPoints(root string) (map[string]bool, error) {
	path := filepath.Join(root, "schema", "extension", "manifest.schema.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var schema struct {
		Defs map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, err
	}
	contributes, ok := schema.Defs["Contributes"]
	if !ok {
		return nil, fmt.Errorf("$defs.Contributes missing")
	}
	out := make(map[string]bool, len(contributes.Properties))
	for name := range contributes.Properties {
		out[name] = true
	}
	return out, nil
}

// ecoLoadExtensions discovers every extensions/<id>/persona-extension.json and parses it.
func ecoLoadExtensions(root string) ([]ecoExtension, []ecoFinding) {
	paths, err := filepath.Glob(filepath.Join(root, "extensions", "*", "persona-extension.json"))
	if err != nil {
		return nil, []ecoFinding{{Rule: "extensions_unreadable", Detail: err.Error()}}
	}
	sort.Strings(paths)
	var exts []ecoExtension
	var findings []ecoFinding
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			findings = append(findings, ecoFinding{Rule: "manifest_unreadable", Path: ecoRel(root, path), Detail: err.Error()})
			continue
		}
		var m ecoManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			findings = append(findings, ecoFinding{Rule: "manifest_invalid_json", Path: ecoRel(root, path), Detail: err.Error()})
			continue
		}
		dir := filepath.Dir(path)
		exts = append(exts, ecoExtension{
			dir:      dir,
			name:     filepath.Base(dir),
			rel:      ecoRel(root, dir),
			manifest: m,
		})
	}
	return exts, findings
}

// ecoCheckIDs enforces id == directory and globally unique ids (case-insensitive).
func ecoCheckIDs(exts []ecoExtension) []ecoFinding {
	var findings []ecoFinding
	firstExact := map[string]string{}
	firstFold := map[string]string{}
	for _, ext := range exts {
		id := ext.manifest.ID
		switch {
		case id == "":
			findings = append(findings, ecoFinding{Rule: "id_missing", Path: ext.rel, Detail: "manifest has no id"})
		case !ecoIDPattern.MatchString(id):
			findings = append(findings, ecoFinding{Rule: "id_invalid", Path: ext.rel, Detail: fmt.Sprintf("id %q does not match the schema ID pattern", id)})
		case id != ext.name:
			findings = append(findings, ecoFinding{Rule: "id_directory_mismatch", Path: ext.rel, Detail: fmt.Sprintf("id %q must equal the directory name %q", id, ext.name)})
		}
		if id == "" {
			continue
		}
		if owner, ok := firstExact[id]; ok {
			findings = append(findings, ecoFinding{Rule: "duplicate_id", Path: ext.rel, Detail: fmt.Sprintf("id %q already used by %s", id, owner)})
		} else {
			firstExact[id] = ext.name
		}
		fold := strings.ToLower(id)
		if owner, ok := firstFold[fold]; ok && !strings.EqualFold(owner, ext.name) {
			findings = append(findings, ecoFinding{Rule: "duplicate_id_casefold", Path: ext.rel, Detail: fmt.Sprintf("id %q collides case-insensitively with %s", id, owner)})
		} else {
			firstFold[fold] = ext.name
		}
	}
	return findings
}

// ecoCheckReplaces enforces that a source-only replaces declaration never points at itself or an active extension id.
func ecoCheckReplaces(exts []ecoExtension) []ecoFinding {
	var findings []ecoFinding
	active := map[string]string{}
	activeFold := map[string]string{}
	for _, ext := range exts {
		if ext.manifest.ID != "" {
			active[ext.manifest.ID] = ext.name
			activeFold[strings.ToLower(ext.manifest.ID)] = ext.name
		}
	}
	for _, ext := range exts {
		target := ext.manifest.Replaces
		if target == "" {
			continue
		}
		if strings.EqualFold(target, ext.manifest.ID) {
			findings = append(findings, ecoFinding{Rule: "replaces_self", Path: ext.rel, Detail: fmt.Sprintf("replaces names its own id %q", target)})
			continue
		}
		if owner, ok := active[target]; ok && owner != ext.name {
			findings = append(findings, ecoFinding{Rule: "replaces_active", Path: ext.rel, Detail: fmt.Sprintf("replaces %q, but that extension is still present at extensions/%s/", target, owner)})
			continue
		}
		if owner, ok := activeFold[strings.ToLower(target)]; ok && owner != ext.name {
			findings = append(findings, ecoFinding{Rule: "replaces_active", Path: ext.rel, Detail: fmt.Sprintf("replaces %q matches active extension %s case-insensitively", target, owner)})
		}
	}
	return findings
}

// ecoCheckIcons verifies every declared icon exists inside extensions/<id>/assets, is a regular non-empty file and
// that no path segment (including the extension directory) is a symlink, so a package can never read host files.
func ecoCheckIcons(root string, exts []ecoExtension) []ecoFinding {
	var findings []ecoFinding
	extensionsDir := filepath.Join(root, "extensions")
	for _, ext := range exts {
		icon := ext.manifest.Icon
		if icon == "" {
			continue // optional; the schema does not require it
		}
		relPath := filepath.ToSlash(filepath.Join(ext.rel, "persona-extension.json"))

		if strings.Contains(icon, "\\") || filepath.IsAbs(filepath.FromSlash(icon)) || ecoWindowsDrivePattern.MatchString(icon) {
			findings = append(findings, ecoFinding{Rule: "icon_path_absolute", Path: relPath, Detail: "icon must be a relative assets/ path, got " + icon})
			continue
		}
		segments := strings.Split(icon, "/")
		if len(segments) < 2 || segments[0] != "assets" {
			findings = append(findings, ecoFinding{Rule: "icon_path_outside_assets", Path: relPath, Detail: "icon must stay under assets/, got " + icon})
			continue
		}
		escapes := false
		for _, seg := range segments {
			if seg == "" || seg == "." || seg == ".." {
				escapes = true
			}
		}
		if escapes {
			findings = append(findings, ecoFinding{Rule: "icon_path_traversal", Path: relPath, Detail: "icon path has empty, . or .. segments: " + icon})
			continue
		}
		if !strings.HasSuffix(strings.ToLower(icon), ".png") && !strings.HasSuffix(strings.ToLower(icon), ".svg") {
			findings = append(findings, ecoFinding{Rule: "icon_path_extension", Path: relPath, Detail: "icon must be a .png or .svg path: " + icon})
			continue
		}

		// Lstat every segment from extensions/ down; Lstat (not Stat) never follows a symlink.
		current := extensionsDir
		var finalInfo os.FileInfo
		missing := false
		symlinkAt := ""
		for _, seg := range append([]string{ext.name}, segments...) {
			current = filepath.Join(current, seg)
			info, err := os.Lstat(current)
			if err != nil {
				findings = append(findings, ecoFinding{Rule: "icon_missing", Path: relPath, Detail: "icon asset is missing: " + ecoRel(root, current)})
				missing = true
				break
			}
			if info.Mode()&os.ModeSymlink != 0 {
				symlinkAt = ecoRel(root, current)
				break
			}
			finalInfo = info
		}
		if missing {
			continue
		}
		if symlinkAt != "" {
			findings = append(findings, ecoFinding{Rule: "icon_symlink", Path: relPath, Detail: "icon path contains a symlink segment " + symlinkAt + "; packages must not link outside themselves"})
			continue
		}

		// Explicit containment after Clean/Rel, independent of the segment walk above.
		iconAbs := filepath.Join(ext.dir, filepath.FromSlash(icon))
		rel, err := filepath.Rel(ext.dir, filepath.Clean(iconAbs))
		if err != nil || rel == ".." || strings.HasPrefix(filepath.ToSlash(rel), "../") || !strings.HasPrefix(filepath.ToSlash(rel), "assets/") {
			findings = append(findings, ecoFinding{Rule: "icon_escape", Path: relPath, Detail: "icon resolves outside assets/: " + icon})
			continue
		}
		if finalInfo == nil || !finalInfo.Mode().IsRegular() {
			findings = append(findings, ecoFinding{Rule: "icon_not_regular_file", Path: relPath, Detail: "icon must be a regular file: " + icon})
			continue
		}
		if finalInfo.Size() <= 0 {
			findings = append(findings, ecoFinding{Rule: "icon_empty", Path: relPath, Detail: "icon file is empty: " + icon})
		}
	}
	return findings
}

// ecoContributionItem extracts an item's string id without depending on the SDK structs. Kind is used to tell the
// additive prompts "instructions" kind apart from exclusive prompt kinds.
type ecoContributionItem struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// ecoAdditivePromptKind is the only prompts kind whose id may be shared across extensions: instruction files are
// appended together into the assistant context rather than naming one exclusive contribution.
const ecoAdditivePromptKind = "instructions"

// ecoCheckContributionIDs enforces unique item ids across extensions for every exclusive global point.
func ecoCheckContributionIDs(exts []ecoExtension) []ecoFinding {
	var findings []ecoFinding
	// point -> id -> first extension name
	owner := map[string]map[string]string{}
	for _, point := range ecoGlobalPoints {
		owner[point] = map[string]string{}
	}
	for _, ext := range exts {
		for _, point := range ecoGlobalPoints {
			raw, ok := ext.manifest.Contributes[point]
			if !ok || len(raw) == 0 || string(raw) == "null" {
				continue
			}
			var items []ecoContributionItem
			if err := json.Unmarshal(raw, &items); err != nil {
				findings = append(findings, ecoFinding{
					Rule:   "contribution_invalid",
					Path:   ext.rel,
					Detail: "contributes." + point + " must be a list of objects with an id: " + err.Error(),
				})
				continue
			}
			for _, item := range items {
				if item.ID == "" {
					continue // the SDK schema/hub validation reports a missing id
				}
				if first, seen := owner[point][item.ID]; seen && first != ext.name {
					findings = append(findings, ecoFinding{
						Rule:   "contribution_conflict",
						Path:   ext.rel,
						Detail: fmt.Sprintf("contributes.%s id %q is also declared by %s; that id is a global namespace", point, item.ID, first),
					})
				} else {
					owner[point][item.ID] = ext.name
				}
			}
		}
	}
	findings = append(findings, ecoCheckPromptIDs(exts)...)
	return findings
}

// ecoCheckPromptIDs enforces cross-extension uniqueness for every prompts kind except the additive "instructions"
// kind. Quick prompts and project/inbox contexts name one exclusive contribution, so a shared id is a silent clash.
func ecoCheckPromptIDs(exts []ecoExtension) []ecoFinding {
	var findings []ecoFinding
	firstOwner := map[string]string{} // prompt id -> extension
	for _, ext := range exts {
		raw, ok := ext.manifest.Contributes["prompts"]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var items []ecoContributionItem
		if err := json.Unmarshal(raw, &items); err != nil {
			findings = append(findings, ecoFinding{
				Rule:   "contribution_invalid",
				Path:   ext.rel,
				Detail: "contributes.prompts must be a list of objects with an id: " + err.Error(),
			})
			continue
		}
		for _, item := range items {
			if item.ID == "" || item.Kind == ecoAdditivePromptKind {
				continue
			}
			if first, seen := firstOwner[item.ID]; seen && first != ext.name {
				findings = append(findings, ecoFinding{
					Rule:   "contribution_conflict",
					Path:   ext.rel,
					Detail: fmt.Sprintf("contributes.prompts id %q (kind %q) is also declared by %s; only instructions may be shared", item.ID, item.Kind, first),
				})
			} else {
				firstOwner[item.ID] = ext.name
			}
		}
	}
	return findings
}

// ecoCheckGlobalClaims checks values that are claimed globally even though they live in arrays: secret reference
// schemes and repository provider hosts. The hub refuses the same claim by another installed extension.
func ecoCheckGlobalClaims(exts []ecoExtension) []ecoFinding {
	var findings []ecoFinding
	schemeOwner := map[string]string{}
	hostOwner := map[string]string{}
	for _, ext := range exts {
		for _, claim := range []struct {
			point string
			field string
			owner map[string]string
			rule  string
		}{
			{"secret_providers", "schemes", schemeOwner, "scheme_conflict"},
			{"repository_providers", "hosts", hostOwner, "repository_host_conflict"},
		} {
			raw, ok := ext.manifest.Contributes[claim.point]
			if !ok || len(raw) == 0 || string(raw) == "null" {
				continue
			}
			var items []map[string]json.RawMessage
			if err := json.Unmarshal(raw, &items); err != nil {
				findings = append(findings, ecoFinding{Rule: "contribution_invalid", Path: ext.rel, Detail: "contributes." + claim.point + " must be a list"})
				continue
			}
			for _, item := range items {
				var values []string
				if v, ok := item[claim.field]; ok {
					if err := json.Unmarshal(v, &values); err != nil {
						continue
					}
				}
				for _, value := range values {
					if value == "" {
						continue
					}
					// A "config:<field>" host is resolved at runtime from each extension's own configuration, so two
					// self-hosted providers may declare the same reference; only literal hosts are exclusive.
					if claim.point == "repository_providers" && strings.HasPrefix(value, ecoConfigHostPrefix) {
						continue
					}
					if first, seen := claim.owner[value]; seen && first != ext.name {
						findings = append(findings, ecoFinding{
							Rule:   claim.rule,
							Path:   ext.rel,
							Detail: fmt.Sprintf("%s %q is also claimed by %s", claim.point+"."+claim.field, value, first),
						})
					} else {
						claim.owner[value] = ext.name
					}
				}
			}
		}
	}
	return findings
}

// ecoDeploymentVerifierItem is the subset of deployment_verifiers a scope claim expands from.
type ecoDeploymentVerifierItem struct {
	ID           string   `json:"id"`
	Environments []string `json:"environments"`
	Hosts        []string `json:"hosts"`
	Repositories []string `json:"repositories"`
}

// ecoCheckDeploymentScopes enforces cross-extension uniqueness of every claimed (environment, host) and
// (environment, repository) scope, regardless of the deployment item id. This mirrors the hub's
// DeploymentVerifierScopes expansion ("<env>:host:<host>" / "<env>:repo:<repo>") in claimClashes.
func ecoCheckDeploymentScopes(exts []ecoExtension) []ecoFinding {
	var findings []ecoFinding
	scopeOwner := map[string]string{}
	for _, ext := range exts {
		raw, ok := ext.manifest.Contributes["deployment_verifiers"]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var items []ecoDeploymentVerifierItem
		if err := json.Unmarshal(raw, &items); err != nil {
			findings = append(findings, ecoFinding{Rule: "contribution_invalid", Path: ext.rel, Detail: "contributes.deployment_verifiers must be a list of objects: " + err.Error()})
			continue
		}
		for _, item := range items {
			for _, env := range item.Environments {
				for _, host := range item.Hosts {
					scope := env + ":host:" + host
					if first, seen := scopeOwner[scope]; seen && first != ext.name {
						findings = append(findings, ecoFinding{
							Rule:   "deployment_scope_conflict",
							Path:   ext.rel,
							Detail: fmt.Sprintf("deployment_verifiers scope %s (item %q) is also claimed by extension %s", ecoFormatScope(scope), item.ID, first),
						})
					} else {
						scopeOwner[scope] = ext.name
					}
				}
				for _, repo := range item.Repositories {
					scope := env + ":repo:" + repo
					if first, seen := scopeOwner[scope]; seen && first != ext.name {
						findings = append(findings, ecoFinding{
							Rule:   "deployment_scope_conflict",
							Path:   ext.rel,
							Detail: fmt.Sprintf("deployment_verifiers scope %s (item %q) is also claimed by extension %s", ecoFormatScope(scope), item.ID, first),
						})
					} else {
						scopeOwner[scope] = ext.name
					}
				}
			}
		}
	}
	return findings
}

// ecoFormatScope renders a hub scope key ("<env>:host:<target>" / "<env>:repo:<target>") as "<env>@<target>".
func ecoFormatScope(key string) string {
	env, rest, ok := strings.Cut(key, ":")
	if !ok {
		return key
	}
	if target, ok := strings.CutPrefix(rest, "repo:"); ok {
		return env + "@" + target
	}
	if target, ok := strings.CutPrefix(rest, "host:"); ok {
		return env + "@" + target
	}
	return key
}

// ecoGoMod is the small part of go.mod the build contract needs.
type ecoGoMod struct {
	module  string
	require map[string]bool
	replace map[string]string // module -> local/version target
}

var (
	ecoSDKModule = "github.com/nwverse/persona/sdk/go"
	ecoPKModule  = "github.com/nwverse/persona-extensions/pluginkit"
)

// ecoConfigHostPrefix marks a repository_providers host taken from a configuration field rather than a literal name
// (server/internal/extension/configured.go ConfigNetworkPrefix).
const ecoConfigHostPrefix = "config:"

// ecoParseGoMod parses module, require and replace directives, including parenthesized blocks.
func ecoParseGoMod(data []byte) ecoGoMod {
	mod := ecoGoMod{require: map[string]bool{}, replace: map[string]string{}}
	inRequire, inReplace := false, false
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.SplitN(rawLine, "//", 2)[0])
		if line == "" {
			continue
		}
		if line == "require (" {
			inRequire, inReplace = true, false
			continue
		}
		if line == "replace (" {
			inReplace, inRequire = true, false
			continue
		}
		if line == ")" {
			inRequire, inReplace = false, false
			continue
		}
		fields := strings.Fields(line)
		switch {
		case strings.HasPrefix(line, "module "):
			mod.module = strings.TrimSpace(strings.TrimPrefix(line, "module "))
		case inRequire && len(fields) >= 1:
			mod.require[fields[0]] = true
		case inReplace && strings.Contains(line, "=>"):
			ecoRecordReplace(line, mod.replace)
		case strings.HasPrefix(line, "require ") && len(fields) >= 2:
			mod.require[fields[1]] = true
		case strings.HasPrefix(line, "replace ") && strings.Contains(line, "=>"):
			ecoRecordReplace(strings.TrimPrefix(line, "replace "), mod.replace)
		}
	}
	return mod
}

func ecoRecordReplace(line string, out map[string]string) {
	left, right, ok := strings.Cut(line, "=>")
	if !ok {
		return
	}
	leftFields := strings.Fields(strings.TrimSpace(left))
	rightFields := strings.Fields(strings.TrimSpace(right))
	if len(leftFields) == 0 || len(rightFields) == 0 {
		return
	}
	out[leftFields[0]] = rightFields[0]
}

// ecoCheckGoMods scans every extensions/**/go.mod for the module identity and the local sdk/go and pluginkit
// replace contract. Paths are computed relative to the repository root, so nested modules resolve correctly.
func ecoCheckGoMods(root string) []ecoFinding {
	var findings []ecoFinding
	extensionsDir := filepath.Join(root, "extensions")
	_ = filepath.WalkDir(extensionsDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() || d.Name() != "go.mod" {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			findings = append(findings, ecoFinding{Rule: "gomod_unreadable", Path: ecoRel(root, path), Detail: readErr.Error()})
			return nil
		}
		mod := ecoParseGoMod(raw)
		relPath := ecoRel(root, path)
		modDir := filepath.Dir(path)
		relToExtensions, _ := filepath.Rel(extensionsDir, modDir)

		if mod.module == "" {
			findings = append(findings, ecoFinding{Rule: "gomod_module_missing", Path: relPath, Detail: "go.mod has no module directive"})
		} else if !ecoValidModulePath(mod.module) {
			findings = append(findings, ecoFinding{Rule: "gomod_module_invalid", Path: relPath, Detail: fmt.Sprintf("module path %q is not a valid Go module path", mod.module)})
		} else if !strings.HasSuffix(mod.module, "/extensions/"+filepath.ToSlash(relToExtensions)) {
			findings = append(findings, ecoFinding{Rule: "gomod_module_identity", Path: relPath, Detail: fmt.Sprintf("module path %q must end with /extensions/%s", mod.module, filepath.ToSlash(relToExtensions))})
		}

		// Every replace target, including third-party modules, must stay relative: an absolute host path cannot be
		// reproduced on another machine and would leak the maintainer's filesystem layout.
		for dep, target := range mod.replace {
			if ecoIsAbsoluteTarget(target) {
				findings = append(findings, ecoFinding{
					Rule:   "gomod_replace_absolute",
					Path:   relPath,
					Detail: "replace " + dep + " uses an absolute path: " + target,
				})
			}
		}

		for _, dep := range []string{ecoSDKModule, ecoPKModule} {
			required := mod.require[dep]
			target, replaced := mod.replace[dep]
			if required && !replaced {
				findings = append(findings, ecoFinding{
					Rule:   "gomod_replace_missing",
					Path:   relPath,
					Detail: "requires " + dep + " but has no local replace to the repository copy",
				})
				continue
			}
			if !replaced || ecoIsAbsoluteTarget(target) {
				continue // missing reported above; absolute reported once by the replace loop
			}
			expectedRel, relErr := filepath.Rel(modDir, filepath.Join(root, filepath.FromSlash("sdk/go")))
			if dep == ecoPKModule {
				expectedRel, relErr = filepath.Rel(modDir, filepath.Join(root, filepath.FromSlash("pluginkit")))
			}
			if relErr != nil {
				findings = append(findings, ecoFinding{Rule: "gomod_replace_bad_path", Path: relPath, Detail: relErr.Error()})
				continue
			}
			actualRel := filepath.ToSlash(filepath.Clean(filepath.FromSlash(target)))
			expectedSlash := filepath.ToSlash(filepath.Clean(expectedRel))
			if actualRel != expectedSlash {
				findings = append(findings, ecoFinding{
					Rule:   "gomod_replace_wrong_target",
					Path:   relPath,
					Detail: fmt.Sprintf("replace %s => %q, expected %q", dep, actualRel, expectedSlash),
				})
				continue
			}
			resolved := filepath.Join(modDir, filepath.FromSlash(target))
			if info, statErr := os.Stat(resolved); statErr != nil || !info.IsDir() {
				findings = append(findings, ecoFinding{
					Rule:   "gomod_replace_target_missing",
					Path:   relPath,
					Detail: "local replace target does not exist: " + target,
				})
			}
		}
		return nil
	})
	return findings
}

func ecoIsAbsoluteTarget(target string) bool {
	if strings.HasPrefix(target, "/") || strings.HasPrefix(target, `\`) {
		return true
	}
	return ecoWindowsDrivePattern.MatchString(target)
}

func ecoValidModulePath(p string) bool {
	if p == "" || strings.ContainsAny(p, " \t\r\n\\") || strings.HasPrefix(p, "/") {
		return false
	}
	parts := strings.Split(p, "/")
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return strings.Contains(parts[0], ".") // a module path starts with a domain
}

// ecoRel returns a slash-separated path of path relative to root, falling back to the cleaned path.
func ecoRel(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return filepath.ToSlash(filepath.Clean(path))
	}
	return filepath.ToSlash(rel)
}

// ---------------------------------------------------------------------------
// Real repository gate
// ---------------------------------------------------------------------------

// TestExtensionEcosystemInvariants scans the actual nwverse/persona tree and must stay fully green.
//
// go test runs with the package directory as its working directory (even under -trimpath, which rewrites compiled
// file paths but not the working directory), so the repository root is ../.. relative to it. runtime.Caller is
// intentionally avoided: under -trimpath it reports a module path rather than a filesystem path.
func TestExtensionEcosystemInvariants(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	exts, _ := ecoLoadExtensions(root)
	if len(exts) < 40 {
		t.Fatalf("expected the full extension ecosystem (>=40 manifests) at %s, found %d", root, len(exts))
	}
	t.Logf("scanned %d extensions under %s", len(exts), root)

	findings := ecoCheckEcosystem(root)
	for _, f := range findings {
		t.Errorf("%s", f)
	}
}

// ---------------------------------------------------------------------------
// Synthetic-tree tests: every violation class must be detected on a t.TempDir() tree.
// ---------------------------------------------------------------------------

// ecoSyntheticTree is a minimal valid repository: schema projection, one extension, one icon, and the local SDK and
// pluginkit modules the go.mod replaces point at.
type ecoSyntheticTree struct {
	t    *testing.T
	root string
}

func ecoNewSyntheticTree(t *testing.T) *ecoSyntheticTree {
	t.Helper()
	root := t.TempDir()
	tree := &ecoSyntheticTree{t: t, root: root}

	// Schema: the gate verifies every global point is declared.
	props := map[string]any{}
	for _, point := range ecoGlobalPoints {
		props[point] = map[string]any{}
	}
	schema := map[string]any{
		"$defs": map[string]any{
			"Contributes": map[string]any{
				"properties": props,
			},
		},
	}
	tree.write("schema/extension/manifest.schema.json", ecoJSON(schema))

	// Local modules the go.mod replacements resolve to.
	tree.mkdir("sdk/go")
	tree.mkdir("pluginkit")

	tree.writeManifest("alpha", map[string]any{
		"manifest_version": 1,
		"id":               "alpha",
		"name":             "Alpha",
		"version":          "1.0.0",
		"icon":             "assets/icon.png",
	})
	tree.write("extensions/alpha/assets/icon.png", []byte("synthetic-icon"))
	tree.writeGoMod("alpha", "github.com/nwverse/persona-extensions/extensions/alpha", true, true)
	return tree
}

func (tr *ecoSyntheticTree) write(rel string, content []byte) {
	tr.t.Helper()
	full := filepath.Join(tr.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *ecoSyntheticTree) mkdir(rel string) {
	tr.t.Helper()
	if err := os.MkdirAll(filepath.Join(tr.root, filepath.FromSlash(rel)), 0o755); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *ecoSyntheticTree) writeManifest(ext string, manifest map[string]any) {
	tr.write("extensions/"+ext+"/persona-extension.json", ecoJSON(manifest))
}

func (tr *ecoSyntheticTree) writeGoMod(ext, module string, requireSDK, requirePK bool) {
	var b strings.Builder
	fmt.Fprintf(&b, "module %s\n\ngo 1.27.1\n\n", module)
	if requireSDK || requirePK {
		b.WriteString("require (\n")
		if requirePK {
			b.WriteString("\t" + ecoPKModule + " v0.0.0\n")
		}
		if requireSDK {
			b.WriteString("\t" + ecoSDKModule + " v0.0.0\n")
		}
		b.WriteString(")\n\n")
	}
	if requirePK {
		b.WriteString("replace " + ecoPKModule + " => ../../pluginkit\n\n")
	}
	if requireSDK {
		b.WriteString("replace " + ecoSDKModule + " => ../../sdk/go\n")
	}
	tr.write("extensions/"+ext+"/go.mod", []byte(b.String()))
}

func ecoJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func ecoFindingsByRule(findings []ecoFinding) map[string][]ecoFinding {
	out := map[string][]ecoFinding{}
	for _, f := range findings {
		out[f.Rule] = append(out[f.Rule], f)
	}
	return out
}

func ecoAssertNoFindings(t *testing.T, root string) {
	t.Helper()
	findings := ecoCheckEcosystem(root)
	if len(findings) != 0 {
		for _, f := range findings {
			t.Errorf("expected clean tree, got %s", f)
		}
	}
}

func ecoAssertRule(t *testing.T, root, rule string) {
	t.Helper()
	byRule := ecoFindingsByRule(ecoCheckEcosystem(root))
	if len(byRule[rule]) == 0 {
		var all []string
		for _, f := range ecoCheckEcosystem(root) {
			all = append(all, f.String())
		}
		t.Fatalf("expected rule %q; findings: %s", rule, strings.Join(all, " | "))
	}
}

func TestEcoSyntheticValidTreePasses(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	ecoAssertNoFindings(t, tr.root)
}

func TestEcoSyntheticIDDirectoryMismatch(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "other", "name": "Alpha", "version": "1.0.0", "icon": "assets/icon.png",
	})
	ecoAssertRule(t, tr.root, "id_directory_mismatch")
}

func TestEcoSyntheticDuplicateID(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.writeManifest("beta", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Beta", "version": "1.0.0", "icon": "assets/icon.png",
	})
	tr.write("extensions/beta/assets/icon.png", []byte("icon"))
	ecoAssertRule(t, tr.root, "duplicate_id")
}

func TestEcoSyntheticReplacesSelf(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/icon.png", "replaces": "alpha",
	})
	ecoAssertRule(t, tr.root, "replaces_self")
}

func TestEcoSyntheticReplacesActive(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/icon.png", "replaces": "beta",
	})
	tr.writeManifest("beta", map[string]any{
		"manifest_version": 1, "id": "beta", "name": "Beta", "version": "1.0.0", "icon": "assets/icon.png",
	})
	tr.write("extensions/beta/assets/icon.png", []byte("icon"))
	ecoAssertRule(t, tr.root, "replaces_active")
}

func TestEcoSyntheticIconMissing(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/nope.png",
	})
	ecoAssertRule(t, tr.root, "icon_missing")
}

func TestEcoSyntheticIconTraversal(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.write("outside.png", []byte("host-file"))
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/../../outside.png",
	})
	ecoAssertRule(t, tr.root, "icon_path_traversal")
}

func TestEcoSyntheticIconSymlinkEscape(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.write("outside.png", []byte("host-file"))
	link := filepath.Join(tr.root, "extensions", "alpha", "assets", "link.png")
	if err := os.Symlink(filepath.Join(tr.root, "outside.png"), link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/link.png",
	})
	ecoAssertRule(t, tr.root, "icon_symlink")
}

func TestEcoSyntheticIconEmpty(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.write("extensions/alpha/assets/icon.png", []byte{})
	ecoAssertRule(t, tr.root, "icon_empty")
}

func TestEcoSyntheticContributionConflict(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"connectors": []any{map[string]any{"id": "shared-connector"}},
		},
	})
	tr.writeManifest("beta", map[string]any{
		"manifest_version": 1, "id": "beta", "name": "Beta", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"skills":    []any{map[string]any{"id": "shared-skill"}},
			"mcp_tools": []any{map[string]any{"id": "shared-tool"}},
		},
	})
	tr.write("extensions/beta/assets/icon.png", []byte("icon"))
	tr.writeManifest("gamma", map[string]any{
		"manifest_version": 1, "id": "gamma", "name": "Gamma", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"connectors": []any{map[string]any{"id": "shared-connector"}},
			"skills":     []any{map[string]any{"id": "shared-skill"}},
			"mcp_tools":  []any{map[string]any{"id": "shared-tool"}},
		},
	})
	tr.write("extensions/gamma/assets/icon.png", []byte("icon"))
	byRule := ecoFindingsByRule(ecoCheckEcosystem(tr.root))
	for _, rule := range []string{"contribution_conflict"} {
		if len(byRule[rule]) < 3 {
			t.Fatalf("expected at least 3 %s findings (connector, skill, tool), got %d: %v", rule, len(byRule[rule]), byRule[rule])
		}
	}
}

func TestEcoSyntheticScopedPointsAreAllowedToRepeat(t *testing.T) {
	// "ui" routes name the owning extension, and prompts of the additive "instructions" kind are merged together;
	// neither is a global namespace for the ecosystem gate.
	tr := ecoNewSyntheticTree(t)
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"ui":      []any{map[string]any{"id": "home"}},
			"prompts": []any{map[string]any{"id": "instructions", "kind": "instructions"}},
		},
	})
	tr.writeManifest("beta", map[string]any{
		"manifest_version": 1, "id": "beta", "name": "Beta", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"ui":      []any{map[string]any{"id": "home"}},
			"prompts": []any{map[string]any{"id": "instructions", "kind": "instructions"}},
		},
	})
	tr.write("extensions/beta/assets/icon.png", []byte("icon"))
	ecoAssertNoFindings(t, tr.root)
}

func TestEcoSyntheticSchemeConflict(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"secret_providers": []any{map[string]any{"id": "alpha-secrets", "schemes": []string{"op"}}},
		},
	})
	tr.writeManifest("beta", map[string]any{
		"manifest_version": 1, "id": "beta", "name": "Beta", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"secret_providers": []any{map[string]any{"id": "beta-secrets", "schemes": []string{"op"}}},
		},
	})
	tr.write("extensions/beta/assets/icon.png", []byte("icon"))
	ecoAssertRule(t, tr.root, "scheme_conflict")
}

func TestEcoSyntheticPromptNonInstructionConflict(t *testing.T) {
	// Every prompts kind except additive instructions names an exclusive id and must not repeat across extensions.
	for _, kind := range []string{"quick", "project_context", "inbox_context"} {
		t.Run(kind, func(t *testing.T) {
			tr := ecoNewSyntheticTree(t)
			prompt := map[string]any{"id": "shared-prompt", "kind": kind}
			switch kind {
			case "quick":
				prompt["title"] = "Shared"
				prompt["text"] = "Hello"
			case "project_context":
				prompt["dir"] = "context"
			case "inbox_context":
				prompt["file"] = "inbox.md"
			}
			contributes := map[string]any{"prompts": []any{prompt}}
			tr.writeManifest("alpha", map[string]any{
				"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
				"icon": "assets/icon.png", "contributes": contributes,
			})
			tr.writeManifest("beta", map[string]any{
				"manifest_version": 1, "id": "beta", "name": "Beta", "version": "1.0.0",
				"icon": "assets/icon.png", "contributes": contributes,
			})
			tr.write("extensions/beta/assets/icon.png", []byte("icon"))
			ecoAssertRule(t, tr.root, "contribution_conflict")
		})
	}
}

func TestEcoSyntheticRepositoryHostConfigReferenceAllowed(t *testing.T) {
	// Two self-hosted providers may share a config:<field> reference: it resolves from each extension's own settings.
	tr := ecoNewSyntheticTree(t)
	hosts := []string{"config:instance_url"}
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"repository_providers": []any{map[string]any{"id": "alpha-repo", "name": "Alpha", "hosts": hosts}},
		},
	})
	tr.writeManifest("beta", map[string]any{
		"manifest_version": 1, "id": "beta", "name": "Beta", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"repository_providers": []any{map[string]any{"id": "beta-repo", "name": "Beta", "hosts": hosts}},
		},
	})
	tr.write("extensions/beta/assets/icon.png", []byte("icon"))
	ecoAssertNoFindings(t, tr.root)
}

func TestEcoSyntheticRepositoryHostLiteralConflict(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	hosts := []string{"gitlab.example.test"}
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"repository_providers": []any{map[string]any{"id": "alpha-repo", "name": "Alpha", "hosts": hosts}},
		},
	})
	tr.writeManifest("beta", map[string]any{
		"manifest_version": 1, "id": "beta", "name": "Beta", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"repository_providers": []any{map[string]any{"id": "beta-repo", "name": "Beta", "hosts": hosts}},
		},
	})
	tr.write("extensions/beta/assets/icon.png", []byte("icon"))
	ecoAssertRule(t, tr.root, "repository_host_conflict")
}

func TestEcoSyntheticDeploymentScopeHostConflict(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"deployment_verifiers": []any{map[string]any{
				"id": "alpha-verify", "name": "A", "environments": []string{"prod"}, "hosts": []string{"code.example.test"},
			}},
		},
	})
	tr.writeManifest("beta", map[string]any{
		"manifest_version": 1, "id": "beta", "name": "Beta", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"deployment_verifiers": []any{map[string]any{
				"id": "beta-verify", "name": "B", "environments": []string{"prod"}, "hosts": []string{"code.example.test"},
			}},
		},
	})
	tr.write("extensions/beta/assets/icon.png", []byte("icon"))
	ecoAssertRule(t, tr.root, "deployment_scope_conflict")
}

func TestEcoSyntheticDeploymentScopeRepositoryConflict(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"deployment_verifiers": []any{map[string]any{
				"id": "alpha-verify", "name": "A", "environments": []string{"prod"}, "repositories": []string{"acme/svc"},
			}},
		},
	})
	tr.writeManifest("beta", map[string]any{
		"manifest_version": 1, "id": "beta", "name": "Beta", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"deployment_verifiers": []any{map[string]any{
				"id": "beta-verify", "name": "B", "environments": []string{"prod"}, "repositories": []string{"acme/svc"},
			}},
		},
	})
	tr.write("extensions/beta/assets/icon.png", []byte("icon"))
	ecoAssertRule(t, tr.root, "deployment_scope_conflict")
}

func TestEcoSyntheticDeploymentScopesDistinctAreAllowed(t *testing.T) {
	// Same host under different environments, or different hosts under the same environment, are different scopes.
	tr := ecoNewSyntheticTree(t)
	tr.writeManifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"deployment_verifiers": []any{map[string]any{
				"id": "alpha-verify", "name": "A", "environments": []string{"prod", "staging"}, "hosts": []string{"code.example.test"},
			}},
		},
	})
	tr.writeManifest("beta", map[string]any{
		"manifest_version": 1, "id": "beta", "name": "Beta", "version": "1.0.0",
		"icon": "assets/icon.png",
		"contributes": map[string]any{
			"deployment_verifiers": []any{map[string]any{
				"id": "beta-verify", "name": "B", "environments": []string{"prod"}, "hosts": []string{"other.example.test"},
			}},
		},
	})
	tr.write("extensions/beta/assets/icon.png", []byte("icon"))
	ecoAssertNoFindings(t, tr.root)
}

func TestEcoSyntheticGoModMissingSDKReplace(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.write("extensions/alpha/go.mod", []byte(`module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require github.com/nwverse/persona/sdk/go v0.0.0
`))
	ecoAssertRule(t, tr.root, "gomod_replace_missing")
}

func TestEcoSyntheticGoModMissingPluginkitReplace(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.write("extensions/alpha/go.mod", []byte(`module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require github.com/nwverse/persona-extensions/pluginkit v0.0.0
`))
	ecoAssertRule(t, tr.root, "gomod_replace_missing")
}

func TestEcoSyntheticGoModAbsoluteReplace(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.write("extensions/alpha/go.mod", []byte(`module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require (
	github.com/nwverse/persona/sdk/go v0.0.0
	github.com/nwverse/persona-extensions/pluginkit v0.0.0
)

replace github.com/nwverse/persona/sdk/go => /home/host/persona/sdk/go
replace github.com/nwverse/persona-extensions/pluginkit => ../../pluginkit
`))
	ecoAssertRule(t, tr.root, "gomod_replace_absolute")
}

func TestEcoSyntheticGoModWindowsDriveReplace(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.write("extensions/alpha/go.mod", []byte(`module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require github.com/nwverse/persona/sdk/go v0.0.0

replace github.com/nwverse/persona/sdk/go => C:\Users\host\persona\sdk\go
`))
	ecoAssertRule(t, tr.root, "gomod_replace_absolute")
}

func TestEcoSyntheticGoModWrongTarget(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.write("extensions/alpha/go.mod", []byte(`module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require github.com/nwverse/persona/sdk/go v0.0.0

replace github.com/nwverse/persona/sdk/go => ../../../sdk/go
`))
	ecoAssertRule(t, tr.root, "gomod_replace_wrong_target")
}

func TestEcoSyntheticGoModModuleIdentity(t *testing.T) {
	tr := ecoNewSyntheticTree(t)
	tr.writeGoMod("alpha", "example.com/other/module", true, true)
	ecoAssertRule(t, tr.root, "gomod_module_identity")
}

func TestEcoSyntheticGoModNestedModuleRelativeTarget(t *testing.T) {
	// A module nested below extensions/<id>/ resolves sdk/go and pluginkit with one more "../".
	tr := ecoNewSyntheticTree(t)
	tr.write("extensions/alpha/sub/go.mod", []byte(`module github.com/nwverse/persona-extensions/extensions/alpha/sub

go 1.27.1

require github.com/nwverse/persona/sdk/go v0.0.0

replace github.com/nwverse/persona/sdk/go => ../../../sdk/go
`))
	tr.mkdir("sdk/go")
	// The nested module has no pluginkit requirement; the base alpha/go.mod remains valid.
	findings := ecoCheckEcosystem(tr.root)
	for _, f := range findings {
		if strings.Contains(f.Path, "alpha/sub/go.mod") {
			t.Errorf("nested module should resolve its relative replace, got %s", f)
		}
	}
}
