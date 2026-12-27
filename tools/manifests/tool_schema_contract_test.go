// Package manifests holds the cross-extension tool JSON Schema and tool
// registration contract gate.
//
// tool_schema_contract_test.go adds the invariants that manifests_test.go,
// config_contract_test.go, runtime_contract_test.go and
// ecosystem_invariants_test.go do not own:
//
//  1. Structural JSON Schema rigor for the tool parameter objects those four
//     gates do not check at every depth: legal "type" names, "items" on an
//     exact "type": "array", non-empty "enum" values compatible with the
//     declared type, minLength <= maxLength and minItems <= maxItems ordering,
//     and non-empty property names. The runtime contract already owns the
//     manifest-only checks (root object type, required references, duplicate
//     enum values and numeric/length keyword validity), so this file does not
//     repeat them for contributes.mcp_tools; it applies the full structural
//     set, including required references, to embedded plugin tool definition
//     files (tools.json and content-equivalent files), which no manifest gate
//     sees.
//  2. Static registration consistency between the Go tool implementation and
//     the manifest's tool contract: orphan policy/tool declarations, tools the
//     program registers but the manifest never declares, duplicate
//     registration, and confirm/read-only classification drift between the
//     connector write-policy fields (confirm_always, visible_writes,
//     write_policies) and the tools listed through connector.tools.list /
//     connector.actions.list or an explicit Read field. Dynamic or
//     config-derived lists that cannot be enumerated statically are detected
//     and exempted from classification/coverage checks rather than guessed.
//
// Every check is a pure function of the repository root or of an extension
// directory, so the same code guards nwverse/persona itself and synthetic
// trees under t.TempDir(). The root is found with the existing upward walk so
// the gate stays correct under `go test -trimpath`.
//
// Baseline: tool_schema_baseline.json is shrink-only. Set
// UPDATE_TOOL_SCHEMA_BASELINE=1 to rewrite it with the current findings; the
// update refuses to add a finding key or raise a count.
package manifests

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Constants and finding model
// ---------------------------------------------------------------------------

const (
	toolSchemaContractBaselineFile = "tool_schema_baseline.json"
	toolSchemaContractUpdateEnv    = "UPDATE_TOOL_SCHEMA_BASELINE"
	toolSchemaContractBaseSHAEnv   = "CI_BASE_SHA"

	// Rule ids. They are stable machine-readable keys stored in the baseline.
	toolSchemaContractRuleTypeInvalid       = "tool_schema_type_invalid"
	toolSchemaContractRuleArrayItemsMissing = "tool_schema_array_items_missing"
	toolSchemaContractRuleItemsInvalid      = "tool_schema_items_invalid"
	toolSchemaContractRuleEnumEmpty         = "tool_schema_enum_empty"
	toolSchemaContractRuleEnumInvalid       = "tool_schema_enum_invalid"
	toolSchemaContractRuleEnumTypeMismatch  = "tool_schema_enum_type_mismatch"
	toolSchemaContractRuleLengthOrder       = "tool_schema_length_order"
	toolSchemaContractRuleItemsOrder        = "tool_schema_items_order"
	toolSchemaContractRulePropertyEmpty     = "tool_schema_property_empty"
	toolSchemaContractRulePropertyInvalid   = "tool_schema_property_invalid"
	toolSchemaContractRuleRequiredMissing   = "tool_schema_required_missing"
	toolSchemaContractRulePolicyUnknown     = "tool_schema_policy_tool_unknown"
	toolSchemaContractRuleWriteOnReadonly   = "tool_schema_write_policy_on_readonly_tool"
	toolSchemaContractRuleToolDuplicate     = "tool_schema_tool_registered_duplicate"
	toolSchemaContractRuleMCPOrphan         = "tool_schema_mcp_declared_not_implemented"
	toolSchemaContractRuleMCPUndeclared     = "tool_schema_mcp_implemented_not_declared"
	toolSchemaContractRuleMCPAccessDrift    = "tool_schema_mcp_access_drift"
	toolSchemaContractRuleMCPWriteNoConfirm = "tool_schema_mcp_write_without_describe"
)

// toolSchemaContractFinding is one violation. Key is the stable baseline
// identity; Path is repository-relative when available.
type toolSchemaContractFinding struct {
	Rule   string
	Path   string
	Detail string
	Key    string
}

func (f toolSchemaContractFinding) String() string {
	if f.Path == "" {
		return f.Rule + ": " + f.Detail
	}
	return f.Rule + ": " + f.Path + ": " + f.Detail
}

// toolSchemaContractBaseline is the shrink-only finding-key baseline.
type toolSchemaContractBaseline struct {
	Description string         `json:"description"`
	Findings    map[string]int `json:"findings"`
}

// ---------------------------------------------------------------------------
// JSON Schema structural checks
// ---------------------------------------------------------------------------

var toolSchemaContractKnownTypes = map[string]bool{
	"null": true, "boolean": true, "object": true, "array": true,
	"number": true, "integer": true, "string": true,
}

// toolSchemaContractCheckNode validates one JSON Schema node and recurses into
// every schema-bearing keyword. checkRequired adds the required-property
// reference check, which the runtime contract owns for manifest mcp_tools but
// no test owns for embedded tool definition files.
func toolSchemaContractCheckNode(manifestRel, locator, jsonPath string, node map[string]any, checkRequired bool) []toolSchemaContractFinding {
	var findings []toolSchemaContractFinding

	add := func(rule, detail string) {
		findings = append(findings, toolSchemaContractFinding{
			Rule:   rule,
			Path:   manifestRel,
			Detail: fmt.Sprintf("%s%s %s", locator, jsonPath, detail),
		})
	}

	// type: a known JSON Schema type name or a list of known names.
	if rawType, present := node["type"]; present {
		switch t := rawType.(type) {
		case string:
			if !toolSchemaContractKnownTypes[t] {
				add(toolSchemaContractRuleTypeInvalid, fmt.Sprintf("type %q is not a legal JSON Schema type", t))
			}
		case []any:
			if len(t) == 0 {
				add(toolSchemaContractRuleTypeInvalid, `type array must list at least one type name`)
				break
			}
			for _, entry := range t {
				name, ok := entry.(string)
				if !ok || !toolSchemaContractKnownTypes[name] {
					add(toolSchemaContractRuleTypeInvalid, fmt.Sprintf("type array contains %v, not a legal type name", entry))
				}
			}
		default:
			add(toolSchemaContractRuleTypeInvalid, fmt.Sprintf("type must be a string or array of strings, got %s", toolSchemaContractJSONKind(rawType)))
		}
	}

	// An exact "array" type needs items. A union type that merely includes
	// "array" (["string","array",...]) may leave items unconstrained.
	if t, _ := node["type"].(string); t == "array" {
		if _, present := node["items"]; !present {
			add(toolSchemaContractRuleArrayItemsMissing, `type "array" must declare "items"`)
		}
	}
	// Regardless of the declared type, an "items" keyword must itself be a
	// schema object or a tuple of schema objects. On a non-array node it is
	// simply meaningless, but a malformed value is still a schema error.
	if rawItems, present := node["items"]; present && !toolSchemaContractIsSchemaOrTuple(rawItems) {
		add(toolSchemaContractRuleItemsInvalid, fmt.Sprintf(`"items" must be a schema object or an array of schemas, got %s`, toolSchemaContractJSONKind(rawItems)))
	}

	// enum must be a non-empty array whose values fit the declared type.
	if rawEnum, present := node["enum"]; present {
		enum, isList := rawEnum.([]any)
		if !isList {
			add(toolSchemaContractRuleEnumInvalid, fmt.Sprintf(`"enum" must be an array, got %s`, toolSchemaContractJSONKind(rawEnum)))
		} else if len(enum) == 0 {
			add(toolSchemaContractRuleEnumEmpty, `"enum" must be a non-empty array`)
		} else if rawType, hasType := node["type"]; hasType {
			for _, value := range enum {
				if !toolSchemaContractValueMatchesType(rawType, value) {
					add(toolSchemaContractRuleEnumTypeMismatch, fmt.Sprintf("enum value %s does not match type %s", rcCanonicalJSON(value), rcCanonicalJSON(rawType)))
				}
			}
		}
	}

	// length / item-count ordering when both bounds are numeric.
	for _, pair := range []struct {
		low, high, rule string
	}{
		{"minLength", "maxLength", toolSchemaContractRuleLengthOrder},
		{"minItems", "maxItems", toolSchemaContractRuleItemsOrder},
	} {
		low, haveLow := toolSchemaContractRat(node[pair.low])
		high, haveHigh := toolSchemaContractRat(node[pair.high])
		if haveLow && haveHigh && low.Cmp(high) > 0 {
			add(pair.rule, fmt.Sprintf("%s (%s) exceeds %s (%s)", pair.low, low.RatString(), pair.high, high.RatString()))
		}
	}

	// properties: non-empty names; recurse into each property schema.
	properties, hasProperties := node["properties"].(map[string]any)
	if hasProperties {
		for name, rawChild := range properties {
			if name == "" {
				add(toolSchemaContractRulePropertyEmpty, `properties contains an empty property name`)
			}
			child, ok := rawChild.(map[string]any)
			if !ok {
				add(toolSchemaContractRulePropertyInvalid, fmt.Sprintf("properties[%q] must be a schema object, got %s", name, toolSchemaContractJSONKind(rawChild)))
				continue
			}
			findings = append(findings, toolSchemaContractCheckNode(manifestRel, locator, jsonPath+"/properties/"+name, child, checkRequired)...)
		}
	}

	// required references (embedded tool definition files only; manifests are
	// already owned by the runtime contract gate).
	if checkRequired {
		if required, ok := node["required"].([]any); ok {
			for _, entry := range required {
				name, isString := entry.(string)
				if !isString {
					add(toolSchemaContractRuleRequiredMissing, fmt.Sprintf("required entry %s is not a string", rcCanonicalJSON(entry)))
					continue
				}
				if _, declared := properties[name]; !declared {
					add(toolSchemaContractRuleRequiredMissing, fmt.Sprintf("required property %q is absent from properties", name))
				}
			}
		}
	}

	// Recurse into every other schema-bearing keyword.
	for _, keyword := range []string{"patternProperties", "$defs", "definitions", "dependentSchemas"} {
		if bucket, ok := node[keyword].(map[string]any); ok {
			for name, rawChild := range bucket {
				if child, ok := rawChild.(map[string]any); ok {
					findings = append(findings, toolSchemaContractCheckNode(manifestRel, locator, jsonPath+"/"+keyword+"/"+name, child, checkRequired)...)
				}
			}
		}
	}
	for _, keyword := range []string{"allOf", "anyOf", "oneOf", "prefixItems"} {
		if branches, ok := node[keyword].([]any); ok {
			for index, rawBranch := range branches {
				if branch, ok := rawBranch.(map[string]any); ok {
					findings = append(findings, toolSchemaContractCheckNode(manifestRel, locator, fmt.Sprintf("%s/%s/%d", jsonPath, keyword, index), branch, checkRequired)...)
				}
			}
		}
	}
	// draft-07 "dependencies" maps a property to either a schema object or an
	// array of required property names; only the object form is a schema.
	if dependencies, ok := node["dependencies"].(map[string]any); ok {
		for name, rawChild := range dependencies {
			if child, ok := rawChild.(map[string]any); ok {
				findings = append(findings, toolSchemaContractCheckNode(manifestRel, locator, jsonPath+"/dependencies/"+name, child, checkRequired)...)
			}
		}
	}
	if child, ok := node["items"].(map[string]any); ok {
		findings = append(findings, toolSchemaContractCheckNode(manifestRel, locator, jsonPath+"/items", child, checkRequired)...)
	} else if items, ok := node["items"].([]any); ok {
		for index, rawBranch := range items {
			if branch, ok := rawBranch.(map[string]any); ok {
				findings = append(findings, toolSchemaContractCheckNode(manifestRel, locator, fmt.Sprintf("%s/items/%d", jsonPath, index), branch, checkRequired)...)
			}
		}
	}
	for _, keyword := range []string{"not", "if", "then", "else", "contains", "propertyNames", "unevaluatedProperties", "additionalItems"} {
		if child, ok := node[keyword].(map[string]any); ok {
			findings = append(findings, toolSchemaContractCheckNode(manifestRel, locator, jsonPath+"/"+keyword, child, checkRequired)...)
		}
	}
	if child, ok := node["additionalProperties"].(map[string]any); ok {
		findings = append(findings, toolSchemaContractCheckNode(manifestRel, locator, jsonPath+"/additionalProperties", child, checkRequired)...)
	}
	if child, ok := node["unevaluatedItems"].(map[string]any); ok {
		findings = append(findings, toolSchemaContractCheckNode(manifestRel, locator, jsonPath+"/unevaluatedItems", child, checkRequired)...)
	}

	return findings
}

// toolSchemaContractIsSchemaOrTuple reports whether items is one schema object
// or an array of schema objects.
func toolSchemaContractIsSchemaOrTuple(raw any) bool {
	switch v := raw.(type) {
	case map[string]any:
		return true
	case []any:
		for _, branch := range v {
			if _, ok := branch.(map[string]any); !ok {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// toolSchemaContractValueMatchesType checks one enum value against a JSON
// Schema type string or type list.
func toolSchemaContractValueMatchesType(rawType any, value any) bool {
	types := []string{}
	switch t := rawType.(type) {
	case string:
		types = []string{t}
	case []any:
		for _, entry := range t {
			if name, ok := entry.(string); ok {
				types = append(types, name)
			}
		}
	default:
		return true
	}
	for _, typ := range types {
		if toolSchemaContractValueOfType(typ, value) {
			return true
		}
	}
	return false
}

func toolSchemaContractValueOfType(typ string, value any) bool {
	switch typ {
	case "null":
		return value == nil
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "number":
		_, ok := toolSchemaContractRat(value)
		return ok
	case "integer":
		rat, ok := toolSchemaContractRat(value)
		return ok && rat.IsInt()
	default:
		return true
	}
}

// toolSchemaContractRat decodes a JSON number (json.Number under UseNumber, or
// a decoded float/int) as an exact rational.
func toolSchemaContractRat(value any) (*big.Rat, bool) {
	return rcRat(value)
}

func toolSchemaContractJSONKind(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number, float64, float32, int, int64:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", value)
	}
}

// ---------------------------------------------------------------------------
// Embedded plugin tool definition files
// ---------------------------------------------------------------------------

// toolSchemaContractToolDef is one tool object in a plugin definition file.
type toolSchemaContractToolDef struct {
	relPath string
	name    string
	schema  map[string]any
}

// toolSchemaContractDiscoverToolDefs finds JSON files under extensions/ that
// carry a tool list with input_schema. Test fixtures are skipped: only
// production definition files are contract sources.
func toolSchemaContractDiscoverToolDefs(root string) []toolSchemaContractToolDef {
	var out []toolSchemaContractToolDef
	extRoot := filepath.Join(root, "extensions")
	_ = filepath.WalkDir(extRoot, func(full string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		rel, rerr := filepath.Rel(root, full)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if toolSchemaContractIsTestFixturePath(relSlash) {
			return nil
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			return nil
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var doc any
		if err := dec.Decode(&doc); err != nil {
			return nil
		}
		for _, tool := range toolSchemaContractToolList(doc) {
			name, _ := tool["name"].(string)
			if name == "" {
				continue
			}
			for _, field := range []string{"input_schema", "parameters"} {
				if schema, ok := tool[field].(map[string]any); ok {
					out = append(out, toolSchemaContractToolDef{
						relPath: relSlash, name: name + ":" + field, schema: schema,
					})
				}
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].relPath < out[j].relPath })
	return out
}

// toolSchemaContractIsTestFixturePath reports whether a JSON path is test-only
// data rather than a shipped tool definition.
func toolSchemaContractIsTestFixturePath(rel string) bool {
	for _, segment := range strings.Split(rel, "/") {
		switch segment {
		case "testdata", "test", "tests", "__tests__":
			return true
		}
	}
	return strings.HasSuffix(rel, "_test.json")
}

// toolSchemaContractToolList accepts a bare array of tools or an object with a
// "tools" array.
func toolSchemaContractToolList(doc any) []map[string]any {
	switch v := doc.(type) {
	case []any:
		return toolSchemaContractMaps(v)
	case map[string]any:
		if tools, ok := v["tools"].([]any); ok {
			return toolSchemaContractMaps(tools)
		}
	}
	return nil
}

func toolSchemaContractMaps(list []any) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, entry := range list {
		if m, ok := entry.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Go AST registration extraction
// ---------------------------------------------------------------------------

// toolSchemaContractNameEntry is one statically named tool/action literal.
type toolSchemaContractNameEntry struct {
	name       string
	varName    string
	typeName   string
	hasReadKey bool
	readValue  bool
}

// toolSchemaContractGoRegistry is the static view of one extension's Go
// implementation. The sets are name -> first source location-free detail.
type toolSchemaContractGoRegistry struct {
	// all is the recall-oriented universe of names the program implements:
	// Name literals, contribution/name switch cases, comparisons and .For args.
	all map[string]bool
	// read and action are the high-confidence classified sets from
	// tools.list/actions.list returns or an explicit Read field.
	read   map[string]bool
	action map[string]bool
	// readField/writeField are classifications backed by an explicit Go Read
	// field, suitable for high-confidence manifest access cross-checks.
	readField  map[string]bool
	writeField map[string]bool
	// mcpContributions are contribution-specific registration signals, used
	// for Go->manifest undeclared-tool detection.
	mcpContributions map[string]bool
	// dynamic means the tool lists cannot be enumerated statically;
	// classification/coverage checks are then exempted.
	dynamic bool
	// duplicates maps a name to how many static list entries registered it.
	duplicates map[string]int
	// hasDescribe/hasDo report the mcp_tools method surface.
	hasDescribe bool
	hasDo       bool
}

// toolSchemaContractPkg is one parsed Go package directory.
type toolSchemaContractPkg struct {
	dir       string
	fileNodes []*ast.File
	consts    map[string]string
	vars      map[string]toolSchemaContractVarInfo
	entries   []toolSchemaContractNameEntry
	// allNames is the recall-oriented set of tool-shaped names found anywhere
	// in the package (cases, constants, keys, literals).
	allNames map[string]bool
	// contributions is the high-confidence set of names routed as tool
	// contributions: Contribution/Name switches and comparisons, .For args,
	// registry map keys and tool-typed Name literals.
	contributions map[string]bool
	// listKinds maps a classified tool name to "read" or "action".
	listKinds map[string]string
	// fieldKinds maps names whose registry has an explicit Read field to the
	// value-derived classification ("read" or "action").
	fieldKinds map[string]string
	// duplicateNames holds names repeated within one static list variable.
	duplicateNames map[string]int
	// listVars holds slice variables actually returned by a recognized
	// tools.list/actions.list method case.
	listVars map[string]bool
	dynamic  bool
}

type toolSchemaContractVarInfo struct {
	names    []string
	entries  []toolSchemaContractNameEntry
	typeName string
	dynamic  bool
}

// toolSchemaContractAnalyzeExtension parses every non-test Go file under the
// extension directory and merges package views into one registry.
func toolSchemaContractAnalyzeExtension(extDir string) *toolSchemaContractGoRegistry {
	reg := &toolSchemaContractGoRegistry{
		all:              map[string]bool{},
		read:             map[string]bool{},
		action:           map[string]bool{},
		readField:        map[string]bool{},
		writeField:       map[string]bool{},
		mcpContributions: map[string]bool{},
		duplicates:       map[string]int{},
	}

	// Group files by package directory.
	type pkgFiles struct {
		dir   string
		files []*ast.File
	}
	pkgs := map[string]*pkgFiles{}
	_ = filepath.WalkDir(extDir, func(full string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(extDir, full)
		if toolSchemaContractPathHasSegment(rel, "testdata") || toolSchemaContractPathHasSegment(rel, "vendor") {
			return nil
		}
		fset := token.NewFileSet()
		file, perr := parser.ParseFile(fset, full, nil, parser.ParseComments)
		if perr != nil {
			return nil // the extension's own go test reports parse failures
		}
		dir := filepath.Dir(full)
		key := dir
		p, ok := pkgs[key]
		if !ok {
			p = &pkgFiles{dir: dir}
			pkgs[key] = p
		}
		p.files = append(p.files, file)
		return nil
	})

	for _, pf := range pkgs {
		pkg := toolSchemaContractParsePackage(pf.dir, pf.files)
		reg.dynamic = reg.dynamic || pkg.dynamic
		toolSchemaContractMergePkg(reg, pkg)
	}

	// Merge embedded plugin tool definition names into the universe so a tool
	// served from tools.json counts as implemented.
	for _, def := range toolSchemaContractToolDefsInDir(extDir) {
		reg.all[def.name] = true
		reg.mcpContributions[def.name] = true
	}

	return reg
}

func toolSchemaContractPathHasSegment(rel, segment string) bool {
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == segment {
			return true
		}
	}
	return false
}

// toolSchemaContractToolDefsInDir returns tool names from JSON tool files
// inside one extension directory (used by the Go registry merge).
func toolSchemaContractToolDefsInDir(extDir string) []toolSchemaContractToolDef {
	var out []toolSchemaContractToolDef
	_ = filepath.WalkDir(extDir, func(full string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		rel, _ := filepath.Rel(extDir, full)
		if toolSchemaContractIsTestFixturePath(rel) {
			return nil
		}
		raw, rerr := os.ReadFile(full)
		if rerr != nil {
			return nil
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var doc any
		if dec.Decode(&doc) != nil {
			return nil
		}
		for _, tool := range toolSchemaContractToolList(doc) {
			if name, _ := tool["name"].(string); name != "" {
				out = append(out, toolSchemaContractToolDef{relPath: rel, name: name})
			}
		}
		return nil
	})
	return out
}

// toolSchemaContractParsePackage builds constants, var tool lists and handler
// list classifications for one package.
func toolSchemaContractParsePackage(dir string, files []*ast.File) *toolSchemaContractPkg {
	pkg := &toolSchemaContractPkg{
		dir:            dir,
		fileNodes:      files,
		consts:         map[string]string{},
		vars:           map[string]toolSchemaContractVarInfo{},
		allNames:       map[string]bool{},
		contributions:  map[string]bool{},
		listKinds:      map[string]string{},
		fieldKinds:     map[string]string{},
		duplicateNames: map[string]int{},
		listVars:       map[string]bool{},
	}

	// Collect string constants/init values. Repeat to resolve references that
	// appear before their declaration.
	var specs []*ast.ValueSpec
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST && gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					specs = append(specs, vs)
				}
			}
		}
	}
	for pass := 0; pass < len(specs)+1; pass++ {
		for _, vs := range specs {
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				if value, ok := toolSchemaContractEvalString(vs.Values[i], pkg.consts); ok {
					pkg.consts[name.Name] = value
				}
			}
		}
	}
	// Every resolved tool-shaped string constant is part of the recall universe
	// (tool names often live in a sibling package or a named struct variable).
	for _, value := range pkg.consts {
		if toolSchemaContractLooksLikeToolName(value) {
			pkg.allNames[value] = true
		}
	}

	// Index vars whose value is a tool composite literal, and detect dynamic
	// appends to tool slices.
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.CompositeLit); ok {
						info := toolSchemaContractCompositeInfo(pkg, name.Name, lit)
						pkg.vars[name.Name] = info
						pkg.entries = append(pkg.entries, info.entries...)
						counts := map[string]int{}
						for _, entry := range info.entries {
							pkg.allNames[entry.name] = true
							if toolSchemaContractIsToolishEntry(entry) {
								pkg.contributions[entry.name] = true
							}
							counts[entry.name]++
						}
						for toolName, count := range counts {
							if count > 1 {
								pkg.duplicateNames[toolName] = count
							}
						}
					}
				}
			}
		}
	}

	// Detect appends to slices. Only the per-variable fact is recorded here;
	// whether that disables the package-level gate is decided after list
	// handlers are collected, so an unrelated slice append (request buffers,
	// log lines, ...) cannot exempt the whole extension.
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "append" && len(call.Args) > 0 {
				if target, ok := call.Args[0].(*ast.Ident); ok {
					if info, exists := pkg.vars[target.Name]; exists {
						info.dynamic = true
						pkg.vars[target.Name] = info
					}
				}
			}
			return true
		})
	}

	// Switch/case and comparison registration signals.
	for _, file := range files {
		toolSchemaContractCollectSwitchCases(pkg, file)
		toolSchemaContractCollectComparisons(pkg, file)
		toolSchemaContractCollectForArgs(pkg, file)
		toolSchemaContractCollectRegistryKeys(pkg, file)
		toolSchemaContractCollectListHandlers(pkg, file)
	}

	// Promote a dynamic append to the package view only when the slice is a
	// tool registry (tool/action-typed entries) or is the slice returned by a
	// recognized tools.list/actions.list method.
	for varName, info := range pkg.vars {
		if info.dynamic && (toolSchemaContractVarIsToolRelated(info) || pkg.listVars[varName]) {
			pkg.dynamic = true
		}
	}

	// Classify tool-slice vars by name / explicit Read field. When a registry
	// carries a Read field, every entry is classified from it (a missing Read
	// is the zero value = write), which is stronger than var-name guessing.
	for varName, info := range pkg.vars {
		lower := strings.ToLower(varName)
		kind := toolSchemaContractVarKind(lower)
		usesReadField := false
		for _, entry := range info.entries {
			if entry.hasReadKey {
				usesReadField = true
			}
		}
		for _, entry := range info.entries {
			if entry.hasReadKey {
				class := "action"
				if entry.readValue {
					class = "read"
				}
				pkg.listKinds[entry.name] = class
				pkg.fieldKinds[entry.name] = class
				continue
			}
			if usesReadField {
				pkg.listKinds[entry.name] = "action"
				pkg.fieldKinds[entry.name] = "action"
				continue
			}
			if kind != "" {
				pkg.listKinds[entry.name] = kind
			}
		}
	}

	return pkg
}

// toolSchemaContractVarKind classifies a tool slice variable by its name.
func toolSchemaContractVarKind(lower string) string {
	switch {
	case strings.Contains(lower, "read"):
		return "read"
	case strings.Contains(lower, "action"), strings.Contains(lower, "write"):
		return "action"
	default:
		return ""
	}
}

// toolSchemaContractVarIsToolRelated reports whether an appended slice is a
// tool/action registry rather than unrelated runtime state. The element type
// and any statically known Name entries are the evidence.
func toolSchemaContractVarIsToolRelated(info toolSchemaContractVarInfo) bool {
	if toolSchemaContractTypeNameIsTool(info.typeName) {
		return true
	}
	for _, entry := range info.entries {
		if toolSchemaContractIsToolishEntry(entry) {
			return true
		}
	}
	return false
}

func toolSchemaContractTypeNameIsTool(typeName string) bool {
	t := strings.ToLower(typeName)
	return strings.Contains(t, "tool") || strings.Contains(t, "action") || strings.Contains(t, "descriptor")
}

// toolSchemaContractCompositeInfo extracts Name entries from a tool-slice
// composite literal and notes an explicit Read field on the same element.
// Both `[]tool{{Name: ..., Read: true}}` and `map[string]tool{id: {Name: ...}}`
// shapes are handled.
func toolSchemaContractCompositeInfo(pkg *toolSchemaContractPkg, varName string, lit *ast.CompositeLit) toolSchemaContractVarInfo {
	info := toolSchemaContractVarInfo{}
	typeName := toolSchemaContractTypeName(lit.Type)
	info.typeName = typeName

	appendEntry := func(element *ast.CompositeLit) {
		entry := toolSchemaContractNameEntry{name: "", varName: varName, typeName: typeName}
		haveName := false
		for _, field := range element.Elts {
			kv, ok := field.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			switch key.Name {
			case "Name":
				if name, ok := toolSchemaContractEvalString(kv.Value, pkg.consts); ok {
					entry.name = name
					haveName = true
				}
			case "Read":
				entry.hasReadKey = true
				if id, ok := kv.Value.(*ast.Ident); ok && id.Name == "true" {
					entry.readValue = true
				}
			}
		}
		if haveName && entry.name != "" {
			info.entries = append(info.entries, entry)
			info.names = append(info.names, entry.name)
		}
	}

	for _, elt := range lit.Elts {
		switch e := elt.(type) {
		case *ast.CompositeLit:
			appendEntry(e)
		case *ast.KeyValueExpr:
			switch value := e.Value.(type) {
			case *ast.CompositeLit:
				// Map literal: key: composite-struct.
				appendEntry(value)
			case *ast.BasicLit, *ast.Ident, *ast.BinaryExpr:
				// Standalone struct literal: Name: "..." at the top level.
				if key, ok := e.Key.(*ast.Ident); ok && key.Name == "Name" {
					entry := toolSchemaContractNameEntry{varName: varName, typeName: typeName}
					if name, ok := toolSchemaContractEvalString(e.Value, pkg.consts); ok && name != "" {
						entry.name = name
						info.entries = append(info.entries, entry)
						info.names = append(info.names, name)
					}
				}
			}
		}
	}
	return info
}

func toolSchemaContractTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return toolSchemaContractTypeName(t.X)
	case *ast.ArrayType:
		return toolSchemaContractTypeName(t.Elt)
	case *ast.StarExpr:
		return toolSchemaContractTypeName(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name
	}
	return ""
}

// toolSchemaContractEvalString evaluates a constant string expression,
// including concatenation of package constants.
func toolSchemaContractEvalString(expr ast.Expr, consts map[string]string) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			return "", false
		}
		return s, true
	case *ast.Ident:
		value, ok := consts[e.Name]
		return value, ok
	case *ast.ParenExpr:
		return toolSchemaContractEvalString(e.X, consts)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, okL := toolSchemaContractEvalString(e.X, consts)
		right, okR := toolSchemaContractEvalString(e.Y, consts)
		if !okL || !okR {
			return "", false
		}
		return left + right, true
	case *ast.SelectorExpr:
		// A same-package selector (pkg.X) is not resolvable without package
		// export data; leave it unknown rather than guessing.
		_ = e
	}
	return "", false
}

// toolSchemaContractCollectSwitchCases records contribution/tool-name cases.
func toolSchemaContractCollectSwitchCases(pkg *toolSchemaContractPkg, file *ast.File) {
	ast.Inspect(file, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		tag, confidence := toolSchemaContractSwitchDispatchConfidence(sw.Tag)
		if tag == "" {
			return true
		}
		for _, stmt := range sw.Body.List {
			cc, ok := stmt.(*ast.CaseClause)
			if !ok {
				continue
			}
			for _, expr := range cc.List {
				name, ok := toolSchemaContractEvalString(expr, pkg.consts)
				if !ok || !toolSchemaContractLooksLikeToolName(name) {
					continue
				}
				// Recall universe: any tool-shaped dispatch label.
				pkg.allNames[name] = true
				// High-confidence contribution switch only when the tag is a
				// Contribution/Name selector; a bare `switch name` may be a UI
				// field or sub-command switch.
				if confidence == "contribution" {
					pkg.contributions[name] = true
				}
			}
		}
		return true
	})
}

// toolSchemaContractSwitchDispatchConfidence reports whether a switch tag
// routes on a tool contribution. It returns the dispatch kind and a confidence
// marker; "contribution" is high confidence, "name" is recall-only.
func toolSchemaContractSwitchDispatchConfidence(tag ast.Expr) (kind, confidence string) {
	if tag == nil {
		return "", ""
	}
	switch t := tag.(type) {
	case *ast.SelectorExpr:
		// Only .Contribution is the MCP tool routing field. A generic .Name
		// selector can be a UI component or form-field switch, so it stays
		// recall-only.
		if strings.HasSuffix(t.Sel.Name, "Contribution") {
			return "contribution", "contribution"
		}
	case *ast.Ident:
		switch strings.ToLower(t.Name) {
		case "name", "toolname", "tool", "contribution", "toolnameparam":
			return "name", "name"
		}
	}
	return "", ""
}

// toolSchemaContractCollectComparisons records Contribution equality checks
// (single-tool handlers such as dispatch-policy). A generic `name ==` check is
// only recall evidence, because UI form fields also compare names.
func toolSchemaContractCollectComparisons(pkg *toolSchemaContractPkg, file *ast.File) {
	ast.Inspect(file, func(n ast.Node) bool {
		bin, ok := n.(*ast.BinaryExpr)
		if !ok || (bin.Op != token.EQL && bin.Op != token.NEQ) {
			return true
		}
		highConfidence := toolSchemaContractExprIsContributionSelector(bin.X) || toolSchemaContractExprIsContributionSelector(bin.Y)
		if !toolSchemaContractExprNamesContribution(bin.X) && !toolSchemaContractExprNamesContribution(bin.Y) {
			return true
		}
		for _, side := range []ast.Expr{bin.X, bin.Y} {
			if name, ok := toolSchemaContractEvalString(side, pkg.consts); ok && toolSchemaContractLooksLikeToolName(name) {
				pkg.allNames[name] = true
				if highConfidence {
					pkg.contributions[name] = true
				}
			}
		}
		return true
	})
}

func toolSchemaContractExprIsContributionSelector(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	return ok && strings.HasSuffix(sel.Sel.Name, "Contribution")
}

func toolSchemaContractExprNamesContribution(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.SelectorExpr:
		return strings.HasSuffix(t.Sel.Name, "Contribution") || t.Sel.Name == "Name"
	case *ast.Ident:
		lower := strings.ToLower(t.Name)
		return lower == "name" || strings.Contains(lower, "contribution")
	}
	return false
}

// toolSchemaContractCollectForArgs records names passed to ext.Methods.For.
func toolSchemaContractCollectForArgs(pkg *toolSchemaContractPkg, file *ast.File) {
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "For" {
			return true
		}
		for _, arg := range call.Args {
			if name, ok := toolSchemaContractEvalString(arg, pkg.consts); ok && toolSchemaContractLooksLikeToolName(name) {
				pkg.allNames[name] = true
				pkg.contributions[name] = true
			}
		}
		return true
	})
}

// toolSchemaContractCollectRegistryKeys records identifier keys in a
// map[string]func(...) handler/registry literal (for example the map a tool
// dispatcher returns). The value type being a function keeps this precise.
func toolSchemaContractCollectRegistryKeys(pkg *toolSchemaContractPkg, file *ast.File) {
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		mapType, ok := lit.Type.(*ast.MapType)
		if !ok {
			return true
		}
		if _, isFunc := mapType.Value.(*ast.FuncType); !isFunc {
			return true
		}
		for _, elt := range lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			name, ok := toolSchemaContractEvalString(key, pkg.consts)
			if !ok || !toolSchemaContractLooksLikeToolName(name) {
				continue
			}
			pkg.allNames[name] = true
			pkg.contributions[name] = true
		}
		return true
	})
}

// toolSchemaContractCollectListHandlers resolves tools.list/actions.list
// returns into read/action name sets.
func toolSchemaContractCollectListHandlers(pkg *toolSchemaContractPkg, file *ast.File) {
	ast.Inspect(file, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		if !toolSchemaContractSwitchIsMethodRouter(sw) {
			return true
		}
		for _, stmt := range sw.Body.List {
			cc, ok := stmt.(*ast.CaseClause)
			if !ok {
				continue
			}
			for _, expr := range cc.List {
				lit, ok := expr.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				method, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				kind, recognized := toolSchemaContractListMethodKind(method)
				if !recognized {
					continue
				}
				names, dynamic, refs := toolSchemaContractNamesFromCase(cc, pkg)
				for _, ref := range refs {
					pkg.listVars[ref] = true
				}
				if dynamic {
					// The recognized tools.list/actions.list return cannot be
					// enumerated; exempt its classification/coverage.
					for _, ref := range refs {
						if info, ok := pkg.vars[ref]; ok {
							info.dynamic = true
							pkg.vars[ref] = info
						}
					}
					pkg.dynamic = true
					continue
				}
				for _, name := range names {
					if kind == "read" {
						pkg.listKinds[name] = "read"
					} else {
						pkg.listKinds[name] = "action"
					}
				}
			}
		}
		return true
	})
}

func toolSchemaContractSwitchIsMethodRouter(sw *ast.SwitchStmt) bool {
	if sw.Tag == nil {
		return false
	}
	// A literal method tag is accepted (switch method { ... }).
	if lit, ok := sw.Tag.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		return true
	}
	// Otherwise the tag must route on a "method" value, possibly wrapped in a
	// call such as strings.TrimPrefix(method, namespace). A selector like
	// change.Method is still a method field; an unrelated phase/state switch
	// (switch in.Phase) is not.
	routed := false
	ast.Inspect(sw.Tag, func(n ast.Node) bool {
		switch t := n.(type) {
		case *ast.Ident:
			if strings.EqualFold(t.Name, "method") {
				routed = true
			}
		case *ast.SelectorExpr:
			if strings.EqualFold(t.Sel.Name, "Method") {
				routed = true
			}
		}
		return !routed
	})
	return routed
}

func toolSchemaContractListMethodKind(method string) (string, bool) {
	// Only the connector namespace methods are the hub's contract. A JSON-RPC
	// "tools/list" served by an extension's own coding-agent server is a
	// separate protocol and is intentionally not classified here.
	switch strings.ToLower(strings.TrimPrefix(method, "connector.")) {
	case "tools.list", "toolslist":
		return "read", true
	case "actions.list", "actionslist":
		return "action", true
	}
	return "", false
}

// toolSchemaContractNamesFromCase finds the returned tool expression of a
// list case and resolves it statically. refs are package slice variables
// referenced anywhere in the return expression, even when resolution fails.
func toolSchemaContractNamesFromCase(cc *ast.CaseClause, pkg *toolSchemaContractPkg) ([]string, bool, []string) {
	var refs []string
	for _, stmt := range cc.Body {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok {
			continue
		}
		for _, result := range ret.Results {
			refs = append(refs, toolSchemaContractReturnVarRefs(result, pkg)...)
			if names, dynamic, found := toolSchemaContractResolveToolExpr(result, pkg, map[string]bool{}); found {
				return names, dynamic, refs
			}
		}
	}
	return nil, false, refs
}

// toolSchemaContractReturnVarRefs collects identifiers that name a known
// package slice variable inside a list return expression (map wrapper, clone
// call, etc.).
func toolSchemaContractReturnVarRefs(expr ast.Expr, pkg *toolSchemaContractPkg) []string {
	var refs []string
	ast.Inspect(expr, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if _, exists := pkg.vars[id.Name]; exists {
				refs = append(refs, id.Name)
			}
		}
		return true
	})
	return refs
}

// toolSchemaContractResolveToolExpr resolves a map literal {"tools": expr},
// an identifier var, a composite literal or a local clone function.
func toolSchemaContractResolveToolExpr(expr ast.Expr, pkg *toolSchemaContractPkg, seen map[string]bool) ([]string, bool, bool) {
	switch e := expr.(type) {
	case *ast.CompositeLit:
		// Enumerates inline tool slices/maps recursively, including the
		// {"tools": [...]} wrapper and []map[string]any{{"name": ...}}.
		names, found, incomplete := toolSchemaContractNamesFromComposite(e, pkg, seen)
		if found || incomplete {
			return names, incomplete, true
		}
		return nil, false, false
	case *ast.Ident:
		if seen[e.Name] {
			return nil, true, true
		}
		seen[e.Name] = true
		defer delete(seen, e.Name)
		info, exists := pkg.vars[e.Name]
		if !exists {
			return nil, true, true
		}
		if info.dynamic {
			return nil, true, true
		}
		return info.names, false, true
	case *ast.CallExpr:
		// slices.Clone(table), pkg.Clone(table), Clone(table) ...
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Clone" && len(e.Args) > 0 {
			return toolSchemaContractResolveToolExpr(e.Args[0], pkg, seen)
		}
		if ident, ok := e.Fun.(*ast.Ident); ok {
			if ident.Name == "Clone" && len(e.Args) > 0 {
				return toolSchemaContractResolveToolExpr(e.Args[0], pkg, seen)
			}
			// A local function returning the table: resolve its return expr.
			if fn := toolSchemaContractFindFunc(pkg.fileNodes, ident.Name); fn != nil {
				if names, dynamic, found := toolSchemaContractFuncReturnNames(fn, pkg, seen); found {
					return names, dynamic, true
				}
			}
		}
		// Method call receiver.Tools() or an unknown function: cannot enumerate.
		return nil, true, true
	case *ast.SelectorExpr:
		// e.g. s.Tools() is a CallExpr; a bare selector cannot enumerate.
		return nil, true, true
	}
	return nil, false, false
}

// toolSchemaContractNamesFromComposite recursively enumerates tool names in
// an inline literal: []Tool{{Name: "x"}}, []map[string]any{{"name": "x"}},
// []string{"x"} and map[string]any{"tools": [...]}. found is true when at
// least one name was extracted; incomplete is true when an entry cannot be
// enumerated statically, which callers treat conservatively as dynamic.
func toolSchemaContractNamesFromComposite(lit *ast.CompositeLit, pkg *toolSchemaContractPkg, seen map[string]bool) ([]string, bool, bool) {
	var names []string
	found := false
	incomplete := false
	for _, elt := range lit.Elts {
		n, f, d := toolSchemaContractToolNamesFromElt(elt, pkg, seen)
		names = append(names, n...)
		if f {
			found = true
		}
		if d {
			incomplete = true
		}
	}
	return names, found, incomplete
}

func toolSchemaContractToolNamesFromElt(elt ast.Expr, pkg *toolSchemaContractPkg, seen map[string]bool) ([]string, bool, bool) {
	switch e := elt.(type) {
	case *ast.CompositeLit:
		return toolSchemaContractNamesFromComposite(e, pkg, seen)
	case *ast.KeyValueExpr:
		isNameKey, isToolsKey := toolSchemaContractToolNameKey(e.Key)
		switch {
		case isNameKey:
			if name, ok := toolSchemaContractEvalString(e.Value, pkg.consts); ok && toolSchemaContractLooksLikeToolName(name) {
				return []string{name}, true, false
			}
			// A name field that cannot be resolved means the list is not fully
			// enumerable.
			return nil, false, true
		case isToolsKey:
			names, dynamic, found := toolSchemaContractResolveToolExpr(e.Value, pkg, seen)
			return names, found, dynamic
		default:
			// description/input_schema/... are not tool names; do not descend
			// into them (their strings would otherwise be mistaken for tools).
			return nil, false, false
		}
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			if name, err := strconv.Unquote(e.Value); err == nil && toolSchemaContractLooksLikeToolName(name) {
				return []string{name}, true, false
			}
		}
		return nil, false, false
	case *ast.Ident, *ast.CallExpr:
		names, dynamic, found := toolSchemaContractResolveToolExpr(e, pkg, seen)
		return names, found, dynamic
	default:
		// BinaryExpr without a resolvable constant, selector, func literal, ...
		return nil, false, true
	}
}

// toolSchemaContractToolNameKey classifies a literal entry key as a tool name
// field (Name/name) or the wrapper tools list ("tools").
func toolSchemaContractToolNameKey(key ast.Expr) (isNameKey, isToolsKey bool) {
	switch k := key.(type) {
	case *ast.Ident:
		return k.Name == "Name", false
	case *ast.BasicLit:
		if k.Kind != token.STRING {
			return false, false
		}
		name, err := strconv.Unquote(k.Value)
		if err != nil {
			return false, false
		}
		return name == "name" || name == "Name", name == "tools"
	}
	return false, false
}

func toolSchemaContractFindFunc(files []*ast.File, name string) *ast.FuncDecl {
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Name.Name == name {
				return fn
			}
		}
	}
	return nil
}

func toolSchemaContractFuncReturnNames(fn *ast.FuncDecl, pkg *toolSchemaContractPkg, seen map[string]bool) ([]string, bool, bool) {
	if fn.Body == nil {
		return nil, false, false
	}
	for _, stmt := range fn.Body.List {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok {
			continue
		}
		for _, result := range ret.Results {
			if names, dynamic, found := toolSchemaContractResolveToolExpr(result, pkg, seen); found {
				return names, dynamic, true
			}
		}
	}
	return nil, false, false
}

// toolSchemaContractMergePkg merges one package's signals into the extension
// registry.
func toolSchemaContractMergePkg(reg *toolSchemaContractGoRegistry, pkg *toolSchemaContractPkg) {
	for name := range pkg.allNames {
		reg.all[name] = true
	}
	for name := range pkg.contributions {
		reg.mcpContributions[name] = true
	}
	for name, kind := range pkg.listKinds {
		reg.all[name] = true
		switch kind {
		case "read":
			reg.read[name] = true
		case "action":
			reg.action[name] = true
		}
	}
	for name, kind := range pkg.fieldKinds {
		switch kind {
		case "read":
			reg.readField[name] = true
		case "action":
			reg.writeField[name] = true
		}
	}
	for name, count := range pkg.duplicateNames {
		if count > reg.duplicates[name] {
			reg.duplicates[name] = count
		}
	}
	// Method surface for the mcp_tools protocol.
	if toolSchemaContractPkgHasMethod(pkg, "describe") {
		reg.hasDescribe = true
	}
	if toolSchemaContractPkgHasMethod(pkg, "do") {
		reg.hasDo = true
	}
}

// toolSchemaContractIsToolishEntry decides whether a Name literal belongs to a
// tool/action registry (used for Go->manifest undeclared detection). The element
// type must look like a tool descriptor; variable names alone are too broad
// (UI form fields also use Name).
func toolSchemaContractIsToolishEntry(entry toolSchemaContractNameEntry) bool {
	typ := strings.ToLower(entry.typeName)
	return strings.Contains(typ, "tool") || strings.Contains(typ, "action") ||
		strings.Contains(typ, "descriptor")
}

// toolSchemaContractPkgHasMethod reports whether the package implements a
// named mcp_tools method ("describe" or "do"). Only two high-confidence
// surfaces count: a case in a method-routing switch (switch method /
// strings.TrimPrefix(method, ...)) and a handler registration map whose values
// are functions (map[string]func(...) or a named ext.Methods/Handler registry).
// An arbitrary data map that happens to use "describe" as a key does not count.
func toolSchemaContractPkgHasMethod(pkg *toolSchemaContractPkg, method string) bool {
	for _, file := range pkg.fileNodes {
		found := false
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SwitchStmt:
				if toolSchemaContractSwitchIsMethodRouter(x) {
					for _, stmt := range x.Body.List {
						cc, ok := stmt.(*ast.CaseClause)
						if !ok {
							continue
						}
						for _, expr := range cc.List {
							if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
								if k, err := strconv.Unquote(lit.Value); err == nil && k == method {
									found = true
								}
							}
						}
					}
				}
			case *ast.CompositeLit:
				if !toolSchemaContractIsHandlerRegistryLit(x) {
					return true
				}
				for _, elt := range x.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, ok := kv.Key.(*ast.BasicLit)
					if !ok || key.Kind != token.STRING {
						continue
					}
					if k, err := strconv.Unquote(key.Value); err == nil && k == method {
						found = true
					}
				}
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

// toolSchemaContractIsHandlerRegistryLit reports whether a composite literal is
// a method/handler registry: an explicit map of functions, or a named registry
// type such as ext.Methods / map[string]ext.Handler.
func toolSchemaContractIsHandlerRegistryLit(lit *ast.CompositeLit) bool {
	switch t := lit.Type.(type) {
	case *ast.MapType:
		if _, isFunc := t.Value.(*ast.FuncType); isFunc {
			return true
		}
		name := strings.ToLower(toolSchemaContractTypeName(t.Value))
		return strings.Contains(name, "func") || strings.Contains(name, "handler") || strings.Contains(name, "method")
	case *ast.Ident:
		name := strings.ToLower(t.Name)
		return toolSchemaContractRegistryTypeName(name)
	case *ast.SelectorExpr:
		name := strings.ToLower(t.Sel.Name)
		return toolSchemaContractRegistryTypeName(name)
	}
	return false
}

func toolSchemaContractRegistryTypeName(lower string) bool {
	return strings.Contains(lower, "method") ||
		strings.Contains(lower, "handler") ||
		strings.Contains(lower, "route") ||
		strings.Contains(lower, "registry") ||
		strings.Contains(lower, "dispatch")
}

// toolSchemaContractLooksLikeToolName is the MCP tool id character shape.
func toolSchemaContractLooksLikeToolName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	if name[0] >= '0' && name[0] <= '9' {
		return false
	}
	return len(name) <= 64
}

// ---------------------------------------------------------------------------
// Go schema literal extraction (classic connector tools)
// ---------------------------------------------------------------------------

// toolSchemaContractGoSchemaPackage evaluates simple package-level schema
// expressions so shared schema variables (gidSchema, ...) resolve.
type toolSchemaContractGoSchemaPackage struct {
	dir       string
	consts    map[string]string
	exprs     map[string]ast.Expr
	funcExprs map[string]ast.Expr
}

// toolSchemaContractScanGoSchemas parses InputSchema/Parameters map literals
// and embedded JSON schema strings in an extension's non-test Go code and
// returns structural findings. Dynamic schemas that cannot be evaluated are
// skipped rather than guessed.
func toolSchemaContractScanGoSchemas(root, extRel, extDir string) []toolSchemaContractFinding {
	var findings []toolSchemaContractFinding

	type parsed struct {
		file *ast.File
		path string
		fset *token.FileSet
	}
	dirFiles := map[string][]*parsed{}
	_ = filepath.WalkDir(extDir, func(full string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		relToExt, _ := filepath.Rel(extDir, full)
		if toolSchemaContractPathHasSegment(relToExt, "testdata") || toolSchemaContractPathHasSegment(relToExt, "vendor") {
			return nil
		}
		fset := token.NewFileSet()
		file, perr := parser.ParseFile(fset, full, nil, parser.ParseComments)
		if perr != nil {
			return nil
		}
		dir := filepath.Dir(full)
		dirFiles[dir] = append(dirFiles[dir], &parsed{
			file: file,
			path: filepath.ToSlash(filepath.Join(extRel, relToExt)),
			fset: fset,
		})
		return nil
	})

	for _, items := range dirFiles {
		files := make([]*ast.File, 0, len(items))
		for _, item := range items {
			files = append(files, item.file)
		}
		pkg := toolSchemaContractBuildSchemaPackage("", files)
		for _, item := range items {
			ast.Inspect(item.file, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CompositeLit:
					findings = append(findings, toolSchemaContractGoLiteralFindings(node, item.path, pkg, item.fset)...)
				case *ast.BasicLit:
					if node.Kind == token.STRING {
						findings = append(findings, toolSchemaContractGoJSONStringFindings(node, item.path, item.fset)...)
					}
				}
				return true
			})
		}
	}
	return findings
}

// toolSchemaContractGoLiteralFindings validates InputSchema/Parameters fields
// on a composite literal.
func toolSchemaContractGoLiteralFindings(lit *ast.CompositeLit, relPath string, pkg *toolSchemaContractGoSchemaPackage, fset *token.FileSet) []toolSchemaContractFinding {
	var findings []toolSchemaContractFinding
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok || (key.Name != "InputSchema" && key.Name != "Parameters") {
			continue
		}
		value, ok := toolSchemaContractEvalSchemaExpr(kv.Value, pkg, map[string]bool{}, 0)
		if !ok {
			continue
		}
		if text, isString := value.(string); isString {
			if schema, parsed := toolSchemaContractParseJSONSchema(text); parsed {
				value = schema
			} else {
				continue
			}
		}
		schema, ok := value.(map[string]any)
		if !ok {
			continue
		}
		toolName := toolSchemaContractEnclosingName(lit)
		line := fset.Position(lit.Pos()).Line
		locator := fmt.Sprintf("Go tool %q (%s:%d) field %s", toolName, relPath, line, key.Name)
		findings = append(findings, toolSchemaContractCheckNode(relPath, locator, "$", schema, true)...)
	}
	return findings
}

// toolSchemaContractGoJSONStringFindings validates raw JSON string constants
// that are themselves JSON Schemas (embedded json.RawMessage content).
func toolSchemaContractGoJSONStringFindings(lit *ast.BasicLit, relPath string, fset *token.FileSet) []toolSchemaContractFinding {
	text, err := strconv.Unquote(lit.Value)
	if err != nil {
		return nil
	}
	schema, ok := toolSchemaContractParseJSONSchema(text)
	if !ok {
		return nil
	}
	line := fset.Position(lit.Pos()).Line
	locator := fmt.Sprintf("Go embedded JSON schema (%s:%d)", relPath, line)
	return toolSchemaContractCheckNode(relPath, locator, "$", schema, true)
}

// toolSchemaContractParseJSONSchema decodes a JSON object that looks like a
// schema and returns it.
func toolSchemaContractParseJSONSchema(text string) (map[string]any, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "{") {
		return nil, false
	}
	var schema map[string]any
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&schema); err != nil || schema == nil {
		return nil, false
	}
	if _, hasType := schema["type"]; !hasType {
		if _, hasProps := schema["properties"]; !hasProps {
			return nil, false
		}
	}
	return schema, true
}

// toolSchemaContractEnclosingName reads a Name field from the same struct
// literal that carries InputSchema.
func toolSchemaContractEnclosingName(lit *ast.CompositeLit) string {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Name" {
			if basic, ok := kv.Value.(*ast.BasicLit); ok && basic.Kind == token.STRING {
				if s, err := strconv.Unquote(basic.Value); err == nil {
					return s
				}
			}
		}
	}
	return ""
}

func toolSchemaContractBuildSchemaPackage(dir string, files []*ast.File) *toolSchemaContractGoSchemaPackage {
	pkg := &toolSchemaContractGoSchemaPackage{
		dir:       dir,
		consts:    map[string]string{},
		exprs:     map[string]ast.Expr{},
		funcExprs: map[string]ast.Expr{},
	}
	var specs []*ast.ValueSpec
	for _, file := range files {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						specs = append(specs, vs)
					}
				}
			case *ast.FuncDecl:
				if d.Body != nil && d.Name != nil {
					if ret := toolSchemaContractFirstReturnExpr(d.Body); ret != nil {
						pkg.funcExprs[d.Name.Name] = ret
					}
				}
			}
		}
	}
	for pass := 0; pass < len(specs)+1; pass++ {
		for _, vs := range specs {
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				if value, ok := toolSchemaContractEvalString(vs.Values[i], pkg.consts); ok {
					pkg.consts[name.Name] = value
				}
				pkg.exprs[name.Name] = vs.Values[i]
			}
		}
	}
	return pkg
}

func toolSchemaContractFirstReturnExpr(body *ast.BlockStmt) ast.Expr {
	for _, stmt := range body.List {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok || len(ret.Results) == 0 {
			continue
		}
		return ret.Results[0]
	}
	return nil
}

// toolSchemaContractEvalSchemaExpr evaluates a constant JSON-like Go expression
// into map/slice/scalar values. Unknown/dynamic expressions return ok=false.
func toolSchemaContractEvalSchemaExpr(expr ast.Expr, pkg *toolSchemaContractGoSchemaPackage, seen map[string]bool, depth int) (any, bool) {
	if depth > 12 {
		return nil, false
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		switch e.Kind {
		case token.STRING:
			s, err := strconv.Unquote(e.Value)
			if err != nil {
				return nil, false
			}
			return s, true
		case token.INT:
			return json.Number(e.Value), true
		case token.FLOAT:
			return json.Number(e.Value), true
		}
		return nil, false
	case *ast.Ident:
		if e.Name == "true" {
			return true, true
		}
		if e.Name == "false" {
			return false, true
		}
		if e.Name == "nil" {
			return nil, true
		}
		if value, ok := pkg.consts[e.Name]; ok {
			return value, true
		}
		if ref, ok := pkg.exprs[e.Name]; ok {
			if seen[e.Name] {
				// A real cycle along the current resolution path.
				return nil, false
			}
			seen[e.Name] = true
			// Backtrack so the same shared schema variable/helper can be
			// referenced again from a sibling property instead of being
			// permanently marked seen and silently skipped.
			defer delete(seen, e.Name)
			return toolSchemaContractEvalSchemaExpr(ref, pkg, seen, depth+1)
		}
		return nil, false
	case *ast.CompositeLit:
		return toolSchemaContractEvalComposite(e, pkg, seen, depth)
	case *ast.ParenExpr:
		return toolSchemaContractEvalSchemaExpr(e.X, pkg, seen, depth)
	case *ast.CallExpr:
		if ident, ok := e.Fun.(*ast.Ident); ok {
			key := "fn:" + ident.Name
			if ref, ok := pkg.funcExprs[ident.Name]; ok {
				if seen[key] {
					return nil, false
				}
				seen[key] = true
				defer delete(seen, key)
				return toolSchemaContractEvalSchemaExpr(ref, pkg, seen, depth+1)
			}
		}
		return nil, false
	}
	return nil, false
}

func toolSchemaContractEvalComposite(lit *ast.CompositeLit, pkg *toolSchemaContractGoSchemaPackage, seen map[string]bool, depth int) (any, bool) {
	// map literal or map/slice typed literal.
	if _, isMap := lit.Type.(*ast.MapType); isMap || toolSchemaContractIsMapLiteral(lit) {
		out := map[string]any{}
		for _, elt := range lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				return nil, false
			}
			key := ""
			haveKey := false
			switch k := kv.Key.(type) {
			case *ast.BasicLit:
				if k.Kind == token.STRING {
					s, err := strconv.Unquote(k.Value)
					if err != nil {
						return nil, false
					}
					key = s
					haveKey = true
				}
			case *ast.Ident:
				if s, ok := pkg.consts[k.Name]; ok {
					key = s
					haveKey = true
				}
			}
			// haveKey distinguishes a real "" key (which must survive so the
			// empty-property-name invariant can flag it) from a key that could
			// not be resolved at all.
			if !haveKey {
				return nil, false
			}
			value, ok := toolSchemaContractEvalSchemaExpr(kv.Value, pkg, seen, depth+1)
			if !ok {
				return nil, false
			}
			out[key] = value
		}
		return out, true
	}
	// slice/array literal.
	var out []any
	for _, elt := range lit.Elts {
		value, ok := toolSchemaContractEvalSchemaExpr(elt, pkg, seen, depth+1)
		if !ok {
			return nil, false
		}
		out = append(out, value)
	}
	return out, true
}

func toolSchemaContractIsMapLiteral(lit *ast.CompositeLit) bool {
	if len(lit.Elts) == 0 {
		return false
	}
	_, ok := lit.Elts[0].(*ast.KeyValueExpr)
	return ok
}

// ---------------------------------------------------------------------------
// Manifest comparison
// ---------------------------------------------------------------------------

// toolSchemaContractManifestTool is one declared mcp_tools contribution.
type toolSchemaContractManifestTool struct {
	id     string
	access string
	schema map[string]any
}

// toolSchemaContractScanExtension compares one extension's manifest tool
// contract with its Go registry and schema sources.
func toolSchemaContractScanExtension(root, extName, extDir, manifestRel string, doc map[string]any, reg *toolSchemaContractGoRegistry) []toolSchemaContractFinding {
	var findings []toolSchemaContractFinding

	contributes, _ := doc["contributes"].(map[string]any)

	// Connector-owned tool/action names live in a different contribution
	// namespace even when the same extension also serves mcp_tools. They are
	// excluded from the MCP undeclared comparison below.
	connectorNames := toolSchemaContractConnectorDeclaredNames(contributes)

	// (a) New structural schema invariants for manifest mcp_tools.
	for _, rawTool := range rcItemList(contributes, "mcp_tools") {
		id := rcString(rawTool, "id")
		for _, field := range []string{"input_schema", "parameters"} {
			schema, ok := rawTool[field].(map[string]any)
			if !ok {
				continue
			}
			findings = append(findings, toolSchemaContractCheckNode(manifestRel, fmt.Sprintf("contributes.mcp_tools %q.%s", id, field), "$", schema, false)...)
		}
	}

	// (b) mcp_tools registration contract.
	if tools := rcItemList(contributes, "mcp_tools"); len(tools) > 0 && reg != nil {
		declared := map[string]toolSchemaContractManifestTool{}
		for _, rawTool := range tools {
			id := rcString(rawTool, "id")
			declared[id] = toolSchemaContractManifestTool{id: id, access: rcString(rawTool, "access")}
		}

		// Orphan declaration: manifest names a tool the Go program never names.
		for _, tool := range tools {
			id := rcString(tool, "id")
			if !reg.all[id] {
				findings = append(findings, toolSchemaContractFinding{
					Rule: toolSchemaContractRuleMCPOrphan, Path: manifestRel,
					Detail: fmt.Sprintf("mcp_tools %q is declared but no Go contribution name, case, .For argument or tool definition file implements it", id),
				})
				continue
			}
			// Read/confirm drift against an explicit Go Read field.
			access := rcString(tool, "access")
			if reg.readField[id] && access != "read" {
				findings = append(findings, toolSchemaContractFinding{
					Rule: toolSchemaContractRuleMCPAccessDrift, Path: manifestRel,
					Detail: fmt.Sprintf("mcp_tools %q is Go Read=true but manifest access is %q (a read-only tool must be \"read\")", id, access),
				})
			}
			if reg.writeField[id] && access == "read" {
				findings = append(findings, toolSchemaContractFinding{
					Rule: toolSchemaContractRuleMCPAccessDrift, Path: manifestRel,
					Detail: fmt.Sprintf("mcp_tools %q is Go Read=false (write) but manifest access is \"read\" (a write tool needs a confirmation surface)", id),
				})
			}
		}

		// Undeclared implementation: high-confidence MCP contribution signals
		// the manifest does not list. Only compare when the registry is static
		// and the extension actually declares a non-empty tool contract. Names
		// owned by the connector tools/actions namespace are skipped even when
		// they appear in the shared Go name universe.
		if !reg.dynamic {
			for name := range reg.mcpContributions {
				if _, ok := declared[name]; ok {
					continue
				}
				if toolSchemaContractIsConnectorName(reg, connectorNames, name) {
					continue
				}
				findings = append(findings, toolSchemaContractFinding{
					Rule: toolSchemaContractRuleMCPUndeclared, Path: manifestRel,
					Detail: fmt.Sprintf("Go implementation registers mcp_tools contribution %q absent from contributes.mcp_tools", name),
				})
			}
		}

		// Write tools must have a describe confirmation surface.
		hasWrite := false
		for _, t := range declared {
			if t.access == "write" || t.access == "mixed" {
				hasWrite = true
			}
		}
		if hasWrite && !reg.hasDescribe {
			findings = append(findings, toolSchemaContractFinding{
				Rule: toolSchemaContractRuleMCPWriteNoConfirm, Path: manifestRel,
				Detail: "manifest declares write/mixed mcp_tools but the program registers no mcp_tools.describe confirmation method",
			})
		}
	}

	// Connector write-policy / agent_tools contract.
	if conns, ok := contributes["connectors"].([]any); ok && reg != nil {
		for _, rawConn := range conns {
			conn, ok := rawConn.(map[string]any)
			if !ok {
				continue
			}
			connID := rcString(conn, "id")
			unlisted := toolSchemaContractStringList(conn["unlisted"])
			writeNames := toolSchemaContractConnectorWriteNames(conn)

			// Exact write-policy actions must be implemented.
			for _, name := range writeNames {
				if toolSchemaContractHasGlob(name) {
					// Patterns are validated for syntax by the server; a pattern
					// that matches nothing is forward-compatible, not an orphan.
					continue
				}
				if !reg.all[name] {
					findings = append(findings, toolSchemaContractFinding{
						Rule: toolSchemaContractRulePolicyUnknown, Path: manifestRel,
						Detail: fmt.Sprintf("connector %q write-policy action %q has no matching Go tool/action name", connID, name),
					})
					continue
				}
				// Confirm/readonly drift: a write-policy action classified as a
				// read-only tool is contradictory. Only when classification is
				// statically known.
				if !reg.dynamic && reg.read[name] && !reg.action[name] {
					findings = append(findings, toolSchemaContractFinding{
						Rule: toolSchemaContractRuleWriteOnReadonly, Path: manifestRel,
						Detail: fmt.Sprintf("connector %q lists %q in a write/confirm policy but the program serves it through tools.list as read-only", connID, name),
					})
				}
			}

			// Exact unlisted names must be implemented too.
			for _, name := range unlisted {
				if toolSchemaContractHasGlob(name) {
					continue
				}
				if !reg.all[name] {
					findings = append(findings, toolSchemaContractFinding{
						Rule: toolSchemaContractRulePolicyUnknown, Path: manifestRel,
						Detail: fmt.Sprintf("connector %q unlisted tool %q has no matching Go tool/action name", connID, name),
					})
				}
			}

			// Note: a read-only tool need not appear in agent_tools. Per the
			// connector protocol, agent_tools only grants coding-Agent access;
			// tools omitted there stay available to the assistant, and unlisted
			// only hides a tool from the model tool list. Requiring every read
			// tool in one of those lists would be a false positive, so no
			// read-tool grant check is enforced here.
		}
	}

	// Duplicate registrations within one static tool list.
	if reg != nil {
		names := make([]string, 0, len(reg.duplicates))
		for name, count := range reg.duplicates {
			if count > 1 {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			findings = append(findings, toolSchemaContractFinding{
				Rule: toolSchemaContractRuleToolDuplicate, Path: manifestRel,
				Detail: fmt.Sprintf("tool/action name %q is registered %d times in one Go list", name, reg.duplicates[name]),
			})
		}
	}

	// Assign stable keys and dedupe.
	seen := map[string]bool{}
	unique := findings[:0]
	for _, f := range findings {
		f.Key = toolSchemaContractFindingKey(f)
		if seen[f.Key] {
			continue
		}
		seen[f.Key] = true
		unique = append(unique, f)
	}
	sort.Slice(unique, func(i, j int) bool {
		if unique[i].Rule != unique[j].Rule {
			return unique[i].Rule < unique[j].Rule
		}
		if unique[i].Detail != unique[j].Detail {
			return unique[i].Detail < unique[j].Detail
		}
		return unique[i].Path < unique[j].Path
	})
	return unique
}

// toolSchemaContractFindingKey is the stable baseline identity.
func toolSchemaContractFindingKey(f toolSchemaContractFinding) string {
	return f.Rule + "|" + f.Path + "|" + f.Detail
}

func toolSchemaContractStringList(raw any) []string {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// toolSchemaContractConnectorWriteNames collects exact write-action names from
// confirm_always, visible_writes[].action and write_policies[].action.
func toolSchemaContractConnectorWriteNames(conn map[string]any) []string {
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	for _, name := range toolSchemaContractStringList(conn["confirm_always"]) {
		add(name)
	}
	for _, key := range []string{"visible_writes", "write_policies"} {
		for _, item := range rcItemList(conn, key) {
			if name := rcString(item, "action"); name != "" {
				add(name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// toolSchemaContractConnectorDeclaredNames collects exact connector-owned
// tool/action names declared in write policies and unlisted entries. Glob
// patterns are skipped because they cannot enumerate concrete names.
func toolSchemaContractConnectorDeclaredNames(contributes map[string]any) map[string]bool {
	names := map[string]bool{}
	for _, conn := range rcItemList(contributes, "connectors") {
		for _, name := range toolSchemaContractConnectorWriteNames(conn) {
			if !toolSchemaContractHasGlob(name) {
				names[name] = true
			}
		}
		for _, name := range toolSchemaContractStringList(conn["unlisted"]) {
			if !toolSchemaContractHasGlob(name) {
				names[name] = true
			}
		}
	}
	return names
}

// toolSchemaContractIsConnectorName reports whether a name is served by the
// connector tools.list/actions.list surface or declared by a connector
// policy, and therefore belongs to the connector rather than mcp_tools
// namespace.
func toolSchemaContractIsConnectorName(reg *toolSchemaContractGoRegistry, declared map[string]bool, name string) bool {
	if declared[name] {
		return true
	}
	return reg.read[name] || reg.action[name]
}

func toolSchemaContractHasGlob(name string) bool {
	return strings.ContainsAny(name, "*?[")
}

// ---------------------------------------------------------------------------
// Baseline loading, update and evaluation
// ---------------------------------------------------------------------------

func toolSchemaContractLoadBaseline(dir string) (toolSchemaContractBaseline, error) {
	b := toolSchemaContractBaseline{Findings: map[string]int{}}
	raw, err := os.ReadFile(filepath.Join(dir, toolSchemaContractBaselineFile))
	if err != nil {
		if os.IsNotExist(err) {
			return b, nil
		}
		return b, err
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return b, err
	}
	if b.Findings == nil {
		b.Findings = map[string]int{}
	}
	return b, nil
}

// toolSchemaContractEvaluateBaseline returns problems for findings not
// covered by the shrink-only baseline (or present above its count).
func toolSchemaContractEvaluateBaseline(findings []toolSchemaContractFinding, baseline toolSchemaContractBaseline) []string {
	counts := map[string]int{}
	for _, f := range findings {
		counts[f.Key]++
	}
	var problems []string
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		allowed := baseline.Findings[key]
		if counts[key] > allowed {
			problems = append(problems, fmt.Sprintf(
				"new or increased tool-schema/contract finding (baseline %d, actual %d): %s\n"+
					"Fix it, or for a directory this task deliberately leaves untouched run "+
					"UPDATE_TOOL_SCHEMA_BASELINE=1 from tools/manifests; the baseline may only shrink.",
				allowed, counts[key], key))
		}
	}
	return problems
}

// toolSchemaContractBaselineRaiseProblems compares the current baseline file
// against the base revision. Every key in the current baseline is checked, so
// a key newly added by hand (absent at the base, previous count 0) is reported
// together with count increases. Keys removed at the base are a shrink and
// are allowed.
func toolSchemaContractBaselineRaiseProblems(current, prev toolSchemaContractBaseline) []string {
	var problems []string
	keys := make([]string, 0, len(current.Findings))
	for key := range current.Findings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		got := current.Findings[key]
		if got > prev.Findings[key] {
			problems = append(problems, fmt.Sprintf(
				"baseline raised for %s (%d -> %d)", key, prev.Findings[key], got))
		}
	}
	return problems
}

// toolSchemaContractUpdateBaseline rewrites the baseline with current keys,
// refusing to add keys or raise counts (shrink-only).
func toolSchemaContractUpdateBaseline(dir string, findings []toolSchemaContractFinding, description string) error {
	path := filepath.Join(dir, toolSchemaContractBaselineFile)
	_, statErr := os.Stat(path)
	existed := statErr == nil
	existing, err := toolSchemaContractLoadBaseline(dir)
	if err != nil {
		return err
	}
	actual := map[string]int{}
	for _, f := range findings {
		actual[f.Key]++
	}
	// A missing baseline is the first introduction of the ratchet: seeding it
	// is allowed. Once it exists, every entry is shrink-only.
	if existed {
		for key, count := range actual {
			if count > existing.Findings[key] {
				return fmt.Errorf("refusing to raise baseline for %s (%d -> %d); fix the underlying contract or move the finding to an explicitly avoided directory", key, existing.Findings[key], count)
			}
		}
	}
	next := toolSchemaContractBaseline{Description: description, Findings: actual}
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, toolSchemaContractBaselineFile), append(raw, '\n'), 0o644)
}

// toolSchemaContractBaselineAtBase loads the baseline from the base git ref so
// the ratchet can compare the baseline itself. Returns ok=false when the file
// did not exist at the base (the PR introducing the ratchet).
func toolSchemaContractBaselineAtBase(t *testing.T, repoRoot, baseRef string) (toolSchemaContractBaseline, bool) {
	t.Helper()
	if baseRef == "" {
		return toolSchemaContractBaseline{}, false
	}
	out, err := toolSchemaContractGitShow(repoRoot, baseRef+":tools/manifests/"+toolSchemaContractBaselineFile)
	if err != nil {
		return toolSchemaContractBaseline{}, false
	}
	var b toolSchemaContractBaseline
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatalf("parse base %s: %v", toolSchemaContractBaselineFile, err)
	}
	if b.Findings == nil {
		b.Findings = map[string]int{}
	}
	return b, true
}

// toolSchemaContractGitShow reads a file from a git revision.
func toolSchemaContractGitShow(repoRoot, spec string) ([]byte, error) {
	cmd := exec.Command("git", "-C", repoRoot, "show", spec)
	return cmd.Output()
}

// ---------------------------------------------------------------------------
// Main repository test
// ---------------------------------------------------------------------------

func TestToolSchemaContractAcrossRepository(t *testing.T) {
	root := rcRepoRoot(t)
	exts, loadFindings := rcLoadExtensions(root)
	if len(loadFindings) != 0 {
		// The runtime/ecosystem gates own manifest parse errors; keep this test
		// focused but do not silently skip unreadable manifests.
		for _, f := range loadFindings {
			t.Errorf("%s", f)
		}
	}
	if len(exts) < rcMinManifestCount {
		t.Fatalf("expected >= %d extensions, found %d", rcMinManifestCount, len(exts))
	}

	// Embedded plugin tool definition files are shared across extensions.
	var findings []toolSchemaContractFinding
	for _, def := range toolSchemaContractDiscoverToolDefs(root) {
		findings = append(findings, toolSchemaContractCheckNode(
			def.relPath, fmt.Sprintf("plugin tool %q", def.name), "$", def.schema, true)...)
	}

	for _, ext := range exts {
		extDir := filepath.Join(root, filepath.FromSlash(ext.relDir))
		var reg *toolSchemaContractGoRegistry
		if toolSchemaContractHasGoFiles(extDir) {
			reg = toolSchemaContractAnalyzeExtension(extDir)
		}
		findings = append(findings, toolSchemaContractScanExtension(
			root, ext.name, extDir, ext.relManifest, ext.doc, reg)...)
		if toolSchemaContractHasGoFiles(extDir) {
			findings = append(findings, toolSchemaContractScanGoSchemas(
				root, ext.relDir, extDir)...)
		}
	}

	// Stable, deduplicated ordering.
	seen := map[string]bool{}
	unique := make([]toolSchemaContractFinding, 0, len(findings))
	for _, f := range findings {
		f.Key = toolSchemaContractFindingKey(f)
		if seen[f.Key] {
			continue
		}
		seen[f.Key] = true
		unique = append(unique, f)
	}
	sort.Slice(unique, func(i, j int) bool {
		if unique[i].Path != unique[j].Path {
			return unique[i].Path < unique[j].Path
		}
		return unique[i].Key < unique[j].Key
	})

	t.Logf("scanned %d extensions; %d tool-schema/contract finding(s)", len(exts), len(unique))

	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := toolSchemaContractLoadBaseline(dir)
	if err != nil {
		t.Fatalf("load baseline: %v", err)
	}

	if os.Getenv(toolSchemaContractUpdateEnv) == "1" {
		desc := baseline.Description
		if desc == "" {
			desc = toolSchemaContractBaselineDescription
		}
		if err := toolSchemaContractUpdateBaseline(dir, unique, desc); err != nil {
			t.Fatal(err)
		}
		baseline, err = toolSchemaContractLoadBaseline(dir)
		if err != nil {
			t.Fatal(err)
		}
	}

	// The baseline itself may only shrink relative to the base revision.
	if prev, ok := toolSchemaContractBaselineAtBase(t, root, os.Getenv(toolSchemaContractBaseSHAEnv)); ok {
		for _, problem := range toolSchemaContractBaselineRaiseProblems(baseline, prev) {
			t.Error(problem)
		}
	}

	for _, problem := range toolSchemaContractEvaluateBaseline(unique, baseline) {
		t.Error(problem)
	}
}

func toolSchemaContractHasGoFiles(extDir string) bool {
	found := false
	_ = filepath.WalkDir(extDir, func(full string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") && !strings.HasSuffix(d.Name(), "_test.go") {
			found = true
		}
		return nil
	})
	return found
}

const toolSchemaContractBaselineDescription = "Shrink-only baseline of cross-extension tool JSON Schema and Go registration contract findings that cannot be fixed in the current change (deliberately deferred or parallel-work directories). Each key is rule|path|detail; counts may stay the same or decrease, never increase. Fix the contract and remove the key, or run UPDATE_TOOL_SCHEMA_BASELINE=1 from tools/manifests after a verified deferral."

// ---------------------------------------------------------------------------
// Schema invariant unit tests
// ---------------------------------------------------------------------------

func toolSchemaContractSchema(t *testing.T, raw string) map[string]any {
	t.Helper()
	var node map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&node); err != nil {
		t.Fatalf("bad test schema: %v", err)
	}
	return node
}

func toolSchemaContractRuleSet(findings []toolSchemaContractFinding) map[string]int {
	out := map[string]int{}
	for _, f := range findings {
		out[f.Rule]++
	}
	return out
}

func TestToolSchemaContractSchemaRejectsEveryIllegalShape(t *testing.T) {
	cases := []struct {
		name   string
		schema string
		want   string
	}{
		{"unknown type name", `{"type":"widget"}`, toolSchemaContractRuleTypeInvalid},
		{"unknown name in type list", `{"type":["string","widget"]}`, toolSchemaContractRuleTypeInvalid},
		{"type must be string or list", `{"type":7}`, toolSchemaContractRuleTypeInvalid},
		{"empty type array", `{"type":[]}`, toolSchemaContractRuleTypeInvalid},
		{"array without items", `{"type":"array"}`, toolSchemaContractRuleArrayItemsMissing},
		{"items wrong kind", `{"type":"array","items":"string"}`, toolSchemaContractRuleItemsInvalid},
		{"items invalid on object node", `{"type":"object","items":"string"}`, toolSchemaContractRuleItemsInvalid},
		{"items invalid on union node", `{"type":["string","array"],"items":123}`, toolSchemaContractRuleItemsInvalid},
		{"enum not an array", `{"type":"string","enum":"x"}`, toolSchemaContractRuleEnumInvalid},
		{"empty enum", `{"type":"string","enum":[]}`, toolSchemaContractRuleEnumEmpty},
		{"enum value incompatible", `{"type":"integer","enum":[1,"x"]}`, toolSchemaContractRuleEnumTypeMismatch},
		{"enum bool is not integer", `{"type":"integer","enum":[true]}`, toolSchemaContractRuleEnumTypeMismatch},
		{"length order", `{"type":"string","minLength":9,"maxLength":3}`, toolSchemaContractRuleLengthOrder},
		{"items order", `{"type":"array","items":{},"minItems":9,"maxItems":3}`, toolSchemaContractRuleItemsOrder},
		{"empty property name", `{"type":"object","properties":{"":{"type":"string"}}}`, toolSchemaContractRulePropertyEmpty},
		{"property value not object", `{"type":"object","properties":{"a":"string"}}`, toolSchemaContractRulePropertyInvalid},
		{"property value boolean", `{"type":"object","properties":{"a":true}}`, toolSchemaContractRulePropertyInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := toolSchemaContractCheckNode("ext/x.json", "tool", "$",
				toolSchemaContractSchema(t, tc.schema), true)
			if _, ok := toolSchemaContractRuleSet(findings)[tc.want]; !ok {
				for _, f := range findings {
					t.Logf("got %s: %s", f.Rule, f.Detail)
				}
				t.Fatalf("expected rule %s for %s", tc.want, tc.schema)
			}
		})
	}
}

func TestToolSchemaContractRequiredReference(t *testing.T) {
	schema := toolSchemaContractSchema(t, `{"type":"object","properties":{"a":{"type":"string"}},"required":["missing","a",7]}`)
	findings := toolSchemaContractCheckNode("ext/tools.json", "tool", "$", schema, true)
	rules := toolSchemaContractRuleSet(findings)
	if rules[toolSchemaContractRuleRequiredMissing] != 2 {
		t.Fatalf("want two required findings (missing + non-string), got %v: %v", rules, findings)
	}

	// The runtime contract already owns required references for manifest
	// mcp_tools; manifest mode must not duplicate that rule.
	manifestFindings := toolSchemaContractCheckNode("ext/persona-extension.json", "tool", "$", schema, false)
	for _, f := range manifestFindings {
		if f.Rule == toolSchemaContractRuleRequiredMissing {
			t.Fatalf("manifest mode must leave required checks to runtime gate: %s", f)
		}
	}
}

func TestToolSchemaContractLegalNestedSchemasPass(t *testing.T) {
	legal := []string{
		`{"type":"object","required":["a"],"properties":{"a":{"type":"string","minLength":1,"maxLength":5},"b":{"type":"array","items":{"type":"integer","minimum":0,"maximum":3},"minItems":0,"maxItems":2},"c":{"type":["string","null"],"enum":["x",null]}}}`,
		`{"type":"object","properties":{"d":{"allOf":[{"type":"string"}],"anyOf":[{"type":"integer"}],"oneOf":[{"type":"boolean"}]}}}`,
		`{"type":"array","items":[{"type":"string"},{"type":"integer"}]}`,
		`{"type":"object","$defs":{"ref":{"type":"string","minLength":1}},"properties":{"e":{"$ref":"#/$defs/ref"}}}`,
		`{"type":"object","properties":{"f":{"type":"object","properties":{"g":{"type":"array","items":{"type":"string"}}}}}}`,
		`{"type":"string","enum":["a","b"]}`,
		`{"type":"integer","minimum":1,"maximum":1}`,
		// A well-formed items schema on a non-exact-array node is not an error.
		`{"type":"object","items":{"type":"string"}}`,
		`{"type":["string","array"],"items":{"type":"integer"}}`,
	}
	for i, raw := range legal {
		findings := toolSchemaContractCheckNode("ext/x.json", "tool", "$",
			toolSchemaContractSchema(t, raw), true)
		if len(findings) != 0 {
			t.Fatalf("legal schema %d rejected: %v", i, findings)
		}
	}
}

func TestToolSchemaContractUnionArrayTypeDoesNotRequireItems(t *testing.T) {
	// A type union that includes "array" may leave items unconstrained.
	schema := toolSchemaContractSchema(t, `{"type":["string","number","array","null"]}`)
	if findings := toolSchemaContractCheckNode("x", "l", "$", schema, false); len(findings) != 0 {
		t.Fatalf("union type should pass: %v", findings)
	}
}

// ---------------------------------------------------------------------------
// Embedded tool definition discovery
// ---------------------------------------------------------------------------

func TestToolSchemaContractDiscoverToolDefsSkipsFixtures(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "extensions", "alpha")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	good := `[{"name":"alpha_ok","input_schema":{"type":"object","properties":{"a":{"type":"array"}}}}]`
	if err := os.WriteFile(filepath.Join(dir, "tools.json"), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	fixtureDir := filepath.Join(dir, "testdata")
	if err := os.MkdirAll(fixtureDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bad := `[{"name":"alpha_fixture","input_schema":{"type":"array"}}]`
	if err := os.WriteFile(filepath.Join(fixtureDir, "tools.json"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	defs := toolSchemaContractDiscoverToolDefs(root)
	if len(defs) != 1 || defs[0].name != "alpha_ok:input_schema" {
		t.Fatalf("want only the production tool def, got %+v", defs)
	}
	findings := toolSchemaContractCheckNode(defs[0].relPath, "tool", "$", defs[0].schema, true)
	if len(findings) != 1 || findings[0].Rule != toolSchemaContractRuleArrayItemsMissing {
		t.Fatalf("expected one array-items finding, got %v", findings)
	}
}

// ---------------------------------------------------------------------------
// Registration AST contract tests
// ---------------------------------------------------------------------------

func toolSchemaContractWriteExt(t *testing.T, root, name, manifest string, src map[string]string) string {
	t.Helper()
	dir := filepath.Join(root, "extensions", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "persona-extension.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	for file, content := range src {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func toolSchemaContractScanExt(t *testing.T, root, name, dir, manifest string) []toolSchemaContractFinding {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(manifest), &doc); err != nil {
		t.Fatal(err)
	}
	reg := toolSchemaContractAnalyzeExtension(dir)
	rel := "extensions/" + name + "/persona-extension.json"
	return toolSchemaContractScanExtension(root, name, dir, rel, doc, reg)
}

const toolSchemaContractMCPManifest = `{
  "contributes": {"mcp_tools": [
    {"id":"alpha_read","access":"read","input_schema":{"type":"object"}},
    {"id":"alpha_write","access":"write","input_schema":{"type":"object"}}
  ]}
}`

func TestToolSchemaContractMCPOrphanAndUndeclared(t *testing.T) {
	root := t.TempDir()
	src := map[string]string{"main.go": `package main
type params struct{ Contribution string }
func h(p params) {
	switch p.Contribution {
	case "alpha_read":
	case "alpha_write":
	case "alpha_extra":
	}
}
`}
	dir := toolSchemaContractWriteExt(t, root, "alpha", toolSchemaContractMCPManifest, src)
	findings := toolSchemaContractScanExt(t, root, "alpha", dir, toolSchemaContractMCPManifest)
	rules := toolSchemaContractRuleSet(findings)
	if rules[toolSchemaContractRuleMCPUndeclared] != 1 {
		t.Fatalf("want one undeclared alpha_extra, got %v", findings)
	}

	// A declared tool with no implementation is an orphan.
	orphanSrc := map[string]string{"main.go": `package main
type params struct{ Contribution string }
func h(p params) { switch p.Contribution { case "alpha_read": } }
`}
	dir2 := toolSchemaContractWriteExt(t, root, "beta", toolSchemaContractMCPManifest, orphanSrc)
	findings2 := toolSchemaContractScanExt(t, root, "beta", dir2, toolSchemaContractMCPManifest)
	if toolSchemaContractRuleSet(findings2)[toolSchemaContractRuleMCPOrphan] != 1 {
		t.Fatalf("want one orphan alpha_write, got %v", findings2)
	}
}

func TestToolSchemaContractMCPWriteRequiresDescribe(t *testing.T) {
	root := t.TempDir()
	manifest := `{"contributes":{"mcp_tools":[{"id":"alpha_read","access":"read","input_schema":{"type":"object"}},{"id":"alpha_write","access":"write","input_schema":{"type":"object"}}]}}`
	// call only; no describe surface.
	dir := toolSchemaContractWriteExt(t, root, "alpha", manifest, map[string]string{"main.go": `package main
type params struct{ Contribution string }
func call(p params) { switch p.Contribution { case "alpha_read", "alpha_write": } }
`})
	findings := toolSchemaContractScanExt(t, root, "alpha", dir, manifest)
	if toolSchemaContractRuleSet(findings)[toolSchemaContractRuleMCPWriteNoConfirm] != 1 {
		t.Fatalf("want write-without-describe, got %v", findings)
	}

	// A describe method removes the finding.
	dir2 := toolSchemaContractWriteExt(t, root, "beta", manifest, map[string]string{"main.go": `package main
func handle(method string) { switch method { case "describe": } }
`})
	findings2 := toolSchemaContractScanExt(t, root, "beta", dir2, manifest)
	if toolSchemaContractRuleSet(findings2)[toolSchemaContractRuleMCPWriteNoConfirm] != 0 {
		t.Fatalf("describe present should pass, got %v", findings2)
	}
}

func TestToolSchemaContractAccessDriftFromReadField(t *testing.T) {
	root := t.TempDir()
	manifest := `{"contributes":{"mcp_tools":[
		{"id":"alpha_read","access":"write","input_schema":{"type":"object"}},
		{"id":"alpha_write","access":"read","input_schema":{"type":"object"}}
	]}}`
	src := map[string]string{"tools.go": `package main
type Tool struct{ Name string; Read bool }
var table = []Tool{
	{Name: "alpha_read", Read: true},
	{Name: "alpha_write"},
}
`}
	dir := toolSchemaContractWriteExt(t, root, "alpha", manifest, src)
	findings := toolSchemaContractScanExt(t, root, "alpha", dir, manifest)
	if got := toolSchemaContractRuleSet(findings)[toolSchemaContractRuleMCPAccessDrift]; got != 2 {
		t.Fatalf("want two access drift findings, got %d: %v", got, findings)
	}
}

const toolSchemaContractConnectorManifest = `{
  "contributes": {"connectors": [{
    "id":"alpha",
    "agent_tools":["alpha_*"],
    "confirm_always":["alpha_delete"],
    "visible_writes":[{"action":"alpha_comment","audience":"human_external"}]
  }]}
}`

func TestToolSchemaContractConnectorConsistent(t *testing.T) {
	root := t.TempDir()
	src := map[string]string{"app.go": `package main
type tool struct{ Name string }
var readTools = []tool{{Name:"alpha_list"}}
var actionTools = []tool{{Name:"alpha_delete"},{Name:"alpha_comment"}}
func connector(method string) any {
	switch method {
	case "tools.list":
		return map[string]any{"tools": readTools}
	case "actions.list":
		return map[string]any{"tools": actionTools}
	}
	return nil
}
`}
	dir := toolSchemaContractWriteExt(t, root, "alpha", toolSchemaContractConnectorManifest, src)
	findings := toolSchemaContractScanExt(t, root, "alpha", dir, toolSchemaContractConnectorManifest)
	if len(findings) != 0 {
		t.Fatalf("consistent connector should pass: %v", findings)
	}
}

func TestToolSchemaContractConnectorDriftAndOrphan(t *testing.T) {
	root := t.TempDir()
	manifest := `{"contributes":{"connectors":[{"id":"alpha","agent_tools":["alpha_*"],"confirm_always":["alpha_delete","alpha_ghost"]}]}}`
	// alpha_delete is listed read-only and there is an undeclared read tool;
	// alpha_ghost is declared in confirm_always but never implemented.
	src := map[string]string{"app.go": `package main
type tool struct{ Name string }
var readTools = []tool{{Name:"alpha_delete"},{Name:"beta_other"}}
func connector(method string) any {
	switch method { case "tools.list": return map[string]any{"tools": readTools} }
	return nil
}
`}
	dir := toolSchemaContractWriteExt(t, root, "alpha", manifest, src)
	findings := toolSchemaContractScanExt(t, root, "alpha", dir, manifest)
	rules := toolSchemaContractRuleSet(findings)
	if rules[toolSchemaContractRuleWriteOnReadonly] != 1 {
		t.Errorf("want write-on-readonly, got %v", findings)
	}
	// beta_other is an assistant-only read tool omitted from agent_tools and
	// unlisted; that is allowed, so no grant/declaration finding is raised.
	for _, f := range findings {
		if strings.Contains(f.Detail, "beta_other") {
			t.Errorf("assistant-only read tool must not be rejected: %v", findings)
		}
	}
	if rules[toolSchemaContractRulePolicyUnknown] != 1 {
		t.Errorf("want policy-unknown alpha_ghost, got %v", findings)
	}
}

func TestToolSchemaContractAssistantOnlyReadToolNeedsNoAgentGrant(t *testing.T) {
	root := t.TempDir()
	// agent_tools only grants coding Agents. A read tool served by tools.list
	// that is neither globbed nor unlisted stays available to the assistant and
	// must not be flagged.
	manifest := `{"contributes":{"connectors":[{"id":"alpha","agent_tools":["alpha_agent_*"]}]}}`
	src := map[string]string{"app.go": `package main
type tool struct{ Name string }
var readTools = []tool{{Name:"alpha_assistant_only"}}
func connector(method string) any {
	switch method {
	case "tools.list":
		return map[string]any{"tools": readTools}
	}
	return nil
}
`}
	dir := toolSchemaContractWriteExt(t, root, "alpha", manifest, src)
	findings := toolSchemaContractScanExt(t, root, "alpha", dir, manifest)
	if len(findings) != 0 {
		t.Fatalf("assistant-only read tool should be allowed: %v", findings)
	}
}

func TestToolSchemaContractDuplicateWithinOneList(t *testing.T) {
	root := t.TempDir()
	manifest := `{"contributes":{"connectors":[{"id":"alpha","agent_tools":["alpha_*"]}]}}`
	src := map[string]string{"app.go": `package main
type tool struct{ Name string }
var readTools = []tool{{Name:"alpha_one"},{Name:"alpha_one"}}
`}
	dir := toolSchemaContractWriteExt(t, root, "alpha", manifest, src)
	findings := toolSchemaContractScanExt(t, root, "alpha", dir, manifest)
	if toolSchemaContractRuleSet(findings)[toolSchemaContractRuleToolDuplicate] != 1 {
		t.Fatalf("want one duplicate finding, got %v", findings)
	}
}

func TestToolSchemaContractConstConcatenationResolves(t *testing.T) {
	root := t.TempDir()
	manifest := `{"contributes":{"connectors":[{"id":"alpha","confirm_always":["alpha_save"]}]}}`
	src := map[string]string{"app.go": `package main
const id = "alpha"
const save = id + "_save"
type tool struct{ Name string }
var actionTools = []tool{{Name: save}}
`}
	dir := toolSchemaContractWriteExt(t, root, "alpha", manifest, src)
	findings := toolSchemaContractScanExt(t, root, "alpha", dir, manifest)
	if toolSchemaContractRuleSet(findings)[toolSchemaContractRulePolicyUnknown] != 0 {
		t.Fatalf("concatenated const should resolve alpha_save: %v", findings)
	}
}

func TestToolSchemaContractDynamicListsAreExemptFromCoverage(t *testing.T) {
	root := t.TempDir()
	manifest := `{"contributes":{"connectors":[{"id":"alpha","agent_tools":["alpha_*"]}]}}`
	src := map[string]string{"app.go": `package main
type tool struct{ Name string }
var readTools = []tool{}
func init() {
	for _, n := range names() {
		readTools = append(readTools, tool{Name: n})
	}
}
func names() []string { return nil }
`}
	dir := toolSchemaContractWriteExt(t, root, "alpha", manifest, src)
	reg := toolSchemaContractAnalyzeExtension(dir)
	if !reg.dynamic {
		t.Fatalf("expected dynamic registry detection")
	}
	// The runtime-built list cannot be enumerated, so coverage/classification
	// checks stay silent instead of guessing.
	if findings := toolSchemaContractScanExt(t, root, "alpha", dir, manifest); len(findings) != 0 {
		t.Fatalf("dynamic list must be exempt from coverage: %v", findings)
	}
}

// ---------------------------------------------------------------------------
// Baseline ratchet unit tests
// ---------------------------------------------------------------------------

func TestToolSchemaContractBaselineEvaluationAndShrinkOnlyUpdate(t *testing.T) {
	dir := t.TempDir()
	findings := []toolSchemaContractFinding{
		{Rule: "r1", Path: "p", Detail: "d1", Key: "r1|p|d1"},
	}

	baseline, err := toolSchemaContractLoadBaseline(dir)
	if err != nil {
		t.Fatal(err)
	}
	if problems := toolSchemaContractEvaluateBaseline(findings, baseline); len(problems) != 1 {
		t.Fatalf("want one uncovered problem, got %v", problems)
	}

	// Recording the finding passes.
	if err := toolSchemaContractUpdateBaseline(dir, findings, "desc"); err != nil {
		t.Fatal(err)
	}
	baseline, err = toolSchemaContractLoadBaseline(dir)
	if err != nil {
		t.Fatal(err)
	}
	if problems := toolSchemaContractEvaluateBaseline(findings, baseline); len(problems) != 0 {
		t.Fatalf("baselined finding must pass: %v", problems)
	}

	// A new key cannot be added through the update path.
	newFindings := append(findings, toolSchemaContractFinding{
		Rule: "r2", Path: "p", Detail: "d2", Key: "r2|p|d2",
	})
	if err := toolSchemaContractUpdateBaseline(dir, newFindings, "desc"); err == nil {
		t.Fatal("update must refuse a newly added key")
	}

	// Shrinking (removing the finding) is allowed and rewrites the file.
	if err := toolSchemaContractUpdateBaseline(dir, nil, "desc"); err != nil {
		t.Fatalf("shrink update should succeed: %v", err)
	}
	baseline, err = toolSchemaContractLoadBaseline(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(baseline.Findings) != 0 {
		t.Fatalf("expected empty baseline after shrink, got %v", baseline.Findings)
	}
}

func TestToolSchemaContractBaselineRoundTrip(t *testing.T) {
	dir := t.TempDir()
	baseline := toolSchemaContractBaseline{
		Description: "x",
		Findings:    map[string]int{"k": 1},
	}
	raw, err := json.MarshalIndent(baseline, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, toolSchemaContractBaselineFile), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := toolSchemaContractLoadBaseline(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Findings["k"] != 1 || loaded.Description != "x" {
		t.Fatalf("round trip mismatch: %+v", loaded)
	}
}

func toolSchemaContractParseSchemaPkg(t *testing.T, src string) *toolSchemaContractGoSchemaPackage {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "schema.go", src, 0)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	return toolSchemaContractBuildSchemaPackage("", []*ast.File{file})
}

func TestToolSchemaContractSharedSchemaVarAndHelperReuseResolve(t *testing.T) {
	// The same shared variable and helper are referenced twice in one schema.
	// The seen map must backtrack after each resolution so the second reference
	// is not silently skipped and the whole schema is not dropped.
	pkg := toolSchemaContractParseSchemaPkg(t, `package x
var shared = map[string]any{"type": "string"}
var schema = map[string]any{
  "properties": map[string]any{"a": shared, "b": shared},
}
func helper() map[string]any { return map[string]any{"type": "integer"} }
var helperSchema = map[string]any{
  "properties": map[string]any{"a": helper(), "b": helper()},
}
`)
	for _, name := range []string{"schema", "helperSchema"} {
		value, ok := toolSchemaContractEvalSchemaExpr(pkg.exprs[name], pkg, map[string]bool{}, 0)
		if !ok {
			t.Fatalf("schema %s should evaluate despite repeated references", name)
		}
		root, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("schema %s must be an object", name)
		}
		props, ok := root["properties"].(map[string]any)
		if !ok || len(props) != 2 {
			t.Fatalf("schema %s should retain both properties, got %#v", name, root["properties"])
		}
		for _, child := range props {
			if _, ok := child.(map[string]any); !ok {
				t.Fatalf("shared schema reference was not resolved: %#v", child)
			}
		}
	}

	// An explicit empty-string key survives evaluation so the property-name
	// invariant can report it instead of the whole schema being skipped.
	emptyKeyPkg := toolSchemaContractParseSchemaPkg(t, `package x
var schema = map[string]any{"properties": map[string]any{"": map[string]any{"type": "string"}}}
`)
	value, ok := toolSchemaContractEvalSchemaExpr(emptyKeyPkg.exprs["schema"], emptyKeyPkg, map[string]bool{}, 0)
	if !ok {
		t.Fatal("empty-string map key should be a valid evaluable key")
	}
	props := value.(map[string]any)["properties"].(map[string]any)
	if _, present := props[""]; !present {
		t.Fatalf("empty key lost during evaluation: %#v", props)
	}
	findings := toolSchemaContractCheckNode("ext/x.go", "Go schema", "$", value.(map[string]any), true)
	if toolSchemaContractRuleSet(findings)[toolSchemaContractRulePropertyEmpty] != 1 {
		t.Fatalf("want empty property name finding, got %v", findings)
	}
}

func TestToolSchemaContractDynamicAppendScopedToToolLists(t *testing.T) {
	root := t.TempDir()
	// An unrelated string slice appended in init must not disable the package
	// gate; the alpha_extra contribution is still detected as undeclared.
	manifest := toolSchemaContractMCPManifest
	src := map[string]string{"main.go": `package main
type params struct{ Contribution string }
func call(p params) {
	switch p.Contribution {
	case "alpha_read", "alpha_extra":
	}
}
var scratch = []string{}
func init() { scratch = append(scratch, "unrelated") }
`}
	dir := toolSchemaContractWriteExt(t, root, "alpha", manifest, src)
	reg := toolSchemaContractAnalyzeExtension(dir)
	if reg.dynamic {
		t.Fatalf("an unrelated slice append must not mark the registry dynamic")
	}
	findings := toolSchemaContractScanExt(t, root, "alpha", dir, manifest)
	if got := toolSchemaContractRuleSet(findings)[toolSchemaContractRuleMCPUndeclared]; got != 1 {
		t.Fatalf("want undeclared alpha_extra despite unrelated append, got %v", findings)
	}
}

func TestToolSchemaContractCloneSelectorResolvesToolList(t *testing.T) {
	root := t.TempDir()
	manifest := `{"contributes":{"connectors":[{"id":"alpha","agent_tools":["alpha_*"]}]}}`
	src := map[string]string{"app.go": `package main
type tool struct{ Name string }
var readTools = []tool{{Name:"alpha_list"}}
func connector(method string) any {
	switch method {
	case "tools.list":
		return slices.Clone(readTools)
	}
	return nil
}
`}
	dir := toolSchemaContractWriteExt(t, root, "alpha", manifest, src)
	reg := toolSchemaContractAnalyzeExtension(dir)
	if reg.dynamic {
		t.Fatalf("slices.Clone of a static tool list must not be dynamic")
	}
	if !reg.read["alpha_list"] {
		t.Fatalf("alpha_list should be classified read, got read=%v", reg.read)
	}
	findings := toolSchemaContractScanExt(t, root, "alpha", dir, manifest)
	if len(findings) != 0 {
		t.Fatalf("cloned read list should be consistent: %v", findings)
	}
}

func TestToolSchemaContractPkgHasMethodPrecision(t *testing.T) {
	root := t.TempDir()
	manifest := `{"contributes":{"mcp_tools":[
		{"id":"alpha_read","access":"read","input_schema":{"type":"object"}},
		{"id":"alpha_write","access":"write","input_schema":{"type":"object"}}
	]}}`
	contribution := `package main
type params struct{ Contribution string }
func call(p params) { switch p.Contribution { case "alpha_read", "alpha_write": } }
`
	// A data map that happens to use "describe" as a key is not a handler
	// registry and must not satisfy the describe-surface requirement.
	dataSrc := map[string]string{"main.go": contribution + `
var data = map[string]any{"describe": "a description", "do": 42}
`}
	dataDir := toolSchemaContractWriteExt(t, root, "data", manifest, dataSrc)
	dataFindings := toolSchemaContractScanExt(t, root, "data", dataDir, manifest)
	if got := toolSchemaContractRuleSet(dataFindings)[toolSchemaContractRuleMCPWriteNoConfirm]; got != 1 {
		t.Fatalf("data map key must not count as describe method, got %v", dataFindings)
	}

	// A method-routing switch satisfies it, including a trimmed method tag.
	routerSrc := map[string]string{"main.go": contribution + `
func handle(method string) {
	switch strings.TrimPrefix(method, "mcp.") {
	case "describe":
	case "do":
	}
}
`}
	routerDir := toolSchemaContractWriteExt(t, root, "router", manifest, routerSrc)
	routerFindings := toolSchemaContractScanExt(t, root, "router", routerDir, manifest)
	if got := toolSchemaContractRuleSet(routerFindings)[toolSchemaContractRuleMCPWriteNoConfirm]; got != 0 {
		t.Fatalf("method router should satisfy describe surface, got %v", routerFindings)
	}

	// A named handler registry (ext.Methods) also satisfies it.
	registrySrc := map[string]string{"main.go": contribution + `
var methods = ext.Methods{"describe": describeHandler, "do": doHandler}
func describeHandler() {}
func doHandler() {}
`}
	registryDir := toolSchemaContractWriteExt(t, root, "registry", manifest, registrySrc)
	registryFindings := toolSchemaContractScanExt(t, root, "registry", registryDir, manifest)
	if got := toolSchemaContractRuleSet(registryFindings)[toolSchemaContractRuleMCPWriteNoConfirm]; got != 0 {
		t.Fatalf("handler registry should satisfy describe surface, got %v", registryFindings)
	}
}

func TestToolSchemaContractBaselineRaiseDetectsNewKey(t *testing.T) {
	prev := toolSchemaContractBaseline{Findings: map[string]int{"a": 1}}
	current := toolSchemaContractBaseline{Findings: map[string]int{"a": 2, "b": 1}}
	problems := toolSchemaContractBaselineRaiseProblems(current, prev)
	if len(problems) != 2 {
		t.Fatalf("want increase of a and new key b, got %v", problems)
	}

	// Shrink and removal are allowed, including a key dropped entirely.
	shrunk := toolSchemaContractBaseline{Findings: map[string]int{"a": 1}}
	if got := toolSchemaContractBaselineRaiseProblems(shrunk, prev); len(got) != 0 {
		t.Fatalf("equal count must not be a raise: %v", got)
	}
	empty := toolSchemaContractBaseline{Findings: map[string]int{}}
	if got := toolSchemaContractBaselineRaiseProblems(empty, prev); len(got) != 0 {
		t.Fatalf("removing keys is a shrink and must pass: %v", got)
	}
}

func TestToolSchemaContractMCPAndConnectorNamespacesAreSeparate(t *testing.T) {
	root := t.TempDir()
	manifest := `{"contributes": {
	  "mcp_tools": [{"id":"alpha_mcp_read","access":"read","input_schema":{"type":"object"}}],
	  "connectors": [{"id":"alpha","agent_tools":["alpha_*"]}]
	}}`
	src := map[string]string{"main.go": `package main
type params struct{ Contribution string }
func call(p params) {
	switch p.Contribution {
	case "alpha_mcp_read", "alpha_mcp_extra":
	}
}
type tool struct{ Name string }
var readTools = []tool{{Name:"alpha_conn_read"}}
func connector(method string) any {
	switch method {
	case "tools.list":
		return map[string]any{"tools": readTools}
	}
	return nil
}
`}
	dir := toolSchemaContractWriteExt(t, root, "alpha", manifest, src)
	findings := toolSchemaContractScanExt(t, root, "alpha", dir, manifest)
	rules := toolSchemaContractRuleSet(findings)
	if rules[toolSchemaContractRuleMCPUndeclared] != 1 {
		t.Fatalf("want exactly one MCP undeclared alpha_mcp_extra, got %v", findings)
	}
	for _, f := range findings {
		if strings.Contains(f.Detail, "alpha_conn_read") {
			t.Fatalf("connector tool must not be compared as an mcp_tools contribution: %v", findings)
		}
	}
}

func TestToolSchemaContractInlineToolListsEnumerated(t *testing.T) {
	root := t.TempDir()
	manifest := `{"contributes":{"connectors":[{"id":"alpha","agent_tools":["alpha_*"]}]}}`

	// Rayneo-style inline []map[string]any with lowercase "name" inside the
	// {"tools": [...]} wrapper.
	mapSrc := map[string]string{"app.go": `package main
func connector(method string) any {
	switch method {
	case "tools.list":
		return map[string]any{"tools": []any{map[string]any{"name": "alpha_inline"}}}
	}
	return nil
}
`}
	mapDir := toolSchemaContractWriteExt(t, root, "maplist", manifest, mapSrc)
	mapReg := toolSchemaContractAnalyzeExtension(mapDir)
	if mapReg.dynamic {
		t.Fatalf("inline literal map list should enumerate statically")
	}
	if !mapReg.read["alpha_inline"] {
		t.Fatalf("alpha_inline should be classified read, got %v", mapReg.read)
	}
	if findings := toolSchemaContractScanExt(t, root, "maplist", mapDir, manifest); len(findings) != 0 {
		t.Fatalf("inline map list should be consistent: %v", findings)
	}

	// Direct inline struct slice returned from actions.list.
	structSrc := map[string]string{"app.go": `package main
type tool struct{ Name string }
func connector(method string) any {
	switch method {
	case "actions.list":
		return []tool{{Name: "alpha_action"}}
	}
	return nil
}
`}
	structDir := toolSchemaContractWriteExt(t, root, "structlist", manifest, structSrc)
	structReg := toolSchemaContractAnalyzeExtension(structDir)
	if structReg.dynamic {
		t.Fatalf("inline struct slice should enumerate statically")
	}
	if !structReg.action["alpha_action"] {
		t.Fatalf("alpha_action should be classified action, got %v", structReg.action)
	}

	// An element that cannot be resolved conservatively marks the list dynamic
	// rather than silently returning nothing.
	dynSrc := map[string]string{"app.go": `package main
func connector(method string) any {
	switch method {
	case "tools.list":
		return []any{someToolName()}
	}
	return nil
}
`}
	dynDir := toolSchemaContractWriteExt(t, root, "dynlist", manifest, dynSrc)
	if reg := toolSchemaContractAnalyzeExtension(dynDir); !reg.dynamic {
		t.Fatalf("unresolvable inline element must mark the list dynamic")
	}
}

func TestToolSchemaContractRecursesIntoPrefixItemsAdditionalItemsDependencies(t *testing.T) {
	schema := toolSchemaContractSchema(t, `{
	  "type":"object",
	  "prefixItems":[{"type":"array"}],
	  "additionalItems":{"properties":{"":{"type":"string"}}},
	  "dependencies":{"foo":{"properties":{"":{"type":"string"}}},"bar":["a","b"]}
	}`)
	findings := toolSchemaContractCheckNode("ext/x.json", "tool", "$", schema, true)
	rules := toolSchemaContractRuleSet(findings)
	if rules[toolSchemaContractRuleArrayItemsMissing] != 1 {
		t.Fatalf("want nested prefixItems array finding, got %v", findings)
	}
	if rules[toolSchemaContractRulePropertyEmpty] != 2 {
		t.Fatalf("want empty property in additionalItems and dependencies, got %v", findings)
	}

	// A well-formed schema-form dependency and prefix/additional items pass;
	// the string-array dependency form is not a schema and is not traversed.
	legal := toolSchemaContractSchema(t, `{
	  "type":"object",
	  "prefixItems":[{"type":"string"}],
	  "additionalItems":{"type":"integer"},
	  "dependencies":{"a":["b"]}
	}`)
	if findings := toolSchemaContractCheckNode("ext/x.json", "tool", "$", legal, true); len(findings) != 0 {
		t.Fatalf("legal prefixItems/additionalItems/dependencies should pass: %v", findings)
	}
}
