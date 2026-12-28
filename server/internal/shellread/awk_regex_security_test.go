package shellread

import (
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestAwkRegexLexerDesyncRejected(t *testing.T) {
	bypasses := []struct {
		name string
		prog string
	}{
		{
			name: "if header followed by quote regex hides system",
			prog: "BEGIN { c = \"id\"; if (1) /\"/; system(c) #\"\n}",
		},
		{
			name: "nested parens in if header followed by quote regex hides system",
			prog: "BEGIN { c = \"id\"; if ((1)) /\"/; system(c) #\"\n}",
		},
		{
			name: "for header followed by quote regex hides system",
			prog: "BEGIN { c = \"id\"; for (i=0;i<1;i++) /\"/; system(c) #\"\n}",
		},
		{
			name: "while header followed by quote regex hides system",
			prog: "BEGIN { c = \"id\"; d=0; while (!d++) /\"/; system(c) #\"\n}",
		},
		{
			name: "do while header followed by quote regex hides system",
			prog: "BEGIN { c = \"id\"; do {} while (0) /\"/; system(c) #\"\n}",
		},
		{
			name: "if header followed by quote regex hides file redirection",
			prog: "BEGIN { c = \"pwn\"; f = \"out.txt\"; if (1) /\"/; print c > f #\"\n}",
		},
		{
			name: "if header followed by quote regex hides ENVIRON",
			prog: "BEGIN { if (1) /\"/; print ENVIRON[k] #\"\n}",
		},
		{
			name: "exit keyword followed by quote regex hides system",
			prog: "BEGIN { c = \"id\"; if (0) exit /\"/; system(c) #\"\n}",
		},
		{
			name: "gawk switch case regex hides system",
			prog: "BEGIN { c = \"id\"; switch (1) { case /\"/: system(c) #\"\n} }",
		},
		{
			name: "escaped bracket in regex class desyncs mawk/POSIX",
			prog: `BEGIN { c = "id"; x = /[a\]/; system(c) # ]/
}`,
		},
		{
			name: "escaped slash in regex class desyncs mawk/POSIX",
			prog: "BEGIN { c = \"id\"; x = /[a\\/\"]/; system(c) #\"\n}",
		},
		{
			name: "posix character class with unescaped slash hides system",
			prog: "BEGIN { c = \"id\"; x = /[[:alpha:]/\"]/; system(c) #\"\n}",
		},
		{
			name: "leading closing bracket with unescaped slash hides system",
			prog: "BEGIN { c = \"id\"; x = /[]/\"]/; system(c) #\"\n}",
		},
		{
			name: "negated leading closing bracket with unescaped slash hides system",
			prog: "BEGIN { c = \"id\"; x = /[^]/\"]/; system(c) #\"\n}",
		},
		{
			name: "dollar operator followed by quote regex hides system",
			prog: "BEGIN { c = \"id\"; x = $/\"/; system(c) #\"\n}",
		},
	}

	for _, tc := range bypasses {
		t.Run(tc.name, func(t *testing.T) {
			if AwkReads([]string{tc.prog}) {
				t.Errorf("AwkReads accepted bypass program %q", tc.prog)
			}
			if StreamFilter([]string{"awk", tc.prog}) {
				t.Errorf("StreamFilter accepted bypass program %q", tc.prog)
			}
		})
	}
}

func TestAwkSafeRegexAndDivisionPreserved(t *testing.T) {
	allowed := []string{
		`{if (a / b > 0) print $1}`,
		`{if ((a / b) / c > 1) print $1}`,
		`{if (NR > 1) /foo/}`,
		`{for (i = 1; i <= NF; i++) if ($i ~ /^[[:alpha:]_][[:alnum:]_]*$/) print $i}`,
		`{if ($0 ~ /[]a-z]/) print $1}`,
		`{if ($0 ~ /[^]a-z]/) print $1}`,
		`{if ($0 ~ /foo\/bar/) print $1}`,
		`{x = (1 + 2) / 3; print x}`,
		`{case = $1 + 0; print case / 2}`,
		`{print $1 / $2, $(1) / 2}`,
	}
	for _, prog := range allowed {
		if !AwkReads([]string{prog}) {
			t.Errorf("AwkReads rejected safe program %q", prog)
		}
		if !StreamFilter([]string{"awk", prog}) {
			t.Errorf("StreamFilter rejected safe program %q", prog)
		}
	}
}

func TestAwkRegexDesyncPropertyRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		payload := rapid.SampledFrom([]string{
			"system(c)",
			"getline x",
			"print ENVIRON[k]",
			"print c > f",
			"print c >> f",
			"print c | f",
		}).Draw(t, "payload")

		ws := rapid.SampledFrom([]string{" ", "  ", "\t", " \\\n "}).Draw(t, "ws")
		extraParens := rapid.IntRange(0, 2).Draw(t, "extraParens")
		cond := "1"
		for range extraParens {
			cond = "(" + cond + ")"
		}

		kind := rapid.IntRange(0, 6).Draw(t, "kind")
		var prog string
		switch kind {
		case 0:
			prog = fmt.Sprintf("BEGIN { c = \"x\"; f = \"y\"; if%s(%s) /\"/; %s #\"\n}", ws, cond, payload)
		case 1:
			prog = fmt.Sprintf("BEGIN { c = \"x\"; f = \"y\"; while%s(%s) /\"/; %s #\"\n}", ws, cond, payload)
		case 2:
			prog = fmt.Sprintf("BEGIN { c = \"x\"; f = \"y\"; for%s(i=0;i<1;i++) /\"/; %s #\"\n}", ws, payload)
		case 3:
			prog = fmt.Sprintf("BEGIN { c = \"x\"; f = \"y\"; do {} while%s(%s) /\"/; %s #\"\n}", ws, cond, payload)
		case 4:
			prog = fmt.Sprintf("BEGIN { c = \"x\"; f = \"y\"; if (0) exit%s/\"/; %s #\"\n}", ws, payload)
		case 5:
			cls := rapid.SampledFrom([]string{"[[:alpha:]/\"]", "[]/\"]", "[^]/\"]"}).Draw(t, "cls")
			prog = fmt.Sprintf("BEGIN { c = \"x\"; f = \"y\"; x = /%s/; %s #\"\n}", cls, payload)
		case 6:
			esc := rapid.SampledFrom([]string{`[a\]`, `[a\/]`}).Draw(t, "esc")
			prog = fmt.Sprintf("BEGIN { c = \"x\"; f = \"y\"; x = /%s/; %s # ]/\n}", esc, payload)
		}

		if AwkReads([]string{prog}) {
			t.Fatalf("AwkReads accepted hidden payload %q in %q", payload, prog)
		}
		if StreamFilter([]string{"awk", prog}) {
			t.Fatalf("StreamFilter accepted hidden payload %q in %q", payload, prog)
		}
		if !strings.Contains(prog, "'") && Command("awk '"+prog+"' data.txt") {
			t.Fatalf("Command accepted hidden payload %q in %q", payload, prog)
		}
	})
}
