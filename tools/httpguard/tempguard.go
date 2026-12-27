// Package httpguard enforces safe temporary-file and temporary-directory
// handling across top-level extensions/ using Go's AST parser and a
// shrink-only baseline ratchet. This file is the standalone tempguard
// platform gate; every symbol introduced here carries the tempGuard/
// TempGuard prefix so it cannot collide with the other httpguard guards.
package httpguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// TempGuardBaselineFilename is the shrink-only baseline for this gate.
const TempGuardBaselineFilename = "insecure_temp_baseline.json"

const tempGuardBaselineDescription = "Shrink-only baseline of insecure temporary-file usage in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. It covers (1) predictable shared temporary paths derived from os.TempDir() or /tmp, /var/tmp literals passed to os.WriteFile, os.OpenFile with write/unknown flags, os.Create, os.Mkdir or os.MkdirAll, and (2) os.CreateTemp/os.MkdirTemp resources that are neither removed/renamed in the same function nor escaped to an owner. Prefer os.CreateTemp/os.MkdirTemp or the extension's private data directory for shared-path writes, and always defer os.Remove/os.RemoveAll or rename the temp file into place. Entries here are extensions deliberately left untouched (avoided directories, open-PR collisions or compatibility-justified code). Regenerate with UPDATE_TEMPGUARD_BASELINE=1 go -C tools test ./httpguard."

// Finding kinds emitted by the tempguard gate. The identifiers are part of
// the public gate contract; all other symbols in this file are prefixed.
const (
	KindPredictableTempPath FindingKind = "predictable_temp_path"
	KindUnremovedTemp       FindingKind = "unremoved_temp_resource"
)

// tempGuardSinks lists the shared-path write/create calls and the argument
// index holding the path.
var tempGuardSinks = map[string]tempGuardSink{
	"WriteFile": {pathIdx: 0, flagsIdx: -1},
	"Create":    {pathIdx: 0, flagsIdx: -1},
	"Mkdir":     {pathIdx: 0, flagsIdx: -1},
	"MkdirAll":  {pathIdx: 0, flagsIdx: -1},
	"OpenFile":  {pathIdx: 0, flagsIdx: 1},
}

type tempGuardSink struct {
	pathIdx  int
	flagsIdx int // -1 when the call has no flags argument
}

// tempGuardPathRoots are the shared temporary roots unsafe as fixed paths.
var tempGuardPathRoots = []string{"/tmp", "/var/tmp"}

// tempGuardOSFlagValues lists stable Unix open flags used to decide whether
// a call is read-only or performs a write/create operation.
var tempGuardOSFlagValues = map[string]int64{
	"O_RDONLY": 0x0,
	"O_WRONLY": 0x1,
	"O_RDWR":   0x2,
	"O_APPEND": 0x400,
	"O_CREATE": 0x40,
	"O_EXCL":   0x80,
	"O_TRUNC":  0x200,
	"O_SYNC":   0x1000,
}

// tempGuardWriteFlagBits are the flags that make an open a write/create sink.
var tempGuardWriteFlagBits int64 = 0x1 | 0x2 | 0x40 | 0x200 | 0x400 // WRONLY|RDWR|CREATE|TRUNC|APPEND

// tempGuardPathFreeCalls are strings/path predicates and position lookup
// functions whose result is a bool/int (or filepath.Rel, which strips the
// base) and therefore never carries a path taint.
var tempGuardPathFreeCalls = map[string]bool{
	"HasPrefix": true, "HasSuffix": true, "Contains": true, "EqualFold": true,
	"Index": true, "IndexByte": true, "IndexAny": true, "LastIndex": true,
	"Rel": true,
}

// tempGuardImportInfo records import aliases and package paths.
type tempGuardImportInfo struct {
	osAliases   map[string]bool
	pathAliases map[string]bool // path/filepath or path
	dotOS       bool
	// qualifiers maps every explicit/default qualifier to its import path.
	qualifiers map[string]string
	// dotStdlibPaths are the actual standard-library packages dot-imported
	// in this file; bare calls are stdlib only when the name is exported by
	// one of these packages (see tempGuardStdlibExportedNames).
	dotStdlibPaths []string
	// dotExternal records dot-imported third-party packages, whose bare
	// calls are treated as possible ownership transfer.
	dotExternal bool
}

func tempGuardIsStdlibPath(path string) bool {
	if path == "" {
		return false
	}
	// Standard library paths never contain a dot in their first segment.
	first := path
	if i := strings.IndexByte(path, '/'); i >= 0 {
		first = path[:i]
	}
	return !strings.Contains(first, ".")
}

// tempGuardDotStdlibExports lists exported top-level names of the
// stdlib packages relevant to lifecycle/taint classification, used to
// match bare calls under dot imports. The table is static so the gate
// works under -trimpath, which clears runtime.GOROOT; packages absent
// here conservatively classify bare calls as external (ownership-taking).
var tempGuardDotStdlibExports = map[string]map[string]bool{
	"os":              {"Args": true, "Chdir": true, "Chmod": true, "Chown": true, "Chtimes": true, "Clearenv": true, "CopyFS": true, "Create": true, "CreateTemp": true, "DevNull": true, "DirFS": true, "Environ": true, "ErrClosed": true, "ErrDeadlineExceeded": true, "ErrExist": true, "ErrInvalid": true, "ErrNoDeadline": true, "ErrNoHandle": true, "ErrNotExist": true, "ErrPermission": true, "ErrProcessDone": true, "Executable": true, "Exit": true, "Expand": true, "ExpandEnv": true, "FindProcess": true, "Getegid": true, "Getenv": true, "Geteuid": true, "Getgid": true, "Getgroups": true, "Getpagesize": true, "Getpid": true, "Getppid": true, "Getuid": true, "Getwd": true, "Hostname": true, "Interrupt": true, "IsExist": true, "IsNotExist": true, "IsPathSeparator": true, "IsPermission": true, "IsTimeout": true, "Kill": true, "Lchown": true, "Link": true, "LookupEnv": true, "Lstat": true, "Mkdir": true, "MkdirAll": true, "MkdirTemp": true, "ModeAppend": true, "ModeCharDevice": true, "ModeDevice": true, "ModeDir": true, "ModeExclusive": true, "ModeIrregular": true, "ModeNamedPipe": true, "ModePerm": true, "ModeSetgid": true, "ModeSetuid": true, "ModeSocket": true, "ModeSticky": true, "ModeSymlink": true, "ModeTemporary": true, "ModeType": true, "NewFile": true, "NewSyscallError": true, "O_APPEND": true, "O_CREATE": true, "O_EXCL": true, "O_RDONLY": true, "O_RDWR": true, "O_SYNC": true, "O_TRUNC": true, "O_WRONLY": true, "Open": true, "OpenFile": true, "OpenInRoot": true, "OpenRoot": true, "PathListSeparator": true, "PathSeparator": true, "Pipe": true, "ReadDir": true, "ReadFile": true, "Readlink": true, "Remove": true, "RemoveAll": true, "Rename": true, "SEEK_CUR": true, "SEEK_END": true, "SEEK_SET": true, "SameFile": true, "Setenv": true, "StartProcess": true, "Stat": true, "Stderr": true, "Stdin": true, "Stdout": true, "Symlink": true, "TempDir": true, "Truncate": true, "Unsetenv": true, "UserCacheDir": true, "UserConfigDir": true, "UserHomeDir": true, "WriteFile": true},
	"io":              {"Copy": true, "CopyBuffer": true, "CopyN": true, "Discard": true, "EOF": true, "ErrClosedPipe": true, "ErrNoProgress": true, "ErrShortBuffer": true, "ErrShortWrite": true, "ErrUnexpectedEOF": true, "LimitReader": true, "MultiReader": true, "MultiWriter": true, "NewOffsetWriter": true, "NewSectionReader": true, "NopCloser": true, "Pipe": true, "ReadAll": true, "ReadAtLeast": true, "ReadFull": true, "SeekCurrent": true, "SeekEnd": true, "SeekStart": true, "TeeReader": true, "WriteString": true},
	"io/ioutil":       {"Discard": true, "NopCloser": true, "ReadAll": true, "ReadDir": true, "ReadFile": true, "TempDir": true, "TempFile": true, "WriteFile": true},
	"fmt":             {"Append": true, "Appendf": true, "Appendln": true, "Errorf": true, "FormatString": true, "Fprint": true, "Fprintf": true, "Fprintln": true, "Fscan": true, "Fscanf": true, "Fscanln": true, "Print": true, "Printf": true, "Println": true, "Scan": true, "Scanf": true, "Scanln": true, "Sprint": true, "Sprintf": true, "Sprintln": true, "Sscan": true, "Sscanf": true, "Sscanln": true},
	"log":             {"Default": true, "Fatal": true, "Fatalf": true, "Fatalln": true, "Flags": true, "LUTC": true, "Ldate": true, "Llongfile": true, "Lmicroseconds": true, "Lmsgprefix": true, "Lshortfile": true, "LstdFlags": true, "Ltime": true, "New": true, "Output": true, "Panic": true, "Panicf": true, "Panicln": true, "Prefix": true, "Print": true, "Printf": true, "Println": true, "SetFlags": true, "SetOutput": true, "SetPrefix": true, "Writer": true},
	"strings":         {"Clone": true, "Compare": true, "Contains": true, "ContainsAny": true, "ContainsFunc": true, "ContainsRune": true, "Count": true, "Cut": true, "CutLast": true, "CutPrefix": true, "CutSuffix": true, "EqualFold": true, "Fields": true, "FieldsFunc": true, "FieldsFuncSeq": true, "FieldsSeq": true, "HasPrefix": true, "HasSuffix": true, "Index": true, "IndexAny": true, "IndexByte": true, "IndexFunc": true, "IndexRune": true, "Join": true, "LastIndex": true, "LastIndexAny": true, "LastIndexByte": true, "LastIndexFunc": true, "Lines": true, "Map": true, "NewReader": true, "NewReplacer": true, "Repeat": true, "Replace": true, "ReplaceAll": true, "Split": true, "SplitAfter": true, "SplitAfterN": true, "SplitAfterSeq": true, "SplitN": true, "SplitSeq": true, "Title": true, "ToLower": true, "ToLowerSpecial": true, "ToTitle": true, "ToTitleSpecial": true, "ToUpper": true, "ToUpperSpecial": true, "ToValidUTF8": true, "Trim": true, "TrimFunc": true, "TrimLeft": true, "TrimLeftFunc": true, "TrimPrefix": true, "TrimRight": true, "TrimRightFunc": true, "TrimSpace": true, "TrimSuffix": true},
	"bytes":           {"Clone": true, "Compare": true, "Contains": true, "ContainsAny": true, "ContainsFunc": true, "ContainsRune": true, "Count": true, "Cut": true, "CutLast": true, "CutPrefix": true, "CutSuffix": true, "Equal": true, "EqualFold": true, "ErrTooLarge": true, "Fields": true, "FieldsFunc": true, "FieldsFuncSeq": true, "FieldsSeq": true, "HasPrefix": true, "HasSuffix": true, "Index": true, "IndexAny": true, "IndexByte": true, "IndexFunc": true, "IndexRune": true, "Join": true, "LastIndex": true, "LastIndexAny": true, "LastIndexByte": true, "LastIndexFunc": true, "Lines": true, "Map": true, "MinRead": true, "NewBuffer": true, "NewBufferString": true, "NewReader": true, "Repeat": true, "Replace": true, "ReplaceAll": true, "Runes": true, "Split": true, "SplitAfter": true, "SplitAfterN": true, "SplitAfterSeq": true, "SplitN": true, "SplitSeq": true, "Title": true, "ToLower": true, "ToLowerSpecial": true, "ToTitle": true, "ToTitleSpecial": true, "ToUpper": true, "ToUpperSpecial": true, "ToValidUTF8": true, "Trim": true, "TrimFunc": true, "TrimLeft": true, "TrimLeftFunc": true, "TrimPrefix": true, "TrimRight": true, "TrimRightFunc": true, "TrimSpace": true, "TrimSuffix": true},
	"path":            {"Base": true, "Clean": true, "Dir": true, "ErrBadPattern": true, "Ext": true, "IsAbs": true, "Join": true, "Match": true, "Split": true},
	"path/filepath":   {"Abs": true, "Base": true, "Clean": true, "Dir": true, "ErrBadPattern": true, "EvalSymlinks": true, "Ext": true, "FromSlash": true, "Glob": true, "HasPrefix": true, "IsAbs": true, "IsLocal": true, "Join": true, "ListSeparator": true, "Localize": true, "Match": true, "Rel": true, "Separator": true, "SkipAll": true, "SkipDir": true, "Split": true, "SplitList": true, "ToSlash": true, "VolumeName": true, "Walk": true, "WalkDir": true},
	"errors":          {"As": true, "AsType": true, "ErrUnsupported": true, "Is": true, "Join": true, "New": true, "Unwrap": true},
	"sync":            {"NewCond": true, "OnceFunc": true, "OnceValue": true, "OnceValues": true},
	"time":            {"ANSIC": true, "After": true, "AfterFunc": true, "April": true, "August": true, "Date": true, "DateOnly": true, "DateTime": true, "December": true, "February": true, "FixedZone": true, "Friday": true, "Hour": true, "January": true, "July": true, "June": true, "Kitchen": true, "Layout": true, "LoadLocation": true, "LoadLocationFromTZData": true, "Local": true, "March": true, "May": true, "Microsecond": true, "Millisecond": true, "Minute": true, "Monday": true, "Nanosecond": true, "NewTicker": true, "NewTimer": true, "November": true, "Now": true, "October": true, "Parse": true, "ParseDuration": true, "ParseInLocation": true, "RFC1123": true, "RFC1123Z": true, "RFC3339": true, "RFC3339Nano": true, "RFC822": true, "RFC822Z": true, "RFC850": true, "RubyDate": true, "Saturday": true, "Second": true, "September": true, "Since": true, "Sleep": true, "Stamp": true, "StampMicro": true, "StampMilli": true, "StampNano": true, "Sunday": true, "Thursday": true, "Tick": true, "TimeOnly": true, "Tuesday": true, "UTC": true, "Unix": true, "UnixDate": true, "UnixMicro": true, "UnixMilli": true, "Until": true, "Wednesday": true},
	"context":         {"AfterFunc": true, "Background": true, "Canceled": true, "Cause": true, "DeadlineExceeded": true, "TODO": true, "WithCancel": true, "WithCancelCause": true, "WithDeadline": true, "WithDeadlineCause": true, "WithTimeout": true, "WithTimeoutCause": true, "WithValue": true, "WithoutCancel": true},
	"sort":            {"Find": true, "Float64s": true, "Float64sAreSorted": true, "Ints": true, "IntsAreSorted": true, "IsSorted": true, "Reverse": true, "Search": true, "SearchFloat64s": true, "SearchInts": true, "SearchStrings": true, "Slice": true, "SliceIsSorted": true, "SliceStable": true, "Sort": true, "Stable": true, "Strings": true, "StringsAreSorted": true},
	"strconv":         {"AppendBool": true, "AppendFloat": true, "AppendInt": true, "AppendQuote": true, "AppendQuoteRune": true, "AppendQuoteRuneToASCII": true, "AppendQuoteRuneToGraphic": true, "AppendQuoteToASCII": true, "AppendQuoteToGraphic": true, "AppendUint": true, "Atoi": true, "CanBackquote": true, "ErrRange": true, "ErrSyntax": true, "FormatBool": true, "FormatComplex": true, "FormatFloat": true, "FormatInt": true, "FormatUint": true, "IntSize": true, "IsGraphic": true, "IsPrint": true, "Itoa": true, "ParseBool": true, "ParseComplex": true, "ParseFloat": true, "ParseInt": true, "ParseUint": true, "Quote": true, "QuoteRune": true, "QuoteRuneToASCII": true, "QuoteRuneToGraphic": true, "QuoteToASCII": true, "QuoteToGraphic": true, "QuotedPrefix": true, "Unquote": true, "UnquoteChar": true},
	"encoding/json":   {"CallMethodsWithLegacySemantics": true, "Compact": true, "DefaultOptionsV1": true, "FormatByteArrayAsArray": true, "FormatBytesWithLegacySemantics": true, "FormatDurationAsNano": true, "HTMLEscape": true, "Indent": true, "Marshal": true, "MarshalIndent": true, "MatchCaseSensitiveDelimiter": true, "MergeWithLegacySemantics": true, "NewDecoder": true, "NewEncoder": true, "OmitEmptyWithLegacySemantics": true, "ParseBytesWithLooseRFC4648": true, "ParseTimeWithLooseRFC3339": true, "ReportErrorsWithLegacySemantics": true, "StringifyWithLegacySemantics": true, "Unmarshal": true, "UnmarshalArrayFromAnyLength": true, "Valid": true},
	"encoding/base64": {"NewDecoder": true, "NewEncoder": true, "NewEncoding": true, "NoPadding": true, "RawStdEncoding": true, "RawURLEncoding": true, "StdEncoding": true, "StdPadding": true, "URLEncoding": true},
}

// tempGuardStdlibExportedNames returns the known exported names for path;
// a nil/unknown map is safe to index and yields false.
func tempGuardStdlibExportedNames(path string) map[string]bool {
	return tempGuardDotStdlibExports[path]
}

// dotStdlibExported reports whether name is exported by one of the stdlib
// packages actually dot-imported in this file.
func (ctx *tempGuardFileCtx) dotStdlibExported(name string) bool {
	for _, path := range ctx.info.dotStdlibPaths {
		if tempGuardStdlibExportedNames(path)[name] {
			return true
		}
	}
	return false
}

// hasUnmappedStdlibDotImport reports whether a dot-imported stdlib package is
// absent from the static export table.
func (ctx *tempGuardFileCtx) hasUnmappedStdlibDotImport() bool {
	for _, path := range ctx.info.dotStdlibPaths {
		if _, known := tempGuardDotStdlibExports[path]; !known {
			return true
		}
	}
	return false
}

// dotStdlibBareCall classifies a bare call under dot imports. An exact export
// match is stdlib. When an unmapped stdlib package is dot-imported and the
// name is exported and not a top-level declaration in this file, the call is
// conservatively treated as stdlib (a consumer, not an ownership takeover) so
// an unknown stdlib helper such as regexp.MustCompile cannot hide an unremoved
// temp resource. Dot imports only bring exported names into scope, so an
// unexported lowercase name (including a same-package helper in another file,
// which is invisible to per-file analysis) can never be a dot-imported stdlib
// symbol and stays an external callee.
func (ctx *tempGuardFileCtx) dotStdlibBareCall(name string) bool {
	if ctx.dotStdlibExported(name) {
		return true
	}
	if !ctx.hasUnmappedStdlibDotImport() || !ast.IsExported(name) {
		return false
	}
	return !ctx.localNames[name]
}

func tempGuardParseImports(file *ast.File) tempGuardImportInfo {
	info := tempGuardImportInfo{
		osAliases:   map[string]bool{},
		pathAliases: map[string]bool{},
		qualifiers:  map[string]string{},
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		isOS := path == "os"
		isPath := path == "path/filepath" || path == "path"
		switch {
		case spec.Name == nil:
			alias := path
			if i := strings.LastIndex(path, "/"); i >= 0 {
				alias = path[i+1:]
			}
			info.qualifiers[alias] = path
			if isOS {
				info.osAliases["os"] = true
			} else if isPath {
				if path == "path/filepath" {
					info.pathAliases["filepath"] = true
				} else {
					info.pathAliases["path"] = true
				}
			}
		case spec.Name.Name == ".":
			if isOS {
				info.dotOS = true
			}
			if tempGuardIsStdlibPath(path) {
				info.dotStdlibPaths = append(info.dotStdlibPaths, path)
			} else {
				info.dotExternal = true
			}
		case spec.Name.Name == "_":
			continue
		default:
			alias := spec.Name.Name
			info.qualifiers[alias] = path
			if isOS {
				info.osAliases[alias] = true
			} else if isPath {
				info.pathAliases[alias] = true
			}
		}
	}
	return info
}

// tempGuardConstEntry is a package-level const expression with the import
// info of the file that declares it.
type tempGuardConstEntry struct {
	expr ast.Expr
	info tempGuardImportInfo
}

// tempGuardConstEval resolves package-level const expressions lazily.
type tempGuardConstEval struct {
	entries  map[string]tempGuardConstEntry
	strCache map[string]string
	intCache map[string]int64
	busy     map[string]bool
}

func tempGuardNewConstEval(entries map[string]tempGuardConstEntry) *tempGuardConstEval {
	return &tempGuardConstEval{
		entries:  entries,
		strCache: map[string]string{},
		intCache: map[string]int64{},
		busy:     map[string]bool{},
	}
}

func (e *tempGuardConstEval) lookupString(name string) (string, bool) {
	if v, ok := e.strCache[name]; ok {
		return v, true
	}
	ent, ok := e.entries[name]
	if !ok || e.busy[name] {
		return "", false
	}
	e.busy[name] = true
	defer delete(e.busy, name)
	v, known := tempGuardEvalString(ent.expr, &ent.info, e, 0)
	if known {
		e.strCache[name] = v
	}
	return v, known
}

func (e *tempGuardConstEval) lookupInt(name string) (int64, bool) {
	if v, ok := e.intCache[name]; ok {
		return v, true
	}
	ent, ok := e.entries[name]
	if !ok || e.busy[name] {
		return 0, false
	}
	e.busy[name] = true
	defer delete(e.busy, name)
	v, known := tempGuardEvalInt(ent.expr, &ent.info, e, 0)
	if known {
		e.intCache[name] = v
	}
	return v, known
}

func tempGuardFileConstExprs(file *ast.File) map[string]ast.Expr {
	out := map[string]ast.Expr{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i < len(vs.Values) && vs.Values[i] != nil {
					out[name.Name] = vs.Values[i]
				}
			}
		}
	}
	return out
}

func tempGuardFileConstEntries(file *ast.File, info tempGuardImportInfo) map[string]tempGuardConstEntry {
	out := map[string]tempGuardConstEntry{}
	for name, expr := range tempGuardFileConstExprs(file) {
		out[name] = tempGuardConstEntry{expr: expr, info: info}
	}
	return out
}

func tempGuardEvalString(expr ast.Expr, info *tempGuardImportInfo, consts *tempGuardConstEval, depth int) (string, bool) {
	if expr == nil || depth > 32 {
		return "", false
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.ParenExpr:
		return tempGuardEvalString(e.X, info, consts, depth+1)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		l, lok := tempGuardEvalString(e.X, info, consts, depth+1)
		r, rok := tempGuardEvalString(e.Y, info, consts, depth+1)
		if !lok || !rok {
			return "", false
		}
		return l + r, true
	case *ast.Ident:
		if consts != nil {
			return consts.lookupString(e.Name)
		}
	}
	return "", false
}

func tempGuardEvalInt(expr ast.Expr, info *tempGuardImportInfo, consts *tempGuardConstEval, depth int) (int64, bool) {
	if expr == nil || depth > 32 {
		return 0, false
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.INT {
			return 0, false
		}
		v, err := strconv.ParseInt(e.Value, 0, 64)
		return v, err == nil
	case *ast.ParenExpr:
		return tempGuardEvalInt(e.X, info, consts, depth+1)
	case *ast.SelectorExpr:
		id, ok := e.X.(*ast.Ident)
		if !ok || id.Obj != nil {
			return 0, false
		}
		if info.osAliases[id.Name] {
			if v, known := tempGuardOSFlagValues[e.Sel.Name]; known {
				return v, true
			}
		}
		return 0, false
	case *ast.Ident:
		if consts != nil {
			if v, ok := consts.lookupInt(e.Name); ok {
				return v, true
			}
		}
		if info.dotOS {
			if v, known := tempGuardOSFlagValues[e.Name]; known {
				return v, true
			}
		}
	case *ast.BinaryExpr:
		if e.Op != token.OR {
			return 0, false
		}
		lv, lok := tempGuardEvalInt(e.X, info, consts, depth+1)
		rv, rok := tempGuardEvalInt(e.Y, info, consts, depth+1)
		if !lok || !rok {
			return 0, false
		}
		return lv | rv, true
	}
	return 0, false
}

// tempGuardFileCtx holds lexical scope and initializer information for one
// parsed file. Declaration positions are stored so a local binding only
// shadows a package qualifier after its declaration point.
type tempGuardFileCtx struct {
	info       tempGuardImportInfo
	consts     *tempGuardConstEval
	parent     map[ast.Node]ast.Node
	scopes     map[ast.Node]map[string]token.Pos
	inits      map[ast.Node]map[string][]ast.Expr
	scopeStack []ast.Node
	// localNames are top-level functions/variables declared in the scanned
	// file itself, used to avoid treating a same-named package function as a
	// dot-imported stdlib call.
	localNames map[string]bool
}

func tempGuardBuildCtx(file *ast.File, info tempGuardImportInfo, consts *tempGuardConstEval) *tempGuardFileCtx {
	ctx := &tempGuardFileCtx{
		info:       info,
		consts:     consts,
		parent:     map[ast.Node]ast.Node{},
		scopes:     map[ast.Node]map[string]token.Pos{},
		inits:      map[ast.Node]map[string][]ast.Expr{},
		localNames: map[string]bool{},
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name != nil {
				ctx.localNames[d.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, n := range vs.Names {
					ctx.localNames[n.Name] = true
				}
			}
		}
	}
	ast.Walk(&tempGuardScopeVisitor{ctx: ctx}, file)
	return ctx
}

type tempGuardScopeVisitor struct {
	ctx *tempGuardFileCtx
}

func (v *tempGuardScopeVisitor) Visit(n ast.Node) ast.Visitor {
	if n == nil {
		if len(v.ctx.scopeStack) > 0 {
			v.ctx.scopeStack = v.ctx.scopeStack[:len(v.ctx.scopeStack)-1]
		}
		return nil
	}
	if len(v.ctx.scopeStack) > 0 {
		v.ctx.parent[n] = v.ctx.scopeStack[len(v.ctx.scopeStack)-1]
	}
	switch node := n.(type) {
	case *ast.FuncDecl:
		scope := v.declareScope(node)
		v.addFieldNames(scope, node.Recv, node.Pos())
		if node.Type != nil && node.Type.Params != nil {
			v.addFieldNames(scope, node.Type.Params, node.Pos())
		}
		if node.Type != nil && node.Type.Results != nil {
			v.addFieldNames(scope, node.Type.Results, node.Pos())
		}
	case *ast.FuncLit:
		scope := v.declareScope(node)
		if node.Type != nil {
			if node.Type.Params != nil {
				v.addFieldNames(scope, node.Type.Params, node.Pos())
			}
			if node.Type.Results != nil {
				v.addFieldNames(scope, node.Type.Results, node.Pos())
			}
		}
	case *ast.BlockStmt, *ast.IfStmt, *ast.ForStmt,
		*ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt,
		*ast.CaseClause, *ast.CommClause:
		v.declareScope(node)
	case *ast.ValueSpec:
		scope := v.nearestScope()
		if scope != nil {
			for i, name := range node.Names {
				if name.Name == "_" {
					continue
				}
				// Keep the earliest declaration in a scope: later :=
				// redeclarations reuse the same block binding and must not
				// move the declaration point past earlier uses.
				if _, exists := v.ctx.scopes[scope][name.Name]; !exists {
					v.ctx.scopes[scope][name.Name] = name.Pos()
				}
				switch {
				case i < len(node.Values) && node.Values[i] != nil:
					v.ctx.addInit(scope, name.Name, node.Values[i])
				case len(node.Values) == 1:
					v.ctx.addInit(scope, name.Name, node.Values[0])
				}
			}
		}
	case *ast.AssignStmt:
		scope := v.nearestScope()
		if scope == nil {
			break
		}
		for i, lhs := range node.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			targetScope := scope
			if node.Tok == token.DEFINE {
				if _, exists := v.ctx.scopes[scope][id.Name]; !exists {
					v.ctx.scopes[scope][id.Name] = id.Pos()
				}
			} else if owner := v.ownerScope(id.Name, id.Pos(), n); owner != nil {
				targetScope = owner
			}
			switch {
			case i < len(node.Rhs):
				v.ctx.addInit(targetScope, id.Name, node.Rhs[i])
			case len(node.Rhs) == 1:
				v.ctx.addInit(targetScope, id.Name, node.Rhs[0])
			}
		}
	case *ast.RangeStmt:
		scope := v.declareScope(node)
		if node.Tok == token.DEFINE {
			v.addRangeName(scope, node.Key)
			v.addRangeName(scope, node.Value)
		}
	}
	v.ctx.scopeStack = append(v.ctx.scopeStack, n)
	return v
}

func (v *tempGuardScopeVisitor) declareScope(n ast.Node) ast.Node {
	if _, ok := v.ctx.scopes[n]; !ok {
		v.ctx.scopes[n] = map[string]token.Pos{}
	}
	return n
}

func (v *tempGuardScopeVisitor) addFieldNames(scope ast.Node, fields *ast.FieldList, fallback token.Pos) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		for _, name := range field.Names {
			if name.Name != "_" {
				pos := name.Pos()
				if pos == token.NoPos {
					pos = fallback
				}
				v.ctx.scopes[scope][name.Name] = pos
			}
		}
	}
}

func (v *tempGuardScopeVisitor) addRangeName(scope ast.Node, expr ast.Expr) {
	if id, ok := expr.(*ast.Ident); ok && id.Name != "_" {
		v.ctx.scopes[scope][id.Name] = id.Pos()
	}
}

func (v *tempGuardScopeVisitor) nearestScope() ast.Node {
	for i := len(v.ctx.scopeStack) - 1; i >= 0; i-- {
		n := v.ctx.scopeStack[i]
		if _, ok := v.ctx.scopes[n]; ok {
			return n
		}
	}
	return nil
}

func (v *tempGuardScopeVisitor) ownerScope(name string, pos token.Pos, from ast.Node) ast.Node {
	n := from
	for n != nil {
		if declPos, ok := v.ctx.scopes[n][name]; ok && declPos <= pos {
			return n
		}
		n = v.ctx.parent[n]
	}
	return nil
}

func (ctx *tempGuardFileCtx) addInit(scope ast.Node, name string, expr ast.Expr) {
	if ctx.inits[scope] == nil {
		ctx.inits[scope] = map[string][]ast.Expr{}
	}
	ctx.inits[scope][name] = append(ctx.inits[scope][name], expr)
}

// scopeChain returns the scope nodes visible from node, innermost first.
func (ctx *tempGuardFileCtx) scopeChain(node ast.Node) []ast.Node {
	var chain []ast.Node
	n := node
	for n != nil {
		if _, ok := ctx.scopes[n]; ok {
			chain = append(chain, n)
		}
		n = ctx.parent[n]
	}
	return chain
}

// shadowsNode is the exact lexical check: name must be declared in a scope
// on the node's ancestor chain before the use position.
func (ctx *tempGuardFileCtx) shadowsNode(name string, node ast.Node, usePos token.Pos) bool {
	for _, scope := range ctx.scopeChain(node) {
		if declPos, ok := ctx.scopes[scope][name]; ok && declPos < usePos {
			return true
		}
	}
	return false
}

// localInits returns initializers attached to name in the nearest scope that
// declares it before usePos. Initializer expressions starting at or after
// the use (including later same-block re-declarations) are ignored.
func (ctx *tempGuardFileCtx) localInits(name string, node ast.Node, usePos token.Pos) []ast.Expr {
	for _, scope := range ctx.scopeChain(node) {
		declPos, ok := ctx.scopes[scope][name]
		if !ok || !(declPos < usePos) {
			continue
		}
		var out []ast.Expr
		for _, init := range ctx.inits[scope][name] {
			if init.Pos() < usePos {
				out = append(out, init)
			}
		}
		return out
	}
	return nil
}

// declarationScope returns the innermost scope declaring name before usePos,
// so a declaration textually after the use can never shadow an outer binding.
func (ctx *tempGuardFileCtx) declarationScope(name string, node ast.Node, usePos token.Pos) ast.Node {
	for _, scope := range ctx.scopeChain(node) {
		if declPos, ok := ctx.scopes[scope][name]; ok && declPos < usePos {
			return scope
		}
	}
	return nil
}

func (ctx *tempGuardFileCtx) nearestScopeNode(node ast.Node) ast.Node {
	for _, scope := range ctx.scopeChain(node) {
		return scope
	}
	return nil
}

// osCall resolves a call to an os function under the file's import aliases,
// honoring local shadowing and dot imports.
func (ctx *tempGuardFileCtx) osCall(call *ast.CallExpr) (string, bool) {
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		id, ok := f.X.(*ast.Ident)
		if !ok {
			return "", false
		}
		if ctx.shadowsNode(id.Name, id, id.Pos()) {
			return "", false
		}
		if ctx.info.osAliases[id.Name] {
			return f.Sel.Name, true
		}
	case *ast.Ident:
		if ctx.shadowsNode(f.Name, f, f.Pos()) {
			return "", false
		}
		if ctx.info.dotOS {
			return f.Name, true
		}
	}
	return "", false
}

// calleeIsStdlib reports whether a call target is a standard-library
// function/method. Local qualifiers and same-package/third-party functions
// return false so argument passing is treated as possible takeover.
func (ctx *tempGuardFileCtx) calleeIsStdlib(call *ast.CallExpr) bool {
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		id, ok := f.X.(*ast.Ident)
		if !ok {
			return false
		}
		if ctx.shadowsNode(id.Name, id, id.Pos()) {
			return false
		}
		path, ok := ctx.info.qualifiers[id.Name]
		return ok && tempGuardIsStdlibPath(path)
	case *ast.Ident:
		if ctx.shadowsNode(f.Name, f, f.Pos()) {
			return false
		}
		// An exact export match is stdlib; for an unmapped stdlib dot import,
		// a non-local bare name is conservatively treated as a stdlib consumer
		// rather than an ownership-taking user callee.
		return ctx.dotStdlibBareCall(f.Name)
	}
	return false
}

// tempGuardSlicesCopyCalls are the stdlib slices helpers that return a new
// container sharing the same element values. Only slices.Concat forwards
// every argument; the other helpers take a single source slice.
var tempGuardSlicesCopyCalls = map[string]bool{
	"Clone": true, "Clip": true, "Compact": true, "CompactFunc": true, "Concat": true,
}

// tempGuardMapsCopyCalls are the stdlib maps shallow-copy helpers.
var tempGuardMapsCopyCalls = map[string]bool{"Clone": true}

// shallowCopyArgs returns the source-container arguments whose elements a
// stdlib slices/maps shallow-copy helper preserves. Matching uses exact
// import paths so a third-party package ending in /slices or /maps is not
// mistaken for the standard library. Returns nil when call is not such a
// helper.
func (ctx *tempGuardFileCtx) shallowCopyArgs(call *ast.CallExpr) []ast.Expr {
	var path, name string
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		id, ok := f.X.(*ast.Ident)
		if !ok || ctx.shadowsNode(id.Name, id, id.Pos()) {
			return nil
		}
		// Exact path match; a third-party "example.com/foo/slices" must not
		// qualify even though its last segment is "slices".
		path = ctx.info.qualifiers[id.Name]
		name = f.Sel.Name
	case *ast.Ident:
		if ctx.shadowsNode(f.Name, f, f.Pos()) || ctx.localNames[f.Name] {
			return nil
		}
		for _, p := range ctx.info.dotStdlibPaths {
			if (p == "slices" && tempGuardSlicesCopyCalls[f.Name]) ||
				(p == "maps" && tempGuardMapsCopyCalls[f.Name]) {
				path, name = p, f.Name
				break
			}
		}
		if path == "" {
			return nil
		}
	default:
		return nil
	}

	switch path {
	case "slices":
		if !tempGuardSlicesCopyCalls[name] {
			return nil
		}
		if name == "Concat" {
			return call.Args
		}
		if len(call.Args) > 0 {
			return call.Args[:1]
		}
	case "maps":
		if name != "Clone" || len(call.Args) == 0 {
			return nil
		}
		return call.Args[:1]
	}
	return nil
}

// pathTainted reports whether expr's value is derived from a shared temp
// root (os.TempDir or a /tmp, /var/tmp literal).
func (ctx *tempGuardFileCtx) pathTainted(expr ast.Expr, node ast.Node, depth int) bool {
	if expr == nil || depth > 32 {
		return false
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return false
		}
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			return false
		}
		return tempGuardIsSharedTempRoot(s)
	case *ast.ParenExpr:
		return ctx.pathTainted(e.X, node, depth+1)
	case *ast.BinaryExpr:
		return ctx.pathTainted(e.X, node, depth+1) || ctx.pathTainted(e.Y, node, depth+1)
	case *ast.Ident:
		if ctx.shadowsNode(e.Name, e, e.Pos()) {
			for _, init := range ctx.localInits(e.Name, e, e.Pos()) {
				if ctx.pathTainted(init, e, depth+1) {
					return true
				}
			}
			return false
		}
		if ctx.consts != nil {
			if s, ok := ctx.consts.lookupString(e.Name); ok {
				return tempGuardIsSharedTempRoot(s)
			}
		}
		return false
	case *ast.SelectorExpr:
		return ctx.pathTainted(e.X, node, depth+1)
	case *ast.CallExpr:
		if name, ok := ctx.osCall(e); ok {
			switch name {
			case "TempDir":
				return true
			case "CreateTemp", "MkdirTemp":
				// Private unpredictable resource; not a fixed shared path.
				return false
			}
		}
		if tainted, handled := ctx.pathTransformTainted(e, depth); handled {
			return tainted
		}
		for _, arg := range e.Args {
			if ctx.pathTainted(arg, node, depth+1) {
				return true
			}
		}
		return false
	case *ast.IndexExpr:
		return ctx.pathTainted(e.X, node, depth+1) || ctx.pathTainted(e.Index, node, depth+1)
	case *ast.IndexListExpr:
		if ctx.pathTainted(e.X, node, depth+1) {
			return true
		}
		for _, idx := range e.Indices {
			if ctx.pathTainted(idx, node, depth+1) {
				return true
			}
		}
	case *ast.SliceExpr:
		return ctx.pathTainted(e.X, node, depth+1) ||
			ctx.pathTainted(e.Low, node, depth+1) ||
			ctx.pathTainted(e.High, node, depth+1) ||
			ctx.pathTainted(e.Max, node, depth+1)
	case *ast.StarExpr:
		return ctx.pathTainted(e.X, node, depth+1)
	case *ast.UnaryExpr:
		return ctx.pathTainted(e.X, node, depth+1)
	case *ast.KeyValueExpr:
		return ctx.pathTainted(e.Value, node, depth+1)
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			if ctx.pathTainted(elt, node, depth+1) {
				return true
			}
		}
	}
	return false
}

// pathTransformTainted reports how a strings/path transform propagates
// temp-root taint. handled=false means the call is not a recognized stdlib
// transform and the caller should inspect every argument.
func (ctx *tempGuardFileCtx) pathTransformTainted(call *ast.CallExpr, depth int) (tainted bool, handled bool) {
	var bare string
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		bare = f.Sel.Name
		id, ok := f.X.(*ast.Ident)
		if !ok || ctx.shadowsNode(id.Name, id, id.Pos()) {
			return false, false
		}
		pkg := ctx.info.qualifiers[id.Name]
		base := pkg
		if i := strings.LastIndex(pkg, "/"); i >= 0 {
			base = pkg[i+1:]
		}
		if base != "strings" && base != "path" && base != "filepath" {
			return false, false
		}
	case *ast.Ident:
		bare = f.Name
		if ctx.shadowsNode(bare, f, f.Pos()) || !ctx.dotPathPackageExported(bare) {
			return false, false
		}
	default:
		return false, false
	}

	if tempGuardPathFreeCalls[bare] {
		// Predicates and index lookups return bool/int; filepath.Rel drops
		// the base directory and does not preserve a shared-root prefix.
		return false, true
	}

	argTainted := func(i int) bool {
		if i >= len(call.Args) {
			return false
		}
		return ctx.pathTainted(call.Args[i], call, depth+1)
	}

	switch bare {
	case "TrimSpace", "Trim", "TrimSuffix":
		// Trimming/cutting cannot remove a leading shared-root prefix.
		return argTainted(0), true
	case "Replace", "ReplaceAll":
		// Both the source and the replacement string flow into the result.
		return argTainted(0) || argTainted(2), true
	case "TrimPrefix":
		// Taint is cleared only when the prefix actually removes the shared
		// temp root; otherwise the original argument still flows through.
		if ctx.trimPrefixStripsRoot(call) {
			return false, true
		}
		return argTainted(0), true
	default:
		return false, false
	}
}

// dotPathPackageExported reports whether name is exported by a dot-imported
// strings/path/filepath package.
func (ctx *tempGuardFileCtx) dotPathPackageExported(name string) bool {
	for _, path := range ctx.info.dotStdlibPaths {
		base := path
		if i := strings.LastIndex(path, "/"); i >= 0 {
			base = path[i+1:]
		}
		if base != "strings" && base != "path" && base != "filepath" {
			continue
		}
		if tempGuardStdlibExportedNames(path)[name] {
			return true
		}
	}
	return false
}

// trimPrefixStripsRoot reports whether a TrimPrefix call's prefix argument is
// exactly a shared temp root (literal or os.TempDir()), so stripping it removes
// the unsafe root prefix. A deeper or unrelated prefix is not treated as a
// root strip: the source may not even start with it.
func (ctx *tempGuardFileCtx) trimPrefixStripsRoot(call *ast.CallExpr) bool {
	if len(call.Args) < 2 {
		return false
	}
	var literal string
	switch prefix := call.Args[1].(type) {
	case *ast.BasicLit:
		if prefix.Kind != token.STRING {
			return false
		}
		s, err := strconv.Unquote(prefix.Value)
		if err != nil {
			return false
		}
		literal = s
	case *ast.Ident:
		if ctx.consts != nil {
			if s, ok := ctx.consts.lookupString(prefix.Name); ok {
				literal = s
			}
		}
	case *ast.CallExpr:
		if name, ok := ctx.osCall(prefix); ok && name == "TempDir" {
			return true
		}
	}
	if literal == "" {
		return false
	}
	literal = strings.ReplaceAll(literal, "\\", "/")
	for _, root := range tempGuardPathRoots {
		if literal == root || literal == root+"/" {
			return true
		}
	}
	return false
}

func tempGuardIsSharedTempRoot(p string) bool {
	p = strings.ReplaceAll(p, "\\", "/")
	for _, root := range tempGuardPathRoots {
		if p == root || strings.HasPrefix(p, root+"/") {
			return true
		}
	}
	return false
}

// flagsRisk resolves whether OpenFile flags perform a write/create operation.
// known=false means the flags could not be resolved, in which case the caller
// conservatively reports. Only a fully resolved pure O_RDONLY set is safe.
func (ctx *tempGuardFileCtx) flagsRisk(expr ast.Expr, node ast.Node, depth int) (risk bool, known bool) {
	if expr == nil || depth > 32 {
		return false, false
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.INT {
			return false, false
		}
		v, err := strconv.ParseInt(e.Value, 0, 64)
		if err != nil {
			return false, false
		}
		return v&tempGuardWriteFlagBits != 0, true
	case *ast.ParenExpr:
		return ctx.flagsRisk(e.X, node, depth+1)
	case *ast.BinaryExpr:
		if e.Op != token.OR {
			return false, false
		}
		r1, k1 := ctx.flagsRisk(e.X, node, depth+1)
		r2, k2 := ctx.flagsRisk(e.Y, node, depth+1)
		return r1 || r2, k1 && k2
	case *ast.SelectorExpr:
		id, ok := e.X.(*ast.Ident)
		if !ok || ctx.shadowsNode(id.Name, id, id.Pos()) || !ctx.info.osAliases[id.Name] {
			return false, false
		}
		v, ok := tempGuardOSFlagValues[e.Sel.Name]
		if !ok {
			return false, false
		}
		return v&tempGuardWriteFlagBits != 0, true
	case *ast.Ident:
		if ctx.shadowsNode(e.Name, e, e.Pos()) {
			inits := ctx.localInits(e.Name, e, e.Pos())
			if len(inits) == 0 {
				return false, false
			}
			// Every reachable initializer must be known and read-only. A
			// single known-write initializer is a definite risk; any unknown
			// one (e.g. reassignment to a function call) fails closed.
			allKnownSafe := true
			for _, init := range inits {
				r, k := ctx.flagsRisk(init, e, depth+1)
				if k && r {
					return true, true
				}
				if !k || r {
					allKnownSafe = false
				}
			}
			if allKnownSafe {
				return false, true
			}
			return false, false
		}
		if ctx.consts != nil {
			if v, ok := ctx.consts.lookupInt(e.Name); ok {
				return v&tempGuardWriteFlagBits != 0, true
			}
		}
		if ctx.info.dotOS {
			if v, ok := tempGuardOSFlagValues[e.Name]; ok {
				return v&tempGuardWriteFlagBits != 0, true
			}
		}
		return false, false
	}
	return false, false
}

// tempGuardResource identifies one CreateTemp/MkdirTemp call by position.
type tempGuardResource struct {
	pos   token.Pos
	scope ast.Node
	name  string
	line  int
	kind  string // "file" or "dir"
}

// tempGuardAlias is a derived path variable such as tmpName := f.Name().
type tempGuardAlias struct {
	name  string
	scope ast.Node
	pos   token.Pos
	res   *tempGuardResource
}

// tempGuardLeakAnalysis collects ownership evidence for one function body,
// including nested function literals (deferred closures included).
type tempGuardLeakAnalysis struct {
	ctx     *tempGuardFileCtx
	fset    *token.FileSet
	relPath string

	bindings []*tempGuardResource
	aliases  []tempGuardAlias
	// carriers records resources held by a named carrier root, keyed by the
	// root's lexical declaration scope and (for structs) field name. field is
	// "" for a whole-value store or a slice element. Field reads only match
	// their own field or whole-value entries, so cur.bytes never matches an
	// entry stored under cur.path.
	carriers map[string][]tempGuardCarrier
	cleaned  map[token.Pos]bool
	escaped  map[token.Pos]bool
	orphans  []int
}

// tempGuardCarrier is one resource stored under a carrier root.
type tempGuardCarrier struct {
	scope ast.Node
	field string
	pos   token.Pos
}

func tempGuardAnalyzeLeak(fset *token.FileSet, relPath string, fn *ast.FuncDecl, ctx *tempGuardFileCtx) []Finding {
	a := &tempGuardLeakAnalysis{
		ctx:      ctx,
		fset:     fset,
		relPath:  relPath,
		carriers: map[string][]tempGuardCarrier{},
		cleaned:  map[token.Pos]bool{},
		escaped:  map[token.Pos]bool{},
	}

	// Pass 1: bind every CreateTemp/MkdirTemp call independently by position.
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name, isOS := ctx.osCall(call)
		if !isOS || (name != "CreateTemp" && name != "MkdirTemp") {
			return true
		}
		lhs, ok := tempGuardRawLHS(call, ctx)
		if !ok || len(lhs) == 0 {
			// A creator call directly returned escapes its lifecycle.
			if tempGuardParentIsReturn(call, ctx) {
				return true
			}
			// Unbound call result: the temp resource is discarded immediately.
			a.orphans = append(a.orphans, fset.Position(call.Pos()).Line)
			return true
		}
		first := lhs[0]
		switch id := first.(type) {
		case *ast.Ident:
			if id.Name == "_" {
				// Blank first LHS discards the handle/path and cannot be cleaned.
				a.orphans = append(a.orphans, fset.Position(call.Pos()).Line)
				return true
			}
			scope := ctx.declarationScope(id.Name, call, call.Pos())
			if scope == nil {
				scope = ctx.nearestScopeNode(call)
			}
			kind := "file"
			if name == "MkdirTemp" {
				kind = "dir"
			}
			a.bindings = append(a.bindings, &tempGuardResource{
				pos:   call.Pos(),
				scope: scope,
				name:  id.Name,
				line:  fset.Position(call.Pos()).Line,
				kind:  kind,
			})
		case *ast.SelectorExpr, *ast.IndexExpr, *ast.IndexListExpr:
			// s.f, err = os.CreateTemp(...): the first result is stored into a
			// field/index, i.e. ownership escapes immediately; no local binding.
			return true
		}
		return true
	})

	// Pass 2: derived path aliases such as tmpName := f.Name().
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, rhs := range assign.Rhs {
			id := tempGuardNameCallReceiver(rhs)
			if id == nil {
				continue
			}
			res := a.resolveIdent(id, rhs)
			if res == nil {
				continue
			}
			targetIdx := i
			if len(assign.Lhs) == 1 {
				targetIdx = 0
			}
			if targetIdx >= len(assign.Lhs) {
				continue
			}
			lhs, ok := assign.Lhs[targetIdx].(*ast.Ident)
			if !ok || lhs.Name == "_" {
				continue
			}
			scope := ctx.declarationScope(lhs.Name, rhs, rhs.Pos())
			if scope == nil {
				scope = ctx.nearestScopeNode(assign)
			}
			a.aliases = append(a.aliases, tempGuardAlias{
				name:  lhs.Name,
				scope: scope,
				pos:   lhs.Pos(),
				res:   res,
			})
		}
		return true
	})

	// Pass 2b: track resources stored into local carriers (struct fields,
	// slices and index aliases), e.g. cur = chunkInfo{path: tmp.Name()} or
	// chunks = append(chunks, cur). Later os.Remove(cur.path) /
	// os.Rename(tail.path, ...) must resolve back to those resources. Entries
	// are scoped to the root's declaration and keyed by struct field so
	// cur.bytes never matches cur.path and same-named carriers in nested
	// blocks do not interfere.
	// Run assignment and append collection to a fixed point: an append can
	// populate a slice that a later Clone/Compact assignment propagates, and
	// an append can in turn read a struct carrier built by an assignment.
	for round := 0; round < 8; round++ {
		before := a.carrierEntryCount()
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for i, lhs := range assign.Lhs {
				rhs := tempGuardRHSAt(assign, i)
				switch l := lhs.(type) {
				case *ast.Ident:
					if l.Name == "_" {
						continue
					}
					scope := a.carrierScope(l.Name, rhs)
					for field, positions := range a.carrierFields(rhs, assign) {
						for _, pos := range positions {
							a.addCarrier(l.Name, scope, field, pos)
						}
					}
				case *ast.SelectorExpr:
					root, ok := l.X.(*ast.Ident)
					if !ok || root.Name == "_" {
						continue
					}
					scope := a.carrierScope(root.Name, rhs)
					for _, res := range a.expressionResources(rhs, assign) {
						a.addCarrier(root.Name, scope, l.Sel.Name, res.pos)
					}
				}
			}
			return true
		})
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			id, ok := call.Fun.(*ast.Ident)
			if !ok || id.Name != "append" || len(call.Args) < 2 {
				return true
			}
			slice, ok := call.Args[0].(*ast.Ident)
			if !ok {
				return true
			}
			scope := a.carrierScope(slice.Name, call)
			for _, arg := range call.Args[1:] {
				for field, positions := range a.carrierFields(arg, call) {
					for _, pos := range positions {
						a.addCarrier(slice.Name, scope, field, pos)
					}
				}
			}
			return true
		})
		if a.carrierEntryCount() == before {
			break
		}
	}

	// Pass 3: cleanup, transfer and escape evidence.
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			osName, isOS := ctx.osCall(node)
			if isOS && (osName == "Remove" || osName == "RemoveAll") && len(node.Args) >= 1 {
				for _, res := range a.cleanupResources(node.Args[0], node) {
					a.cleaned[res.pos] = true
				}
			}
			if isOS && osName == "Rename" && len(node.Args) >= 1 {
				for _, res := range a.cleanupResources(node.Args[0], node) {
					a.cleaned[res.pos] = true
				}
			}
			// append stores the value into a slice. Only a slice owned outside
			// the function (parameter/result/receiver or package global) takes
			// ownership; appending to a body-local slice is not an escape, and
			// Pass 2b keeps the carrier so field/index cleanup still resolves.
			if id, ok := node.Fun.(*ast.Ident); ok &&
				!ctx.shadowsNode(id.Name, id, id.Pos()) && id.Name == "append" {
				nonLocal := true
				if slice, ok := node.Args[0].(*ast.Ident); ok {
					nonLocal = a.isNonLocalSlice(slice)
				}
				if nonLocal {
					for _, arg := range node.Args[1:] {
						for _, res := range a.expressionResources(arg, node) {
							a.escaped[res.pos] = true
						}
					}
				}
				return true
			}
			// A method call on the resource itself (f.Write, f.Close, ...) is
			// ordinary use; its receiver is not an argument.
			var receiver *ast.Ident
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok {
					receiver = id
				}
			}
			// Standard-library calls (filepath.Join, os.Chmod, io.Copy, fmt,
			// log, json/gob encoders, ...) only consume the resource and do not
			// take over its lifecycle; they must not suppress the leak.
			if ctx.calleeIsStdlib(node) {
				return true
			}
			for _, arg := range node.Args {
				for _, res := range a.references(arg, node) {
					if receiver != nil && a.sameResource(receiver, res, node) {
						continue
					}
					// User-defined or third-party callees are treated as takeover.
					a.escaped[res.pos] = true
				}
			}
		case *ast.ReturnStmt:
			for _, result := range node.Results {
				for _, res := range a.returnResources(result, node) {
					a.escaped[res.pos] = true
				}
			}
		case *ast.AssignStmt:
			// Short declarations introduce new locals; they cannot escape by
			// themselves and the creator binding is recorded in Pass 1.
			if node.Tok == token.DEFINE {
				break
			}
			for i, lhs := range node.Lhs {
				id, isIdent := lhs.(*ast.Ident)
				if isIdent && id.Name == "_" {
					continue
				}
				store := tempGuardIsStoreTarget(lhs)
				if !store {
					// A bare identifier not bound in this function is a
					// package-level variable assignment: an escape.
					if !isIdent || ctx.shadowsNode(id.Name, id, id.Pos()) {
						continue
					}
				}
				rhs := tempGuardRHSAt(node, i)
				for _, res := range a.deepResources(rhs, node) {
					a.escaped[res.pos] = true
				}
				// global, _ = os.CreateTemp(...): match the binding created at
				// this exact creator call (the LHS precedes the call textually).
				if isIdent {
					if call, ok := rhs.(*ast.CallExpr); ok {
						if res := a.bindingAt(call.Pos()); res != nil {
							a.escaped[res.pos] = true
						}
					}
				}
			}
		}
		return true
	})

	var findings []Finding
	for _, line := range a.orphans {
		findings = append(findings, Finding{
			File:   relPath,
			Line:   line,
			Kind:   KindUnremovedTemp,
			Detail: "os.CreateTemp/os.MkdirTemp result is discarded without binding; the temporary resource leaks and cannot be cleaned (use defer os.Remove/os.RemoveAll or bind and rename it)",
		})
	}
	for _, res := range a.bindings {
		if a.cleaned[res.pos] || a.escaped[res.pos] {
			continue
		}
		word := "temporary file"
		if res.kind == "dir" {
			word = "temporary directory"
		}
		findings = append(findings, Finding{
			File: relPath,
			Line: res.line,
			Kind: KindUnremovedTemp,
			Detail: fmt.Sprintf("os.%s bound to %q is neither removed/renamed nor escaped in this function; %s leaks after the function returns (use defer os.Remove/os.RemoveAll, os.Rename, or transfer ownership)",
				tempGuardCreateName(res.kind), res.name, word),
		})
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		return findings[i].Kind < findings[j].Kind
	})
	return findings
}

func tempGuardCreateName(kind string) string {
	if kind == "dir" {
		return "MkdirTemp"
	}
	return "CreateTemp"
}

func tempGuardNameCallReceiver(expr ast.Expr) *ast.Ident {
	if call, ok := expr.(*ast.CallExpr); ok {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Name" {
			if id, ok := sel.X.(*ast.Ident); ok {
				return id
			}
		}
	}
	if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Name" {
		if id, ok := sel.X.(*ast.Ident); ok {
			return id
		}
	}
	return nil
}

func tempGuardRHSAt(stmt *ast.AssignStmt, i int) ast.Expr {
	if i < len(stmt.Rhs) {
		return stmt.Rhs[i]
	}
	if len(stmt.Rhs) == 1 {
		return stmt.Rhs[0]
	}
	return nil
}

func tempGuardIsCreatorCall(expr ast.Expr, ctx *tempGuardFileCtx) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	name, isOS := ctx.osCall(call)
	return isOS && (name == "CreateTemp" || name == "MkdirTemp")
}

// tempGuardRawLHS returns the raw LHS identifiers of an assignment/value spec
// wrapping the creator call, preserving positions (the first LHS may be a
// field selector rather than an identifier).
func tempGuardRawLHS(call *ast.CallExpr, ctx *tempGuardFileCtx) ([]ast.Expr, bool) {
	parent := ctx.parent[call]
	for parent != nil {
		switch p := parent.(type) {
		case *ast.AssignStmt:
			for _, rhs := range p.Rhs {
				if rhs == call {
					return p.Lhs, true
				}
			}
			return nil, false
		case *ast.ValueSpec:
			for _, val := range p.Values {
				if val == call {
					out := make([]ast.Expr, len(p.Names))
					for i, name := range p.Names {
						out[i] = name
					}
					return out, true
				}
			}
			return nil, false
		case *ast.ExprStmt:
			return nil, false
		}
		parent = ctx.parent[parent]
	}
	return nil, false
}

func tempGuardIsStoreTarget(expr ast.Expr) bool {
	switch expr.(type) {
	case *ast.SelectorExpr, *ast.IndexExpr, *ast.IndexListExpr:
		return true
	}
	return false
}

// tempGuardParentIsReturn reports whether call is directly returned without
// an assignment (e.g. return os.CreateTemp(...)).
func tempGuardParentIsReturn(call *ast.CallExpr, ctx *tempGuardFileCtx) bool {
	for parent := ctx.parent[call]; parent != nil; parent = ctx.parent[parent] {
		switch parent.(type) {
		case *ast.ReturnStmt:
			return true
		case *ast.AssignStmt, *ast.ValueSpec, *ast.ExprStmt:
			return false
		}
	}
	return false
}

// bindingAt returns the resource bound by the creator call at pos.
func (a *tempGuardLeakAnalysis) bindingAt(pos token.Pos) *tempGuardResource {
	for _, res := range a.bindings {
		if res.pos == pos {
			return res
		}
	}
	return nil
}

// resolveIdent finds the latest binding/alias visible at useNode whose
// declaration precedes the identifier use.
func (a *tempGuardLeakAnalysis) resolveIdent(id *ast.Ident, node ast.Node) *tempGuardResource {
	usePos := id.Pos()
	for _, scope := range a.ctx.scopeChain(node) {
		// Latest resource bound directly in this scope before use.
		var best *tempGuardResource
		for _, res := range a.bindings {
			if res.scope == scope && res.name == id.Name && res.pos < usePos {
				if best == nil || res.pos > best.pos {
					best = res
				}
			}
		}
		if best != nil {
			return best
		}
		var bestAlias *tempGuardAlias
		for i := range a.aliases {
			al := &a.aliases[i]
			if al.scope == scope && al.name == id.Name && al.pos < usePos {
				if bestAlias == nil || al.pos > bestAlias.pos {
					bestAlias = al
				}
			}
		}
		if bestAlias != nil {
			return bestAlias.res
		}
	}
	return nil
}

func (a *tempGuardLeakAnalysis) resolveExpr(expr ast.Expr, node ast.Node) *tempGuardResource {
	switch e := expr.(type) {
	case *ast.Ident:
		return a.resolveIdent(e, node)
	case *ast.SelectorExpr:
		if e.Sel.Name == "Name" {
			if id, ok := e.X.(*ast.Ident); ok {
				return a.resolveIdent(id, node)
			}
		}
	case *ast.CallExpr:
		if id := tempGuardNameCallReceiver(e); id != nil {
			return a.resolveIdent(id, node)
		}
	}
	return nil
}

func (a *tempGuardLeakAnalysis) sameResource(receiver *ast.Ident, res *tempGuardResource, node ast.Node) bool {
	got := a.resolveIdent(receiver, node)
	return got != nil && got.pos == res.pos
}

// carrierScope returns the lexical scope declaring root at the RHS position;
// nil means a package-level/global carrier.
func (a *tempGuardLeakAnalysis) carrierScope(name string, node ast.Node) ast.Node {
	if node == nil {
		return nil
	}
	return a.ctx.declarationScope(name, node, node.Pos())
}

// carrierEntryCount returns the total number of stored carrier entries.
func (a *tempGuardLeakAnalysis) carrierEntryCount() int {
	n := 0
	for _, entries := range a.carriers {
		n += len(entries)
	}
	return n
}

func (a *tempGuardLeakAnalysis) addCarrier(name string, scope ast.Node, field string, pos token.Pos) {
	for _, c := range a.carriers[name] {
		if c.scope == scope && c.field == field && c.pos == pos {
			return
		}
	}
	a.carriers[name] = append(a.carriers[name], tempGuardCarrier{scope: scope, field: field, pos: pos})
}

// visibleCarrierEntries returns entries for root declared in scope.
func (a *tempGuardLeakAnalysis) visibleCarrierEntries(name string, scope ast.Node) []tempGuardCarrier {
	var out []tempGuardCarrier
	for _, c := range a.carriers[name] {
		if c.scope == scope {
			out = append(out, c)
		}
	}
	return out
}

// carrierFields attributes each resource found in expr to the struct field it
// is stored under; "" means a whole-value store or slice element.
func (a *tempGuardLeakAnalysis) carrierFields(expr ast.Expr, node ast.Node) map[string][]token.Pos {
	out := map[string][]token.Pos{}
	add := func(field string, res *tempGuardResource) {
		if res == nil {
			return
		}
		for _, p := range out[field] {
			if p == res.pos {
				return
			}
		}
		out[field] = append(out[field], res.pos)
	}

	switch e := expr.(type) {
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok {
					for _, res := range a.expressionResources(kv.Value, node) {
						add(id.Name, res)
					}
					continue
				}
			}
			for _, res := range a.expressionResources(elt, node) {
				add("", res)
			}
		}
	case *ast.Ident:
		if res := a.resolveIdent(e, node); res != nil {
			add("", res)
		}
		scope := a.carrierScope(e.Name, node)
		for _, c := range a.visibleCarrierEntries(e.Name, scope) {
			add(c.field, a.bindingAt(c.pos))
		}
	case *ast.IndexExpr:
		if root, ok := e.X.(*ast.Ident); ok {
			scope := a.carrierScope(root.Name, node)
			for _, c := range a.visibleCarrierEntries(root.Name, scope) {
				add(c.field, a.bindingAt(c.pos))
			}
		}
	case *ast.SelectorExpr:
		if e.Sel.Name == "Name" {
			if id, ok := e.X.(*ast.Ident); ok {
				add("", a.resolveIdent(id, node))
			}
		}
		if root, field, ok := tempGuardCarrierSelector(e); ok {
			scope := a.carrierScope(root, node)
			for _, c := range a.visibleCarrierEntries(root, scope) {
				if c.field == field || c.field == "" {
					add(c.field, a.bindingAt(c.pos))
				}
			}
		}
	case *ast.CallExpr:
		if id := tempGuardNameCallReceiver(e); id != nil {
			add("", a.resolveIdent(id, node))
		}
		// Shallow-copy helpers return a new slice/map sharing the same
		// element values, so carrier fields propagate to the result. Only
		// slices.Concat forwards every argument; the rest take Args[0].
		for _, arg := range a.ctx.shallowCopyArgs(e) {
			for field, positions := range a.carrierFields(arg, node) {
				for _, pos := range positions {
					add(field, a.bindingAt(pos))
				}
			}
		}
	default:
		for _, res := range a.expressionResources(expr, node) {
			add("", res)
		}
	}
	return out
}

// identIsSelectorReceiver reports whether id is the X of a selector such as
// cur.path or f.Name(); the selector node handles field-specific resolution,
// so the bare identifier must not be expanded as a whole-value read.
func (a *tempGuardLeakAnalysis) identIsSelectorReceiver(id *ast.Ident) bool {
	sel, ok := a.ctx.parent[id].(*ast.SelectorExpr)
	return ok && sel.X == id
}

// expressionResources collects every resource referenced directly or stored
// in a local carrier anywhere within expr (including constructor calls and
// composite literals).
func (a *tempGuardLeakAnalysis) expressionResources(expr ast.Expr, node ast.Node) []*tempGuardResource {
	var out []*tempGuardResource
	seen := map[token.Pos]bool{}
	add := func(res *tempGuardResource) {
		if res != nil && !seen[res.pos] {
			seen[res.pos] = true
			out = append(out, res)
		}
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.Ident:
			if a.identIsSelectorReceiver(e) {
				return true
			}
			add(a.resolveIdent(e, node))
			for _, res := range a.carrierResources(e, node) {
				add(res)
			}
		case *ast.SelectorExpr:
			if e.Sel.Name == "Name" {
				if id, ok := e.X.(*ast.Ident); ok {
					add(a.resolveIdent(id, node))
				}
			}
			for _, res := range a.carrierResources(e, node) {
				add(res)
			}
		case *ast.CallExpr:
			if id := tempGuardNameCallReceiver(e); id != nil {
				add(a.resolveIdent(id, node))
			}
		}
		return true
	})
	return out
}

// tempGuardCarrierRef identifies a carrier root and optional field read.
type tempGuardCarrierRef struct {
	root  string
	field string
	whole bool
	pos   token.Pos
}

// tempGuardCarrierSelector returns the root name and field for a selector such
// as cur.path or chunks[i].path.
func tempGuardCarrierSelector(e *ast.SelectorExpr) (root string, field string, ok bool) {
	switch x := e.X.(type) {
	case *ast.Ident:
		return x.Name, e.Sel.Name, true
	case *ast.IndexExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			return id.Name, e.Sel.Name, true
		}
	}
	return "", "", false
}

// carrierRefs lists carrier roots referenced by an expression. An identifier
// or index expression reads the whole value; a selector reads one field.
func carrierRefs(expr ast.Expr) []tempGuardCarrierRef {
	var refs []tempGuardCarrierRef
	switch e := expr.(type) {
	case *ast.Ident:
		refs = append(refs, tempGuardCarrierRef{root: e.Name, whole: true, pos: e.Pos()})
	case *ast.IndexExpr:
		if id, ok := e.X.(*ast.Ident); ok {
			refs = append(refs, tempGuardCarrierRef{root: id.Name, whole: true, pos: id.Pos()})
		}
	case *ast.SelectorExpr:
		if root, field, ok := tempGuardCarrierSelector(e); ok {
			pos := e.Pos()
			if x, ok := e.X.(*ast.Ident); ok {
				pos = x.Pos()
			} else if idx, ok := e.X.(*ast.IndexExpr); ok {
				if id, ok := idx.X.(*ast.Ident); ok {
					pos = id.Pos()
				}
			}
			refs = append(refs, tempGuardCarrierRef{root: root, field: field, pos: pos})
		}
	}
	return refs
}

// isNonLocalSlice reports whether an append target is owned outside the
// analyzed function: a parameter/result/receiver (declared on the FuncDecl or
// FuncLit scope) or a package-level variable (no function-scope declaration).
// Body-local declarations live in a block/statement scope and are local.
func (a *tempGuardLeakAnalysis) isNonLocalSlice(id *ast.Ident) bool {
	scope := a.ctx.declarationScope(id.Name, id, id.Pos())
	if scope == nil {
		return true
	}
	switch scope.(type) {
	case *ast.FuncDecl, *ast.FuncLit:
		return true
	default:
		return false
	}
}

// carrierResources returns resources stored in the carrier referenced by expr.
// A field read matches only that field and whole-value ("") entries; a whole
// read (identifier/index) matches every field. Shallow-copy calls are
// unwrapped recursively so slices.Clip(slices.Clone(chunks)) resolves the
// original carrier.
func (a *tempGuardLeakAnalysis) carrierResources(expr ast.Expr, node ast.Node) []*tempGuardResource {
	var out []*tempGuardResource
	seen := map[token.Pos]bool{}
	var collect func(ast.Expr)
	collect = func(expr ast.Expr) {
		if call, ok := expr.(*ast.CallExpr); ok {
			if args := a.ctx.shallowCopyArgs(call); len(args) > 0 {
				for _, arg := range args {
					collect(arg)
				}
				return
			}
		}
		for _, ref := range carrierRefs(expr) {
			scope := a.ctx.declarationScope(ref.root, node, ref.pos)
			for _, c := range a.visibleCarrierEntries(ref.root, scope) {
				if !ref.whole && c.field != "" && c.field != ref.field {
					continue
				}
				if res := a.bindingAt(c.pos); res != nil && !seen[c.pos] {
					seen[c.pos] = true
					out = append(out, res)
				}
			}
		}
	}
	collect(expr)
	return out
}

// references resolves a direct handle/path reference plus any resources held
// in a carrier root referenced by expr.
func (a *tempGuardLeakAnalysis) references(expr ast.Expr, node ast.Node) []*tempGuardResource {
	var out []*tempGuardResource
	seen := map[token.Pos]bool{}
	add := func(res *tempGuardResource) {
		if res != nil && !seen[res.pos] {
			seen[res.pos] = true
			out = append(out, res)
		}
	}
	add(a.resolveExpr(expr, node))
	for _, res := range a.carrierResources(expr, node) {
		add(res)
	}
	return out
}

// cleanupResources resolves a Remove/RemoveAll/Rename path argument, which may
// be a direct name or a field/index carrier such as cur.path.
func (a *tempGuardLeakAnalysis) cleanupResources(expr ast.Expr, node ast.Node) []*tempGuardResource {
	return a.references(expr, node)
}

// returnResources collects resources directly returned or nested inside a
// returned composite/pointer/index expression, including resources carried
// by a local struct/slice (e.g. `s := &S{f: f}; return s`), the result of
// tmp.Name(), and values inside an unshadowed append. Other calls (fmt.Errorf
// and user functions) are not descended into here; call-argument provenance
// handles those separately.
func (a *tempGuardLeakAnalysis) returnResources(expr ast.Expr, node ast.Node) []*tempGuardResource {
	var out []*tempGuardResource
	seen := map[token.Pos]bool{}
	add := func(res *tempGuardResource) {
		if res != nil && !seen[res.pos] {
			seen[res.pos] = true
			out = append(out, res)
		}
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.CallExpr:
			// tmp.Name() exposes the path/handle to the caller.
			if id := tempGuardNameCallReceiver(e); id != nil {
				add(a.resolveIdent(id, node))
			}
			// Builtin append returns a slice containing its arguments.
			if fn, ok := e.Fun.(*ast.Ident); ok && fn.Name == "append" &&
				!a.ctx.shadowsNode(fn.Name, fn, fn.Pos()) {
				for _, arg := range e.Args {
					for _, res := range a.expressionResources(arg, node) {
						add(res)
					}
				}
			}
			// Slices/maps shallow-copy helpers return the same elements;
			// carrierResources unwraps nested copies such as Clip(Clone(x)).
			for _, res := range a.carrierResources(e, node) {
				add(res)
			}
			return false
		case *ast.Ident:
			if a.identIsSelectorReceiver(e) {
				return true
			}
			add(a.resolveIdent(e, node))
			for _, res := range a.carrierResources(e, node) {
				add(res)
			}
		case *ast.SelectorExpr:
			if e.Sel.Name == "Name" {
				if id, ok := e.X.(*ast.Ident); ok {
					add(a.resolveIdent(id, node))
				}
			}
			for _, res := range a.carrierResources(e, node) {
				add(res)
			}
		}
		return true
	})
	return out
}

// deepResources finds every resource reference anywhere inside an expression,
// including constructor call arguments, composite literals and carrier roots
// (used when the whole value is stored into a field/index/global).
func (a *tempGuardLeakAnalysis) deepResources(expr ast.Expr, node ast.Node) []*tempGuardResource {
	var out []*tempGuardResource
	seen := map[token.Pos]bool{}
	add := func(res *tempGuardResource) {
		if res != nil && !seen[res.pos] {
			seen[res.pos] = true
			out = append(out, res)
		}
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.Ident:
			if a.identIsSelectorReceiver(e) {
				return true
			}
			add(a.resolveIdent(e, node))
			for _, res := range a.carrierResources(e, node) {
				add(res)
			}
		case *ast.SelectorExpr:
			if e.Sel.Name == "Name" {
				if id, ok := e.X.(*ast.Ident); ok {
					add(a.resolveIdent(id, node))
				}
			}
			for _, res := range a.carrierResources(e, node) {
				add(res)
			}
		}
		return true
	})
	return out
}

// ScanTempGuardFile parses a single Go source buffer and returns every
// temporary-file security finding.
func ScanTempGuardFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	info := tempGuardParseImports(file)
	if len(info.osAliases) == 0 && !info.dotOS {
		return nil, nil
	}
	consts := tempGuardNewConstEval(tempGuardFileConstEntries(file, info))
	ctx := tempGuardBuildCtx(file, info, consts)
	return tempGuardScanParsedFile(fset, relPath, file, ctx), nil
}

func tempGuardScanParsedFile(fset *token.FileSet, relPath string, file *ast.File, ctx *tempGuardFileCtx) []Finding {
	var findings []Finding

	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, val := range vs.Values {
				findings = append(findings, tempGuardScanSinkCalls(fset, relPath, val, ctx)...)
			}
		}
	}

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		findings = append(findings, tempGuardScanSinkCalls(fset, relPath, fn.Body, ctx)...)
		findings = append(findings, tempGuardAnalyzeLeak(fset, relPath, fn, ctx)...)
	}

	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		if findings[i].Kind != findings[j].Kind {
			return findings[i].Kind < findings[j].Kind
		}
		return findings[i].Detail < findings[j].Detail
	})
	return findings
}

// tempGuardScanSinkCalls walks node and reports predictable-temp-path sinks.
func tempGuardScanSinkCalls(fset *token.FileSet, relPath string, node ast.Node, ctx *tempGuardFileCtx) []Finding {
	var findings []Finding
	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name, isOS := ctx.osCall(call)
		if !isOS {
			return true
		}
		sink, ok := tempGuardSinks[name]
		if !ok || sink.pathIdx >= len(call.Args) {
			return true
		}
		pathArg := call.Args[sink.pathIdx]
		if !ctx.pathTainted(pathArg, call, 0) {
			return true
		}
		if name == "OpenFile" && sink.flagsIdx < len(call.Args) {
			risk, known := ctx.flagsRisk(call.Args[sink.flagsIdx], call, 0)
			if known && !risk {
				// Fully resolved pure O_RDONLY: no create/write on the path.
				return true
			}
			// Unknown or write/create flags are reported conservatively.
		}
		findings = append(findings, Finding{
			File: relPath,
			Line: fset.Position(call.Pos()).Line,
			Kind: KindPredictableTempPath,
			Detail: fmt.Sprintf("%s(%s) writes/creates at a predictable shared temporary path; use os.MkdirTemp/os.CreateTemp or a private extension data directory",
				name, tempGuardExprSource(pathArg)),
		})
		return true
	})
	return findings
}

func tempGuardExprSource(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.BasicLit:
		return e.Value
	case *ast.Ident:
		return e.Name
	case *ast.CallExpr:
		if name := tempGuardCallName(e); name != "" {
			return name + "(...)"
		}
		return "path expression"
	case *ast.BinaryExpr:
		return "path concatenation"
	}
	return "path expression"
}

func tempGuardCallName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		if id, ok := f.X.(*ast.Ident); ok {
			return id.Name + "." + f.Sel.Name
		}
		return f.Sel.Name
	case *ast.Ident:
		return f.Name
	}
	return ""
}

// ScanTempGuardExtensionsDir walks repoRoot/extensions and returns findings
// for all non-test Go files. Package-level constants in the same directory
// and package are shared for path/flag resolution.
func ScanTempGuardExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")

	type parsed struct {
		rel  string
		dir  string
		pkg  string
		file *ast.File
		fset *token.FileSet
	}
	var files []parsed
	checked := 0

	err := filepath.WalkDir(extRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, rel, src, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}
		checked++
		files = append(files, parsed{
			rel:  rel,
			dir:  filepath.ToSlash(filepath.Dir(rel)),
			pkg:  file.Name.Name,
			file: file,
			fset: fset,
		})
		return nil
	})
	if err != nil {
		return nil, checked, err
	}

	type pkgKey struct{ dir, pkg string }
	constEntries := map[pkgKey]map[string]tempGuardConstEntry{}
	for _, pf := range files {
		key := pkgKey{pf.dir, pf.pkg}
		if constEntries[key] == nil {
			constEntries[key] = map[string]tempGuardConstEntry{}
		}
		info := tempGuardParseImports(pf.file)
		for name, expr := range tempGuardFileConstExprs(pf.file) {
			if _, exists := constEntries[key][name]; !exists {
				constEntries[key][name] = tempGuardConstEntry{expr: expr, info: info}
			}
		}
	}

	var findings []Finding
	for _, pf := range files {
		key := pkgKey{pf.dir, pf.pkg}
		consts := tempGuardNewConstEval(constEntries[key])
		info := tempGuardParseImports(pf.file)
		if len(info.osAliases) == 0 && !info.dotOS {
			continue
		}
		ctx := tempGuardBuildCtx(pf.file, info, consts)
		findings = append(findings, tempGuardScanParsedFile(pf.fset, pf.rel, pf.file, ctx)...)
	}

	sort.Slice(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		if findings[i].Kind != findings[j].Kind {
			return findings[i].Kind < findings[j].Kind
		}
		return findings[i].Detail < findings[j].Detail
	})
	return findings, checked, nil
}

// tempGuardEvaluateBaseline compares findings against the shrink-only
// baseline. Over-baseline files block; files that improved below baseline
// also block until the baseline is tightened.
func tempGuardEvaluateBaseline(findings []Finding, baseline map[string]int) []string {
	actual := CountByFile(findings)
	byFile := map[string][]Finding{}
	for _, f := range findings {
		byFile[f.File] = append(byFile[f.File], f)
	}

	seen := map[string]bool{}
	var files []string
	for f := range actual {
		seen[f] = true
		files = append(files, f)
	}
	for f := range baseline {
		if !seen[f] {
			files = append(files, f)
		}
	}
	sort.Strings(files)

	var problems []string
	for _, file := range files {
		got := actual[file]
		limit := baseline[file]
		switch {
		case got > limit:
			var details []string
			for _, f := range byFile[file] {
				details = append(details, f.String())
			}
			problems = append(problems, fmt.Sprintf(
				"%s: found %d insecure temporary-file finding(s), baseline allows %d (%s); prefer CreateTemp/MkdirTemp or a private data directory and always clean up temp resources",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_TEMPGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, TempGuardBaselineFilename,
			))
		}
	}
	return problems
}
