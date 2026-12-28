package archguard

import (
	"maps"
	"strings"
	"testing"
)

const plantedProd = `package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

const codexName = "codex"
const codexAlias = codexName
const codexThrough = string(codexName)

type sessionState struct{ Launcher string }
type stateFile struct{}

func (s *stateFile) update(id string, change func(*sessionState) bool) bool { return true }
func (s *stateFile) put(id string, v sessionState) bool                 { return true }
func (s *stateFile) Get() string                                        { return "" }

type Node struct{ state *stateFile }
type modes struct{ Codex int }
type watch struct{ agy bool }

type glueType = codex.State
var glueVar = codex.Name
const glueConst = codex.Version
type outsideType = proto.Host

var testSeam int
var shadowed int

// alive is a package function; a test-local variable of the same name must not become a hook.
func alive() {}

// bodyless has no body (an assembly/linkname declaration) and must not make the scanner panic.
func bodyless()

func forward(x string) string { return codex.Run(x) }

func (n *Node) work(x, kind string) {
	if x == codexAlias {
	}
	if x == codexThrough {
	}
	if x != "claude" {
	}
	switch kind {
	case "agy":
	case "codex-app":
	}
	n.state.update("id", func(v *sessionState) bool { return true })
	stored := func(v *sessionState) bool { return true }
	n.state.update("id", stored)
	n.state.put("id", sessionState{})
	_ = modes{}.Codex != nil
	_ = watch{}.agy != nil
}

func (n *Node) viaField() string { return n.state.Get() }
`

const plantedTest = `package node

func TestSeam(t *testing.T) {
	testSeam = 1
	alive := 1
	alive = 2
	shadowed := 3
	shadowed = 4
}
`

var plantedAllowed = map[string]int{
	"agy": 1, "claude": 1, "codex": 3,
	recordClosuresKey: 1, recordPutsKey: 1,
	glueForwardersKey: 2, glueAliasesKey: 3, glueHooksKey: 1,
}

func plantedScan(t *testing.T, prod, testSrc string) nodeRootCounts {
	t.Helper()
	files := map[string][]byte{"node.go": []byte(prod)}
	if testSrc != "" {
		files["node_test.go"] = []byte(testSrc)
	}
	idx, err := parseNodeRoot(files)
	if err != nil {
		t.Fatal(err)
	}
	return idx.counts()
}

func plantedInput(key string, now int) ratchetInput {
	return ratchetInput{now: now, allowed: plantedAllowed[key]}
}

func TestNodeCouplingPlanted(t *testing.T) {
	counts := plantedScan(t, plantedProd, plantedTest)
	want := nodeRootCounts{
		cli:      map[string]int{"agy": 1, "claude": 1, "codex": 3},
		closures: 1, puts: 1, forward: 2, aliases: 3, hooks: 1,
	}
	if !maps.Equal(counts.cli, want.cli) || counts.closures != want.closures || counts.puts != want.puts ||
		counts.forward != want.forward || counts.aliases != want.aliases || counts.hooks != want.hooks {
		t.Fatalf("counts = %+v, want %+v (hooks must exclude the alive function and local shadows)", counts, want)
	}

	// The bodyless declaration did not panic and added nothing.
	if _, err := parseNodeRoot(map[string][]byte{"node.go": []byte(plantedProd)}); err != nil {
		t.Fatal(err)
	}

	// Every key at its registered total gives no failure or lowering notice.
	for _, def := range ratchetKeys {
		if problems, notices := ratchetFindings(def, plantedInput(def.key, counts.of(def.key))); len(problems) != 0 || len(notices) != 0 {
			t.Fatalf("%s at baseline reports problems %q notices %q", def.key, problems, notices)
		}
	}

	type mutation struct {
		name   string
		prod   string
		test   string
		key    string
		now    int
		want   []string
		notice bool
	}
	cases := []mutation{
		{
			name: "one more CLI judgement", key: "pi", now: 1,
			prod: strings.Replace(plantedProd, `	switch kind {`, `	if kind == "pi" {
	}
	switch kind {`, 1),
			want: []string{"node-cli-name-judgements-only-shrink pi", "allows 0", "WHY", "FIX"},
		},
		{
			name: "the first judgement of a CLI without a row", key: "kimi", now: 1,
			prod: strings.Replace(plantedProd, `	switch kind {`, `	if kind == "kimi" {
	}
	switch kind {`, 1),
			want: []string{"node-cli-name-judgements-only-shrink kimi", "allows 0"},
		},
		{
			name: "one more closure", key: recordClosuresKey, now: 2,
			prod: strings.Replace(plantedProd, `	n.state.update("id", stored)`,
				`	n.state.update("id", stored)
	n.state.update("id", func(v *sessionState) bool { return true })`, 1),
			want: []string{recordClosuresKey, "2 now", "allows 1"},
		},
		{
			name: "one more whole put", key: recordPutsKey, now: 2,
			prod: strings.Replace(plantedProd, `	n.state.put("id", sessionState{})`,
				`	n.state.put("id", sessionState{})
	n.state.put("id", sessionState{})`, 1),
			want: []string{recordPutsKey, "2 now", "allows 1"},
		},
		{
			name: "one more forwarder", key: glueForwardersKey, now: 3,
			prod: plantedProd + `
func extraForward(x string) string { return codex.Other(x) }
`,
			want: []string{glueForwardersKey, "3 now", "allows 2"},
		},
		{
			name: "one more subpackage alias", key: glueAliasesKey, now: 4,
			prod: plantedProd + `
type extraAlias = codex.Extra
`,
			want: []string{glueAliasesKey, "4 now", "allows 3"},
		},
		{
			name: "one more test-only assigned variable", key: glueHooksKey, now: 2,
			prod: plantedProd + `
var otherSeam string
`,
			test: plantedTest + `
func TestOther(t *testing.T) { otherSeam = "x" }
`,
			want: []string{glueHooksKey, "2 now", "allows 1"},
		},
		{
			name: "a judgement removed is only a lowering notice", key: "codex", now: 2, notice: true,
			prod: strings.Replace(plantedProd, `	if x == codexThrough {`, `	if x == "other" {`, 1),
			want: []string{"codex", "under its baseline 3", "from 3 to 2"},
		},
		{
			name: "a forwarder removed is only a lowering notice", key: glueForwardersKey, now: 1, notice: true,
			prod: strings.Replace(plantedProd, `func forward(x string) string { return codex.Run(x) }`, "", 1),
			want: []string{glueForwardersKey, "under its baseline 2", "from 2 to 1"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := plantedScan(t, c.prod, c.test)
			now := got.of(c.key)
			if now != c.now {
				t.Fatalf("%s counted %d times, want %d", c.key, now, c.now)
			}
			def := ratchetKeyByName[c.key]
			problems, notices := ratchetFindings(def, ratchetInput{now: now, allowed: plantedAllowed[c.key]})
			if c.notice {
				if len(problems) != 0 {
					t.Fatalf("a decrease must not fail, got %q", problems)
				}
				joined := strings.Join(notices, "\n")
				for _, want := range c.want {
					if !strings.Contains(joined, want) {
						t.Errorf("notice %q does not contain %q", joined, want)
					}
				}
				return
			}
			if len(problems) == 0 {
				t.Fatalf("expected a failure, got notices %q", notices)
			}
			for _, want := range c.want {
				if !strings.Contains(problems[0], want) {
					t.Errorf("problem %q does not contain %q", problems[0], want)
				}
			}
		})
	}

	// Renaming the file and moving a function to another file in the package change nothing.
	renamed := map[string][]byte{"renamed.go": []byte(plantedProd), "renamed_test.go": []byte(plantedTest)}
	got := plantedScan(t, string(renamed["renamed.go"]), string(renamed["renamed_test.go"]))
	if !maps.Equal(got.cli, want.cli) || got.closures != 1 || got.puts != 1 || got.forward != 2 || got.aliases != 3 || got.hooks != 1 {
		t.Errorf("rename changed counts: %+v", got)
	}
	at := strings.Index(plantedProd, "func (n *Node) viaField()")
	moved := map[string][]byte{
		"node.go":      []byte(plantedProd[:at]),
		"work.go":      []byte("package node\n\n" + plantedProd[at:]),
		"node_test.go": []byte(plantedTest),
	}
	idx, err := parseNodeRoot(moved)
	if err != nil {
		t.Fatal(err)
	}
	mc := idx.counts()
	if !maps.Equal(mc.cli, want.cli) || mc.forward != 2 || mc.hooks != 1 {
		t.Errorf("moving a function changed counts: %+v", mc)
	}

	// Aliases outside internal/node and production assignments are not hooks/aliases.
	outside := plantedScan(t, strings.Replace(plantedProd,
		`type outsideType = proto.Host`,
		`type outsideType = proto.Host
type anotherOutside = proto.IP`, 1), plantedTest)
	if outside.aliases != 3 {
		t.Errorf("an alias outside node/ was counted: %d", outside.aliases)
	}
	prodAssigned := plantedScan(t, strings.Replace(plantedProd, `var testSeam int`,
		"var testSeam int\nfunc init() { testSeam = 2 }", 1), plantedTest)
	if prodAssigned.hooks != 0 {
		t.Errorf("a var assigned in production was counted as a hook: %d", prodAssigned.hooks)
	}
}

// TestRatchetBaseComparison covers the pure merge-base rules for one key of each group.
func TestRatchetBaseComparison(t *testing.T) {
	keys := []string{"codex", recordClosuresKey, glueForwardersKey}
	for _, key := range keys {
		def := ratchetKeyByName[key]
		t.Run(key, func(t *testing.T) {
			// Lowering the registry to match the count passes.
			problems, notices := ratchetFindings(def, ratchetInput{
				now: 8, allowed: 8, baseNow: 10, baseAllowed: 10, baseAllowedKnown: true, baseCountsKnown: true,
			})
			if len(problems) != 0 {
				t.Errorf("lowered registry failed: %q", problems)
			}
			if len(notices) != 0 {
				t.Errorf("an already-lowered registry must not keep a notice: %q", notices)
			}

			// A count below the still-higher registry is a lowering notice only.
			problems, notices = ratchetFindings(def, ratchetInput{
				now: 8, allowed: 10, baseNow: 10, baseAllowed: 10, baseAllowedKnown: true, baseCountsKnown: true,
			})
			if len(problems) != 0 {
				t.Errorf("a decrease must not fail: %q", problems)
			}
			if len(notices) == 0 || !strings.Contains(notices[0], "from 10 to 8") {
				t.Errorf("expected a lowering notice from 10 to 8, got %q", notices)
			}

			// Raising the registry above its merge-base row fails.
			problems, _ = ratchetFindings(def, ratchetInput{
				now: 10, allowed: 11, baseNow: 10, baseAllowed: 10, baseAllowedKnown: true, baseCountsKnown: true,
			})
			if len(problems) != 1 || !strings.Contains(problems[0], "baseline rose") {
				t.Errorf("raised registry reported %q, want a baseline-rose failure", problems)
			}

			// Count above the merge base but below the registry fails the base rule.
			problems, _ = ratchetFindings(def, ratchetInput{
				now: 12, allowed: 15, baseNow: 10, baseAllowed: 15, baseAllowedKnown: true, baseCountsKnown: true,
			})
			if len(problems) != 1 || !strings.Contains(problems[0], "rose from 10 at the merge base") {
				t.Errorf("base rise reported %q, want one merge-base failure", problems)
			}

			// No merge-base registry row means the baseline-raise rule does not fire.
			problems, _ = ratchetFindings(def, ratchetInput{
				now: 10, allowed: 10, baseNow: 10, baseAllowed: 0, baseAllowedKnown: false, baseCountsKnown: true,
			})
			if len(problems) != 0 {
				t.Errorf("a missing base registry must not fail: %q", problems)
			}

			// A count above the registry fails even when it is below the merge base.
			problems, _ = ratchetFindings(def, ratchetInput{
				now: 11, allowed: 10, baseNow: 12, baseAllowedKnown: false, baseCountsKnown: true,
			})
			if len(problems) != 1 || !strings.Contains(problems[0], "allows 10") {
				t.Errorf("over-registration reported %q", problems)
			}
		})
	}
}
