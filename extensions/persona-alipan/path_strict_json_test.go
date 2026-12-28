package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestValidateRemotePathAllowsDotsInsideNames(t *testing.T) {
	for _, p := range []string{
		"/reports/v1..v2",
		"/a/...",
		"/notes/file..txt",
		"/.hidden/..config",
		"/中文/版本..草稿",
	} {
		if err := validateRemotePath(p); err != nil {
			t.Fatalf("legitimate remote path %q rejected: %v", p, err)
		}
	}
	for _, p := range []string{"/../etc", "/a/../b", "/a/..", "..", `\a\..\b`, "/a/ .. /b"} {
		if err := validateRemotePath(p); err == nil {
			t.Fatalf("traversal path %q accepted", p)
		}
	}
}

func TestStrictJSONAcceptsLargeAdditiveNumbers(t *testing.T) {
	for _, raw := range []string{
		`{"path":"/a","future":1e400}`,
		`{"path":"/a","future":1234567890123456789012345678901234567890}`,
	} {
		args, err := parseArgs([]byte(raw))
		if err != nil {
			t.Fatalf("parseArgs rejected additive numeric field in %s: %v", raw, err)
		}
		if args.Path != "/a" {
			t.Fatalf("parseArgs path=%q want /a", args.Path)
		}
	}
	if _, err := decodeHubConfig([]byte(`{"require_confirmation":true,"future":1e400}`)); err != nil {
		t.Fatalf("decodeHubConfig rejected additive numeric field: %v", err)
	}
	in, err := decodeEnvelope([]byte(`{"name":"personaalipan_ls","args":{"path":"/a"},"future":1e400}`))
	if err != nil {
		t.Fatalf("decodeEnvelope rejected additive numeric field: %v", err)
	}
	if in.Name != "personaalipan_ls" {
		t.Fatalf("decodeEnvelope name=%q", in.Name)
	}
	for _, raw := range []string{
		`{"limit":1e400}`,
		`{"limit":999999999999999999999}`,
	} {
		if _, err := parseArgs([]byte(raw)); err == nil {
			t.Fatalf("parseArgs accepted out-of-range known integer %s", raw)
		}
	}
}

func TestNativeListRejectsUnsafeRemotePath(t *testing.T) {
	var listCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"resource_drive_id": "driveR"})
	})
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		listCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
	})
	a, srv := newNativeTestClient(t, mux)
	defer srv.Close()

	badPaths := []string{
		"/a" + string(rune(0x202e)) + "b",
		"/a" + string(rune(10)) + "b",
		"/a/../b",
	}
	for _, p := range badPaths {
		out, err := a.nativeList(context.Background(), toolArgs{Path: p})
		if err != nil {
			t.Fatal(err)
		}
		m, ok := out.(map[string]any)
		if !ok || m["ok"] != false || m["error"] != "bad_path" {
			t.Fatalf("nativeList(%q)=%+v want bad_path", p, out)
		}
	}
	if got := listCalls.Load(); got != 0 {
		t.Fatalf("unsafe path reached file list endpoint %d times", got)
	}
}

func TestTruncatedDirectoryListingReportsTruncation(t *testing.T) {
	var creates atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"resource_drive_id": "driveR"})
	})
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []map[string]any{
				{"file_id": "other", "name": "other", "type": "folder"},
			},
			"next_marker": "cycling-marker",
		})
	})
	mux.HandleFunc("/adrive/v2/file/createWithFolders", func(w http.ResponseWriter, r *http.Request) {
		creates.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"file_id": "newid", "name": "target", "type": "folder"})
	})
	a, srv := newNativeTestClient(t, mux)
	defer srv.Close()

	out, err := a.nativeList(context.Background(), toolArgs{Path: "/target"})
	if err != nil {
		t.Fatal(err)
	}
	listResp := out.(map[string]any)
	if listResp["ok"] != false {
		t.Fatalf("nativeList accepted truncated listing: %+v", listResp)
	}
	if msg, _ := listResp["message"].(string); !strings.Contains(msg, "truncated") {
		t.Fatalf("nativeList message=%q want truncated listing error", msg)
	}

	mk, err := a.nativeMkdir(context.Background(), toolArgs{Path: "/target"})
	if err != nil {
		t.Fatal(err)
	}
	mkResp := mk.(map[string]any)
	if mkResp["ok"] != false {
		t.Fatalf("nativeMkdir accepted truncated listing: %+v", mkResp)
	}
	if msg, _ := mkResp["message"].(string); !strings.Contains(msg, "truncated") {
		t.Fatalf("nativeMkdir message=%q want truncated listing error", msg)
	}
	if got := creates.Load(); got != 0 {
		t.Fatalf("createWithFolders called %d times after a truncated listing", got)
	}
}

func TestNativeShareCreatePrefersFolderAndExactCaseOnDuplicates(t *testing.T) {
	var gotBody map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"resource_drive_id": "driveR"})
	})
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{
			{"file_id": "file-docs", "name": "docs", "type": "file"},
			{"file_id": "folder-docs", "name": "docs", "type": "folder"},
			{"file_id": "folder-report", "name": "report.pdf", "type": "folder"},
			{"file_id": "file-report", "name": "Report.pdf", "type": "file"},
		}})
	})
	mux.HandleFunc("/adrive/v2/share_link/create", func(w http.ResponseWriter, r *http.Request) {
		gotBody = nil
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"share_id": "s1", "share_url": "https://www.aliyundrive.com/s/abc", "share_pwd": "9k2p",
		})
	})
	a, srv := newNativeTestClient(t, mux)
	defer srv.Close()

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/docs", "folder-docs"},
		{"/Report.pdf", "file-report"},
	} {
		text, err := a.callTool(context.Background(), "personaalipan_share_create",
			[]byte(`{"path":"`+tc.path+`","password":"9k2p"}`), false)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(text), &m); err != nil {
			t.Fatal(err)
		}
		if m["ok"] != true {
			t.Fatalf("share %s failed: %s", tc.path, text)
		}
		ids, _ := gotBody["file_id_list"].([]any)
		if len(ids) != 1 || ids[0] != tc.want {
			t.Fatalf("share %s file_id_list=%v want [%s]", tc.path, gotBody["file_id_list"], tc.want)
		}
	}
}

func TestNativeShareCreateResolvesFilePath(t *testing.T) {
	var gotBody map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"resource_drive_id": "driveR"})
	})
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ParentFileID string `json:"parent_file_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.ParentFileID {
		case "root":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{
				{"file_id": "fld1", "name": "docs", "type": "folder"},
			}})
		case "fld1":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{
				{"file_id": "file1", "name": "report.pdf", "type": "file", "size": 42},
			}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		}
	})
	mux.HandleFunc("/adrive/v2/share_link/create", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"share_id": "s1", "share_url": "https://www.aliyundrive.com/s/abc", "share_pwd": "9k2p",
		})
	})
	a, srv := newNativeTestClient(t, mux)
	defer srv.Close()

	text, err := a.callTool(context.Background(), "personaalipan_share_create",
		[]byte(`{"path":"/docs/report.pdf","password":"9k2p"}`), false)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	if m["ok"] != true {
		t.Fatalf("file share failed: %s", text)
	}
	ids, _ := gotBody["file_id_list"].([]any)
	if len(ids) != 1 || ids[0] != "file1" {
		t.Fatalf("share file_id_list=%v want [file1]", gotBody["file_id_list"])
	}
	if gotBody["drive_id"] != "driveR" {
		t.Fatalf("share drive_id=%v want driveR", gotBody["drive_id"])
	}
}
