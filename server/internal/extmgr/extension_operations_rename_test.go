package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

func publishRenamedSuccessor(t *testing.T, h *Manager, mk *upgradeMarket, dir, mid, fromID, toID, version string) {
	t.Helper()
	editManifest(t, dir, func(m map[string]any) { m["id"], m["version"] = toID, version })
	mk.publish(dir)
	mk.mu.Lock()
	var catalog map[string]any
	if err := json.Unmarshal(mk.index, &catalog); err != nil {
		mk.mu.Unlock()
		t.Fatal(err)
	}
	catalog["plugins"].([]any)[0].(map[string]any)["replaces"] = fromID
	mk.index, _ = json.Marshal(catalog)
	mk.mu.Unlock()
	if _, err := h.marketRead(context.Background(), mid); err != nil {
		t.Fatal(err)
	}
}

func previewMarketAsync(t *testing.T, h *Manager, mux http.Handler, phone, mid, extID string) (opID, previewID, digest string) {
	t.Helper()
	body := fmt.Sprintf(`{"market": %q, "extension": %q, "async": true}`, mid, extID)
	opID = opCall(t, mux, "POST", "/api/v1/extensions/-/catalog/preview", phone, body)
	v := waitOp(t, h, opID, opNeedsConsent, opFailed)
	if v.State != opNeedsConsent {
		t.Fatalf("preview operation did not reach needs_consent: %+v", v)
	}
	_, one := call(t, mux, "GET", "/api/v1/extensions/-/operations/"+opID, phone, "")
	pv, _ := one["preview"].(map[string]any)
	previewID, _ = pv["preview_id"].(string)
	digest, _ = pv["permissions_digest"].(string)
	if previewID == "" || digest == "" {
		t.Fatalf("missing preview fields: %+v", one)
	}
	return opID, previewID, digest
}

func TestInstallOpRenameMismatchFailsOperationAndUnblocksPreview(t *testing.T) {
	t.Run("sync mismatch marks op failed and allows valid upgrade retry", func(t *testing.T) {
		h, mux, phone, mk, dir, mid := upgradeHub(t)
		publishRenamedSuccessor(t, h, mk, dir, mid, "example-ui", "renamed-ui", "1.1.0")

		id, previewID, digest := previewMarketAsync(t, h, mux, phone, mid, "renamed-ui")
		body := fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, previewID, digest)

		// Upgrading an unrelated extension ID with a rename preview must fail the
		// claimed operation instead of stranding it in opRunning.
		code, out := call(t, mux, "POST", "/api/v1/extensions/other-ext/-/upgrade", phone, body)
		if code != http.StatusBadRequest {
			t.Fatalf("mismatched upgrade: got %d %v, want 400", code, out)
		}
		v := h.snapshot(h.opByID(id))
		if v.State != opFailed || v.EndedAt == nil || v.Error == "" {
			t.Fatalf("mismatched rename upgrade left operation unsettled: %+v", v)
		}

		// The failed operation can be cleared via DELETE (not stuck at 409 cannot_cancel).
		if code, out := call(t, mux, "DELETE", "/api/v1/extensions/-/operations/"+id, phone, ""); code != http.StatusNoContent {
			t.Fatalf("delete failed operation: %d %v", code, out)
		}

		// The intact preview is no longer wedged at 409 installing_already and succeeds
		// when submitted against the real predecessor ID.
		code, out = call(t, mux, "POST", "/api/v1/extensions/example-ui/-/upgrade", phone, body)
		if code != http.StatusOK {
			t.Fatalf("valid upgrade after mismatch: got %d %v, want 200", code, out)
		}
		if h.extensions.reg.GetExact("renamed-ui") == nil {
			t.Fatal("renamed-ui not installed after valid upgrade")
		}
	})

	t.Run("async mismatch transitions operation to failed instead of hanging", func(t *testing.T) {
		h, mux, phone, mk, dir, mid := upgradeHub(t)
		publishRenamedSuccessor(t, h, mk, dir, mid, "example-ui", "renamed-ui", "1.1.0")

		id, previewID, digest := previewMarketAsync(t, h, mux, phone, mid, "renamed-ui")
		body := fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q, "async": true}`, previewID, digest)

		gotID := opCall(t, mux, "POST", "/api/v1/extensions/other-ext/-/upgrade", phone, body)
		if gotID != id {
			t.Fatalf("async upgrade created new op %q instead of claiming %q", gotID, id)
		}

		v := waitOp(t, h, id, opFailed)
		if v.EndedAt == nil || v.Error == "" {
			t.Fatalf("failed async op missing EndedAt or Error: %+v", v)
		}
	})
}

func TestRapidInstallOpRenameMismatchAlwaysSettles(t *testing.T) {
	h, mux, phone, mk, dir, mid := upgradeHub(t)
	publishRenamedSuccessor(t, h, mk, dir, mid, "example-ui", "renamed-ui", "1.1.0")
	_, previewID, digest := previewMarketAsync(t, h, mux, phone, mid, "renamed-ui")
	pv := h.extensions.reg.PreviewOf(previewID)
	if pv == nil || pv.RenameFrom != "example-ui" {
		t.Fatalf("unexpected rename preview: %+v", pv)
	}

	wrongTargets := []string{"other-ext", "alpha-plugin", "beta-plugin", "example-ui-2", "renamed-ui-extra"}
	rapid.Check(t, func(rt *rapid.T) {
		h.extensions.ops.mu.Lock()
		h.extensions.ops.byID = map[string]*extOp{}
		h.extensions.ops.mu.Unlock()
		attempts := rapid.IntRange(1, 5).Draw(rt, "attempts")
		for i := 0; i < attempts; i++ {
			target := rapid.SampledFrom(wrongTargets).Draw(rt, "target")
			op, err := h.opForInstall(pv, previewID, "tester", i18n.Default)
			if err != nil {
				rt.Fatalf("attempt %d: preview wedged before installOp: %v", i, err)
			}
			_, installErr := h.installOp(context.Background(), op, target, previewID, digest, nil, "tester")
			if installErr == nil {
				rt.Fatalf("attempt %d: mismatched target %q unexpectedly succeeded", i, target)
			}
			v := h.snapshot(op)
			if v.State != opFailed || v.EndedAt == nil || v.Error == "" {
				rt.Fatalf("attempt %d: op stuck after mismatch target=%q: %+v", i, target, v)
			}
		}
	})
}
