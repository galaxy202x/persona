package todocli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Every command is exactly one admin route, and every admin route has a command.
func TestProjectCommandsMatchAdminRoutes(t *testing.T) {
	var got []string
	for _, c := range projectCommands {
		got = append(got, c.method+" "+projectAdminBase+strings.NewReplacer("{arg}", "{x}").Replace(c.path))
		if c.argPath != "" {
			got = append(got, c.method+" "+projectAdminBase+strings.NewReplacer("{arg}", "{x}").Replace(c.argPath))
		}
	}
	norm := func(p string) string {
		for _, n := range []string{"{credential}", "{seq}", "{digest}", "{claim}"} {
			p = strings.ReplaceAll(p, n, "{x}")
		}
		return p
	}
	var want []string
	for _, r := range assistantwire.ProjectTodoAdminRoutes {
		want = append(want, norm(r))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("commands %v\nroutes %v", got, want)
	}
}

func TestProjectRequestParsing(t *testing.T) {
	_, m, p, b, _, mgr, err := projectRequest([]string{"stop", "--scope", "pts_0001", "--manager", "mgr-synth"}, strings.NewReader(""))
	if err != nil || m != "POST" || p != projectAdminBase+"/pts_0001/stop" || string(b) != "{}" || mgr != "mgr-synth" {
		t.Fatalf("stop: %s %s %s %s %v", m, p, b, mgr, err)
	}
	_, m, p, b, _, _, err = projectRequest([]string{"freeze", "--scope", "pts_0001", "--body", "-"}, strings.NewReader(`{"s_sha":"x"}`))
	if err != nil || m != "POST" || string(b) != `{"s_sha":"x"}` || p != projectAdminBase+"/pts_0001/freeze" {
		t.Fatalf("freeze: %v", err)
	}
	_, m, p, b, _, _, err = projectRequest([]string{"approval-status", "--scope", "pts_0001", "--arg", "abc123"}, strings.NewReader(""))
	if err != nil || m != "GET" || b != nil || p != projectAdminBase+"/pts_0001/approvals/abc123" {
		t.Fatalf("status: %v", err)
	}
	for _, bad := range [][]string{
		{"unknown"}, {"stop"}, {"freeze", "--scope", "pts_0001"}, {"freeze", "--scope", "../x", "--body", "-"},
		{"export", "--scope", "pts_0001", "--body", "-"}, {"approval-status", "--scope", "pts_0001"},
		{"freeze", "--scope", "pts_0001", "--body", "-", "extra"},
	} {
		if _, _, _, _, _, _, err := projectRequest(bad, strings.NewReader("not json")); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
}

// catchup-window: the four calls parse, and only they print a structured error on stdout.
func TestProjectCatchupWindowCLI(t *testing.T) {
	_, m, p, b, _, _, err := projectRequest([]string{"catchup-window", "open", "--scope", "pts_0001", "--body", "-"}, strings.NewReader(`{"item":1}`))
	if err != nil || m != "POST" || p != projectAdminBase+"/pts_0001/catchup-window/open" || string(b) != `{"item":1}` {
		t.Fatalf("open: %s %s %v", m, p, err)
	}
	if _, m, p, _, _, _, err = projectRequest([]string{"catchup-window", "status", "--scope", "pts_0001"}, nil); err != nil || m != "GET" || p != projectAdminBase+"/pts_0001/catchup-window" {
		t.Fatalf("status by scope: %s %v", p, err)
	}
	if _, _, p, _, _, _, err = projectRequest([]string{"catchup-window", "status", "--scope", "pts_0001", "--arg", "ptq_01"}, nil); err != nil || p != projectAdminBase+"/pts_0001/catchup-window/ptq_01" {
		t.Fatalf("status by claim: %s %v", p, err)
	}
	for _, bad := range [][]string{{"catchup-window"}, {"catchup-window", "renew", "--scope", "pts_0001"}, {"catchup-window", "close", "--scope", "pts_0001"}} {
		if _, _, _, _, _, _, err := projectRequest(bad, strings.NewReader("")); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
	body := `{"error":{"code":"catchup_in_progress","layer":"admin","retryable":false,"detail":{"claim_id":"ptq_0000000000000001"}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("synthetic-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = runProject(context.Background(), []string{"catchup-window", "close", "--scope", "pts_0001", "--body", "-", "--hub", srv.URL, "--token-file", tok},
		strings.NewReader(`{"claim_id":"ptq_0000000000000001"}`), &out)
	var got struct {
		HTTPStatus int `json:"http_status"`
		Error      struct {
			Code   string         `json:"code"`
			Detail map[string]any `json:"detail"`
		} `json:"error"`
	}
	if err == nil || json.Unmarshal(out.Bytes(), &got) != nil || got.HTTPStatus != 409 || got.Error.Code != "catchup_in_progress" ||
		got.Error.Detail["claim_id"] != "ptq_0000000000000001" || strings.Contains(out.String(), "synthetic-token") {
		t.Fatalf("structured error: %v %q", err, out.String())
	}
	out.Reset()
	if err := runProject(context.Background(), []string{"stop", "--scope", "pts_0001", "--hub", srv.URL, "--token-file", tok}, strings.NewReader(""), &out); err == nil || out.Len() != 0 {
		t.Fatalf("other commands unchanged: %v %q", err, out.String())
	}
}

// A refusal body that echoes the caller's credential (the token, or any ptc_ credential) in code, layer or detail never
// reaches stdout or the error text; only identifier-shaped codes and whitelisted detail fields survive, and an
// unreadable body is code "unrecognized" with nothing else. Synthetic credentials only.
func TestCatchupRefusalNeverEchoesCredentials(t *testing.T) {
	const token = "synthetic0token0abcdef0123456789"
	const ptc = "ptc_00000000000000000000000000000000"
	claim := "ptq_0000000000000001"
	cases := []struct {
		name, body, code string
		detail           map[string]any
	}{
		{"token as code", `{"error":{"code":"` + token + `","layer":"admin","retryable":true,"detail":{"claim_id":"` + claim + `"}}}`, "unrecognized", nil},
		{"ptc as code", `{"error":{"code":"` + ptc + `","layer":"admin"}}`, "unrecognized", nil},
		{"token as layer", `{"error":{"code":"catchup_in_progress","layer":"` + token + `","retryable":true}}`, "unrecognized", nil},
		{"ptc as layer", `{"error":{"code":"catchup_in_progress","layer":"` + ptc + `"}}`, "unrecognized", nil},
		{"credentials in detail", `{"error":{"code":"catchup_in_progress","layer":"admin","detail":{"claim_id":"` + ptc + `","extra":"` + token + `","nested":{"t":"` + ptc + `"}}}}`, "catchup_in_progress", map[string]any{}},
		{"unknown detail fields dropped", `{"error":{"code":"catchup_claim_held","layer":"admin","detail":{"claim_id":"` + claim + `","leak":"` + ptc + `","generation":3,"status":"stopped"}}}`, "catchup_claim_held", map[string]any{"claim_id": claim, "generation": float64(3), "status": "stopped"}},
		{"bad code shape", `{"error":{"code":"Catchup In Progress!","layer":"admin"}}`, "unrecognized", nil},
		{"not json", "upstream said " + token + " " + ptc, "unrecognized", nil},
		{"no error code", `{"error":{"layer":"admin","detail":{"claim_id":"` + claim + `"}}}`, "unrecognized", nil},
		{"no error object", `{"message":"` + ptc + `"}`, "unrecognized", nil},
	}
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		body = c.body
		var out bytes.Buffer
		err := runProject(context.Background(), []string{"catchup-window", "close", "--scope", "pts_0001", "--body", "-", "--hub", srv.URL, "--token-file", tok},
			strings.NewReader(`{"claim_id":"`+claim+`"}`), &out)
		if err == nil {
			t.Fatalf("%s: no error", c.name)
		}
		for _, leak := range []string{token, "ptc_"} {
			if strings.Contains(out.String(), leak) || strings.Contains(err.Error(), leak) {
				t.Errorf("%s: credential echoed: stdout %q err %q", c.name, out.String(), err.Error())
			}
		}
		if err.Error() != "catchup-window refused: "+c.code {
			t.Errorf("%s: err %q", c.name, err.Error())
		}
		var got struct {
			HTTPStatus int                        `json:"http_status"`
			Error      map[string]json.RawMessage `json:"error"`
		}
		if json.Unmarshal(out.Bytes(), &got) != nil || got.HTTPStatus != 409 {
			t.Errorf("%s: stdout %q", c.name, out.String())
			continue
		}
		var code string
		_ = json.Unmarshal(got.Error["code"], &code)
		if code != c.code {
			t.Errorf("%s: code %q", c.name, code)
		}
		var detail map[string]any
		_ = json.Unmarshal(got.Error["detail"], &detail)
		if c.detail == nil {
			if string(got.Error["layer"]) != `""` || string(got.Error["retryable"]) != "false" || len(detail) != 0 {
				t.Errorf("%s: unrecognized keeps fields: %q", c.name, out.String())
			}
		} else if len(detail) != len(c.detail) {
			t.Errorf("%s: detail %v want %v", c.name, detail, c.detail)
		} else {
			for k, v := range c.detail {
				if detail[k] != v {
					t.Errorf("%s: detail %v want %v", c.name, detail, c.detail)
				}
			}
		}
	}
}
