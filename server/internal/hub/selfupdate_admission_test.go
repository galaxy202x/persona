//go:build !hub_shard || hub_update

package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func prepareControlledAttempt(t *testing.T, dir string) (installupgrade.InstallState, update.Pending) {
	t.Helper()
	return prepareControlledAttemptTo(t, dir, 2)
}

func prepareControlledAttemptTo(t *testing.T, dir string, build int64) (installupgrade.InstallState, update.Pending) {
	t.Helper()
	root := filepath.Dir(dir)
	store := installState(dir)
	p := update.Pending{FromBuild: 1, ToBuild: build, Target: filepath.Join(root, "program"), Prev: filepath.Join(root, "previous")}
	intent, err := installupgrade.NewSwitchIntent(installupgrade.NewCandidateID(), filepath.Join(root, "backup"), []string{"hub"}, []string{p.Prev})
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.Begin(intent.WithCutover(installupgrade.CutoverPlan{}, p.ToBuild))
	if err != nil {
		t.Fatal(err)
	}
	p.ControlledAttempt = id.String()
	if err := update.Save(update.PendingPath(dir), p); err != nil {
		t.Fatal(err)
	}
	return store, p
}

func TestHubUpgradeRecoveryBlocksAllUpdateTriggers(t *testing.T) {
	t.Parallel()
	h := newTestHub(t)
	u := h.upd
	u.dir = filepath.Join(t.TempDir(), "update")
	store, p := prepareControlledAttempt(t, u.dir)
	id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
	if err := store.MarkMayCommit(id); err != nil {
		t.Fatal(err)
	}
	app := wsApp(t, h)
	if _, err := u.check(t.Context()); !errors.Is(err, errUpgradeRecovery) {
		t.Fatalf("scheduled check: %v", err)
	}
	u.install(t.Context(), true)
	if u.running || u.now {
		t.Fatal("the scheduler reserved an update")
	}
	live := testUpdateEvent(t, nextTyped(t, app, "hub_update"))
	if live.Upgrade == nil || live.Upgrade.Attempt.Phase != proto.HubUpgradePhaseRecoveryBlocked {
		t.Fatalf("event: %+v", live)
	}

	api := updateTestMux(u)
	for _, route := range []struct{ path, body string }{
		{"/api/v1/hub/update/check", `{}`},
		{"/api/v1/hub/update/check", `{"preview":true}`},
		{"/api/v1/hub/update", `{}`},
		{"/api/v1/hub/update", `{"now":true}`},
		{"/api/v1/hub/update", `{"target":"latest"}`},
		{"/api/v1/hub/update/backups/snapshot/apply", `{}`},
	} {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.body)))
		var got updateView
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
			got.Upgrade == nil || got.Upgrade.Attempt.Phase != proto.HubUpgradePhaseRecoveryBlocked || got.State != "failed" || got.CanUpdate ||
			strings.Contains(w.Body.String(), p.Prev) {
			t.Fatalf("%s %s: %d %s", route.path, route.body, w.Code, w.Body)
		}
	}
	if _, err := u.boot(); !errors.Is(err, installupgrade.ErrInstallState) {
		t.Fatalf("database startup gate: %v", err)
	}
}
