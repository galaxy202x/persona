// Package manifests holds the cross-extension platform contract gate.
//
// config_contract_test.go adds the "phase two" contracts that only the whole repository can satisfy:
//
//  1. Go module layering for extensions/**/go.mod: no require/replace may couple an extension to the
//     hub's internal server module, and every local replace target must stay inside the repository root,
//     with no duplicate replace for the same module.
//  2. Configuration and credential schema depth: required keys, JSON Schema keyword sanity, default/type,
//     range/length/enum agreement, no default key at all on an x-secret entry list or a top-level secrets
//     declaration (even an empty value), unique secret names and strict duplicate-key detection
//     (encoding/json silently keeps the last value). Per-property "secret" and format "secret" are not legal
//     form keywords, so credentials are declared through x-secret or the top-level secrets array rather than
//     those dead markers.
//  3. Shipped skill assets: every contributes.skills[].dir that comes from the package stays inside its
//     extension directory, contains a non-empty SKILL.md and a valid name/description frontmatter. Skills
//     declared with source "data" are written into the extension's data directory at runtime and are
//     therefore not checked against the package tree.
//
// Every check is a pure function of the repository root so the same code guards nwverse/persona itself and
// runs on synthetic trees under t.TempDir(). The file never imports golang.org/x/mod: the tools module has no
// such dependency and adding one would drift tools/go.mod, so the small go.mod grammar is parsed here in the
// same line-oriented style as ecosystem_invariants_test.go.
package manifests

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// ccFinding is one broken configuration-contract invariant. Rule is a stable machine-readable id; Path is
// repository-relative when the violation belongs to one file; Detail explains what was found.
type ccFinding struct {
	Rule   string `json:"rule"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail"`
}

func (f ccFinding) String() string {
	if f.Path == "" {
		return f.Rule + ": " + f.Detail
	}
	return f.Rule + ": " + f.Path + ": " + f.Detail
}

// ccRepoRoot resolves the repository root from the test process working directory. go test runs with the
// package directory as its working directory regardless of -trimpath, whereas runtime.Caller(0) is rewritten
// to a module path under -trimpath and must not be used for root resolution.
func ccRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	return root
}

// ccCheckContract runs every phase-two contract against the repository at root. It only reads files.
func ccCheckContract(root string) []ccFinding {
	root = filepath.Clean(root)
	var findings []ccFinding
	findings = append(findings, ccCheckGoModuleBoundaries(root)...)
	findings = append(findings, ccCheckConfigurationContracts(root)...)
	findings = append(findings, ccCheckSkillAssets(root)...)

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

// ---------------------------------------------------------------------------
// Discovery
// ---------------------------------------------------------------------------

// ccManifestPaths returns every extensions/<id>/persona-extension.json path, sorted.
func ccManifestPaths(root string) []string {
	paths, err := filepath.Glob(filepath.Join(root, "extensions", "*", "persona-extension.json"))
	if err != nil {
		return nil
	}
	sort.Strings(paths)
	return paths
}

// ccGoModPaths returns every go.mod below extensions/, sorted.
func ccGoModPaths(root string) []string {
	var paths []string
	extensionsDir := filepath.Join(root, "extensions")
	_ = filepath.WalkDir(extensionsDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if d.Name() == "go.mod" {
			paths = append(paths, path)
		}
		return nil
	})
	sort.Strings(paths)
	return paths
}

// ccRel returns the slash-separated path of path relative to root, falling back to the cleaned path.
func ccRel(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return filepath.ToSlash(filepath.Clean(path))
	}
	return filepath.ToSlash(rel)
}

var ccWindowsDrivePattern = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

func ccIsAbsoluteTarget(target string) bool {
	if strings.HasPrefix(target, "/") || strings.HasPrefix(target, `\`) {
		return true
	}
	return ccWindowsDrivePattern.MatchString(target)
}

// ---------------------------------------------------------------------------
// Group 1: Go module cross-layer architecture boundary
// ---------------------------------------------------------------------------

const ccServerModule = "github.com/nwverse/persona/server"

// ccIsServerModule reports whether module is the hub server module or one of its subpackages.
func ccIsServerModule(module string) bool {
	return module == ccServerModule || strings.HasPrefix(module, ccServerModule+"/")
}

type ccReplaceDirective struct {
	old        string
	oldVersion string // optional left-hand version, e.g. "v1.2.3" in "old v1.2.3 => target"
	target     string // first token of the replacement target: module path or local path
}

type ccGoMod struct {
	module  string
	require map[string]bool
	replace []ccReplaceDirective
}

// ccParseGoMod parses the subset of go.mod the boundary gate needs: module, single-line and parenthesized
// require/replace directives. Comments are stripped the same way the Go grammar allows trailing comments.
func ccParseGoMod(data []byte) ccGoMod {
	mod := ccGoMod{require: map[string]bool{}}
	inRequire, inReplace := false, false
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		switch {
		case line == "require (":
			inRequire, inReplace = true, false
		case line == "replace (":
			inReplace, inRequire = true, false
		case line == ")":
			inRequire, inReplace = false, false
		case strings.HasPrefix(line, "module "):
			mod.module = strings.TrimSpace(strings.TrimPrefix(line, "module "))
		case strings.HasPrefix(line, "require "):
			if fields := strings.Fields(strings.TrimPrefix(line, "require ")); len(fields) > 0 {
				mod.require[fields[0]] = true
			}
		case strings.HasPrefix(line, "replace "):
			if directive, ok := ccParseReplace(strings.TrimPrefix(line, "replace ")); ok {
				mod.replace = append(mod.replace, directive)
			}
		case inRequire:
			if fields := strings.Fields(line); len(fields) > 0 {
				mod.require[fields[0]] = true
			}
		case inReplace && strings.Contains(line, "=>"):
			if directive, ok := ccParseReplace(line); ok {
				mod.replace = append(mod.replace, directive)
			}
		}
	}
	return mod
}

func ccParseReplace(line string) (ccReplaceDirective, bool) {
	left, right, ok := strings.Cut(line, "=>")
	if !ok {
		return ccReplaceDirective{}, false
	}
	leftFields := strings.Fields(strings.TrimSpace(left))
	rightFields := strings.Fields(strings.TrimSpace(right))
	if len(leftFields) == 0 || len(rightFields) == 0 {
		return ccReplaceDirective{}, false
	}
	directive := ccReplaceDirective{old: leftFields[0], target: rightFields[0]}
	if len(leftFields) >= 2 {
		directive.oldVersion = leftFields[1]
	}
	return directive, true
}

// ccIsLocalPathTarget reports whether a replace target is a filesystem path rather than a module version.
func ccIsLocalPathTarget(target string) bool {
	if ccIsAbsoluteTarget(target) {
		return true
	}
	return strings.HasPrefix(target, ".")
}

// ccCheckGoModuleBoundaries walks extensions/**/go.mod and enforces the layering and local-replace boundary.
func ccCheckGoModuleBoundaries(root string) []ccFinding {
	var findings []ccFinding
	for _, path := range ccGoModPaths(root) {
		raw, err := os.ReadFile(path)
		relPath := ccRel(root, path)
		if err != nil {
			findings = append(findings, ccFinding{Rule: "gomod_unreadable", Path: relPath, Detail: err.Error()})
			continue
		}
		mod := ccParseGoMod(raw)
		modDir := filepath.Dir(path)

		for dep := range mod.require {
			if ccIsServerModule(dep) {
				findings = append(findings, ccFinding{
					Rule:   "gomod_server_dependency",
					Path:   relPath,
					Detail: "extension module requires the hub server package " + dep + "; extensions must depend only on the public SDK and pluginkit",
				})
			}
		}

		// Go allows replacing different versions of one module separately, so the dedup key includes
		// the explicit left-hand version when present. An unversioned directive ("old") replaces every
		// version and is its own key.
		targets := map[string][]string{}
		for _, directive := range mod.replace {
			key := directive.old
			if directive.oldVersion != "" {
				key = directive.old + " " + directive.oldVersion
			}
			targets[key] = append(targets[key], directive.target)

			if ccIsServerModule(directive.old) {
				findings = append(findings, ccFinding{
					Rule:   "gomod_server_dependency",
					Path:   relPath,
					Detail: "replace directive names the hub server module " + directive.old + "; extensions must not couple to internal server packages",
				})
			}
			if !ccIsLocalPathTarget(directive.target) {
				// A module-path target can itself name the server module.
				if ccIsServerModule(directive.target) {
					findings = append(findings, ccFinding{
						Rule:   "gomod_server_dependency",
						Path:   relPath,
						Detail: "replace " + directive.old + " targets the hub server module " + directive.target,
					})
				}
				continue
			}

			if ccIsAbsoluteTarget(directive.target) {
				findings = append(findings, ccFinding{
					Rule:   "gomod_replace_escape",
					Path:   relPath,
					Detail: "replace " + directive.old + " uses an absolute host path outside the repository: " + directive.target,
				})
				continue
			}

			resolved := filepath.Clean(filepath.Join(modDir, filepath.FromSlash(directive.target)))
			rel, relErr := filepath.Rel(root, resolved)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				findings = append(findings, ccFinding{
					Rule:   "gomod_replace_escape",
					Path:   relPath,
					Detail: "replace " + directive.old + " => " + directive.target + " escapes the repository root",
				})
				continue
			}
			// Even an in-root local target must never reach the hub's internal server module.
			if rel == "server" || strings.HasPrefix(rel, "server"+string(filepath.Separator)) {
				findings = append(findings, ccFinding{
					Rule:   "gomod_server_dependency",
					Path:   relPath,
					Detail: "replace " + directive.old + " => " + directive.target + " resolves into the hub server module",
				})
			}
		}

		for key, seen := range targets {
			if len(seen) > 1 {
				findings = append(findings, ccFinding{
					Rule:   "gomod_replace_duplicate",
					Path:   relPath,
					Detail: fmt.Sprintf("replace %s is declared %d times with conflicting targets (%s); each module version may have one replace", key, len(seen), strings.Join(seen, ", ")),
				})
			}
		}
	}
	return findings
}

// ---------------------------------------------------------------------------
// Group 2: configuration and credential schema depth
// ---------------------------------------------------------------------------

var ccValidSchemaTypes = map[string]bool{
	"string": true, "number": true, "integer": true, "boolean": true, "array": true, "object": true,
}

// ccCheckConfigurationContracts validates every manifest's configuration schema and top-level secrets.
func ccCheckConfigurationContracts(root string) []ccFinding {
	var findings []ccFinding
	for _, path := range ccManifestPaths(root) {
		raw, err := os.ReadFile(path)
		relPath := ccRel(root, path)
		if err != nil {
			findings = append(findings, ccFinding{Rule: "manifest_unreadable", Path: relPath, Detail: err.Error()})
			continue
		}

		// Duplicate object keys inside configuration are invisible to encoding/json (last wins), so scan
		// the raw tokens before decoding.
		for _, pointer := range ccDuplicateConfigKeys(raw) {
			findings = append(findings, ccFinding{
				Rule:   "json_duplicate_key",
				Path:   relPath,
				Detail: "configuration object repeats key at " + pointer,
			})
		}

		var doc map[string]any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&doc); err != nil {
			findings = append(findings, ccFinding{Rule: "manifest_invalid_json", Path: relPath, Detail: err.Error()})
			continue
		}

		if cfg, ok := doc["configuration"].(map[string]any); ok {
			findings = append(findings, ccCheckSchemaNode(cfg, "configuration", relPath)...)
		}
		findings = append(findings, ccCheckSecrets(doc["secrets"], relPath)...)
	}
	return findings
}

// ccCheckSchemaNode validates required/property consistency at one object-schema node and descends into its
// properties and array items. Every named property (including flat object-list entry fields under items.properties)
// is checked by ccCheckProperty.
func ccCheckSchemaNode(node map[string]any, loc, relPath string) []ccFinding {
	var findings []ccFinding

	props, _ := node["properties"].(map[string]any)
	if required, ok := node["required"].([]any); ok {
		for _, key := range required {
			name, ok := key.(string)
			if !ok {
				continue
			}
			if _, present := props[name]; !present {
				findings = append(findings, ccFinding{
					Rule:   "config_required_missing",
					Path:   relPath,
					Detail: loc + ".required names " + name + ", which is not in " + loc + ".properties",
				})
			}
		}
	}
	for name, rawSchema := range props {
		schema, ok := rawSchema.(map[string]any)
		if !ok {
			findings = append(findings, ccFinding{
				Rule:   "config_type_invalid",
				Path:   relPath,
				Detail: fmt.Sprintf("%s.%s must be a JSON Schema object", loc, name),
			})
			continue
		}
		fieldLoc := loc + "." + name
		findings = append(findings, ccCheckProperty(name, schema, fieldLoc, relPath)...)
		findings = append(findings, ccCheckSchemaNode(schema, fieldLoc, relPath)...)
	}

	if items, ok := node["items"].(map[string]any); ok {
		findings = append(findings, ccCheckSchemaNode(items, loc+"[]", relPath)...)
	}
	return findings
}

// ccCheckProperty validates the keywords declared on one property schema.
func ccCheckProperty(name string, schema map[string]any, loc, relPath string) []ccFinding {
	var findings []ccFinding
	detail := func(rule, msg string) ccFinding {
		return ccFinding{Rule: rule, Path: relPath, Detail: loc + ": " + msg}
	}

	types := ccSchemaTypes(schema["type"])
	if rawType, declared := schema["type"]; declared {
		if _, isString := rawType.(string); !isString {
			if list, isList := rawType.([]any); !isList {
				findings = append(findings, detail("config_type_invalid", "type must be a string or a list of strings"))
			} else {
				for _, item := range list {
					t, ok := item.(string)
					if !ok || !ccValidSchemaTypes[t] {
						findings = append(findings, detail("config_type_invalid", fmt.Sprintf("unsupported JSON Schema type %v", item)))
					}
				}
			}
		} else if len(types) == 0 || !ccValidSchemaTypes[types[0]] {
			findings = append(findings, detail("config_type_invalid", fmt.Sprintf("unsupported JSON Schema type %q", types[0])))
		}
	}

	// Bounds ordering.
	if minimum, minOK := ccRat(schema["minimum"]); minOK {
		if maximum, maxOK := ccRat(schema["maximum"]); maxOK && minimum.Cmp(maximum) > 0 {
			findings = append(findings, detail("config_bound_order", fmt.Sprintf("minimum %s is greater than maximum %s", minimum.RatString(), maximum.RatString())))
		}
	}
	// Integer length/count keywords must be non-negative integral values that fit int64. A non-integer or
	// overflowing value is a schema error rather than silently skipping the comparison.
	minLength, minLengthPresent, minLengthValid := ccIntBound(schema, "minLength")
	maxLength, maxLengthPresent, maxLengthValid := ccIntBound(schema, "maxLength")
	if minLengthPresent && !minLengthValid {
		findings = append(findings, detail("config_length_invalid", "minLength must be a non-negative integer within int64 range"))
	}
	if maxLengthPresent && !maxLengthValid {
		findings = append(findings, detail("config_length_invalid", "maxLength must be a non-negative integer within int64 range"))
	}
	if maxLengthPresent && maxLengthValid && maxLength <= 0 {
		findings = append(findings, detail("config_length_invalid", fmt.Sprintf("maxLength must be > 0, got %d", maxLength)))
	}
	if minLengthPresent && minLengthValid && maxLengthPresent && maxLengthValid && minLength > maxLength {
		findings = append(findings, detail("config_length_order", fmt.Sprintf("minLength %d is greater than maxLength %d", minLength, maxLength)))
	}

	minItems, minItemsPresent, minItemsValid := ccIntBound(schema, "minItems")
	maxItems, maxItemsPresent, maxItemsValid := ccIntBound(schema, "maxItems")
	if minItemsPresent && !minItemsValid {
		findings = append(findings, detail("config_items_invalid", "minItems must be a non-negative integer within int64 range"))
	}
	if maxItemsPresent && !maxItemsValid {
		findings = append(findings, detail("config_items_invalid", "maxItems must be a non-negative integer within int64 range"))
	}
	if minItemsPresent && minItemsValid && maxItemsPresent && maxItemsValid && minItems > maxItems {
		findings = append(findings, detail("config_items_order", fmt.Sprintf("minItems %d is greater than maxItems %d", minItems, maxItems)))
	}

	// Enum must be a non-empty list without duplicate values.
	if rawEnum, declared := schema["enum"]; declared {
		enum, ok := rawEnum.([]any)
		if !ok || len(enum) == 0 {
			findings = append(findings, detail("config_enum_empty", "enum must be a non-empty array"))
		} else {
			seen := map[string]bool{}
			for _, value := range enum {
				key := ccEnumKey(value)
				if seen[key] {
					findings = append(findings, detail("config_enum_duplicate", "enum repeats value "+ccEnumPreview(value)))
				}
				seen[key] = true
			}
		}
	}

	// A write-only credential lives in a top-level secrets declaration or an x-secret entry list.
	// Neither form may ship a non-empty default; the value must only be supplied by the user.
	findings = append(findings, ccCheckSecretEntryDefaults(schema, loc, relPath)...)

	rawDefault, hasDefault := schema["default"]
	if !hasDefault {
		return findings
	}

	// Default must agree with the declared type.
	if len(types) > 0 && !ccDefaultMatchesType(rawDefault, types) {
		findings = append(findings, detail("config_default_type", fmt.Sprintf("default %s does not match type %s", ccValuePreview(rawDefault), strings.Join(types, "|"))))
		return findings
	}

	// Default must be one of the enum choices.
	if enum, ok := schema["enum"].([]any); ok && len(enum) > 0 && !ccEnumContains(enum, rawDefault) {
		findings = append(findings, detail("config_default_enum", "default "+ccValuePreview(rawDefault)+" is not in enum"))
	}

	// Numeric default must satisfy the inclusive bounds.
	if ccTypesInclude(types, "integer") || ccTypesInclude(types, "number") {
		if value, ok := ccRat(rawDefault); ok {
			if minimum, ok := ccRat(schema["minimum"]); ok && value.Cmp(minimum) < 0 {
				findings = append(findings, detail("config_default_range", "default "+value.RatString()+" is below minimum "+minimum.RatString()))
			}
			if maximum, ok := ccRat(schema["maximum"]); ok && value.Cmp(maximum) > 0 {
				findings = append(findings, detail("config_default_range", "default "+value.RatString()+" is above maximum "+maximum.RatString()))
			}
		}
	}

	// String default must satisfy the length bounds; length is UTF-8 runes, matching sdk/go wire and the
	// hub's jsonsubset validator.
	if ccTypesInclude(types, "string") {
		if value, ok := rawDefault.(string); ok {
			n := int64(utf8.RuneCountInString(value))
			if minLengthPresent && minLengthValid && n < minLength {
				findings = append(findings, detail("config_default_length", fmt.Sprintf("default length %d is below minLength %d", n, minLength)))
			}
			if maxLengthPresent && maxLengthValid && n > maxLength {
				findings = append(findings, detail("config_default_length", fmt.Sprintf("default length %d exceeds maxLength %d", n, maxLength)))
			}
		}
	}
	return findings
}

func ccSchemaTypes(raw any) []string {
	switch value := raw.(type) {
	case string:
		return []string{value}
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if t, ok := item.(string); ok {
				out = append(out, t)
			}
		}
		return out
	}
	return nil
}

func ccTypesInclude(types []string, want string) bool {
	for _, t := range types {
		if t == want {
			return true
		}
	}
	return false
}

// ccCheckSecretEntryDefaults enforces the real settings-form contract for x-secret entry lists
// (docs/extensions/extensions.md "Configuration: the form subset" and server/internal/extension/schema_entries.go):
// the list, its item schema and each entry field are write-only credentials and must not declare a default
// key at all, even when the value is empty ("", [], {} or null).
func ccCheckSecretEntryDefaults(schema map[string]any, loc, relPath string) []ccFinding {
	if _, marked := schema["x-secret"]; !marked {
		return nil
	}
	var findings []ccFinding
	report := func(at, detail string) {
		findings = append(findings, ccFinding{Rule: "config_secret_default", Path: relPath, Detail: at + ": " + detail})
	}
	if _, present := schema["default"]; present {
		report(loc, "x-secret entry list must not declare a default key; entry secrets are write-only")
	}
	items, _ := schema["items"].(map[string]any)
	if items == nil {
		return findings
	}
	if _, present := items["default"]; present {
		report(loc+"[]", "x-secret entry must not declare a default key; entry secrets are write-only")
	}
	if props, ok := items["properties"].(map[string]any); ok {
		for name, rawField := range props {
			field, ok := rawField.(map[string]any)
			if !ok {
				continue
			}
			if _, present := field["default"]; present {
				report(loc+"."+name, "x-secret entry field must not declare a default key; entry secrets are write-only")
			}
		}
	}
	return findings
}

func ccDefaultMatchesType(value any, types []string) bool {
	for _, t := range types {
		if ccValueMatchesType(value, t) {
			return true
		}
	}
	return false
}

func ccValueMatchesType(value any, typ string) bool {
	switch typ {
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "integer":
		number, ok := value.(json.Number)
		if !ok {
			return false
		}
		rat, ok := ccRat(number)
		return ok && rat.IsInt()
	case "number":
		_, ok := ccRat(value)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "object":
		_, ok := value.(map[string]any)
		return ok
	}
	return false
}

func ccEnumContains(enum []any, value any) bool {
	for _, candidate := range enum {
		if ccJSONEqual(candidate, value) {
			return true
		}
	}
	return false
}

// ccJSONEqual compares decoded JSON values with numeric equivalence: 1 and 1.0 are the same enum choice,
// matching the hub's jsonsubset comparison while booleans never equal numbers.
func ccJSONEqual(a, b any) bool {
	if ar, aOK := ccRat(a); aOK {
		if br, bOK := ccRat(b); bOK {
			return ar.Cmp(br) == 0
		}
		return false
	}
	switch av := a.(type) {
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case nil:
		return b == nil
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !ccJSONEqual(av[i], bv[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for k, v := range av {
			other, present := bv[k]
			if !present || !ccJSONEqual(v, other) {
				return false
			}
		}
		return true
	}
	return false
}

func ccEnumKey(value any) string {
	if rat, ok := ccRat(value); ok {
		return "number:" + rat.RatString()
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(encoded)
}

func ccEnumPreview(value any) string {
	if rat, ok := ccRat(value); ok {
		return rat.RatString()
	}
	b, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(b)
}

func ccValuePreview(value any) string {
	if number, ok := value.(json.Number); ok {
		return number.String()
	}
	b, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(b)
}

// ccRat parses a schema number (decoded with UseNumber) into an exact rational.
func ccRat(value any) (*big.Rat, bool) {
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

// ccIntBound parses a non-negative integer JSON keyword that must fit int64. present reports whether the key
// exists; valid reports whether its value is an integral, non-negative int64. An absent key is present=false.
func ccIntBound(schema map[string]any, key string) (value int64, present bool, valid bool) {
	raw, exists := schema[key]
	if !exists {
		return 0, false, true
	}
	rat, ok := ccRat(raw)
	if !ok || !rat.IsInt() {
		return 0, true, false
	}
	num := rat.Num()
	if num.Sign() < 0 || !num.IsInt64() {
		return 0, true, false
	}
	return num.Int64(), true, true
}

// ccCheckSecrets validates the top-level secrets declaration. The repository's real shape is an array of
// objects with a "name" key; the object-map shape is accepted defensively for manifests that use it. A secret
// declaration is write-only metadata and must not declare a default key at all, even empty.
func ccCheckSecrets(raw any, relPath string) []ccFinding {
	var findings []ccFinding
	checkDefault := func(at string, spec map[string]any) {
		if _, present := spec["default"]; present {
			findings = append(findings, ccFinding{
				Rule:   "config_secret_default",
				Path:   relPath,
				Detail: at + " must not declare a default key; top-level secrets are write-only and never ship a value",
			})
		}
	}
	switch secrets := raw.(type) {
	case []any:
		seen := map[string]bool{}
		for index, item := range secrets {
			spec, ok := item.(map[string]any)
			if !ok {
				findings = append(findings, ccFinding{
					Rule:   "secret_item_invalid",
					Path:   relPath,
					Detail: fmt.Sprintf("secrets[%d] must be an object with a name", index),
				})
				continue
			}
			name, _ := spec["name"].(string)
			at := fmt.Sprintf("secrets[%d]", index)
			if name != "" {
				at = "secrets." + name
			}
			checkDefault(at, spec)
			if name == "" {
				findings = append(findings, ccFinding{
					Rule:   "secret_name_empty",
					Path:   relPath,
					Detail: fmt.Sprintf("secrets[%d] has an empty or missing name", index),
				})
				continue
			}
			if seen[name] {
				findings = append(findings, ccFinding{
					Rule:   "secret_name_duplicate",
					Path:   relPath,
					Detail: "secret name " + name + " is declared more than once",
				})
			}
			seen[name] = true
		}
	case map[string]any:
		for name, rawSpec := range secrets {
			if name == "" {
				findings = append(findings, ccFinding{
					Rule:   "secret_name_empty",
					Path:   relPath,
					Detail: "secrets object has an empty key",
				})
			}
			if spec, ok := rawSpec.(map[string]any); ok {
				checkDefault("secrets."+name, spec)
			}
		}
	}
	return findings
}

// ccDuplicateConfigKeys walks the raw JSON tokens and returns JSON pointers to duplicate keys that live under
// configuration (including a duplicated top-level "configuration" key).
func ccDuplicateConfigKeys(raw []byte) []string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var duplicates []string

	var walk func(prefix string)
	walk = func(prefix string) {
		token, err := decoder.Token()
		if err != nil {
			return
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return
				}
				key, _ := keyToken.(string)
				pointer := prefix + "/" + ccJSONPointerEscape(key)
				if seen[key] && ccKeyIsInConfiguration(prefix, key) {
					duplicates = append(duplicates, pointer)
				}
				seen[key] = true
				walk(pointer)
			}
			_, _ = decoder.Token() // consume the closing '}'
		case '[':
			index := 0
			for decoder.More() {
				walk(prefix + "/" + strconv.Itoa(index))
				index++
			}
			_, _ = decoder.Token() // consume the closing ']'
		}
	}
	walk("")
	return duplicates
}

func ccKeyIsInConfiguration(prefix, key string) bool {
	if prefix == "" {
		return key == "configuration"
	}
	return prefix == "/configuration" || strings.HasPrefix(prefix, "/configuration/")
}

func ccJSONPointerEscape(key string) string {
	key = strings.ReplaceAll(key, "~", "~0")
	key = strings.ReplaceAll(key, "/", "~1")
	return key
}

// ---------------------------------------------------------------------------
// Group 3: packaged skill asset containment and frontmatter
// ---------------------------------------------------------------------------

// ccCheckSkillAssets validates contributes.skills package directories.
func ccCheckSkillAssets(root string) []ccFinding {
	var findings []ccFinding
	extensionsDir := filepath.Join(root, "extensions")

	for _, path := range ccManifestPaths(root) {
		raw, err := os.ReadFile(path)
		relPath := ccRel(root, path)
		if err != nil {
			findings = append(findings, ccFinding{Rule: "manifest_unreadable", Path: relPath, Detail: err.Error()})
			continue
		}
		var doc map[string]any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&doc); err != nil {
			continue // reported by the configuration group
		}
		contributes, _ := doc["contributes"].(map[string]any)
		skills, _ := contributes["skills"].([]any)
		if len(skills) == 0 {
			continue
		}
		extName := filepath.Base(filepath.Dir(path))
		extDir := filepath.Join(extensionsDir, extName)

		for index, rawItem := range skills {
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			// Source-data skills are generated in the extension's data directory, not shipped in the package.
			if source, _ := item["source"].(string); source == "data" {
				continue
			}
			dir, _ := item["dir"].(string)
			loc := fmt.Sprintf("contributes.skills[%d].dir", index)
			if dir == "" {
				findings = append(findings, ccFinding{
					Rule:   "skill_dir_missing",
					Path:   relPath,
					Detail: loc + " must name a package directory",
				})
				continue
			}
			findings = append(findings, ccCheckOneSkill(root, extensionsDir, extName, extDir, dir, loc, relPath)...)
		}
	}
	return findings
}

// ccCheckOneSkill validates a single package skill directory.
func ccCheckOneSkill(root, extensionsDir, extName, extDir, dir, loc, relPath string) []ccFinding {
	var findings []ccFinding
	report := func(rule, detail string) ccFinding {
		return ccFinding{Rule: rule, Path: relPath, Detail: loc + " " + detail}
	}

	if strings.Contains(dir, "\\") || ccIsAbsoluteTarget(dir) {
		findings = append(findings, report("skill_path_absolute", "must be a relative path inside the extension: "+dir))
		return findings
	}
	segments := strings.Split(dir, "/")
	for _, seg := range segments {
		if seg == "" || seg == ".." {
			findings = append(findings, report("skill_path_traversal", "path contains an empty or '..' segment: "+dir))
			return findings
		}
	}

	// Explicit containment after Clean/Rel, independent of the segment walk below.
	targetAbs := filepath.Join(extDir, filepath.FromSlash(dir))
	rel, err := filepath.Rel(extDir, filepath.Clean(targetAbs))
	if err != nil || rel == ".." || strings.HasPrefix(filepath.ToSlash(rel), "../") {
		findings = append(findings, report("skill_path_escape", "resolves outside the extension directory: "+dir))
		return findings
	}

	// Lstat every segment from extensions/ down; Lstat never follows a symlink.
	current := extensionsDir
	var dirInfo os.FileInfo
	missing := false
	symlinkAt := ""
	for _, seg := range append([]string{extName}, segments...) {
		current = filepath.Join(current, seg)
		info, statErr := os.Lstat(current)
		if statErr != nil {
			findings = append(findings, report("skill_dir_missing", "directory is missing: "+ccRel(root, current)))
			missing = true
			break
		}
		if info.Mode()&os.ModeSymlink != 0 {
			symlinkAt = ccRel(root, current)
			break
		}
		dirInfo = info
	}
	if missing {
		return findings
	}
	if symlinkAt != "" {
		findings = append(findings, report("skill_symlink", "path contains a symlink segment "+symlinkAt+"; packages must not link outside themselves"))
		return findings
	}
	if dirInfo == nil || !dirInfo.IsDir() {
		findings = append(findings, report("skill_not_directory", "skill path must be a directory: "+dir))
		return findings
	}

	skillFile := filepath.Join(current, "SKILL.md")
	fileInfo, statErr := os.Lstat(skillFile)
	if statErr != nil {
		findings = append(findings, report("skill_file_missing", "SKILL.md is missing under "+dir))
		return findings
	}
	if fileInfo.Mode()&os.ModeSymlink != 0 {
		findings = append(findings, report("skill_symlink", "SKILL.md is a symlink; packages must not link outside themselves"))
		return findings
	}
	if !fileInfo.Mode().IsRegular() {
		findings = append(findings, report("skill_file_invalid", "SKILL.md must be a regular file"))
		return findings
	}
	if fileInfo.Size() <= 0 {
		findings = append(findings, report("skill_file_empty", "SKILL.md is empty"))
		return findings
	}

	data, readErr := os.ReadFile(skillFile)
	if readErr != nil {
		findings = append(findings, report("skill_file_unreadable", readErr.Error()))
		return findings
	}
	for _, f := range ccValidateFrontmatter(data) {
		findings = append(findings, report(f.Rule, f.Detail))
	}
	return findings
}

// ccValidateFrontmatter checks the required opening/closing fences and non-empty name/description fields.
func ccValidateFrontmatter(data []byte) []ccFinding {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return []ccFinding{{Rule: "skill_frontmatter", Detail: "SKILL.md must begin with a --- YAML frontmatter fence"}}
	}
	closeIndex := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			closeIndex = i
			break
		}
	}
	if closeIndex < 0 {
		return []ccFinding{{Rule: "skill_frontmatter", Detail: "SKILL.md frontmatter is missing its closing --- fence"}}
	}
	headerLines := lines[1:closeIndex]

	var findings []ccFinding
	if !ccHeaderHasValue(headerLines, "name") {
		findings = append(findings, ccFinding{Rule: "skill_name_missing", Detail: "frontmatter must contain a non-empty name field"})
	}
	if !ccHeaderHasValue(headerLines, "description") {
		findings = append(findings, ccFinding{Rule: "skill_description_missing", Detail: "frontmatter must contain a non-empty description field"})
	}
	return findings
}

// ccHeaderHasValue reports whether a top-level YAML key has a non-empty scalar or block-scalar value.
func ccHeaderHasValue(lines []string, key string) bool {
	prefix := key + ":"
	for i, line := range lines {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue // nested line; top-level keys start at column 0
		}
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		// Block scalar indicators (| or >, with optional chomping/indentation suffixes) must be handled
		// before the non-empty scalar shortcut: "|" itself is non-empty but carries no value without
		// an indented body.
		if strings.HasPrefix(value, "|") || strings.HasPrefix(value, ">") {
			for _, next := range lines[i+1:] {
				if strings.TrimSpace(next) == "" {
					continue
				}
				if !strings.HasPrefix(next, " ") && !strings.HasPrefix(next, "\t") {
					break // next top-level key with no block body
				}
				if strings.TrimSpace(next) != "" {
					return true
				}
			}
			return false
		}
		if value != "" {
			return strings.TrimSpace(ccUnquoteScalar(value)) != ""
		}
		return false
	}
	return false
}

func ccUnquoteScalar(value string) string {
	if len(value) >= 2 {
		if (value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'') {
			return value[1 : len(value)-1]
		}
	}
	return value
}

// ---------------------------------------------------------------------------
// Real repository gate
// ---------------------------------------------------------------------------

// ccMinManifestCount and ccMinGoModCount pin the ecosystem size at the time the gate was introduced. The
// lower bound fails if the whole extension ecosystem silently shrinks; exact directory reconciliation below
// additionally proves the discovery helpers see every on-disk module, so neither a glob nor a walker blind
// spot can hide extensions.
const (
	ccMinManifestCount = 146
	ccMinGoModCount    = 121
)

// TestConfigContractAcrossRepository scans the actual nwverse/persona tree and must stay fully green.
func TestConfigContractAcrossRepository(t *testing.T) {
	root := ccRepoRoot(t)

	manifestPaths := ccManifestPaths(root)
	modPaths := ccGoModPaths(root)
	if len(manifestPaths) < ccMinManifestCount {
		t.Fatalf("expected >= %d extensions with persona-extension.json under %s, found %d", ccMinManifestCount, root, len(manifestPaths))
	}
	if len(modPaths) < ccMinGoModCount {
		t.Fatalf("expected >= %d extensions/**/go.mod under %s, found %d", ccMinGoModCount, root, len(modPaths))
	}
	t.Logf("scanned %d manifests and %d go.mod files under %s", len(manifestPaths), len(modPaths), root)

	// Independent reconciliation: enumerate the directories/read directories directly rather than through
	// the glob and WalkDir helpers under test, and require the exact same set.
	actualManifests := ccIndependentlyListManifests(root)
	actualMods := ccIndependentlyListGoMods(root)
	ccAssertSameRelSet(t, "persona-extension.json discovery", ccRelSet(root, manifestPaths), actualManifests)
	ccAssertSameRelSet(t, "go.mod discovery", ccRelSet(root, modPaths), actualMods)

	findings := ccCheckContract(root)
	for _, f := range findings {
		t.Errorf("%s", f)
	}
}

// ccRelSet converts absolute discovered paths into a slash-separated repository-relative set.
func ccRelSet(root string, paths []string) map[string]bool {
	out := make(map[string]bool, len(paths))
	for _, p := range paths {
		out[ccRel(root, p)] = true
	}
	return out
}

// ccIndependentlyListManifests lists extensions/<id>/persona-extension.json by reading the extensions
// directory directly (one level), independent of filepath.Glob.
func ccIndependentlyListManifests(root string) map[string]bool {
	out := map[string]bool{}
	entries, err := os.ReadDir(filepath.Join(root, "extensions"))
	if err != nil {
		return out
	}
	for _, entry := range entries {
		dir := filepath.Join(root, "extensions", entry.Name())
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		manifest := filepath.Join(dir, "persona-extension.json")
		if _, err := os.Stat(manifest); err == nil {
			out[filepath.ToSlash(filepath.Join("extensions", entry.Name(), "persona-extension.json"))] = true
		}
	}
	return out
}

// ccIndependentlyListGoMods walks extensions with os.ReadDir recursively, independent of filepath.WalkDir.
func ccIndependentlyListGoMods(root string) map[string]bool {
	out := map[string]bool{}
	var walk func(dir string)
	walk = func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			full := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				walk(full)
				continue
			}
			if entry.Name() == "go.mod" {
				if rel, err := filepath.Rel(root, full); err == nil {
					out[filepath.ToSlash(rel)] = true
				}
			}
		}
	}
	walk(filepath.Join(root, "extensions"))
	return out
}

// ccAssertSameRelSet fails when the two sets differ, printing both directions.
func ccAssertSameRelSet(t *testing.T, label string, got map[string]bool, want map[string]bool) {
	t.Helper()
	var missing, extra []string
	for rel := range want {
		if !got[rel] {
			missing = append(missing, rel)
		}
	}
	for rel := range got {
		if !want[rel] {
			extra = append(extra, rel)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) != 0 || len(extra) != 0 {
		t.Fatalf("%s mismatch: helper missed %v; helper discovered unexpected %v", label, missing, extra)
	}
}

// ---------------------------------------------------------------------------
// Synthetic-tree helpers
// ---------------------------------------------------------------------------

type ccTree struct {
	t    *testing.T
	root string
}

func ccNewTree(t *testing.T) *ccTree {
	t.Helper()
	return &ccTree{t: t, root: t.TempDir()}
}

func (tr *ccTree) write(rel string, content []byte) {
	tr.t.Helper()
	full := filepath.Join(tr.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *ccTree) writeString(rel, content string) {
	tr.write(rel, []byte(content))
}

func (tr *ccTree) writeJSON(rel string, value any) {
	tr.t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		tr.t.Fatal(err)
	}
	tr.write(rel, data)
}

func (tr *ccTree) mkdir(rel string) {
	tr.t.Helper()
	if err := os.MkdirAll(filepath.Join(tr.root, filepath.FromSlash(rel)), 0o755); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *ccTree) symlink(rel, target string) {
	tr.t.Helper()
	full := filepath.Join(tr.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.Symlink(target, full); err != nil {
		tr.t.Skipf("symlinks unsupported: %v", err)
	}
}

func (tr *ccTree) manifest(ext string, manifest map[string]any) {
	tr.writeJSON("extensions/"+ext+"/persona-extension.json", manifest)
}

func (tr *ccTree) rawManifest(ext, raw string) {
	tr.writeString("extensions/"+ext+"/persona-extension.json", raw)
}

func (tr *ccTree) goMod(ext, body string) {
	tr.writeString("extensions/"+ext+"/go.mod", body)
}

func (tr *ccTree) skill(ext, dir, markdown string) {
	tr.writeString("extensions/"+ext+"/"+dir+"/SKILL.md", markdown)
}

const ccValidSkillMarkdown = `---
name: alpha-skill
description: A valid synthetic skill.
---

# Alpha

Body.
`

func ccValidManifest() map[string]any {
	return map[string]any{
		"manifest_version": 1,
		"id":               "alpha",
		"name":             "Alpha",
		"version":          "1.0.0",
		"configuration": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":  map[string]any{"type": "string", "default": "alpha", "maxLength": 40},
				"count": map[string]any{"type": "integer", "minimum": 1, "maximum": 10, "default": 3},
				"mode":  map[string]any{"type": "string", "enum": []any{"auto", "manual"}, "default": "auto"},
			},
			"required": []any{"name"},
		},
		"secrets": []any{
			map[string]any{"name": "api_key", "title": "API key"},
		},
		"contributes": map[string]any{
			"skills": []any{
				map[string]any{"id": "alpha-skill", "dir": "skills/alpha"},
			},
		},
	}
}

const ccValidGoMod = `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require github.com/nwverse/persona/sdk/go v0.0.0

replace github.com/nwverse/persona/sdk/go => ../../sdk/go
`

// ccNewValidTree builds a minimal repository whose three groups are all clean.
func ccNewValidTree(t *testing.T) *ccTree {
	t.Helper()
	tr := ccNewTree(t)
	tr.mkdir("sdk/go")
	tr.manifest("alpha", ccValidManifest())
	tr.goMod("alpha", ccValidGoMod)
	tr.skill("alpha", "skills/alpha", ccValidSkillMarkdown)
	return tr
}

func ccFindingsByRule(findings []ccFinding) map[string][]ccFinding {
	out := map[string][]ccFinding{}
	for _, f := range findings {
		out[f.Rule] = append(out[f.Rule], f)
	}
	return out
}

func ccAssertNoFindings(t *testing.T, findings []ccFinding) {
	t.Helper()
	if len(findings) != 0 {
		for _, f := range findings {
			t.Errorf("expected clean tree, got %s", f)
		}
	}
}

func ccAssertRule(t *testing.T, findings []ccFinding, rule string) {
	t.Helper()
	byRule := ccFindingsByRule(findings)
	if len(byRule[rule]) == 0 {
		var all []string
		for _, f := range findings {
			all = append(all, f.String())
		}
		t.Fatalf("expected rule %q; findings: %s", rule, strings.Join(all, " | "))
	}
}

// ---------------------------------------------------------------------------
// Go module boundary tests
// ---------------------------------------------------------------------------

func TestConfigContractGoModValidLocalReplace(t *testing.T) {
	tr := ccNewValidTree(t)
	ccAssertNoFindings(t, ccCheckGoModuleBoundaries(tr.root))
}

func TestConfigContractGoModServerRequire(t *testing.T) {
	tr := ccNewValidTree(t)
	tr.goMod("alpha", `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require github.com/nwverse/persona/server v0.0.0
`)
	ccAssertRule(t, ccCheckGoModuleBoundaries(tr.root), "gomod_server_dependency")
}

func TestConfigContractGoModServerSubpathRequire(t *testing.T) {
	tr := ccNewValidTree(t)
	tr.goMod("alpha", `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require github.com/nwverse/persona/server/internal/extmgr v0.0.0
`)
	ccAssertRule(t, ccCheckGoModuleBoundaries(tr.root), "gomod_server_dependency")
}

func TestConfigContractGoModServerReplaceModule(t *testing.T) {
	tr := ccNewValidTree(t)
	tr.goMod("alpha", `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

replace github.com/nwverse/persona/server => github.com/nwverse/persona/server v0.0.0
`)
	findings := ccCheckGoModuleBoundaries(tr.root)
	ccAssertRule(t, findings, "gomod_server_dependency")
}

func TestConfigContractGoModReplaceEscape(t *testing.T) {
	tr := ccNewValidTree(t)
	tr.goMod("alpha", `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require github.com/nwverse/persona/sdk/go v0.0.0

replace github.com/nwverse/persona/sdk/go => ../../../outside/sdk/go
`)
	ccAssertRule(t, ccCheckGoModuleBoundaries(tr.root), "gomod_replace_escape")
}

func TestConfigContractGoModAbsoluteReplace(t *testing.T) {
	tr := ccNewValidTree(t)
	tr.goMod("alpha", `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

replace github.com/nwverse/persona/sdk/go => /tmp/contract-gate-example/sdk/go
`)
	ccAssertRule(t, ccCheckGoModuleBoundaries(tr.root), "gomod_replace_escape")
}

func TestConfigContractGoModLocalServerPath(t *testing.T) {
	tr := ccNewValidTree(t)
	tr.mkdir("server")
	tr.goMod("alpha", `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

replace example.com/weird => ../../server/internal/extmgr
`)
	ccAssertRule(t, ccCheckGoModuleBoundaries(tr.root), "gomod_server_dependency")
}

func TestConfigContractGoModDuplicateReplace(t *testing.T) {
	tr := ccNewValidTree(t)
	tr.goMod("alpha", `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

replace github.com/nwverse/persona/sdk/go => ../../sdk/go
replace github.com/nwverse/persona/sdk/go => ../sdk/go
`)
	ccAssertRule(t, ccCheckGoModuleBoundaries(tr.root), "gomod_replace_duplicate")
}

func TestConfigContractGoModVersionedReplacesDifferentVersionsAllowed(t *testing.T) {
	// go.mod permits replacing two versions of the same module separately.
	tr := ccNewValidTree(t)
	tr.goMod("alpha", `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require github.com/nwverse/persona/sdk/go v0.0.0

replace github.com/nwverse/persona/sdk/go v1.0.0 => ../../sdk/go
replace github.com/nwverse/persona/sdk/go v1.1.0 => ../../sdk/go
`)
	findings := ccCheckGoModuleBoundaries(tr.root)
	if got := ccFindingsByRule(findings)["gomod_replace_duplicate"]; len(got) != 0 {
		t.Fatalf("different versions may be replaced separately, got %v", got)
	}
}

func TestConfigContractGoModSameVersionReplaceDuplicateBlocked(t *testing.T) {
	tr := ccNewValidTree(t)
	tr.goMod("alpha", `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

replace github.com/nwverse/persona/sdk/go v1.0.0 => ../../sdk/go
replace github.com/nwverse/persona/sdk/go v1.0.0 => ../../sdk/go
`)
	ccAssertRule(t, ccCheckGoModuleBoundaries(tr.root), "gomod_replace_duplicate")
}

func TestConfigContractGoModParentBlockRequireAndReplace(t *testing.T) {
	// Parenthesized blocks and versioned left-hand sides must parse.
	tr := ccNewValidTree(t)
	tr.goMod("alpha", `module github.com/nwverse/persona-extensions/extensions/alpha

go 1.27.1

require (
	github.com/nwverse/persona/sdk/go v0.0.0 // indirect
)

replace (
	github.com/nwverse/persona/sdk/go v0.0.0 => ../../sdk/go
)
`)
	ccAssertNoFindings(t, ccCheckGoModuleBoundaries(tr.root))
}

// ---------------------------------------------------------------------------
// Configuration schema tests
// ---------------------------------------------------------------------------

func TestConfigContractConfigValid(t *testing.T) {
	tr := ccNewValidTree(t)
	ccAssertNoFindings(t, ccCheckConfigurationContracts(tr.root))
}

func TestConfigContractRequiredMissing(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	cfg := manifest["configuration"].(map[string]any)
	props := cfg["properties"].(map[string]any)
	delete(props, "name")
	cfg["required"] = []any{"name"}
	tr.manifest("alpha", manifest)
	ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_required_missing")
}

func TestConfigContractRequiredWithoutProperties(t *testing.T) {
	tr := ccNewTree(t)
	tr.manifest("alpha", map[string]any{
		"manifest_version": 1,
		"id":               "alpha",
		"name":             "Alpha",
		"version":          "1.0.0",
		"configuration": map[string]any{
			"type":     "object",
			"required": []any{"token"},
		},
	})
	ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_required_missing")
}

func TestConfigContractInvalidType(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["configuration"] = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"bad": map[string]any{"type": "date-time"},
		},
	}
	tr.manifest("alpha", manifest)
	ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_type_invalid")
}

func TestConfigContractMinimumAboveMaximum(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["configuration"] = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"n": map[string]any{"type": "integer", "minimum": 10, "maximum": 1},
		},
	}
	tr.manifest("alpha", manifest)
	ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_bound_order")
}

func TestConfigContractLengthOrderAndBounds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		schema map[string]any
		rule   string
	}{
		{"min above max", map[string]any{"type": "string", "minLength": 10, "maxLength": 2}, "config_length_order"},
		{"max zero", map[string]any{"type": "string", "maxLength": 0}, "config_length_invalid"},
		{"min negative", map[string]any{"type": "string", "minLength": -1}, "config_length_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := ccNewTree(t)
			manifest := ccValidManifest()
			manifest["configuration"] = map[string]any{
				"type":       "object",
				"properties": map[string]any{"s": tc.schema},
			}
			tr.manifest("alpha", manifest)
			ccAssertRule(t, ccCheckConfigurationContracts(tr.root), tc.rule)
		})
	}
}

func TestConfigContractEnumEmpty(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["configuration"] = map[string]any{
		"type":       "object",
		"properties": map[string]any{"m": map[string]any{"type": "string", "enum": []any{}}},
	}
	tr.manifest("alpha", manifest)
	ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_enum_empty")
}

func TestConfigContractEnumDuplicate(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["configuration"] = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"m": map[string]any{"type": "string", "enum": []any{"a", "b", "a"}},
		},
	}
	tr.manifest("alpha", manifest)
	ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_enum_duplicate")
}

func TestConfigContractLengthBoundOverflowIsReported(t *testing.T) {
	// 2^63 is beyond int64: the bound must be reported as invalid instead of silently skipping ordering.
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["configuration"] = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"s": map[string]any{
				"type":      "string",
				"minLength": json.Number("9223372036854775808"),
				"maxLength": 1,
			},
		},
	}
	tr.manifest("alpha", manifest)
	ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_length_invalid")
}

func TestConfigContractDefaultTypeMismatch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		schema  map[string]any
		preview string
	}{
		{"integer fraction", map[string]any{"type": "integer", "default": 1.5}, "config_default_type"},
		{"string vs number", map[string]any{"type": "string", "default": 1}, "config_default_type"},
		{"boolean vs string", map[string]any{"type": "boolean", "default": "yes"}, "config_default_type"},
		{"array vs object", map[string]any{"type": "array", "default": map[string]any{}}, "config_default_type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := ccNewTree(t)
			manifest := ccValidManifest()
			manifest["configuration"] = map[string]any{
				"type":       "object",
				"properties": map[string]any{"v": tc.schema},
			}
			tr.manifest("alpha", manifest)
			ccAssertRule(t, ccCheckConfigurationContracts(tr.root), tc.preview)
		})
	}
}

func TestConfigContractIntegerAcceptsZeroFraction(t *testing.T) {
	// JSON Schema integer and the hub validator treat 3.0 as the integer 3; only a fractional value is invalid.
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["configuration"] = map[string]any{
		"type":       "object",
		"properties": map[string]any{"n": map[string]any{"type": "integer", "minimum": 0, "maximum": 10, "default": 3.0}},
	}
	tr.manifest("alpha", manifest)
	ccAssertNoFindings(t, ccCheckConfigurationContracts(tr.root))
}

func TestConfigContractDefaultOutOfRange(t *testing.T) {
	t.Run("below minimum", func(t *testing.T) {
		tr := ccNewTree(t)
		manifest := ccValidManifest()
		manifest["configuration"] = map[string]any{
			"type":       "object",
			"properties": map[string]any{"n": map[string]any{"type": "integer", "minimum": 2, "default": 1}},
		}
		tr.manifest("alpha", manifest)
		ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_default_range")
	})
	t.Run("above maximum", func(t *testing.T) {
		tr := ccNewTree(t)
		manifest := ccValidManifest()
		manifest["configuration"] = map[string]any{
			"type":       "object",
			"properties": map[string]any{"n": map[string]any{"type": "number", "maximum": 1, "default": 2}},
		}
		tr.manifest("alpha", manifest)
		ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_default_range")
	})
	t.Run("length", func(t *testing.T) {
		tr := ccNewTree(t)
		manifest := ccValidManifest()
		manifest["configuration"] = map[string]any{
			"type":       "object",
			"properties": map[string]any{"s": map[string]any{"type": "string", "maxLength": 3, "default": "toolong"}},
		}
		tr.manifest("alpha", manifest)
		ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_default_length")
	})
}

func TestConfigContractDefaultNotInEnum(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["configuration"] = map[string]any{
		"type":       "object",
		"properties": map[string]any{"m": map[string]any{"type": "string", "enum": []any{"a", "b"}, "default": "c"}},
	}
	tr.manifest("alpha", manifest)
	ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_default_enum")
}

func TestConfigContractEmptyEnumValueIsAllowed(t *testing.T) {
	// An empty string is a valid enum choice and default; only the enum array itself may not be empty.
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["configuration"] = map[string]any{
		"type":       "object",
		"properties": map[string]any{"m": map[string]any{"type": "string", "enum": []any{"", "a"}, "default": ""}},
	}
	tr.manifest("alpha", manifest)
	ccAssertNoFindings(t, ccCheckConfigurationContracts(tr.root))
}

func TestConfigContractSecretEntryListDefaultBlocked(t *testing.T) {
	entryList := func() map[string]any {
		return map[string]any{
			"type":     "array",
			"maxItems": 3,
			"x-secret": map[string]any{"name": "account_key", "title": "Account key"},
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{"type": "string"},
				},
			},
		}
	}
	// Any default key on the list is forbidden, including empty values and null.
	for name, value := range map[string]any{
		"plaintext":    "plaintext",
		"empty string": "",
		"empty array":  []any{},
		"empty object": map[string]any{},
		"null":         nil,
	} {
		t.Run("list default "+name, func(t *testing.T) {
			schema := entryList()
			schema["default"] = value
			tr := ccNewTree(t)
			manifest := ccValidManifest()
			manifest["configuration"] = map[string]any{
				"type":       "object",
				"properties": map[string]any{"accounts": schema},
			}
			tr.manifest("alpha", manifest)
			ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_secret_default")
		})
	}

	t.Run("entry default empty string", func(t *testing.T) {
		schema := entryList()
		schema["items"].(map[string]any)["default"] = ""
		tr := ccNewTree(t)
		manifest := ccValidManifest()
		manifest["configuration"] = map[string]any{"type": "object", "properties": map[string]any{"accounts": schema}}
		tr.manifest("alpha", manifest)
		ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_secret_default")
	})
	t.Run("entry field default empty string", func(t *testing.T) {
		schema := entryList()
		schema["items"].(map[string]any)["properties"].(map[string]any)["name"].(map[string]any)["default"] = ""
		tr := ccNewTree(t)
		manifest := ccValidManifest()
		manifest["configuration"] = map[string]any{"type": "object", "properties": map[string]any{"accounts": schema}}
		tr.manifest("alpha", manifest)
		ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_secret_default")
	})
}

func TestConfigContractSecretEntryListWithoutDefaultKeyAllowed(t *testing.T) {
	tr := ccNewTree(t)
	schema := map[string]any{
		"type":     "array",
		"maxItems": 3,
		"x-secret": map[string]any{"name": "account_key", "title": "Account key"},
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{"type": "string"},
			},
		},
	}
	manifest := ccValidManifest()
	manifest["configuration"] = map[string]any{
		"type":       "object",
		"properties": map[string]any{"accounts": schema},
	}
	tr.manifest("alpha", manifest)
	findings := ccCheckConfigurationContracts(tr.root)
	if got := ccFindingsByRule(findings)["config_secret_default"]; len(got) != 0 {
		t.Fatalf("a secret list without a default key should be clean, got %v", got)
	}
}

func TestConfigContractTopLevelSecretDefaultBlocked(t *testing.T) {
	for name, value := range map[string]any{
		"plaintext":    "plaintext-token",
		"empty string": "",
		"empty array":  []any{},
		"empty object": map[string]any{},
		"null":         nil,
	} {
		t.Run(name, func(t *testing.T) {
			tr := ccNewTree(t)
			manifest := ccValidManifest()
			manifest["secrets"] = []any{
				map[string]any{"name": "api_key", "title": "API key", "default": value},
			}
			tr.manifest("alpha", manifest)
			ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "config_secret_default")
		})
	}
}

func TestConfigContractTopLevelSecretWithoutDefaultAllowed(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["secrets"] = []any{
		map[string]any{"name": "api_key", "title": "API key"},
	}
	tr.manifest("alpha", manifest)
	ccAssertNoFindings(t, ccCheckConfigurationContracts(tr.root))
}

func TestConfigContractSecretNameEmptyAndDuplicate(t *testing.T) {
	t.Run("empty name", func(t *testing.T) {
		tr := ccNewTree(t)
		manifest := ccValidManifest()
		manifest["secrets"] = []any{map[string]any{"title": "No name"}}
		tr.manifest("alpha", manifest)
		ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "secret_name_empty")
	})
	t.Run("duplicate name", func(t *testing.T) {
		tr := ccNewTree(t)
		manifest := ccValidManifest()
		manifest["secrets"] = []any{
			map[string]any{"name": "api_key", "title": "A"},
			map[string]any{"name": "api_key", "title": "B"},
		}
		tr.manifest("alpha", manifest)
		ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "secret_name_duplicate")
	})
}

func TestConfigContractDuplicateJSONKey(t *testing.T) {
	tr := ccNewTree(t)
	raw := `{
  "manifest_version": 1,
  "id": "alpha",
  "name": "Alpha",
  "version": "1.0.0",
  "configuration": {"type": "object", "properties": {
    "token": {"type": "string", "default": "one"},
    "token": {"type": "string", "default": "two"}
  }}
}`
	tr.rawManifest("alpha", raw)
	findings := ccCheckConfigurationContracts(tr.root)
	ccAssertRule(t, findings, "json_duplicate_key")
}

func TestConfigContractDuplicateTopLevelConfigurationKey(t *testing.T) {
	tr := ccNewTree(t)
	raw := `{
  "manifest_version": 1,
  "id": "alpha",
  "name": "Alpha",
  "version": "1.0.0",
  "configuration": {"type": "object", "properties": {}},
  "configuration": {"type": "object", "properties": {"a": {"type": "string"}}}
}`
	tr.rawManifest("alpha", raw)
	ccAssertRule(t, ccCheckConfigurationContracts(tr.root), "json_duplicate_key")
}

// ---------------------------------------------------------------------------
// Skill asset tests
// ---------------------------------------------------------------------------

func TestConfigContractSkillValid(t *testing.T) {
	tr := ccNewValidTree(t)
	ccAssertNoFindings(t, ccCheckSkillAssets(tr.root))
}

func TestConfigContractSkillMissingDirectory(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["contributes"].(map[string]any)["skills"] = []any{
		map[string]any{"id": "s", "dir": "skills/missing"},
	}
	tr.manifest("alpha", manifest)
	ccAssertRule(t, ccCheckSkillAssets(tr.root), "skill_dir_missing")
}

func TestConfigContractSkillMissingSkillMarkdown(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["contributes"].(map[string]any)["skills"] = []any{
		map[string]any{"id": "s", "dir": "skills/alpha"},
	}
	tr.manifest("alpha", manifest)
	tr.mkdir("extensions/alpha/skills/alpha")
	ccAssertRule(t, ccCheckSkillAssets(tr.root), "skill_file_missing")
}

func TestConfigContractSkillEmptySkillMarkdown(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["contributes"].(map[string]any)["skills"] = []any{
		map[string]any{"id": "s", "dir": "skills/alpha"},
	}
	tr.manifest("alpha", manifest)
	tr.writeString("extensions/alpha/skills/alpha/SKILL.md", "")
	ccAssertRule(t, ccCheckSkillAssets(tr.root), "skill_file_empty")
}

func TestConfigContractSkillMissingFrontmatter(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["contributes"].(map[string]any)["skills"] = []any{
		map[string]any{"id": "s", "dir": "skills/alpha"},
	}
	tr.manifest("alpha", manifest)
	tr.skill("alpha", "skills/alpha", "# Just a body\n\nNo frontmatter.\n")
	ccAssertRule(t, ccCheckSkillAssets(tr.root), "skill_frontmatter")
}

func TestConfigContractSkillMissingClosingFence(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["contributes"].(map[string]any)["skills"] = []any{
		map[string]any{"id": "s", "dir": "skills/alpha"},
	}
	tr.manifest("alpha", manifest)
	tr.skill("alpha", "skills/alpha", "---\nname: x\ndescription: y\n")
	ccAssertRule(t, ccCheckSkillAssets(tr.root), "skill_frontmatter")
}

func TestConfigContractSkillMissingNameAndDescription(t *testing.T) {
	t.Run("name", func(t *testing.T) {
		tr := ccNewTree(t)
		manifest := ccValidManifest()
		manifest["contributes"].(map[string]any)["skills"] = []any{
			map[string]any{"id": "s", "dir": "skills/alpha"},
		}
		tr.manifest("alpha", manifest)
		tr.skill("alpha", "skills/alpha", "---\ndescription: has description\n---\n")
		ccAssertRule(t, ccCheckSkillAssets(tr.root), "skill_name_missing")
	})
	t.Run("description", func(t *testing.T) {
		tr := ccNewTree(t)
		manifest := ccValidManifest()
		manifest["contributes"].(map[string]any)["skills"] = []any{
			map[string]any{"id": "s", "dir": "skills/alpha"},
		}
		tr.manifest("alpha", manifest)
		tr.skill("alpha", "skills/alpha", "---\nname: x\n---\n")
		ccAssertRule(t, ccCheckSkillAssets(tr.root), "skill_description_missing")
	})
}

func TestConfigContractSkillBlockScalarDescription(t *testing.T) {
	write := func(t *testing.T, markdown string) *ccTree {
		t.Helper()
		tr := ccNewTree(t)
		manifest := ccValidManifest()
		manifest["contributes"].(map[string]any)["skills"] = []any{
			map[string]any{"id": "s", "dir": "skills/alpha"},
		}
		tr.manifest("alpha", manifest)
		tr.skill("alpha", "skills/alpha", markdown)
		return tr
	}

	t.Run("empty block scalar reports missing description", func(t *testing.T) {
		tr := write(t, "---\nname: alpha-skill\ndescription: |\n---\n")
		ccAssertRule(t, ccCheckSkillAssets(tr.root), "skill_description_missing")
	})
	t.Run("whitespace-only quoted scalar reports missing description", func(t *testing.T) {
		tr := write(t, "---\nname: alpha-skill\ndescription: \"   \"\n---\n")
		ccAssertRule(t, ccCheckSkillAssets(tr.root), "skill_description_missing")
	})
	t.Run("block scalar with indented body is accepted", func(t *testing.T) {
		tr := write(t, "---\nname: alpha-skill\ndescription: |\n  First line.\n  Second line.\n---\n")
		ccAssertNoFindings(t, ccCheckSkillAssets(tr.root))
	})
}

func TestConfigContractSkillTraversal(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["contributes"].(map[string]any)["skills"] = []any{
		map[string]any{"id": "s", "dir": "../../outside"},
	}
	tr.manifest("alpha", manifest)
	findings := ccCheckSkillAssets(tr.root)
	ccAssertRule(t, findings, "skill_path_traversal")
}

func TestConfigContractSkillSymlinkEscape(t *testing.T) {
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["contributes"].(map[string]any)["skills"] = []any{
		map[string]any{"id": "s", "dir": "skills/link"},
	}
	tr.manifest("alpha", manifest)
	tr.writeString("outside/SKILL.md", ccValidSkillMarkdown)
	tr.symlink("extensions/alpha/skills/link", filepath.Join(tr.root, "outside"))
	ccAssertRule(t, ccCheckSkillAssets(tr.root), "skill_symlink")
}

func TestConfigContractSkillDataSourceIsSkipped(t *testing.T) {
	// source "data" skills live in the runtime data directory and need not exist in the package tree.
	tr := ccNewTree(t)
	manifest := ccValidManifest()
	manifest["contributes"].(map[string]any)["skills"] = []any{
		map[string]any{"id": "learned", "source": "data", "dir": "assistant/skills"},
	}
	tr.manifest("alpha", manifest)
	ccAssertNoFindings(t, ccCheckSkillAssets(tr.root))
}

// TestConfigContractOrchestratorCleanTree proves all three groups accept one valid tree together.
func TestConfigContractOrchestratorCleanTree(t *testing.T) {
	tr := ccNewValidTree(t)
	ccAssertNoFindings(t, ccCheckContract(tr.root))
}
