#!/usr/bin/env python3
"""The configuration a hub accepts: the form subset every app draws (the hub's "Configuration: the form subset").

A hub reads a manifest's `configuration` with its own parser (nwverse/persona server/internal/extension/schema.go
ParseSchema, and checkConfigured in configured.go) and refuses the whole manifest when anything is outside the subset;
the catalog then drops that entry with a warning, so an extension published here would be missing from every
marketplace (#494). check() mirrors those rules for scripts/manifest.py check, which CI runs before any publication.

Mirrored on purpose, not imported: the hub's parser is Go in another repository. When the hub widens the subset, widen
it here in the same change that starts using it.
"""
import json, math, re
from urllib.parse import urlsplit

# Root keys the pre-#14833 top-level compatibility mode knows.
LEGACY_ROOT_KEYS = ("$schema", "type", "properties", "required", "title", "description")
# x-speech-provider is the host speech-provider binding the Hub reads at the configuration root
# (nwverse/persona#31168, server/internal/extension/schema.go); the Hub's root allowlist names it. It first
# shipped in Hub build 202612131627, after the pre-#14833 mode, so the legacy gate keeps refusing it.
ROOT_KEYS = LEGACY_ROOT_KEYS + ("x-speech-provider",)
LEGACY_DESCRIBING = ("title", "description", "default", "x-confirm")
DESCRIBING = LEGACY_DESCRIBING + ("section",)
KEYS_FOR = {
    "string": ("enum", "oneOf", "format", "x-os", "x-launcher-field", "x-machine-field", "x-model-field", "pattern", "minLength", "maxLength"),
    "integer": ("enum", "oneOf", "minimum", "maximum"),
    "number": ("enum", "oneOf", "minimum", "maximum"),
    "boolean": (),
    "array": ("items", "minItems", "maxItems", "uniqueItems"),
    "object": ("properties", "required"),
}
LEGACY_FORMATS = ("uri", "email", "hostname", "machine", "launcher")
FORMATS = LEGACY_FORMATS + ("model", "effort")
SECTIONS = ("connection", "channel", "inbox", "advanced")
SYSTEMS = ("darwin", "linux", "windows")
# Mirrors the Hub's plain object-list bounds (nwverse/persona server/internal/extension/kv_migration.go).
OBJECT_LIST_MOST = 64
OBJECT_LIST_FIELDS_MOST = 16
# Mirrors server/internal/proto/session.go EffortWords ("auto" + EffortWords) and modelid.go ValidModelID.
EFFORT_VALUES = ("auto", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra")
MODEL_ID_MAX_LEN = 256
MODEL_ID_RE = re.compile(r"(?:[A-Za-z0-9]|~[A-Za-z0-9])[A-Za-z0-9._/:@\[\]-]*")
FIELD_NAME = re.compile(r"[A-Za-z_][A-Za-z0-9_-]{0,63}")
HOSTNAME = re.compile(r"(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)*[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?")
EMAIL = re.compile(r"[^@\s<>()\[\],;:\"]+@[^@\s<>()\[\],;:\"]+")
CONFIG_NETWORK = "config:"
SECRET_HINTS = ("", "last4")


class Refused(ValueError):
    """The hub refuses the configuration; the message is where and why, as the hub says it."""


def check(manifest, allow_section=True):
    """Raise Refused when a hub would refuse manifest's configuration (or what refers to it)."""
    fields = parse(manifest.get("configuration"), allow_section=allow_section)
    check_configured(manifest, fields or [])


def parse(schema, allow_section=True):
    """The top-level fields of a configuration schema ([] for none), each a dict with its name and rules."""
    if schema is None or schema == {}:
        return []
    if not isinstance(schema, dict):
        raise Refused("configuration: an object")
    root_keys = ROOT_KEYS if allow_section else LEGACY_ROOT_KEYS
    for k in schema:
        if k not in root_keys:
            raise Refused("configuration: %r is not in the subset the forms draw" % k)
    if schema.get("type") != "object":
        raise Refused('configuration: the root is {"type": "object", "properties": {…}}')
    return _properties(schema, "", 0, allow_section=allow_section)


def _properties(obj, at, depth, allow_section=True):
    props = obj.get("properties")
    if not isinstance(props, dict):
        raise Refused("configuration: %sproperties: %s" % (at, "missing" if props is None else "an object"))
    required = obj.get("required", [])
    if not isinstance(required, list) or not all(isinstance(r, str) for r in required):
        raise Refused("configuration: %srequired: a list of names" % at)
    for r in required:
        if r not in props:
            raise Refused("configuration: %srequired: %r is not a property" % (at, r))
    out = []
    for name, raw in props.items():
        f = _field(name, raw, at + name + ".", depth, allow_section=allow_section)
        f["required"] = name in required
        out.append(f)
    by_name = {f["name"]: f for f in out}
    for f in out:
        fmt = f.get("format", "")
        if fmt == "model":
            lf = f.get("launcher_field", "")
            if not lf or lf not in by_name or by_name[lf].get("format") != "launcher":
                raise _fail(at + f["name"] + ".", "format model requires x-launcher-field referencing a sibling launcher field")
            mf = f.get("machine_field", "")
            if mf and (mf not in by_name or by_name[mf].get("format") != "machine"):
                raise _fail(at + f["name"] + ".", "x-machine-field must reference a sibling machine field")
        elif fmt == "effort":
            modf = f.get("model_field", "")
            if not modf or modf not in by_name or by_name[modf].get("format") != "model":
                raise _fail(at + f["name"] + ".", "format effort requires x-model-field referencing a sibling model field")
    return out


def _fail(at, message):
    return Refused("configuration: %s: %s" % (at.rstrip("."), message))


def _count(m, k, at):
    if k not in m:
        return None
    v = m[k]
    if isinstance(v, bool) or not isinstance(v, int) or v < 0:
        raise _fail(at, "%s: a whole number, 0 or more" % k)
    return v


def _is_finite_number(v):
    return not isinstance(v, bool) and (isinstance(v, int) or (isinstance(v, float) and math.isfinite(v)))


def _json_equal(a, b):
    """JSON-typed deep equality: booleans never match numbers, while 1 == 1.0."""
    if isinstance(a, bool) or isinstance(b, bool):
        return isinstance(a, bool) and isinstance(b, bool) and a is b
    if isinstance(a, (int, float)) and isinstance(b, (int, float)):
        if not (_is_finite_number(a) and _is_finite_number(b)):
            return False
        return a == b
    if type(a) is not type(b):
        return False
    if isinstance(a, list):
        return len(a) == len(b) and all(_json_equal(x, y) for x, y in zip(a, b))
    if isinstance(a, dict):
        return a.keys() == b.keys() and all(_json_equal(a[k], b[k]) for k in a)
    return a == b


def _valid_model_id(v):
    return isinstance(v, str) and 0 < len(v) <= MODEL_ID_MAX_LEN and MODEL_ID_RE.fullmatch(v) is not None


def _valid_uri(v):
    if any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in v):
        return False
    try:
        u = urlsplit(v)
        _ = u.port
    except ValueError:
        return False
    return bool(u.scheme and u.netloc and u.hostname)


def _number(m, k, at):
    if k not in m:
        return None
    v = m[k]
    if not _is_finite_number(v):
        raise _fail(at, "%s: a number" % k)
    return v


def _check_object_list_bounds(list_raw, item, item_raw, at):
    """The Hub's validateObjectList rules for a top-level array of flat scalar objects."""
    max_items = _count(list_raw, "maxItems", at)
    if max_items is None or max_items < 1 or max_items > OBJECT_LIST_MOST:
        raise _fail(at, "maxItems: required, from 1 to %d" % OBJECT_LIST_MOST)
    min_items = _count(list_raw, "minItems", at)
    if min_items is not None and min_items > max_items:
        raise _fail(at, "minItems: no more than maxItems")
    if "default" in item_raw:
        raise _fail(at + "items.", "default: object-list items have no defaults")
    fields = item.get("fields") or []
    if not 1 <= len(fields) <= OBJECT_LIST_FIELDS_MOST:
        raise _fail(at + "items.", "properties: from 1 to %d fields" % OBJECT_LIST_FIELDS_MOST)
    for sub in fields:
        if sub["name"] == "_id":
            raise _fail(at + "items.properties.", "_id: reserved")
        if sub["type"] in ("object", "array"):
            raise _fail(at + "items.", "properties: scalar fields only")


def _field(name, raw, at, depth, allow_section=True, entry_item=False):
    if not FIELD_NAME.fullmatch(name):
        raise _fail(at, "not a usable property name")
    if not isinstance(raw, dict):
        raise _fail(at, "an object")
    t = raw.get("type")
    if t not in KEYS_FOR:
        raise _fail(at, "type %r: string, integer, number, boolean, array or object" % (t if isinstance(t, str) else ""))
    describing = DESCRIBING if allow_section else LEGACY_DESCRIBING
    for k in raw:
        if k != "type" and k not in describing and k not in KEYS_FOR[t]:
            raise _fail(at, "%r is not in the subset the forms draw for a %s" % (k, t))
    f = {"name": name, "type": t}
    for k in ("title", "description", "format", "pattern", "x-confirm", "section", "x-launcher-field", "x-machine-field", "x-model-field"):
        if k in raw and not isinstance(raw[k], str):
            raise _fail(at, "%s: a string" % k)
    for k in ("minLength", "maxLength", "minItems", "maxItems"):
        f[k] = _count(raw, k, at)
    for k in ("minimum", "maximum"):
        f[k] = _number(raw, k, at)
    if f["minLength"] is not None and f["maxLength"] is not None and f["minLength"] > f["maxLength"]:
        raise _fail(at, "minLength: no more than maxLength")
    if f["minItems"] is not None and f["maxItems"] is not None and f["minItems"] > f["maxItems"]:
        raise _fail(at, "minItems: no more than maxItems")
    if f["minimum"] is not None and f["maximum"] is not None and f["minimum"] > f["maximum"]:
        raise _fail(at, "minimum: no more than maximum")
    if "uniqueItems" in raw and not isinstance(raw["uniqueItems"], bool):
        raise _fail(at, "uniqueItems: true or false")
    f["uniqueItems"] = raw.get("uniqueItems", False)
    f["format"] = raw.get("format", "")
    allowed_formats = FORMATS if allow_section else LEGACY_FORMATS
    if f["format"] and f["format"] not in allowed_formats:
        raise _fail(at, "format %r: %s" % (f["format"], ", ".join(allowed_formats)))
    for link_key, req_fmt, dest in (
        ("x-launcher-field", "model", "launcher_field"),
        ("x-machine-field", "model", "machine_field"),
        ("x-model-field", "effort", "model_field"),
    ):
        if link_key in raw:
            if not allow_section or f["format"] != req_fmt:
                raise _fail(at, "%s: only with format %s" % (link_key, req_fmt))
            f[dest] = raw[link_key]
    f["section"] = raw.get("section", "")
    if f["section"] and f["section"] not in SECTIONS:
        raise _fail(at, "section %r: connection, channel, inbox or advanced" % f["section"])
    if "x-os" in raw:
        if f["format"] != "machine":
            raise _fail(at, "x-os: only with format machine")
        os_ = raw["x-os"]
        if not isinstance(os_, list) or not os_ or any(o not in SYSTEMS for o in os_):
            raise _fail(at, "x-os: a list of darwin, linux, windows")
    f["pattern"] = None
    if raw.get("pattern"):
        try:
            f["pattern"] = re.compile(raw["pattern"])
        except re.error:
            # Go's RE2 and Python's re differ at the edges: leave a pattern only Go reads to the hub.
            f["pattern"] = None
    f["enum"] = None
    if "enum" in raw:
        if not isinstance(raw["enum"], list) or not raw["enum"]:
            raise _fail(at, "enum: a list of values")
        f["enum"] = list(raw["enum"])
    if "oneOf" in raw:
        if f["enum"] is not None:
            raise _fail(at, "enum and oneOf: one of them")
        choices = raw["oneOf"]
        if not isinstance(choices, list) or not choices:
            raise _fail(at, 'oneOf: only [{"const": …, "title": "…"}] (an enum with labels)')
        f["enum"] = []
        for c in choices:
            if not isinstance(c, dict) or "const" not in c or len(c) > 2 or (len(c) == 2 and not isinstance(c.get("title"), str)):
                raise _fail(at, 'oneOf: only [{"const": …, "title": "…"}] (an enum with labels)')
            f["enum"].append(c["const"])
    if f["format"] in ("model", "effort") and f["enum"]:
        raise _fail(at, "format %r cannot be combined with enum or oneOf" % f["format"])
    if t == "array":
        if "items" not in raw:
            raise _fail(at, "items: required")
        # The current Hub accepts either a string item or one flat object item on a top-level list
        # (nwverse/persona#26303 plain object lists; validateObjectList in kv_migration.go). The legacy
        # allow_section=False gate mirrors a pre-#14833 Hub, which predates object lists as well, so it keeps
        # refusing them.
        object_list_ok = allow_section and depth == 0
        item = _field("items", raw["items"], at + "items.", depth + 1,
                      allow_section=allow_section, entry_item=object_list_ok)
        if item["type"] != "string" and not (item["type"] == "object" and object_list_ok):
            raise _fail(at, "items: only strings, or one flat object in a top-level list")
        if item["type"] == "object" and object_list_ok:
            _check_object_list_bounds(raw, item, raw["items"], at)
        f["items"] = item
    elif t == "object":
        if depth > 0 and not entry_item:
            raise _fail(at, "an object only at the first level or as a top-level array's entry")
        f["fields"] = _properties(raw, at, depth + 1, allow_section=allow_section)
        for sub in f["fields"]:
            if sub["type"] == "object":
                raise _fail(at, "an object only at the first level or as a top-level array's entry")
    for v in f["enum"] or []:
        why = value_error(f, v)
        if why:
            raise _fail(at, "enum value %s: %s" % (json.dumps(v, ensure_ascii=False), why))
    if "default" in raw:
        why = value_error(f, raw["default"])
        if why:
            raise _fail(at, "default: %s" % why)
        f["default"] = raw["default"]
    return f


def value_error(f, v):
    """Why a value does not fit field f ("" when it does): the hub's Field.check."""
    t = f["type"]
    if t == "object":
        if not isinstance(v, dict):
            return "not an object"
        names = [s["name"] for s in f["fields"]]
        for k in v:
            if k not in names:
                return "%s: not a field" % k
        for s in f["fields"]:
            if s["name"] not in v or v[s["name"]] is None:
                if s["required"] and "default" not in s:
                    return "%s: required" % s["name"]
                continue
            why = value_error(s, v[s["name"]])
            if why:
                return "%s: %s" % (s["name"], why)
        return ""
    if t == "array":
        if not isinstance(v, list):
            return "not a list"
        min_items = f.get("minItems")
        max_items = f.get("maxItems")
        if min_items is not None and len(v) < min_items:
            return "fewer than %d items" % min_items
        if max_items is not None and len(v) > max_items:
            return "more than %d items" % max_items
        seen = []
        for i, item in enumerate(v):
            why = value_error(f["items"], item)
            if why:
                return "item %d: %s" % (i + 1, why)
            if f.get("uniqueItems") and any(_json_equal(item, prev) for prev in seen):
                return "item %d is a duplicate" % (i + 1)
            seen.append(item)
        return ""
    if t == "boolean":
        if not isinstance(v, bool):
            return "not true or false"
    if t in ("integer", "number"):
        if not _is_finite_number(v):
            return "not a number"
        if t == "integer" and isinstance(v, float) and not v.is_integer():
            return "not a whole number"
        minimum = f.get("minimum")
        maximum = f.get("maximum")
        if minimum is not None and v < minimum:
            return "below %s" % minimum
        if maximum is not None and v > maximum:
            return "above %s" % maximum
    if t == "string":
        if not isinstance(v, str):
            return "not a string"
        min_length = f.get("minLength")
        max_length = f.get("maxLength")
        if min_length is not None and len(v) < min_length:
            return "shorter than %d characters" % min_length
        if max_length is not None and len(v) > max_length:
            return "longer than %d characters" % max_length
        pattern = f.get("pattern")
        if pattern is not None and not pattern.search(v):
            return "does not match its pattern"
        fmt = f.get("format", "")
        if fmt == "uri":
            if not _valid_uri(v):
                return "not a URI"
        elif fmt == "email" and not EMAIL.fullmatch(v):
            return "not an email address"
        elif fmt == "hostname" and not HOSTNAME.fullmatch(v):
            return "not a host name"
        elif fmt in ("machine", "launcher") and (not v or v.strip() != v):
            return "not a %s name" % fmt
        elif fmt == "model" and (v.strip() != v or not _valid_model_id(v)):
            return "not a model name"
        elif fmt == "effort" and (v.strip() != v or v not in EFFORT_VALUES):
            return "not an effort level"
    if f.get("enum") is not None and not any(_json_equal(v, choice) for choice in f["enum"]):
        return "not one of its choices"
    return ""


def check_configured(manifest, fields):
    """The hub's checkConfigured: a "config:<field>" network entry names a top-level string field of format uri with no
    default (only the user writes the address it reaches); a secret's hint is one the hub knows."""
    permissions = manifest.get("permissions")
    if permissions is None:
        network = []
    elif not isinstance(permissions, dict):
        raise Refused("permissions: an object")
    else:
        network = permissions.get("network")
        if network is None:
            network = []
        elif not isinstance(network, list):
            raise Refused("permissions.network: a list of host or config entries")
    by_name = {f["name"]: f for f in fields}
    for entry in network:
        if not isinstance(entry, str) or not entry.startswith(CONFIG_NETWORK):
            continue
        rest = entry[len(CONFIG_NETWORK):]
        field = rest[:-len(":http")] if rest.endswith(":http") else rest
        f = by_name.get(field)
        if not field or ":" in field:
            raise Refused("permissions.network: %r: config:<field> or config:<field>:http" % entry)
        if f is None:
            raise Refused("permissions.network: configuration has no field %r" % field)
        if f["type"] != "string" or f["format"] != "uri":
            raise Refused("permissions.network: configuration.%s: the address it reaches is a string of format uri" % field)
        if "default" in f:
            raise Refused("permissions.network: configuration.%s: the address it reaches has a default, but only the user writes it" % field)
    secrets = manifest.get("secrets")
    if secrets is None:
        return
    if not isinstance(secrets, list):
        raise Refused("secrets: a list of secret declarations")
    for s in secrets:
        if not isinstance(s, dict):
            raise Refused("secrets: each entry must be an object")
        hint = s.get("hint", "")
        if hint is None:
            hint = ""
        if not isinstance(hint, str) or hint not in SECRET_HINTS:
            raise Refused("secrets.%s.hint: %r (only %r)" % (s.get("name"), hint, "last4"))
