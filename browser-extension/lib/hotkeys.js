// Pure matching for the in-page shortcut fallback. chrome.commands is the primary
// path, but some Chromium shells (e.g. Dia) do not apply manifest suggested_key
// bindings, so content scripts can optionally listen for the same chords in-page.
// Same no-ESM-export / globalThis-install convention as url-rules.js.
(function installPersonaHotkeys(root) {
  const { shortcuts } = root.PersonaActions;
  const MAC_MOD = /mac|iphone|ipad|ipod/i;

  function isMacPlatform(nav) {
    try {
      const n = nav || root.navigator;
      const plat = [n?.platform, n?.userAgentData?.platform, n?.userAgent].filter(Boolean).join(" ");
      return MAC_MOD.test(plat);
    } catch {
      return false;
    }
  }

  function isEditableElement(node) {
    if (!node || node.nodeType !== 1) return false;
    const tag = (node.tagName || "").toUpperCase();
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || Boolean(node.isContentEditable);
  }

  /** True when focus is in a field where keys must keep their native meaning. */
  function isEditableTarget(t) {
    if (!t) return false;
    if (isEditableElement(t)) return true;
    // Shadow-DOM retargeting can hide the real field behind its host; composedPath() lives on Event, not Element.
    try {
      const path = typeof t.composedPath === "function" ? t.composedPath() : [];
      return path.some(isEditableElement);
    } catch {
      return false;
    }
  }

  const KEY_ALIASES = {
    command: "meta", cmd: "meta", meta: "meta", "⌘": "meta",
    control: "ctrl", ctrl: "ctrl", macctrl: "ctrl", "⌃": "ctrl",
    option: "alt", alt: "alt", opt: "alt", "⌥": "alt",
    shift: "shift", "⇧": "shift",
  };

  const NAMED_KEY_ALIASES = {
    space: " ",
    up: "arrowup", "↑": "arrowup",
    down: "arrowdown", "↓": "arrowdown",
    left: "arrowleft", "←": "arrowleft",
    right: "arrowright", "→": "arrowright",
    period: ".",
    comma: ",",
  };

  function keyFromCode(code) {
    const c = String(code || "");
    if (/^Key[A-Z]$/.test(c)) return c.slice(3).toLowerCase();
    if (/^Digit[0-9]$/.test(c)) return c.slice(5);
    if (c === "Space") return " ";
    if (c === "Period") return ".";
    if (c === "Comma") return ",";
    if (/^Arrow(?:Up|Down|Left|Right)$/.test(c)) return c.toLowerCase();
    return "";
  }

  function matchesKey(event, expectedKey) {
    const key = String(event.key || "").toLowerCase();
    if (key === expectedKey) return true;
    // Fall back to event.code when modifiers (macOS Option or Shift on digits/punctuation)
    // rewrite event.key to a dead key, diacritic, or shifted symbol, while preserving
    // layout-aware matching whenever event.key is already an ASCII letter or digit.
    if (/^[a-z0-9]$/.test(key)) return false;
    const fromCode = keyFromCode(event.code);
    return Boolean(fromCode && fromCode === expectedKey);
  }

  const GLYPHS = ["⌘", "⇧", "⌥", "⌃"];

  function splitShortcutTokens(s) {
    if (s === "+") return ["+"];
    let body = s;
    let trailingPlus = false;
    if (body.endsWith("+")) {
      const before = body.slice(0, -1).trimEnd();
      if (before.endsWith("+") || GLYPHS.some((g) => before.endsWith(g))) {
        body = before.endsWith("+") ? before.slice(0, -1) : before;
        trailingPlus = true;
      }
    }
    const rawParts = body.includes("+") ? body.split("+") : [body];
    const tokens = [];
    for (const part of rawParts) {
      let rest = part.trim();
      if (!rest) continue;
      for (const g of GLYPHS) {
        if (rest.includes(g)) {
          tokens.push(g);
          rest = rest.split(g).join(" ");
        }
      }
      rest.trim().split(/\s+/).filter(Boolean).forEach((t) => tokens.push(t));
    }
    if (trailingPlus) tokens.push("+");
    return tokens;
  }

  /**
   * Parses a chrome.commands binding string ("⌘⇧E", "Ctrl+Shift+P", "Alt+Shift+A")
   * into {key, ctrl, meta, alt, shift}. Returns null for empty/unbound strings.
   */
  function parseShortcut(raw) {
    const s = String(raw || "").trim();
    if (!s || /not set|未设置|未設定/i.test(s)) return null;
    const tokens = splitShortcutTokens(s);
    const out = { key: "", ctrl: false, meta: false, alt: false, shift: false };
    for (const tok0 of tokens) {
      const tok = tok0.toLowerCase();
      if (Object.hasOwn(KEY_ALIASES, tok)) {
        out[KEY_ALIASES[tok]] = true;
      } else if (/^[a-z0-9]$/.test(tok)) {
        out.key = tok;
      } else if (Object.hasOwn(NAMED_KEY_ALIASES, tok)) {
        out.key = NAMED_KEY_ALIASES[tok];
      } else {
        // Named keys (F keys, arrows) compared by lower-cased event.key.
        out.key = tok;
      }
    }
    return out.key ? out : null;
  }

  function matchesBinding(event, b) {
    if (!b || !matchesKey(event, b.key)) return false;
    for (const m of ["ctrl", "meta", "alt", "shift"]) {
      if (Boolean(event[`${m}Key`]) !== Boolean(b[m])) return false;
    }
    return true;
  }

  // The popup and the page must agree on rebindings and unassigned commands.
  function shortcutFor({ command, key }, commands, mac = isMacPlatform()) {
    const assigned = commands.find(c => c.name === command)?.shortcut;
    const binding = parseShortcut(assigned);
    if (binding) return { text: assigned, binding, fallback: false };
    const text = (mac ? "⌘⇧" : "Ctrl+Shift+") + key.toUpperCase();
    return { text, binding: parseShortcut(text), fallback: true };
  }

  function commandBindings(commands, mac = isMacPlatform()) {
    return Object.fromEntries(Object.entries(shortcuts).map(([action, shortcut]) =>
      [action, shortcutFor(shortcut, commands, mac).binding]));
  }

  function defaultBindings(mac) {
    return commandBindings([], mac);
  }

  /**
   * Maps a keyboard event to "annotate" | "toggle" | null.
   * bindings: parsed parseShortcut() objects, or legacy {key} entries resolved
   * with the platform primary modifier (Cmd on Mac / Ctrl elsewhere).
   */
  function resolveHotkeyAction(event, opts = {}) {
    if (!event) return null;
    if (opts.enabled === false) return null;
    if (isEditableTarget(event.target) || isEditableTarget(event)) return null;
    const mac = typeof opts.isMac === "boolean" ? opts.isMac : isMacPlatform();
    const bindings = opts.bindings || defaultBindings(mac);
    for (const action of Object.keys(shortcuts)) {
      const b = bindings[action];
      if (!b) continue;
      if (b.ctrl !== undefined || b.meta !== undefined || b.alt !== undefined) {
        if (matchesBinding(event, b)) return action;
        continue;
      }
      // Legacy shorthand: exact key + Shift + platform primary, no Alt/other primary.
      if (event.altKey || !event.shiftKey) continue;
      const primary = mac ? event.metaKey : event.ctrlKey;
      const otherPrimary = mac ? event.ctrlKey : event.metaKey;
      if (primary && !otherPrimary && matchesKey(event, b.key)) return action;
    }
    return null;
  }

  root.PersonaHotkeys = {
    isMacPlatform, isEditableTarget, parseShortcut, matchesBinding,
    shortcutFor, defaultBindings, commandBindings, resolveHotkeyAction,
  };
})(typeof globalThis !== "undefined" ? globalThis : this);
