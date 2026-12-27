// Package manifests holds the cross-extension platform contract gate.
//
// runtime_contract_test.go adds the runtime and contribution-structure contracts that the per-extension SDK schema
// test (manifests_test.go), the ecosystem invariants (ecosystem_invariants_test.go) and the configuration/skill asset
// contract (config_contract_test.go) do not cover:
//
//  1. Runtime and build asset integrity: package-relative paths named by runtime.command, node.command,
//     runtime.source, assistant skills/instructions/gate, looks avatars and sealed ui.web_bundle pages must stay
//     inside the extension directory, must not travel through a symlink, and source-owned files/directories must
//     exist. Build outputs that are not committed (bin/ programs, deno build bundles) are checked for path safety
//     only. The top-level icon is already owned by the ecosystem gate and contributes.skills[].dir by the
//     configuration contract, so this gate deliberately does not re-check them.
//  2. Contribution structure and uniqueness inside one extension: non-empty ids matching the pattern declared by
//     schema/extension/manifest.schema.json, no duplicate id per point, safe api prefix/routes, and semantic checks
//     for tool input_schema JSON Schema (required references, duplicate enum values, integer bounds including
//     int64 overflow).
//  3. Cross-extension global namespaces and ecosystem discovery reconciliation: api prefixes mounted under
//     /api/v1/<prefix> must be globally unique, mcp_tools names must carry the owning extension's prefix, and an
//     independent os.ReadDir enumeration must equal the manifest discovery set. A lower bound on the shipped
//     manifest count is kept as the ecosystem floor.
//
// Every check is a pure function of the repository root so the same code guards nwverse/persona itself and runs on
// synthetic trees under t.TempDir(). The root is found from os.Getwd() walking upward, never from runtime.Caller(0),
// so the gate stays correct under `go test -trimpath`.
package manifests

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// rcFinding is one broken runtime/contribution contract. Rule is a stable machine-readable id; Path is the
// repository-relative manifest that carries the violation; Detail explains what was found.
type rcFinding struct {
	Rule   string
	Path   string
	Detail string
}

func (f rcFinding) String() string {
	if f.Path == "" {
		return f.Rule + ": " + f.Detail
	}
	return f.Rule + ": " + f.Path + ": " + f.Detail
}

const (
	rcManifestFileName = "persona-extension.json"
	rcExtensionsDir    = "extensions"
	rcSchemaRelPath    = "schema/extension/manifest.schema.json"

	// rcMinManifestCount is the ecosystem floor kept by the cross-repository gate. The tree may grow; this only guards
	// against a discovery/scan regression that silently stops seeing extensions.
	rcMinManifestCount = 146
)

// rcAPIPrefixPattern is APIItem.prefix: one path segment using the shared $defs/ID pattern.
var rcAPIPrefixPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// rcAPIMethods are the HTTP methods an api route may use (server/internal/extension/points.go).
var rcAPIMethods = map[string]bool{
	"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true,
}

// ---------------------------------------------------------------------------
// Repository root and discovery
// ---------------------------------------------------------------------------

// rcIsRepoRoot reports whether dir looks like the persona repository root.
func rcIsRepoRoot(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, rcExtensionsDir))
	if err != nil || !info.IsDir() {
		return false
	}
	if info, err := os.Stat(filepath.Join(dir, rcSchemaRelPath)); err != nil || info.IsDir() {
		return false
	}
	return true
}

// rcFindRepoRoot walks upward from start until it finds the repository root. It takes an explicit start so the
// upward walk is testable on a synthetic tree without depending on the test process working directory.
func rcFindRepoRoot(start string) (string, error) {
	dir := filepath.Clean(start)
	for {
		if rcIsRepoRoot(dir) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("could not find %s above %s", rcExtensionsDir, start)
		}
		dir = parent
	}
}

// rcRepoRoot resolves the real repository root from the test process working directory. go test runs with the
// package directory as its working directory regardless of -trimpath.
func rcRepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	root, err := rcFindRepoRoot(wd)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// rcExt is the subset of one extension's manifest the runtime contract gate reads.
type rcExt struct {
	name        string
	relDir      string // extensions/<name>
	dir         string // absolute extension directory
	relManifest string // extensions/<name>/persona-extension.json
	doc         map[string]any
}

// rcLoadExtensions discovers every extensions/<id>/persona-extension.json through os.ReadDir and decodes it.
func rcLoadExtensions(root string) ([]rcExt, []rcFinding) {
	extRoot := filepath.Join(root, rcExtensionsDir)
	entries, err := os.ReadDir(extRoot)
	if err != nil {
		return nil, []rcFinding{{Rule: "rc_extensions_unreadable", Detail: err.Error()}}
	}
	var exts []rcExt
	var findings []rcFinding
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		dir := filepath.Join(extRoot, name)
		manifestPath := filepath.Join(dir, rcManifestFileName)
		if _, err := os.Lstat(manifestPath); err != nil {
			continue // a directory without a manifest is reported by rcCheckDirectoryCoverage
		}
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			findings = append(findings, rcFinding{Rule: "rc_manifest_unreadable", Path: rcRel(root, manifestPath), Detail: err.Error()})
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var doc map[string]any
		if err := decoder.Decode(&doc); err != nil {
			findings = append(findings, rcFinding{Rule: "rc_manifest_invalid_json", Path: rcRel(root, manifestPath), Detail: err.Error()})
			continue
		}
		exts = append(exts, rcExt{
			name:        name,
			relDir:      filepath.ToSlash(filepath.Join(rcExtensionsDir, name)),
			dir:         dir,
			relManifest: filepath.ToSlash(filepath.Join(rcExtensionsDir, name, rcManifestFileName)),
			doc:         doc,
		})
	}
	sort.Slice(exts, func(i, j int) bool { return exts[i].name < exts[j].name })
	return exts, findings
}

// rcRel returns the slash-separated path of path relative to root.
func rcRel(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return filepath.ToSlash(filepath.Clean(path))
	}
	return filepath.ToSlash(rel)
}

// rcReadDirManifestSet enumerates manifest paths directly from os.ReadDir (the discovery mechanism the gate uses).
func rcReadDirManifestSet(root string) map[string]bool {
	out := map[string]bool{}
	extRoot := filepath.Join(root, rcExtensionsDir)
	entries, err := os.ReadDir(extRoot)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		rel := filepath.ToSlash(filepath.Join(rcExtensionsDir, entry.Name(), rcManifestFileName))
		if _, err := os.Lstat(filepath.Join(extRoot, entry.Name(), rcManifestFileName)); err == nil {
			out[rel] = true
		}
	}
	return out
}

// rcGlobManifestSet enumerates manifest paths independently with filepath.Glob.
func rcGlobManifestSet(root string) map[string]bool {
	out := map[string]bool{}
	paths, err := filepath.Glob(filepath.Join(root, rcExtensionsDir, "*", rcManifestFileName))
	if err != nil {
		return out
	}
	for _, p := range paths {
		if rel, err := filepath.Rel(root, p); err == nil {
			out[filepath.ToSlash(rel)] = true
		}
	}
	return out
}

// rcCheckDirectoryCoverage reports every immediate extension directory that has no manifest. It makes the
// ReadDir discovery accountable even when a directory is present but the manifest is missing.
func rcCheckDirectoryCoverage(root string) []rcFinding {
	var findings []rcFinding
	extRoot := filepath.Join(root, rcExtensionsDir)
	entries, err := os.ReadDir(extRoot)
	if err != nil {
		return []rcFinding{{Rule: "rc_extensions_unreadable", Detail: err.Error()}}
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		manifestPath := filepath.Join(extRoot, entry.Name(), rcManifestFileName)
		if _, err := os.Lstat(manifestPath); err != nil {
			findings = append(findings, rcFinding{
				Rule:   "rc_extension_dir_without_manifest",
				Path:   filepath.ToSlash(filepath.Join(rcExtensionsDir, entry.Name())),
				Detail: "directory has no " + rcManifestFileName,
			})
		}
	}
	return findings
}

// rcReconcileDiscovery compares the ReadDir discovery set against an independent Glob enumeration and the loaded
// extensions, requiring the exact same set.
func rcReconcileDiscovery(root string, loaded []rcExt) []rcFinding {
	readSet := rcReadDirManifestSet(root)
	globSet := rcGlobManifestSet(root)
	var findings []rcFinding
	var missing, extra []string
	for rel := range globSet {
		if !readSet[rel] {
			missing = append(missing, rel)
		}
	}
	for rel := range readSet {
		if !globSet[rel] {
			extra = append(extra, rel)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) != 0 || len(extra) != 0 {
		findings = append(findings, rcFinding{
			Rule:   "rc_discovery_set_mismatch",
			Detail: fmt.Sprintf("ReadDir and Glob discovery differ; missed=%v unexpected=%v", missing, extra),
		})
	}
	loadedSet := map[string]bool{}
	for _, ext := range loaded {
		loadedSet[ext.relManifest] = true
	}
	for rel := range readSet {
		if !loadedSet[rel] {
			findings = append(findings, rcFinding{
				Rule:   "rc_discovery_set_mismatch",
				Path:   rel,
				Detail: "manifest discovered by ReadDir but not loaded",
			})
		}
	}
	for rel := range loadedSet {
		if !readSet[rel] {
			findings = append(findings, rcFinding{
				Rule:   "rc_discovery_set_mismatch",
				Path:   rel,
				Detail: "loaded extension is absent from ReadDir discovery",
			})
		}
	}
	return findings
}

// ---------------------------------------------------------------------------
// Small decoding helpers
// ---------------------------------------------------------------------------

func rcString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func rcItemList(contributes map[string]any, point string) []map[string]any {
	raw, ok := contributes[point].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func rcSortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ---------------------------------------------------------------------------
// Group 1: runtime and build asset integrity
// ---------------------------------------------------------------------------

// rcWindowsDrivePattern matches a Windows drive prefix such as C:\ or D:/.
var rcWindowsDrivePattern = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

// rcUnsafeRelativePath returns a non-empty reason when p is not a clean relative path that stays inside the
// extension package. The rule mirrors server/internal/extension checkCommandPath/checkPackagePath but is applied
// across every path-bearing manifest field.
func rcUnsafeRelativePath(p string) string {
	switch {
	case p == "":
		return "empty path"
	case strings.Contains(p, `\`):
		return "must use forward slashes, got a backslash"
	case path.IsAbs(p) || strings.HasPrefix(p, "/"):
		return "must be relative to the extension directory"
	case rcWindowsDrivePattern.MatchString(p):
		return "must not be a Windows drive path"
	case path.Clean(p) != p:
		return "must be clean (no '.', '..' or repeated separators)"
	case p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return "must stay inside the extension directory"
	default:
		return ""
	}
}

type rcAssetKind int

const (
	rcAssetAny rcAssetKind = iota
	rcAssetFile
	rcAssetDir
)

// rcCheckAsset validates one package-relative reference under baseDir. When requireExists is false the asset may be
// absent (build artifacts such as bin/ programs or generated deno bundles), but an existing path is still checked
// for containment and symlink escape.
func rcCheckAsset(baseDir, manifestRel, locator, ref string, kind rcAssetKind, requireExists bool) []rcFinding {
	if reason := rcUnsafeRelativePath(ref); reason != "" {
		return []rcFinding{{
			Rule:   "rc_runtime_path_unsafe",
			Path:   manifestRel,
			Detail: fmt.Sprintf("%s %q: %s", locator, ref, reason),
		}}
	}

	abs := filepath.Join(baseDir, filepath.FromSlash(ref))
	rel, err := filepath.Rel(baseDir, filepath.Clean(abs))
	if err != nil || rel == ".." || strings.HasPrefix(filepath.ToSlash(rel), "../") {
		return []rcFinding{{
			Rule:   "rc_asset_escape",
			Path:   manifestRel,
			Detail: fmt.Sprintf("%s %q resolves outside the extension directory", locator, ref),
		}}
	}

	// Lstat every segment from baseDir down: Lstat never follows a symlink, so a symlinked segment is detected.
	current := baseDir
	var finalInfo os.FileInfo
	missing := false
	symlinkAt := ""
	for _, segment := range strings.Split(ref, "/") {
		current = filepath.Join(current, segment)
		info, statErr := os.Lstat(current)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				missing = true
				break
			}
			return []rcFinding{{
				Rule:   "rc_asset_stat_error",
				Path:   manifestRel,
				Detail: fmt.Sprintf("%s %q: %v", locator, ref, statErr),
			}}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			symlinkAt = current
			break
		}
		finalInfo = info
	}

	if missing {
		if requireExists {
			return []rcFinding{{
				Rule:   "rc_asset_missing",
				Path:   manifestRel,
				Detail: fmt.Sprintf("%s %q does not exist", locator, ref),
			}}
		}
		return nil
	}
	if symlinkAt != "" {
		return []rcFinding{{
			Rule:   "rc_asset_symlink",
			Path:   manifestRel,
			Detail: fmt.Sprintf("%s %q goes through symlink %s; packages must not link outside themselves", locator, ref, rcRel(baseDir, symlinkAt)),
		}}
	}
	if finalInfo == nil {
		return nil
	}
	switch kind {
	case rcAssetFile:
		if !finalInfo.Mode().IsRegular() {
			return []rcFinding{{
				Rule:   "rc_asset_not_file",
				Path:   manifestRel,
				Detail: fmt.Sprintf("%s %q must be a regular file", locator, ref),
			}}
		}
	case rcAssetDir:
		if !finalInfo.IsDir() {
			return []rcFinding{{
				Rule:   "rc_asset_not_directory",
				Path:   manifestRel,
				Detail: fmt.Sprintf("%s %q must be a directory", locator, ref),
			}}
		}
	}
	return nil
}

// rcAddCommandTargets validates a runtime/node command that is either one path or a per-platform map of paths.
func rcAddCommandTargets(value any, locator string, ext rcExt, out *[]rcFinding) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return // an empty command is reported by the schema/hub validator
		}
		*out = append(*out, rcCheckAsset(ext.dir, ext.relManifest, locator, v, rcAssetAny, false)...)
	case map[string]any:
		for _, platform := range rcSortedKeys(v) {
			p, ok := v[platform].(string)
			if !ok || p == "" {
				continue
			}
			*out = append(*out, rcCheckAsset(ext.dir, ext.relManifest, locator+"["+platform+"]", p, rcAssetAny, false)...)
		}
	}
}

// rcCheckRuntimeAssets validates every package-relative runtime/web asset the manifests declare.
func rcCheckRuntimeAssets(exts []rcExt) []rcFinding {
	var findings []rcFinding
	for _, ext := range exts {
		manifestRel := ext.relManifest

		if runtime, ok := ext.doc["runtime"].(map[string]any); ok {
			rcAddCommandTargets(runtime["command"], "runtime.command", ext, &findings)
			if source, ok := runtime["source"].(map[string]any); ok {
				if entry := rcString(source, "entry"); entry != "" {
					findings = append(findings, rcCheckAsset(ext.dir, manifestRel, "runtime.source.entry", entry, rcAssetFile, true)...)
				}
				// The deno bundle is a build output and is not committed; shape/symlink safety only.
				if bundle := rcString(source, "bundle"); bundle != "" {
					findings = append(findings, rcCheckAsset(ext.dir, manifestRel, "runtime.source.bundle", bundle, rcAssetFile, false)...)
				}
			}
		}
		if node, ok := ext.doc["node"].(map[string]any); ok {
			rcAddCommandTargets(node["command"], "node.command", ext, &findings)
		}

		contributes, _ := ext.doc["contributes"].(map[string]any)

		// assistant skills/instructions/gate live in the package. These are distinct from contributes.skills[].dir,
		// which the configuration contract already owns.
		for _, item := range rcItemList(contributes, "assistant") {
			for _, skill := range rcStringList(item, "skills") {
				findings = append(findings, rcCheckAsset(ext.dir, manifestRel, "contributes.assistant.skills", skill, rcAssetDir, true)...)
			}
			if instructions := rcString(item, "instructions"); instructions != "" {
				findings = append(findings, rcCheckAsset(ext.dir, manifestRel, "contributes.assistant.instructions", instructions, rcAssetFile, true)...)
			}
			if gate := rcString(item, "gate"); gate != "" {
				findings = append(findings, rcCheckAsset(ext.dir, manifestRel, "contributes.assistant.gate", gate, rcAssetFile, true)...)
			}
		}

		// looks avatars are nested size->path maps.
		for _, item := range rcItemList(contributes, "looks") {
			switch avatar := item["avatar"].(type) {
			case string:
				if avatar != "" {
					findings = append(findings, rcCheckAsset(ext.dir, manifestRel, "contributes.looks.avatar", avatar, rcAssetFile, true)...)
				}
			case map[string]any:
				sizes, _ := avatar["sizes"].(map[string]any)
				for _, size := range rcSortedKeys(sizes) {
					pathValue, ok := sizes[size].(string)
					if !ok || pathValue == "" {
						continue
					}
					findings = append(findings, rcCheckAsset(ext.dir, manifestRel, "contributes.looks.avatar.sizes["+size+"]", pathValue, rcAssetFile, true)...)
				}
			}
		}

		// Sealed web pages live under web/<tier>/<ui id>/ and the manifest seals entry plus every file path.
		for _, item := range rcItemList(contributes, "ui") {
			bundle, ok := item["web_bundle"].(map[string]any)
			if !ok {
				continue
			}
			tier := rcString(bundle, "tier")
			uiID := rcString(item, "id")
			if tier == "" || uiID == "" {
				continue // reported by the schema/hub validator
			}
			pageDir := filepath.Join(ext.dir, "web", tier, uiID)
			if entry := rcString(bundle, "entry"); entry != "" {
				findings = append(findings, rcCheckAsset(pageDir, manifestRel, "contributes.ui.web_bundle.entry", entry, rcAssetFile, true)...)
			}
			for index, rawFile := range rcAnyList(bundle, "files") {
				var filePath string
				switch f := rawFile.(type) {
				case string:
					filePath = f
				case map[string]any:
					filePath = rcString(f, "path")
				}
				if filePath == "" {
					continue
				}
				findings = append(findings, rcCheckAsset(pageDir, manifestRel, fmt.Sprintf("contributes.ui.web_bundle.files[%d]", index), filePath, rcAssetFile, true)...)
			}
		}

		// Prompt file/dir references may be runtime-generated (source "data") or otherwise absent from the source
		// tree, so only path safety is enforced here; existence is not a source-tree contract for them.
		for _, item := range rcItemList(contributes, "prompts") {
			if rcString(item, "source") == "data" {
				continue
			}
			for _, field := range []string{"file", "dir", "never_quote"} {
				if ref := rcString(item, field); ref != "" {
					findings = append(findings, rcCheckAsset(ext.dir, manifestRel, "contributes.prompts."+field, ref, rcAssetAny, false)...)
				}
			}
		}
	}
	sortFindings(findings)
	return findings
}

func rcStringList(m map[string]any, key string) []string {
	raw, ok := m[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, value := range raw {
		if s, ok := value.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func rcAnyList(m map[string]any, key string) []any {
	raw, _ := m[key].([]any)
	return raw
}

// ---------------------------------------------------------------------------
// Group 2: contribution structure and uniqueness inside one extension
// ---------------------------------------------------------------------------

// rcLoadIDPatterns reads each contribution point item id pattern from the copied manifest schema, resolving local
// $ref chains. It returns an empty map when the schema cannot be read so the caller can still run the structural
// checks; the real repository always loads it.
func rcLoadIDPatterns(root string) (map[string]*regexp.Regexp, error) {
	raw, err := os.ReadFile(filepath.Join(root, rcSchemaRelPath))
	if err != nil {
		return nil, err
	}
	var schema struct {
		Defs map[string]json.RawMessage `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, err
	}
	defs := map[string]any{}
	for name, body := range schema.Defs {
		var value any
		if err := json.Unmarshal(body, &value); err == nil {
			defs[name] = value
		}
	}
	contributesDef, ok := defs["Contributes"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("$defs.Contributes missing")
	}
	properties, ok := contributesDef["properties"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("$defs.Contributes.properties missing")
	}

	patterns := map[string]*regexp.Regexp{}
	for point, rawPoint := range properties {
		pointSchema, ok := rawPoint.(map[string]any)
		if !ok {
			continue
		}
		itemSchema, ok := pointSchema["items"].(map[string]any)
		if !ok {
			continue
		}
		itemDef := rcResolveSchemaRef(defs, itemSchema)
		if itemDef == nil {
			continue
		}
		props, _ := itemDef["properties"].(map[string]any)
		idNode, exists := props["id"]
		if !exists {
			continue
		}
		idDef := rcResolveSchemaRef(defs, idNode)
		if idDef == nil {
			continue
		}
		pattern, _ := idDef["pattern"].(string)
		if pattern == "" {
			continue
		}
		if compiled, err := regexp.Compile(pattern); err == nil {
			patterns[point] = compiled
		}
	}
	return patterns, nil
}

// rcResolveSchemaRef follows local "#/$defs/<name>" references up to a concrete schema node.
func rcResolveSchemaRef(defs map[string]any, node any) map[string]any {
	for range 8 {
		m, ok := node.(map[string]any)
		if !ok {
			return nil
		}
		ref, isRef := m["$ref"].(string)
		if !isRef {
			return m
		}
		if !strings.HasPrefix(ref, "#/$defs/") {
			return m
		}
		next, ok := defs[strings.TrimPrefix(ref, "#/$defs/")]
		if !ok {
			return m
		}
		node = next
	}
	return nil
}

// rcCheckContributes enforces id presence/pattern/uniqueness within each contribution point and the point-specific
// api and tool input_schema contracts.
func rcCheckContributes(exts []rcExt, patterns map[string]*regexp.Regexp) []rcFinding {
	var findings []rcFinding
	for _, ext := range exts {
		contributes, ok := ext.doc["contributes"].(map[string]any)
		if !ok {
			continue
		}
		for _, point := range rcSortedKeys(contributes) {
			raw := contributes[point]
			items, ok := raw.([]any)
			if !ok {
				findings = append(findings, rcFinding{
					Rule:   "rc_contributes_not_array",
					Path:   ext.relManifest,
					Detail: "contributes." + point + " must be a list",
				})
				continue
			}
			seen := map[string]int{}
			for index, rawItem := range items {
				item, ok := rawItem.(map[string]any)
				if !ok {
					continue // the SDK schema reports a non-object item
				}
				idValue, hasID := item["id"]
				id, isString := idValue.(string)
				if !hasID || !isString || id == "" {
					findings = append(findings, rcFinding{
						Rule:   "rc_contribution_id_empty",
						Path:   ext.relManifest,
						Detail: fmt.Sprintf("contributes.%s[%d] must have a non-empty string id", point, index),
					})
					continue
				}
				if pattern := patterns[point]; pattern != nil && !pattern.MatchString(id) {
					findings = append(findings, rcFinding{
						Rule:   "rc_contribution_id_pattern",
						Path:   ext.relManifest,
						Detail: fmt.Sprintf("contributes.%s id %q does not match the schema pattern", point, id),
					})
				}
				if firstIndex, duplicate := seen[id]; duplicate {
					findings = append(findings, rcFinding{
						Rule:   "rc_contribution_id_duplicate",
						Path:   ext.relManifest,
						Detail: fmt.Sprintf("contributes.%s id %q repeats at index %d (first at %d)", point, id, index, firstIndex),
					})
				} else {
					seen[id] = index
				}

				switch point {
				case "api":
					findings = append(findings, rcCheckAPIItem(ext, item)...)
				case "mcp_tools":
					findings = append(findings, rcCheckInputSchemaField(ext, item, "input_schema")...)
				}
				// A generic parameters field is not used by the current manifests but is validated if it appears.
				if _, present := item["parameters"]; present {
					findings = append(findings, rcCheckInputSchemaField(ext, item, "parameters")...)
				}
			}
		}
	}
	sortFindings(findings)
	return findings
}

// rcCheckAPIItem validates the prefix and the declared "<METHOD> /path" routes of one api contribution.
func rcCheckAPIItem(ext rcExt, item map[string]any) []rcFinding {
	var findings []rcFinding
	id := rcString(item, "id")
	prefix := rcString(item, "prefix")
	if prefix == "" {
		findings = append(findings, rcFinding{
			Rule:   "rc_api_prefix_empty",
			Path:   ext.relManifest,
			Detail: fmt.Sprintf("contributes.api %q prefix must not be empty", id),
		})
	} else if reason := rcUnsafeRelativePath(prefix); reason != "" || strings.Contains(prefix, "/") || !rcAPIPrefixPattern.MatchString(prefix) {
		findings = append(findings, rcFinding{
			Rule:   "rc_api_prefix_unsafe",
			Path:   ext.relManifest,
			Detail: fmt.Sprintf("contributes.api %q prefix %q must be one [a-z0-9_-] path segment: %s", id, prefix, reason),
		})
	}

	seenRoutes := map[string]bool{}
	for index, rawRoute := range rcAnyList(item, "routes") {
		route, ok := rawRoute.(string)
		if !ok {
			findings = append(findings, rcFinding{
				Rule:   "rc_api_route_invalid",
				Path:   ext.relManifest,
				Detail: fmt.Sprintf("contributes.api %q routes[%d] must be a string", id, index),
			})
			continue
		}
		if seenRoutes[route] {
			findings = append(findings, rcFinding{
				Rule:   "rc_api_route_duplicate",
				Path:   ext.relManifest,
				Detail: fmt.Sprintf("contributes.api %q repeats route %q", id, route),
			})
			continue
		}
		seenRoutes[route] = true

		method, routePath, ok := strings.Cut(route, " ")
		if !ok || !rcAPIMethods[method] || !strings.HasPrefix(routePath, "/") ||
			strings.ContainsAny(routePath, "?#") || rcHasWhitespace(routePath) {
			findings = append(findings, rcFinding{
				Rule:   "rc_api_route_invalid",
				Path:   ext.relManifest,
				Detail: fmt.Sprintf("contributes.api %q route %q must be '<GET|HEAD|POST|PUT|PATCH|DELETE> /path' without query, fragment or whitespace", id, route),
			})
			continue
		}
		trimmed := strings.TrimPrefix(routePath, "/")
		segments := strings.Split(trimmed, "/")
		for i, segment := range segments {
			if segment == ".." || segment == "." {
				findings = append(findings, rcFinding{
					Rule:   "rc_api_route_traversal",
					Path:   ext.relManifest,
					Detail: fmt.Sprintf("contributes.api %q route %q contains a %q segment", id, route, segment),
				})
				break
			}
			// An empty segment between slashes is malformed; a trailing slash is tolerated.
			if segment == "" && i < len(segments)-1 {
				findings = append(findings, rcFinding{
					Rule:   "rc_api_route_invalid",
					Path:   ext.relManifest,
					Detail: fmt.Sprintf("contributes.api %q route %q has an empty path segment", id, route),
				})
				break
			}
		}
	}
	return findings
}

func rcHasWhitespace(s string) bool {
	return strings.ContainsAny(s, " \t\r\n\v\f")
}

// rcCheckInputSchemaField validates a tool's JSON Schema parameter object (the real field is input_schema).
func rcCheckInputSchemaField(ext rcExt, item map[string]any, field string) []rcFinding {
	id := rcString(item, "id")
	raw, present := item[field]
	if !present || raw == nil {
		return nil
	}
	schema, ok := raw.(map[string]any)
	if !ok {
		return []rcFinding{{
			Rule:   "rc_input_schema_not_object",
			Path:   ext.relManifest,
			Detail: fmt.Sprintf("contributes.mcp_tools %q %s must be a JSON Schema object", id, field),
		}}
	}
	locator := fmt.Sprintf("contributes.mcp_tools %q.%s", id, field)
	var findings []rcFinding
	// The hub decodes root type as a raw JSON string and requires exactly "object"
	// (server/internal/extension/mcp_tools.go checkMCPTool); an array such as
	// ["object", "null"] is refused even though JSON Schema otherwise allows type arrays.
	if rootType, isString := schema["type"].(string); !isString || rootType != "object" {
		findings = append(findings, rcFinding{
			Rule:   "rc_input_schema_root_type",
			Path:   ext.relManifest,
			Detail: locator + " must declare type object as the string \"object\"",
		})
	}
	findings = append(findings, rcCheckSchemaNode(ext.relManifest, locator, "$", schema)...)
	return findings
}

// rcCheckSchemaNode validates one JSON Schema object and recurses into its properties, items and combinators.
func rcCheckSchemaNode(manifestRel, locator, jsonPath string, node map[string]any) []rcFinding {
	var findings []rcFinding

	properties, _ := node["properties"].(map[string]any)

	// required entries must name a declared property on this same schema object.
	if required, ok := node["required"].([]any); ok {
		for _, entry := range required {
			name, isString := entry.(string)
			if !isString {
				continue
			}
			if _, declared := properties[name]; !declared {
				findings = append(findings, rcFinding{
					Rule:   "rc_input_schema_required_missing",
					Path:   manifestRel,
					Detail: fmt.Sprintf("%s%s required property %q is absent from properties", locator, jsonPath, name),
				})
			}
		}
	}

	// enum values must be unique; compare canonical JSON so 1 and "1" stay distinct and maps are order-independent.
	if enum, ok := node["enum"].([]any); ok {
		seen := map[string]bool{}
		for _, value := range enum {
			key := rcCanonicalJSON(value)
			if seen[key] {
				findings = append(findings, rcFinding{
					Rule:   "rc_input_schema_enum_duplicate",
					Path:   manifestRel,
					Detail: fmt.Sprintf("%s%s enum repeats value %s", locator, jsonPath, rcValuePreview(value)),
				})
			}
			seen[key] = true
		}
	}

	// Numeric constraints are decoded with exact rationals so fractional and scientific literals
	// (0.5, 1e3) are accepted. A present but non-numeric value is invalid; an absent key is ignored.
	if rcSchemaTypeIncludes(node["type"], "integer") || rcSchemaTypeIncludes(node["type"], "number") {
		var minimum, maximum *big.Rat
		haveMin, haveMax := false, false
		for _, keyword := range []string{"minimum", "exclusiveMinimum", "maximum", "exclusiveMaximum"} {
			bound := rcNumericKeyword(node, keyword)
			if !bound.present {
				continue
			}
			if !bound.valid {
				findings = append(findings, rcFinding{
					Rule:   "rc_input_schema_bound_invalid",
					Path:   manifestRel,
					Detail: fmt.Sprintf("%s%s %s must be a JSON number", locator, jsonPath, keyword),
				})
				continue
			}
			switch keyword {
			case "minimum":
				minimum, haveMin = bound.rat, true
			case "maximum":
				maximum, haveMax = bound.rat, true
			}
		}
		if haveMin && haveMax && minimum.Cmp(maximum) > 0 {
			findings = append(findings, rcFinding{
				Rule:   "rc_input_schema_bounds_order",
				Path:   manifestRel,
				Detail: fmt.Sprintf("%s%s minimum %s exceeds maximum %s", locator, jsonPath, minimum.RatString(), maximum.RatString()),
			})
		}
	}

	// Length and item-count keywords are non-negative integers. A scientific literal such as 1e3 is
	// integral and valid (1000); fractions, negatives, overflow and non-numeric values are invalid.
	for _, keyword := range []string{"minLength", "maxLength", "minItems", "maxItems"} {
		bound := rcNumericKeyword(node, keyword)
		if !bound.present {
			continue
		}
		if detail, ok := rcNonNegativeInteger(bound); !ok {
			findings = append(findings, rcFinding{
				Rule:   "rc_input_schema_bound_invalid",
				Path:   manifestRel,
				Detail: fmt.Sprintf("%s%s %s %s", locator, jsonPath, keyword, detail),
			})
		}
	}

	// Recurse into nested schemas.
	for name, rawChild := range properties {
		if child, ok := rawChild.(map[string]any); ok {
			findings = append(findings, rcCheckSchemaNode(manifestRel, locator, jsonPath+"/properties/"+name, child)...)
		}
	}
	if items, ok := node["items"].(map[string]any); ok {
		findings = append(findings, rcCheckSchemaNode(manifestRel, locator, jsonPath+"/items", items)...)
	}
	for _, keyword := range []string{"allOf", "anyOf", "oneOf"} {
		if branches, ok := node[keyword].([]any); ok {
			for index, rawBranch := range branches {
				if branch, ok := rawBranch.(map[string]any); ok {
					findings = append(findings, rcCheckSchemaNode(manifestRel, locator, fmt.Sprintf("%s/%s/%d", jsonPath, keyword, index), branch)...)
				}
			}
		}
	}
	return findings
}

// rcSchemaTypeIncludes reports whether a JSON Schema "type" (string or list of strings) includes want.
func rcSchemaTypeIncludes(raw any, want string) bool {
	switch t := raw.(type) {
	case string:
		return t == want
	case []any:
		for _, entry := range t {
			if s, ok := entry.(string); ok && s == want {
				return true
			}
		}
	}
	return false
}

// rcNumericValue is the tri-state decode of a numeric schema keyword. A zero value means the keyword is
// absent; present distinguishes an explicit value (including null or a non-number) from absence; valid says
// whether the present value parsed as a JSON number.
type rcNumericValue struct {
	rat     *big.Rat
	present bool
	valid   bool
}

// rcNumericKeyword reads keyword from node and decodes it as an exact rational. An absent key yields
// present=false; a present non-number (string, object, null) yields present=true, valid=false.
func rcNumericKeyword(node map[string]any, keyword string) rcNumericValue {
	raw, exists := node[keyword]
	if !exists {
		return rcNumericValue{}
	}
	rat, ok := rcRat(raw)
	if !ok {
		return rcNumericValue{present: true, valid: false}
	}
	return rcNumericValue{rat: rat, present: true, valid: true}
}

// rcRat parses a JSON number (json.Number under UseNumber, or a decoded float/int) as an exact rational. It
// mirrors the package's ccRat so decimals and exponent notation are handled without float drift or overflow.
func rcRat(value any) (*big.Rat, bool) {
	switch n := value.(type) {
	case json.Number:
		if rat, ok := new(big.Rat).SetString(string(n)); ok {
			return rat, true
		}
		if f, err := strconv.ParseFloat(string(n), 64); err == nil {
			if rat := new(big.Rat).SetFloat64(f); rat != nil {
				return rat, true
			}
		}
	case float64:
		if rat := new(big.Rat).SetFloat64(n); rat != nil {
			return rat, true
		}
	case int:
		return big.NewRat(int64(n), 1), true
	case int64:
		return big.NewRat(n, 1), true
	}
	return nil, false
}

// rcNonNegativeInteger validates a length/item-count keyword: it must be a non-negative integer that fits
// int64. It returns a human-readable reason when invalid.
func rcNonNegativeInteger(bound rcNumericValue) (string, bool) {
	if !bound.valid || bound.rat == nil {
		return "must be a non-negative integer", false
	}
	if !bound.rat.IsInt() {
		return "must be an integer; a fractional value is not allowed", false
	}
	number := bound.rat.Num()
	if number.Sign() < 0 {
		return "must not be negative", false
	}
	if !number.IsInt64() {
		return "is outside the supported integer range", false
	}
	return "", true
}

func rcCanonicalJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(encoded)
}

func rcValuePreview(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	s := string(encoded)
	if len(s) > 60 {
		return s[:60] + "…"
	}
	return s
}

// ---------------------------------------------------------------------------
// Group 3: cross-extension global namespaces
// ---------------------------------------------------------------------------

// rcCheckGlobalNamespaces enforces value-level namespaces that item ids do not cover: the api route prefix mounted
// under /api/v1/<prefix>, and the mcp_tools name prefix derived from the owning extension id.
func rcCheckGlobalNamespaces(exts []rcExt) []rcFinding {
	var findings []rcFinding

	// api prefix: the hub mounts the whole prefix under /api/v1/<prefix>, so two extensions claiming the same prefix
	// collide on routing even when their contribution ids differ.
	prefixOwner := map[string]string{}
	for _, ext := range exts {
		contributes, _ := ext.doc["contributes"].(map[string]any)
		for _, item := range rcItemList(contributes, "api") {
			prefix := rcString(item, "prefix")
			if prefix == "" {
				continue
			}
			if first, seen := prefixOwner[prefix]; seen && first != ext.name {
				findings = append(findings, rcFinding{
					Rule:   "rc_api_prefix_conflict",
					Path:   ext.relManifest,
					Detail: fmt.Sprintf("api prefix %q is also mounted by %s; /api/v1/%s is one global namespace", prefix, first, prefix),
				})
			} else if !seen {
				prefixOwner[prefix] = ext.name
			}
		}
	}

	// mcp_tools: fully qualified tool names start with the extension id with '-' removed and '_' appended
	// (server/internal/extension MCPToolPrefix). A wrong prefix can collide with the hub's own tool family or another
	// extension's namespace.
	for _, ext := range exts {
		ownerID := rcString(ext.doc, "id")
		if ownerID == "" {
			ownerID = ext.name
		}
		expectedPrefix := strings.ReplaceAll(ownerID, "-", "") + "_"
		contributes, _ := ext.doc["contributes"].(map[string]any)
		for _, item := range rcItemList(contributes, "mcp_tools") {
			toolID := rcString(item, "id")
			if toolID == "" {
				continue
			}
			if !strings.HasPrefix(toolID, expectedPrefix) || toolID == expectedPrefix {
				findings = append(findings, rcFinding{
					Rule:   "rc_mcp_tool_namespace",
					Path:   ext.relManifest,
					Detail: fmt.Sprintf("mcp_tools id %q must start with %q (the owning extension's namespace)", toolID, expectedPrefix),
				})
			}
		}
	}

	sortFindings(findings)
	return findings
}

// sortFindings orders findings deterministically for stable test output.
func sortFindings(findings []rcFinding) {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Rule != findings[j].Rule {
			return findings[i].Rule < findings[j].Rule
		}
		if findings[i].Path != findings[j].Path {
			return findings[i].Path < findings[j].Path
		}
		return findings[i].Detail < findings[j].Detail
	})
}

// ---------------------------------------------------------------------------
// Repository-wide scan
// ---------------------------------------------------------------------------

// rcCheckContract runs every runtime-contract group against root. It reads only files and never mutates the tree.
func rcCheckContract(root string) []rcFinding {
	exts, loadFindings := rcLoadExtensions(root)
	findings := append([]rcFinding{}, loadFindings...)
	findings = append(findings, rcCheckDirectoryCoverage(root)...)
	findings = append(findings, rcReconcileDiscovery(root, exts)...)

	patterns, err := rcLoadIDPatterns(root)
	if err != nil {
		findings = append(findings, rcFinding{
			Rule:   "rc_schema_unreadable",
			Path:   rcSchemaRelPath,
			Detail: err.Error(),
		})
	}
	findings = append(findings, rcCheckRuntimeAssets(exts)...)
	findings = append(findings, rcCheckContributes(exts, patterns)...)
	findings = append(findings, rcCheckGlobalNamespaces(exts)...)

	sortFindings(findings)
	return findings
}

// TestRuntimeContractAcrossRepository scans every shipped extension with all three contract groups and requires zero
// violations. The count floor guards against discovery blind spots; the independent ReadDir/Glob reconciliation is
// performed inside rcCheckContract.
func TestRuntimeContractAcrossRepository(t *testing.T) {
	root := rcRepoRoot(t)
	exts, loadFindings := rcLoadExtensions(root)
	if len(exts) < rcMinManifestCount {
		t.Fatalf("expected >= %d extensions with %s under %s, found %d", rcMinManifestCount, rcManifestFileName, root, len(exts))
	}

	findings := append([]rcFinding{}, loadFindings...)
	findings = append(findings, rcCheckDirectoryCoverage(root)...)
	findings = append(findings, rcReconcileDiscovery(root, exts)...)

	patterns, err := rcLoadIDPatterns(root)
	if err != nil {
		t.Fatalf("load contribution id patterns: %v", err)
	}
	findings = append(findings, rcCheckRuntimeAssets(exts)...)
	findings = append(findings, rcCheckContributes(exts, patterns)...)
	findings = append(findings, rcCheckGlobalNamespaces(exts)...)

	t.Logf("scanned %d extension manifests under %s", len(exts), root)
	for _, finding := range findings {
		t.Errorf("%s", finding)
	}
}

// ---------------------------------------------------------------------------
// Synthetic-tree test helpers
// ---------------------------------------------------------------------------

type rcTree struct {
	t    *testing.T
	root string
}

func rcNewTree(t *testing.T) *rcTree {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, rcExtensionsDir), 0o755); err != nil {
		t.Fatal(err)
	}
	return &rcTree{t: t, root: root}
}

func (tr *rcTree) write(rel string, content []byte) {
	tr.t.Helper()
	full := filepath.Join(tr.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *rcTree) writeString(rel, content string) {
	tr.write(rel, []byte(content))
}

func (tr *rcTree) mkdir(rel string) {
	tr.t.Helper()
	if err := os.MkdirAll(filepath.Join(tr.root, filepath.FromSlash(rel)), 0o755); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *rcTree) symlink(rel, target string) {
	tr.t.Helper()
	full := filepath.Join(tr.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.Symlink(target, full); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *rcTree) manifest(ext string, doc map[string]any) {
	tr.t.Helper()
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		tr.t.Fatal(err)
	}
	tr.write(filepath.Join(rcExtensionsDir, ext, rcManifestFileName), append(raw, '\n'))
}

func (tr *rcTree) load() []rcExt {
	tr.t.Helper()
	exts, findings := rcLoadExtensions(tr.root)
	if len(findings) != 0 {
		for _, f := range findings {
			tr.t.Fatalf("load: %s", f)
		}
	}
	return exts
}

func rcFindingsByRule(findings []rcFinding) map[string][]rcFinding {
	out := map[string][]rcFinding{}
	for _, finding := range findings {
		out[finding.Rule] = append(out[finding.Rule], finding)
	}
	return out
}

func rcAssertNoFindings(t *testing.T, findings []rcFinding) {
	t.Helper()
	if len(findings) != 0 {
		for _, finding := range findings {
			t.Errorf("unexpected finding: %s", finding)
		}
	}
}

func rcAssertRule(t *testing.T, findings []rcFinding, rule string) {
	t.Helper()
	byRule := rcFindingsByRule(findings)
	if len(byRule[rule]) == 0 {
		var all []string
		for _, finding := range findings {
			all = append(all, finding.String())
		}
		t.Fatalf("expected rule %q; findings: %s", rule, strings.Join(all, " | "))
	}
}

func rcAssertRules(t *testing.T, findings []rcFinding, rules ...string) {
	t.Helper()
	byRule := rcFindingsByRule(findings)
	for _, rule := range rules {
		if len(byRule[rule]) == 0 {
			var all []string
			for _, finding := range findings {
				all = append(all, finding.String())
			}
			t.Fatalf("expected rule %q; findings: %s", rule, strings.Join(all, " | "))
		}
	}
}

// rcBaseManifest is the smallest valid manifest every synthetic extension starts from.
func rcBaseManifest(id string) map[string]any {
	return map[string]any{
		"manifest_version": 1,
		"id":               id,
		"name":             id,
		"version":          "1.0.0",
	}
}

// ---------------------------------------------------------------------------
// Root resolution tests
// ---------------------------------------------------------------------------

func TestRcFindRepoRootWalksUpFromNestedDir(t *testing.T) {
	root := t.TempDir()
	rcTree := &rcTree{t: t, root: root}
	rcTree.mkdir(filepath.Join(rcExtensionsDir, "alpha"))
	rcTree.writeString(filepath.Join(rcSchemaRelPath), "{}")
	start := filepath.Join(root, rcExtensionsDir, "alpha")

	got, err := rcFindRepoRoot(start)
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Clean(root) {
		t.Fatalf("root = %q, want %q", got, filepath.Clean(root))
	}
}

func TestRcFindRepoRootErrorsWithoutMarker(t *testing.T) {
	root := t.TempDir()
	if _, err := rcFindRepoRoot(root); err == nil {
		t.Fatal("expected an error when no repo marker exists")
	}
}

// ---------------------------------------------------------------------------
// Discovery reconciliation tests
// ---------------------------------------------------------------------------

func TestRcDiscoveryReconciliationCleanTree(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", rcBaseManifest("alpha"))
	tr.manifest("beta", rcBaseManifest("beta"))
	// A README is a file, not an extension directory, and must be ignored.
	tr.writeString(filepath.Join(rcExtensionsDir, "README.md"), "# extensions")

	exts := tr.load()
	if len(exts) != 2 {
		t.Fatalf("loaded %d extensions, want 2", len(exts))
	}
	findings := rcCheckDirectoryCoverage(tr.root)
	findings = append(findings, rcReconcileDiscovery(tr.root, exts)...)
	rcAssertNoFindings(t, findings)
}

func TestRcDiscoveryReportsDirectoryWithoutManifest(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", rcBaseManifest("alpha"))
	tr.mkdir(filepath.Join(rcExtensionsDir, "empty"))

	findings := rcCheckDirectoryCoverage(tr.root)
	rcAssertRule(t, findings, "rc_extension_dir_without_manifest")
}

func TestRcDiscoveryReconcilesReadDirAndGlob(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", rcBaseManifest("alpha"))
	readSet := rcReadDirManifestSet(tr.root)
	globSet := rcGlobManifestSet(tr.root)
	if len(readSet) != 1 || len(globSet) != 1 {
		t.Fatalf("sets: read=%v glob=%v", readSet, globSet)
	}
	findings := rcReconcileDiscovery(tr.root, tr.load())
	rcAssertNoFindings(t, findings)
}

// ---------------------------------------------------------------------------
// Group 1: runtime/build asset tests
// ---------------------------------------------------------------------------

func TestRcCommandPathSafetyAcceptsCommittedAndBuildOutputs(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1,
		"id":               "alpha",
		"name":             "Alpha",
		"version":          "1.0.0",
		"runtime": map[string]any{
			"command": map[string]any{
				"linux-amd64": "bin/alpha-linux-amd64", // build output, not committed
			},
		},
	})
	exts := tr.load()
	findings := rcCheckRuntimeAssets(exts)
	rcAssertNoFindings(t, findings)
}

func TestRcCommandPathSafetyRejectsUnsafePaths(t *testing.T) {
	cases := []struct {
		name  string
		value any
	}{
		{"absolute string", "/usr/bin/alpha"},
		{"traversal string", "../outside/bin"},
		{"dot segment", "./bin/alpha"},
		{"backslash", `bin\alpha.exe`},
		{"platform absolute", map[string]any{"linux-amd64": "/opt/alpha"}},
		{"platform traversal", map[string]any{"darwin-arm64": "../alpha"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := rcNewTree(t)
			tr.manifest("alpha", map[string]any{
				"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
				"runtime": map[string]any{"command": tc.value},
			})
			findings := rcCheckRuntimeAssets(tr.load())
			rcAssertRule(t, findings, "rc_runtime_path_unsafe")
		})
	}
}

func TestRcExistingSourceAssetsMustExist(t *testing.T) {
	tr := rcNewTree(t)
	tr.writeString("extensions/alpha/assistant/gate.json", `{"rules":[]}`)
	tr.writeString("extensions/alpha/assistant/instructions.md", "# Instructions")
	tr.mkdir("extensions/alpha/skills/one")
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"assistant": []any{map[string]any{
				"id":           "alpha-assistant",
				"skills":       []any{"skills/one", "skills/missing"},
				"instructions": "assistant/instructions.md",
				"gate":         "assistant/gate.json",
			}},
		},
	})
	findings := rcCheckRuntimeAssets(tr.load())
	byRule := rcFindingsByRule(findings)
	if len(byRule["rc_asset_missing"]) != 1 {
		t.Fatalf("want exactly one missing asset, got %v", findings)
	}
}

func TestRcAssetTypeMismatch(t *testing.T) {
	tr := rcNewTree(t)
	// gate is a directory where a file is expected.
	tr.mkdir("extensions/alpha/assistant/gate.json")
	// skills/one is a file where a directory is expected.
	tr.writeString("extensions/alpha/skills/one", "x")
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"assistant": []any{map[string]any{
				"id":     "alpha-assistant",
				"skills": []any{"skills/one"},
				"gate":   "assistant/gate.json",
			}},
		},
	})
	findings := rcCheckRuntimeAssets(tr.load())
	rcAssertRules(t, findings, "rc_asset_not_directory", "rc_asset_not_file")
}

func TestRcAssetSymlinkEscapeRejected(t *testing.T) {
	tr := rcNewTree(t)
	tr.mkdir("outside")
	tr.writeString("outside/secret.md", "secret")
	tr.symlink("extensions/alpha/link", "../../outside")
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"assistant": []any{map[string]any{"id": "a", "instructions": "link/secret.md"}},
		},
	})
	findings := rcCheckRuntimeAssets(tr.load())
	rcAssertRule(t, findings, "rc_asset_symlink")
}

func TestRcLooksAvatarsMustExist(t *testing.T) {
	tr := rcNewTree(t)
	tr.writeString("extensions/alpha/looks/avatar/64.png", "png")
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"looks": []any{map[string]any{
				"id": "alpha-look",
				"avatar": map[string]any{
					"sizes": map[string]any{
						"64":  "looks/avatar/64.png",
						"128": "looks/avatar/128.png",
					},
				},
			}},
		},
	})
	findings := rcCheckRuntimeAssets(tr.load())
	rcAssertRule(t, findings, "rc_asset_missing")
}

func TestRcWebBundleAssetsResolveUnderPageDir(t *testing.T) {
	tr := rcNewTree(t)
	tr.writeString("extensions/alpha/web/privileged/page/index.html", "<html/>")
	tr.writeString("extensions/alpha/web/privileged/page/app.js", "// js")
	tr.writeString("extensions/alpha/web/privileged/page/assets/logo.png", "png")
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"ui": []any{map[string]any{
				"id":        "page",
				"placement": "nav_page",
				"web_bundle": map[string]any{
					"tier":  "privileged",
					"entry": "index.html",
					"files": []any{
						map[string]any{"path": "app.js"},
						map[string]any{"path": "assets/logo.png"},
						map[string]any{"path": "missing.js"},
					},
				},
			}},
		},
	})
	findings := rcCheckRuntimeAssets(tr.load())
	rcAssertRule(t, findings, "rc_asset_missing")
}

func TestRcPromptReferencesArePathSafeWithoutExistence(t *testing.T) {
	tr := rcNewTree(t)
	// Package-sourced prompt files are absent from the source tree in real extensions, so existence is not required.
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"prompts": []any{
				map[string]any{"id": "pkg", "file": "assistant/instructions.md", "dir": "agent/projects"},
				map[string]any{"id": "gen", "source": "data", "file": "../escape.md"},
				map[string]any{"id": "bad", "file": "/abs/context.md"},
			},
		},
	})
	findings := rcCheckRuntimeAssets(tr.load())
	// The data-sourced item is skipped entirely; the absolute package path is unsafe.
	rcAssertRule(t, findings, "rc_runtime_path_unsafe")
	for _, f := range findings {
		if strings.Contains(f.Detail, "escape.md") {
			t.Fatalf("data-sourced prompt path should be skipped, got %s", f)
		}
	}
}

func TestRcAssetGateDoesNotDuplicateIconOrSkillDirContracts(t *testing.T) {
	tr := rcNewTree(t)
	tr.writeString("extensions/alpha/assets/icon.svg", "<svg/>")
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"icon": "assets/../bad.svg",
		"contributes": map[string]any{
			"skills": []any{map[string]any{"id": "s", "dir": "skills/does-not-exist"}},
		},
	})
	findings := rcCheckRuntimeAssets(tr.load())
	rcAssertNoFindings(t, findings)
}

// ---------------------------------------------------------------------------
// Group 2: contribution structure tests
// ---------------------------------------------------------------------------

func TestRcContributionIDsValidAndUnique(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"schedules": []any{
				map[string]any{"id": "daily", "title": "Daily"},
				map[string]any{"id": "weekly", "title": "Weekly"},
			},
		},
	})
	patterns := map[string]*regexp.Regexp{"schedules": regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)}
	rcAssertNoFindings(t, rcCheckContributes(tr.load(), patterns))
}

func TestRcContributionIDDuplicateWithinExtension(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"shortcuts": []any{
				map[string]any{"id": "same", "title": "One"},
				map[string]any{"id": "same", "title": "Two"},
			},
		},
	})
	findings := rcCheckContributes(tr.load(), nil)
	rcAssertRule(t, findings, "rc_contribution_id_duplicate")
}

func TestRcContributionIDEmptyAndPattern(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"api": []any{
				map[string]any{"id": "", "prefix": "alpha"},
				map[string]any{"id": "UPPER", "prefix": "ok"},
			},
		},
	})
	patterns := map[string]*regexp.Regexp{"api": regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)}
	findings := rcCheckContributes(tr.load(), patterns)
	rcAssertRules(t, findings, "rc_contribution_id_empty", "rc_contribution_id_pattern")
}

func TestRcAPIRoutesValid(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"api": []any{map[string]any{
				"id":     "alpha",
				"prefix": "alpha",
				"routes": []any{"GET /items", "POST /items/{id}/archive"},
			}},
		},
	})
	rcAssertNoFindings(t, rcCheckContributes(tr.load(), nil))
}

func TestRcAPIRoutesRejectInvalidAndDuplicate(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"api": []any{map[string]any{
				"id":     "alpha",
				"prefix": "alpha",
				"routes": []any{
					"POST /items",
					"POST /items",
					"PUT /../secret",
					"GET items",
					"DELETE /a?x=1",
					"POST /a//b",
				},
			}},
		},
	})
	findings := rcCheckContributes(tr.load(), nil)
	rcAssertRules(t, findings,
		"rc_api_route_duplicate",
		"rc_api_route_traversal",
		"rc_api_route_invalid")
}

func TestRcAPIPrefixUnsafe(t *testing.T) {
	for _, prefix := range []string{"", "a/b", "/alpha", "../alpha", "UPPER"} {
		t.Run(prefix, func(t *testing.T) {
			tr := rcNewTree(t)
			tr.manifest("alpha", map[string]any{
				"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
				"contributes": map[string]any{
					"api": []any{map[string]any{"id": "alpha", "prefix": prefix}},
				},
			})
			findings := rcCheckContributes(tr.load(), nil)
			if prefix == "" {
				rcAssertRule(t, findings, "rc_api_prefix_empty")
			} else {
				rcAssertRule(t, findings, "rc_api_prefix_unsafe")
			}
		})
	}
}

func TestRcInputSchemaValid(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"mcp_tools": []any{map[string]any{
				"id": "alpha_do",
				"input_schema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"count": map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
						"mode":  map[string]any{"type": "string", "enum": []any{"a", "b"}},
					},
					"required": []any{"count"},
				},
			}},
		},
	})
	rcAssertNoFindings(t, rcCheckContributes(tr.load(), nil))
}

func TestRcInputSchemaViolations(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"mcp_tools": []any{map[string]any{
				"id": "alpha_do",
				"input_schema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"n": map[string]any{
							"type":    "integer",
							"minimum": "10", // a present non-number must be reported, not silently ignored
							"maximum": 1,
						},
						"mode": map[string]any{"type": "string", "enum": []any{"x", "x"}},
					},
					"required": []any{"missing"},
				},
			}},
		},
	})
	findings := rcCheckContributes(tr.load(), nil)
	rcAssertRules(t, findings,
		"rc_input_schema_required_missing",
		"rc_input_schema_enum_duplicate",
		"rc_input_schema_bound_invalid")
}

func TestRcInputSchemaRejectsNonObjectRoot(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"mcp_tools": []any{map[string]any{
				"id":           "alpha_do",
				"input_schema": map[string]any{"type": "string"},
			}},
		},
	})
	findings := rcCheckContributes(tr.load(), nil)
	rcAssertRule(t, findings, "rc_input_schema_root_type")
}

func TestRcInputSchemaBoundOrder(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"mcp_tools": []any{map[string]any{
				"id": "alpha_do",
				"input_schema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"n": map[string]any{"type": "integer", "minimum": 9, "maximum": 3},
					},
				},
			}},
		},
	})
	findings := rcCheckContributes(tr.load(), nil)
	rcAssertRule(t, findings, "rc_input_schema_bounds_order")
}

// rcSchemaTree writes one extension whose mcp_tools input_schema is schema and returns the findings.
func rcSchemaTree(t *testing.T, schema map[string]any) []rcFinding {
	t.Helper()
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"mcp_tools": []any{map[string]any{
				"id":           "alpha_do",
				"input_schema": schema,
			}},
		},
	})
	return rcCheckContributes(tr.load(), nil)
}

func TestRcInputSchemaNumericBoundsAcceptDecimalsAndExponents(t *testing.T) {
	findings := rcSchemaTree(t, map[string]any{
		"type": "object",
		"properties": map[string]any{
			"ratio": map[string]any{"type": "number", "minimum": json.RawMessage("0.5"), "maximum": json.RawMessage("1e3")},
			"count": map[string]any{"type": "integer", "minimum": json.RawMessage("1.0"), "maximum": json.RawMessage("2.5e1")},
		},
	})
	rcAssertNoFindings(t, findings)
}

func TestRcInputSchemaNumericBoundMissingAndInvalidAreDistinct(t *testing.T) {
	// Absent keyword is ignored.
	absent := rcSchemaTree(t, map[string]any{
		"type":       "object",
		"properties": map[string]any{"n": map[string]any{"type": "integer"}},
	})
	rcAssertNoFindings(t, absent)

	// A present non-number is invalid, and null is a present invalid value rather than absence.
	for _, raw := range []any{"10", nil} {
		findings := rcSchemaTree(t, map[string]any{
			"type": "object",
			"properties": map[string]any{
				"n": map[string]any{"type": "integer", "minimum": raw},
			},
		})
		rcAssertRule(t, findings, "rc_input_schema_bound_invalid")
	}
}

func TestRcInputSchemaNumericBoundsOrderUsesRationalValues(t *testing.T) {
	findings := rcSchemaTree(t, map[string]any{
		"type": "object",
		"properties": map[string]any{
			"n": map[string]any{"type": "number", "minimum": json.RawMessage("1.5"), "maximum": json.RawMessage("1.25")},
		},
	})
	rcAssertRule(t, findings, "rc_input_schema_bounds_order")
}

func TestRcLengthItemBoundsAcceptIntegralCountLiterals(t *testing.T) {
	findings := rcSchemaTree(t, map[string]any{
		"type": "object",
		"properties": map[string]any{
			"text": map[string]any{
				"type":      "string",
				"minLength": 1,
				"maxLength": json.RawMessage("1e3"), // exponent notation of the integer 1000
			},
			"items": map[string]any{
				"type":     "array",
				"minItems": 0,
				"maxItems": 12,
			},
		},
	})
	rcAssertNoFindings(t, findings)
}

func TestRcLengthItemBoundsRejectFractionsNegativesOverflowAndStrings(t *testing.T) {
	cases := []struct {
		name    string
		keyword string
		value   any
	}{
		{"fraction length", "maxLength", json.RawMessage("0.5")},
		{"fraction items", "minItems", json.RawMessage("1.5")},
		{"negative length", "minLength", -1},
		{"negative items", "maxItems", -2},
		{"overflow length", "maxLength", json.RawMessage("99999999999999999999999")},
		{"string items", "minItems", "3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := rcSchemaTree(t, map[string]any{
				"type": "object",
				"properties": map[string]any{
					"field": map[string]any{"type": "string", tc.keyword: tc.value},
				},
			})
			rcAssertRule(t, findings, "rc_input_schema_bound_invalid")
		})
	}
}

func TestRcInputSchemaRootTypeRejectsArrayOrMissing(t *testing.T) {
	for _, schema := range []map[string]any{
		{"type": []any{"object", "null"}},
		{"type": "string"},
		{},
	} {
		findings := rcSchemaTree(t, schema)
		rcAssertRule(t, findings, "rc_input_schema_root_type")
	}
}

// ---------------------------------------------------------------------------
// Group 3: global namespace tests
// ---------------------------------------------------------------------------

func TestRcAPIPrefixGloballyUnique(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"contributes": map[string]any{
			"api": []any{map[string]any{"id": "alpha", "prefix": "shared"}},
		},
	})
	tr.manifest("beta", map[string]any{
		"manifest_version": 1, "id": "beta", "name": "Beta", "version": "1.0.0",
		"contributes": map[string]any{
			"api": []any{map[string]any{"id": "beta", "prefix": "shared"}},
		},
	})
	findings := rcCheckGlobalNamespaces(tr.load())
	rcAssertRule(t, findings, "rc_api_prefix_conflict")
}

func TestRcAPIPrefixDistinctPasses(t *testing.T) {
	tr := rcNewTree(t)
	for _, id := range []string{"alpha", "beta"} {
		tr.manifest(id, map[string]any{
			"manifest_version": 1, "id": id, "name": id, "version": "1.0.0",
			"contributes": map[string]any{
				"api": []any{map[string]any{"id": id, "prefix": id}},
			},
		})
	}
	rcAssertNoFindings(t, rcCheckGlobalNamespaces(tr.load()))
}

func TestRcMCPToolNamespacePrefix(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("my-ext", map[string]any{
		"manifest_version": 1, "id": "my-ext", "name": "My Ext", "version": "1.0.0",
		"contributes": map[string]any{
			"mcp_tools": []any{
				map[string]any{"id": "myext_do", "input_schema": map[string]any{"type": "object"}},
				map[string]any{"id": "othertool", "input_schema": map[string]any{"type": "object"}},
			},
		},
	})
	findings := rcCheckGlobalNamespaces(tr.load())
	byRule := rcFindingsByRule(findings)
	if len(byRule["rc_mcp_tool_namespace"]) != 1 {
		t.Fatalf("want one namespace finding, got %v", findings)
	}
}

func TestRcMCPToolNamespaceValidPrefixPasses(t *testing.T) {
	tr := rcNewTree(t)
	tr.manifest("my-ext", map[string]any{
		"manifest_version": 1, "id": "my-ext", "name": "My Ext", "version": "1.0.0",
		"contributes": map[string]any{
			"mcp_tools": []any{map[string]any{
				"id":           "myext_do",
				"input_schema": map[string]any{"type": "object"},
			}},
		},
	})
	rcAssertNoFindings(t, rcCheckGlobalNamespaces(tr.load()))
}

// TestRcCheckContractCleanSyntheticTree exercises the full contract on a small well-formed tree. It writes a schema
// whose Contributes definitions carry the id patterns the loader needs.
func TestRcCheckContractCleanSyntheticTree(t *testing.T) {
	tr := rcNewTree(t)
	tr.writeString(rcSchemaRelPath, `{
  "$defs": {
    "Contributes": {
      "properties": {
        "api": {"items": {"$ref": "#/$defs/APIItem"}},
        "mcp_tools": {"items": {"$ref": "#/$defs/MCPToolItem"}},
        "shortcuts": {"items": {"$ref": "#/$defs/IDItem"}}
      }
    },
    "APIItem": {"properties": {"id": {"$ref": "#/$defs/ID"}, "prefix": {"$ref": "#/$defs/ID"}}},
    "MCPToolItem": {"properties": {"id": {"$ref": "#/$defs/ID"}}},
    "IDItem": {"properties": {"id": {"$ref": "#/$defs/ID"}}},
    "ID": {"type": "string", "pattern": "^[a-z0-9][a-z0-9_-]{0,31}$"}
  }
}`)
	tr.writeString("extensions/alpha/assistant/instructions.md", "# Hi")
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1, "id": "alpha", "name": "Alpha", "version": "1.0.0",
		"runtime": map[string]any{"command": "bin/alpha"},
		"contributes": map[string]any{
			"assistant": []any{map[string]any{"id": "a", "instructions": "assistant/instructions.md"}},
			"api":       []any{map[string]any{"id": "alpha", "prefix": "alpha"}},
			"shortcuts": []any{map[string]any{"id": "s1"}},
		},
	})
	findings := rcCheckContract(tr.root)
	rcAssertNoFindings(t, findings)
}
