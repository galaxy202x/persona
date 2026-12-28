package webpublishing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func ptrString(value string) *string { return &value }
func ptrBool(value bool) *bool       { return &value }
func ptrInt(value int) *int          { return &value }
func ptrInt64(value int64) *int64    { return &value }

func nestedArrays(depth int) string {
	return strings.Repeat("[", depth) + "1" + strings.Repeat("]", depth)
}

func nestedObjects(depth int) string {
	return strings.Repeat(`{"a":`, depth) + "1" + strings.Repeat("}", depth)
}

func paddedJSON(prefix string, size int) string {
	return prefix + strings.Repeat(" ", size-len(prefix))
}

func TestStrictDecodeBoundaries(t *testing.T) {
	t.Run("depth boundary", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  string
		}{
			{"arrays at limit", `{"action":"state_set","scope":"mine","key":"k","value":` + nestedArrays(maxJSONDepth-1) + `}`},
			{"objects at limit", `{"action":"state_set","scope":"mine","key":"k","value":` + nestedObjects(maxJSONDepth-1) + `}`},
		} {
			if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(tc.raw)}); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
		}
		for _, tc := range []struct {
			name string
			raw  string
		}{
			{"arrays over limit", `{"action":"state_set","scope":"mine","key":"k","value":` + nestedArrays(maxJSONDepth) + `}`},
			{"objects over limit", `{"action":"state_set","scope":"mine","key":"k","value":` + nestedObjects(maxJSONDepth) + `}`},
		} {
			if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(tc.raw)}); err == nil || !strings.Contains(err.Error(), "nesting depth") {
				t.Fatalf("%s: err = %v, want depth error", tc.name, err)
			}
		}
	})

	t.Run("duplicate keys at every nesting level", func(t *testing.T) {
		for _, raw := range []string{
			`{"action":"list","action":"list"}`,
			`{"\u0061ction":"list","action":"list"}`,
			`{"from_view":{"id":"view_1","version":1,"version":2}}`,
			`{"action":"state_set","value":{"a":1,"a":2}}`,
			`{"action":"state_set","value":[{"a":1,"a":2}]}`,
		} {
			if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(raw)}); err == nil || !strings.Contains(err.Error(), "duplicate key") {
				t.Errorf("%s: err = %v, want duplicate key error", raw, err)
			}
		}
	})

	t.Run("non-object and trailing data", func(t *testing.T) {
		for _, raw := range []string{
			``, ` `, `null`, `[]`, `"list"`, `1`, `true`,
			`{"action":"list"} {}`, `{"action":"list"}{}`, `{"action":"list"}x`,
		} {
			if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(raw)}); err == nil {
				t.Errorf("%q accepted", raw)
			}
		}
		if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(" \n\t{\"action\":\"list\"} \r\n")}); err != nil {
			t.Fatalf("surrounding whitespace rejected: %v", err)
		}
	})

	t.Run("type mismatches", func(t *testing.T) {
		for _, raw := range []string{
			`{"action":1}`,
			`{"action":"list","html":true}`,
			`{"action":"list","suggested_expiry_days":"7"}`,
			`{"action":"list","limit":1.5}`,
			`{"action":"list","if_match":"1"}`,
			`{"action":"list","enabled":"true"}`,
			`{"action":"list","from_view":{"id":"view_1","version":1.5}}`,
		} {
			if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(raw)}); err == nil {
				t.Errorf("%s accepted", raw)
			}
		}
		if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(`{"action":"list","if_match":-0}`)}); err != nil {
			t.Fatalf("if_match -0 rejected: %v", err)
		}
	})

	t.Run("argument size boundaries", func(t *testing.T) {
		publishAtLimit := paddedJSON(`{"action":"list"}`, maxPublishArgsBytes)
		if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(publishAtLimit)}); err != nil {
			t.Fatalf("publish args at limit rejected: %v", err)
		}
		if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(publishAtLimit + " ")}); err == nil || !strings.Contains(err.Error(), "maximum size") {
			t.Fatalf("publish args over limit: err = %v, want maximum size error", err)
		}
		for _, contribution := range []wire.MCPToolName{shares, comments} {
			base := `{"include_revoked":true}`
			if contribution == comments {
				base = `{"id":"rev_1"}`
			}
			atLimit := paddedJSON(base, maxReviewArgsBytes)
			if _, err := prepare(wire.MCPToolCallParams{Contribution: contribution, Args: wire.MCPToolArguments(atLimit)}); err != nil {
				t.Fatalf("%s args at limit rejected: %v", contribution, err)
			}
			if _, err := prepare(wire.MCPToolCallParams{Contribution: contribution, Args: wire.MCPToolArguments(atLimit + " ")}); err == nil || !strings.Contains(err.Error(), "maximum size") {
				t.Fatalf("%s args over limit: err = %v, want maximum size error", contribution, err)
			}
		}
	})
}

func TestValidatePublishArgsEnumsAndBounds(t *testing.T) {
	base := publishArgs{Action: "list"}
	if err := validatePublishArgs(base, "list"); err != nil {
		t.Fatalf("minimal list rejected: %v", err)
	}
	for _, action := range []string{"publish", "list", "withdraw", "unpublish", "state_list", "state_get", "state_set", "state_delete", "guest_append"} {
		args := publishArgs{Action: action}
		if action == "publish" {
			args.HTML = "<p>x</p>"
		}
		if err := validatePublishArgs(args, action); err != nil {
			t.Errorf("valid action %q rejected: %v", action, err)
		}
	}
	for _, action := range []string{"", "PUBLISH", " publish", "publish ", "drop_all", "state_list\n"} {
		if err := validatePublishArgs(publishArgs{Action: action, HTML: "x"}, action); err == nil {
			t.Errorf("invalid action %q accepted", action)
		}
	}

	for _, days := range []int{0, 1, 7, 30} {
		args := base
		args.SuggestedExpiryDays = ptrInt(days)
		if err := validatePublishArgs(args, "list"); err != nil {
			t.Errorf("suggested_expiry_days %d rejected: %v", days, err)
		}
	}
	for _, days := range []int{-1, 2, 3, 6, 31, 365} {
		args := base
		args.SuggestedExpiryDays = ptrInt(days)
		if err := validatePublishArgs(args, "list"); err == nil {
			t.Errorf("suggested_expiry_days %d accepted", days)
		}
	}

	for _, level := range []string{"", "offline", "standard", "open"} {
		args := base
		args.NetworkLevel = level
		if err := validatePublishArgs(args, "list"); err != nil {
			t.Errorf("network_level %q rejected: %v", level, err)
		}
	}
	for _, level := range []string{"OFFLINE", "public", "standard ", "unrestricted"} {
		args := base
		args.NetworkLevel = level
		if err := validatePublishArgs(args, "list"); err == nil {
			t.Errorf("network_level %q accepted", level)
		}
	}

	for _, policy := range []string{"", "allow", "deny"} {
		args := base
		args.DownloadsPolicy = policy
		if err := validatePublishArgs(args, "list"); err != nil {
			t.Errorf("downloads_policy %q rejected: %v", policy, err)
		}
	}
	for _, policy := range []string{"ALLOW", "always", "deny "} {
		args := base
		args.DownloadsPolicy = policy
		if err := validatePublishArgs(args, "list"); err == nil {
			t.Errorf("downloads_policy %q accepted", policy)
		}
	}

	for _, scope := range []string{"", "mine", "public-read", "guest-append"} {
		for _, action := range []string{"state_list", "state_get", "state_delete"} {
			args := base
			args.Scope = scope
			if err := validatePublishArgs(args, action); err != nil {
				t.Errorf("scope %q for %s rejected: %v", scope, action, err)
			}
		}
	}
	for _, scope := range []string{"mine", "public-read"} {
		args := base
		args.Scope = scope
		if err := validatePublishArgs(args, "state_set"); err != nil {
			t.Errorf("scope %q for state_set rejected: %v", scope, err)
		}
	}
	args := base
	args.Scope = "guest-append"
	if err := validatePublishArgs(args, "state_set"); err == nil || !strings.Contains(err.Error(), "read and delete only") {
		t.Fatalf("guest-append state_set: err = %v", err)
	}
	for _, scope := range []string{"admin", "guest_append", "public"} {
		args := base
		args.Scope = scope
		if err := validatePublishArgs(args, "state_list"); err == nil {
			t.Errorf("scope %q accepted", scope)
		}
	}

	for _, match := range []int64{0, 1, math.MaxInt64} {
		args := base
		args.IfMatch = ptrInt64(match)
		if err := validatePublishArgs(args, "state_set"); err != nil {
			t.Errorf("if_match %d rejected: %v", match, err)
		}
	}
	for _, match := range []int64{-1, math.MinInt64} {
		args := base
		args.IfMatch = ptrInt64(match)
		if err := validatePublishArgs(args, "state_set"); err == nil {
			t.Errorf("if_match %d accepted", match)
		}
	}

	for _, limit := range []int{1, 50, 100} {
		args := base
		args.Limit = ptrInt(limit)
		if err := validatePublishArgs(args, "state_list"); err != nil {
			t.Errorf("limit %d rejected: %v", limit, err)
		}
	}
	for _, limit := range []int{0, -1, 101, math.MaxInt} {
		args := base
		args.Limit = ptrInt(limit)
		if err := validatePublishArgs(args, "state_list"); err == nil {
			t.Errorf("limit %d accepted", limit)
		}
	}

	validKey := strings.Repeat("k", maxStateKeyBytes)
	for _, key := range []string{"a", "A0._:/-", validKey} {
		args := base
		args.Key = ptrString(key)
		if err := validatePublishArgs(args, "state_get"); err != nil {
			t.Errorf("key %q rejected: %v", key, err)
		}
	}
	for _, key := range []string{"", strings.Repeat("k", maxStateKeyBytes+1), "..", "a..b", "bad key", "k+", "k\n", "\u4e2d\u6587", `k\`} {
		args := base
		args.Key = ptrString(key)
		if err := validatePublishArgs(args, "state_get"); err == nil {
			t.Errorf("key %q accepted", key)
		}
	}

	for _, prefix := range []string{"", "items/", validKey} {
		args := base
		args.Prefix = prefix
		if err := validatePublishArgs(args, "state_list"); err != nil {
			t.Errorf("prefix %q rejected: %v", prefix, err)
		}
	}
	for _, prefix := range []string{strings.Repeat("k", maxStateKeyBytes+1), "..", "a..b", "bad prefix", "p+"} {
		args := base
		args.Prefix = prefix
		if err := validatePublishArgs(args, "state_list"); err == nil {
			t.Errorf("prefix %q accepted", prefix)
		}
	}
}

func TestValidatePublishArgsValueBoundaries(t *testing.T) {
	base := publishArgs{Action: "state_set", Scope: "mine", Key: ptrString("k")}
	for _, raw := range []string{`null`, `""`, `0`, `false`, `[]`, `{}`, `{"CustomCase":{"K":1}}`} {
		args := base
		args.Value = json.RawMessage(raw)
		if err := validatePublishArgs(args, "state_set"); err != nil {
			t.Errorf("value %s rejected: %v", raw, err)
		}
	}

	exact := `"` + strings.Repeat("v", maxStateValueBytes-2) + `"`
	args := base
	args.Value = json.RawMessage(exact)
	if err := validatePublishArgs(args, "state_set"); err != nil {
		t.Fatalf("value at limit rejected: %v", err)
	}
	args.Value = json.RawMessage(`"` + strings.Repeat("v", maxStateValueBytes-1) + `"`)
	if err := validatePublishArgs(args, "state_set"); err == nil || !strings.Contains(err.Error(), "256 KiB") {
		t.Fatalf("value over limit: err = %v", err)
	}

	// Compacted size, not raw whitespace, decides the limit.
	args.Value = json.RawMessage(`   "` + strings.Repeat("v", maxStateValueBytes-2) + `"   `)
	if err := validatePublishArgs(args, "state_set"); err != nil {
		t.Fatalf("padded value at compact limit rejected: %v", err)
	}
	args.Value = json.RawMessage(`{`)
	if err := validatePublishArgs(args, "state_set"); err == nil || !strings.Contains(err.Error(), "valid JSON") {
		t.Fatalf("invalid raw value: err = %v", err)
	}
}

func TestValidatePublishArgsFromViewBoundaries(t *testing.T) {
	base := publishArgs{Action: "publish"}
	validID := "view_" + strings.Repeat("a", maxIdentifierBytes-len("view_"))
	for _, tc := range []struct {
		name     string
		fromView *fromViewArgs
		wantErr  bool
	}{
		{"redacted empty object", &fromViewArgs{}, false},
		{"minimal valid", &fromViewArgs{ID: ptrString("view_1"), Version: ptrInt64(1)}, false},
		{"max id", &fromViewArgs{ID: ptrString(validID), Version: ptrInt64(math.MaxInt64)}, false},
		{"padded id at max", &fromViewArgs{ID: ptrString(" " + validID + " "), Version: ptrInt64(1)}, false},
		{"missing id", &fromViewArgs{Version: ptrInt64(1)}, true},
		{"missing version", &fromViewArgs{ID: ptrString("view_1")}, true},
		{"blank id", &fromViewArgs{ID: ptrString("   "), Version: ptrInt64(1)}, true},
		{"long id", &fromViewArgs{ID: ptrString(validID + "a"), Version: ptrInt64(1)}, true},
		{"zero version", &fromViewArgs{ID: ptrString("view_1"), Version: ptrInt64(0)}, true},
		{"negative version", &fromViewArgs{ID: ptrString("view_1"), Version: ptrInt64(-1)}, true},
		{"control id", &fromViewArgs{ID: ptrString("view_\u00001"), Version: ptrInt64(1)}, true},
		{"bidi id", &fromViewArgs{ID: ptrString("view_\u202e1"), Version: ptrInt64(1)}, true},
	} {
		args := base
		args.FromView = tc.fromView
		err := validatePublishArgs(args, "publish")
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", tc.name, err, tc.wantErr)
		}
	}
}

func TestValidatePublishArgsOpaqueIdentifiersAndContent(t *testing.T) {
	base := publishArgs{Action: "list"}
	valid := map[string]func(*publishArgs, string){
		"target_artifact_id": func(a *publishArgs, v string) { a.TargetArtifactID = v },
		"draft_id":           func(a *publishArgs, v string) { a.DraftID = v },
		"machine":            func(a *publishArgs, v string) { a.Machine = v },
		"source_path":        func(a *publishArgs, v string) { a.SourcePath = v },
		"cursor":             func(a *publishArgs, v string) { a.Cursor = v },
	}
	for name, set := range valid {
		for _, value := range []string{
			"opaque_/id:with.many-chars",
			"my machine (home)",
			"/Users/me/My Site/index.html",
			"C:\\Users\\me\\site",
			"cursor+/=abc",
			"\u4e2d\u6587-\U0001f680",
			strings.Repeat("x", 4096),
		} {
			args := base
			set(&args, value)
			if err := validatePublishArgs(args, "list"); err != nil {
				t.Errorf("%s %q rejected: %v", name, value, err)
			}
		}
		unsafe := []string{
			"a\x00b", "a\x01b", "a\tb", "a\nb", "a\rb",
			"a\x7fb", "a\u0080b", "a\u0085b", "a\u009fb",
			"a\u2028b", "a\u2029b", "a\ufeffb",
			"a\u061cb", "a\u200eb", "a\u200fb",
			"a\u202ab", "a\u202eb", "a\u2066b", "a\u2069b",
		}
		for _, value := range unsafe {
			args := base
			set(&args, value)
			if err := validatePublishArgs(args, "list"); err == nil {
				t.Errorf("%s %q accepted", name, value)
			}
		}
	}

	// Legitimate visible content is never rejected for containing control or bidi characters.
	args := publishArgs{
		Action:  "publish",
		Title:   "title\n\u202e",
		Summary: "\u0000\u0085",
		HTML:    "<p>a\u0000b\u202ec</p>",
		Note:    "\ufeffnote",
	}
	if err := validatePublishArgs(args, "publish"); err != nil {
		t.Fatalf("visible content rejected: %v", err)
	}
}

func TestValidatePublishArgsSourceExclusivity(t *testing.T) {
	valid := []publishArgs{
		{Action: "publish", HTML: "<p>x</p>"},
		{Action: "publish", SourcePath: "site"},
		{Action: "publish", FromView: &fromViewArgs{}},
		{Action: "publish", FromView: &fromViewArgs{ID: ptrString("view_1"), Version: ptrInt64(1)}},
		{Action: "publish", HTML: "   ", SourcePath: "site"},
		{Action: "", HTML: "<p>x</p>"},
		{Action: "list", HTML: "x", SourcePath: "site", FromView: &fromViewArgs{}},
		{Action: "withdraw", HTML: "x"},
	}
	for _, args := range valid {
		action := args.Action
		if action == "" {
			action = "publish"
		}
		if err := validatePublishArgs(args, action); err != nil {
			t.Errorf("%+v rejected: %v", args, err)
		}
	}
	invalid := []publishArgs{
		{Action: "publish"},
		{Action: "publish", HTML: "   "},
		{Action: "publish", HTML: "x", SourcePath: "site"},
		{Action: "publish", HTML: "x", FromView: &fromViewArgs{}},
		{Action: "publish", SourcePath: "site", FromView: &fromViewArgs{}},
		{Action: "publish", HTML: "x", SourcePath: "site", FromView: &fromViewArgs{}},
	}
	for _, args := range invalid {
		if err := validatePublishArgs(args, "publish"); err == nil {
			t.Errorf("%+v accepted", args)
		}
	}
}

func TestPreparePlanMatrix(t *testing.T) {
	actions := []string{"publish", "list", "withdraw", "unpublish", "state_list", "state_get", "state_set", "state_delete", "guest_append"}
	for _, action := range actions {
		for _, enabled := range []*bool{nil, ptrBool(false), ptrBool(true)} {
			args := map[string]any{"action": action}
			if action == "publish" {
				args["html"] = "<p>x</p>"
			}
			if enabled != nil {
				args["enabled"] = *enabled
			}
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			got, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(raw)})
			if err != nil {
				t.Fatalf("action=%s enabled=%v: %v", action, enabled, err)
			}
			plan, ok := got.(publishPlan)
			if !ok {
				t.Fatalf("action=%s: plan type %T", action, got)
			}
			want := publishPlan{Action: action}
			if enabled != nil {
				want.GuestAppend = "off"
				if *enabled {
					want.GuestAppend = "on"
				}
			}
			if plan != want {
				t.Errorf("action=%s enabled=%v: plan = %+v, want %+v", action, enabled, plan, want)
			}
		}
	}

	got, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(`{"html":"<p>x</p>"}`)})
	if err != nil || got != (publishPlan{Action: "publish"}) {
		t.Fatalf("default action plan = %+v, %v", got, err)
	}
	got, err = prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(`{"action":"","html":"<p>x</p>"}`)})
	if err != nil || got != (publishPlan{Action: "publish"}) {
		t.Fatalf("explicit empty action plan = %+v, %v", got, err)
	}
}

func TestPrepareReviewQueryBoundaries(t *testing.T) {
	validShares := []struct {
		args string
		want string
	}{
		{`{}`, `{"source_machine":"","source_session":"","include_revoked":false}`},
		{`{"source_machine":" mac-1 ","source_session":" sess-9 ","include_revoked":true}`, `{"source_machine":"mac-1","source_session":"sess-9","include_revoked":true}`},
		{`{"source_machine":"   ","source_session":"\u0085"}`, `{"source_machine":"","source_session":"","include_revoked":false}`},
		{`{"source_machine":"my machine (home)"}`, `{"source_machine":"my machine (home)","source_session":"","include_revoked":false}`},
		{`{"source_machine":"` + strings.Repeat("m", maxIdentifierBytes) + `"}`, `{"source_machine":"` + strings.Repeat("m", maxIdentifierBytes) + `","source_session":"","include_revoked":false}`},
	}
	for _, tc := range validShares {
		got, err := prepare(wire.MCPToolCallParams{Contribution: shares, Args: wire.MCPToolArguments(tc.args)})
		if err != nil {
			t.Errorf("shares %s rejected: %v", tc.args, err)
			continue
		}
		raw, err := json.Marshal(got)
		if err != nil || string(raw) != tc.want {
			t.Errorf("shares %s = %s, %v; want %s", tc.args, raw, err, tc.want)
		}
	}
	validComments := []struct {
		args string
		want string
	}{
		{`{"id":" rev_1 "}`, `{"id":"rev_1","section_key":"","include_comments":true}`},
		{`{"id":"rev_1","include_comments":true}`, `{"id":"rev_1","section_key":"","include_comments":true}`},
		{`{"id":"rev_1","include_comments":false}`, `{"id":"rev_1","section_key":"","include_comments":false}`},
		{`{"id":"rev_1","include_comments":null}`, `{"id":"rev_1","section_key":"","include_comments":true}`},
		{`{"id":"rev_1","section_key":" sec-api "}`, `{"id":"rev_1","section_key":"sec-api","include_comments":true}`},
		{`{"id":"rev_1","section_key":"\u0085"}`, `{"id":"rev_1","section_key":"","include_comments":true}`},
		{`{"id":"` + strings.Repeat("r", maxIdentifierBytes) + `","section_key":"` + strings.Repeat("s", maxIdentifierBytes) + `"}`, `{"id":"` + strings.Repeat("r", maxIdentifierBytes) + `","section_key":"` + strings.Repeat("s", maxIdentifierBytes) + `","include_comments":true}`},
	}
	for _, tc := range validComments {
		got, err := prepare(wire.MCPToolCallParams{Contribution: comments, Args: wire.MCPToolArguments(tc.args)})
		if err != nil {
			t.Errorf("comments %s rejected: %v", tc.args, err)
			continue
		}
		raw, err := json.Marshal(got)
		if err != nil || string(raw) != tc.want {
			t.Errorf("comments %s = %s, %v; want %s", tc.args, raw, err, tc.want)
		}
	}

	longID := strings.Repeat("x", maxIdentifierBytes+1)
	invalid := []struct {
		name         string
		contribution wire.MCPToolName
		args         string
	}{
		{"shares machine too long", shares, `{"source_machine":"` + longID + `"}`},
		{"shares session too long", shares, `{"source_session":"` + longID + `"}`},
		{"shares machine control", shares, `{"source_machine":"m\u00001"}`},
		{"shares session bidi", shares, `{"source_session":"s\u202e1"}`},
		{"comments missing id", comments, `{}`},
		{"comments blank id", comments, `{"id":"  "}`},
		{"comments id too long", comments, `{"id":"` + longID + `"}`},
		{"comments id control", comments, `{"id":"rev\u00001"}`},
		{"comments section too long", comments, `{"id":"rev","section_key":"` + longID + `"}`},
		{"comments section control", comments, `{"id":"rev","section_key":"sec\u007f1"}`},
		{"comments section bidi", comments, `{"id":"rev","section_key":"sec\u20671"}`},
	}
	for _, tc := range invalid {
		if _, err := prepare(wire.MCPToolCallParams{Contribution: tc.contribution, Args: wire.MCPToolArguments(tc.args)}); err == nil {
			t.Errorf("%s accepted", tc.name)
		}
	}
}

func TestHasUnsafeControlOrBidiAndOptionalIdentifier(t *testing.T) {
	for _, clean := range []string{"", "mac-1", "sess_9", "view_1", "\u4e2d\u6587", "a b", "a/b:c.d_e-f", "C:\\Users\\me\\site"} {
		if hasUnsafeControlOrBidi(clean) {
			t.Errorf("hasUnsafeControlOrBidi(%q) = true, want false", clean)
		}
	}
	for _, unsafe := range []string{
		"a\x00b", "a\x1fb", "a\tb", "a\nb", "a\rb",
		"a\x7fb", "a\u0080b", "a\u0085b", "a\u009fb",
		"a\u2028b", "a\u2029b", "a\ufeffb",
		"a\u061cb", "a\u200eb", "a\u200fb",
		"a\u202ab", "a\u202eb", "a\u2066b", "a\u2069b",
		"a\xffb", "\xff",
	} {
		if !hasUnsafeControlOrBidi(unsafe) {
			t.Errorf("hasUnsafeControlOrBidi(%q) = false, want true", unsafe)
		}
	}
	for _, tc := range []struct {
		name    string
		value   string
		wantErr bool
	}{
		{"empty optional", "", false},
		{"at limit", strings.Repeat("x", maxIdentifierBytes), false},
		{"over limit", strings.Repeat("x", maxIdentifierBytes+1), true},
		{"invalid utf8", "a\xffb", true},
		{"bidi", "a\u202eb", true},
		{"control", "a\nb", true},
	} {
		err := validateOptionalIdentifier("field", tc.value)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: validateOptionalIdentifier err = %v, wantErr %v", tc.name, err, tc.wantErr)
		}
	}
}

func TestCallErrorContractAndNilArgs(t *testing.T) {
	for _, tc := range []struct {
		name         string
		contribution wire.MCPToolName
		args         wire.MCPToolArguments
		wantErr      string
	}{
		{"publish empty", publish, nil, "specify exactly one"},
		{"comments empty", comments, nil, "id is required"},
		{"publish invalid", publish, wire.MCPToolArguments(`{"action":"drop"}`), "invalid action"},
	} {
		_, err := call(context.Background(), wire.MCPToolCallParams{Contribution: tc.contribution, Args: tc.args})
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != "invalid_params" || !strings.Contains(extErr.Message, tc.wantErr) {
			t.Errorf("%s: err = %#v, want invalid_params containing %q", tc.name, err, tc.wantErr)
		}
	}
	res, err := call(context.Background(), wire.MCPToolCallParams{Contribution: shares, Args: nil})
	if err != nil {
		t.Fatalf("shares nil args: %v", err)
	}
	if res.Text != `{"source_machine":"","source_session":"","include_revoked":false}` {
		t.Fatalf("shares nil args text = %q", res.Text)
	}
	res, err = call(context.Background(), wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(`{"action":"list"}`)})
	if err != nil || res.Text != `{"action":"list"}` {
		t.Fatalf("publish list = %q, %v", res.Text, err)
	}
	res, err = call(context.Background(), wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(`{"action":"guest_append","enabled":false}`)})
	if err != nil || res.Text != `{"action":"guest_append","guest_append":"off"}` {
		t.Fatalf("guest_append off = %q, %v", res.Text, err)
	}
}

func TestRenderDeterministicBoundaries(t *testing.T) {
	t.Run("body size boundary", func(t *testing.T) {
		body := paddedJSON(`{"reviews":[]}`, maxRenderBodyBytes)
		req := httptest.NewRequest(http.MethodPost, "/shares", strings.NewReader(body))
		rec := httptest.NewRecorder()
		render(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("body at limit: status = %d", rec.Code)
		}
		req = httptest.NewRequest(http.MethodPost, "/shares", strings.NewReader(body+" "))
		rec = httptest.NewRecorder()
		render(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("body over limit: status = %d, want 413", rec.Code)
		}
	})

	t.Run("depth boundary", func(t *testing.T) {
		okBody := `{"reviews":[],"extra":` + nestedArrays(maxJSONDepth-1) + `}`
		req := httptest.NewRequest(http.MethodPost, "/shares", strings.NewReader(okBody))
		rec := httptest.NewRecorder()
		render(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("depth at limit: status = %d", rec.Code)
		}
		deepBody := `{"reviews":[],"extra":` + nestedArrays(maxJSONDepth) + `}`
		req = httptest.NewRequest(http.MethodPost, "/shares", strings.NewReader(deepBody))
		rec = httptest.NewRecorder()
		render(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("depth over limit: status = %d, want 400", rec.Code)
		}
	})

	t.Run("methods paths and missing parts", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions} {
			for _, path := range []string{"/shares", "/comments", "/summary"} {
				req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
				rec := httptest.NewRecorder()
				render(rec, req)
				if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
					t.Errorf("%s %s: status=%d Allow=%q", method, path, rec.Code, rec.Header().Get("Allow"))
				}
			}
		}
		for _, path := range []string{"/", "/shares/", "/health", "/comments/1", "/SUMMARY"} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
			rec := httptest.NewRecorder()
			render(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Errorf("POST %s: status = %d, want 404", path, rec.Code)
			}
		}
		req := httptest.NewRequest(http.MethodPost, "/shares", strings.NewReader(`{}`))
		req.URL = nil
		rec := httptest.NewRecorder()
		render(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("nil URL: status = %d, want 400", rec.Code)
		}
	})

	t.Run("duplicate keys at nested levels", func(t *testing.T) {
		for _, body := range []string{
			`{"reviews":[],"reviews":[]}`,
			`{"reviews":[{"id":"a","id":"b"}]}`,
			`{"review":{"id":"a","id":"b"}}`,
			`{"review":{},"comments":[{"id":"c1","id":"c2"}]}`,
			`{"review":{},"events":[{"id":"e1","note":"a","note":"b"}]}`,
			`{"review":{},"section_titles":{"s":"a","s":"b"}}`,
		} {
			path := "/shares"
			if strings.Contains(body, "review") && !strings.Contains(body, "reviews") {
				path = "/comments"
			}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			rec := httptest.NewRecorder()
			render(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s on %s: status = %d, want 400", body, path, rec.Code)
			}
		}
	})

	t.Run("null members and additive fields", func(t *testing.T) {
		for _, tc := range []struct {
			path string
			body string
		}{
			{"/shares", `{"reviews":[null]}`},
			{"/comments", `{"review":null,"comments":[null],"events":[null],"section_titles":null}`},
			{"/summary", `{"review":{"id":"r1","future":1},"comments":[{"id":"c1"}]}`},
		} {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			render(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("%s %s: status = %d", tc.path, tc.body, rec.Code)
			}
			if rec.Header().Get("Content-Type") != "application/json" {
				t.Errorf("%s: Content-Type = %q", tc.path, rec.Header().Get("Content-Type"))
			}
			var rendered string
			if err := json.Unmarshal(rec.Body.Bytes(), &rendered); err != nil {
				t.Errorf("%s: invalid JSON response %q: %v", tc.path, rec.Body.String(), err)
			}
			if !strings.HasSuffix(rec.Body.String(), "\n") {
				t.Errorf("%s: response lacks trailing newline", tc.path)
			}
		}
	})

	t.Run("invalid field types and trailing data", func(t *testing.T) {
		for _, tc := range []struct {
			path string
			body string
		}{
			{"/shares", `{"reviews":[]} []`},
			{"/shares", `{"reviews":"not-a-list"}`},
			{"/shares", `{"reviews":[{"comment_count":"many"}]}`},
			{"/comments", `{"review":{"created_at":"not-a-time"}}`},
			{"/comments", `{"review":{"locked":"yes"}}`},
			{"/comments", `{"review":{},"comments":[{"quote_start":1.5}]}`},
			{"/summary", `[]`},
			{"/summary", `null`},
		} {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			render(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s %s: status = %d, want 400", tc.path, tc.body, rec.Code)
			}
		}
	})

	t.Run("summary omits comments and comments include them", func(t *testing.T) {
		body := `{"review":{"id":"r1","title":"Spec","status":"active"},"comments":[{"id":"c1","section_key":"sec-1","author_name":"Alice","body":"secret body"}]}`
		for _, tc := range []struct {
			path    string
			want    string
			notWant string
		}{
			{"/summary", "comments: omitted (include_comments=false)", "secret body"},
			{"/comments", "comments (1):", "comments: omitted"},
		} {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(body))
			rec := httptest.NewRecorder()
			render(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status = %d", tc.path, rec.Code)
			}
			var text string
			if err := json.Unmarshal(rec.Body.Bytes(), &text); err != nil {
				t.Fatalf("%s: decode response: %v", tc.path, err)
			}
			if !strings.Contains(text, tc.want) || strings.Contains(text, tc.notWant) {
				t.Fatalf("%s: output = %q, want %q without %q", tc.path, text, tc.want, tc.notWant)
			}
		}
	})
}

func TestRenderRejectsOversizedCollections(t *testing.T) {
	repeatObjects := func(prefix string, count int, suffix string) string {
		return prefix + strings.Repeat("{},", count-1) + "{}" + suffix
	}
	for _, tc := range []struct {
		name   string
		path   string
		body   string
		status int
	}{
		{"reviews at limit", "/shares", repeatObjects(`{"reviews":[`, maxRenderReviews, `]}`), http.StatusOK},
		{"reviews over limit", "/shares", repeatObjects(`{"reviews":[`, maxRenderReviews+1, `]}`), http.StatusBadRequest},
		{"comments at limit", "/comments", repeatObjects(`{"review":{},"comments":[`, maxRenderComments, `]}`), http.StatusOK},
		{"comments over limit", "/comments", repeatObjects(`{"review":{},"comments":[`, maxRenderComments+1, `]}`), http.StatusBadRequest},
		{"events at limit", "/comments", repeatObjects(`{"review":{},"events":[`, maxRenderEvents, `]}`), http.StatusOK},
		{"events over limit", "/comments", repeatObjects(`{"review":{},"events":[`, maxRenderEvents+1, `]}`), http.StatusBadRequest},
		{"unknown token flood", "/shares", repeatObjects(`{"reviews":[],"extra":[`, 600000, `]}`), http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		render(rec, req)
		if rec.Code != tc.status {
			t.Errorf("%s: status = %d, want %d", tc.name, rec.Code, tc.status)
		}
	}

	// A large but valid section title map stays accepted within the token budget.
	var titles strings.Builder
	titles.WriteString(`{"review":{},"section_titles":{`)
	const sections = 100000
	for i := range sections {
		if i > 0 {
			titles.WriteByte(',')
		}
		fmt.Fprintf(&titles, `"sec-%d":"Title %d"`, i, i)
	}
	titles.WriteString(`}}`)
	req := httptest.NewRequest(http.MethodPost, "/comments", strings.NewReader(titles.String()))
	rec := httptest.NewRecorder()
	render(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("large section_titles: status = %d, want 200", rec.Code)
	}
}

func TestPublishValueNestedCollectionsNotCappedByRenderLimits(t *testing.T) {
	value := `{"reviews":[` + strings.Repeat("0,", maxRenderReviews) + `0],"comments":[` + strings.Repeat("0,", maxRenderComments) + `0]}`
	args := `{"action":"state_set","scope":"mine","key":"k","value":` + value + `}`
	if len(value) > maxStateValueBytes {
		t.Fatalf("test value is %d bytes, exceeds %d", len(value), maxStateValueBytes)
	}
	if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(args)}); err != nil {
		t.Fatalf("nested collections in state value rejected: %v", err)
	}
	// A dense but valid 256 KiB value stays inside the tool argument token budget.
	elements := (maxStateValueBytes - 1) / 2
	dense := "[" + strings.Repeat("0,", elements-1) + "0]"
	if len(dense) != maxStateValueBytes-1 {
		t.Fatalf("dense value is %d bytes, want %d", len(dense), maxStateValueBytes-1)
	}
	args = `{"action":"state_set","scope":"mine","key":"k","value":` + dense + `}`
	if _, err := prepare(wire.MCPToolCallParams{Contribution: publish, Args: wire.MCPToolArguments(args)}); err != nil {
		t.Fatalf("dense value at limit rejected: %v", err)
	}
}

func TestManifestToolContracts(t *testing.T) {
	var parsed struct {
		Contributes struct {
			Tools []struct {
				ID                string          `json:"id"`
				Access            string          `json:"access"`
				Audience          string          `json:"audience"`
				Description       string          `json:"description"`
				VisibleTextFields []string        `json:"visible_text_fields"`
				InputSchema       json.RawMessage `json:"input_schema"`
			} `json:"mcp_tools"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(Manifest, &parsed); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	wantIDs := []string{"webpublishing_publish", "webpublishing_shares_list", "webpublishing_comments_get"}
	if len(parsed.Contributes.Tools) != len(wantIDs) {
		t.Fatalf("tools = %d, want %d", len(parsed.Contributes.Tools), len(wantIDs))
	}
	for i, tool := range parsed.Contributes.Tools {
		if tool.ID != wantIDs[i] {
			t.Errorf("tool[%d] id = %q, want %q", i, tool.ID, wantIDs[i])
		}
		if strings.TrimSpace(tool.Description) == "" {
			t.Errorf("tool %s has empty description", tool.ID)
		}
		if tool.Access != "read" {
			t.Errorf("tool %s access = %q, want read", tool.ID, tool.Access)
		}
		var schema struct {
			Type       string                    `json:"type"`
			Properties map[string]map[string]any `json:"properties"`
			Required   []string                  `json:"required"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Errorf("tool %s schema: %v", tool.ID, err)
			continue
		}
		if schema.Type != "object" || len(schema.Properties) == 0 {
			t.Errorf("tool %s schema type=%q properties=%d", tool.ID, schema.Type, len(schema.Properties))
		}
		for _, field := range tool.VisibleTextFields {
			if _, ok := schema.Properties[field]; !ok {
				t.Errorf("tool %s visible_text_fields %q missing from schema", tool.ID, field)
			}
		}
		if tool.ID == "webpublishing_comments_get" {
			if len(schema.Required) != 1 || schema.Required[0] != "id" {
				t.Errorf("comments schema required = %v, want [id]", schema.Required)
			}
		}
	}
}

func TestRenderCollectionLimitsCaseFolding(t *testing.T) {
	repeatObjects := func(prefix string, count int, suffix string) string {
		return prefix + strings.Repeat("{},", count-1) + "{}" + suffix
	}
	for _, tc := range []struct {
		name   string
		path   string
		prefix string
		suffix string
		limit  int
	}{
		{"ascii Reviews", "/shares", `{"Reviews":[`, `]}`, maxRenderReviews},
		{"ascii Comments", "/comments", `{"review":{},"Comments":[`, `]}`, maxRenderComments},
		{"ascii Events", "/comments", `{"review":{},"Events":[`, `]}`, maxRenderEvents},
		{"unicode Review\u017f", "/shares", "{\"Review\u017f\":[", `]}`, maxRenderReviews},
		{"unicode Comment\u017f", "/comments", "{\"review\":{},\"Comment\u017f\":[", `]}`, maxRenderComments},
		{"unicode Event\u017f", "/comments", "{\"review\":{},\"Event\u017f\":[", `]}`, maxRenderEvents},
	} {
		atLimit := repeatObjects(tc.prefix, tc.limit, tc.suffix)
		budget := &jsonValidationBudget{maxTokens: maxJSONTokens, collectionLimits: renderCollectionLimits}
		if err := validateJSONObject([]byte(atLimit), maxJSONDepth, nil, nil, budget); err != nil {
			t.Errorf("%s at limit rejected: %v", tc.name, err)
		}
		over := repeatObjects(tc.prefix, tc.limit+1, tc.suffix)
		if err := validateJSONObject([]byte(over), maxJSONDepth, nil, nil, &jsonValidationBudget{maxTokens: maxJSONTokens, collectionLimits: renderCollectionLimits}); err == nil {
			t.Errorf("%s over limit accepted by validation", tc.name)
		}
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(over))
		rec := httptest.NewRecorder()
		render(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s over limit: status = %d, want 400", tc.name, rec.Code)
		}
		small := repeatObjects(tc.prefix, 2, tc.suffix)
		req = httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(small))
		rec = httptest.NewRecorder()
		render(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s small payload: status = %d, want 200", tc.name, rec.Code)
		}
	}
}

func TestRemoveStaleSocketBoundaries(t *testing.T) {
	t.Run("missing path is allowed", func(t *testing.T) {
		if err := removeStaleSocket(filepath.Join(t.TempDir(), "missing.sock")); err != nil {
			t.Fatalf("missing path: %v", err)
		}
	})
	t.Run("regular file is refused and preserved", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "file.sock")
		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := removeStaleSocket(path); err == nil {
			t.Fatal("regular file accepted")
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "keep" {
			t.Fatalf("regular file changed: %q, %v", got, err)
		}
	})
	t.Run("directory is refused and preserved", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "dir.sock")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := removeStaleSocket(path); err == nil {
			t.Fatal("directory accepted")
		}
		if info, err := os.Lstat(path); err != nil || !info.IsDir() {
			t.Fatalf("directory changed: %v, %v", info, err)
		}
	})
	t.Run("symlink is refused and preserved", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "target.txt")
		link := filepath.Join(dir, "link.sock")
		if err := os.WriteFile(target, []byte("intact"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatalf("symlink: %v", err)
		}
		if err := removeStaleSocket(link); err == nil {
			t.Fatal("symlink accepted")
		}
		if _, err := os.Lstat(link); err != nil {
			t.Fatalf("symlink removed: %v", err)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "intact" {
			t.Fatalf("symlink target changed: %q, %v", got, err)
		}
	})
	if runtime.GOOS != "windows" {
		t.Run("stale unix socket is removed", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "stale.sock")
			ln, err := net.Listen("unix", path)
			if err != nil {
				t.Skipf("unix socket unavailable: %v", err)
			}
			if err := ln.Close(); err != nil {
				t.Fatal(err)
			}
			if err := removeStaleSocket(path); err != nil {
				t.Fatalf("stale socket: %v", err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stale socket still present: %v", err)
			}
		})
	}
}

func TestRunMissingSocketEnv(t *testing.T) {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		t.Skip("test binary invoked in manifest mode")
	}
	for _, name := range []string{
		"PERSONA_EXTENSION_SOCKET", "PERSONA_PLUGIN_SOCKET",
		"JARVIS_EXTENSION_SOCKET", "JARVIS_PLUGIN_SOCKET",
	} {
		t.Setenv(name, "")
	}
	if err := Run(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "missing extension HTTP socket") {
		t.Fatalf("Run without socket env = %v, want missing socket error", err)
	}
}

func TestRunRejectsBlankSocket(t *testing.T) {
	for _, socket := range []string{"", "   ", "\t"} {
		if err := run(context.Background(), strings.NewReader(""), io.Discard, socket, Program()); err == nil || !strings.Contains(err.Error(), "missing extension HTTP socket") {
			t.Errorf("run(%q) = %v, want missing socket error", socket, err)
		}
	}
	if err := run(nil, strings.NewReader(""), io.Discard, "", Program()); err == nil {
		t.Fatal("run(nil ctx, blank socket) succeeded")
	}
}

func TestProgramHandlerRouting(t *testing.T) {
	program := Program()
	if program.ID != "web-publishing" || program.Version != "1.0.0" || program.HTTP == nil || program.Manifest == nil {
		t.Fatalf("unexpected program: id=%q version=%q", program.ID, program.Version)
	}
	var manifestFields map[string]json.RawMessage
	if err := json.Unmarshal(program.Manifest, &manifestFields); err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	var manifestVersion string
	if err := json.Unmarshal(manifestFields["version"], &manifestVersion); err != nil || manifestVersion != program.Version {
		t.Fatalf("manifest version = %q, err = %v, want %q", manifestVersion, err, program.Version)
	}
	for _, stripped := range []string{"tags", "replaces", "icon"} {
		if _, ok := manifestFields[stripped]; ok {
			t.Errorf("packaged manifest still has %q", stripped)
		}
	}
	handler, ok := program.Namespaces[ext.MCPToolsNamespace]
	if !ok || handler == nil {
		t.Fatal("missing mcp_tools namespace handler")
	}
	ctx := context.Background()
	params := func(contribution, args string) json.RawMessage {
		return json.RawMessage(`{"contribution":"` + contribution + `","args":` + args + `}`)
	}
	res, err := handler(ctx, "call", params(publish, `{"action":"list"}`))
	if err != nil {
		t.Fatalf("call publish: %v", err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var decoded wire.MCPToolCallResult
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.Text != `{"action":"list"}` {
		t.Fatalf("handler result = %s, %v", raw, err)
	}
	if _, err := handler(ctx, "call", params("unknown_tool", `{}`)); err == nil {
		t.Fatal("unknown contribution accepted")
	}
	if _, err := handler(ctx, "other", params(publish, `{}`)); err == nil {
		t.Fatal("unknown method accepted")
	}
}
