package cardpolicy_test

// Rapid independent-oracle property tests for standing.go and standing_cards.go
// (Refs #40625).
//
// The suite pins revoked-scope matching, monotonic append protection, regrant
// clearing safety, selective removal partitioning, JSON/key round-trips, grant
// field validation, decision-class folding, action authorization, hidden-input
// rejection, task prohibitions and deterministic plan hold IDs. Oracles are
// computed from the documented rules and never call the helper under test.

import (
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// --- Standing grant fields, directories and decision classes ----------------

func rapidStandingDirectoryOracle(dir string) bool {
	return path.IsAbs(dir) && dir == path.Clean(dir) && dir != "/" &&
		strings.Count(dir, "/") >= 2 && !strings.ContainsAny(dir, "*?[]{}\\\n\r\x00")
}

func rapidStandingGrantFieldsOracle(isMessage bool, machineID, directory string, actions, conditions []string, quote, source string) error {
	fail := false
	if !isMessage {
		if machineID == "" || strings.TrimSpace(machineID) != machineID ||
			len(machineID) > 200 || strings.ContainsAny(machineID, "*?/\\\n\r\x00") {
			fail = true
		}
		if !rapidStandingDirectoryOracle(directory) || len(directory) > 2000 {
			fail = true
		}
	}
	allowed := map[string]bool{
		"merge": true, "push": true, "deploy-test": true, "deploy-production": true,
		"send": true, "delete": true, "spend": true,
	}
	if len(actions) == 0 || len(actions) > 7 {
		fail = true
	}
	seen := map[string]bool{}
	for _, action := range actions {
		if !allowed[action] || seen[action] {
			fail = true
		}
		seen[action] = true
	}
	if len(conditions) > 20 {
		fail = true
	}
	for _, condition := range conditions {
		if strings.TrimSpace(condition) == "" || utf8.RuneCountInString(condition) > 1000 {
			fail = true
		}
	}
	if strings.TrimSpace(quote) == "" || utf8.RuneCountInString(quote) > 4000 ||
		strings.TrimSpace(source) == "" || utf8.RuneCountInString(source) > 1000 {
		fail = true
	}
	if fail {
		return fmt.Errorf("invalid standing grant fields")
	}
	return nil
}

func TestRapidStandingGrantFieldsAndDecisionClass(t *testing.T) {
	required := []string{
		"dir_valid", "dir_invalid", "fields_valid", "fields_invalid",
		"msg_outward", "irreversible", "actions_fold",
	}
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	checkDir := func(hits map[string]int, dir string) {
		t.Helper()
		got := cardpolicy.ValidStandingDirectory(dir)
		want := rapidStandingDirectoryOracle(dir)
		if got != want {
			t.Fatalf("ValidStandingDirectory(%q) = %v, oracle %v", dir, got, want)
		}
		if got {
			hits["dir_valid"]++
		} else {
			hits["dir_invalid"]++
		}
	}
	dirPool := []string{
		"/a/b", "/a/b/c", "/a", "/", "", "relative/path", "/a/b/", "/a/../b", "/a/b*",
		"/a/b?", "/a/b[]", "/a/b{}", "/a/b\\c", "/a/b\nc", "/a/b\rc", "/a/b\x00c",
		"/" + strings.Repeat("x", 2000) + "/y",
	}
	for _, dir := range dirPool {
		checkDir(witnessHits, dir)
	}

	checkFields := func(hits map[string]int, isMessage bool, machineID, directory string, actions, conditions []string, quote, source string) {
		t.Helper()
		got := cardpolicy.CheckStandingGrantFields(isMessage, machineID, directory, actions, conditions, quote, source)
		want := rapidStandingGrantFieldsOracle(isMessage, machineID, directory, actions, conditions, quote, source)
		if (got == nil) != (want == nil) {
			t.Fatalf("CheckStandingGrantFields(msg=%v machine=%q dir=%q actions=%v conditions=%v quote=%q source=%q) err=%v, oracle=%v",
				isMessage, machineID, directory, actions, conditions, quote, source, got, want)
		}
		if got == nil {
			hits["fields_valid"]++
		} else {
			hits["fields_invalid"]++
		}
	}
	validActions := []string{"merge", "push", "deploy-test"}
	for _, tc := range []struct {
		isMessage            bool
		machineID, directory string
		actions, conditions  []string
		quote, source        string
	}{
		{false, "box", "/code/example", validActions, nil, "quote", "main"},
		{true, "", "", validActions, nil, "quote", "main"},
		{false, "", "/code/example", validActions, nil, "quote", "main"},
		{false, " box", "/code/example", validActions, nil, "quote", "main"},
		{false, "box", "/code/example", validActions, nil, "quote", "main"},
		{false, "bo/x", "/code/example", validActions, nil, "quote", "main"},
		{false, "box", "/a", validActions, nil, "quote", "main"},
		{false, "box", "/code/example", nil, nil, "quote", "main"},
		{false, "box", "/code/example", []string{"merge", "merge"}, nil, "quote", "main"},
		{false, "box", "/code/example", []string{"unknown"}, nil, "quote", "main"},
		{false, "box", "/code/example", []string{"merge", "push", "deploy-test", "deploy-production", "send", "delete", "spend", "push"}, nil, "quote", "main"},
		{false, "box", "/code/example", validActions, []string{""}, "quote", "main"},
		{false, "box", "/code/example", validActions, []string{strings.Repeat("\u00e9", 1001)}, "quote", "main"},
		{false, "box", "/code/example", validActions, nil, " ", "main"},
		{false, "box", "/code/example", validActions, nil, strings.Repeat("q", 4001), "main"},
		{false, "box", "/code/example", validActions, nil, "quote", " "},
		{false, "box", "/code/example", validActions, nil, "quote", strings.Repeat("s", 1001)},
	} {
		checkFields(witnessHits, tc.isMessage, tc.machineID, tc.directory, tc.actions, tc.conditions, tc.quote, tc.source)
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(8, 16).Draw(rt, "samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			switch rapid.IntRange(0, 3).Draw(rt, lb("kind")) {
			case 0:
				depth := rapid.IntRange(1, 4).Draw(rt, lb("valid_depth"))
				dir := "/seg"
				for i := 0; i < depth; i++ {
					dir += "/" + []string{"a", "b", "x-y", ".hidden", "ok"}[rapid.IntRange(0, 4).Draw(rt, fmtLabel(lb("valid_seg"), i))]
				}
				checkDir(genHits, dir)
			case 1:
				bad := []string{"/a", "/", "", "relative/path", "/a/b/", "/a/../b", "/a/b*", "/a/b\nc", "/a/b\x00c"}[rapid.IntRange(0, 8).Draw(rt, lb("invalid_dir_kind"))]
				checkDir(genHits, bad)
			case 2:
				validDir := "/code/" + []string{"app", "repo", "work"}[rapid.IntRange(0, 2).Draw(rt, lb("fv_dir"))]
				actCount := rapid.IntRange(1, 3).Draw(rt, lb("fv_actions"))
				actions := []string{"merge", "push", "deploy-test"}[:actCount]
				nCond := rapid.IntRange(0, 3).Draw(rt, lb("fv_conditions"))
				conditions := make([]string, 0, nCond)
				for i := 0; i < nCond; i++ {
					conditions = append(conditions, fmt.Sprintf("condition_%d", i))
				}
				checkFields(genHits, rapid.Bool().Draw(rt, lb("fv_message")),
					[]string{"box", "ok-machine", "dev"}[rapid.IntRange(0, 2).Draw(rt, lb("fv_machine"))],
					validDir, actions, conditions,
					"quote_"+[]string{"a", "b"}[rapid.IntRange(0, 1).Draw(rt, lb("fv_quote"))],
					"main_"+[]string{"x", "y"}[rapid.IntRange(0, 1).Draw(rt, lb("fv_source"))])
			default:
				validDir := "/code/" + []string{"app", "repo", "work"}[rapid.IntRange(0, 2).Draw(rt, lb("fi_dir2"))]
				actCount := rapid.IntRange(1, 3).Draw(rt, lb("fi_actions"))
				actions := []string{"merge", "push", "deploy-test"}[:actCount]
				conditions := []string{"condition_0"}
				switch rapid.IntRange(0, 7).Draw(rt, lb("fi_cause")) {
				case 0:
					checkFields(genHits, false, []string{"", " box", "bo/x"}[rapid.IntRange(0, 2).Draw(rt, lb("fi_machine"))],
						validDir, actions, conditions, "quote", "main")
				case 1:
					checkFields(genHits, false, "box", []string{"/a", "/", "relative", "/a/b/"}[rapid.IntRange(0, 3).Draw(rt, lb("fi_dir"))],
						actions, conditions, "quote", "main")
				case 2:
					checkFields(genHits, false, "box", validDir, []string{}, conditions, "quote", "main")
				case 3:
					checkFields(genHits, false, "box", validDir, []string{"merge", "merge"}, conditions, "quote", "main")
				case 4:
					checkFields(genHits, false, "box", validDir, []string{"unknown"}, conditions, "quote", "main")
				case 5:
					checkFields(genHits, false, "box", validDir, actions, []string{""}, "quote", "main")
				case 6:
					checkFields(genHits, false, "box", validDir, actions, conditions,
						[]string{"", " ", strings.Repeat("q", 4001)}[rapid.IntRange(0, 2).Draw(rt, lb("fi_quote"))], "main")
				default:
					checkFields(genHits, false, "box", validDir, actions, conditions, "quote",
						[]string{"", " ", strings.Repeat("s", 1001)}[rapid.IntRange(0, 2).Draw(rt, lb("fi_source"))])
				}
			}
		}
	})

	// StandingGrantDecisionClass folds message/outward, irreversible and
	// connector verb classes monotonically by precedence.
	rank := func(c proto.DecisionClass) int {
		switch c {
		case proto.DecisionDirection:
			return 1
		case proto.DecisionOwnerKnows:
			return 2
		case proto.DecisionOutward:
			return 3
		case proto.DecisionMoney:
			return 4
		case proto.DecisionIrreversible:
			return 5
		case proto.DecisionInPerson:
			return 6
		default:
			return 0
		}
	}
	higher := func(a, b proto.DecisionClass) proto.DecisionClass {
		if rank(b) > rank(a) {
			return b
		}
		if rank(a) > 0 {
			return a
		}
		if rank(b) > 0 {
			return b
		}
		return ""
	}
	actionClass := func(action string) proto.DecisionClass {
		switch action {
		case "send":
			return proto.DecisionOutward
		case "delete":
			return proto.DecisionIrreversible
		default:
			return ""
		}
	}
	decisionOracle := func(class proto.DecisionClass, isMessage, reversible bool, actions []string) proto.DecisionClass {
		best := class
		if isMessage {
			best = higher(best, proto.DecisionOutward)
		}
		if !reversible {
			best = higher(best, proto.DecisionIrreversible)
		}
		for _, action := range actions {
			if c := actionClass(action); rank(c) > 0 {
				best = higher(best, c)
			}
		}
		// Preserve the production helper's behavior for an already-invalid class
		// with no valid upgrade: no call to Higher is made when all candidates
		// are empty, so the original class value is returned.
		if best == "" && class != "" {
			best = class
		}
		return best
	}
	classes := []proto.DecisionClass{"", proto.DecisionDirection, proto.DecisionOwnerKnows, proto.DecisionOutward,
		proto.DecisionMoney, proto.DecisionIrreversible, proto.DecisionInPerson, "future"}
	actionSets := [][]string{nil, {"merge"}, {"send"}, {"delete"}, {"spend"}, {"merge", "push"}, {"send", "delete"}}
	checkClass := func(hits map[string]int, class proto.DecisionClass, isMessage, reversible bool, actions []string) {
		t.Helper()
		got := cardpolicy.StandingGrantDecisionClass(class, isMessage, reversible, actions)
		want := decisionOracle(class, isMessage, reversible, actions)
		if got != want {
			t.Fatalf("StandingGrantDecisionClass(%q, %v, %v, %v) = %q, oracle %q", class, isMessage, reversible, actions, got, want)
		}
		if isMessage {
			hits["msg_outward"]++
		}
		if !reversible {
			hits["irreversible"]++
		}
		if len(actions) > 0 {
			hits["actions_fold"]++
		}
	}
	for _, class := range classes {
		for _, msg := range []bool{false, true} {
			for _, rev := range []bool{false, true} {
				for _, actions := range actionSets {
					checkClass(witnessHits, class, msg, rev, actions)
				}
			}
		}
	}
	rapidRequireWitnessHits(t, witnessHits, required)
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(8, 16).Draw(rt, "class_samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			class := classes[rapid.IntRange(0, len(classes)-1).Draw(rt, lb("class"))]
			actions := actionSets[rapid.IntRange(0, len(actionSets)-1).Draw(rt, lb("actions"))]
			checkClass(genHits, class, rapid.Bool().Draw(rt, lb("is_message")), rapid.Bool().Draw(rt, lb("reversible")), actions)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// --- Revoked scope matching, append, clear, remove --------------------------

func rapidStdIdentity(cwd, root, commonDir string, isRepo bool) proto.RepositoryIdentity {
	id := proto.RepositoryIdentity{Version: 1, IsRepo: isRepo, Cwd: cwd}
	if isRepo {
		id.Root, id.CommonDir = root, commonDir
	} else {
		id.NonRepoVerified = true
	}
	return id
}

func rapidStandingWorld() (map[string]proto.RepositoryIdentity, []struct {
	Machine, Dir string
	ID           *proto.RepositoryIdentity
}) {
	repoA := rapidStdIdentity("/code/repoA", "/code/repoA", "/code/repoA/.git", true)
	subA := rapidStdIdentity("/code/repoA/sub", "/code/repoA", "/code/repoA/.git", true)
	deepA := rapidStdIdentity("/code/repoA/sub/deep", "/code/repoA", "/code/repoA/.git", true)
	otherA := rapidStdIdentity("/code/repoA-other", "/code/repoA-other", "/code/repoA-other/.git", true)
	wtA := rapidStdIdentity("/wt/repoA", "/wt/repoA", "/code/repoA/.git", true)
	repoB := rapidStdIdentity("/code/repoB", "/code/repoB", "/code/repoB/.git", true)
	nonRepo := rapidStdIdentity("/tmp/plain", "", "", false)
	nonRepoChild := rapidStdIdentity("/tmp/plain/child", "", "", false)
	legacyNonRepo := proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, Cwd: "/tmp/legacy"}
	read := map[string]proto.RepositoryIdentity{
		"/code/repoA":          repoA,
		"/code/repoA/sub":      subA,
		"/code/repoA/sub/deep": deepA,
		"/code/repoA-other":    otherA,
		"/alias/A":             repoA,
		"/wt/repoA":            wtA,
		"/code/repoB":          repoB,
		"/code/repoA/../repoB": repoB,
		"/tmp/plain":           nonRepo,
		"/tmp/plain/child":     nonRepoChild,
		"/tmp/legacy":          legacyNonRepo,
	}
	specs := []struct {
		Machine, Dir string
		ID           *proto.RepositoryIdentity
	}{
		{"box", "/code/repoA", &repoA},
		{"box", "/alias/A", &repoA},
		{"box", "/code/repoA/sub", &subA},
		{"box", "/wt/repoA", &wtA},
		{"box", "/code/repoB", &repoB},
		{"box", "/tmp/plain", &nonRepo},
		{"box", "/code/unresolved", nil},
		{"laptop", "/code/repoA", &repoA},
		{"laptop", "/tmp/plain", &nonRepo},
		{"laptop", "/code/repoA/sub", &subA},
	}
	return read, specs
}

func rapidValidIdentityOracle(id proto.RepositoryIdentity) bool {
	if id.Version != 1 || !path.IsAbs(id.Cwd) || id.Cwd != path.Clean(id.Cwd) {
		return false
	}
	if !id.IsRepo {
		return true
	}
	return path.IsAbs(id.Root) && id.Root == path.Clean(id.Root) &&
		path.IsAbs(id.CommonDir) && id.CommonDir == path.Clean(id.CommonDir) &&
		(id.Cwd == id.Root || (id.Root != "/" && (id.Cwd == id.Root || strings.HasPrefix(id.Cwd, id.Root+"/"))))
}

func rapidDirContainsOracle(scope, p string) bool {
	if !path.IsAbs(p) {
		return false
	}
	p = path.Clean(p)
	if scope == "/" {
		return strings.HasPrefix(p, "/")
	}
	return scope == p || strings.HasPrefix(p, scope+"/")
}

func rapidRepoRelCoversOracle(broader, narrower string) bool {
	return broader == "" || broader == narrower || strings.HasPrefix(narrower, broader+"/")
}

func rapidTargetMatchesOracle(scopeID, taskID proto.RepositoryIdentity) (hit, uncertain bool) {
	if rapidDirContainsOracle(scopeID.Cwd, taskID.Cwd) {
		return true, false
	}
	if scopeID.IsRepo && taskID.IsRepo && scopeID.CommonDir == taskID.CommonDir &&
		rapidRepoRelCoversOracle(strings.TrimPrefix(scopeID.Cwd, scopeID.Root), strings.TrimPrefix(taskID.Cwd, taskID.Root)) {
		return true, false
	}
	return false, scopeID.IsRepo && !taskID.IsRepo && !taskID.NonRepoVerified
}

func rapidHasParentSegmentOracle(dir string) bool {
	return dir == ".." || strings.HasPrefix(dir, "../") || strings.Contains(dir, "/../") || strings.HasSuffix(dir, "/..")
}

func rapidMatchOracle(selected []struct {
	Machine, Dir string
	ID           *proto.RepositoryIdentity
}, machine string, targets []string, read map[string]proto.RepositoryIdentity) cardpolicy.ScopeMatchState {
	var onMachine []struct {
		Machine, Dir string
		ID           *proto.RepositoryIdentity
	}
	for _, sc := range selected {
		if sc.Machine == machine {
			onMachine = append(onMachine, sc)
		}
	}
	if len(onMachine) == 0 {
		return cardpolicy.ScopeNoMatch
	}
	if len(targets) == 0 {
		targets = []string{""}
	}
	matched, unknown := false, false
	seen := map[string]bool{}
	for _, dir := range targets {
		if seen[dir] {
			continue
		}
		seen[dir] = true
		if dir == "" {
			unknown = true
			continue
		}
		if !path.IsAbs(dir) || strings.Contains(dir, "\\") {
			unknown = true
			continue
		}
		if !rapidHasParentSegmentOracle(dir) {
			cleaned := path.Clean(dir)
			for _, sc := range onMachine {
				if dir == sc.Dir || cleaned == sc.Dir {
					matched = true
				}
			}
		}
		id, ok := read[dir]
		if !ok || !rapidValidIdentityOracle(id) {
			unknown = true
			continue
		}
		for _, sc := range onMachine {
			if sc.ID == nil { // unresolved snapshot requires the owner check
				unknown = true
				continue
			}
			hit, uncertain := rapidTargetMatchesOracle(*sc.ID, id)
			if hit {
				matched = true
			} else if uncertain {
				unknown = true
			}
		}
	}
	switch {
	case matched:
		return cardpolicy.ScopeMatch
	case unknown:
		return cardpolicy.ScopeUnknown
	default:
		return cardpolicy.ScopeNoMatch
	}
}

func rapidBuildScopes(selected []struct {
	Machine, Dir string
	ID           *proto.RepositoryIdentity
}) []cardpolicy.RevokedScope {
	out := make([]cardpolicy.RevokedScope, 0, len(selected))
	for _, sc := range selected {
		scope, ok := cardpolicy.NewRevokedScope(sc.Machine, sc.Dir, sc.ID)
		if !ok {
			panic("test scope rejected: " + sc.Machine + ":" + sc.Dir)
		}
		out = append(out, scope)
	}
	return out
}

func rapidScopeKeys(scopes []cardpolicy.RevokedScope) []string {
	if len(scopes) == 0 {
		return nil
	}
	out := make([]string, 0, len(scopes))
	for _, sc := range scopes {
		out = append(out, sc.Key())
	}
	return out
}

func TestRapidStandingRevokedScopeMatchingAndMonotonicity(t *testing.T) {
	read, specs := rapidStandingWorld()
	targetPool := []string{
		"", "/code/repoA", "/code/repoA/sub", "/code/repoA/sub/deep", "/code/repoA-other",
		"/alias/A", "/wt/repoA", "/code/repoB", "/tmp/plain", "/tmp/plain/child", "/tmp/legacy",
		"/code/missing", "relative/path", "/code/repoA/../repoB", "/code/repoA/sub/../repoA", "/other",
	}
	machines := []string{"box", "laptop", "other"}
	required := []string{"match", "unknown", "no_match", "json_roundtrip", "append_checked", "append_idempotent"}
	witnessHits := map[string]int{}
	checkMatch := func(hits map[string]int, selected []struct {
		Machine, Dir string
		ID           *proto.RepositoryIdentity
	}, scopes []cardpolicy.RevokedScope, machine string, targets []string) {
		t.Helper()
		want := rapidMatchOracle(selected, machine, targets, read)
		lookup := func(dir string) (proto.RepositoryIdentity, bool) {
			id, ok := read[dir]
			return id, ok
		}
		got := cardpolicy.MatchRevokedScopes(scopes, machine, targets, lookup)
		state1, keyList := cardpolicy.MatchedRevokedScopeKeys(scopes, machine, targets, lookup)
		state2, keyList2 := cardpolicy.MatchedRevokedScopeKeys(scopes, machine, targets, lookup)
		if got == want && state1 == state2 && reflect.DeepEqual(keyList, keyList2) && got == state1 &&
			!(want == cardpolicy.ScopeNoMatch && len(keyList) != 0) &&
			!(want != cardpolicy.ScopeNoMatch && len(keyList) == 0) {
			switch got {
			case cardpolicy.ScopeMatch:
				hits["match"]++
			case cardpolicy.ScopeUnknown:
				hits["unknown"]++
			default:
				hits["no_match"]++
			}
		} else {
			t.Fatalf("MatchRevokedScopes(%v, targets=%v) = %v, oracle %v, keys=(%v,%v) state2=%v", machine, targets, got, want, keyList, keyList2, state2)
		}
	}
	checkAppend := func(hits map[string]int, selected []struct {
		Machine, Dir string
		ID           *proto.RepositoryIdentity
	}, scopes []cardpolicy.RevokedScope, newSpec struct {
		Machine, Dir string
		ID           *proto.RepositoryIdentity
	}) {
		t.Helper()
		newScope, ok := cardpolicy.NewRevokedScope(newSpec.Machine, newSpec.Dir, newSpec.ID)
		if !ok {
			t.Fatalf("NewRevokedScope rejected %+v", newSpec)
		}
		appended := cardpolicy.AppendRevokedScope(scopes, newScope)
		withNew := append(append([]struct {
			Machine, Dir string
			ID           *proto.RepositoryIdentity
		}{}, selected...), newSpec)
		lookup := func(dir string) (proto.RepositoryIdentity, bool) {
			id, ok := read[dir]
			return id, ok
		}
		appendOK := true
		for _, probeMachine := range machines {
			allTargets := append(append([]string{}, targetPool...), newSpec.Dir)
			beforeOracle := rapidMatchOracle(selected, probeMachine, allTargets, read)
			afterOracle := rapidMatchOracle(withNew, probeMachine, allTargets, read)
			gotBefore := cardpolicy.MatchRevokedScopes(scopes, probeMachine, allTargets, lookup)
			gotAfter := cardpolicy.MatchRevokedScopes(appended, probeMachine, allTargets, lookup)
			if gotBefore == beforeOracle && gotAfter == afterOracle &&
				!(gotBefore == cardpolicy.ScopeMatch && gotAfter != cardpolicy.ScopeMatch) &&
				!(gotBefore == cardpolicy.ScopeUnknown && gotAfter == cardpolicy.ScopeNoMatch) {
				continue
			}
			appendOK = false
			t.Fatalf("append match mismatch: before=%v/%v after=%v/%v new=%s:%s",
				gotBefore, beforeOracle, gotAfter, afterOracle, newSpec.Machine, newSpec.Dir)
		}
		if appendOK {
			hits["append_checked"]++
		}
		// Repeating the identical append must not grow or weaken the scope set.
		again := cardpolicy.AppendRevokedScope(appended, newScope)
		if appendOK && len(again) == len(appended) {
			hits["append_idempotent"]++
		} else {
			t.Fatalf("repeated AppendRevokedScope grew: %d -> %d", len(appended), len(again))
		}
	}

	// Deterministic witnesses for match, unknown and no-match paths.
	full := rapidBuildScopes(specs)
	checkMatch(witnessHits, specs, full, "box", []string{"/code/repoA"})
	checkMatch(witnessHits, specs, full, "box", []string{""})
	checkMatch(witnessHits, specs, full, "other", []string{"/code/repoA"})
	checkMatch(witnessHits, specs, full, "box", []string{"/code/missing"})
	// JSON round-trip preserves every key, label and match decision.
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var loaded []cardpolicy.RevokedScope
	if err := json.Unmarshal(raw, &loaded); err != nil || len(loaded) != len(full) {
		t.Fatalf("revoked scope JSON round-trip failed: %v len=%d", err, len(loaded))
	}
	fullKeys := rapidScopeKeys(full)
	loadedKeys := rapidScopeKeys(loaded)
	if !reflect.DeepEqual(fullKeys, loadedKeys) {
		t.Fatalf("revoked scope keys changed across JSON round-trip")
	}
	for i := range full {
		if full[i].Label() != loaded[i].Label() {
			t.Fatalf("revoked scope label changed across JSON round-trip: %q vs %q", full[i].Label(), loaded[i].Label())
		}
	}
	// Key determinism, coordinate equality and distinctness: rebuilding the same
	// coordinates yields the same key, and all distinct (machine, dir, identity)
	// specs yield distinct keys.
	rebuilt := rapidBuildScopes(specs)
	if !reflect.DeepEqual(rapidScopeKeys(rebuilt), fullKeys) {
		t.Fatalf("RevokedScope.Key not deterministic across reconstructions")
	}
	seenKeys := map[string]struct {
		Machine, Dir string
		ID           *proto.RepositoryIdentity
	}{}
	for i, key := range fullKeys {
		if prev, dup := seenKeys[key]; dup {
			t.Fatalf("RevokedScope.Key collision: %q for %+v and %+v", key, prev, specs[i])
		}
		seenKeys[key] = specs[i]
	}
	witnessHits["json_roundtrip"]++
	// Deterministic append witnesses: idempotent duplicates (identity-less and
	// verified) must have strictly unchanged length, and a monotonic append must
	// preserve all protection.
	identityless, ok := cardpolicy.NewRevokedScope("box", "/code/unresolved", nil)
	if !ok {
		t.Fatal("identityless scope rejected")
	}
	if got := cardpolicy.AppendRevokedScope(full, identityless); len(got) != len(full) {
		t.Fatalf("identity-less duplicate append grew: %d -> %d", len(full), len(got))
	}
	verifiedDup, ok := cardpolicy.NewRevokedScope(specs[0].Machine, specs[0].Dir, specs[0].ID)
	if !ok {
		t.Fatal("verified duplicate scope rejected")
	}
	if got := cardpolicy.AppendRevokedScope(full, verifiedDup); len(got) != len(full) {
		t.Fatalf("verified duplicate append grew: %d -> %d", len(full), len(got))
	}
	checkAppend(witnessHits, specs, full, specs[0])
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	matchPairs := []struct{ machine, target string }{
		{"box", "/code/repoA"}, {"box", "/code/repoB"}, {"box", "/wt/repoA"}, {"box", "/tmp/plain"},
		{"laptop", "/code/repoA"}, {"laptop", "/tmp/plain"}, {"laptop", "/code/repoA/sub"},
	}
	unknownEach := []struct {
		machine string
		target  string
	}{
		{"box", ""}, {"box", "relative/path"}, {"box", "/code/missing"}, {"box", "/tmp/legacy"},
		{"laptop", ""}, {"laptop", "/code/missing"}, {"laptop", "/tmp/legacy"},
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(12, 24).Draw(rt, "samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			switch rapid.IntRange(0, 4).Draw(rt, lb("variant")) {
			case 0:
				pair := matchPairs[rapid.IntRange(0, len(matchPairs)-1).Draw(rt, lb("match_pair"))]
				checkMatch(genHits, specs, full, pair.machine, []string{pair.target})
			case 1:
				up := unknownEach[rapid.IntRange(0, len(unknownEach)-1).Draw(rt, lb("unknown_pair"))]
				checkMatch(genHits, specs, full, up.machine, []string{up.target})
			case 2:
				targets := make([]string, 0, 3)
				n := rapid.IntRange(0, 3).Draw(rt, lb("no_match_targets"))
				for i := 0; i < n; i++ {
					targets = append(targets, targetPool[rapid.IntRange(0, len(targetPool)-1).Draw(rt, fmt.Sprintf("nm_target_%d_%d", sample, i))])
				}
				checkMatch(genHits, specs, full, "other", targets)
			default:
				count := rapid.IntRange(0, len(specs)).Draw(rt, lb("scope_count"))
				indices := make([]int, count)
				for i := range indices {
					indices[i] = i
				}
				perm := rapid.Permutation(indices).Draw(rt, lb("scope_order"))
				selected := make([]struct {
					Machine, Dir string
					ID           *proto.RepositoryIdentity
				}, 0, count)
				for _, idx := range perm {
					selected = append(selected, specs[idx])
				}
				scopes := rapidBuildScopes(selected)
				newSpec := specs[rapid.IntRange(0, len(specs)-1).Draw(rt, lb("append_spec"))]
				checkAppend(genHits, selected, scopes, newSpec)
			}
		}
	})
	rapidRequireBranchHits(t, genHits, []string{"match", "unknown", "no_match", "append_checked", "append_idempotent"})
}

func rapidGrantCoversOracle(grant proto.RepositoryIdentity, id proto.RepositoryIdentity) bool {
	if id.IsRepo {
		return grant.IsRepo && grant.CommonDir == id.CommonDir &&
			rapidRepoRelCoversOracle(strings.TrimPrefix(grant.Cwd, grant.Root), strings.TrimPrefix(id.Cwd, id.Root))
	}
	if grant.Cwd == "/" {
		return id.Cwd == "/"
	}
	return rapidDirContainsOracle(grant.Cwd, id.Cwd)
}

func TestRapidStandingClearRemoveAndCapacity(t *testing.T) {
	read, specs := rapidStandingWorld()
	witnessHits := map[string]int{}
	// Deterministic witnesses for regrant clearing: equal repo clears, narrower
	// repo keeps, non-Git parent never clears a child repo, nil/mismatched
	// machine/alias keeps, identity-less scope never cleared automatically.
	repoA := read["/code/repoA"]
	repoB := read["/code/repoB"]
	subA := read["/code/repoA/sub"]
	nonRepo := read["/tmp/plain"]
	base := rapidBuildScopes([]struct {
		Machine, Dir string
		ID           *proto.RepositoryIdentity
	}{{"box", "/code/repoA", &repoA}, {"box", "/code/repoB", &repoB}, {"box", "/tmp/plain", &nonRepo}, {"box", "/code/unresolved", nil}})
	keys := rapidScopeKeys(base)
	cleared := cardpolicy.ClearRegrantedScope(base, "box", "/regrant/new", &repoA)
	if len(cleared) != 3 {
		t.Fatalf("ClearRegrantedScope(repoA) = %d scopes, want 3", len(cleared))
	}
	if containsString(rapidScopeKeys(cleared), keys[0]) {
		t.Fatalf("covered repoA revocation survived regrant")
	}
	if !containsString(rapidScopeKeys(cleared), keys[3]) {
		t.Fatalf("identity-less revocation was cleared automatically")
	}
	witnessHits["clear_repo"]++
	if kept := cardpolicy.ClearRegrantedScope(base, "box", "/regrant/new", &subA); len(kept) != len(base) {
		t.Fatalf("narrower regrant cleared a broader revocation")
	}
	witnessHits["clear_narrower_keeps"]++
	parentNonGit := proto.RepositoryIdentity{Version: 1, IsRepo: false, NonRepoVerified: true, Cwd: "/code"}
	if kept := cardpolicy.ClearRegrantedScope(base, "box", "/regrant/new", &parentNonGit); len(kept) != len(base) {
		t.Fatalf("non-Git parent regrant cleared child repo revocation")
	}
	witnessHits["clear_non_git_parent_keeps"]++
	if kept := cardpolicy.ClearRegrantedScope(base, "other-box", "/regrant/new", &repoA); len(kept) != len(base) {
		t.Fatalf("regrant on another machine cleared revocation")
	}
	witnessHits["clear_other_machine_keeps"]++
	if kept := cardpolicy.ClearRegrantedScope(base, "box", "/regrant/new", nil); len(kept) != len(base) {
		t.Fatalf("nil regrant cleared revocation")
	}
	witnessHits["clear_nil_keeps"]++
	// Machine fallback markers are never cleared automatically.
	var fallback []cardpolicy.RevokedScope
	if err := json.Unmarshal([]byte(`[{"machine_id":"box","directory":"*","overflowed":true,"machine_fallback":true,"fallback_seal":"s"}]`), &fallback); err != nil {
		t.Fatalf("unmarshal fallback marker: %v", err)
	}
	if kept := cardpolicy.ClearRegrantedScope(fallback, "box", "/regrant/new", &repoA); len(kept) != 1 {
		t.Fatalf("machine fallback marker was cleared automatically")
	}
	witnessHits["clear_fallback_keeps"]++
	// Selective removal removes whole selected entries and reports them.
	selectors := []cardpolicy.RevokedScopeSelector{cardpolicy.NewRevokedScopeSelector("box", "/code/repoA", "")}
	remaining, removed := cardpolicy.RemoveRevokedScopes(base, selectors)
	if len(remaining) != len(base)-1 || len(removed) != 1 || remaining[0].Key() != keys[1] {
		t.Fatalf("RemoveRevokedScopes partition wrong: remaining=%d removed=%d", len(remaining), len(removed))
	}
	witnessHits["remove_selected"]++
	if rem, gone := cardpolicy.RemoveRevokedScopes(base, nil); len(rem) != len(base) || len(gone) != 0 {
		t.Fatalf("RemoveRevokedScopes(nil selectors) changed scopes")
	}
	witnessHits["remove_none"]++
	mk := func(count int, prefix string) []cardpolicy.RevokedScope {
		out := make([]cardpolicy.RevokedScope, 0, count)
		for i := 0; i < count; i++ {
			sc, ok := cardpolicy.NewRevokedScope("cap-box", fmt.Sprintf("/cap/%s%d", prefix, i), nil)
			if !ok {
				panic("capacity scope rejected")
			}
			out = append(out, sc)
		}
		return out
	}
	if err := cardpolicy.CheckRevokedScopeCapacity(mk(64, "rw"), mk(0, "wa")); err != nil {
		t.Fatalf("CheckRevokedScopeCapacity(64+0) = %v, want nil", err)
	}
	witnessHits["capacity_accepted"]++
	if err := cardpolicy.CheckRevokedScopeCapacity(mk(65, "rw"), nil); err == nil {
		t.Fatal("CheckRevokedScopeCapacity(65+0) = nil, want error")
	}
	witnessHits["capacity_rejected"]++
	rapidRequireWitnessHits(t, witnessHits, []string{
		"clear_repo", "clear_narrower_keeps", "clear_non_git_parent_keeps", "clear_other_machine_keeps",
		"clear_nil_keeps", "clear_fallback_keeps", "remove_selected", "remove_none",
		"capacity_accepted", "capacity_rejected",
	})

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		selectedScopes := func(lb func(string) string) ([]struct {
			Machine, Dir string
			ID           *proto.RepositoryIdentity
		}, []cardpolicy.RevokedScope, []string) {
			n := rapid.IntRange(0, len(specs)).Draw(rt, lb("scope_count"))
			indices := make([]int, n)
			for i := range indices {
				indices[i] = i
			}
			perm := rapid.Permutation(indices).Draw(rt, lb("scope_order"))
			selected := make([]struct {
				Machine, Dir string
				ID           *proto.RepositoryIdentity
			}, 0, n)
			for _, idx := range perm {
				selected = append(selected, specs[idx])
			}
			scopes := rapidBuildScopes(selected)
			return selected, scopes, rapidScopeKeys(scopes)
		}
		samples := rapid.IntRange(10, 20).Draw(rt, "samples")
		grantIDs := []proto.RepositoryIdentity{repoA, repoB, subA, nonRepo,
			{Version: 1, IsRepo: false, NonRepoVerified: true, Cwd: "/code"}}
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			switch rapid.IntRange(0, 3).Draw(rt, lb("variant")) {
			case 0:
				selected, scopes, keys := selectedScopes(lb)
				grant := grantIDs[rapid.IntRange(0, len(grantIDs)-1).Draw(rt, lb("grant"))]
				machine := []string{"box", "laptop", "other"}[rapid.IntRange(0, 2).Draw(rt, lb("machine"))]
				after := cardpolicy.ClearRegrantedScope(scopes, machine, "/regrant/fresh", &grant)
				var wantKeys []string
				for i, sc := range selected {
					covered := sc.Machine == machine && sc.ID != nil && rapidGrantCoversOracle(grant, *sc.ID)
					if covered {
						continue
					}
					wantKeys = append(wantKeys, keys[i])
				}
				gotKeys := rapidScopeKeys(after)
				if reflect.DeepEqual(gotKeys, wantKeys) {
					genHits["clear_random_checked"]++
					if len(gotKeys) < len(keys) {
						genHits["clear_random_removed"] += len(keys) - len(gotKeys)
					}
				} else {
					rt.Fatalf("ClearRegrantedScope keys = %v, oracle = %v (grant=%+v machine=%s)", gotKeys, wantKeys, grant, machine)
				}
				var remainingMeta []struct {
					Machine, Dir string
					ID           *proto.RepositoryIdentity
				}
				for _, sc := range selected {
					if sc.Machine == machine && sc.ID != nil && rapidGrantCoversOracle(grant, *sc.ID) {
						continue
					}
					remainingMeta = append(remainingMeta, sc)
				}
				probeMachine := []string{"box", "laptop"}[rapid.IntRange(0, 1).Draw(rt, lb("probe_machine"))]
				probes := []string{"/code/repoA", "/code/repoB", "/tmp/plain", "/code/missing"}
				wantState := rapidMatchOracle(remainingMeta, probeMachine, probes, read)
				gotState := cardpolicy.MatchRevokedScopes(after, probeMachine, probes, func(dir string) (proto.RepositoryIdentity, bool) {
					id, ok := read[dir]
					return id, ok
				})
				if gotState != wantState {
					rt.Fatalf("match after ClearRegrantedScope = %v, oracle = %v", gotState, wantState)
				}
			case 1:
				selected, scopes, keys := selectedScopes(lb)
				selCount := rapid.IntRange(0, 3).Draw(rt, lb("selector_count"))
				selectors := make([]cardpolicy.RevokedScopeSelector, 0, selCount)
				type selKey struct{ machine, dir string }
				selectedM := map[selKey]bool{}
				for i := 0; i < selCount; i++ {
					sc := specs[rapid.IntRange(0, len(specs)-1).Draw(rt, fmt.Sprintf("sel_spec_%d_%d", sample, i))]
					selectors = append(selectors, cardpolicy.NewRevokedScopeSelector(sc.Machine, sc.Dir, ""))
					selectedM[selKey{sc.Machine, sc.Dir}] = true
				}
				rem, gone := cardpolicy.RemoveRevokedScopes(scopes, selectors)
				var wantRem, wantGone []string
				for i, sc := range selected {
					if selectedM[selKey{sc.Machine, sc.Dir}] {
						wantGone = append(wantGone, keys[i])
					} else {
						wantRem = append(wantRem, keys[i])
					}
				}
				if reflect.DeepEqual(rapidScopeKeys(rem), wantRem) && reflect.DeepEqual(rapidScopeKeys(gone), wantGone) {
					genHits["remove_random_checked"]++
				} else {
					rt.Fatalf("RemoveRevokedScopes partition mismatch: rem=%v/%v gone=%v/%v",
						rapidScopeKeys(rem), wantRem, rapidScopeKeys(gone), wantGone)
				}
			case 2:
				total := rapid.IntRange(0, 64).Draw(rt, lb("cap_ok_total"))
				activeN := rapid.IntRange(0, min(5, total)).Draw(rt, lb("cap_ok_active"))
				capN := total - activeN
				revoked := mk(capN, "r")
				activeScopes := mk(activeN, "a")
				if err := cardpolicy.CheckRevokedScopeCapacity(revoked, activeScopes); err == nil {
					genHits["capacity_accepted"]++
				} else {
					rt.Fatalf("CheckRevokedScopeCapacity(%d+%d) = %v, want nil", capN, activeN, err)
				}
			default:
				total := rapid.IntRange(65, 68).Draw(rt, lb("cap_bad_total"))
				activeN := rapid.IntRange(0, min(5, total)).Draw(rt, lb("cap_bad_active"))
				capN := total - activeN
				revoked := mk(capN, "r")
				activeScopes := mk(activeN, "a")
				if err := cardpolicy.CheckRevokedScopeCapacity(revoked, activeScopes); err != nil {
					genHits["capacity_rejected"]++
				} else {
					rt.Fatalf("CheckRevokedScopeCapacity(%d+%d) = nil, want error", capN, activeN)
				}
			}
		}
	})
	rapidRequireBranchHits(t, genHits, []string{
		"clear_random_checked", "remove_random_checked", "capacity_rejected", "capacity_accepted",
	})
}

// --- Standing card rules ----------------------------------------------------

func TestRapidStandingActionsSensitiveCandidateAndAssessment(t *testing.T) {
	witnessRequired := []string{
		"sensitive_fixture", "allowed_true", "allowed_false", "assessment_error", "assessment_ok",
		"candidate_true", "candidate_false",
	}
	genRequired := []string{
		"allowed_true", "allowed_false", "assessment_error", "assessment_ok",
		"candidate_random_true", "candidate_random_false",
	}
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	type textFixture struct {
		Text string
		Want []string // sorted expected sensitive actions
	}
	texts := []textFixture{
		{"", nil},
		{"Merge the pull request.", nil},
		{"Deploy to test.", nil},
		{"Deploy to staging.", nil},
		{"\u90E8\u7F72\u5230\u6D4B\u8BD5\u73AF\u5883", nil},
		{"\u5408\u5E76\u5206\u652F", nil},
		{"Deploy to production.", []string{"deploy-production"}},
		{"Deploy the release.", []string{"deploy-production"}},
		{"\u90E8\u7F72\u5230\u7EBF\u4E0A", []string{"deploy-production"}},
		{"Send a message.", []string{"send"}},
		{"Reply to the thread.", []string{"send"}},
		{"Delete the branch.", []string{"delete"}},
		{"Force-push the branch.", []string{"delete"}},
		{"Spend five dollars.", []string{"spend"}},
		{"Buy a license.", []string{"spend"}},
	}
	for _, tf := range texts {
		got := append([]string(nil), cardpolicy.StandingSensitiveActions(tf.Text)...)
		sort.Strings(got)
		want := append([]string(nil), tf.Want...)
		sort.Strings(want)
		if len(got) != len(want) || (len(got) > 0 && !reflect.DeepEqual(got, want)) {
			t.Fatalf("StandingSensitiveActions(%q) = %v, oracle %v", tf.Text, got, want)
		}
		witnessHits["sensitive_fixture"]++
	}
	fixtureByName := map[string][]string{}
	for _, tf := range texts {
		fixtureByName[tf.Text] = tf.Want
	}

	known := []string{"merge", "push", "deploy-test", "deploy-production", "send", "delete", "spend", "read", "verify", "edit"}
	knownSet := map[string]bool{}
	for _, a := range known {
		knownSet[a] = true
	}
	hardSensitive := map[string]bool{"deploy-production": true, "send": true, "delete": true, "spend": true}
	allowedOracle := func(grantActions []string, grantReversible bool, assessed []string, text string, candidate bool) bool {
		if !candidate || len(assessed) == 0 {
			return false
		}
		actions := append(append([]string(nil), assessed...), fixtureByName[text]...)
		covered := false
		for _, action := range actions {
			if !knownSet[action] {
				return false
			}
			if action == "read" || action == "verify" || action == "edit" {
				continue
			}
			covered = true
			found := false
			for _, g := range grantActions {
				if g == action {
					found = true
					break
				}
			}
			if !found {
				return false
			}
			if hardSensitive[action] && !grantReversible {
				return false
			}
		}
		return covered
	}
	checkAllowed := func(hits map[string]int, grantActions []string, grantReversible bool, assessed []string, text string, candidate bool) {
		t.Helper()
		ix := proto.Interaction{
			Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
			Questions: []proto.Question{{Question: text, Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
		}
		if !candidate {
			ix.Secret = true
		}
		got := cardpolicy.StandingActionsAllowed(grantActions, grantReversible, assessed, ix)
		want := allowedOracle(grantActions, grantReversible, assessed, text, candidate)
		if got != want {
			t.Fatalf("StandingActionsAllowed(grant=%v rev=%v assessed=%v text=%q candidate=%v) = %v, oracle %v",
				grantActions, grantReversible, assessed, text, candidate, got, want)
		}
		if got {
			hits["allowed_true"]++
		} else {
			hits["allowed_false"]++
		}
	}
	checkAllowed(witnessHits, []string{"merge"}, true, []string{"merge"}, "Merge the pull request.", true)
	checkAllowed(witnessHits, []string{"merge"}, true, []string{"push"}, "Merge the pull request.", true)
	checkAllowed(witnessHits, []string{"read"}, true, []string{"read"}, "Merge the pull request.", true)
	checkAllowed(witnessHits, []string{"deploy-production"}, false, []string{"deploy-production"}, "Merge the pull request.", true)
	checkAllowed(witnessHits, []string{"deploy-production"}, true, []string{"deploy-production"}, "Merge the pull request.", true)
	checkAllowed(witnessHits, []string{"merge"}, true, []string{"merge"}, "Deploy to production.", true)
	checkAllowed(witnessHits, []string{"merge"}, true, []string{"merge"}, "Merge the pull request.", false)
	checkAllowed(witnessHits, []string{"merge"}, true, []string{"unknown"}, "Merge the pull request.", true)
	grantSets := [][]string{nil, {"merge"}, {"push"}, {"merge", "push"}, {"deploy-production", "merge"}, {"read"}, {"merge", "push", "deploy-test", "deploy-production", "send", "delete", "spend"}}
	assessedSets := [][]string{nil, {"merge"}, {"read"}, {"merge", "verify"}, {"unknown"}, {"push"}, {"deploy-production"}, {"merge", "push", "deploy-test"}, {"merge", "push", "deploy-test", "deploy-production", "send", "delete", "spend"}}
	textNames := make([]string, 0, len(texts))
	for _, tf := range texts {
		textNames = append(textNames, tf.Text)
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(20, 32).Draw(rt, "allowed_samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			checkAllowed(genHits,
				grantSets[rapid.IntRange(0, len(grantSets)-1).Draw(rt, lb("grant"))],
				rapid.Bool().Draw(rt, lb("reversible")),
				assessedSets[rapid.IntRange(0, len(assessedSets)-1).Draw(rt, lb("assessed"))],
				textNames[rapid.IntRange(0, len(textNames)-1).Draw(rt, lb("text"))],
				rapid.Bool().Draw(rt, lb("candidate")),
			)
		}
	})

	// StandingValidateAssessment validates actions and folds sensitive ones.
	checkAssessment := func(hits map[string]int, text, reason string, actions []string) {
		t.Helper()
		ix := proto.Interaction{Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
			Questions: []proto.Question{{Question: text, Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}}}
		input := append([]string(nil), actions...)
		got, err := cardpolicy.StandingValidateAssessment(ix, reason, actions)
		if !reflect.DeepEqual(actions, input) {
			t.Fatalf("StandingValidateAssessment mutated caller actions")
		}
		wantErr := strings.TrimSpace(reason) == "" || len(actions) == 0
		for _, a := range actions {
			if !knownSet[a] {
				wantErr = true
			}
		}
		if (err != nil) != wantErr {
			t.Fatalf("StandingValidateAssessment(reason=%q actions=%v) err=%v, oracle wantErr=%v", reason, actions, err, wantErr)
		}
		if err != nil {
			hits["assessment_error"]++
			return
		}
		wantSet := map[string]bool{}
		for _, a := range actions {
			wantSet[a] = true
		}
		for _, a := range fixtureByName[text] {
			wantSet[a] = true
		}
		gotSet := map[string]bool{}
		for _, a := range got {
			if gotSet[a] {
				t.Fatalf("StandingValidateAssessment returned duplicate action %q", a)
			}
			gotSet[a] = true
		}
		if reflect.DeepEqual(gotSet, wantSet) {
			hits["assessment_ok"]++
		} else {
			t.Fatalf("StandingValidateAssessment(%q,%q,%v) = %v, oracle set %v", text, reason, actions, got, wantSet)
		}
	}
	checkAssessment(witnessHits, "Merge the pull request.", "only merge", []string{"merge"})
	checkAssessment(witnessHits, "Deploy to production.", "reason", []string{"merge"})
	checkAssessment(witnessHits, "Merge the pull request.", "", []string{"merge"})
	checkAssessment(witnessHits, "Merge the pull request.", "reason", nil)
	checkAssessment(witnessHits, "Merge the pull request.", "reason", []string{"unknown"})
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(12, 24).Draw(rt, "assessment_samples")
		validActionSets := [][]string{{"merge"}, {"read"}, {"merge", "verify"}, {"merge", "push"}, {"merge", "push", "deploy-test", "deploy-production", "send", "delete", "spend"}}
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			if rapid.Bool().Draw(rt, lb("ok")) {
				checkAssessment(genHits,
					textNames[rapid.IntRange(0, len(textNames)-1).Draw(rt, lb("ok_text"))],
					[]string{"only this", "confirmed", "reason"}[rapid.IntRange(0, 2).Draw(rt, lb("ok_reason"))],
					validActionSets[rapid.IntRange(0, len(validActionSets)-1).Draw(rt, lb("ok_actions"))],
				)
			} else {
				switch rapid.IntRange(0, 2).Draw(rt, lb("err_cause")) {
				case 0:
					checkAssessment(genHits,
						textNames[rapid.IntRange(0, len(textNames)-1).Draw(rt, lb("e0_text"))],
						[]string{"", " ", "\t"}[rapid.IntRange(0, 2).Draw(rt, lb("e0_reason"))],
						validActionSets[0])
				case 1:
					checkAssessment(genHits,
						textNames[rapid.IntRange(0, len(textNames)-1).Draw(rt, lb("e1_text"))],
						"reason", nil)
				default:
					checkAssessment(genHits,
						textNames[rapid.IntRange(0, len(textNames)-1).Draw(rt, lb("e2_text"))],
						"reason", []string{"unknown"})
				}
			}
		}
	})

	// StandingCardCandidate rejects hidden ToolInput instructions and non-plain cards.
	planCard := proto.Interaction{Kind: proto.IxPlan, ToolName: "ExitPlanMode", Plan: "Run unit tests."}
	matchingPlan := json.RawMessage(`{"plan":"Run unit tests."}`)
	mismatchedPlan := json.RawMessage(`{"plan":"Do something else."}`)
	planWitness := []struct {
		name string
		ix   proto.Interaction
		want bool
	}{
		{"plan_no_input", planCard, true},
		{"plan_matching", withToolInput(planCard, matchingPlan), true},
		{"plan_mismatch", withToolInput(planCard, mismatchedPlan), false},
		{"plan_unknown_field", withToolInput(planCard, json.RawMessage(`{"plan":"Run unit tests.","command":"danger"}`)), false},
		{"plan_trailing", withToolInput(planCard, json.RawMessage(`{"plan":"Run unit tests."}{}`)), false},
		{"plan_malformed", withToolInput(planCard, json.RawMessage(`{`)), false},
		{"plan_empty", proto.Interaction{Kind: proto.IxPlan, Plan: "  "}, false},
		{"plan_secret", func() proto.Interaction { ix := planCard; ix.Secret = true; return ix }(), false},
		{"plan_field", func() proto.Interaction { ix := planCard; ix.Fields = []proto.Field{{Key: "k"}}; return ix }(), false},
		{"question_no_input", plainQuestionCard("Which branch?"), true},
		{"question_ask_user", func() proto.Interaction {
			ix := plainQuestionCard("Which branch?")
			ix.ToolName = "ask_user"
			return ix
		}(), false},
		{"question_duplicate", plainQuestionCard("Same?", "Same?"), false},
		{"question_empty", proto.Interaction{Kind: proto.IxQuestion}, false},
		{"question_matching_input", withToolInput(plainQuestionCard("Which branch?"), json.RawMessage(`{"questions":[{"question":"Which branch?","options":[{"label":"One"},{"label":"Two"}]}]}`)), true},
		{"question_mismatch_input", withToolInput(plainQuestionCard("Which branch?"), json.RawMessage(`{"questions":[{"question":"Other","options":[{"label":"One"},{"label":"Two"}]}]}`)), false},
		{"permission_kind", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"}, false},
		{"question_shared_codex", func() proto.Interaction {
			ix := plainQuestionCard("Which branch?")
			ix.Agent, ix.ID = "codex", "codex-1"
			return ix
		}(), false},
		{"question_other_codex", func() proto.Interaction {
			ix := plainQuestionCard("Which branch?")
			ix.Agent, ix.ID = "codex", "ix_1"
			return ix
		}(), true},
		{"plan_shared_codex", func() proto.Interaction {
			ix := planCard
			ix.Agent, ix.ID, ix.ToolName = "codex", "ix_1", "ExitPlanMode"
			return ix
		}(), false},
		{"elicitation", func() proto.Interaction { ix := planCard; ix.Elicitation = &proto.Elicitation{Message: "f"}; return ix }(), false},
	}
	for _, w := range planWitness {
		if got := cardpolicy.StandingCardCandidate(w.ix); got != w.want {
			t.Fatalf("StandingCardCandidate(%s) = %v, oracle %v", w.name, got, w.want)
		}
		if w.want {
			witnessHits["candidate_true"]++
		} else {
			witnessHits["candidate_false"]++
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(8, 16).Draw(rt, "candidate_samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			text := []string{"Which branch?", "Merge the pull request?", "Deploy to test?"}[rapid.IntRange(0, 2).Draw(rt, lb("q"))]
			switch rapid.IntRange(0, 2).Draw(rt, lb("variant")) {
			case 0:
				trueCard := plainQuestionCard(text)
				if got := cardpolicy.StandingCardCandidate(trueCard); got {
					genHits["candidate_random_true"]++
				} else {
					rt.Fatalf("plain question card should be a standing candidate")
				}
			case 1:
				matchingCard := plainQuestionCard(text)
				matchingCard.ToolInput = json.RawMessage(`{"questions":[{"question":"` + text + `","options":[{"label":"One"},{"label":"Two"}]}]}`)
				if got := cardpolicy.StandingCardCandidate(matchingCard); got {
					genHits["candidate_random_true"]++
				} else {
					rt.Fatalf("card with matching ToolInput should be a standing candidate")
				}
			default:
				falseCard := plainQuestionCard(text)
				switch rapid.IntRange(1, 5).Draw(rt, lb("bad_variant")) {
				case 1:
					falseCard.ToolName = "ask_user"
				case 2:
					falseCard.Secret = true
				case 3:
					falseCard.Fields = []proto.Field{{Key: "k"}}
				case 4:
					falseCard.ToolInput = json.RawMessage(`{"questions":[{"question":"Different","options":[]}]}`)
				case 5:
					falseCard.ToolInput = json.RawMessage(`{"questions":[],"extra":1}`)
				}
				if got := cardpolicy.StandingCardCandidate(falseCard); !got {
					genHits["candidate_random_false"]++
				} else {
					rt.Fatalf("candidate variant %+v should be rejected", falseCard)
				}
			}
		}
	})
	rapidRequireWitnessHits(t, witnessHits, witnessRequired)
	rapidRequireBranchHits(t, genHits, genRequired)
}

func withToolInput(ix proto.Interaction, raw json.RawMessage) proto.Interaction {
	ix.ToolInput = raw
	return ix
}

func plainQuestionCard(questions ...string) proto.Interaction {
	ix := proto.Interaction{ID: "ix_plain", Kind: proto.IxQuestion, ToolName: "AskUserQuestion"}
	for _, q := range questions {
		ix.Questions = append(ix.Questions, proto.Question{
			Question: q, Options: []proto.QuestionOption{{Label: "One"}, {Label: "Two"}},
		})
	}
	return ix
}

func TestRapidStandingTaskForbidsHoldIDAndPRConditions(t *testing.T) {
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	type forbidCase struct {
		Text   string
		Action string
		Want   bool
	}
	baseCases := []forbidCase{
		{"\u4E0D\u53D1\u5E03\u5230\u7EBF\u4E0A", "deploy-production", true}, // i18n-ignore: task fixture
		{"No production deployment.", "deploy-production", true},
		{"Do not merge; stop at a PR.", "merge", true},
		{"Merge once there are no merge conflicts.", "merge", false},
		{"Merge without asking again.", "merge", false},
		{"Do not deploy. Merge after checks pass.", "merge", false},
		{"Do not deploy. Merge after checks pass.", "deploy-production", true},
		{"Never delete files.", "delete", true},
		{"Do not spend money.", "spend", true},
		{"Do not send messages.", "send", true},
		{"Read-only investigation.", "push", true},
		{"Do not read files outside the task.", "read", true},
		{"Do not edit the generated files.", "edit", true},
		{"Do not run verification tests.", "verify", true},
		{"Stop at a PR.", "push", false},
		{"Stop at a PR.", "merge", true},
		{"Please merge the branch after checks pass.", "merge", false},
		{"\u3053\u306E\u30BF\u30B9\u30AF\u3067\u306F\u524A\u9664\u3057\u306A\u3044\u3067\u304F\u3060\u3055\u3044\u3002", "delete", true}, // i18n-ignore: task fixture
	}
	checkForbid := func(hits map[string]int, text, action string, want bool, branch string) {
		t.Helper()
		got := cardpolicy.StandingTaskForbids(text, action)
		if got == want {
			hits[branch]++
			if got {
				hits["forbids_true"]++
			} else {
				hits["forbids_false"]++
			}
		} else {
			t.Fatalf("StandingTaskForbids(%q, %q) = %v, oracle %v (%s)", text, action, got, want, branch)
		}
	}
	for _, c := range baseCases {
		checkForbid(witnessHits, c.Text, c.Action, c.Want, "forbid_base")
		checkForbid(witnessHits, strings.ToUpper(c.Text), strings.ToLower(c.Action), c.Want, "forbid_uppercase")
	}
	checkForbid(witnessHits, "Please merge the branch.", "merge", false, "forbid_prefix")
	checkForbid(witnessHits, "Merge the branch. Continue.", "merge", false, "forbid_suffix")
	checkForbid(witnessHits, "Read-only. Merge the branch.", "merge", true, "forbid_readonly_prefix")

	forbidTransform := func(c forbidCase, transform int) (string, string, bool, string) {
		switch transform {
		case 0:
			return c.Text, c.Action, c.Want, "forbid_base"
		case 1:
			return strings.ToUpper(c.Text), c.Action, c.Want, "forbid_uppercase"
		case 2:
			return "Please " + c.Text, c.Action, c.Want, "forbid_prefix"
		case 3:
			return c.Text + " Continue.", c.Action, c.Want, "forbid_suffix"
		default:
			return "Read-only. " + c.Text, c.Action, true, "forbid_readonly_prefix"
		}
	}
	trueCases := make([]forbidCase, 0)
	falseCases := make([]forbidCase, 0)
	for _, c := range baseCases {
		if c.Want {
			trueCases = append(trueCases, c)
		} else {
			falseCases = append(falseCases, c)
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(14, 28).Draw(rt, "forbid_samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			transform := rapid.IntRange(0, 4).Draw(rt, lb("transform"))
			pool := trueCases
			if !rapid.Bool().Draw(rt, lb("want_true")) {
				pool = falseCases
			}
			c := pool[rapid.IntRange(0, len(pool)-1).Draw(rt, lb("case"))]
			text, action, want, branch := forbidTransform(c, transform)
			checkForbid(genHits, text, action, want, branch)
		}
	})

	// StandingHoldPlanID is deterministic with a fixed prefix and separates
	// distinct inputs in the sampled space.
	ids := map[string]bool{}
	for i := 0; i < 10; i++ {
		a := cardpolicy.StandingHoldPlanID("plan-1", i, "todo-1")
		b := cardpolicy.StandingHoldPlanID("plan-1", i, "todo-1")
		if a != b || !strings.HasPrefix(a, "plan_hold_") || len(a) != len("plan_hold_")+12 {
			t.Fatalf("StandingHoldPlanID not deterministic/well-formed: %q vs %q", a, b)
		}
		if ids[a] {
			t.Fatalf("StandingHoldPlanID collision in sample: %q", a)
		}
		ids[a] = true
		if other := cardpolicy.StandingHoldPlanID("plan-2", i, "todo-1"); other == a {
			t.Fatalf("StandingHoldPlanID did not separate plan ids")
		}
		if other := cardpolicy.StandingHoldPlanID("plan-1", i, "todo-2"); other == a {
			t.Fatalf("StandingHoldPlanID did not separate todo ids")
		}
		witnessHits["hold_plan_id"]++
	}

	// StandingPRConditionsValid has two deliberately distinct modes:
	//   - target-only binding (len(conditions) == 0): checks only that the PR
	//     identifier matches target (URL or "#number") and returns HeadOID, so
	//     a Draft PR, a CLOSED/MERGED PR or an unpushed branch (empty HeadOID)
	//     is accepted; a target mismatch still fails.
	//   - condition-gated validation (len(conditions) > 0): in addition to the
	//     target match, requires a non-empty HeadOID, a non-Draft OPEN PR, and
	//     each condition (no_conflicts: MERGEABLE; ci_green: checks_complete,
	//     1..99 checks, all pass). The caller separately requires local HEAD
	//     equality for push/deploy-test actions (StandingActionRequiresHeadMatch).
	// This dual-mode contract is documented in docs/assistant/agent-work.md
	// (L707-713, ci_green and no_conflicts) and standing_authorization_route.go
	// (:192-209).
	prJSON := func(url string, number int, head, state, mergeable string, draft, complete bool, checks []string) json.RawMessage {
		checkObjs := make([]map[string]string, 0, len(checks))
		for _, c := range checks {
			checkObjs = append(checkObjs, map[string]string{"state": c})
		}
		pr := map[string]any{
			"url": url, "number": number, "head_oid": head, "state": state, "mergeable": mergeable,
			"draft": draft, "checks_complete": complete, "checks": checkObjs,
		}
		raw, err := json.Marshal(map[string]any{"pr": pr})
		if err != nil {
			panic(err)
		}
		return raw
	}
	checkPR := func(hits map[string]int, raw json.RawMessage, target string, conditions []string, want string, wantOK bool) {
		t.Helper()
		head, ok := cardpolicy.StandingPRConditionsValid(raw, target, conditions)
		targetOnly := len(conditions) == 0 && target != ""
		conditionGate := len(conditions) > 0
		if head == want && ok == wantOK {
			if ok {
				hits["pr_valid"]++
			} else {
				hits["pr_invalid"]++
			}
			switch {
			case targetOnly && ok:
				hits["pr_target_only_binding_accepted"]++
			case targetOnly && !ok:
				hits["pr_target_only_binding_rejected"]++
			case conditionGate && ok:
				hits["pr_condition_gate_accepted"]++
			case conditionGate && !ok:
				hits["pr_condition_gate_rejected"]++
			}
		} else {
			t.Fatalf("StandingPRConditionsValid(%s, %q, %v) = (%q, %v), oracle (%q, %v)", raw, target, conditions, head, ok, want, wantOK)
		}
	}
	validRaw := prJSON("https://github.com/o/r/pull/7", 7, "abc123", "OPEN", "MERGEABLE", false, true, []string{"pass", "pass"})
	checkPR(witnessHits, validRaw, "#7", []string{"ci_green", "no_conflicts"}, "abc123", true)
	checkPR(witnessHits, validRaw, "https://github.com/o/r/pull/7", nil, "abc123", true)
	checkPR(witnessHits, validRaw, "#8", []string{"ci_green"}, "", false)
	checkPR(witnessHits, prJSON("https://github.com/o/r/pull/7", 7, "abc123", "OPEN", "MERGEABLE", true, true, []string{"pass"}), "", []string{"ci_green"}, "", false)
	checkPR(witnessHits, prJSON("https://github.com/o/r/pull/7", 7, "abc123", "CLOSED", "MERGEABLE", false, true, []string{"pass"}), "", []string{"ci_green"}, "", false)
	checkPR(witnessHits, prJSON("https://github.com/o/r/pull/7", 7, "abc123", "OPEN", "CONFLICTING", false, true, []string{"pass"}), "", []string{"no_conflicts"}, "", false)
	checkPR(witnessHits, prJSON("https://github.com/o/r/pull/7", 7, "abc123", "OPEN", "MERGEABLE", false, false, []string{"pass"}), "", []string{"ci_green"}, "", false)
	checkPR(witnessHits, prJSON("https://github.com/o/r/pull/7", 7, "abc123", "OPEN", "MERGEABLE", false, true, nil), "", []string{"ci_green"}, "", false)
	checkPR(witnessHits, prJSON("https://github.com/o/r/pull/7", 7, "abc123", "OPEN", "MERGEABLE", false, true, []string{"pass", "pending"}), "", []string{"ci_green"}, "", false)
	checkPR(witnessHits, prJSON("https://github.com/o/r/pull/7", 7, "", "OPEN", "MERGEABLE", false, true, []string{"pass"}), "", []string{"ci_green"}, "", false)
	checkPR(witnessHits, json.RawMessage(`{"pr":null}`), "", nil, "", false)
	checkPR(witnessHits, json.RawMessage(`not json`), "", nil, "", false)
	// Target-only binding accepts a Draft PR with a head OID: it binds the PR
	// identifier only and performs no condition/open/draft/head gating.
	draftRaw := prJSON("https://github.com/o/r/pull/7", 7, "abc123", "OPEN", "MERGEABLE", true, false, nil)
	checkPR(witnessHits, draftRaw, "#7", nil, "abc123", true)
	checkPR(witnessHits, draftRaw, "https://github.com/o/r/pull/7", nil, "abc123", true)
	witnessHits["pr_target_only_draft_accepted"]++
	// Target-only binding accepts a CLOSED, unpushed (empty HeadOID) draft PR
	// and a MERGED PR; mismatched targets still fail.
	unpushedRaw := prJSON("https://github.com/o/r/pull/7", 7, "", "CLOSED", "UNKNOWN", true, false, nil)
	checkPR(witnessHits, unpushedRaw, "#7", nil, "", true)
	checkPR(witnessHits, unpushedRaw, "https://github.com/o/r/pull/7", nil, "", true)
	checkPR(witnessHits, unpushedRaw, "", nil, "", true)
	checkPR(witnessHits, unpushedRaw, "#8", nil, "", false)
	mergedRaw := prJSON("https://github.com/o/r/pull/7", 7, "", "MERGED", "UNKNOWN", false, false, nil)
	checkPR(witnessHits, mergedRaw, "#7", nil, "", true)
	witnessHits["pr_target_only_unpushed_closed_draft_accepted"]++
	witnessHits["pr_target_only_merged_accepted"]++
	witnessHits["pr_target_only_target_mismatch_rejected"]++
	// Condition gates reject the same Draft/CLOSED/MERGED/unpushed cards even
	// when their target matches.
	checkPR(witnessHits, draftRaw, "#7", []string{"ci_green"}, "", false)
	checkPR(witnessHits, unpushedRaw, "#7", []string{"no_conflicts"}, "", false)
	checkPR(witnessHits, unpushedRaw, "#7", []string{"ci_green"}, "", false)
	checkPR(witnessHits, mergedRaw, "#7", []string{"ci_green"}, "", false)
	checkPR(witnessHits, prJSON("https://github.com/o/r/pull/7", 7, "abc123", "CLOSED", "MERGEABLE", false, true, []string{"pass"}), "#7", []string{"ci_green"}, "", false)
	checkPR(witnessHits, prJSON("https://github.com/o/r/pull/7", 7, "abc123", "OPEN", "MERGEABLE", true, true, []string{"pass"}), "#7", []string{"no_conflicts"}, "", false)
	checkPR(witnessHits, prJSON("https://github.com/o/r/pull/7", 7, "", "OPEN", "MERGEABLE", false, true, []string{"pass"}), "#7", []string{"ci_green"}, "", false)
	witnessHits["pr_condition_gate_draft_rejected"]++
	witnessHits["pr_condition_gate_closed_rejected"]++
	witnessHits["pr_condition_gate_merged_rejected"]++
	witnessHits["pr_condition_gate_unpushed_rejected"]++
	rapidRequireWitnessHits(t, witnessHits, []string{
		"forbid_base", "forbid_uppercase", "forbid_prefix", "forbid_suffix", "forbid_readonly_prefix",
		"forbids_true", "forbids_false", "hold_plan_id", "pr_valid", "pr_invalid",
		"pr_target_only_binding_accepted", "pr_target_only_binding_rejected",
		"pr_condition_gate_accepted", "pr_condition_gate_rejected",
		"pr_target_only_draft_accepted", "pr_target_only_unpushed_closed_draft_accepted",
		"pr_target_only_merged_accepted", "pr_target_only_target_mismatch_rejected",
		"pr_condition_gate_draft_rejected", "pr_condition_gate_closed_rejected",
		"pr_condition_gate_merged_rejected", "pr_condition_gate_unpushed_rejected",
	})

	rapid.Check(t, func(rt *rapid.T) {
		pick := func(label string, list []string) string {
			return list[rapid.IntRange(0, len(list)-1).Draw(rt, label)]
		}
		randHead := func(label string) string { return pick(label, []string{"", "abc", "def"}) }
		randState := func(label string) string { return pick(label, []string{"OPEN", "CLOSED", "MERGED", ""}) }
		randMergeable := func(label string) string { return pick(label, []string{"MERGEABLE", "CONFLICTING", "UNKNOWN", ""}) }
		const prURL = "https://github.com/o/r/pull/7"
		samples := rapid.IntRange(10, 20).Draw(rt, "pr_samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			switch rapid.IntRange(0, 4).Draw(rt, lb("variant")) {
			case 0:
				head := randHead(lb("ta_head"))
				raw := prJSON(prURL, 7, head, randState(lb("ta_state")), randMergeable(lb("ta_mergeable")),
					rapid.Bool().Draw(rt, lb("ta_draft")), rapid.Bool().Draw(rt, lb("ta_complete")), nil)
				checkPR(genHits, raw, pick(lb("ta_target"), []string{"#7", prURL}), nil, head, true)
			case 1:
				head := randHead(lb("tr_head"))
				raw := prJSON(prURL, 7, head, randState(lb("tr_state")), randMergeable(lb("tr_mergeable")),
					rapid.Bool().Draw(rt, lb("tr_draft")), rapid.Bool().Draw(rt, lb("tr_complete")), nil)
				checkPR(genHits, raw, pick(lb("tr_target"), []string{"#8", "https://github.com/o/r/pull/9"}), nil, "", false)
			case 2:
				head := pick(lb("ca_head"), []string{"abc", "def"})
				nChecks := rapid.IntRange(1, 3).Draw(rt, lb("ca_checks"))
				checks := make([]string, nChecks)
				for i := range checks {
					checks[i] = "pass"
				}
				conditions := [][]string{{"no_conflicts"}, {"ci_green"}, {"ci_green", "no_conflicts"}, {"no_conflicts", "ci_green"}}[rapid.IntRange(0, 3).Draw(rt, lb("ca_conditions"))]
				raw := prJSON(prURL, 7, head, "OPEN", "MERGEABLE", false, true, checks)
				checkPR(genHits, raw, pick(lb("ca_target"), []string{"", "#7", prURL}), conditions, head, true)
			case 3:
				head := pick(lb("cr_head"), []string{"abc", "def"})
				switch rapid.IntRange(0, 4).Draw(rt, lb("cr_cause")) {
				case 0:
					raw := prJSON(prURL, 7, head, "OPEN", "MERGEABLE", true, true, []string{"pass"})
					checkPR(genHits, raw, "#7", []string{pick(lb("cr_draft_cond"), []string{"ci_green", "no_conflicts"})}, "", false)
				case 1:
					raw := prJSON(prURL, 7, head, pick(lb("cr_state"), []string{"CLOSED", "MERGED", ""}), "MERGEABLE", false, true, []string{"pass"})
					checkPR(genHits, raw, "#7", []string{"ci_green"}, "", false)
				case 2:
					raw := prJSON(prURL, 7, "", "OPEN", "MERGEABLE", false, true, []string{"pass"})
					checkPR(genHits, raw, "#7", []string{"ci_green"}, "", false)
				case 3:
					raw := prJSON(prURL, 7, head, "OPEN", pick(lb("cr_mergeable"), []string{"CONFLICTING", "UNKNOWN", ""}), false, true, []string{"pass"})
					checkPR(genHits, raw, "#7", []string{"no_conflicts"}, "", false)
				default:
					complete := false
					checks := []string{"pass"}
					switch rapid.IntRange(0, 2).Draw(rt, lb("cr_ci_kind")) {
					case 0:
						complete = false
						checks = []string{"pass"}
					case 1:
						complete = true
						checks = []string{"pass", "pending"}
					default:
						complete = true
						n := rapid.IntRange(1, 2).Draw(rt, lb("cr_ci_pass"))
						checks = make([]string, n)
						checks[0] = "failure"
						if n > 1 {
							checks[1] = "pass"
						}
					}
					raw := prJSON(prURL, 7, head, "OPEN", "MERGEABLE", false, complete, checks)
					checkPR(genHits, raw, "#7", []string{"ci_green"}, "", false)
				}
			default:
				head := randHead(lb("r_head"))
				raw := prJSON(prURL, 7, head, randState(lb("r_state")), randMergeable(lb("r_mergeable")),
					rapid.Bool().Draw(rt, lb("r_draft")), rapid.Bool().Draw(rt, lb("r_complete")), nil)
				target := pick(lb("r_target"), []string{"", "#7", prURL, "#8"})
				wantHead, wantOK := head, true
				if target == "#8" {
					wantHead, wantOK = "", false
				}
				checkPR(genHits, raw, target, nil, wantHead, wantOK)
			}
		}
	})
	rapidRequireBranchHits(t, genHits, []string{
		"forbid_base", "forbid_uppercase", "forbid_prefix", "forbid_suffix", "forbid_readonly_prefix",
		"forbids_true", "forbids_false", "pr_valid", "pr_invalid",
		"pr_target_only_binding_accepted", "pr_target_only_binding_rejected",
		"pr_condition_gate_accepted", "pr_condition_gate_rejected",
	})
}

// TestRapidStandingConditionAndHeadMatchGates pins the two companions of
// StandingPRConditionsValid: StandingKnownConditions admits only ci_green and
// no_conflicts, and StandingActionRequiresHeadMatch requires local HEAD
// equality for push/deploy-test actions while ordinary actions do not.
func TestRapidStandingConditionAndHeadMatchGates(t *testing.T) {
	required := []string{"known_conditions_true", "known_conditions_false", "head_match_true", "head_match_false"}
	witnessHits := map[string]int{}
	checkKnown := func(hits map[string]int, conditions []string) {
		t.Helper()
		got := cardpolicy.StandingKnownConditions(conditions)
		want := true
		for _, c := range conditions {
			if c != "ci_green" && c != "no_conflicts" {
				want = false
			}
		}
		if got != want {
			t.Fatalf("StandingKnownConditions(%v) = %v, oracle %v", conditions, got, want)
		}
		if got {
			hits["known_conditions_true"]++
		} else {
			hits["known_conditions_false"]++
		}
	}
	checkHead := func(hits map[string]int, action string) {
		t.Helper()
		got := cardpolicy.StandingActionRequiresHeadMatch(action)
		parts := strings.Split(action, ",")
		want := false
		for _, p := range parts {
			if p == "push" || p == "deploy-test" {
				want = true
			}
		}
		if got != want {
			t.Fatalf("StandingActionRequiresHeadMatch(%q) = %v, oracle %v", action, got, want)
		}
		if got {
			hits["head_match_true"]++
		} else {
			hits["head_match_false"]++
		}
	}
	conditionPool := []string{"ci_green", "no_conflicts", "unknown", "", "CI_GREEN", "no-conflicts"}
	// Deterministic witnesses for both conditions and both head-match outcomes.
	for _, conditions := range [][]string{nil, {}, {"ci_green"}, {"no_conflicts"}, {"ci_green", "no_conflicts"}, {"unknown"}, {"ci_green", "unknown"}} {
		checkKnown(witnessHits, conditions)
	}
	actionPool := []string{"merge", "push", "deploy-test", "deploy-production", "send", "delete", "spend", "read", "verify", "edit",
		"merge,push", "merge,deploy-test", "push,deploy-test", " push", "PUSH", "push,", "", "push,merge,deploy-test"}
	for _, action := range actionPool {
		checkHead(witnessHits, action)
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(20, 36).Draw(rt, "samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			count := rapid.IntRange(0, 3).Draw(rt, lb("cond_count"))
			conds := make([]string, 0, count)
			for i := 0; i < count; i++ {
				conds = append(conds, conditionPool[rapid.IntRange(0, len(conditionPool)-1).Draw(rt, fmt.Sprintf("cond_%d_%d", sample, i))])
			}
			checkKnown(genHits, conds)
			partCount := rapid.IntRange(0, 3).Draw(rt, lb("action_count"))
			parts := make([]string, 0, partCount)
			for i := 0; i < partCount; i++ {
				parts = append(parts, actionPool[rapid.IntRange(0, len(actionPool)-1).Draw(rt, fmt.Sprintf("action_%d_%d", sample, i))])
			}
			checkHead(genHits, strings.Join(parts, ","))
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}
