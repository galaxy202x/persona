import {
  buildAuthorizeBrowserUrl,
  checkHubHealth,
  confirmBrowserLogin,
  HubRequestError,
  normalizeHubUrl,
  pollBrowserLogin,
  revokeDeviceCredential,
  startBrowserLogin,
} from "./lib/hub-client.js";
import { renderQrSvg } from "./lib/qr-render.js";
import "./lib/actions.js";
import "./lib/hotkeys.js";
import "./lib/extension-theme.js";
import "./lib/destination-picker.js";
// Side-effect module: installs globalThis.PersonaUrlRules (classic + ESM shared).
import "./lib/url-rules.js";

const { appendRule, hostRuleForUrl, parseRules, removeRule } = globalThis.PersonaUrlRules;
import {
  clearPairing,
  clearPendingPairing,
  readPendingPairing,
  readState,
  saveHubUrl,
  savePairing,
  savePendingPairing,
  saveShowSelectionButton as persistShowSelectionButton,
  saveAnnotateEnabled as persistAnnotateEnabled,
  saveInPageHotkeys as persistInPageHotkeys,
  saveContextMenusEnabled as persistContextMenusEnabled,
  saveUrlRules as persistUrlRules,
} from "./lib/storage.js";

function msg(key, substitutions) {
  try {
    return chrome.i18n.getMessage(key, substitutions) || key;
  } catch {
    return key;
  }
}

function applyI18n() {
  for (const el of document.querySelectorAll("[data-i18n]")) {
    const key = el.getAttribute("data-i18n");
    if (el.type === "submit" && el.tagName === "INPUT") el.value = msg(key);
    else el.textContent = msg(key);
  }
  const urlInput = document.getElementById("hub-url-input");
  if (urlInput) urlInput.placeholder = msg("popupServerPlaceholder");
}

const { popup, shortcuts, tools } = globalThis.PersonaActions;
const {
  webAuthSetupBtn, connectForm, connectBtn, confirmForm, confirmBtn, qrWebAuthBtn, qrBackBtn, qrRefreshBtn,
  commentForm, pickElementBtn, pickElementRetry, openPersonaBtn, shortcutsSettingsBtn,
  signOutBtn, signOutCancelBtn, signOutYesBtn, toggleSelectionBtn, toggleContextMenus,
  toggleAnnotateBtn, toggleInPageHotkeys, urlRuleCurrentSiteBtn,
} = Object.fromEntries(Object.entries(popup).map(([name, { elementId }]) => [name, document.getElementById(elementId)]));

const viewSetup = document.getElementById("view-setup");
const viewQr = document.getElementById("view-qr");
const viewConnected = document.getElementById("view-connected");
const connectedBadge = document.getElementById("connected-badge");

const hubUrlInput = document.getElementById("hub-url-input");
const setupError = document.getElementById("setup-error");

const qrBox = document.getElementById("qr-box");
const confirmNumber = document.getElementById("confirm-number");
const qrStatus = document.getElementById("qr-status");
const qrError = document.getElementById("qr-error");

const hubNameEl = document.getElementById("hub-name");
const hubUrlDisplay = document.getElementById("hub-url-display");
const commentError = document.getElementById("comment-selection-error");
const shortcutsHint = document.querySelector(".shortcuts-hint");
const urlRulesMode = document.getElementById("url-rules-mode");
const urlRulesList = document.getElementById("url-rules-list");
const urlRulesSaved = document.getElementById("url-rules-saved");
const urlRulesChips = document.getElementById("url-rules-chips");
const urlRulesEmpty = document.getElementById("url-rules-empty");
const shortcutToggleKeys = document.getElementById(shortcuts.toggle.label);
const shortcutAnnotateKeys = document.getElementById(shortcuts.annotate.label);
const pickElementStatus = document.getElementById("pick-element-status");
const pickElementStatusText = document.getElementById("pick-element-status-text");
const connectedActions = document.getElementById("connected-actions");
const signOutConfirm = document.getElementById("signout-confirm");
const signOutMessage = document.getElementById("signout-message");

let state = null;
let activeChallenge = null;
let activeHubMeta = null;
let pollTimer = null;
let urlRulesSaveTimer = null;
let urlRulesSavedTimer = null;
let flowSeq = 0;
let connectedSeq = 0;
let setupPrefillSeq = 0;
let confirmInFlightSeq = -1;
let commentSubmitSeq = -1;
let signOutToken = 0;
let forceLocalSignOut = false;
let signingOut = false;
let popupUnloaded = false;
let urlRulesWriteSeq = 0;
let urlRulesModeSeq = 0;
let urlRulesTextSeq = 0;
let persistedUrlRulesModeSeq = 0;
let persistedUrlRulesTextSeq = 0;
let persistedUrlRules = { mode: "blacklist", rulesText: "" };
let urlRulesBatchFailed = false;
const activeUrlRuleWrites = new Set();
const toggleWriteSeqs = new Map();
const toggleCommittedSeqs = new Map();
const persistedToggles = new Map();
let pendingAnnotateWrite = null;
let annotateSyncPending = false;

function isConfirming() {
  return confirmInFlightSeq >= 0 && confirmInFlightSeq === flowSeq;
}

function isCommenting() {
  return commentSubmitSeq >= 0 && commentSubmitSeq === connectedSeq;
}

function stopPolling() {
  clearTimeout(pollTimer);
  pollTimer = null;
}

function cancelPendingUrlRulesSave() {
  clearTimeout(urlRulesSaveTimer);
  urlRulesSaveTimer = null;
}

function dispatchBackgroundWrite(message, directWrite) {
  if (typeof chrome !== "undefined" && typeof chrome.runtime?.sendMessage === "function") {
    return new Promise((resolve, reject) => {
      try {
        const maybePromise = chrome.runtime.sendMessage(message, (res) => {
          if (chrome.runtime?.lastError) {
            reject(new Error(chrome.runtime.lastError.message || "Save failed"));
            return;
          }
          if (res?.ok) resolve(res);
          else reject(new Error(res?.error || "Save failed"));
        });
        if (maybePromise && typeof maybePromise.then === "function") {
          maybePromise.then(
            (res) => {
              if (res?.ok) resolve(res);
              else reject(new Error(res?.error || "Save failed"));
            },
            reject,
          );
        }
      } catch (err) {
        reject(err);
      }
    });
  }
  return directWrite();
}

async function saveUrlRules(patch) {
  if (patch.mode !== undefined && patch.rulesText === undefined && urlRulesSaveTimer) {
    patch = { ...patch, rulesText: urlRulesList.value };
  }
  const seq = connectedSeq;
  const writeSeq = ++urlRulesWriteSeq;
  const hasMode = patch.mode !== undefined;
  const hasRulesText = patch.rulesText !== undefined;
  const modeSeq = hasMode ? ++urlRulesModeSeq : 0;
  const textSeq = hasRulesText ? ++urlRulesTextSeq : 0;
  if (hasRulesText) {
    cancelPendingUrlRulesSave();
    renderRuleChips(urlRulesList.value);
  }
  if (![...activeUrlRuleWrites].some((w) => w.seq === seq)) {
    urlRulesBatchFailed = false;
  }
  const entry = { seq, writeSeq };
  activeUrlRuleWrites.add(entry);
  try {
    // Hand accepted writes to the background worker immediately so closing the
    // popup cannot destroy queued storage continuations in this document.
    await dispatchBackgroundWrite(
      { type: "persona.saveUrlRules", patch },
      () => persistUrlRules(patch),
    );
  } catch {
    activeUrlRuleWrites.delete(entry);
    if (!popupUnloaded && seq === connectedSeq) {
      let rolledBack = false;
      if (hasMode && modeSeq === urlRulesModeSeq) {
        urlRulesMode.value = persistedUrlRules.mode;
        rolledBack = true;
      }
      if (hasRulesText && textSeq === urlRulesTextSeq && !urlRulesSaveTimer) {
        urlRulesList.value = persistedUrlRules.rulesText;
        renderRuleChips(urlRulesList.value);
        rolledBack = true;
      }
      if (rolledBack) {
        urlRulesBatchFailed = true;
        hideUrlRulesSaved();
      }
    }
    return false;
  }
  activeUrlRuleWrites.delete(entry);
  if (!popupUnloaded && seq === connectedSeq) {
    if (hasMode && modeSeq > persistedUrlRulesModeSeq) {
      persistedUrlRulesModeSeq = modeSeq;
      persistedUrlRules.mode = patch.mode === "whitelist" ? "whitelist" : "blacklist";
    }
    if (hasRulesText && textSeq > persistedUrlRulesTextSeq) {
      persistedUrlRulesTextSeq = textSeq;
      persistedUrlRules.rulesText = String(patch.rulesText ?? "");
    }
  }
  const anyStillPending = [...activeUrlRuleWrites].some((w) => w.seq === seq);
  return !popupUnloaded && seq === connectedSeq && !anyStillPending && !urlRulesBatchFailed && !urlRulesSaveTimer && writeSeq <= urlRulesWriteSeq;
}

async function saveTogglePreference(key, checkbox, persist, { onImmediate, onRollback, target: requestedTarget } = {}) {
  const seq = connectedSeq;
  const target = typeof requestedTarget === "boolean" ? requestedTarget : Boolean(checkbox.checked);
  const writeSeq = (toggleWriteSeqs.get(key) || 0) + 1;
  toggleWriteSeqs.set(key, writeSeq);
  onImmediate?.();
  try {
    await dispatchBackgroundWrite(
      { type: "persona.saveTogglePreference", key, enabled: target },
      () => persist(target),
    );
  } catch {
    if (!popupUnloaded && seq === connectedSeq && toggleWriteSeqs.get(key) === writeSeq) {
      checkbox.checked = Boolean(persistedToggles.get(key));
      onRollback?.();
    }
    return false;
  }
  if (!popupUnloaded && seq === connectedSeq && writeSeq > (toggleCommittedSeqs.get(key) || 0)) {
    toggleCommittedSeqs.set(key, writeSeq);
    persistedToggles.set(key, target);
  }
  return !popupUnloaded && seq === connectedSeq && toggleWriteSeqs.get(key) === writeSeq;
}

function saveShowSelectionButton(enabled) {
  return saveTogglePreference("selection", toggleSelectionBtn, persistShowSelectionButton, { target: enabled });
}

function saveContextMenusEnabled(enabled) {
  return saveTogglePreference("menus", toggleContextMenus, persistContextMenusEnabled, { target: enabled });
}

function saveAnnotateEnabled(enabled) {
  annotateSyncPending = enabled;
  const run = saveTogglePreference("annotate", toggleAnnotateBtn, persistAnnotateEnabled, {
    target: enabled,
    onImmediate: () => {
      hidePickerStatus();
      renderPageTools();
    },
    onRollback: () => {
      annotateSyncPending = Boolean(toggleAnnotateBtn.checked);
      hidePickerStatus();
      renderPageTools();
    },
  });
  pendingAnnotateWrite = run;
  void run.finally(() => {
    if (pendingAnnotateWrite === run) pendingAnnotateWrite = null;
  });
  return run;
}

function saveInPageHotkeys(enabled) {
  return saveTogglePreference("hotkeys", toggleInPageHotkeys, persistInPageHotkeys, {
    target: enabled,
    onImmediate: renderPageTools,
    onRollback: renderPageTools,
  });
}

function clearUrlRulesTimers() {
  cancelPendingUrlRulesSave();
  clearTimeout(urlRulesSavedTimer);
  urlRulesSavedTimer = null;
}

function hideUrlRulesSaved() {
  clearTimeout(urlRulesSavedTimer);
  urlRulesSavedTimer = null;
  if (urlRulesSaved) urlRulesSaved.hidden = true;
}

async function flushBackgroundPreferenceWrites() {
  if (typeof chrome !== "undefined" && typeof chrome.runtime?.sendMessage === "function") {
    try {
      await dispatchBackgroundWrite({ type: "persona.flushPreferenceWrites" }, () => Promise.resolve({ ok: true }));
    } catch {
      // Fall back to direct storage read if the worker is unreachable.
    }
  }
}

function stopLoginForUpgrade(messageKey) {
  // A poll and a confirmation can be in flight together. Ignore the other reply
  // and prevent the popup from resuming this challenge when it reopens.
  flowSeq++;
  stopPolling();
  activeChallenge = null;
  showView("setup");
  showSetupError(msg(messageKey));
  return clearPendingPairing();
}

function endChallengeWithError(messageKey) {
  // Advance flowSeq synchronously so any in-flight poll or confirmation from
  // this challenge cannot reopen confirmForm, overwrite the error, or re-poll.
  flowSeq++;
  stopPolling();
  activeChallenge = null;
  qrBox.hidden = true;
  qrWebAuthBtn.hidden = true;
  confirmForm.hidden = true;
  qrStatus.textContent = "";
  showQrError(msg(messageKey));
  return clearPendingPairing();
}

function showView(name) {
  if (name !== "connected") {
    connectedSeq++;
    destinationPicker?.dispose();
    destinationPicker = null;
    stopPickerRetry();
    clearUrlRulesTimers();
    if (urlRulesSaved) urlRulesSaved.hidden = true;
    if (commentError) commentError.hidden = true;
  }
  if (name !== "qr") {
    setQrRefreshBusy(false);
  }
  viewSetup.hidden = name !== "setup";
  viewQr.hidden = name !== "qr";
  viewConnected.hidden = name !== "connected";
  connectedBadge.hidden = name !== "connected";
}

function showSetupError(text) {
  setupError.textContent = text;
  setupError.hidden = !text;
}

function showQrError(text) {
  qrError.textContent = text;
  qrError.hidden = !text;
}

function setSetupBusy(busy, mode = "qr") {
  connectBtn.disabled = busy;
  webAuthSetupBtn.disabled = busy;
  connectBtn.textContent = busy && mode === "qr" ? msg("popupConnecting") : msg("popupConnectButton");
  webAuthSetupBtn.textContent = busy && mode === "web" ? msg("popupConnecting") : msg("popupWebAuthButton");
}

function setQrRefreshBusy(busy) {
  qrRefreshBtn.disabled = busy;
  qrRefreshBtn.textContent = busy ? msg("popupConnecting") : msg("popupQrRefresh");
}

function renderRuleChips(rulesText) {
  const rules = parseRules(rulesText);
  urlRulesChips.textContent = "";
  urlRulesEmpty.hidden = rules.length > 0;
  for (const rule of rules) {
    const li = document.createElement("li");
    li.className = "url-rule-chip";
    const code = document.createElement("code");
    code.textContent = rule;
    const del = document.createElement("button");
    del.type = "button";
    del.className = "url-rule-remove";
    del.setAttribute("aria-label", `${msg("urlRulesRemoveRule")}: ${rule}`);
    del.textContent = "×";
    del.addEventListener("click", async () => {
      const seq = connectedSeq;
      const next = removeRule(urlRulesList.value, rule);
      urlRulesList.value = next;
      await saveUrlRules({ rulesText: next });
      if (seq !== connectedSeq) return;
      renderRuleChips(urlRulesList.value);
      flashUrlRulesSaved();
    });
    li.append(code, del);
    urlRulesChips.appendChild(li);
  }
}

function renderConnected(current) {
  stopPolling();
  state = current;
  connectedSeq++;
  signOutToken++;
  signingOut = false;
  forceLocalSignOut = false;
  urlRulesBatchFailed = false;
  pendingAnnotateWrite = null;
  annotateSyncPending = false;
  persistedUrlRulesModeSeq = urlRulesModeSeq;
  persistedUrlRulesTextSeq = urlRulesTextSeq;
  toggleCommittedSeqs.clear();
  hubNameEl.textContent = current.hubName || current.hubUrl;
  hubUrlDisplay.textContent = current.hubUrl;
  const selectionEnabled = tools.selection(current);
  const menusEnabled = tools.menus(current);
  const pickerEnabled = tools.picker(current);
  const shortcutsEnabled = tools.shortcuts(current);
  persistedToggles.set("selection", selectionEnabled);
  persistedToggles.set("menus", menusEnabled);
  persistedToggles.set("annotate", pickerEnabled);
  persistedToggles.set("hotkeys", shortcutsEnabled);
  for (const key of ["selection", "menus", "annotate", "hotkeys"]) {
    toggleCommittedSeqs.set(key, toggleWriteSeqs.get(key) || 0);
  }
  toggleSelectionBtn.checked = selectionEnabled;
  toggleContextMenus.checked = menusEnabled;
  toggleAnnotateBtn.checked = pickerEnabled;
  toggleInPageHotkeys.checked = shortcutsEnabled;
  renderPageTools();
  const initialMode = current.urlRulesMode === "whitelist" ? "whitelist" : "blacklist";
  const initialRules = current.urlRules || "";
  persistedUrlRules = { mode: initialMode, rulesText: initialRules };
  urlRulesMode.value = initialMode;
  if (document.activeElement !== urlRulesList) {
    urlRulesList.value = initialRules;
  }
  renderRuleChips(initialRules);
  refreshCurrentSiteButton();
  void refreshAnnotationDestination();
  signOutYesBtn.disabled = false;
  if (signOutCancelBtn) signOutCancelBtn.disabled = false;
  signOutConfirm.hidden = true;
  connectedActions.hidden = false;
  showView("connected");
}

const annotationDestination = document.getElementById("annotation-destination");
const { create: createDestinationPicker, css: destinationCss } = globalThis.PersonaDestinationPicker;
let destinationPicker = null;

async function refreshAnnotationDestination() {
  const seq = connectedSeq;
  destinationPicker?.dispose();
  let tabId, pageKey;
  const picker = createDestinationPicker({
    text: msg,
    locale: chrome.i18n.getUILanguage(),
    loadTargets: () => chrome.runtime.sendMessage({ type: "persona.listDestinations" }),
    onSelect: (target) => chrome.tabs.sendMessage(tabId, { type: "persona.setDestination", pageKey, target }),
  });
  destinationPicker = picker;
  picker.setDisabled(true);
  annotationDestination.replaceChildren(picker.section);
  try {
    const [tab] = await chrome.tabs.query({ currentWindow: true, active: true });
    if (popupUnloaded || seq !== connectedSeq || destinationPicker !== picker) return;
    if (!tab?.id || !/^https?:/.test(tab.url || "")) return;
    const current = await chrome.tabs.sendMessage(tab.id, { type: "persona.getDestination" });
    if (!current?.ok || popupUnloaded || seq !== connectedSeq || destinationPicker !== picker) return;
    tabId = tab.id;
    pageKey = current.pageKey;
    picker.setSelected(current.target);
    picker.setDisabled(false);
  } catch { /* No content script in this tab. Keep the selector disabled. */ }
}

function refreshCurrentSiteButton() {
  if (!urlRuleCurrentSiteBtn || typeof chrome === "undefined" || !chrome.tabs?.query) return;
  const seq = connectedSeq;
  urlRuleCurrentSiteBtn.hidden = true;
  urlRuleCurrentSiteBtn.dataset.host = "";
  chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
    if (popupUnloaded || seq !== connectedSeq || chrome.runtime?.lastError) return;
    const host = hostRuleForUrl(tabs?.[0]?.url || "");
    if (host) {
      urlRuleCurrentSiteBtn.hidden = false;
      urlRuleCurrentSiteBtn.dataset.host = host;
      urlRuleCurrentSiteBtn.textContent = `${msg("urlRulesDisableCurrentSite")} (${host})`;
    } else {
      urlRuleCurrentSiteBtn.hidden = true;
      urlRuleCurrentSiteBtn.dataset.host = "";
    }
  });
}

function renderPageTools() {
  if (popupUnloaded || !state?.token) return;
  pickElementBtn.hidden = !toggleAnnotateBtn.checked;
  const enabled = toggleInPageHotkeys.checked;
  shortcutToggleKeys.closest(".shortcut-line").hidden = !enabled;
  shortcutAnnotateKeys.closest(".shortcut-line").hidden = !enabled || !toggleAnnotateBtn.checked;
  shortcutsHint.hidden = !enabled;
  if (enabled) refreshShortcutLabel();
}

function refreshShortcutLabel() {
  const seq = connectedSeq;
  const render = (commands) => {
    for (const shortcut of Object.values(shortcuts)) {
      const el = document.getElementById(shortcut.label);
      const { text, fallback } = globalThis.PersonaHotkeys.shortcutFor(shortcut, commands);
      el.textContent = text;
      el.classList.toggle("is-fallback", fallback);
      el.title = fallback ? msg("popupShortcutFallbackTitle") : "";
    }
  };
  render([]);
  chrome.commands?.getAll?.((commands) => {
    if (popupUnloaded || seq !== connectedSeq || !toggleInPageHotkeys.checked) return;
    if (!chrome.runtime?.lastError && Array.isArray(commands)) render(commands);
  });
}

if (shortcutsSettingsBtn) {
  shortcutsSettingsBtn.addEventListener("click", () => {
    // Chrome exposes no API to rebind directly; this opens the shortcuts settings page.
    const url = "chrome://extensions/shortcuts";
    if (chrome.tabs?.create) chrome.tabs.create({ url });
    else window.open(url, "_blank", "noopener");
  });
}

function prefillFromActivePersonaTab(current) {
  if (current.hubUrl || typeof chrome === "undefined" || !chrome.tabs?.query) return;
  const flow = flowSeq;
  const prefillSeq = ++setupPrefillSeq;
  chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
    if (popupUnloaded || flow !== flowSeq || prefillSeq !== setupPrefillSeq || viewSetup.hidden || chrome.runtime?.lastError || hubUrlInput.value.trim()) return;
    const tab = tabs?.[0];
    if (!tab?.url || !/Persona/i.test(tab.title || "")) return;
    try {
      const u = new URL(tab.url);
      if (u.protocol === "http:" || u.protocol === "https:") {
        hubUrlInput.value = u.origin;
      }
    } catch {
      // ignore invalid active tab URLs
    }
  });
}

function renderSetup(current) {
  stopPolling();
  state = current;
  hubUrlInput.value = current.hubUrl || "";
  showSetupError("");
  setSetupBusy(false);
  showView("setup");
  prefillFromActivePersonaTab(current);
}

function renderChallengeView(challenge, { statusText = msg("popupQrHint") } = {}) {
  const rows = challenge?.qr?.rows || [];
  if (rows.length > 0) {
    qrBox.innerHTML = renderQrSvg(rows, {
      size: 184,
      label: msg("popupQrTitle"),
    });
    qrBox.hidden = false;
  } else {
    qrBox.hidden = true;
  }
  confirmForm.hidden = true;
  confirmNumber.value = "";
  confirmBtn.disabled = true;
  confirmBtn.textContent = msg("popupQrConfirm");
  qrWebAuthBtn.hidden = false;
  setQrRefreshBusy(false);
  qrStatus.textContent = statusText;
  showQrError("");
  showView("qr");
}

function openWebAuthTab(hubUrl, requestId) {
  const authUrl = buildAuthorizeBrowserUrl(hubUrl, requestId);
  if (!authUrl || typeof chrome === "undefined" || !chrome.tabs?.create) return;
  chrome.tabs.create({ url: authUrl });
}

async function completeSignIn(credential) {
  // Advance flowSeq synchronously so any concurrent poll or confirmation for this
  // challenge cannot error out, restart polling, or double-complete while saving.
  const seq = ++flowSeq;
  stopPolling();
  activeChallenge = null;
  const hubUrl = activeHubMeta?.hubUrl || state?.hubUrl || "";
  const hubName = activeHubMeta?.hubName || "";
  try {
    await savePairing({
      hubUrl,
      hubName,
      token: credential.token,
      deviceId: credential.id,
    });
    if (seq !== flowSeq) return;
    await flushBackgroundPreferenceWrites();
    if (popupUnloaded || seq !== flowSeq) return;
    const updated = await readState();
    if (popupUnloaded || seq !== flowSeq) return;
    renderConnected(updated);
  } catch (err) {
    if (seq !== flowSeq) return;
    // The challenge was already consumed on approval; end the QR/confirm controls
    // and surface the persistence failure while this sequence is still current.
    qrBox.hidden = true;
    qrWebAuthBtn.hidden = true;
    confirmForm.hidden = true;
    confirmBtn.disabled = false;
    confirmBtn.textContent = msg("popupQrConfirm");
    qrStatus.textContent = "";
    showQrError(err?.message || msg("errorContextInvalidated"));
    void clearPendingPairing().catch(() => {});
  }
}

async function pollOnce(seq) {
  if (seq !== flowSeq || !activeChallenge || !activeHubMeta) return;
  try {
    const res = await pollBrowserLogin(activeHubMeta.hubUrl, {
      id: activeChallenge.id,
      secret: activeChallenge.secret,
    });
    if (seq !== flowSeq) return;

    if (res.state === "approved" && res.token && res.id) {
      await completeSignIn(res);
      return;
    }
    if (res.state === "scanned") {
      qrStatus.textContent = msg("popupQrScanned");
      schedulePoll(seq);
      return;
    }
    if (res.state === "confirm") {
      const enteringConfirm = confirmForm.hidden;
      qrBox.hidden = true;
      qrWebAuthBtn.hidden = true;
      confirmForm.hidden = false;
      qrStatus.textContent = "";
      if (enteringConfirm) confirmNumber.focus();
      schedulePoll(seq);
      return;
    }
    if (res.state === "denied") {
      await endChallengeWithError("popupQrDenied");
      return;
    }
    if (res.state === "voided") {
      await endChallengeWithError("popupQrVoided");
      return;
    }
    schedulePoll(seq);
  } catch (err) {
    if (seq !== flowSeq) return;
    if (err.upgradeMessageKey) return stopLoginForUpgrade(err.upgradeMessageKey);
    if (err instanceof HubRequestError && err.status === 410) {
      await endChallengeWithError("popupQrExpired");
      return;
    }
    // Transient network hiccup: keep polling until expiry or user cancels.
    schedulePoll(seq);
  }
}

function schedulePoll(seq) {
  stopPolling();
  pollTimer = setTimeout(() => {
    void pollOnce(seq);
  }, 1500);
}

async function beginAuthFlow(rawUrl, { openWebAuth = false, fromQr = false } = {}) {
  if (fromQr && qrRefreshBtn.disabled) return;
  const normalized = normalizeHubUrl(rawUrl);
  if (!normalized) {
    if (fromQr) showQrError(msg("popupErrorBadUrl"));
    else showSetupError(msg("popupErrorBadUrl"));
    return;
  }

  const seq = ++flowSeq;
  stopPolling();
  const setBusy = (busy) => {
    if (fromQr) setQrRefreshBusy(busy);
    else setSetupBusy(busy, openWebAuth ? "web" : "qr");
  };
  const showFailure = async (text) => {
    setBusy(false);
    if (fromQr) {
      qrStatus.textContent = "";
      showQrError(text);
      await clearPendingPairing().catch(() => {});
    } else {
      showSetupError(text);
    }
  };
  if (fromQr) {
    activeChallenge = null;
    qrBox.hidden = true;
    qrWebAuthBtn.hidden = true;
    confirmForm.hidden = true;
    qrStatus.textContent = msg("popupConnecting");
    showQrError("");
  } else {
    showSetupError("");
  }
  setBusy(true);

  try {
    const health = await checkHubHealth(normalized);
    if (seq !== flowSeq) return;
    if (!health.supportsBrowserQrLogin) {
      await showFailure(msg("popupErrorNoQrSupport"));
      return;
    }

    await saveHubUrl(health.hubUrl);
    if (seq !== flowSeq) return;
    activeHubMeta = health;
    const latest = await readState();
    if (seq !== flowSeq) return;
    const challenge = await startBrowserLogin(health.hubUrl, {
      name: msg("popupDeviceName"),
      replaces: latest.unrevokedDeviceId || "",
    });
    if (seq !== flowSeq) return;

    activeChallenge = challenge;
    // Keep secret exclusively inside extension storage; only the public request id goes into the Web URL.
    await savePendingPairing({
      hubUrl: health.hubUrl,
      hubName: health.hubName,
      id: challenge.id,
      secret: challenge.secret,
      qr: challenge.qr || null,
      expiresAt: challenge.expires_at || "",
    });
    if (seq !== flowSeq) return;

    setBusy(false);
    renderChallengeView(challenge, {
      statusText: openWebAuth ? msg("popupWebAuthWaiting") : msg("popupQrHint"),
    });
    schedulePoll(seq);
    if (openWebAuth) {
      openWebAuthTab(health.hubUrl, challenge.id);
    }
  } catch (err) {
    if (seq !== flowSeq) return;
    if (err.upgradeMessageKey) {
      setBusy(false);
      return stopLoginForUpgrade(err.upgradeMessageKey);
    }
    await showFailure(err?.message || "Connection failed");
  }
}

connectForm.addEventListener("submit", (e) => {
  e.preventDefault();
  void beginAuthFlow(hubUrlInput.value, { openWebAuth: false });
});

webAuthSetupBtn.addEventListener("click", () => {
  void beginAuthFlow(hubUrlInput.value, { openWebAuth: true });
});

qrWebAuthBtn.addEventListener("click", () => {
  if (!activeChallenge || !activeHubMeta) return;
  qrStatus.textContent = msg("popupWebAuthWaiting");
  openWebAuthTab(activeHubMeta.hubUrl, activeChallenge.id);
});

qrBackBtn.addEventListener("click", async () => {
  const seq = ++flowSeq;
  stopPolling();
  activeChallenge = null;
  await clearPendingPairing();
  if (seq !== flowSeq) return;
  const latest = await readState();
  if (seq !== flowSeq) return;
  renderSetup(latest);
});

qrRefreshBtn.addEventListener("click", () => {
  void beginAuthFlow(activeHubMeta?.hubUrl || hubUrlInput.value, { openWebAuth: false, fromQr: true });
});

confirmNumber.addEventListener("input", () => {
  confirmNumber.value = confirmNumber.value.replace(/\D/g, "").slice(0, 2);
  confirmBtn.disabled = isConfirming() || confirmNumber.value.length !== 2;
});

confirmForm.addEventListener("submit", async (e) => {
  e.preventDefault();
  if (isConfirming() || !activeChallenge || !activeHubMeta || confirmNumber.value.length !== 2) return;
  const seq = flowSeq;
  confirmInFlightSeq = seq;
  confirmBtn.disabled = true;
  confirmBtn.textContent = msg("popupQrConfirming");
  showQrError("");
  try {
    const res = await confirmBrowserLogin(activeHubMeta.hubUrl, {
      id: activeChallenge.id,
      secret: activeChallenge.secret,
      number: confirmNumber.value,
    });
    if (seq !== flowSeq) return;
    if (res.state === "approved" && res.token && res.id) {
      await completeSignIn(res);
      return;
    }
    confirmInFlightSeq = -1;
    confirmBtn.disabled = confirmNumber.value.length !== 2;
    confirmBtn.textContent = msg("popupQrConfirm");
  } catch (err) {
    if (seq !== flowSeq) return;
    if (err.upgradeMessageKey) return stopLoginForUpgrade(err.upgradeMessageKey);
    // Terminal challenge states settle before the button is touched: never briefly
    // re-enable confirm for a challenge the hub has already ended.
    if (err instanceof HubRequestError && err.state === "denied") {
      await endChallengeWithError("popupQrDenied");
      return;
    }
    if (err instanceof HubRequestError && err.state === "voided") {
      await endChallengeWithError("popupQrVoided");
      return;
    }
    if (err instanceof HubRequestError && err.status === 410) {
      await endChallengeWithError("popupQrExpired");
      return;
    }
    confirmInFlightSeq = -1;
    confirmBtn.disabled = confirmNumber.value.length !== 2;
    confirmBtn.textContent = msg("popupQrConfirm");
    showQrError(err?.message || "Confirmation failed");
  } finally {
    if (confirmInFlightSeq === seq) confirmInFlightSeq = -1;
  }
});

commentForm.addEventListener("submit", async (event) => {
  event.preventDefault();
  if (isCommenting()) return;
  const seq = connectedSeq;
  commentSubmitSeq = seq;
  commentError.hidden = true;
  let key = "errorContextInvalidated";
  try {
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    if (seq !== connectedSeq) return;
    if (!tab?.id || !/^https?:/i.test(tab.url || "")) {
      key = "popupPickElementUnsupportedPage";
    } else {
      const reply = await chrome.tabs.sendMessage(tab.id, { type: popup.commentForm.message });
      if (seq !== connectedSeq) return;
      if (reply?.ok) {
        window.close();
        return;
      }
      if (reply?.reason === "no-selection") key = "errorNoSelection";
      if (reply?.reason === "url-blocked") key = "popupPickElementBlockedSite";
    }
  } catch { /* The tab may not have a content script after an update. */ } finally {
    if (commentSubmitSeq === seq) commentSubmitSeq = -1;
  }
  if (seq !== connectedSeq) return;
  commentError.textContent = msg(key);
  commentError.hidden = false;
});

toggleSelectionBtn.addEventListener("change", () =>
  saveShowSelectionButton(toggleSelectionBtn.checked));
toggleContextMenus.addEventListener("change", () =>
  saveContextMenusEnabled(toggleContextMenus.checked));
toggleAnnotateBtn.addEventListener("change", async () => {
  await saveAnnotateEnabled(toggleAnnotateBtn.checked);
  renderPageTools();
});
toggleInPageHotkeys.addEventListener("change", async () => {
  await saveInPageHotkeys(toggleInPageHotkeys.checked);
  renderPageTools();
});

let pickerTargetTabId = null;
let pickerTimer = null;
let pickerSeq = 0;

function stopPickerRetry() {
  pickerSeq++;
  clearTimeout(pickerTimer);
  pickerTimer = null;
}

function showPickerStatus(messageKey, { retry = false } = {}) {
  pickElementStatusText.textContent = msg(messageKey);
  pickElementStatus.hidden = false;
  pickElementRetry.hidden = !retry;
}

function hidePickerStatus() {
  stopPickerRetry();
  if (pickElementStatus) pickElementStatus.hidden = true;
  if (pickElementRetry) pickElementRetry.hidden = true;
}

function sendPickerStart(tabId, attempt = 0, seq = pickerSeq, connSeq = connectedSeq) {
  if (popupUnloaded || seq !== pickerSeq || connSeq !== connectedSeq || !toggleAnnotateBtn.checked) return;
  chrome.tabs.sendMessage(tabId, { type: popup.pickElementBtn.message }, (res) => {
    if (popupUnloaded || seq !== pickerSeq || connSeq !== connectedSeq || !toggleAnnotateBtn.checked) return;
    const err = chrome.runtime?.lastError;
    if (err || !res) {
      // Right after a reload the content script is not listening yet; retry briefly.
      if (attempt < 12) {
        clearTimeout(pickerTimer);
        pickerTimer = setTimeout(() => {
          pickerTimer = null;
          sendPickerStart(tabId, attempt + 1, seq, connSeq);
        }, 250);
        return;
      }
      showPickerStatus("popupPickElementStaleHint", { retry: true });
      return;
    }
    if (res.ok) {
      annotateSyncPending = false;
      hidePickerStatus();
      window.close();
      return;
    }
    if ((res.reason === "disabled" || res.reason === "unavailable") && annotateSyncPending && attempt < 12) {
      // Wait briefly for content.js to observe chrome.storage.onChanged after annotate was enabled.
      clearTimeout(pickerTimer);
      pickerTimer = setTimeout(() => {
        pickerTimer = null;
        sendPickerStart(tabId, attempt + 1, seq, connSeq);
      }, 250);
      return;
    }
    if (res.reason === "url-blocked") {
      showPickerStatus("popupPickElementBlockedSite");
    } else if (res.reason === "disabled") {
      annotateSyncPending = false;
      showPickerStatus("popupPickElementDisabledHint");
    } else {
      showPickerStatus("popupPickElementStaleHint", { retry: true });
    }
  });
}

async function launchPickerForActiveTab() {
  hidePickerStatus();
  if (!toggleAnnotateBtn.checked) return;
  const seq = pickerSeq;
  const connSeq = connectedSeq;
  const pending = pendingAnnotateWrite;
  if (pending) {
    const committed = await pending;
    if (popupUnloaded || seq !== pickerSeq || connSeq !== connectedSeq || !toggleAnnotateBtn.checked || !committed) {
      return;
    }
  }
  try {
    chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
      if (popupUnloaded || seq !== pickerSeq || connSeq !== connectedSeq || !toggleAnnotateBtn.checked) return;
      const tab = tabs?.[0];
      if (!tab?.id) {
        showPickerStatus("popupPickElementNoTab");
        return;
      }
      if (!/^https?:/i.test(tab.url || "")) {
        showPickerStatus("popupPickElementUnsupportedPage");
        return;
      }
      pickerTargetTabId = tab.id;
      sendPickerStart(tab.id, 0, seq, connSeq);
    });
  } catch {
    showPickerStatus("popupPickElementStaleHint", { retry: true });
  }
}

if (pickElementBtn) {
  pickElementBtn.addEventListener("click", launchPickerForActiveTab);
}

if (pickElementRetry) {
  pickElementRetry.addEventListener("click", () => {
    const tabId = pickerTargetTabId;
    if (!tabId) return;
    hidePickerStatus();
    if (!toggleAnnotateBtn.checked) return;
    const seq = pickerSeq;
    const connSeq = connectedSeq;
    try {
      chrome.tabs.reload(tabId, () => {
        if (popupUnloaded || seq !== pickerSeq || connSeq !== connectedSeq || !toggleAnnotateBtn.checked) return;
        if (chrome.runtime?.lastError) {
          showPickerStatus("popupPickElementStaleHint", { retry: true });
          return;
        }
        // Give the reloaded document time to reach document_idle, then poll.
        pickerTimer = setTimeout(() => {
          pickerTimer = null;
          sendPickerStart(tabId, 0, seq, connSeq);
        }, 700);
      });
    } catch {
      showPickerStatus("popupPickElementStaleHint", { retry: true });
    }
  });
}

function flashUrlRulesSaved() {
  if (!urlRulesSaved || viewConnected.hidden) return;
  if (popupUnloaded || urlRulesBatchFailed || urlRulesSaveTimer) return;
  if ([...activeUrlRuleWrites].some((write) => write.seq === connectedSeq)) return;
  urlRulesSaved.hidden = false;
  clearTimeout(urlRulesSavedTimer);
  urlRulesSavedTimer = setTimeout(() => {
    urlRulesSavedTimer = null;
    urlRulesSaved.hidden = true;
  }, 1400);
}

urlRulesMode.addEventListener("change", async () => {
  const seq = connectedSeq;
  await saveUrlRules({ mode: urlRulesMode.value });
  if (seq !== connectedSeq) return;
  flashUrlRulesSaved();
});

urlRulesList.addEventListener("input", () => {
  renderRuleChips(urlRulesList.value);
  hideUrlRulesSaved();
  cancelPendingUrlRulesSave();
  const seq = connectedSeq;
  urlRulesSaveTimer = setTimeout(async () => {
    urlRulesSaveTimer = null;
    if (seq !== connectedSeq) return;
    await saveUrlRules({ rulesText: urlRulesList.value });
    if (seq !== connectedSeq) return;
    flashUrlRulesSaved();
  }, 350);
});

if (urlRuleCurrentSiteBtn) {
  urlRuleCurrentSiteBtn.addEventListener("click", async () => {
    const host = urlRuleCurrentSiteBtn.dataset.host || "";
    if (!host) return;
    const seq = connectedSeq;
    const next = appendRule(urlRulesList.value, host);
    urlRulesList.value = next;
    urlRulesMode.value = "blacklist";
    await saveUrlRules({ mode: "blacklist", rulesText: next });
    if (seq !== connectedSeq) return;
    renderRuleChips(urlRulesList.value);
    flashUrlRulesSaved();
  });
}

openPersonaBtn.addEventListener("click", () => {
  if (state?.hubUrl) {
    chrome.tabs.create({ url: state.hubUrl });
  }
});

signOutBtn.addEventListener("click", () => {
  if (signingOut) return;
  forceLocalSignOut = false;
  signOutMessage.textContent = msg("popupSignOutConfirm");
  signOutYesBtn.textContent = msg("popupSignOutYes");
  connectedActions.hidden = true;
  signOutConfirm.hidden = false;
});

signOutCancelBtn.addEventListener("click", () => {
  if (signingOut) return;
  forceLocalSignOut = false;
  signOutConfirm.hidden = true;
  connectedActions.hidden = false;
});

signOutYesBtn.addEventListener("click", async () => {
  if (signingOut) return;
  const seq = connectedSeq;
  const token = ++signOutToken;
  signingOut = true;
  signOutYesBtn.disabled = true;
  if (signOutCancelBtn) signOutCancelBtn.disabled = true;
  try {
    const current = await readState();
    if (seq !== connectedSeq) return;
    if (forceLocalSignOut) {
      await clearPairing({ unrevokedDeviceId: current.deviceId });
      if (seq !== connectedSeq) return;
      const nextState = await readState();
      if (seq !== connectedSeq) return;
      renderSetup(nextState);
      return;
    }
    const revoke = await revokeDeviceCredential(current.hubUrl, current.token, current.deviceId);
    if (seq !== connectedSeq) return;
    if (revoke.ok) {
      await clearPairing();
      if (seq !== connectedSeq) return;
      const nextState = await readState();
      if (seq !== connectedSeq) return;
      renderSetup(nextState);
      return;
    }
    forceLocalSignOut = true;
    signOutMessage.textContent = revoke.upgradeMessageKey
      ? msg("popupSignOutUpgrade", [msg(revoke.upgradeMessageKey)])
      : msg("popupSignOutRevokeFailed", [revoke.error || "Network error"]);
    signOutYesBtn.textContent = msg("popupSignOutAnyway");
  } finally {
    if (signOutToken === token) {
      signingOut = false;
      signOutYesBtn.disabled = false;
      if (signOutCancelBtn) signOutCancelBtn.disabled = false;
    }
  }
});

window.addEventListener("unload", () => {
  popupUnloaded = true;
  destinationPicker?.dispose();
  flowSeq++;
  connectedSeq++;
  setupPrefillSeq++;
  stopPolling();
  stopPickerRetry();
  clearUrlRulesTimers();
  if (urlRulesSaved) urlRulesSaved.hidden = true;
});

globalThis.PersonaExtensionTheme.apply(document, destinationCss);
applyI18n();
flushBackgroundPreferenceWrites().then(() => {
  if (popupUnloaded) return null;
  return readState();
}).then(async (current) => {
  if (!current || popupUnloaded) return;
  if (current.hubUrl && current.token) {
    renderConnected(current);
    return;
  }
  const pending = await readPendingPairing().catch(() => null);
  if (popupUnloaded) return;
  if (pending) {
    state = current;
    hubUrlInput.value = pending.hubUrl;
    activeHubMeta = { hubUrl: pending.hubUrl, hubName: pending.hubName || pending.hubUrl };
    activeChallenge = {
      id: pending.id,
      secret: pending.secret,
      qr: pending.qr,
      expires_at: pending.expiresAt,
    };
    const seq = ++flowSeq;
    renderChallengeView(activeChallenge, { statusText: msg("popupWebAuthWaiting") });
    void pollOnce(seq);
    return;
  }
  renderSetup(current);
}).catch(() => {});
