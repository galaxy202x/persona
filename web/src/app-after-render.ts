import { t } from "./i18n";
import { whenFirstMessages, whenStartupSidebar } from "./lib/first-screen-gate";
import { startLanguageSync } from "./lib/language-sync";
import { startCompatGuard, startNewVersion } from "./lib/new-version";
import { startBrowserTimezoneSync } from "./lib/user-timezone";
import type { DevicePrefReady } from "./lib/settings/device-prefs-wire";
import { appSocketReady, getState, onAppSocket, onHubEvent, send } from "./lib/store";
import { toast } from "./ui/atoms";
import { startWhatsNew } from "./views/settings/open-whats-new";

const DEVICE_PREFS_FEATURE = "device_prefs_v1";

// An open page switches to a new build or another tab's language when idle, or offers to reload.
startNewVersion((reloadNow, held) => toast(held ?? t("app.new_version"), "info", { label: t("app.new_version_reload"), run: reloadNow, sticky: true }));
startCompatGuard({
  onAppTooOld: (reloadNow, { draftSaved, held }) => {
    const text = draftSaved
      ? t("app.hub_updated_refresh_draft_saved")
      : held
        ? `${t("app.hub_updated_refresh")} (${held})`
        : t("app.hub_updated_refresh");
    toast(text, "info", { label: t("app.new_version_reload"), run: reloadNow, sticky: true });
  },
  onHubTooOld: (reloadNow, refusal) => {
    toast(refusal.message || t("app.hub_too_old"), "error", { label: t("app.new_version_reload"), run: reloadNow, sticky: true });
  },
});
startLanguageSync();
// Report the browser zone to the assistant profile so usage history and title dates use the user's zone (G16/G22).
whenStartupSidebar(startBrowserTimezoneSync);
// Show the what's-new card after a Hub/frontend upgrade (#26677).
startWhatsNew();
// Start owner-scoped UI placement usage counting off the first screen (#40301).
whenFirstMessages(() => {
  void import("./lib/ui-placement-usage").then((m) => m.startPlacementUsage()).catch(() => {});
});

// Load the device-prefs catalog and setters only when a live request arrives, keeping them off the first screen.
let receiverPromise: Promise<(msg: unknown) => void> | null = null;
let requestChain: Promise<void> = Promise.resolve();
function loadDevicePrefReceiver(): Promise<(msg: unknown) => void> {
  if (!receiverPromise) {
    receiverPromise = import("./lib/settings/device-prefs-runtime")
      .then((mod) => mod.receiveDevicePref)
      .catch((err) => {
        receiverPromise = null;
        throw err;
      });
  }
  return receiverPromise;
}

const supportsDevicePrefs = () => appSocketReady() && getState().features.includes(DEVICE_PREFS_FEATURE);
onHubEvent("device_pref_request", (msg) => {
  if (!supportsDevicePrefs()) return;
  requestChain = requestChain
    .then(() => loadDevicePrefReceiver())
    .then((receive) => {
      if (supportsDevicePrefs()) receive(msg);
    })
    .catch(() => {
      // If loading the lazy receiver chunk fails (e.g. stale asset), leave the hub to report unconfirmed.
    });
});
function offerDevicePrefs() {
  if (!supportsDevicePrefs()) return;
  const ready: DevicePrefReady = { type: "device_pref_ready", kind: window.personaDesktop ? "desktop" : "browser" };
  send({ ...ready });
}
onAppSocket(offerDevicePrefs);
offerDevicePrefs();
