package shellread

import (
	"strings"
	"testing"
)

func TestP0C1ShellreadRelaxationsAndRedlines(t *testing.T) {
	// 1. Relaxed jq filters.
	longExpr := ".items[] | select(" + strings.Repeat(".x == 1 and ", 45) + ".y == 2) | .z"
	jqAllowed := []string{
		`if .a > 1 then "yes" else "no" end`,
		`if .a == 1 then .b elif .a == 2 then .c else .d end`,
		`.a + .b * 2 - .c / 3`,
		`.. | objects | select(has("id"))`,
		`"\(.id): \(.name)"`,
		`"prefix \(.a + 1)"`,
		`try .a catch "fallback"`,
		`. as $root | .items[] | {root: $root.id, item: .}`,
		`reduce .[] as $x (0; . + $x)`,
		`{id, env}`,
		`.items[] | {name, env, load}`,
		`{env: .env, a: {env}}`,
		longExpr,
	}
	for _, expr := range jqAllowed {
		if !isSafeJqFilterExpr(expr) {
			t.Errorf("isSafeJqFilterExpr(%q) = false, want true", expr)
		}
	}

	jqDenied := []string{
		`import "foo" as $x; .`,
		`include "foo"; .`,
		`module {}`,
		`env`,
		`$ENV`,
		`env("HOME")`,
		`strenv("HOME")`,
		`envsubst`,
		`"\(env)"`,
		`"\($ENV.TOKEN)"`,
		`load("secret.yaml")`,
		`eval(.x)`,
		`mod::fn`,
		`{a: env}`,
		`{env: env}`,
		`{(env): 1}`,
		`{a: (.x, env)}`,
		`{$ENV}`,
		`{a: load("secret.yaml")}`,
		`{env("HOME")}`,
	}
	for _, expr := range jqDenied {
		if isSafeJqFilterExpr(expr) {
			t.Errorf("isSafeJqFilterExpr(%q) = true, want false", expr)
		}
	}

	// jq CLI flags: allow -n / --arg, still deny --run-tests / -f / -L / --rawfile.
	if !StreamFilter([]string{"jq", "-n", "1 + 2"}) {
		t.Error("StreamFilter(jq -n '1 + 2') = false, want true")
	}
	if !StreamFilter([]string{"jq", "--arg", "k", "v", `if .a == $k then 1 else 0 end`}) {
		t.Error("StreamFilter(jq --arg k v ...) = false, want true")
	}
	for _, bad := range [][]string{
		{"jq", "--run-tests", "."},
		{"jq", "-f", "script.jq"},
		{"jq", "-L", "/tmp", "."},
		{"jq", "--rawfile", "s", "/etc/passwd", "$s"},
		{"jq", "--slurpfile", "s", "/etc/passwd", "$s"},
	} {
		if StreamFilter(bad) {
			t.Errorf("StreamFilter(%q) = true, want false", bad)
		}
	}

	// 2. Relaxed awk programs and read-only -v/--assign/-F flag combinations.
	awkAllowed := [][]string{
		{"awk", `/ERR/ {print $0}`},
		{"awk", `BEGIN{s=0} /ERR/{s++} END{print s}`},
		{"awk", `BEGIN{FS=","} {sum += $2} END{printf "total=%.2f\n", sum}`},
		{"awk", `NR > 1 && $3 >= 10 {c[$1]++} END {for (k in c) printf "%s %d\n", k, c[k]}`},
		{"awk", `$1 ~ /foo|bar/ {print $2}`},
		{"awk", `END {printf "%.2f\n", sum / count}`},
		{"awk", "-v", "min=10", `$2 >= min {print $1}`},
		{"awk", "-F,", "-v", "col=2", `{print $col}`},
		{"awk", "-vOFS=,", "-F:", `{print $1, $2}`},
		{"awk", "--assign=a=1", "--assign", "b=2", `{print a, b, $1}`},
		{"awk", "-v", "sep==", `{print sep, $1}`},
	}
	for _, w := range awkAllowed {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
	}

	awkDenied := [][]string{
		{"awk", `{system("id")}`},
		{"awk", `BEGIN{system("rm -rf /tmp/x")}`},
		{"awk", `{getline < "/etc/passwd"; print}`},
		{"awk", `{"id" | getline x; print x}`},
		{"awk", `{print $1 > "out.txt"}`},
		{"awk", `{print $1 >> "out.txt"}`},
		{"awk", `{printf "%s\n", $1 > "/tmp/out"}`},
		{"awk", `{print $1 | "sh"}`},
		{"awk", `{print $1 |& "sh"}`},
		{"awk", `{print ENVIRON["HOME"]}`},
		{"awk", `BEGIN{ARGV[1]=".env";ARGC=2}{print}`},
		{"awk", `BEGIN{SYMTAB["ARGV"][1]=".env";SYMTAB["ARGC"]=2}{print}`},
		{"awk", `BEGIN{print PROCINFO["pid"]}`},
		{"awk", `BEGIN{for(f in FUNCTAB) print f}`},
		{"awk", `@load "filefuncs"`},
		{"awk", `@include "evil.awk"`},
		{"awk", `-f`, `evil.awk`},
		{"awk", `-i`, `inplace`, `{print}`},
		{"awk", `-v`, `ENVIRON=x`, `{print}`},
		{"awk", `-v`, `ARGV=x`, `{print}`},
		{"awk", `-v`, `ARGC=2`, `{print}`},
		{"awk", `-v`, `PROCINFO=x`, `{print}`},
		{"awk", `-v`, `notanassign`, `{print}`},
		{"awk", `-v`, `123=x`, `{print}`},
		{"awk", `-v`, `a=1`, `-f`, `evil.awk`},
	}
	for _, w := range awkDenied {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}

	// Common read-only sed delimiters (!, %, ~, ^, =) remain allowed while write/exec flags stay denied.
	for _, w := range [][]string{
		{"sed", `s!http://a!https://b!g`},
		{"sed", `s%foo%bar%g`},
		{"sed", `s~old~new~g`},
		{"sed", `y%abc%ABC%`},
		{"sed", `-n`, `\%ERR%p`},
	} {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
	}
	for _, bad := range [][]string{
		{"sed", `s!foo!bar!e`},
		{"sed", `s%foo%bar%w /tmp/out`},
	} {
		if StreamFilter(bad) {
			t.Errorf("StreamFilter(%q) = true, want false", bad)
		}
	}

	// 3. cd prefix followed by pipelines in SequentialChain.
	if !SequentialChain("cd sub && cat deep.txt | head -n 5") {
		t.Error("SequentialChain(cd sub && cat deep.txt | head -n 5) = false, want true")
	}
	if !SequentialChain("cd sub; git status | grep modified | head -n 5") {
		t.Error("SequentialChain(cd sub; git status | grep modified | head -n 5) = false, want true")
	}
	for _, bad := range []string{
		"cd sub | cat",
		"cat f | cd sub",
		"cd sub | cat; cat deep.txt",
		"cd sub || cat deep.txt",
	} {
		if SequentialChain(bad) {
			t.Errorf("SequentialChain(%q) = true, want false", bad)
		}
	}
}
