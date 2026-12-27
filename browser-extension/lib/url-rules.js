// URL rules deciding whether the in-page "Ask Persona" selection button may appear.
//
// This file intentionally has no ESM `export` statements: it is loaded both as a classic
// content script (manifest content_scripts, before content.js) and imported for its
// globalThis side effect by node:test. background/popup read/write the raw strings and do
// not need the matcher. Keeping one implementation here avoids content.js drifting from
// the unit-tested rules in a no-build extension.
(function installPersonaUrlRules(root) {
  const MODE_BLACKLIST = "blacklist";
  const MODE_WHITELIST = "whitelist";

  function normalizeMode(mode) {
    return mode === MODE_WHITELIST ? MODE_WHITELIST : MODE_BLACKLIST;
  }

  // Splits the textarea value (one rule per line) or a string array into trimmed,
  // non-empty rules. An array is used as given; a string is split on line breaks.
  function parseRules(raw) {
    if (Array.isArray(raw)) {
      return raw.map((r) => String(r ?? "").trim()).filter(Boolean);
    }
    return String(raw ?? "")
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter(Boolean);
  }

  function escapeRegExp(s) {
    return String(s).replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  }

  function tryHttpUrl(raw) {
    try {
      const u = new URL(raw);
      return u.protocol === "http:" || u.protocol === "https:" ? u : null;
    } catch {
      return null;
    }
  }

  function withoutHash(u) {
    return `${u.origin}${u.pathname}${u.search}`;
  }

  function splitHostPort(hostPort) {
    if (hostPort.startsWith("[")) {
      const close = hostPort.indexOf("]");
      if (close >= 0) {
        const rest = hostPort.slice(close + 1);
        if (/^:(?:\d+|\*)$/.test(rest)) {
          return { host: hostPort.slice(0, close + 1), port: rest };
        }
      }
      return { host: hostPort, port: "" };
    }
    const match = /^(.*)(:(?:\d+|\*))$/.exec(hostPort);
    return match ? { host: match[1], port: match[2] } : { host: hostPort, port: "" };
  }

  function normalizeHost(host) {
    if (host.startsWith("[") && host.endsWith("]") && !host.includes("*")) {
      try {
        return new URL(`http://${host}`).hostname || host;
      } catch {
        return host;
      }
    }
    if (!/[^\x00-\x7f]/.test(host)) return host;
    const dotted = host.replace(/[\u3002\uff0e\uff61]/g, ".");
    if (!dotted.includes("*")) {
      try {
        return new URL(`http://${dotted}`).hostname || dotted;
      } catch {
        return dotted;
      }
    }
    return dotted
      .split(".")
      .map((label) => {
        if (!label || label.includes("*") || !/[^\x00-\x7f]/.test(label)) return label;
        try {
          return new URL(`http://${label}`).hostname || label;
        } catch {
          return label;
        }
      })
      .join(".");
  }

  function encodeUrlChars(text, extraChars) {
    let out = "";
    for (const ch of text) {
      const cp = ch.codePointAt(0);
      if (cp <= 0x1f || cp >= 0x7f || extraChars.includes(ch)) {
        if (ch === "'") {
          out += "%27";
        } else {
          try {
            out += encodeURIComponent(ch);
          } catch {
            out += "%EF%BF%BD";
          }
        }
      } else {
        out += ch;
      }
    }
    return out;
  }

  function normalizePathPart(pathPart) {
    const queryAt = pathPart.indexOf("?");
    const rawPath = queryAt >= 0 ? pathPart.slice(0, queryAt) : pathPart;
    const rawQuery = queryAt >= 0 ? pathPart.slice(queryAt) : "";
    return encodeUrlChars(rawPath, ' "<>`{}') + (rawQuery ? encodeUrlChars(rawQuery, ' "<>\'') : "");
  }

  // Compiles one rule into an anchored RegExp tested against the normalized URL
  // (always http/https, trailing "/" present, credentials and hash removed). Returns null when empty.
  //
  // Accepted forms ("*" is the only wildcard):
  //   example.com                 host itself + every subdomain, any port/path
  //   *.example.com               any matching host (here: subdomains), any path
  //   example.com/news/*          host exactly example.com, path glob
  //   *shop*.example.com/p?x=*   wildcards in host, path and query
  //   https://example.com/x       explicit scheme (http:// or https://)
  function compileRule(ruleRaw) {
    let rule = String(ruleRaw ?? "").trim();
    const hashAt = rule.indexOf("#");
    if (hashAt >= 0) rule = rule.slice(0, hashAt).trim();
    if (!rule) return null;

    let schemeSource = "https?";
    const schemeMatch = /^([a-z][a-z0-9+.-]*|\*):\/\//i.exec(rule);
    if (schemeMatch) {
      const scheme = schemeMatch[1].toLowerCase();
      if (scheme === "*") schemeSource = "https?";
      else if (scheme === "http" || scheme === "https") schemeSource = scheme;
      else return null; // unsupported scheme rule (chrome://, about:, ...): ignore it
      rule = rule.slice(schemeMatch[0].length);
    }

    const slash = rule.indexOf("/");
    const query = rule.indexOf("?");
    const sep = slash >= 0 && (query < 0 || slash < query) ? slash : query;
    const hostPort = sep === -1 ? rule : rule.slice(0, sep);
    let pathPart = sep === -1 ? "" : rule.slice(sep);
    if (pathPart.startsWith("?")) pathPart = `/${pathPart}`;
    if (!hostPort) return null;

    const { host, port } = splitHostPort(hostPort);
    if (!host) return null;
    const normalizedHost = normalizeHost(host);

    // Wildcards in the HOST must never cross a path separator or port delimiter:
    // compiling them to ".*" let "*.example.com" match "https://evil.net/path/allowed.example.com"
    // and "[^/]*" let "https://api.*:443/docs/*" swallow ":8443".
    const isBracketedIpv6 = normalizedHost.startsWith("[") && normalizedHost.endsWith("]");
    const hostHasWildcard = host.includes("*");
    const hostWildcardClass = isBracketedIpv6 ? "[^/\\]]*" : "[^/:]*";
    let hostPattern = escapeRegExp(normalizedHost).replace(/\\\*/g, hostWildcardClass);
    // A bare name without wildcards ("example.com") covers the host itself and every
    // subdomain ("www.example.com", "a.b.example.com") but not "evilexample.com":
    // the optional prefix must end in a dot.
    if (sep === -1 && !hostHasWildcard && !isBracketedIpv6) {
      hostPattern = `(?:[a-z0-9-]+(?:\\.[a-z0-9-]+)*\\.)?${hostPattern}`;
    }

    let originPattern;
    if (!port || port === ":*") {
      originPattern = `${schemeSource}://${hostPattern}(?::\\d+)?`;
    } else if (schemeSource === "https" && port === ":443") {
      originPattern = `https://${hostPattern}`;
    } else if (schemeSource === "http" && port === ":80") {
      originPattern = `http://${hostPattern}`;
    } else if (schemeSource === "https?" && port === ":443") {
      originPattern = `(?:https://${hostPattern}|http://${hostPattern}:443)`;
    } else if (schemeSource === "https?" && port === ":80") {
      originPattern = `(?:http://${hostPattern}|https://${hostPattern}:80)`;
    } else {
      originPattern = `${schemeSource}://${hostPattern}${escapeRegExp(port)}`;
    }

    let source = `^${originPattern}`;
    if (sep === -1) {
      source += "(?:[/?].*)?$";
    } else {
      source += escapeRegExp(normalizePathPart(pathPart)).replace(/\\\*/g, ".*") + "$";
    }

    try {
      return new RegExp(source, "i");
    } catch {
      return null;
    }
  }

  function urlMatchesRule(rawUrl, rule) {
    const u = tryHttpUrl(rawUrl);
    const re = compileRule(rule);
    if (!u || !re) return false;
    return re.test(withoutHash(u));
  }

  function urlMatchesAnyRule(rawUrl, rules) {
    const u = tryHttpUrl(rawUrl);
    if (!u) return false;
    const target = withoutHash(u);
    return parseRules(rules).some((rule) => {
      const re = compileRule(rule);
      return re ? re.test(target) : false;
    });
  }

  function originOf(rawUrl) {
    const u = tryHttpUrl(rawUrl);
    return u ? u.origin : "";
  }

  /**
   * The blacklist line used by "Disable on this site": the bare host. A bare
   * host rule already matches the host itself and every subdomain, any port and
   * path, so no "*." / "/*" decoration is needed. Returns "" for non-http(s).
   */
  function hostRuleForUrl(rawUrl) {
    const u = tryHttpUrl(rawUrl);
    return u ? u.hostname : "";
  }

  /**
   * Appends one rule to newline-separated rule text without duplicates, keeping
   * existing comments/order. Returns the new text. Empty input starts a list.
   */
  function appendRule(rulesText, rule) {
    const line = String(rule ?? "").trim();
    if (!line) return String(rulesText ?? "");
    const existing = parseRules(rulesText);
    if (existing.some((r) => r.toLowerCase() === line.toLowerCase())) {
      return String(rulesText ?? "").replace(/\s*$/, "");
    }
    const base = String(rulesText ?? "").replace(/\s+$/, "");
    return base ? `${base}\n${line}` : line;
  }

  /** Removes every line equal to `rule` (case-insensitive); preserves other lines. */
  function removeRule(rulesText, rule) {
    const line = String(rule ?? "").trim().toLowerCase();
    if (!line) return String(rulesText ?? "");
    return String(rulesText ?? "")
      .split(/\r?\n/)
      .filter((l) => l.trim().toLowerCase() !== line)
      .join("\n")
      .replace(/^\s+|\s+$/g, "");
  }

  /**
   * Detects a first-party Persona Web surface independently of which host the
   * hub is reached through. The stored hubUrl origin alone misses the same hub
   * opened over a different IP / LAN address / domain (127.0.0.1 vs
   * 10.x vs persona.example), which produced a duplicate Ask Persona pill next
   * to Persona Web's own selection toolbar.
   *
   * Signals collected by the content script from the live document:
   *  - hubOriginMatch: location origin equals the connected hubUrl/blockedOrigins
   *  - personaMeta:    apple-mobile-web-app-title/content == "Persona" (static index.html)
   *  - appShell:       rendered [data-app-shell] (signed-in application shell)
   */
  function isPersonaSurface(signals = {}) {
    if (signals.hubOriginMatch) return true;
    if (signals.personaMeta === true) return true;
    if (signals.appShell === true) return true;
    return false;
  }

  /**
   * Single decision for showing the selection button.
   *
   * opts.mode: "blacklist" (default; a matching rule hides the button) or
   *            "whitelist" (the button appears only on a matching rule).
   * opts.rules: string[] or newline-separated text.
   * opts.hubUrl / opts.blockedOrigins: connected Persona hub origins that are ALWAYS
   *            excluded, in either mode, because Persona Web already offers its own
   *            in-page selection comments and the two bubbles would overlap.
   * opts.personaMeta / opts.appShell: first-party page markers (see isPersonaSurface).
   */
  function isSelectionButtonAllowed(rawUrl, opts = {}) {
    const u = tryHttpUrl(rawUrl);
    if (!u) return false;

    const blocked = Array.isArray(opts.blockedOrigins) ? opts.blockedOrigins.slice() : [];
    if (opts.hubUrl) blocked.push(opts.hubUrl);
    let hubOriginMatch = false;
    for (const candidate of blocked) {
      const origin = originOf(candidate);
      if (origin && origin === u.origin) {
        hubOriginMatch = true;
        break;
      }
    }
    if (isPersonaSurface({ hubOriginMatch, personaMeta: opts.personaMeta, appShell: opts.appShell })) {
      return false;
    }

    const matched = urlMatchesAnyRule(u.href, opts.rules);
    return normalizeMode(opts.mode) === MODE_WHITELIST ? matched : !matched;
  }

  /**
   * Fail-closed gate used by the content script. Before the first settings read
   * resolves (`ready === false`) the button must stay hidden, otherwise a fast
   * selection could flash the button under the implicit empty-blacklist default.
   * A detected first-party Persona surface stays hidden even once ready.
   */
  function resolveSelectionGate({ ready = false, url, mode, rules, hubUrl, blockedOrigins, personaMeta, appShell } = {}) {
    if (!ready) return false;
    return isSelectionButtonAllowed(url, { mode, rules, hubUrl, blockedOrigins, personaMeta, appShell });
  }

  root.PersonaUrlRules = {
    MODE_BLACKLIST,
    MODE_WHITELIST,
    normalizeMode,
    parseRules,
    compileRule,
    urlMatchesRule,
    urlMatchesAnyRule,
    originOf,
    hostRuleForUrl,
    appendRule,
    removeRule,
    isPersonaSurface,
    isSelectionButtonAllowed,
    resolveSelectionGate,
  };
})(typeof globalThis !== "undefined" ? globalThis : this);
