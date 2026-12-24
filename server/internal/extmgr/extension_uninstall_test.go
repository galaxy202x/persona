package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

func installUninstallFixture(t *testing.T, h *Manager, id string, pack bool) {
	t.Helper()
	contributes := fmt.Sprintf(`"contributes":{"providers":[{"id":%q,"name":"Example","base_url":"https://example.com"}]}`, id+"-p")
	if pack {
		contributes = `"extension_pack":[{"id":"a"},{"id":"b"}]`
	}
	dir := declarativePackage(t, fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":%q,"version":"1.0.0",%s}`, id, id, contributes))
	marketID := bundleMarketFixture(t, h, h.cfg.Token, map[string]string{id: dir})
	record, entry, err := h.marketEntry(marketID, id)
	if err != nil {
		t.Fatal(err)
	}
	market, err := h.market(record)
	if err != nil {
		t.Fatal(err)
	}
	pv, err := h.extensions.reg.PreviewMarket(t.Context(), market, marketID, entry, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.extensions.reg.Install(t.Context(), pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
}

func TestExtensionTrustForgetRunsOnlyOnUninstall(t *testing.T) {
	h, phone, _ := marketDevices(t)
	installUninstallFixture(t, h, "example", false)
	var forgotten []string
	h.opts.Assistant = func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if method == assistantwire.MethodExtensionTrustForget {
			forgotten = append(forgotten, string(params))
			return nil, &rpc.Error{Code: extension.CodeUnknownMethod, Message: "unknown method " + method}
		}
		return json.RawMessage(`{}`), nil
	}
	if err := h.extensions.reg.SetEnabled(t.Context(), "example", false, "test"); err != nil || len(forgotten) != 0 {
		t.Fatalf("switching off: forgot %v, error %v", forgotten, err)
	}
	code, out := call(t, h.routes(), "DELETE", "/api/v1/extensions/example/-/?keep_data=1", phone, "")
	if code != 200 || len(forgotten) != 1 || forgotten[0] != `{"extension":"example"}` {
		t.Fatalf("uninstall with an older assistant: HTTP %d %v, forgot %v", code, out, forgotten)
	}
}

func TestPackUninstallPartialFailure(t *testing.T) {
	for _, admin := range []bool{false, true} {
		for _, failID := range []string{"a", "both"} {
			t.Run(fmt.Sprintf("admin=%v/fail=%s", admin, failID), func(t *testing.T) {
				var h *Manager
				var store *extensionStore
				var request func() (int, map[string]any)
				if admin {
					h, store = extensionTestHub(t)
					mux := adminRoutes(h) // relayed with the admin header (the hub's admin session in front)
					request = func() (int, map[string]any) {
						return adminCall(t, mux, "DELETE", "/api/v1/admin/extensions/both", `{"members":true,"keep_data":true}`)
					}
				} else {
					var phone string
					h, phone, _ = marketDevices(t)
					store = h.store.(*extensionStore)
					mux := h.routes()
					request = func() (int, map[string]any) {
						return call(t, mux, "DELETE", "/api/v1/extensions/both/-/?members=1&keep_data=1", phone, "")
					}
				}
				for _, id := range []string{"a", "b", "both"} {
					installUninstallFixture(t, h, id, id == "both")
				}
				data := filepath.Join(h.extensions.reg.DataDir("a"), "kept.txt")
				if err := os.MkdirAll(filepath.Dir(data), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(data, []byte("example"), 0o600); err != nil {
					t.Fatal(err)
				}
				store.failDelete = failID
				code, out := request()
				if code != 409 || out["ok"] != false || out["code"] != "partial_uninstall" {
					t.Fatalf("%d %v", code, out)
				}
				if h.extensions.reg.Get("both") == nil {
					t.Fatal("pack must remain for retry")
				}
				failed := out["failed_members"].([]any)
				if len(failed) != 1 || failed[0].(map[string]any)["id"] != failID {
					t.Fatalf("failed: %v", failed)
				}
				remaining := out["remaining_members"].([]any)
				want := 0
				if failID == "a" {
					want = 1
				}
				if len(remaining) != want || h.extensions.reg.Get("b") != nil {
					t.Fatalf("remaining=%v", remaining)
				}
				store.failDelete = ""
				if code, out = request(); code != 200 || out["ok"] != true {
					t.Fatalf("retry: %d %v", code, out)
				}
				for _, id := range []string{"a", "b", "both"} {
					if h.extensions.reg.Get(id) != nil {
						t.Fatalf("%s still installed", id)
					}
				}
				if _, err := os.Stat(data); err != nil {
					t.Fatalf("kept data: %v", err)
				}
			})
		}
	}
}

func TestDeviceCanUninstallLocalPackageSyncAndAsync(t *testing.T) {
	h, phone, reader := marketDevices(t)
	mux := h.routes()
	installForTest(t, h, bundleGraphPackage(t, "local-sync", "1.0.0"))
	installForTest(t, h, bundleGraphPackage(t, "local-async", "1.0.0"))

	// Answer-only device is still refused.
	if code, _ := call(t, mux, "DELETE", "/api/v1/extensions/local-sync/-/?keep_data=1", reader, ""); code != 403 {
		t.Fatalf("reader sync uninstall: %d", code)
	}

	// Full-access device can uninstall a locally installed package synchronously.
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/local-sync/-/?keep_data=1", phone, ""); code != 200 || out["ok"] != true {
		t.Fatalf("device sync uninstall local package: %d %v", code, out)
	}
	if h.extensions.reg.Get("local-sync") != nil {
		t.Fatal("local-sync still installed after sync uninstall")
	}

	// Full-access device can uninstall a locally installed package asynchronously and poll/delete its operation.
	id := opCall(t, mux, "DELETE", "/api/v1/extensions/local-async/-/?async=1&keep_data=1", phone, "")
	v := waitOp(t, h, id, opSucceeded, opFailed)
	if v.State != opSucceeded || h.extensions.reg.Get("local-async") != nil {
		t.Fatalf("async uninstall local package: %+v", v)
	}
	if code, out := call(t, mux, "GET", "/api/v1/extensions/-/operations/"+id, phone, ""); code != 200 || out["state"] != opSucceeded {
		t.Fatalf("poll local uninstall op as device: %d %v", code, out)
	}
	if code, _ := call(t, mux, "DELETE", "/api/v1/extensions/-/operations/"+id, phone, ""); code != 204 {
		t.Fatalf("dismiss local uninstall op as device: %d", code)
	}

	// Full-access device can retry a failed async uninstall of a locally installed package.
	installForTest(t, h, bundleGraphPackage(t, "local-retry", "1.0.0"))
	h.extensions.ops.wg.Wait()
	store := h.store.(*extensionStore)
	store.failDelete = "local-retry"
	failedID := opCall(t, mux, "DELETE", "/api/v1/extensions/local-retry/-/?async=1&keep_data=1", phone, "")
	failedOp := waitOp(t, h, failedID, opFailed, opSucceeded)
	if failedOp.State != opFailed || !failedOp.Retryable {
		t.Fatalf("expected retryable failed local uninstall op: %+v", failedOp)
	}
	store.failDelete = ""
	retryID := opCall(t, mux, "POST", "/api/v1/extensions/-/operations/"+failedID+"/retry", phone, "")
	retried := waitOp(t, h, retryID, opSucceeded, opFailed)
	if retried.State != opSucceeded || h.extensions.reg.Get("local-retry") != nil {
		t.Fatalf("retried local uninstall op: %+v", retried)
	}
}

func TestDeviceCannotUninstallNonRemovableOrNonMarketLifecycle(t *testing.T) {
	h, phone, _ := marketDevices(t)
	mux := h.routes()

	// Locally installed package that is attached to an external socket must stay restricted.
	installForTest(t, h, bundleGraphPackage(t, "attached-pkg", "1.0.0"))
	h.extensions.ops.wg.Wait()
	p := h.extensions.reg.Get("attached-pkg")
	p.Record.Remote = &extension.Remote{RPCSocket: "/tmp/example.sock", Package: true}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/attached-pkg/-/", phone, ""); code != 403 || out["code"] != "this_machine_only" {
		t.Fatalf("attached package uninstall as device: %d %v", code, out)
	}

	// Pure remote: extension (Remote != nil, Package: false) must stay restricted.
	installForTest(t, h, bundleGraphPackage(t, "remote-only", "1.0.0"))
	h.extensions.ops.wg.Wait()
	rp := h.extensions.reg.Get("remote-only")
	rp.Record.Remote = &extension.Remote{RPCSocket: "/tmp/remote-only.sock"}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/remote-only/-/", phone, ""); code != 403 || out["code"] != "this_machine_only" {
		t.Fatalf("remote-only extension uninstall as device: %d %v", code, out)
	}

	// Built-in extension must stay restricted.
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/cua/-/", phone, ""); code != 403 || out["code"] != "this_machine_only" {
		t.Fatalf("builtin uninstall as device: %d %v", code, out)
	}

	// Configured (hub.json, read_only) extension must stay restricted.
	if err := h.extensions.reg.AddHubJSON(&extension.Manifest{ID: "cfg-only", Name: "Configured"}, nil, true); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/cfg-only/-/", phone, ""); code != 403 || out["code"] != "this_machine_only" {
		t.Fatalf("hub.json uninstall as device: %d %v", code, out)
	}

	// Dev extension must stay restricted.
	devDir := bundleGraphPackage(t, "dev-only", "1.0.0")
	if code, out := call(t, mux, "POST", "/api/v1/extensions/-/dev", h.cfg.Token, fmt.Sprintf(`{"dir":%q}`, devDir)); code != 200 {
		t.Fatalf("add dev extension: %d %v", code, out)
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/dev-only/-/", phone, ""); code != 403 || out["code"] != "this_machine_only" {
		t.Fatalf("dev uninstall as device: %d %v", code, out)
	}

	// Non-market preview/install/upgrade/rollback stay restricted for full-access devices.
	localDir := bundleGraphPackage(t, "local-ro", "1.0.0")
	installForTest(t, h, localDir)
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/v1/extensions/-/preview", fmt.Sprintf(`{"source":%q}`, "dir:"+localDir)},
		{"POST", "/api/v1/extensions/-/install", `{}`},
		{"POST", "/api/v1/extensions/local-ro/-/upgrade", `{}`},
		{"POST", "/api/v1/extensions/local-ro/-/rollback", `{}`},
		{"POST", "/api/v1/extensions/local-ro/-/attach", `{"source":"remote:rpc=/tmp/x.sock"}`},
		{"POST", "/api/v1/extensions/local-ro/-/detach", `{}`},
	} {
		if code, out := call(t, mux, tc.method, tc.path, phone, tc.body); code != 403 || out["code"] != "this_machine_only" {
			t.Errorf("%s %s as device: %d %v", tc.method, tc.path, code, out)
		}
	}

	// A non-market install operation started by the owner cannot be read/retried by a device.
	ownerOp := h.startOp(opInstall, "local-ro", "owner", "", false)
	if code, out := call(t, mux, "GET", "/api/v1/extensions/-/operations/"+ownerOp.v.ID, phone, ""); code != 403 || out["code"] != "this_machine_only" {
		t.Fatalf("device read non-market install op: %d %v", code, out)
	}
}

func TestPackRemovesLocalMemberAsDeviceAndBlocksAttachedMember(t *testing.T) {
	t.Run("local installed member succeeds", func(t *testing.T) {
		h, phone, _ := marketDevices(t)
		installForTest(t, h, bundleGraphPackage(t, "a", "1.0.0"))
		installUninstallFixture(t, h, "b", false)
		installUninstallFixture(t, h, "both", true)
		code, out := call(t, h.routes(), "DELETE", "/api/v1/extensions/both/-/?members=1&cascade=1", phone, "")
		if code != 200 || out["ok"] != true {
			t.Fatalf("%d %v", code, out)
		}
		for _, id := range []string{"a", "b", "both"} {
			if h.extensions.reg.Get(id) != nil {
				t.Fatalf("%s still installed", id)
			}
		}
	})

	t.Run("attached member blocks pack removal before removing anything", func(t *testing.T) {
		h, phone, _ := marketDevices(t)
		installForTest(t, h, bundleGraphPackage(t, "a", "1.0.0"))
		h.extensions.ops.wg.Wait()
		h.extensions.reg.Get("a").Record.Remote = &extension.Remote{RPCSocket: "/tmp/a.sock", Package: true}
		installUninstallFixture(t, h, "b", false)
		installUninstallFixture(t, h, "both", true)
		code, out := call(t, h.routes(), "DELETE", "/api/v1/extensions/both/-/?members=1&cascade=1", phone, "")
		if code != 403 || out["code"] != "this_machine_only" {
			t.Fatalf("%d %v", code, out)
		}
		for _, id := range []string{"a", "b", "both"} {
			if h.extensions.reg.Get(id) == nil {
				t.Fatalf("%s removed before source precheck", id)
			}
		}
	})
}

// TestUninstallOperationWarnings: an async uninstall whose files could not all be deleted succeeds, and its operation
// names the path to delete by hand, as the synchronous answer's warnings do.
func TestUninstallOperationWarnings(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes from a read-only directory")
	}
	h, phone, _ := marketDevices(t)
	installUninstallFixture(t, h, "solo", false)
	// The data has a read-only directory in it: it moves aside, but cannot be removed there.
	locked := filepath.Join(h.extensions.reg.DataDir("solo"), "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(filepath.Dir(h.extensions.reg.DataDir("solo")))
	var left []string // where the locked directory went
	t.Cleanup(func() {
		for _, d := range left {
			_ = os.Chmod(d, 0o700)
		}
	})

	id := opCall(t, h.routes(), "DELETE", "/api/v1/extensions/solo/-/?async=1&keep_data=0", phone, "")
	v := waitOp(t, h, id, opSucceeded, opFailed)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == "locked" {
			left = append(left, p)
		}
		return nil
	})
	if v.State != opSucceeded || h.extensions.reg.Get("solo") != nil {
		t.Fatalf("uninstalled: %+v", v)
	}
	if len(left) != 1 || len(v.Warnings) != 1 {
		t.Fatalf("one leftover, named: %v %+v", left, v.Warnings)
	}
	named := false
	for d := filepath.Dir(left[0]); len(d) > len(root); d = filepath.Dir(d) {
		named = named || strings.Contains(v.Warnings[0], d)
	}
	if !named {
		t.Fatalf("the warning names where %s is: %q", left[0], v.Warnings[0])
	}
	code, out := call(t, h.routes(), "GET", "/api/v1/extensions/-/operations/"+id, phone, "")
	if ws, _ := out["warnings"].([]any); code != 200 || len(ws) != 1 || ws[0] != v.Warnings[0] {
		t.Fatalf("its answer has them: %d %v", code, out)
	}
}
