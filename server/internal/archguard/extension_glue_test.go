package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const extmgrPath = "server/internal/extmgr/"

type extensionGlue struct {
	names, standard, ports, references, businessFiles []string
}

// extmgrBusinessFile reports whether a file name marks host code that serves one extension. "recording", "session_c5"
// and "_bridge" cover the private host bridges that only the recording extension may use. The match is on names only:
// it misses a single-extension bridge under a neutral name and code added to a file that is already there (the root
// size limits bound the latter). Host code for several extensions needs a name without "_bridge".
func extmgrBusinessFile(base string) bool {
	for _, prefix := range []string{"cache_monitor", "github", "imessage", "iphone", "lark", "mail", "recording",
		"session_c5", "voice", "volc"} {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	return strings.Contains(base, "_bridge")
}

func scanExtensionGlue(t *testing.T, pkg string, files map[string][]byte) extensionGlue {
	t.Helper()
	var glue extensionGlue
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pkg, name), files[name], parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		switch pkg {
		case "builtinext":
			glue.builtinextExports(file)
			continue
		case "extmgr":
			// github_handoff.go is the extracted manifest-admission contract,
			// moved out of builtin_market_upgrade.go (#38966), not a new runtime
			// integration. Keep this exception exact: every other business-prefixed
			// file remains on the frozen list that may only shrink.
			if name != "github_handoff.go" && extmgrBusinessFile(filepath.Base(name)) {
				glue.businessFiles = append(glue.businessFiles, name)
			}
			if count := legacyBuiltinextRefs(t, name, file); count > 0 {
				glue.references = append(glue.references, fmt.Sprintf("%s %d", name, count))
			}
			continue
		}
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.TYPE {
				continue
			}
			for _, spec := range group.Specs {
				typ := spec.(*ast.TypeSpec)
				switch {
				case typ.Name.Name == "Host":
					for _, method := range modapiMethods(t, typ) {
						if !genericModapiHost[method] {
							glue.names = append(glue.names, method)
						}
					}
				case strings.HasSuffix(typ.Name.Name, "Port"):
					methods := modapiMethods(t, typ)
					slices.Sort(methods)
					if row, exempt := genericModapiPortRow(typ.Name.Name, methods); !exempt {
						glue.ports = append(glue.ports, row)
					}
				}
			}
		}
	}
	slices.Sort(glue.names)
	glue.names = slices.Compact(glue.names)
	slices.Sort(glue.standard)
	slices.Sort(glue.ports)
	return glue
}

var standardExtensionAPI = []string{
	"field AutoHandoff", "field DisableBuiltinHandoff", "field EnabledByDefault", "field Locales", "field Manifest",
	"field Module", "field Run", "field Subcommand", "field Summary",
	"func RegisterStandard", "func StandardExtensions", "struct StandardExtension",
}

var genericBuiltinext = map[string]string{
	"StandardExtension": "struct", "RegisterStandard": "func", "StandardExtensions": "func",
	"Program": "type", "AddProgram": "func", "ProgramOff": "func", "LookupProgram": "func", "ProgramUsage": "func",
	// The generic built-in node program -> module ownership seam (RegisterBuiltinProgramModule /
	// BuiltinProgramModule) plus its build-presence half (RegisterBuiltinProgramModulePresent /
	// BuiltinProgramModulePresent): Core reads them to switch-filter node programs and gate surfaces, and module
	// composition roots register the pairings and the linked provider, so they are generic program mechanics rather
	// than extension glue.
	"RegisterBuiltinProgramModule": "func", "BuiltinProgramModule": "func",
	"RegisterBuiltinProgramModulePresent": "func", "BuiltinProgramModulePresent": "func",
}

// genericModapiHost and genericModapiPorts are reviewed platform mechanisms, like genericBuiltinext above, rather
// than vertical extension integration. Records is the Host method of the domain-neutral record_collections module
// slot (docs/architecture/core-and-modules.md "Slots", #39544), the same kind of generic facility as AddSetting and
// AddMCPTool. RecordsPort is exempt only with its exact three storage operations: a new or removed method changes
// the row and makes it reappear in the frozen-allowlist comparison, so this exception cannot hide business growth.
// Schedules is the Host method of the domain-neutral built-in schedules slot (docs/architecture/core-and-modules.md
// "Slots", #40516): it registers a live slot consumer, manages the owner-scoped task lifecycle and runs approved
// script collectors on the pinned executor, while module policy stays in the module. SchedulePort is pinned to its
// exact operations for the same reason. Events is the Host method of the domain-neutral internal event source seam:
// a module declares the event names it subscribes to and the host delivers a typed event only to a live generation;
// the event name, payload and grant policy stay module-owned. EventPort is pinned to its single registration
// operation for the same reason.
var genericModapiHost = map[string]bool{"Records": true, "Schedules": true, "Events": true}
var genericModapiPorts = map[string]string{
	"RecordsPort":  "Commit Get Scan",
	"SchedulePort": "AuthorizeCollector EnsureTask Inspect RegisterSlot Retire RunOwnedEvent RunOwnedManual SetEnabled",
	"EventPort":    "RegisterEventConsumer",
}

// genericModapiPortRow builds the same frozen row as the ordinary port scan. exempt is true only for the exact
// pinned method set; a changed RecordsPort returns the row so TestExtensionGlueOnlyShrinks fails on it.
func genericModapiPortRow(name string, methods []string) (row string, exempt bool) {
	row = strings.Join(append([]string{name, strconv.Itoa(len(methods))}, methods...), " ")
	want, ok := genericModapiPorts[name]
	return row, ok && strings.Join(methods, " ") == want
}

func standardExtensionFields(body *ast.StructType) []string {
	var fields []string
	for _, field := range body.Fields.List {
		if len(field.Names) == 0 {
			fields = append(fields, "embedded "+receiverType(field.Type))
		}
		for _, name := range field.Names {
			if name.IsExported() {
				fields = append(fields, "field "+name.Name)
			}
		}
	}
	return fields
}

func (glue *extensionGlue) builtinextExports(file *ast.File) {
	record := func(kind string, name *ast.Ident) {
		if !name.IsExported() {
			return
		}
		entry := kind + " " + name.Name
		if genericBuiltinext[name.Name] == kind {
			if slices.Contains(standardExtensionAPI, entry) {
				glue.standard = append(glue.standard, entry)
			}
			return
		}
		glue.names = append(glue.names, entry)
	}
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if decl.Recv == nil {
				record("func", decl.Name)
			} else if decl.Name.IsExported() && receiverType(decl.Recv.List[0].Type) == "StandardExtension" {
				glue.standard = append(glue.standard, "method "+decl.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					if body, ok := spec.Type.(*ast.StructType); ok {
						record("struct", spec.Name)
						if spec.Name.Name == "StandardExtension" {
							glue.standard = append(glue.standard, standardExtensionFields(body)...)
						}
					} else {
						record("type", spec.Name)
					}
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						record(decl.Tok.String(), name)
					}
				}
			}
		}
	}
}

func legacyBuiltinextRefs(t *testing.T, name string, file *ast.File) int {
	t.Helper()
	count := 0
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if path != modulePath+"internal/builtinext" {
			continue
		}
		alias := importLocalName(imp, path)
		if alias == "." {
			t.Fatalf("extmgr/%s: use a named builtinext import so legacy references can be counted", name)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if sel, ok := node.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == alias && genericBuiltinext[sel.Sel.Name] == "" {
					count++
				}
			}
			return true
		})
	}
	return count
}

func modapiMethods(t *testing.T, decl *ast.TypeSpec) []string {
	t.Helper()
	port, ok := decl.Type.(*ast.InterfaceType)
	if !ok {
		t.Fatalf("modapi.%s must declare its methods directly", decl.Name)
	}
	var methods []string
	for _, field := range port.Methods.List {
		if len(field.Names) == 0 {
			methods = append(methods, "embedded "+hostWidthTypeName(field.Type))
		} else {
			methods = append(methods, field.Names[0].Name)
		}
	}
	return methods
}

func extensionGlueLimits(t *testing.T, lines []string) map[string]int {
	t.Helper()
	limits := map[string]int{}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("expected a name and count in %q", line)
		}
		count, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatal(err)
		}
		limits[fields[0]] = count
		for _, method := range fields[2:] {
			limits[fields[0]+"."+method] = 1
		}
	}
	return limits
}

func extensionGlueAdded(t *testing.T, baseline string, now, base []string) []string {
	t.Helper()
	if baseline != "modapi_ports.txt" && baseline != "extmgr_builtinext.txt" {
		return missing(now, base)
	}
	current, previous := extensionGlueLimits(t, now), extensionGlueLimits(t, base)
	var added []string
	for _, key := range slices.Sorted(maps.Keys(current)) {
		if limit, ok := previous[key]; !ok || current[key] > limit {
			added = append(added, key)
		}
	}
	return added
}

// addedBusinessFiles drops the rows whose file the merge base already has. Listing such a file registers code the
// guard has only now learned to recognize; a new or renamed file stays an addition.
func addedBusinessFiles(rows []string, atBase map[string]string) []string {
	return slices.DeleteFunc(slices.Clone(rows), func(name string) bool {
		_, ok := atBase[extmgrPath+name]
		return ok
	})
}

func scanExtensionPackage(t *testing.T, root, pkg string) extensionGlue {
	t.Helper()
	dir := filepath.Join(root, pkg)
	files := readRootGoFiles(t, dir)
	if pkg == "extmgr" {
		// Keep paths relative to extmgr so a move cannot reuse a root file's allowance.
		maps.Copy(files, readHostWidthFiles(t, dir))
	}
	return scanExtensionGlue(t, pkg, files)
}

func TestExtensionGlueOnlyShrinks(t *testing.T) {
	t.Parallel()
	mergeBase := domainMergeBase(t)
	root := filepath.Join(serverDir, "internal")
	modapi := scanExtensionPackage(t, root, "modapi")
	builtinext := scanExtensionPackage(t, root, "builtinext")
	extmgr := scanExtensionPackage(t, root, "extmgr")
	if !slices.Equal(builtinext.standard, standardExtensionAPI) {
		t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("builtinext standard API is frozen: added %q, missing %q",
			missing(builtinext.standard, standardExtensionAPI), missing(standardExtensionAPI, builtinext.standard)),
			"Restore the standard API and use the public SDK for new extensions"))
	}
	for _, guard := range []struct {
		pkg, baseline string
		got           []string
	}{
		{"modules", "internal_temp.txt", scanInternalTemp(t, os.DirFS(serverDir))},
		{"modapi", "modapi_host.txt", modapi.names},
		{"builtinext", "builtinext_providers.txt", builtinext.names},
		{"modapi", "modapi_ports.txt", modapi.ports},
		{"extmgr", "extmgr_builtinext.txt", extmgr.references},
		{"extmgr", "extmgr_business_files.txt", extmgr.businessFiles},
	} {
		t.Run(guard.pkg+"/"+guard.baseline, func(t *testing.T) {
			allowed := readList(t, guard.baseline)
			for _, name := range missing(guard.got, allowed) {
				t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("internal/%s: %q is not in testdata/%s", guard.pkg, name, guard.baseline),
					"Move extension logic behind the public SDK"))
			}
			for _, name := range missing(allowed, guard.got) {
				t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("testdata/%s still lists %s", guard.baseline, name),
					"Remove the obsolete entry so it cannot return"))
			}
			if base, ok := testdataAtBase(t, mergeBase, guard.baseline); ok {
				added := extensionGlueAdded(t, guard.baseline, allowed, listLines(base))
				if guard.baseline == "extmgr_business_files.txt" {
					var paths []string
					for _, name := range added {
						paths = append(paths, extmgrPath+name)
					}
					added = addedBusinessFiles(added, gitBlobs(t, mergeBase, paths))
				}
				if len(added) > 0 {
					t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("testdata/%s adds %q", guard.baseline, added),
						"Revert new allowances and use the public SDK"))
				}
			}
		})
	}
}

func TestExtensionGlueMovedBusinessFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "extmgr", "nested")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	const name = "voice_extra_windows.go"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("package nested"), 0644); err != nil {
		t.Fatal(err)
	}
	got := scanExtensionPackage(t, root, "extmgr")
	if added := missing(got.businessFiles, []string{name}); !slices.Equal(added, []string{"nested/" + name}) {
		t.Fatalf("business file moved into a subpackage: got %q", added)
	}
}

func TestExtensionGlueSingleExtensionBridges(t *testing.T) {
	const baseline = "extmgr_business_files.txt"
	scan := func(names ...string) []string {
		files := map[string][]byte{}
		for _, name := range names {
			files[name] = []byte("package extmgr")
		}
		return scanExtensionGlue(t, "extmgr", files).businessFiles
	}
	listed := []string{"audio_bridge.go", "recording_bridge.go", "session_c5c2.go"}

	t.Run("shared host code is not listed", func(t *testing.T) {
		got := scan(append([]string{"manager.go", "meeting_audio.go", "meetings_api.go", "meetings_tools.go"}, listed...)...)
		if !slices.Equal(got, listed) {
			t.Fatalf("got %q, want %q", got, listed)
		}
	})
	t.Run("a new unlisted bridge fails", func(t *testing.T) {
		added := []string{"nested/audio_bridge.go", "notes_bridge_unix.go", "recording_new.go", "session_c5f.go"}
		if got := missing(scan(append(added, listed...)...), listed); !slices.Equal(got, added) {
			t.Fatalf("got %q, want %q", got, added)
		}
	})
	t.Run("a removed bridge must leave the list", func(t *testing.T) {
		if got := missing(listed, scan(listed[1:]...)); !slices.Equal(got, listed[:1]) {
			t.Fatalf("got %q, want %q", got, listed[:1])
		}
	})
	// Rows compared with the merge base: only a file that exists there may be listed late.
	atBase := map[string]string{extmgrPath + "audio_bridge.go": "", extmgrPath + "voice.go": ""}
	for _, test := range []struct {
		name            string
		base, now, want []string
	}{
		{"listing a file the merge base has passes", []string{"voice.go"}, []string{"audio_bridge.go", "voice.go"}, nil},
		{"listing a new file fails", []string{"voice.go"}, []string{"recording_new.go", "voice.go"}, []string{"recording_new.go"}},
		{"listing a moved file fails", []string{"voice.go"}, []string{"nested/audio_bridge.go", "voice.go"}, []string{"nested/audio_bridge.go"}},
		{"removing a row passes", []string{"audio_bridge.go", "voice.go"}, []string{"voice.go"}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := addedBusinessFiles(extensionGlueAdded(t, baseline, test.now, test.base), atBase)
			if !slices.Equal(got, test.want) {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
	t.Run("new extension code in a listed file fails", func(t *testing.T) {
		const file = extmgrPath + "recording_bridge.go"
		scan := func(src string) []string {
			tree := newSourceTree(map[string]string{strings.TrimPrefix(file, "server/"): src})
			return tree.businessGlue(t, file, parseGo(t, src), businessIDs(t))
		}
		before := scan("package extmgr; func startBridges() {}")
		after := scan("package extmgr; import _ \"github.com/nwverse/persona/server/extensions/recording\"; func startBridges() {}; func StartRecordingExport() {}")
		want := []string{file + " import:server/extensions/recording", file + " StartRecordingExport"}
		if got := missing(after, before); !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestGenericModapiRecordsSlotIsNarrow(t *testing.T) {
	files := map[string][]byte{"records.go": []byte(`package modapi
type Host interface {
	Tasks() TaskPort
	Records() RecordsPort
}
type RecordsPort interface {
	Get()
	Scan()
	Commit()
}
`)}
	got := scanExtensionGlue(t, "modapi", files)
	if !slices.Equal(got.names, []string{"Tasks"}) {
		t.Fatalf("Host methods after the generic Records exception = %v, want only Tasks", got.names)
	}
	if len(got.ports) != 0 {
		t.Fatalf("pinned RecordsPort produced rows %v", got.ports)
	}
	if row, exempt := genericModapiPortRow("RecordsPort", []string{"Commit", "Get", "Scan"}); !exempt || row == "" {
		t.Fatalf("exact RecordsPort row %q exempt=%t", row, exempt)
	}
	for _, methods := range [][]string{{"Commit", "Extra", "Get", "Scan"}, {"Get", "Scan"}} {
		if _, exempt := genericModapiPortRow("RecordsPort", methods); exempt {
			t.Fatalf("changed RecordsPort methods %v were exempted", methods)
		}
	}

	files["records.go"] = []byte(`package modapi
type RecordsPort interface {
	Get()
	Scan()
	Commit()
	Extra()
}
`)
	got = scanExtensionGlue(t, "modapi", files)
	if len(got.ports) != 1 || !strings.Contains(got.ports[0], "Extra") {
		t.Fatalf("extra RecordsPort method did not reappear in the frozen row: %v", got.ports)
	}
	if missing := missing(got.ports, nil); len(missing) != 1 {
		t.Fatalf("changed RecordsPort would pass the allowlist: %v", missing)
	}
}

func TestPlantedExtensionGlue(t *testing.T) {
	t.Run("standard descriptor", func(t *testing.T) {
		got := scanExtensionGlue(t, "builtinext", map[string][]byte{
			"standard.go": []byte(`package builtinext
type StandardExtension struct {
	Module, Subcommand, Summary, Extra, private string
	Manifest []byte
	Locales map[string][]byte
	EnabledByDefault, DisableBuiltinHandoff, AutoHandoff bool
	*ExtraHooks
}
func RegisterStandard(StandardExtension) {}
func StandardExtensions() []StandardExtension { return nil }`),
			"hooks_windows.go": []byte(`package builtinext
func (StandardExtension) Read() {}
func (*StandardExtension) Write() {}
func (StandardExtension) privateHook() {}
func (Other) Unrelated() {}`),
			"fake_test.go": []byte(`package builtinext; func (StandardExtension) TestOnly() {}`),
		})
		want := []string{"embedded ExtraHooks", "field Extra", "method Read", "method Write"}
		if added := missing(got.standard, standardExtensionAPI); !slices.Equal(added, want) {
			t.Fatalf("descriptor additions: got %q, want %q", added, want)
		}
		if removed := missing(standardExtensionAPI, got.standard); !slices.Equal(removed, []string{"field Run"}) {
			t.Fatalf("descriptor removals: %q", removed)
		}
	})
	t.Run("port methods and embeds", func(t *testing.T) {
		got := scanExtensionGlue(t, "modapi", map[string][]byte{
			"ports.go": []byte(`package modapi
type (
	TaskPort interface { Read(); Add() }
	TodoPort interface { Read(); shared.More }
	Other interface { Unrelated() }
)`),
			"extra_test.go": []byte(`package modapi; type TestPort interface { TestOnly() }`),
		})
		allowed := []string{"TaskPort 1 Read", "TodoPort 1 Read"}
		want := []string{"TaskPort 2 Add Read", "TodoPort 2 Read embedded shared.More"}
		if added := missing(got.ports, allowed); !slices.Equal(added, want) {
			t.Fatalf("port changes: got %q, want %q", added, want)
		}
	})
	t.Run("manager business glue", func(t *testing.T) {
		got := scanExtensionGlue(t, "extmgr", map[string][]byte{
			"generic.go": []byte(`package extmgr
import "github.com/nwverse/persona/server/internal/builtinext"
var _ builtinext.StandardExtension
var _ builtinext.Program
func run() {
	builtinext.RegisterStandard(); builtinext.StandardExtensions()
	builtinext.AddProgram(); builtinext.ProgramOff(); builtinext.LookupProgram(); builtinext.ProgramUsage()
	_ = "builtinext.ProvideVoice()" // builtinext.ProvideVolc()
}`),
			"new.go": []byte(`package extmgr
import "github.com/nwverse/persona/server/internal/builtinext"
func add() { builtinext.ProvideVoice() }`),
			"voice_extra_darwin.go": []byte(`package extmgr
import legacy "github.com/nwverse/persona/server/internal/builtinext"
var _ legacy.Voice
func addMore() { legacy.ProvideVoice(); legacy.VolcSpeech() }`),
			"larkextra.go": []byte(`package extmgr`),
			// Only the extracted GitHub handoff contract is exempt; another
			// new github-prefixed business file still joins the frozen list.
			"github_handoff.go": []byte(`package extmgr`),
			"github_new.go":     []byte(`package extmgr`),
			"mail_test.go":      []byte(`package extmgr; import "github.com/nwverse/persona/server/internal/builtinext"; var _ builtinext.Voice`),
		})
		if !slices.Equal(got.references, []string{"new.go 1", "voice_extra_darwin.go 3"}) {
			t.Fatalf("legacy references: %q", got.references)
		}
		if !slices.Equal(got.businessFiles, []string{"github_new.go", "larkextra.go", "voice_extra_darwin.go"}) {
			t.Fatalf("business files: %q", got.businessFiles)
		}
	})
	t.Run("merge base", func(t *testing.T) {
		for _, test := range []struct {
			baseline, base, now string
			want                []string
		}{
			{"modapi_ports.txt", "TaskPort 1 Read", "TaskPort 2 Add Read", []string{"TaskPort", "TaskPort.Add"}},
			{"modapi_ports.txt", "TaskPort 1 Read", "TaskPort 1 Write", []string{"TaskPort.Write"}},
			{"modapi_ports.txt", "", "NewPort 0", []string{"NewPort"}},
			{"extmgr_builtinext.txt", "voice.go 1", "voice.go 2", []string{"voice.go"}},
			{"extmgr_builtinext.txt", "voice.go 1", "new.go 1", []string{"new.go"}},
			{"extmgr_business_files.txt", "voice.go", "voice.go\nvolc.go", []string{"volc.go"}},
			{"modapi_ports.txt", "TaskPort 2 Add Read\nTodoPort 1 Write", "TaskPort 1 Read", nil},
			{"extmgr_builtinext.txt", "voice.go 2", "voice.go 1", nil},
			{"extmgr_business_files.txt", "voice.go", "", nil},
		} {
			added := extensionGlueAdded(t, test.baseline, listLines(test.now), listLines(test.base))
			if !slices.Equal(added, test.want) {
				t.Errorf("%s from %q to %q: got %q, want %q", test.baseline, test.base, test.now, added, test.want)
			}
		}
	})
	t.Run("Host", func(t *testing.T) {
		got := scanExtensionGlue(t, "modapi", map[string][]byte{
			"host.go": []byte(`package modapi
type Host interface { Tasks() TaskPort; Weather() WeatherPort; ExtraPorts }
type Other interface { Unrelated() }`),
		})
		if added := missing(got.names, []string{"Tasks"}); !slices.Equal(added, []string{"Weather", "embedded ExtraPorts"}) {
			t.Fatalf("new Host ports: %q", added)
		}
	})
	t.Run("program APIs", func(t *testing.T) {
		got := scanExtensionGlue(t, "builtinext", map[string][]byte{
			"program.go": []byte(`package builtinext
type Program func()
func AddProgram() {}
func ProgramOff() {}
func LookupProgram() {}
func ProgramUsage() {}`),
		})
		if len(got.names) != 0 {
			t.Fatalf("generic APIs counted as glue: %q", got.names)
		}
	})
	t.Run("providers", func(t *testing.T) {
		got := scanExtensionGlue(t, "builtinext", map[string][]byte{
			"standard.go": []byte(`package builtinext
import "github.com/nwverse/persona/server/internal/moduleswitch"
type StandardExtension struct{}
func RegisterStandard(desc StandardExtension) {}
func StandardExtensions(switches moduleswitch.Set) []StandardExtension { return nil }`),
			"voice.go": []byte(`package builtinext; func ProvideVoice() {}`),
			"extra_windows.go": []byte(`package builtinext
type (Weather struct{}; WeatherView func(); WeatherAlias = Weather; private struct{})
type AddProgram struct{}
const WeatherID = "weather"
var privateValue, WeatherSource = 0, 1
func ProvideWeather() {}
func WeatherExtension() {}`),
			"fake_test.go": []byte(`package builtinext; func ProvideFake() {}`),
		})
		want := []string{"const WeatherID", "func ProvideWeather", "func WeatherExtension", "struct AddProgram",
			"struct Weather", "type WeatherAlias", "type WeatherView", "var WeatherSource"}
		if added := missing(got.names, []string{"func ProvideVoice"}); !slices.Equal(added, want) {
			t.Fatalf("new builtinext exports: got %q, want %q", added, want)
		}
	})
}

// Use installation IDs, including legacy modules, rather than matching arbitrary
// prose or payload fields. iPhone and Feishu are existing host-side names.
func businessIDs(t *testing.T) []string {
	ids := []string{"iphone", "feishu"}
	for _, pattern := range []string{"extensions/*/manifest.json", modulesDir + "/*/module.json"} {
		files, err := filepath.Glob(filepath.Join(serverDir, pattern))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			ids = append(ids, filepath.Base(filepath.Dir(name)))
		}
	}
	return ids
}

func businessName(ids []string, name string) bool {
	// Check word starts (SendMail, githubwire, lark_tokens), not "mail" in Email.
	for i, r := range name {
		if i > 0 && (r < 'A' || r > 'Z') && !strings.ContainsRune("._-/:", rune(name[i-1])) {
			continue
		}
		word := strings.ToLower(strings.ReplaceAll(name[i:], "_", "-"))
		for _, id := range ids {
			if strings.HasPrefix(word, id) || strings.HasPrefix(word, strings.ReplaceAll(id, "-", "")) {
				return true
			}
		}
	}
	return false
}

// Group entries by file for review, compare individual symbols so removing
// a method never buys an allowance for a different one.
func contractRows(t *testing.T, lines []string) []string {
	t.Helper()
	var rows []string
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("expected a file and symbols in %q", line)
		}
		for _, symbol := range fields[1:] {
			rows = append(rows, fields[0]+" "+symbol)
		}
	}
	return rows
}

func frozenContracts(t *testing.T, name string, permittedAdditions ...[]string) []string {
	t.Helper()
	allowed := contractRows(t, readList(t, name))
	if base, ok := testdataAtBase(t, domainMergeBase(t), name); ok {
		added := frozenListAdditions(allowed, contractRows(t, listLines(base)), permittedAdditions...)
		if len(added) > 0 {
			t.Error(guardDiagnostic(t.Name(), fmt.Sprintf("testdata/%s adds %q", name, added),
				"Remove the new exemptions and keep business logic in the extension"))
		}
	}
	return allowed
}

// frozenListAdditions are the allowed rows absent from the base copy of a
// frozen testdata list, after exact permitted additions are removed.
func frozenListAdditions(allowed, baseRows []string, permittedAdditions ...[]string) []string {
	added := missing(allowed, baseRows)
	for _, permitted := range permittedAdditions {
		added = missing(added, permitted)
	}
	return added
}

func TestExtensionGlueBusinessContracts(t *testing.T) {
	t.Parallel()
	ids := businessIDs(t)
	tree := newSourceTree(nil)
	var rows []string
	for _, root := range []string{"../sdk/go/mailwire", "internal/mailwire", "internal/extmgr", "internal/extension",
		"../sdk/go/ext", "internal/assistantwire", "internal/assistant/lifecycle"} {
		for _, file := range scanGoFiles(t, filepath.Join(serverDir, root)) {
			if file.test {
				continue
			}
			rel := path.Join(root, file.pkg, file.name)
			if root != "internal/extmgr" && !strings.HasSuffix(root, "/mailwire") &&
				file.name != "source_todos.go" && file.name != "lark_token_providers.go" {
				continue
			}
			f, err := tree.parse(rel)
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, tree.businessGlue(t, path.Join("server", rel), f, ids)...)
		}
	}
	slices.Sort(rows)
	allowed := frozenContracts(t, "business_glue.txt")
	for _, row := range missing(rows, allowed) {
		t.Error(guardDiagnostic(t.Name(), "new business glue: "+row, "Keep the dependency or API in the extension"))
	}
	for _, row := range missing(allowed, rows) {
		t.Error(guardDiagnostic(t.Name(), "obsolete business glue: "+row, "Remove it from testdata/business_glue.txt"))
	}
}

func interfaceMember(field *ast.Field) string {
	if len(field.Names) == 0 {
		return receiverType(field.Type)
	}
	return field.Names[0].Name
}

// Freeze the legacy surfaces, not their implementations. Compatibility fixes
// may still add optional fields, private helpers and decoding logic.
func (tree *sourceTree) businessGlue(t *testing.T, file string, f *ast.File, ids []string) []string {
	var rows []string
	record := func(name string) { rows = append(rows, file+" "+name) }
	manager := under(file, "server/internal/extmgr")
	dedicated := !manager || under(file, "server/internal/extmgr/mailhost")
	if manager {
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			rel, local := strings.CutPrefix(p, repoPath)
			if local && (under(rel, "server/extensions") || under(rel, "server/internal/modules") || businessName(ids, rel)) {
				record("import:" + rel)
			}
		}
	}
	for _, d := range declaredNames(f) {
		name := d.node.(*ast.Ident)
		if name.Name == "MarshalJSON" || name.Name == "UnmarshalJSON" {
			continue
		}
		if name.IsExported() && (dedicated || businessName(ids, name.Name)) {
			record(d.text)
		}
	}
	for node := range ast.Preorder(f) {
		switch n := node.(type) {
		case *ast.TypeSpec:
			iface, ok := n.Type.(*ast.InterfaceType)
			if !ok {
				continue
			}
			for _, field := range iface.Methods.List {
				member := interfaceMember(field)
				key := n.Name.Name + "." + member
				if dedicated || businessName(ids, key) {
					record(key)
				}
			}
		case *ast.CallExpr:
			// G03 guards the builtin registry. Also catch a manager introducing
			// its own hardcoded registration under a different API.
			if !manager || !strings.Contains(callName(n), "Register") {
				continue
			}
			pkg, err := tree.pkg(strings.TrimPrefix(path.Dir(file), "server/"))
			if err != nil {
				t.Fatal(err)
			}
			for _, arg := range n.Args {
				ast.Inspect(arg, func(node ast.Node) bool {
					e, ok := node.(ast.Expr)
					if !ok {
						return true
					}
					id, known := tree.value(pkg, f, e)
					if known && slices.Contains(ids, id) {
						record(callName(n) + ":" + id)
					}
					return !known
				})
			}
		case *ast.CaseClause:
			for _, e := range n.List {
				if lit, ok := e.(*ast.BasicLit); ok {
					if method, _ := strconv.Unquote(lit.Value); strings.HasPrefix(method, "mailstore.") {
						record(method)
					}
				}
			}
		}
	}
	return rows
}

func TestExtensionGlueBusinessBoundaries(t *testing.T) {
	scan := func(file, src string) []string {
		tree := newSourceTree(map[string]string{strings.TrimPrefix(file, "server/"): src})
		return tree.businessGlue(t, file, parseGo(t, src), []string{"mail", "lark"})
	}
	const file = "server/internal/extmgr/nested/extra_windows.go"
	got := scan(file, `package nested
import m "github.com/nwverse/persona/sdk/go/mailwire"
import _ "github.com/nwverse/persona/server/extensions/other"
type Port interface { SendMail(); Generic() }
type LarkReader interface { Fetch() }
const provider = "mail"
func start() { host.RegisterProvider(Descriptor{ID:provider}) }`)
	want := []string{"import:sdk/go/mailwire", "import:server/extensions/other", "Port.SendMail", "LarkReader.Fetch", "host.RegisterProvider:mail"}
	for _, key := range want {
		if !slices.Contains(got, file+" "+key) {
			t.Errorf("missed %q in %q", key, got)
		}
	}
	const wire = "sdk/go/mailwire/service.go"
	old := scan(wire, "package mailwire; type Service interface { Read() }; type Request struct{}")
	now := scan(wire, "package mailwire; type Service interface { Read(); Write() }; type Request struct{ Optional string }; func decode() {}")
	if added := missing(now, old); !slices.Equal(added, []string{wire + " Service.Write"}) {
		t.Fatalf("new glue: %q", added)
	}
}
