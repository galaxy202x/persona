#!/usr/bin/env python3
"""The hub's own assistant tool names, and the install rules an extension's mcp_tools must pass because of them.

  scripts/hub_tools.py check            every extension's mcp_tools pass the rules below (scripts/manifest.py check
                                        runs the same check)
  scripts/hub_tools.py families         the reserved tool families, one per line, with the hub tool that reserves it
  scripts/hub_tools.py update <dir>     rewrite scripts/hub-tools.json from a checkout of nwverse/persona at <dir>

scripts/hub-tools.json is the one place the hub's tool names are kept. They come from nwverse/persona (server/):

- internal/prompts/mcp.go ToolNames(): every built-in assistant tool is a file internal/prompts/mcp/<scene>/<name>.md,
  and its name is the file's name. `update` reads exactly those file names and records the checkout's commit.
- internal/extmgr/extensions.go reserves them for the hub: reg.Reserve("mcp_tools", prompts.ToolNames()...).
- internal/extension/mcp_tools.go holds the two rules a hub applies when it installs (or dry-runs) an extension:
  - MCPToolPrefix / Manifest.checkMCPTools: every tool name starts with the extension id without "-" plus "_"
    (persona-cards -> personacards_) and has at least one more character.
  - MCPToolFamily / Registry.mcpToolFamilyClashes: a name's family is the name up to and including its first "_"
    (kb_search -> kb_; a name without "_" is its own family, page -> page_). A tool in the family of any reserved
    name is refused with `mcp_tools: "<tool>" starts like the hub's own tools (<reserved name>)`, HTTP 400.

The two rules together mean an extension id whose prefix is itself a reserved family (persona -> persona_, beside the
hub's persona_settings) can declare no tool at all: the id has to change. A hub that adds tools adds families, so run
`update` against a current nwverse/persona main when it does; the check cannot see a hub newer than the list.

A hub can also offer an extension's tools itself as host-managed declarations (HostTools in
server/internal/extmgr, wired by server/internal/assistant/managerhost). scripts/hub-host-tools.json lists those
owners and names, mirroring the hub's HostManagedTool seam: an owner may declare the same reserved-family names in its
manifest so older managers discover them, and the hub deduplicates the declarations. The ownership file is kept beside
the Go offer set (server/internal/healthhost/space.go DeviceToolNames for the health extension); a Go contract test
pins the two together. The owner exemption never covers a name the hub does not itself offer.
"""
import json
import os
import re
import subprocess
import sys
import tempfile

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
PATH = os.path.join(ROOT, "scripts", "extensions", "hub-tools.json")
SOURCE = "nwverse/persona server/internal/prompts/mcp/<scene>/<name>.md (prompts.ToolNames), reserved under " \
         "mcp_tools by server/internal/extmgr/extensions.go"
# What the hub takes as a tool name (server/internal/extension/mcp_tools.go mcpToolID); its own names follow it too,
# except that a built-in may lack the "_" an extension's prefix always gives.
TOOL_NAME = re.compile(r"[a-z][a-z0-9_]{0,63}")
PROMPTS_MCP = os.path.join("server", "internal", "prompts", "mcp")


def _reject_duplicate_keys(pairs):
    # A repeated key is an error, not last-one-wins: a copy could silently overwrite the reserved tool list or a
    # host owner's names, and the hub (Go's encoding/json) keeps the first or last depending on the decoder.
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON key %r" % key)
        result[key] = value
    return result


def _reject_json_constant(value):
    raise ValueError("non-standard JSON constant %s" % value)


def _load_json_strict(path, label):
    """Read label as UTF-8 JSON, refusing duplicate keys and the NaN/Infinity/-Infinity constants."""
    with open(path, "rb") as f:
        raw = f.read()
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError:
        raise ValueError("%s is not valid UTF-8" % label) from None
    try:
        return json.loads(text, object_pairs_hook=_reject_duplicate_keys,
                         parse_constant=_reject_json_constant)
    except ValueError as error:
        raise ValueError("%s: %s" % (label, error)) from None


def _require_nonempty_string(value, what):
    if not isinstance(value, str) or not value:
        raise ValueError("%s must be a non-empty string" % what)
    return value


def family(name):
    """The hub's MCPToolFamily: the name up to and including its first "_", or the name plus "_" without one."""
    _require_nonempty_string(name, "tool name")
    before, sep, _ = name.partition("_")
    return before + "_" if sep else name + "_"


def prefix(extension_id):
    """The hub's MCPToolPrefix: what each of an extension's tool names starts with."""
    _require_nonempty_string(extension_id, "extension id")
    return extension_id.replace("-", "") + "_"


def load(path=None):
    """The hub's tool names from scripts/hub-tools.json, checked: sorted, unique, each a name the hub could have."""
    data = _load_json_strict(path or PATH, "hub-tools.json")
    if not isinstance(data, dict) or set(data) != {"source", "revision", "tools"}:
        raise ValueError("hub-tools.json: want exactly source, revision and tools")
    if not isinstance(data["source"], str) or not data["source"].strip():
        raise ValueError("hub-tools.json: source must name where the names come from")
    if not isinstance(data["revision"], str) or not re.fullmatch(r"[0-9a-f]{40}", data["revision"]):
        raise ValueError("hub-tools.json: revision is the nwverse/persona commit the names were read at")
    tools = data["tools"]
    if not isinstance(tools, list) or not tools or any(not isinstance(t, str) or not TOOL_NAME.fullmatch(t) for t in tools):
        raise ValueError("hub-tools.json: tools is a nonempty list of tool names")
    if tools != sorted(set(tools)):
        raise ValueError("hub-tools.json: tools must be sorted and unique (scripts/hub_tools.py update writes them so)")
    return tools


HOST_TOOLS_PATH = os.path.join(ROOT, "scripts", "extensions", "hub-host-tools.json")
EXTENSION_ID = re.compile(r"[a-z0-9]+(?:-[a-z0-9]+)*")


def load_host_tools(path=None):
    """The hub-offered mcp_tools per extension from hub-host-tools.json: {extension id: sorted tool names}.

    This mirrors the HostManagedTool ownership callback a hub installs on its registry: only the names the hub itself
    offers for that extension are exempt from the reserved-family rule.
    """
    data = _load_json_strict(path or HOST_TOOLS_PATH, "hub-host-tools.json")
    if not isinstance(data, dict) or set(data) != {"source", "owners"}:
        raise ValueError("hub-host-tools.json: want exactly source and owners")
    if not isinstance(data["source"], str) or not data["source"].strip():
        raise ValueError("hub-host-tools.json: source must name where the offers come from")
    owners = data["owners"]
    if not isinstance(owners, dict) or not owners:
        raise ValueError("hub-host-tools.json: owners must be a nonempty object of extension id to tool names")
    out = {}
    for extension_id, names in owners.items():
        if not isinstance(extension_id, str) or len(extension_id) > 32 or not EXTENSION_ID.fullmatch(extension_id):
            raise ValueError("hub-host-tools.json: %r is not a valid extension id" % extension_id)
        if not isinstance(names, list) or not names:
            raise ValueError("hub-host-tools.json: owners.%s must be a nonempty list" % extension_id)
        if names != sorted(set(names)):
            raise ValueError("hub-host-tools.json: owners.%s must be sorted and unique" % extension_id)
        for name in names:
            if not isinstance(name, str) or not TOOL_NAME.fullmatch(name):
                raise ValueError("hub-host-tools.json: owners.%s has invalid tool name %r" % (extension_id, name))
            want = prefix(extension_id)
            if not name.startswith(want) or name == want:
                raise ValueError("hub-host-tools.json: owners.%s tool %r must start with %s and have more characters"
                                 % (extension_id, name, want))
        out[extension_id] = names
    return out


def reserved(tools):
    """{family: the first reserved name in it}, as the hub names the clash (the smallest name of the family)."""
    out = {}
    for name in sorted(tools):
        out.setdefault(family(name), name)
    return out


def check_manifest(extension_id, m, tools, host_owners=None):
    """What a hub refuses in this manifest's mcp_tools because of its own tools or the id-derived prefix, as
    "extensions/<id>: …" lines; empty when a hub takes every tool.

    host_owners maps an extension id to the tool names the hub itself offers for it (load_host_tools): those names may
    share a reserved family, because the hub deduplicates the manifest declarations against its own HostTools offer.
    A name the hub does not offer stays refused.
    """
    _require_nonempty_string(extension_id, "extension id")
    contributes = m.get("contributes") if isinstance(m, dict) else None
    items = contributes.get("mcp_tools") if isinstance(contributes, dict) else None
    if not isinstance(items, list):
        return []
    families, want = reserved(tools), prefix(extension_id)
    owned = set((host_owners or {}).get(extension_id, ()))
    # The blanket "the id must change" line assumes every name clashes. It is false for an extension whose hub-owned
    # offer names the very family the prefix rule collides with; individual unowned names are still reported below.
    owns_prefix_family = want in families and any(family(name) == want for name in owned)
    where = "extensions/%s: mcp_tools" % extension_id
    bad = []
    if want in families and not owns_prefix_family:
        bad.append("%s: the id %r gives the tool prefix %s, a family the hub reserves (%s): no tool name can pass both "
                   "rules, so the extension id must change" % (where, extension_id, want, families[want]))
    for item in items:
        name = item.get("id") if isinstance(item, dict) else None
        if not isinstance(name, str):
            continue  # the schema check names a missing or mistyped id
        if not name.startswith(want) or name == want:
            bad.append("%s: %r must start with the extension prefix %s and have at least one more character"
                       % (where, name, want))
            if not name:
                # An empty id has no family to classify; record the prefix problem and keep checking the other
                # items so one malformed entry does not abort the whole-repo manifest pass (the schema check also
                # names the empty id).
                continue
        clash = families.get(family(name))
        if clash and name not in owned:
            bad.append("%s: %r starts like the hub's own tools (%s): the hub refuses the %s family at install"
                       % (where, name, clash, family(name)))
    return bad


def scan(persona):
    """The hub's tool names in a checkout of nwverse/persona: every internal/prompts/mcp/**/<name>.md, as loadMCP walks
    them. A name defined twice is refused, as the hub refuses it."""
    if not isinstance(persona, str) or not persona:
        raise ValueError("persona must be a non-empty path to a nwverse/persona checkout")
    top = os.path.join(persona, PROMPTS_MCP)
    if os.path.islink(top):
        raise ValueError("%s: the mcp directory itself is a symlink" % os.path.relpath(top, persona))
    if not os.path.isdir(top):
        raise ValueError("%s is not a checkout of nwverse/persona (no %s)" % (persona, PROMPTS_MCP))
    names = {}
    for dirpath, dirnames, files in os.walk(top):
        if os.path.islink(dirpath):
            raise ValueError("%s: a tool directory is a symlink" % os.path.relpath(dirpath, persona))
        for dirname in dirnames:
            full_dir = os.path.join(dirpath, dirname)
            if os.path.islink(full_dir):
                raise ValueError("%s: a tool directory is a symlink" % os.path.relpath(full_dir, persona))
        for f in files:
            if not f.endswith(".md"):
                continue
            full_path = os.path.join(dirpath, f)
            if os.path.islink(full_path):
                raise ValueError("%s: a tool file is a symlink" % os.path.relpath(full_path, persona))
            name, rel = f[:-3], os.path.relpath(full_path, persona)
            if name in names:
                raise ValueError("%s: tool %s defined twice (also %s)" % (rel, name, names[name]))
            names[name] = rel
    if not names:
        raise ValueError("no tool files under %s" % top)
    for name in names:
        if not TOOL_NAME.fullmatch(name):
            raise ValueError("%s: %r is not a tool name" % (names[name], name))
    return sorted(names)


def dumps(revision, tools):
    return json.dumps({"source": SOURCE, "revision": revision, "tools": tools}, indent=2) + "\n"


def update(persona):
    tools = scan(persona)
    try:
        r = subprocess.run(["git", "-C", persona, "rev-parse", "HEAD"],
                           capture_output=True, text=True, timeout=30)
    except (OSError, subprocess.TimeoutExpired) as error:
        raise ValueError("git could not read the checkout's commit: %s" % error) from None
    if r.returncode != 0:
        raise ValueError("git could not read the checkout's commit: %s"
                         % (r.stderr.strip() or "git gave no error"))
    revision = r.stdout.strip()
    if not re.fullmatch(r"[0-9a-f]{40}", revision):
        raise ValueError("git returned an invalid commit %r for %s" % (revision, persona))
    try:
        before = load()
    except (OSError, ValueError):
        before = []
    directory = os.path.dirname(PATH)
    try:
        mode = os.stat(PATH).st_mode & 0o777
    except OSError:
        mode = 0o644
    tmp_path = None
    try:
        with tempfile.NamedTemporaryFile("w", encoding="utf-8", dir=directory,
                                         prefix=".hub-tools.", suffix=".tmp", delete=False) as tmp:
            tmp_path = tmp.name
            if hasattr(os, "fchmod"):
                os.fchmod(tmp.fileno(), mode)
            tmp.write(dumps(revision, tools))
            tmp.flush()
            os.fsync(tmp.fileno())
        if not hasattr(os, "fchmod") and hasattr(os, "chmod"):
            # Windows has no fchmod; apply the mode by path after the file is closed and before the replace.
            try:
                os.chmod(tmp_path, mode)
            except OSError:
                pass
        os.replace(tmp_path, PATH)
        tmp_path = None
    except BaseException:
        if tmp_path is not None:
            try:
                os.unlink(tmp_path)
            except OSError:
                pass
        raise
    added, gone = sorted(set(tools) - set(before)), sorted(set(before) - set(tools))
    print("hub-tools.json: %d tools at %s (+%d, -%d)" % (len(tools), revision, len(added), len(gone)))


def check_all():
    """Every extensions/<id>/persona-extension.json, for scripts/hub_tools.py check (manifest.py check runs
    check_manifest itself, next to its other per-extension checks)."""
    import manifest as manifests

    tools, host_owners = load(), load_host_tools()
    bad = []
    for extension_id in manifests.ids():
        bad += check_manifest(extension_id, manifests.load(extension_id), tools, host_owners)
    for b in bad:
        print(b, file=sys.stderr)
    return not bad


def main(argv):
    try:
        if argv == ["check"]:
            return 0 if check_all() else 1
        if argv == ["families"]:
            for fam, name in sorted(reserved(load()).items()):
                print("%s\t%s" % (fam, name))
            return 0
        if len(argv) == 2 and argv[0] == "update":
            update(argv[1])
            return 0
    except (OSError, ValueError) as e:
        print("hub-tools: %s" % e, file=sys.stderr)
        return 1
    print(__doc__.strip(), file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
    sys.exit(main(sys.argv[1:]))
