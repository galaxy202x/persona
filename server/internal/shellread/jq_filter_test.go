package shellread

import (
	"strings"
	"testing"
)

func TestSafeJqFilterExprAllowed(t *testing.T) {
	allowed := []string{
		// Identity and basic paths
		`.`,
		`.name`,
		`.data.id`,
		`.items[]`,
		`.items[0].name`,
		`.items[-1]`,
		`.items[0:5]`,
		`.items[:5]`,
		`.items[2:]`,
		`.items[-3:]`,
		`.items[1:-1]`,
		`.a?.b`,
		`.items[]?`,
		`.data.error`,
		`.data.env`,
		`.data.input`,
		`.items[] | .debug`,
		`.data.stderr | length`,

		// Multi-field & structured projections
		`.number, .title`,
		`.items[] | .id, .name`,
		`[.[] | .number]`,
		`.[] | [.id, .title] | @tsv`,
		`.[] | {number, title}`,
		`{id: .id, count: (.items | length)}`,
		`{id: .id, count: .items | length}`,
		`{id, error, state: (.state // "unknown")}`,
		`{"content-type": .headers["content-type"], "dev-deps": ."dev-dependencies"}`,
		`{"dev-dependencies"}`,
		`[]`,
		`{}`,
		`.items // []`,
		`.meta // {}`,

		// Pure data transforms & filters
		`.[] | select(.state == "open" and .draft == false) | .number`,
		`.[] | select(.state == "open" or .state == "pending")`,
		`.[] | select(.count >= 1 and .count <= 10)`,
		`.[] | select(.score > -0.5 and .score < 100.25)`,
		`.[] | select(.assignee != null)`,
		`.[] | select(.draft | not)`,
		`.[] | select(.tags | length > 0)`,
		`.[] | select((.tags | length) > 0)`,
		`.name // .id`,
		`.a // .b // "fallback"`,
		`map(.id)`,
		`map({number, title})`,
		`map(select(.state == "open") | .number)`,
		`sort_by(.created_at) | reverse | first`,
		`sort_by(.priority, .id)`,
		`unique_by(.id) | length`,
		`group_by(.type) | map({type: .[0].type, count: length})`,
		`min_by(.age) | .name`,
		`max_by(.score) | .id`,
		`first(.items[] | select(.active))`,
		`last(.items[])`,
		`first(.items[]).name`,
		`to_entries[] | [.key, .value] | @tsv`,
		`to_entries[0].key`,
		`(.items // [])[] | .name`,
		`(.a // .b).name`,

		// Safe string-literal predicates
		`.[] | select(has("id"))`,
		`.[] | select(.branch | startswith("fix/"))`,
		`.[] | select(.path | endswith(".go"))`,
		`.[] | select(has("url") and (.url | startswith("https://")) and (.url | endswith(".json")))`,
		`select(.name != "")`,
		`has("")`,

		// yq file-loader names remain usable as field accesses and object keys
		`.load_str`,
		`.load_props`,
		`.load_xml`,
		`{load_str: .a}`,
		`{load_base64: .load_str}`,

		// Quoted object keys
		`."dev-dependencies"`,
		`.pkg."dev-dependencies"."ts-node"`,
		`.headers["content-type"]`,
		`.headers["content-type"]?`,
		`.["dev-dependencies"]["foo"]`,
		`."dev-dependencies"?`,

		// Formatters & type filters
		`.[] | [.id, .name] | @tsv`,
		`.[] | [.id, .name] | @csv`,
		`. | @json`,
		`. | @text`,
		`. | tojson`,
		`. | fromjson`,
		`.[] | arrays`,
		`.[] | objects`,
		`.[] | strings | trim`,
		`.[] | strings | ltrim | rtrim`,
		`.[] | numbers | floor`,
		`.[] | numbers | ceil`,
		`.[] | numbers | round`,
		`.[] | numbers | fabs`,
		`.[] | numbers | abs`,
		`.[] | booleans`,
		`.[] | nulls`,
		`.[] | scalars`,
		`.[] | iterables`,
		`.name | utf8bytelength`,

		// Exact depth and byte limits
		strings.Repeat("(", maxJqFilterDepth) + "." + strings.Repeat(")", maxJqFilterDepth),
		"." + strings.Repeat("a", maxJqFilterBytes-1),
	}
	for _, expr := range allowed {
		if !isSafeJqFilterExpr(expr) {
			t.Errorf("isSafeJqFilterExpr(%q) = false, want true", expr)
		}
	}
}

func TestSafeJqFilterExprRejected(t *testing.T) {
	rejected := []string{
		// Empty / whitespace / NUL
		``,
		`   `,
		".a\x00.b",

		// Imports / includes / modules
		`import "foo" as $x; .`,
		`import "./x" as x`,
		`include "foo"; .`,
		`module {}`,
		`$x::f`,
		`mod::fn`,

		// Environment / file-loading builtins (top-level and nested)
		`env`,
		`$ENV`,
		`env("HOME")`,
		`strenv("HOME")`,
		`envsubst`,
		`. | env`,
		`select(env)`,
		`map(env)`,
		`[env]`,
		`{a: env}`,
		`(.a // env)`,
		`.a..b`,
		`load("secret.yaml")`,
		`load_str("secret.yaml")`,
		`loadstr("secret.yaml")`,
		`str_load("secret.yaml")`,
		`strload("secret.yaml")`,
		`load_xml("secret.xml")`,
		`loadxml("secret.xml")`,
		`xml_load("secret.xml")`,
		`xmlload("secret.xml")`,
		`load_props(".env")`,
		`loadprops(".env")`,
		`load_base64("secret.txt")`,
		`loadbase64("secret.txt")`,
		`.a | load_str(".env")`,
		`[load_str(".env")]`,
		`{a: load_props(".env")}`,
		`select(load_xml("secret.xml"))`,
		`eval(.x)`,

		// Unsafe string interpolation, quotes, unterminated strings
		`"\(env)"`,
		`select(.a == "\(env)")`,
		`has("\(env)")`,
		`startswith("\(env)")`,
		`endswith("\(env)")`,
		`."\(env)"`,
		`.["\(env)"]`,
		`{"\(env)": .a}`,
		`'.name'`,
		"`id`",
		`"unterminated`,

		// Environment access inside builtin/index arguments
		`has(env)`,
		`.items[env]`,

		// Accidental bare filenames
		`file.json`,
		`keys.json`,
		`values.yaml`,
		`strings.xml`,
		`objects.json`,
		`first.json`,
		`last.log`,
		`type.ts`,
		`min.js`,

		// Exceeding depth and byte limits
		strings.Repeat("(", maxJqFilterDepth+1) + "." + strings.Repeat(")", maxJqFilterDepth+1),
		strings.Repeat("[", maxJqFilterDepth+1) + "." + strings.Repeat("]", maxJqFilterDepth+1),
		strings.Repeat("map(", maxJqFilterDepth+1) + "." + strings.Repeat(")", maxJqFilterDepth+1),
		"." + strings.Repeat("a", maxJqFilterBytes),
	}
	for _, expr := range rejected {
		if isSafeJqFilterExpr(expr) {
			t.Errorf("isSafeJqFilterExpr(%q) = true, want false", expr)
		}
	}
}

func TestStreamFilterAndGitHubQueryJqProjections(t *testing.T) {
	allowedStream := [][]string{
		{"jq", ".number, .title"},
		{"jq", ".items[] | .id, .name"},
		{"jq", "[.[] | .number]"},
		{"jq", "-r", ".[] | [.id, .title] | @tsv"},
		{"jq", ".[] | {number, title}"},
		{"jq", "{id: .id, count: (.items | length)}"},
		{"jq", `.[] | select(.state == "open" and .draft == false) | .number`},
		{"jq", `.name // .id`},
		{"jq", `."dev-dependencies"`},
		{"jq", `.headers["content-type"]`},
		{"jq", `.[] | select(has("url") and (.url | startswith("https://"))) | @json`},
		{"jq", `group_by(.kind) | map({kind: .[0].kind, count: length})`},
		{"jq", `if .a > 1 then .a + 1 else 0 end`},
		{"jq", `.. | objects`},
	}
	for _, w := range allowedStream {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
		if !JqFilterWithExpr(w) {
			t.Errorf("JqFilterWithExpr(%q) = false, want true", w)
		}
	}

	refusedStream := [][]string{
		{"jq", `.[] | select(env)`},
		{"jq", `"\(env)"`},
		{"jq", `import "x" as $a; .`},
		{"jq", `keys.json`},
	}
	for _, w := range refusedStream {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}

	if !GitHubQuery([]string{"api", "repos/o/r/pulls", "--jq", `.[] | select(.state == "open" and .draft == false) | [.number, .title] | @tsv`}) {
		t.Error("GitHubQuery(api --jq projection) = false, want true")
	}
	if GitHubQuery([]string{"api", "repos/o/r/pulls", "--jq", `.[] | select(env) | .number`}) {
		t.Error("GitHubQuery(api --jq env) = true, want false")
	}
	if !YqQuery([]string{"yq", "-r", `.items[] | select(.active == true) | .name`}) {
		t.Error("YqQuery(safe projection) = false, want true")
	}
	if YqQuery([]string{"yq", "-r", `.items[] | load("secret.yaml")`}) {
		t.Error("YqQuery(load) = true, want false")
	}
	if YqQuery([]string{"yq", "-r", `.a = "x"`}) {
		t.Error("YqQuery(assignment) = true, want false")
	}
}

func TestYqProjectionsAndInterpolatedStrings(t *testing.T) {
	allowedYqQuery := [][]string{
		{"yq", `[.items[].name]`},
		{"yq", "-o=json", `[.[] | select(.active == true) | .id]`},
		{"yq", `{name: .metadata.name, replicas: .spec.replicas}`},
		{"yq", "-r", `{id: .id, count: (.items | length)}`},
		{"yq", `(.items | length)`},
		{"yq", `(.a // .b)`},
		{"yq", ` .metadata.name `},
		{"yq", "\t[.a, .b]\n"},
		{"yq", `-r`, `(.items[] | "\(.name)=\(.value // "k=v")")`},
		{"yq", `["\(.a // "x=1")"]`},
		{"yq", `{label: "\(.k // "a=b"): \(.v // "c=d")"}`},
		{"yq", `(.items[] | "\("prefix=\(.a // "k=v")")")`},
		{"yq", `(.a == "x=1" and .b != "y=2")`},
		// Field accesses and object keys named like yq file loaders stay allowed.
		{"yq", `.load_str`},
		{"yq", `{load_str: .load_props}`},
	}
	for _, w := range allowedYqQuery {
		if !YqQuery(w) {
			t.Errorf("YqQuery(%q) = false, want true", w)
		}
		if !YqReads(append(append([]string{}, w[1:]...), "config.yaml")) {
			t.Errorf("YqReads(%q + config.yaml) = false, want true", w[1:])
		}
	}

	refusedYqQuery := [][]string{
		// Guarded dotfiles remain refused even with surrounding whitespace.
		{"yq", " .env "},
		{"yq", "-p=props", " .env.local\t"},
		{"yq", "-o=json", " .claude.json "},
		// Bare file paths and bare identifiers remain refused as yq filters.
		{"yq", "config.yaml"},
		{"yq", "secrets"},
		{"yq", "/etc/passwd"},
		{"yq", "../secret.yaml"},
		// Assignments inside projections and inside string interpolations remain refused.
		{"yq", `[.a = 1]`},
		{"yq", `{a: (.b |= . + 1)}`},
		{"yq", `(.a += 1)`},
		{"yq", `(.a //= "x")`},
		{"yq", `(.a === 1)`},
		{"yq", `(.a |== 1)`},
		{"yq", `["\(.a = "x")"]`},
		{"yq", `("\(.a |= . + 1)")`},
		{"yq", `("\("prefix=\(.a = "x")")")`},
		// Blocked identifiers remain refused inside array/object/parenthesized projections.
		{"yq", `[env(SECRET)]`},
		{"yq", `{k: load("secret.yaml")}`},
		{"yq", `(strenv(TOKEN))`},
		{"yq", `["\(env)"]`},
		// Every yq file-loading operator spelling is refused inside projections.
		{"yq", `[load_str(".env")]`},
		{"yq", `[loadstr(".env")]`},
		{"yq", `[str_load(".env")]`},
		{"yq", `[strload(".env")]`},
		{"yq", `[load_xml(".env")]`},
		{"yq", `[loadxml(".env")]`},
		{"yq", `[xml_load(".env")]`},
		{"yq", `[xmlload(".env")]`},
		{"yq", `[load_props(".env")]`},
		{"yq", `[loadprops(".env")]`},
		{"yq", `[load_base64(".env")]`},
		{"yq", `[loadbase64(".env")]`},
		{"yq", `.a | load_str(".env")`},
		{"yq", `{k: load_props(".env")}`},
	}
	for _, w := range refusedYqQuery {
		if YqQuery(w) {
			t.Errorf("YqQuery(%q) = true, want false", w)
		}
		if YqReads(append(append([]string{}, w[1:]...), "config.yaml")) {
			t.Errorf("YqReads(%q + config.yaml) = true, want false", w[1:])
		}
	}

	// Direct isSafeYqFilterExpr interpolation checks.
	for _, expr := range []string{
		`"\(.a // "x=1")"`,
		`"\("k=\(.a // "v=2")")"`,
		`.a == "x=1"`,
		`.a <= 10 and .b >= 2 and .c != 0`,
	} {
		if !isSafeYqFilterExpr(expr) {
			t.Errorf("isSafeYqFilterExpr(%q) = false, want true", expr)
		}
	}
	for _, expr := range []string{
		`"\(.a = "x")"`,
		`"\(.a |= . + 1)"`,
		`"\("k=\(.a = "v")")"`,
		`.a === 1`,
		`.a |== 1`,
	} {
		if isSafeYqFilterExpr(expr) {
			t.Errorf("isSafeYqFilterExpr(%q) = true, want false", expr)
		}
	}
}

func TestJqInterpolationCommentMatching(t *testing.T) {
	// Blocked primitives and yq assignments after a commented ')' or '"' inside
	// string interpolation must still be detected.
	refusedJq := []string{
		"\"x\\(1 # )\n| env)\"",
		"\"x\\(1 # )\n| $ENV)\"",
		"\"x\\(1 # )\n| load_str(\\\".env\\\"))\"",
		"\"x\\(1 # (\n# ))\n| env)\"",
		"\"x\\(1 # \"\n| env # \"\n)\"",
		"\"outer \\(\"inner \\(1 # )\n| env)\")\"",
		"\"x\\(1 # )",
	}
	for _, expr := range refusedJq {
		if isSafeJqFilterExpr(expr) {
			t.Errorf("isSafeJqFilterExpr(%q) = true, want false", expr)
		}
		if StreamFilter([]string{"jq", expr}) {
			t.Errorf("StreamFilter(jq %q) = true, want false", expr)
		}
		if GitHubQuery([]string{"api", "repos/o/r/pulls", "--jq", expr}) {
			t.Errorf("GitHubQuery(api --jq %q) = true, want false", expr)
		}
	}

	refusedYq := []string{
		"\"x\\(1 # )\n| .a = 1)\"",
		"\"x\\(1 # )\n| .a |= . + 1)\"",
		"\"x\\(1 # )\n| load_str(\\\".env\\\"))\"",
		"\"x\\(1 # \"\n| .a = 1 # \"\n)\"",
	}
	for _, expr := range refusedYq {
		if isSafeYqFilterExpr(expr) {
			t.Errorf("isSafeYqFilterExpr(%q) = true, want false", expr)
		}
		if YqQuery([]string{"yq", expr}) {
			t.Errorf("YqQuery(yq %q) = true, want false", expr)
		}
	}

	// Valid comments inside interpolation (including ')' or '"' in comments) stay allowed.
	allowed := []string{
		"\"x\\(1 # )\n+ 2)\"",
		"\"x\\(1 # keep \"quote\"\n+ 2)\"",
		"\"x\\(.a # comment with )\n// \"fallback\")\"",
	}
	for _, expr := range allowed {
		if !isSafeJqFilterExpr(expr) {
			t.Errorf("isSafeJqFilterExpr(%q) = false, want true", expr)
		}
		if !isSafeYqFilterExpr(expr) {
			t.Errorf("isSafeYqFilterExpr(%q) = false, want true", expr)
		}
	}
}
