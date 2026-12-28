package archguard

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"pgregory.net/rapid"
)

// One canonical declaration per capability. A schema supersedes its Go
// mirrors. Keep the dispatch-only RPCs visible even without a schema.
type publicContracts struct {
	decl    map[string]string
	clients map[string][]string // direct SDK methods for each RPC
	consts  map[string]string   // exported string constants in sdk/go/ext, by ext.Name
}

func newPublicContracts() publicContracts {
	return publicContracts{decl: map[string]string{}, clients: map[string][]string{}, consts: map[string]string{}}
}

func (c publicContracts) schema(file string, data []byte) error {
	var doc struct {
		Methods map[string]struct{ From string } `json:"x-methods"`
		Defs    map[string]struct {
			Properties map[string]json.RawMessage
			Enum       []string
		} `json:"$defs"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	for method, spec := range doc.Methods {
		c.decl["rpc:"+spec.From+"."+method] = file
	}
	for name, def := range doc.Defs {
		switch {
		case name == "Contributes", strings.HasSuffix(name, "Permissions"),
			path.Base(file) == "manifest.schema.json" && strings.HasSuffix(name, "Permission"),
			strings.HasSuffix(name, "Capability"), strings.HasSuffix(name, "Capabilities"):
			for field := range def.Properties {
				c.decl[name+"."+field] = file
			}
			for _, value := range def.Enum {
				c.decl[name+"."+value] = file
			}
		}
	}
	return nil
}

// Read the Go side too, so a new permission or point cannot bypass the
// check by shipping only in the host or generated wire types.
func (c publicContracts) fields(file string, typ *ast.TypeSpec) {
	body, ok := typ.Type.(*ast.StructType)
	name := typ.Name.Name
	if !ok || (name != "Program" && name != "Contributes" && !strings.HasSuffix(name, "Permissions")) {
		return
	}
	for _, field := range body.Fields.List {
		if name == "Program" {
			for _, id := range field.Names {
				if id.IsExported() {
					c.decl["sdk:ext.Program."+id.Name] = file
				}
			}
		} else if field.Tag != nil {
			tag, _ := strconv.Unquote(field.Tag.Value)
			key, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
			if key != "" && key != "-" {
				c.decl[name+"."+key] = file
			}
		}
	}
}

// Host-facing receivers, calls that take a Hub, and exported service interfaces
// count. Ordinary functions and data helpers in wire and history do not.
func (c publicContracts) sdk(file string, f *ast.File) {
	prefix := "sdk:" + f.Name.Name + "."
	for node := range ast.Preorder(f) {
		switch n := node.(type) {
		case *ast.FuncDecl:
			if !n.Name.IsExported() {
				continue
			}
			name := n.Name.Name
			if n.Recv != nil {
				recv := receiverType(n.Recv.List[0].Type)
				if !ast.IsExported(recv) {
					continue
				}
				name = recv + "." + name
				if recv == "Hub" || recv == "Secrets" || recv == "Init" || strings.HasSuffix(recv, "Client") ||
					strings.HasSuffix(recv, "Host") || strings.HasSuffix(recv, "Service") {
					c.decl[prefix+name] = file
				}
				// A Program builder that returns Program (WithScopedMemory, …) is a
				// public extension contract even though Program itself is the receiver.
				// Initialization returns another type and is excluded by the return type.
				if recv == "Program" && returnsProgram(n.Type.Results) {
					c.decl[prefix+name] = file
				}
			}
			for _, p := range n.Type.Params.List {
				typ := receiverType(p.Type)
				if typ == "Hub" || typ == "HubHTTPClient" || typ == "ext.Hub" || typ == "context.Context" && n.Recv != nil {
					c.decl[prefix+name] = file
				}
			}
			// A program using a typed Hub method need not also call the raw RPC.
			if f.Name.Name == "ext" && c.decl[prefix+name] == file && n.Body != nil {
				for node := range ast.Preorder(n.Body) {
					if call, ok := node.(*ast.CallExpr); ok {
						if rpc := calledRPC(call); rpc != "" {
							c.clients[rpc] = append(c.clients[rpc], n.Name.Name)
						}
					}
				}
			}
		case *ast.ValueSpec:
			// Hub methods declared only as Go string constants (memory.retain, …)
			// must be visible even without an x-methods schema entry.
			if f.Name.Name != "ext" {
				break
			}
			for i, id := range n.Names {
				if !id.IsExported() || i >= len(n.Values) {
					continue
				}
				lit, ok := n.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil || value == "" {
					continue
				}
				c.consts[id.Name] = value
				if strings.HasSuffix(id.Name, "Method") && strings.Contains(value, ".") {
					// Host RPCs are dotted namespace.method names; non-dotted Method-suffixed
					// values (RedirectWriteMethod) are enums, not call contracts.
					if _, exists := c.decl["rpc:hub."+value]; !exists {
						c.decl["rpc:hub."+value] = file
					}
				}
			}
		case *ast.TypeSpec:
			c.fields(file, n)
			if body, ok := n.Type.(*ast.InterfaceType); ok && n.Name.IsExported() && n.Name.Name != "Coded" {
				for _, field := range body.Methods.List {
					c.decl[prefix+n.Name.Name+"."+interfaceMember(field)] = file
				}
			}
		}
	}
}

// returnsProgram reports whether a function result list contains Program,
// including a pointer or package-qualified form.
func returnsProgram(results *ast.FieldList) bool {
	if results == nil {
		return false
	}
	for _, field := range results.List {
		switch typ := field.Type.(type) {
		case *ast.Ident:
			if typ.Name == "Program" {
				return true
			}
		case *ast.StarExpr:
			if id, ok := typ.X.(*ast.Ident); ok && id.Name == "Program" {
				return true
			}
		case *ast.SelectorExpr:
			if typ.Sel.Name == "Program" {
				return true
			}
		}
	}
	return false
}

func calledRPC(call *ast.CallExpr) string {
	pos := 1 // hub.Call(ctx, method, ...)
	if receiverType(call.Fun) == "callHub" {
		pos = 2 // callHub[T](ctx, hub, method, ...)
	} else if !strings.HasSuffix(callName(call), ".Call") {
		return ""
	}
	if len(call.Args) > pos {
		if lit, ok := call.Args[pos].(*ast.BasicLit); ok {
			method, _ := strconv.Unquote(lit.Value)
			return method
		}
	}
	return ""
}

// The program's Handle callback also serves methods absent from x-methods.
// Read the method switch and direct comparisons, including imported constants.
func hubRPCs(f *ast.File) []ast.Expr {
	var methods []ast.Expr
	for node := range ast.Preorder(f) {
		a, ok := node.(*ast.AssignStmt)
		if !ok || len(a.Lhs) != 1 || !strings.HasSuffix(exprName(a.Lhs[0]), ".Handle") {
			continue
		}
		for n := range ast.Preorder(a.Rhs[0]) {
			switch x := n.(type) {
			case *ast.SwitchStmt:
				if exprName(x.Tag) == "method" {
					for _, clause := range x.Body.List {
						methods = append(methods, clause.(*ast.CaseClause).List...)
					}
				}
			case *ast.BinaryExpr:
				if x.Op == token.EQL && exprName(x.X) == "method" {
					methods = append(methods, x.Y)
				} else if x.Op == token.EQL && exprName(x.Y) == "method" {
					methods = append(methods, x.X)
				}
			}
		}
	}
	return methods
}

func (c publicContracts) host(t *testing.T, tree *sourceTree, dir string) {
	t.Helper()
	pkg, err := tree.pkg(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range pkg.files {
		file := "server/" + serverPath(tree.fset.Position(f.Pos()).Filename)
		value := func(e ast.Expr) string {
			s, ok := tree.value(pkg, f, e)
			if !ok {
				t.Fatalf("%s: expected a literal or named string constant for %s", pos(tree.fset, e), exprName(e))
			}
			return s
		}
		if dir == "internal/extmgr" {
			for _, method := range hubRPCs(f) {
				c.decl["rpc:program."+value(method)] = file
			}
			continue
		}
		for _, entry := range literalEntries("Points")(f) {
			c.decl["Contributes."+value(entry.node.(ast.Expr))] = file
		}
		for n := range ast.Preorder(f) {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range x.Lhs {
					if index, ok := lhs.(*ast.IndexExpr); ok && exprName(index.X) == "Points" {
						c.decl["Contributes."+value(index.Index)] = file
					}
				}
			case *ast.ValueSpec:
				// HubScopes includes extwire aliases and prefixed activity scopes.
				for i, id := range x.Names {
					if strings.HasPrefix(id.Name, "Scope") && i < len(x.Values) {
						if s, ok := tree.value(pkg, f, x.Values[i]); ok {
							pkg.consts[id.Name] = s
							if strings.HasSuffix(id.Name, "Prefix") {
								c.decl["scope:"+s] = file
							}
						}
					}
				}
			case *ast.TypeSpec:
				c.fields(file, x)
			}
		}
		for _, entry := range literalEntries("HubScopes")(f) {
			c.decl["scope:"+value(entry.node.(ast.Expr))] = file
		}
	}
}

func scanPublicContracts(t *testing.T, root fs.FS) publicContracts {
	t.Helper()
	tree := newSourceTree(nil)
	c := newPublicContracts()
	for _, file := range scanGoFiles(t, filepath.Join(serverDir, "../sdk/go")) {
		if file.test || under(file.pkg, "exttest") {
			continue
		}
		rel := path.Join("sdk/go", file.pkg, file.name)
		f, err := tree.parse("../" + rel)
		if err != nil {
			t.Fatal(err)
		}
		c.sdk(rel, f)
	}
	c.host(t, tree, "internal/extension")
	c.host(t, tree, "internal/extmgr")
	files, err := fs.Glob(root, "schema/extension/*.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := fs.ReadFile(root, file)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.schema(file, data); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
	}
	return c
}

type consumerManifest struct {
	ID          string
	Permissions map[string]any
	Node        struct{ Permissions map[string]any }
	Contributes map[string][]map[string]any
}

func (m consumerManifest) declares(id string) bool {
	kind, key, _ := strings.Cut(id, ".")
	if scope, ok := strings.CutPrefix(id, "scope:"); ok {
		grants, _ := m.Permissions["hub"].([]any)
		return slices.Contains(grants, any(scope))
	}
	switch kind {
	case "Contributes":
		return len(m.Contributes[key]) > 0 && len(m.Contributes[key][0]) > 0
	case "Permissions", "NodePermissions", "StoragePermission", "SecretsPermission", "BrowserPermission":
		perms := m.Permissions
		if kind == "NodePermissions" {
			perms = m.Node.Permissions
		} else if kind != "Permissions" {
			group := strings.ToLower(strings.TrimSuffix(kind, "Permission"))
			perms, _ = perms[group].(map[string]any)
		}
		v := perms[key]
		return v != nil && v != false
	}
	point := map[string]string{
		"ConnectorCapability": "connectors", "MessagingCapability": "messaging", "RepositoryCapability": "repository_providers",
		"ChannelCapabilities": "channel", "CodeIntelCapability": "code_intelligence",
	}[kind]
	for _, item := range m.Contributes[point] {
		switch caps := item["capabilities"].(type) {
		case []any:
			if slices.Contains(caps, any(key)) {
				return true
			}
		case map[string]any:
			if v := caps[key]; v != nil && v != false {
				return true
			}
		}
	}
	return false
}

// A domain is the owner in its manifest, never a label supplied by the author.
// The same ID under the top-level package, the bundled extensions and modules
// is still one consumer.
func (c publicContracts) consumerDomain(root fs.FS, file, id string) string {
	if !fs.ValidPath(file) {
		return ""
	}
	dir, manifest := "server/extensions/", "manifest.json"
	switch {
	case strings.HasPrefix(file, "extensions/"):
		dir, manifest = "extensions/", "persona-extension.json"
	case strings.HasPrefix(file, "server/internal/modules/"):
		dir, manifest = "server/internal/modules/", "module.json"
	}
	rest, ok := strings.CutPrefix(file, dir)
	owner, _, _ := strings.Cut(rest, "/")
	if !ok || owner == "" {
		return ""
	}
	for _, part := range strings.Split(strings.ToLower(rest), "/") {
		if strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") || strings.HasPrefix(part, "example") || strings.HasSuffix(part, "_example.go") ||
			slices.Contains([]string{"test", "tests", "testdata", "vendor", "fixtures", "samples", owner + "test"}, part) {
			return ""
		}
	}
	name := dir + owner + "/" + manifest
	data, err := fs.ReadFile(root, name)
	var m consumerManifest
	if err != nil || json.Unmarshal(data, &m) != nil || m.ID != owner {
		return ""
	}
	if file == name && m.declares(id) {
		return owner
	}
	if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
		return ""
	}
	src, err := fs.ReadFile(root, file)
	if err != nil {
		return ""
	}
	f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
	if err != nil || !c.productionCall(f, id) {
		return ""
	}
	return owner
}

// A single direct delegation cannot establish an independent production use.
func forwardsOnly(body *ast.BlockStmt) bool {
	if len(body.List) != 1 {
		return false
	}
	var expr ast.Expr
	switch stmt := body.List[0].(type) {
	case *ast.ReturnStmt:
		if len(stmt.Results) == 1 {
			expr = stmt.Results[0]
		}
	case *ast.ExprStmt:
		expr = stmt.X
	}
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	for _, arg := range call.Args {
		switch arg.(type) {
		case *ast.Ident, *ast.BasicLit:
		default:
			return false
		}
	}
	return true
}

// handlerMapValue reports whether a map value type is ext.Handler (possibly
// package-qualified) or a bare func type matching its signature. A map of
// ext.Methods is handled separately by the literal-registration case.
func handlerMapValue(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name == "Handler"
	case *ast.FuncType:
		return true
	}
	return false
}

// namespaceKeyValue resolves a Namespaces map key to its runtime namespace:
// a string literal or an ext.XxxNamespace constant scanned from the SDK.
func (c publicContracts) namespaceKeyValue(key ast.Expr) (string, bool) {
	switch k := key.(type) {
	case *ast.BasicLit:
		if k.Kind == token.STRING {
			value, err := strconv.Unquote(k.Value)
			if err == nil {
				return value, true
			}
		}
	case *ast.SelectorExpr:
		if value, ok := c.consts[k.Sel.Name]; ok {
			return value, true
		}
	}
	return "", false
}

// handlerDispatchesMethod reports whether the handler registered for a
// namespace names the method in its body. The handler may be a method value
// (v.handleDeploy), a package-level function or an inline closure. Only the
// handler's method parameter is inspected, so a comparison with another
// string constant does not count.
func (c publicContracts) handlerDispatchesMethod(f *ast.File, handlerExpr ast.Expr, method string) bool {
	for _, h := range handlerBodies(f, handlerExpr) {
		if h.body == nil || forwardsOnly(h.body) {
			continue
		}
		param := h.param
		if param == "" {
			param = "method"
		}
		if bodyDispatchesMethod(h.body, param, method) {
			return true
		}
	}
	return false
}

type handlerBody struct {
	body  *ast.BlockStmt
	param string
}

// handlerBodies resolves a registered handler expression to its declaration
// bodies. Without type information (extensions are separate Go modules, so
// go/types cannot resolve them here), a method value is matched by method
// name, preferring the receiver variable name written at the call site. When
// several types declare the name and the receiver cannot be tied to one, all
// of them are checked; registration is still required to name the method.
func handlerBodies(f *ast.File, expr ast.Expr) []handlerBody {
	switch h := expr.(type) {
	case *ast.FuncLit:
		return []handlerBody{{body: h.Body, param: funcParamName(h.Type)}}
	case *ast.SelectorExpr:
		var sameName, receiverMatch []handlerBody
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name.Name != h.Sel.Name || fn.Body == nil {
				continue
			}
			entry := handlerBody{body: fn.Body, param: funcParamName(fn.Type)}
			sameName = append(sameName, entry)
			if recv, ok := h.X.(*ast.Ident); ok && fn.Recv.List[0].Names != nil &&
				fn.Recv.List[0].Names[0].Name == recv.Name {
				receiverMatch = append(receiverMatch, entry)
			}
		}
		if len(receiverMatch) > 0 {
			return receiverMatch
		}
		return sameName
	case *ast.Ident:
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Recv == nil && fn.Name.Name == h.Name && fn.Body != nil {
				return []handlerBody{{body: fn.Body, param: funcParamName(fn.Type)}}
			}
		}
	}
	return nil
}

func bodyDispatchesMethod(body *ast.BlockStmt, param, method string) bool {
	for n := range ast.Preorder(body) {
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if x.Op != token.EQL && x.Op != token.NEQ {
				continue
			}
			if exprName(x.X) == param && stringLiteralValue(x.Y) == method ||
				exprName(x.Y) == param && stringLiteralValue(x.X) == method {
				return true
			}
		case *ast.SwitchStmt:
			if exprName(x.Tag) != param {
				continue
			}
			for _, clause := range x.Body.List {
				cc, ok := clause.(*ast.CaseClause)
				if !ok {
					continue
				}
				for _, item := range cc.List {
					if stringLiteralValue(item) == method {
						return true
					}
				}
			}
		}
	}
	return false
}

// funcParamName returns the name of the handler's second parameter, the method
// name argument. Unnamed parameters and missing signatures fall back to
// "method" by the caller.
func funcParamName(ft *ast.FuncType) string {
	if ft == nil || ft.Params == nil || len(ft.Params.List) < 2 {
		return ""
	}
	for _, name := range ft.Params.List[1].Names {
		return name.Name
	}
	return ""
}

func stringLiteralValue(expr ast.Expr) string {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	value, err := strconv.Unquote(lit.Value)
	if err != nil {
		return ""
	}
	return value
}

// Check actual calls or handler registrations, never comments or declarations.
// Whether the two uses really share semantics remains a review decision.
func (c publicContracts) productionCall(f *ast.File, id string) bool {
	target, sdk := strings.CutPrefix(id, "sdk:")
	pkg, _, _ := strings.Cut(target, ".")
	method := target[strings.LastIndex(target, ".")+1:]
	rpc, program := strings.CutPrefix(id, "rpc:program.")
	callback, hub := strings.CutPrefix(id, "rpc:hub.")
	if program || hub {
		pkg = "ext"
	}
	if pkg == "HubCapability" || pkg == "UIStreamCapability" {
		pkg = "wire"
	}
	imported := slices.ContainsFunc(f.Imports, func(i *ast.ImportSpec) bool {
		p, _ := strconv.Unquote(i.Path.Value)
		return p == repoPath+"sdk/go/"+pkg
	})
	if !imported {
		return false
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || forwardsOnly(fn.Body) {
			continue
		}
		for n := range ast.Preorder(fn.Body) {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				if pkg == "wire" && !sdk {
					if strings.HasPrefix(id, "HubCapability.") && strings.EqualFold(x.Sel.Name, "HubCapability"+strings.ReplaceAll(method, "_", "")) {
						return true
					}
					if strings.HasPrefix(id, "UIStreamCapability.") && strings.EqualFold(x.Sel.Name, method) {
						return true
					}
				}
			case *ast.CallExpr:
				sel, ok := x.Fun.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				if sdk && sel.Sel.Name == method {
					return true
				}
				if program && (calledRPC(x) == rpc || slices.Contains(c.clients[rpc], sel.Sel.Name)) {
					return true
				}
			case *ast.CompositeLit:
				typ := exprName(x.Type)
				for _, elem := range x.Elts {
					kv, ok := elem.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if strings.HasSuffix(typ, ".Program") && id == "sdk:ext.Program."+exprName(kv.Key) {
						return true
					}
					if hub && strings.HasSuffix(typ, ".Methods") {
						_, key, _ := strings.Cut(callback, ".")
						if lit, ok := kv.Key.(*ast.BasicLit); ok && lit.Value == strconv.Quote(key) {
							return true
						}
						// Registering with ext.MemoryRetainMethod instead of a literal
						// must count too; resolve the constant from the scanned SDK.
						if sel, ok := kv.Key.(*ast.SelectorExpr); ok && c.consts[sel.Sel.Name] == callback {
							return true
						}
					}
				}
				// A namespace may map to a handler function that dispatches on the
				// method argument itself (ext.DeployNamespace: v.handleDeploy). The
				// namespace key must resolve to the RPC's namespace and the registered
				// handler body must name its method; registration alone is not use.
				if hub {
					if mt, ok := x.Type.(*ast.MapType); ok && handlerMapValue(mt.Value) {
						namespace, methodKey, _ := strings.Cut(callback, ".")
						for _, elem := range x.Elts {
							kv, ok := elem.(*ast.KeyValueExpr)
							if !ok {
								continue
							}
							key, ok := c.namespaceKeyValue(kv.Key)
							if !ok || key != namespace {
								continue
							}
							if c.handlerDispatchesMethod(f, kv.Value, methodKey) {
								return true
							}
						}
					}
				}
			}
		}
	}
	return false
}

func twoDomainProblems(root fs.FS, current publicContracts, legacy, registered, businesses, singleConsumers []string, replacementLists ...[]string) []string {
	var rows, problems []string
	for id, file := range current.decl {
		rows = append(rows, file+" "+id)
	}
	slices.Sort(rows)
	for _, stale := range missing(legacy, rows) {
		problems = append(problems, "stale public_contract.txt entry: "+stale)
	}
	newRows := missing(rows, legacy)
	var listed []string
	for _, line := range registered {
		fields := strings.Fields(line)
		if len(fields) != 4 {
			problems = append(problems, "expected declaration, capability and two consumers: "+line)
			continue
		}
		row := fields[0] + " " + fields[1]
		listed = append(listed, row)
		a, b := current.consumerDomain(root, fields[2], fields[1]), current.consumerDomain(root, fields[3], fields[1])
		if a == "" || b == "" || a == b {
			problems = append(problems, "expected production uses in two independent domains: "+line)
			continue
		}
		// Copying the same adapter into two packages is still one use.
		left, _ := fs.ReadFile(root, fields[2])
		right, _ := fs.ReadFile(root, fields[3])
		if bytes.Equal(left, right) {
			problems = append(problems, "duplicate evidence for two independent domains: "+line)
		}
	}
	// A domain-twin rename does not create a new capability: its exact public
	// predecessor must already be a frozen released contract. This is a closed,
	// reviewed mapping, not a wildcard or a way to register new behavior.
	var replaced []string
	seenReplacement := map[string]bool{}
	for _, replacements := range replacementLists {
		for _, line := range replacements {
			fields := strings.Fields(line)
			if len(fields) != 4 {
				problems = append(problems, "expected new declaration/capability and frozen predecessor: "+line)
				continue
			}
			row := fields[0] + " " + fields[1]
			oldRow := fields[2] + " " + fields[3]
			if seenReplacement[row] {
				problems = append(problems, "duplicate contract replacement: "+row)
			}
			seenReplacement[row] = true
			replaced = append(replaced, row)
			if !slices.Contains(legacy, oldRow) {
				problems = append(problems, "replacement predecessor is not frozen in public_contract.txt: "+oldRow)
			}
			if slices.Contains(listed, row) {
				problems = append(problems, "contract replacement also claims two-domain consumers: "+row)
			}
		}
	}
	// A contract with one production domain stays on the shrinking single-consumer
	// list until a second domain registers it in two_domain.txt.
	var single []string
	for _, row := range singleConsumers {
		if !slices.Contains(rows, row) {
			problems = append(problems, "stale single_consumer_contract.txt entry: "+row)
			continue
		}
		if slices.Contains(listed, row) || slices.Contains(replaced, row) {
			problems = append(problems, "single_consumer_contract.txt entry has two-domain registration: "+row)
			continue
		}
		single = append(single, row)
	}
	slices.Sort(single)
	for _, row := range missing(listed, newRows) {
		problems = append(problems, "stale or duplicate two_domain.txt entry: "+row)
	}
	for _, row := range replaced {
		if !slices.Contains(rows, row) {
			problems = append(problems, "stale contract replacement entry: "+row)
		}
	}
	accounted := append(slices.Clone(listed), replaced...)
	accounted = append(accounted, single...)
	for _, row := range missing(newRows, accounted) {
		problems = append(problems, "missing two_domain.txt or contract_replacements.txt entry: "+row)
	}
	for _, row := range newRows {
		_, id, _ := strings.Cut(row, " ")
		if businessName(businesses, id) {
			problems = append(problems, "business-specific public contract: "+row)
		}
	}
	return problems
}

func TestPublicContractTwoDomains(t *testing.T) {
	t.Parallel()
	root := os.DirFS(filepath.Join(serverDir, ".."))
	replacements := readList(t, "contract_replacements.txt")
	frozen := frozenContracts(t, "public_contract.txt", replacementSuccessorRows(replacements))
	singleConsumers := frozenContracts(t, "single_consumer_contract.txt")
	for _, problem := range twoDomainProblems(root, scanPublicContracts(t, root), frozen,
		readList(t, "two_domain.txt"), businessIDs(t), singleConsumers, replacements) {
		t.Error(guardDiagnostic(t.Name(), problem, "Keep single-domain behavior in its extension. Register shared capabilities in testdata/two_domain.txt or an exact frozen-predecessor rename in testdata/contract_replacements.txt and delete stale entries"))
	}
}

// replacementSuccessorRows are the only rows public_contract.txt may add to
// its frozen baseline: one half of an exact old/new domain-twin pair.
func replacementSuccessorRows(lines []string) []string {
	var rows []string
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 4 {
			rows = append(rows, fields[0]+" "+fields[1])
		}
	}
	return rows
}

func TestPublicContractHostDeclarations(t *testing.T) {
	tree := newSourceTree(map[string]string{
		"internal/extmgr/planted_windows.go": `package extmgr
const exampleCall = "shared.run"
func start() {
	server.Handle = func(method string) {
		switch method { case exampleCall: run() }
		if method == "shared.read" { read() }
	}
}`,
		"internal/extension/planted_windows.go": `package extension
var HubScopes = []string{"shared.access"}
func init() { Points["shared"] = Point{} }`,
	})
	c := newPublicContracts()
	c.host(t, tree, "internal/extmgr")
	c.host(t, tree, "internal/extension")
	for _, id := range []string{"rpc:program.shared.run", "rpc:program.shared.read", "scope:shared.access", "Contributes.shared"} {
		if !strings.HasSuffix(c.decl[id], "/planted_windows.go") {
			t.Errorf("missed host declaration %s", id)
		}
	}
}

func TestPublicContractPlanted(t *testing.T) {
	c := newPublicContracts()
	c.sdk("sdk/go/ext/extra_windows.go", parseGo(t, `package ext
func (*Hub) Read() { callHub[Result](ctx, hub, "shared.read", request) }
func (*HubHTTPClient) Open() {}
func Helper() {}
func (Value) Valid() bool { return true }`))
	c.sdk("sdk/go/wire/host.go", parseGo(t, "package wire; type Host interface { Fetch() }"))
	c.sdk("sdk/go/history/service.go", parseGo(t, "package history; type Service interface { Page() }"))
	if err := c.schema("schema/extension/extra.schema.json", []byte(`{
		"x-methods":{"shared.read":{"from":"program"}},
		"$defs":{"Permissions":{"properties":{"shared":{}}},
			"Contributes":{"properties":{"cards":{}}},"ConnectorCapability":{"enum":["share"]}}
	}`)); err != nil {
		t.Fatal(err)
	}
	want := []string{"sdk:ext.Hub.Read", "sdk:ext.HubHTTPClient.Open", "sdk:history.Service.Page", "sdk:wire.Host.Fetch",
		"rpc:program.shared.read", "Permissions.shared", "Contributes.cards", "ConnectorCapability.share"}
	if !slices.Contains(c.clients["shared.read"], "Read") {
		t.Fatal("missed the typed SDK call for shared.read")
	}
	problems := twoDomainProblems(nil, c, nil, nil, nil, nil)
	if len(problems) != len(want) {
		t.Fatalf("unregistered contracts: %v", problems)
	}
	for _, id := range want {
		if !slices.Contains(problems, "missing two_domain.txt or contract_replacements.txt entry: "+c.decl[id]+" "+id) {
			t.Errorf("missed %s in %v", id, problems)
		}
	}
}

func TestContractReplacementRequiresFrozenPredecessor(t *testing.T) {
	const (
		newFile = "sdk/go/ext/tasks.go"
		newID   = "sdk:ext.HubHTTPClient.GetTask"
		oldFile = "sdk/go/ext/hub_http.go"
		oldID   = "sdk:ext.HubHTTPClient.GetTodo"
	)
	oldRow := oldFile + " " + oldID
	replacement := []string{newFile + " " + newID + " " + oldFile + " " + oldID}
	current := publicContracts{decl: map[string]string{newID: newFile, oldID: oldFile}}

	if got := twoDomainProblems(nil, current, []string{oldRow}, nil, nil, nil, replacement); len(got) != 0 {
		t.Fatalf("frozen domain rename rejected: %q", got)
	}
	if got := twoDomainProblems(nil, current, []string{oldRow, newFile + " " + newID}, nil, nil, nil, replacement); len(got) != 0 {
		t.Fatalf("promoted domain rename rejected: %q", got)
	}
	if got := twoDomainProblems(nil, current, nil, nil, nil, nil, replacement); !slices.Contains(got,
		"replacement predecessor is not frozen in public_contract.txt: "+oldRow) {
		t.Fatalf("unfrozen predecessor accepted: %q", got)
	}

	retired := publicContracts{decl: map[string]string{oldID: oldFile}}
	if got := twoDomainProblems(nil, retired, []string{oldRow}, nil, nil, nil, replacement); len(got) != 1 || !strings.Contains(got[0], "stale contract replacement") {
		t.Fatalf("stale replacement not reported: %q", got)
	}
}

func TestTwoDomainEvidence(t *testing.T) {
	const (
		a      = "server/extensions/alpha/"
		b      = "server/extensions/beta/"
		header = `package work
import "github.com/nwverse/persona/sdk/go/ext"
`
		use  = header + `func run(h *ext.Hub) { value := h.Read(); save(value) }`
		file = "sdk/go/ext/read.go"
		id   = "sdk:ext.Hub.Read"
		row  = file + " " + id
	)
	root := fstest.MapFS{
		a + "manifest.json":                         {Data: []byte(`{"id":"alpha","contributes":{"cards":[{"id":"one"}]}}`)},
		b + "manifest.json":                         {Data: []byte(`{"id":"beta","contributes":{"cards":[{"id":"two"}]}}`)},
		a + "one/run.go":                            {Data: []byte(use)},
		a + "two/run.go":                            {Data: []byte(header + `func other(h *ext.Hub) { print(h.Read()) }`)},
		"server/internal/modules/alpha/module.json": {Data: []byte(`{"id":"alpha"}`)},
		"server/internal/modules/alpha/service.go":  {Data: []byte(use)},
		b + "run.go":                                {Data: []byte(header + `func run(h *ext.Hub) { print(h.Read()) }`)},
		b + "copy.go":                               {Data: []byte(use)},
		b + "run_test.go":                           {Data: []byte(use)},
		b + "examples/run.go":                       {Data: []byte(use)},
		b + "wrap.go":                               {Data: []byte(header + `func wrap(h *ext.Hub) int { return h.Read() }`)},
		b + "other.go":                              {Data: []byte(header + `func run(h *ext.Hub) { print("h.Read()") }`)},
	}
	current := newPublicContracts()
	current.decl[id] = file
	for _, other := range []string{
		a + "two/run.go", "server/internal/modules/alpha/service.go", b + "run_test.go", b + "examples/run.go",
		b + "copy.go", b + "wrap.go", b + "other.go", b + "missing.go", b + "../alpha/one/run.go",
	} {
		line := row + " " + a + "one/run.go " + other
		if got := twoDomainProblems(root, current, nil, []string{line}, nil, nil); len(got) != 1 || !strings.Contains(got[0], "independent domains") {
			t.Errorf("accepted invalid evidence %s: %q", other, got)
		}
	}
	valid := []string{row + " " + a + "one/run.go " + b + "run.go"}
	if got := twoDomainProblems(root, current, nil, valid, nil, nil); len(got) != 0 {
		t.Fatal(got)
	}
	if got := twoDomainProblems(root, current, nil, valid, []string{"read"}, nil); len(got) != 1 || !strings.Contains(got[0], "business-specific") {
		t.Fatalf("accepted a dedicated business name: %q", got)
	}
	if got := twoDomainProblems(root, current, []string{row}, nil, nil, nil); len(got) != 0 {
		t.Fatal(got)
	}
	for _, got := range [][]string{twoDomainProblems(root, publicContracts{}, []string{row}, nil, nil, nil), twoDomainProblems(root, publicContracts{}, nil, valid, nil, nil)} {
		if len(got) != 1 || !strings.Contains(got[0], "stale") {
			t.Fatalf("retired capability: %q", got)
		}
	}
	const schema = "schema/extension/manifest.schema.json"
	manifests := []string{schema + " Contributes.cards " + a + "manifest.json " + b + "manifest.json"}
	if got := twoDomainProblems(root, publicContracts{decl: map[string]string{"Contributes.cards": schema}}, nil, manifests, nil, nil); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestTopLevelTwoDomainEvidence(t *testing.T) {
	const (
		a      = "extensions/alpha/"
		b      = "extensions/beta/"
		header = `package work
import "github.com/nwverse/persona/sdk/go/ext"
`
		use    = header + `func run(h *ext.Hub) { value := h.Read(); save(value) }`
		other  = header + `func run(h *ext.Hub) { print(h.Read()) }`
		file   = "sdk/go/ext/read.go"
		id     = "sdk:ext.Hub.Read"
		row    = file + " " + id
		schema = "schema/extension/manifest.schema.json"
		declID = "Contributes.cards"
	)
	newRoot := func() fstest.MapFS {
		return fstest.MapFS{
			a + "persona-extension.json": {Data: []byte(`{"id":"alpha","contributes":{"cards":[{"id":"one"}]}}`)},
			b + "persona-extension.json": {Data: []byte(`{"id":"beta","contributes":{"cards":[{"id":"two"}]}}`)},
			a + "run.go":                 {Data: []byte(use)},
			b + "run.go":                 {Data: []byte(other)},
		}
	}
	write := func(root fstest.MapFS, name, source string) {
		root[name] = &fstest.MapFile{Data: []byte(source)}
	}
	current := newPublicContracts()
	current.decl[id] = file
	reject := func(t *testing.T, root fstest.MapFS, line string) {
		t.Helper()
		problems := twoDomainProblems(root, current, nil, []string{line}, nil, nil)
		if len(problems) != 1 || !strings.Contains(problems[0], "independent domains") {
			t.Fatalf("accepted invalid evidence %s: %q", line, problems)
		}
	}

	t.Run("real top-level calls pass without legacy paths", func(t *testing.T) {
		valid := []string{row + " " + a + "run.go " + b + "run.go"}
		if got := twoDomainProblems(newRoot(), current, nil, valid, nil, nil); len(got) != 0 {
			t.Fatal(got)
		}
	})

	t.Run("manifest declarations use persona-extension json", func(t *testing.T) {
		withDecl := newPublicContracts()
		withDecl.decl[declID] = schema
		line := schema + " " + declID + " " + a + "persona-extension.json " + b + "persona-extension.json"
		if got := twoDomainProblems(newRoot(), withDecl, nil, []string{line}, nil, nil); len(got) != 0 {
			t.Fatal(got)
		}
	})

	t.Run("missing real caller fails", func(t *testing.T) {
		root := newRoot()
		delete(root, a+"run.go")
		reject(t, root, row+" "+a+"run.go "+b+"run.go")
	})

	t.Run("file without a production call fails", func(t *testing.T) {
		root := newRoot()
		write(root, a+"run.go", header+`func run(h *ext.Hub) { print("h.Read()") }`)
		reject(t, root, row+" "+a+"run.go "+b+"run.go")
	})

	t.Run("forwarding shell fails", func(t *testing.T) {
		root := newRoot()
		write(root, a+"wrap.go", header+`func wrap(h *ext.Hub) int { return h.Read() }`)
		reject(t, root, row+" "+a+"wrap.go "+b+"run.go")
	})

	for _, tc := range []struct{ name, path, source string }{
		{"test", a + "run_test.go", use},
		{"example", a + "examples/run.go", use},
		{"testdata", a + "testdata/run.go", use},
	} {
		t.Run(tc.name+" caller fails", func(t *testing.T) {
			root := newRoot()
			write(root, tc.path, tc.source)
			reject(t, root, row+" "+tc.path+" "+b+"run.go")
		})
	}

	t.Run("manifest id must match directory", func(t *testing.T) {
		root := newRoot()
		write(root, a+"persona-extension.json", `{"id":"someone-else"}`)
		reject(t, root, row+" "+a+"run.go "+b+"run.go")
	})

	t.Run("invalid manifest json fails", func(t *testing.T) {
		root := newRoot()
		write(root, a+"persona-extension.json", `{`)
		reject(t, root, row+" "+a+"run.go "+b+"run.go")
	})

	t.Run("old manifest filename is not top-level evidence", func(t *testing.T) {
		root := newRoot()
		delete(root, a+"persona-extension.json")
		write(root, a+"manifest.json", `{"id":"alpha","contributes":{"cards":[{"id":"one"}]}}`)
		reject(t, root, row+" "+a+"run.go "+b+"run.go")
	})

	t.Run("manifest must declare the capability", func(t *testing.T) {
		root := newRoot()
		write(root, a+"persona-extension.json", `{"id":"alpha"}`)
		withDecl := newPublicContracts()
		withDecl.decl[declID] = schema
		line := schema + " " + declID + " " + a + "persona-extension.json " + b + "persona-extension.json"
		problems := twoDomainProblems(root, withDecl, nil, []string{line}, nil, nil)
		if len(problems) != 1 || !strings.Contains(problems[0], "independent domains") {
			t.Fatalf("accepted a declaration the manifest does not make: %q", problems)
		}
	})

	t.Run("same id in old and new trees is one domain", func(t *testing.T) {
		root := newRoot()
		write(root, "server/extensions/alpha/manifest.json", `{"id":"alpha"}`)
		write(root, "server/extensions/alpha/run.go", other)
		line := row + " " + a + "run.go server/extensions/alpha/run.go"
		reject(t, root, line)
	})
}

// Go-only extension contracts: Program builders and Method-suffixed string
// constants are public too, even without a schema entry.
func TestPublicContractGoOnlyContracts(t *testing.T) {
	c := newPublicContracts()
	c.sdk("sdk/go/ext/memory.go", parseGo(t, `package ext
func (p Program) WithScopedMemory(ids ...string) Program { return p }
func (p Program) Initialization(res any) any { return res }
const (
	MemoryEntriesMethod = "memory.entries"
	MemoryRetainMethod  = "memory.retain"
)
const RedirectWriteMethod = "write_method"
`))
	for _, id := range []string{"sdk:ext.Program.WithScopedMemory", "rpc:hub.memory.retain"} {
		if _, ok := c.decl[id]; !ok {
			t.Errorf("missed Go-only contract %s: %v", id, c.decl)
		}
	}
	if _, ok := c.decl["sdk:ext.Program.Initialization"]; ok {
		t.Error("Initialization does not return Program and must not be declared as a builder")
	}
	if _, ok := c.decl["rpc:hub.write_method"]; ok {
		t.Error("non-dotted Method-suffixed enum is not a host RPC")
	}
	// A schema declaration is canonical: the Go constant keeps the schema row.
	if err := c.schema("schema/extension/memory.schema.json", []byte(`{
		"x-methods": {"memory.entries": {"from": "hub"}}
	}`)); err != nil {
		t.Fatal(err)
	}
	if file := c.decl["rpc:hub.memory.entries"]; file != "schema/extension/memory.schema.json" {
		t.Errorf("schema must win for memory.entries, got %q", file)
	}
}

func TestPublicContractGoOnlyConsumers(t *testing.T) {
	const (
		a      = "extensions/alpha/"
		b      = "extensions/beta/"
		header = `package work
import "github.com/nwverse/persona/sdk/go/ext"
`
		programID    = "sdk:ext.Program.WithScopedMemory"
		programIDRow = "sdk/go/ext/memory.go " + programID
		programUse   = header + `func run(p ext.Program) ext.Program {
	_ = p
	return p.WithScopedMemory("x")
}`
		retainID   = "rpc:hub.memory.retain"
		retainRow  = "sdk/go/ext/memory.go " + retainID
		literalUse = header + `func register() {
	methods := ext.Methods{"retain": ext.Method(func(ctx context.Context, p any) (any, error) { return nil, nil })}
	_ = methods
}`
		constantUse = header + `func register() {
	methods := ext.Methods{ext.MemoryRetainMethod: ext.Method(func(ctx context.Context, p any) (any, error) { return nil, nil })}
	_ = methods
}`
	)
	newRoot := func() fstest.MapFS {
		return fstest.MapFS{
			a + "persona-extension.json": {Data: []byte(`{"id":"alpha"}`)},
			b + "persona-extension.json": {Data: []byte(`{"id":"beta"}`)},
		}
	}
	withDecl := func(id string) publicContracts {
		c := newPublicContracts()
		c.decl[id] = "sdk/go/ext/memory.go"
		c.consts["MemoryRetainMethod"] = "memory.retain"
		return c
	}

	t.Run("new Program method with one consumer fails without a list row", func(t *testing.T) {
		root := newRoot()
		root[a+"run.go"] = &fstest.MapFile{Data: []byte(programUse)}
		problems := twoDomainProblems(root, withDecl(programID), nil, nil, nil, nil)
		if len(problems) != 1 || !strings.Contains(problems[0], "missing two_domain.txt") {
			t.Fatalf("expected missing registration: %q", problems)
		}
		// The frozen single-consumer list exempts the current one-domain use.
		problems = twoDomainProblems(root, withDecl(programID), nil, nil, nil, []string{programIDRow})
		if len(problems) != 0 {
			t.Fatalf("single-consumer row should exempt: %q", problems)
		}
	})

	t.Run("new constant method with one consumer fails without a list row", func(t *testing.T) {
		root := newRoot()
		root[a+"run.go"] = &fstest.MapFile{Data: []byte(literalUse)}
		problems := twoDomainProblems(root, withDecl(retainID), nil, nil, nil, nil)
		if len(problems) != 1 || !strings.Contains(problems[0], "missing two_domain.txt") {
			t.Fatalf("expected missing registration: %q", problems)
		}
		problems = twoDomainProblems(root, withDecl(retainID), nil, nil, nil, []string{retainRow})
		if len(problems) != 0 {
			t.Fatalf("single-consumer row should exempt: %q", problems)
		}
	})

	t.Run("two independent plugins registering the literal pass", func(t *testing.T) {
		root := newRoot()
		root[a+"run.go"] = &fstest.MapFile{Data: []byte(literalUse)}
		root[b+"run.go"] = &fstest.MapFile{Data: []byte(strings.Replace(literalUse, "register()", "registerBeta()", 1))}
		line := retainRow + " " + a + "run.go " + b + "run.go"
		if got := twoDomainProblems(root, withDecl(retainID), nil, []string{line}, nil, nil); len(got) != 0 {
			t.Fatalf("two-domain registration rejected: %q", got)
		}
	})

	t.Run("ext.XxxMethod constant registration counts as a production call", func(t *testing.T) {
		root := newRoot()
		root[a+"run.go"] = &fstest.MapFile{Data: []byte(constantUse)}
		root[b+"run.go"] = &fstest.MapFile{Data: []byte(strings.Replace(constantUse, "register()", "registerBeta()", 1))}
		line := retainRow + " " + a + "run.go " + b + "run.go"
		if got := twoDomainProblems(root, withDecl(retainID), nil, []string{line}, nil, nil); len(got) != 0 {
			t.Fatalf("constant registration not recognized: %q", got)
		}
	})

	t.Run("Program method call in two independent plugins passes", func(t *testing.T) {
		root := newRoot()
		root[a+"run.go"] = &fstest.MapFile{Data: []byte(programUse)}
		root[b+"run.go"] = &fstest.MapFile{Data: []byte(strings.Replace(programUse, "func run(", "func runBeta(", 1))}
		line := programIDRow + " " + a + "run.go " + b + "run.go"
		if got := twoDomainProblems(root, withDecl(programID), nil, []string{line}, nil, nil); len(got) != 0 {
			t.Fatalf("Program method call not recognized: %q", got)
		}
	})

	t.Run("stale or now two-domain single-consumer rows fail", func(t *testing.T) {
		root := newRoot()
		root[a+"run.go"] = &fstest.MapFile{Data: []byte(literalUse)}
		root[b+"run.go"] = &fstest.MapFile{Data: []byte(strings.Replace(literalUse, "register()", "registerBeta()", 1))}
		// The contract disappeared: the list row is stale.
		problems := twoDomainProblems(root, newPublicContracts(), nil, nil, nil, []string{retainRow})
		if len(problems) != 1 || !strings.Contains(problems[0], "stale single_consumer_contract.txt entry") {
			t.Fatalf("expected stale single-consumer entry: %q", problems)
		}
		// A second domain registered it in two_domain.txt: the list row must go.
		line := retainRow + " " + a + "run.go " + b + "run.go"
		problems = twoDomainProblems(root, withDecl(retainID), nil, []string{line}, nil, []string{retainRow})
		if len(problems) != 1 || !strings.Contains(problems[0], "has two-domain registration") {
			t.Fatalf("expected two-domain single-consumer entry: %q", problems)
		}
	})
}

func TestSingleConsumerListOnlyShrinks(t *testing.T) {
	base := "sdk/go/ext/memory.go sdk:ext.Program.WithScopedMemory\n"
	allowed := []string{
		"sdk/go/ext/memory.go sdk:ext.Program.WithScopedMemory",
		"sdk/go/ext/memory.go rpc:hub.memory.retain",
	}
	if added := frozenListAdditions(allowed, contractRows(t, listLines(base))); len(added) != 1 ||
		added[0] != "sdk/go/ext/memory.go rpc:hub.memory.retain" {
		t.Fatalf("new list row must fail, got %q", added)
	}
	if added := frozenListAdditions(allowed[:1], contractRows(t, listLines(base))); len(added) != 0 {
		t.Fatalf("removing rows must stay allowed: %q", added)
	}
}

// A namespace may be registered to a handler function that dispatches on its
// method argument (extensions/deploy-release-file does this for deploy.check).
// The registration alone does not count: the handler must actually name the
// method, and a one-call forwarding shell stays rejected.
func TestHubNamespaceHandlerDispatch(t *testing.T) {
	const id = "rpc:hub.deploy.check"
	newContracts := func() publicContracts {
		c := newPublicContracts()
		c.consts["DeployNamespace"] = "deploy"
		return c
	}
	header := `package work
import "github.com/nwverse/persona/sdk/go/ext"
`
	register := func(handler string) string {
		return header + `func Program(v *Verifier) ext.Program {
	return ext.Program{Namespaces: map[string]ext.Handler{ext.DeployNamespace: ` + handler + `}}
}
`
	}
	handler := func(recv, params, body string) string {
		return `func (` + recv + `) handleDeploy(` + params + `) (any, error) {
` + body + `
}
`
	}
	checkIf := `if method != "check" {
	return nil, ext.UnknownMethod(method)
}
return v.Check(ctx, params)`
	checkSwitch := `switch method {
case "check":
	return v.Check(ctx, params)
default:
	return nil, ext.UnknownMethod(method)
}`
	otherMethod := `if method != "status" {
	return nil, ext.UnknownMethod(method)
}
return v.Status(ctx, params)`
	forward := `return v.dispatch(ctx, method, params)`

	tests := []struct {
		name string
		src  string
		want bool
	}{
		{
			name: "named receiver handler dispatches with an if comparison",
			src:  register("v.handleDeploy") + handler("v *Verifier", "ctx context.Context, method string, params json.RawMessage", checkIf),
			want: true,
		},
		{
			name: "named receiver handler dispatches with a switch",
			src:  register("v.handleDeploy") + handler("v *Verifier", "ctx context.Context, method string, params json.RawMessage", checkSwitch),
			want: true,
		},
		{
			name: "handler with a renamed method parameter still counts",
			src:  register("v.handleDeploy") + handler("v *Verifier", "ctx context.Context, name string, params json.RawMessage", strings.Replace(checkIf, "method", "name", 3)),
			want: true,
		},
		{
			name: "package-level function registered by bare identifier counts",
			src: header + `func Program() ext.Program {
	return ext.Program{Namespaces: map[string]ext.Handler{ext.DeployNamespace: handleDeploy}}
}
func handleDeploy(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == "check" { return nil, nil }
	return nil, ext.UnknownMethod(method)
}`,
			want: true,
		},
		{
			name: "closure handler dispatches inline",
			src: header + `func Program() ext.Program {
	return ext.Program{Namespaces: map[string]ext.Handler{
		ext.DeployNamespace: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if method == "check" { return v.Check(ctx, params) }
			return nil, ext.UnknownMethod(method)
		},
	}}
}`,
			want: true,
		},
		{
			name: "namespace registered but handler never names check",
			src:  register("v.handleDeploy") + handler("v *Verifier", "ctx context.Context, method string, params json.RawMessage", otherMethod),
			want: false,
		},
		{
			name: "namespace registered to a forwarding shell",
			src:  register("v.handleDeploy") + handler("v *Verifier", "ctx context.Context, method string, params json.RawMessage", forward),
			want: false,
		},
		{
			name: "different namespace key literal does not match",
			src: strings.Replace(register("v.handleDeploy"), "ext.DeployNamespace", `"other"`, 1) +
				handler("v *Verifier", "ctx context.Context, method string, params json.RawMessage", checkIf),
			want: false,
		},
		{
			name: "namespace key constant of another namespace does not match",
			src: strings.Replace(register("v.handleDeploy"), "ext.DeployNamespace", "ext.ConnectorNamespace", 1) +
				handler("v *Verifier", "ctx context.Context, method string, params json.RawMessage", checkIf),
			want: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := parseGo(t, tc.src)
			got := newContracts().productionCall(f, id)
			if got != tc.want {
				t.Fatalf("productionCall=%v, want %v\nsource:\n%s", got, tc.want, tc.src)
			}
		})
	}
}

// Property test: for a handler registered under the deploy namespace, the
// scanner says the RPC is used exactly when a direct method comparison or
// switch names "check". Renaming the parameter or choosing the if/switch form
// must not change the verdict, and a forwarding body must never count even
// when the forwarding call itself mentions the method name.
func TestHubNamespaceHandlerDispatchRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		const id = "rpc:hub.deploy.check"
		param := rapid.SampledFrom([]string{"method", "name", "m"}).Draw(t, "param")
		form := rapid.SampledFrom([]string{"if-neq", "if-eq", "switch"}).Draw(t, "form")
		namesCheck := rapid.Bool().Draw(t, "names-check")
		forwarding := rapid.Bool().Draw(t, "forwarding")
		methodName := "check"
		if !namesCheck {
			methodName = rapid.SampledFrom([]string{"status", "other", "checks"}).Draw(t, "other-method")
		}
		var body string
		switch {
		case forwarding:
			body = `return v.dispatch(ctx, ` + param + `, raw)`
		case form == "switch":
			body = `switch ` + param + ` {
	case "` + methodName + `":
		return v.Check(ctx, raw)
	default:
		return nil, ext.UnknownMethod(` + param + `)
	}`
		case form == "if-eq":
			body = `if ` + param + ` == "` + methodName + `" {
		return v.Check(ctx, raw)
	}
	return nil, ext.UnknownMethod(` + param + `)`
		default:
			body = `if ` + param + ` != "` + methodName + `" {
		return nil, ext.UnknownMethod(` + param + `)
	}
	return v.Check(ctx, raw)`
		}
		src := `package work
import "github.com/nwverse/persona/sdk/go/ext"
func Program(v *Verifier) ext.Program {
	return ext.Program{Namespaces: map[string]ext.Handler{ext.DeployNamespace: v.handleDeploy}}
}
func (v *Verifier) handleDeploy(ctx context.Context, ` + param + ` string, raw json.RawMessage) (any, error) {
` + body + `
}`
		f, err := parser.ParseFile(token.NewFileSet(), "v.go", src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("generated source does not parse: %v\nsource:\n%s", err, src)
		}
		c := newPublicContracts()
		c.consts["DeployNamespace"] = "deploy"
		want := namesCheck && !forwarding
		if got := c.productionCall(f, id); got != want {
			t.Fatalf("productionCall=%v, want %v\nsource:\n%s", got, want, src)
		}
	})
}

// End-to-end: two independent top-level extensions using the function-handler
// registration form satisfy the two-domain row; a registration without a
// method dispatch does not.
func TestTwoDomainNamespaceHandlerEvidence(t *testing.T) {
	const (
		id     = "rpc:hub.deploy.check"
		file   = "schema/extension/deployment.schema.json"
		row    = file + " " + id
		a      = "extensions/alpha/"
		b      = "extensions/beta/"
		header = `package work
import "github.com/nwverse/persona/sdk/go/ext"
`
		bodyIf = `func (v *Verifier) handleDeploy(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "check" {
		return nil, ext.UnknownMethod(method)
	}
	return v.Check(ctx, raw)
}`
		bodySwitch = `func (v *Verifier) handleDeploy(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "check":
		return v.Check(ctx, raw)
	default:
		return nil, ext.UnknownMethod(method)
	}
}`
	)
	root := fstest.MapFS{
		a + "persona-extension.json": {Data: []byte(`{"id":"alpha"}`)},
		b + "persona-extension.json": {Data: []byte(`{"id":"beta"}`)},
		a + "verifier.go": {Data: []byte(header + `func Program(v *Verifier) ext.Program {
	return ext.Program{Namespaces: map[string]ext.Handler{ext.DeployNamespace: v.handleDeploy}}
}
` + bodyIf)},
		b + "verifier.go": {Data: []byte(header + `func Program(v *Verifier) ext.Program {
	return ext.Program{Namespaces: map[string]ext.Handler{ext.DeployNamespace: v.handleDeploy}}
}
` + bodySwitch)},
	}
	current := newPublicContracts()
	current.decl[id] = file
	current.consts["DeployNamespace"] = "deploy"
	line := row + " " + a + "verifier.go " + b + "verifier.go"
	if got := twoDomainProblems(root, current, nil, []string{line}, nil, nil); len(got) != 0 {
		t.Fatalf("function-handler evidence rejected: %q", got)
	}

	// Alpha registers the namespace but its handler only forwards.
	root[a+"verifier.go"] = &fstest.MapFile{Data: []byte(header + `func Program(v *Verifier) ext.Program {
	return ext.Program{Namespaces: map[string]ext.Handler{ext.DeployNamespace: v.handleDeploy}}
}
func (v *Verifier) handleDeploy(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	return v.dispatch(ctx, method, raw)
}`)}
	if got := twoDomainProblems(root, current, nil, []string{line}, nil, nil); len(got) != 1 ||
		!strings.Contains(got[0], "independent domains") {
		t.Fatalf("forwarding-only registration accepted: %q", got)
	}
}
