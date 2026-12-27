package shellread

import (
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func genSafeYqField(t *rapid.T) string {
	return rapid.SampledFrom([]string{".name", ".metadata.name", ".spec.replicas", ".items[0]", ".a", ".b"}).Draw(t, "field")
}

func genSafeYqLiteralWithEq(t *rapid.T) string {
	k := rapid.StringMatching(`[a-z]{1,6}`).Draw(t, "key")
	v := rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(t, "val")
	return fmt.Sprintf("%s=%s", k, v)
}

func TestYqFilterRapidProperties(t *testing.T) {
	t.Run("safe wrapped projections accepted", func(t *testing.T) {
		rapid.Check(t, func(t *rapid.T) {
			field := genSafeYqField(t)
			lit := genSafeYqLiteralWithEq(t)
			lead := rapid.SampledFrom([]string{"", " ", "\t", "  "}).Draw(t, "lead")
			trail := rapid.SampledFrom([]string{"", " ", "\n"}).Draw(t, "trail")
			kind := rapid.IntRange(0, 4).Draw(t, "kind")

			var core string
			switch kind {
			case 0:
				core = fmt.Sprintf("[%s, %q]", field, lit)
			case 1:
				core = fmt.Sprintf("{v: %s, tag: %q}", field, lit)
			case 2:
				core = fmt.Sprintf("(%s // %q)", field, lit)
			case 3:
				core = fmt.Sprintf(`["\(%s // %q)"]`, field, lit)
			default:
				core = fmt.Sprintf(`(%s == %q)`, field, lit)
			}
			expr := lead + core + trail
			if !YqQuery([]string{"yq", "-r", expr}) {
				t.Fatalf("YqQuery rejected safe projection %q", expr)
			}
			if !YqReads([]string{"-r", expr, "config.yaml"}) {
				t.Fatalf("YqReads rejected safe projection %q", expr)
			}
		})
	})

	t.Run("assignments rejected even inside projections and interpolations", func(t *testing.T) {
		rapid.Check(t, func(t *rapid.T) {
			field := genSafeYqField(t)
			op := rapid.SampledFrom([]string{"=", "|=", "+=", "-=", "*=", "/=", "%=", "//="}).Draw(t, "op")
			rhs := rapid.SampledFrom([]string{"1", `"x"`, ".other"}).Draw(t, "rhs")
			assign := fmt.Sprintf("%s %s %s", field, op, rhs)
			wrapper := rapid.IntRange(0, 3).Draw(t, "wrapper")

			var expr string
			switch wrapper {
			case 0:
				expr = "[" + assign + "]"
			case 1:
				expr = "{v: (" + assign + ")}"
			case 2:
				expr = "(" + assign + ")"
			default:
				expr = fmt.Sprintf(`["\(%s)"]`, assign)
			}
			if isSafeYqFilterExpr(expr) {
				t.Fatalf("isSafeYqFilterExpr accepted assignment %q", expr)
			}
			if YqQuery([]string{"yq", expr}) {
				t.Fatalf("YqQuery accepted assignment %q", expr)
			}
		})
	})

	t.Run("bare paths and guarded dotfiles rejected", func(t *testing.T) {
		rapid.Check(t, func(t *rapid.T) {
			lead := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(t, "lead")
			trail := rapid.SampledFrom([]string{"", " ", "\n"}).Draw(t, "trail")
			kind := rapid.IntRange(0, 2).Draw(t, "kind")

			var raw string
			switch kind {
			case 0:
				stem := rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}`).Draw(t, "stem")
				ext := rapid.SampledFrom([]string{"", ".yaml", ".yml", ".json", ".toml"}).Draw(t, "ext")
				raw = stem + ext
			case 1:
				seg := rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "seg")
				raw = "/" + seg + "/secret"
			default:
				dot := rapid.SampledFrom([]string{".env", ".env.local", ".env.prod", ".pypirc", ".netrc", ".claude.json", ".ssh"}).Draw(t, "dot")
				if rapid.Bool().Draw(t, "upper") {
					dot = strings.ToUpper(dot)
				}
				raw = dot
			}
			expr := lead + raw + trail
			if YqQuery([]string{"yq", expr}) {
				t.Fatalf("YqQuery accepted path/dotfile %q", expr)
			}
		})
	})

	t.Run("post-expression and post-file safe flags accepted while unsafe flags rejected", func(t *testing.T) {
		rapid.Check(t, func(t *rapid.T) {
			field := genSafeYqField(t)
			safeFlags := rapid.SampledFrom([][]string{
				{"-r"},
				{"-o", "json"},
				{"-o=json"},
				{"--output-format", "json"},
				{"--output-format=yaml"},
				{"-p", "json", "-o", "yaml"},
				{"-P", "-I", "2"},
				{"-M", "-N", "--unwrapScalar"},
			}).Draw(t, "safeFlags")
			sub := rapid.SampledFrom([][]string{nil, {"eval"}, {"e"}}).Draw(t, "sub")
			file := rapid.SampledFrom([]string{"config.yaml", "deploy/app.yml", "values.json"}).Draw(t, "file")

			// Stdin query with safe flags placed after the expression.
			stdinCmd := append([]string{"yq"}, sub...)
			stdinCmd = append(stdinCmd, field)
			stdinCmd = append(stdinCmd, safeFlags...)
			if !YqQuery(stdinCmd) {
				t.Fatalf("YqQuery rejected post-expression safe flags: %q", stdinCmd)
			}
			if !YqReads(stdinCmd[1:]) {
				t.Fatalf("YqReads rejected post-expression safe flags: %q", stdinCmd[1:])
			}

			// File query with safe flags after the file operand.
			fileArgs := append([]string{}, sub...)
			fileArgs = append(fileArgs, field, file)
			fileArgs = append(fileArgs, safeFlags...)
			if !YqReads(fileArgs) {
				t.Fatalf("YqReads rejected post-file safe flags: %q", fileArgs)
			}
			if YqQuery(append([]string{"yq"}, fileArgs...)) {
				t.Fatalf("YqQuery accepted file-bearing yq args: %q", fileArgs)
			}

			// Unsafe flags placed after the expression or file must stay rejected.
			badFlag := rapid.SampledFrom([][]string{
				{"-i"},
				{"--inplace"},
				{"--in-place"},
				{"-o", "shell"},
				{"--from-file", "q.yq"},
				{"--front-matter=extract"},
			}).Draw(t, "badFlag")
			badArgs := append([]string{}, sub...)
			badArgs = append(badArgs, field, file)
			badArgs = append(badArgs, badFlag...)
			if YqReads(badArgs) {
				t.Fatalf("YqReads accepted unsafe trailing flag: %q", badArgs)
			}
			if YqQuery(append([]string{"yq"}, badArgs...)) {
				t.Fatalf("YqQuery accepted unsafe trailing flag: %q", badArgs)
			}
		})
	})
}
