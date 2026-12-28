package webpublishing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type machineState struct {
	action    string
	enabled   *bool
	htmlKind  string
	pathKind  string
	fromView  string
	expiry    *int
	network   string
	downloads string
	scope     string
	key       *string
	prefix    string
	limit     *int
	ifMatch   *int64
	value     json.RawMessage
	control   map[string]string
}

func baselineMachineState() machineState {
	return machineState{
		action:   "list",
		htmlKind: "none",
		pathKind: "none",
		fromView: "none",
		control:  map[string]string{},
	}
}

func oracleValidKeyChars(s string) bool {
	if len(s) > maxStateKeyBytes || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == ':', c == '/', c == '-':
		default:
			return false
		}
	}
	return true
}

func oracleUnsafeText(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		switch {
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			return true
		case r == 0x2028 || r == 0x2029 || r == 0xfeff:
			return true
		case r == 0x061c || r == 0x200e || r == 0x200f:
			return true
		case r >= 0x202a && r <= 0x202e:
			return true
		case r >= 0x2066 && r <= 0x2069:
			return true
		}
	}
	return false
}

func expectedMachinePlan(st machineState) (publishPlan, bool) {
	action := st.action
	if action == "" {
		action = "publish"
	}
	switch action {
	case "publish", "list", "withdraw", "unpublish", "state_list", "state_get", "state_set", "state_delete", "guest_append":
	default:
		return publishPlan{}, false
	}
	if st.expiry != nil {
		switch *st.expiry {
		case 0, 1, 7, 30:
		default:
			return publishPlan{}, false
		}
	}
	if st.network != "" {
		switch st.network {
		case "offline", "standard", "open":
		default:
			return publishPlan{}, false
		}
	}
	if st.downloads != "" {
		switch st.downloads {
		case "allow", "deny":
		default:
			return publishPlan{}, false
		}
	}
	if st.scope != "" {
		switch st.scope {
		case "mine", "public-read", "guest-append":
		default:
			return publishPlan{}, false
		}
		if action == "state_set" && st.scope == "guest-append" {
			return publishPlan{}, false
		}
	}
	if st.ifMatch != nil && *st.ifMatch < 0 {
		return publishPlan{}, false
	}
	if st.limit != nil && (*st.limit < 1 || *st.limit > 100) {
		return publishPlan{}, false
	}
	if st.key != nil && (*st.key == "" || !oracleValidKeyChars(*st.key)) {
		return publishPlan{}, false
	}
	if st.prefix != "" && !oracleValidKeyChars(st.prefix) {
		return publishPlan{}, false
	}
	if len(st.value) > 0 {
		var compact bytes.Buffer
		if err := json.Compact(&compact, st.value); err != nil || compact.Len() > maxStateValueBytes {
			return publishPlan{}, false
		}
	}
	if st.fromView == "invalid" {
		return publishPlan{}, false
	}
	for _, value := range st.control {
		if oracleUnsafeText(value) {
			return publishPlan{}, false
		}
	}
	if action == "publish" {
		pathContent := st.pathKind == "content"
		if value, ok := st.control["source_path"]; ok {
			pathContent = strings.TrimSpace(value) != ""
		}
		sources := 0
		if st.htmlKind == "content" {
			sources++
		}
		if pathContent {
			sources++
		}
		if st.fromView != "none" {
			sources++
		}
		if sources != 1 {
			return publishPlan{}, false
		}
	}
	plan := publishPlan{Action: action}
	if st.enabled != nil {
		plan.GuestAppend = "off"
		if *st.enabled {
			plan.GuestAppend = "on"
		}
	}
	return plan, true
}

func machineArgsJSON(st machineState) ([]byte, error) {
	args := map[string]any{"action": st.action}
	if st.enabled != nil {
		args["enabled"] = *st.enabled
	}
	switch st.htmlKind {
	case "empty":
		args["html"] = ""
	case "whitespace":
		args["html"] = "   "
	case "content":
		args["html"] = "<p>x</p>"
	}
	switch st.pathKind {
	case "whitespace":
		args["source_path"] = "   "
	case "content":
		args["source_path"] = "site"
	}
	switch st.fromView {
	case "empty":
		args["from_view"] = map[string]any{}
	case "valid":
		args["from_view"] = map[string]any{"id": "view_1", "version": 1}
	case "invalid":
		args["from_view"] = map[string]any{"id": "view_1", "version": 0}
	}
	if st.expiry != nil {
		args["suggested_expiry_days"] = *st.expiry
	}
	if st.network != "" {
		args["network_level"] = st.network
	}
	if st.downloads != "" {
		args["downloads_policy"] = st.downloads
	}
	if st.scope != "" {
		args["scope"] = st.scope
	}
	if st.key != nil {
		args["key"] = *st.key
	}
	if st.prefix != "" {
		args["prefix"] = st.prefix
	}
	if st.limit != nil {
		args["limit"] = *st.limit
	}
	if st.ifMatch != nil {
		args["if_match"] = *st.ifMatch
	}
	if len(st.value) > 0 {
		args["value"] = json.RawMessage(st.value)
	}
	for field, value := range st.control {
		args[field] = value
	}
	return json.Marshal(args)
}

func checkMachineState(t *testing.T, label string, st machineState, observed map[string]int) {
	t.Helper()
	raw, err := machineArgsJSON(st)
	if err != nil {
		t.Fatalf("%s: marshal args: %v", label, err)
	}
	params := wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(raw)}
	got, prepErr := prepare(params)
	wantPlan, wantOK := expectedMachinePlan(st)
	observed["total"]++
	observed[label]++
	if wantOK {
		observed["accepted"]++
		observed[label+":accept"]++
	} else {
		observed["rejected"]++
		observed[label+":reject"]++
	}
	if wantOK != (prepErr == nil) {
		t.Fatalf("%s: prepare(%s) err = %v, oracle accepts = %v", label, raw, prepErr, wantOK)
	}
	if !wantOK {
		res, callErr := call(context.Background(), params)
		var extErr *ext.Error
		if res.Text != "" || callErr == nil || !errors.As(callErr, &extErr) || extErr.Code != "invalid_params" {
			t.Fatalf("%s: call(%s) = %q, %#v; want invalid_params", label, raw, res.Text, callErr)
		}
		return
	}
	plan, ok := got.(publishPlan)
	if !ok || plan != wantPlan {
		t.Fatalf("%s: prepare(%s) = %#v, want plan %+v", label, raw, got, wantPlan)
	}
	res, callErr := call(context.Background(), params)
	wantText, err := json.Marshal(wantPlan)
	if err != nil {
		t.Fatalf("%s: marshal plan: %v", label, err)
	}
	if callErr != nil || res.Text != string(wantText) {
		t.Fatalf("%s: call(%s) = %q, %v; want %s", label, raw, res.Text, callErr, wantText)
	}
}

func TestPublishPlanProbesAndSeededWalk(t *testing.T) {
	observed := map[string]int{}
	type probeSpec struct {
		name   string
		want   bool
		mutate func(*machineState)
	}
	var probes []probeSpec
	add := func(name string, want bool, mutate func(*machineState)) {
		probes = append(probes, probeSpec{name: name, want: want, mutate: mutate})
	}
	withAction := func(action string) func(*machineState) {
		return func(st *machineState) { st.action = action }
	}

	for _, action := range []string{"list", "withdraw", "unpublish", "state_list", "state_get", "state_set", "state_delete", "guest_append"} {
		add("action-"+action, true, withAction(action))
	}
	add("action-publish-html", true, func(st *machineState) {
		st.action = "publish"
		st.htmlKind = "content"
	})
	add("action-default-html", true, func(st *machineState) {
		st.action = ""
		st.htmlKind = "content"
	})
	add("action-default-no-source", false, withAction(""))
	for _, action := range []string{"PUBLISH", "drop", " publish", "state_list "} {
		add("action-invalid-"+strings.TrimSpace(action), false, withAction(action))
	}

	for i, enabled := range []*bool{nil, ptrBool(false), ptrBool(true)} {
		enabled := enabled
		add(fmt.Sprintf("guest-enabled-%d", i), true, func(st *machineState) {
			st.action = "guest_append"
			st.enabled = enabled
		})
	}

	for _, kind := range []string{"none", "empty", "whitespace", "content"} {
		kind := kind
		add("html-"+kind, kind == "content", func(st *machineState) {
			st.action = "publish"
			st.htmlKind = kind
		})
	}
	for _, kind := range []string{"none", "whitespace", "content"} {
		kind := kind
		add("path-"+kind, kind == "content", func(st *machineState) {
			st.action = "publish"
			st.pathKind = kind
		})
	}
	for _, kind := range []string{"none", "empty", "valid", "invalid"} {
		kind := kind
		add("from-view-"+kind, kind == "empty" || kind == "valid", func(st *machineState) {
			st.action = "publish"
			st.fromView = kind
		})
	}
	add("sources-html-path", false, func(st *machineState) {
		st.action = "publish"
		st.htmlKind = "content"
		st.pathKind = "content"
	})
	add("sources-html-view", false, func(st *machineState) {
		st.action = "publish"
		st.htmlKind = "content"
		st.fromView = "empty"
	})
	add("sources-path-view", false, func(st *machineState) {
		st.action = "publish"
		st.pathKind = "content"
		st.fromView = "valid"
	})
	add("sources-all", false, func(st *machineState) {
		st.action = "publish"
		st.htmlKind = "content"
		st.pathKind = "content"
		st.fromView = "valid"
	})

	for _, days := range []int{0, 1, 7, 30, -1, 2, 31} {
		days := days
		want := days == 0 || days == 1 || days == 7 || days == 30
		add(fmt.Sprintf("expiry-%d", days), want, func(st *machineState) {
			st.expiry = &days
		})
	}
	for _, level := range []string{"offline", "standard", "open", "unrestricted", "OFFLINE"} {
		level := level
		want := level == "offline" || level == "standard" || level == "open"
		add("network-"+level, want, func(st *machineState) { st.network = level })
	}
	for _, policy := range []string{"allow", "deny", "always", "ALLOW"} {
		policy := policy
		want := policy == "allow" || policy == "deny"
		add("downloads-"+policy, want, func(st *machineState) { st.downloads = policy })
	}
	for _, scope := range []string{"mine", "public-read", "guest-append", "admin"} {
		scope := scope
		want := scope == "mine" || scope == "public-read" || scope == "guest-append"
		add("scope-list-"+scope, want, func(st *machineState) {
			st.action = "state_list"
			st.scope = scope
		})
	}
	add("scope-state-set-guest", false, func(st *machineState) {
		st.action = "state_set"
		st.scope = "guest-append"
	})
	add("scope-state-set-mine", true, func(st *machineState) {
		st.action = "state_set"
		st.scope = "mine"
	})

	longKey := strings.Repeat("k", maxStateKeyBytes)
	for _, key := range []string{"a", "items/a:1_b-2.json", longKey, "", "..", "bad key"} {
		key := key
		want := key != "" && oracleValidKeyChars(key)
		add("key-"+key, want, func(st *machineState) {
			st.action = "state_get"
			st.key = ptrString(key)
		})
	}
	for _, prefix := range []string{"", "items/", longKey, "..", "bad prefix"} {
		prefix := prefix
		want := prefix == "" || oracleValidKeyChars(prefix)
		add("prefix-"+prefix, want, func(st *machineState) {
			st.action = "state_list"
			st.prefix = prefix
		})
	}
	for _, limit := range []int{1, 50, 100, 0, -1, 101} {
		limit := limit
		want := limit >= 1 && limit <= 100
		add(fmt.Sprintf("limit-%d", limit), want, func(st *machineState) {
			st.action = "state_list"
			st.limit = &limit
		})
	}
	for _, match := range []int64{0, 3, -1} {
		match := match
		add(fmt.Sprintf("if-match-%d", match), match >= 0, func(st *machineState) {
			st.action = "state_set"
			st.ifMatch = &match
		})
	}
	for _, rawValue := range []string{`null`, `""`, `0`, `false`, `[]`, `{}`, `{"CustomCase":{"K":1}}`} {
		rawValue := rawValue
		add("value-"+rawValue, true, func(st *machineState) {
			st.action = "state_set"
			st.value = json.RawMessage(rawValue)
		})
	}
	for _, field := range []string{"target_artifact_id", "draft_id", "machine", "source_path", "cursor"} {
		field := field
		for ci, clean := range []string{"opaque_1", "/Users/me/My Site", "C:\\Users\\me\\site", "\u4e2d\u6587-\U0001f680"} {
			clean := clean
			add(fmt.Sprintf("control-%s-clean-%d", field, ci), true, func(st *machineState) {
				st.control[field] = clean
			})
		}
		for ui, unsafe := range []string{"a\x00b", "a\nb", "a\x7fb", "a\u0085b", "a\u202eb", "a\u2066b"} {
			unsafe := unsafe
			add(fmt.Sprintf("control-%s-unsafe-%d", field, ui), false, func(st *machineState) {
				st.control[field] = unsafe
			})
		}
	}

	for _, probe := range probes {
		state := baselineMachineState()
		probe.mutate(&state)
		label := "probe:" + probe.name
		before := observed["total"]
		checkMachineState(t, label, state, observed)
		if observed["total"] != before+1 {
			t.Fatalf("%s: probe did not run", probe.name)
		}
		wantKey := label + ":accept"
		if !probe.want {
			wantKey = label + ":reject"
		}
		if observed[wantKey] != 1 {
			t.Fatalf("%s: observed %s = %d, want 1", probe.name, wantKey, observed[wantKey])
		}
	}

	seeds := []uint64{
		0x70756231, 0x70756232, 0x70756233, 0x70756234,
		0x70756235, 0x70756236, 0x70756237, 0x70756238,
		0x70756239, 0x70756240, 0x70756241, 0x70756242,
		0x70756243, 0x70756244, 0x70756245, 0x70756246,
	}
	if len(seeds) < 12 {
		t.Fatalf("need at least 12 seeds, have %d", len(seeds))
	}
	actions := []string{"publish", "list", "withdraw", "unpublish", "state_list", "state_get", "state_set", "state_delete", "guest_append", "", "PUBLISH", "drop"}
	enabledValues := []*bool{nil, ptrBool(false), ptrBool(true)}
	htmlKinds := []string{"none", "empty", "whitespace", "content"}
	pathKinds := []string{"none", "whitespace", "content"}
	fromViews := []string{"none", "empty", "valid", "invalid"}
	expiries := []int{0, 1, 7, 30, -1, 2}
	networks := []string{"", "offline", "standard", "open", "unrestricted"}
	downloadsValues := []string{"", "allow", "deny", "always"}
	scopes := []string{"", "mine", "public-read", "guest-append", "admin"}
	keys := []string{"a", "items/a:1_b-2.json", longKey, "", "..", "bad key"}
	prefixes := []string{"", "items/", longKey, "..", "bad prefix"}
	limits := []int{1, 50, 100, 0, -1, 101}
	ifMatches := []int64{0, 3, -1}
	values := []string{`null`, `""`, `0`, `false`, `[]`, `{}`, `{"CustomCase":{"K":1}}`}
	controlFields := []string{"target_artifact_id", "draft_id", "machine", "source_path", "cursor"}
	controlValues := []string{"opaque_1", "a\x00b", "a\u202eb", "a\nb", "\u4e2d\u6587-\U0001f680"}
	const transitions = 15
	const walkSteps = 60
	for seedIdx, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		state := baselineMachineState()
		for step := range walkSteps {
			k := step/transitions + seedIdx
			switch step % transitions {
			case 0:
				state.action = actions[k%len(actions)]
			case 1:
				state.enabled = enabledValues[k%len(enabledValues)]
			case 2:
				switch k % 3 {
				case 0:
					state.htmlKind = htmlKinds[k%len(htmlKinds)]
				case 1:
					state.pathKind = pathKinds[k%len(pathKinds)]
				default:
					state.fromView = fromViews[k%len(fromViews)]
				}
			case 3:
				switch (k + 1) % 3 {
				case 0:
					state.htmlKind = htmlKinds[(k+1)%len(htmlKinds)]
				case 1:
					state.pathKind = pathKinds[(k+1)%len(pathKinds)]
				default:
					state.fromView = fromViews[(k+1)%len(fromViews)]
				}
			case 4:
				state.expiry = ptrInt(expiries[k%len(expiries)])
			case 5:
				state.network = networks[k%len(networks)]
			case 6:
				state.downloads = downloadsValues[k%len(downloadsValues)]
			case 7:
				state.scope = scopes[k%len(scopes)]
			case 8:
				state.key = ptrString(keys[k%len(keys)])
			case 9:
				state.prefix = prefixes[k%len(prefixes)]
			case 10:
				state.limit = ptrInt(limits[k%len(limits)])
			case 11:
				state.ifMatch = ptrInt64(ifMatches[k%len(ifMatches)])
			case 12:
				state.value = json.RawMessage(values[k%len(values)])
			case 13:
				field := controlFields[k%len(controlFields)]
				state.control[field] = controlValues[(k/len(controlFields)+rng.IntN(len(controlValues)))%len(controlValues)]
			case 14:
				state.control = map[string]string{}
			}
			checkMachineState(t, "walk", state, observed)
		}
	}

	if observed["total"] != len(probes)+len(seeds)*walkSteps {
		t.Fatalf("observed calls = %d, want %d", observed["total"], len(probes)+len(seeds)*walkSteps)
	}
	for name, count := range map[string]int{
		"accepted":    observed["accepted"],
		"rejected":    observed["rejected"],
		"walk":        observed["walk"],
		"walk:accept": observed["walk:accept"],
		"walk:reject": observed["walk:reject"],
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: %s count = 0", name)
		}
	}
	if observed["walk"] != len(seeds)*walkSteps {
		t.Fatalf("walk calls = %d, want %d", observed["walk"], len(seeds)*walkSteps)
	}
}
