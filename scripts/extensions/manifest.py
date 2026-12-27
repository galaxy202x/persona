#!/usr/bin/env python3
"""Read an extension's manifest: extensions/<id>/persona-extension.json, the one file an extension has.

  scripts/manifest.py path <id>       the manifest's path
  scripts/manifest.py version <id>    its version
  scripts/manifest.py packaged <id>   the runtime manifest: without source-only "tags" and "replaces"
  scripts/manifest.py ids             every extension in extensions/
  scripts/manifest.py check           every manifest is sound (what CI runs): id, version, tags, no retired files,
                                      its files and pack members are here, no reserved module feature names, no
                                      reserved first-party id taken over, no mcp_tools name a hub refuses (its
                                      id-derived prefix, the hub's own tool families: scripts/hub_tools.py),
                                      .github/CODEOWNERS owns every reserved path, and its planned market release
                                      fits the Hub schema
  scripts/manifest.py changed <ref>   the extensions whose version is not what it was at <ref> (new ones too)
  scripts/manifest.py last-released   the commit CI last released for (its newest "market: index after" commit)
  scripts/manifest.py base <ref>…     the first ref HEAD descends from: where a push's release diffs from
  scripts/manifest.py selected <id or ref>…   what scripts/ci.sh release releases: each id (also as extensions/<id>),
                                      and what changed since each git ref; anything else fails
"""
import fnmatch, json, os, posixpath, re, subprocess, sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import catalog
import icons

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
NEW, OLD = "persona-extension.json", "persona-plugin.json"
# What a hub takes as a market entry's tags (nwverse/persona server/internal/extension/market.go).
TAGS_MOST, TAG_LONGEST = 16, 24
# The directories scripts/package.sh copies into a package besides the manifest and the program.
PACKAGED_DIRS = ("skills", "assistant", "looks", "assets")
# macOS/editor junk by basename: AppleDouble ._* and .DS_Store (a stray ._* at the package root is a second
# top-level entry, so the hub finds no manifest) and Python's __pycache__/. scripts/package.sh excludes the same
# names from the tar; failing here names the file to remove before a package is ever built.
JUNK_NAMES = (".DS_Store", "__pycache__")
JUNK_PREFIXES = ("._",)
# Feature names only the hub announces (nwverse/persona#16254): the "modules" marker and each module's flag
# "module.<id>". A hub drops them from an extension's api.features; a manifest declaring one is refused here.
RESERVED_FEATURE, RESERVED_FEATURE_PREFIX = "modules", "module."
# First-party extension ids (nwverse/persona#16265; imessage reserved by nwverse/persona#16271 before its
# package is merged; github and mail reserved by nwverse/persona#38964 before their sensitive hand-offs): the hub's
# own built-ins whose official package keeps their id, which the hub trusts beyond the catalog signature (a built-in's
# same-id handoff; office's host-granted skills).
# Anything merged to main is signed with the official key, so code owners review them: CODEOWNERS must own each one's
# extensions/<id>/, and scripts/ and .github/ that hold this list and that file. No extension may take one over
# through "replaces". Adding an id here is a change to scripts/, which its code owners review.
RESERVED_IDS = ("imessage", "office", "voice", "volc", "github", "mail", "recording")
CODEOWNED = (".github/", "scripts/extensions/") + tuple("extensions/%s/" % i for i in RESERVED_IDS)
CODEOWNERS = os.path.join(ROOT, ".github", "CODEOWNERS")
CODEOWNERS_NAME = ".github/CODEOWNERS"


def ids():
    d = os.path.join(ROOT, "extensions")
    return sorted(e for e in os.listdir(d) if os.path.isdir(os.path.join(d, e))) if os.path.isdir(d) else []


def path(id):
    if not catalog.valid_extension_id(id):
        sys.exit("invalid extension id: %r" % id)
    root = os.path.join(ROOT, "extensions")
    src = os.path.join(root, id)
    p = os.path.join(src, NEW)
    if any(os.path.islink(part) for part in (root, src, p)):
        sys.exit("extension source and manifest must not be symlinks: %s" % id)
    if not os.path.isfile(p):
        sys.exit("extensions/%s has no %s" % (id, NEW))
    return p


def _no_duplicate_keys(pairs):
    # A repeated key is an error, not last-one-wins: a bad merge once shipped two "version" lines that parsers
    # (Python's json, Go's encoding/json, the hub) all accepted silently.
    seen = set()
    for k, _ in pairs:
        if k in seen:
            raise ValueError("manifest has a duplicate key %r" % k)
        seen.add(k)
    return dict(pairs)


def load(id):
    with open(path(id)) as f:
        return json.load(f, object_pairs_hook=_no_duplicate_keys)


def tags(id):
    return load(id).get("tags", [])


def replaces(id):
    return load(id).get("replaces", "")


def icon(id):
    return load(id).get("icon", "")


def packaged(id, version_override=None):
    """The runtime manifest: source-only tags/replaces/icon belong in the signed entry instead.

    version_override is the deterministic publication version (automatic patch); it changes only the
    in-memory manifest handed to package.sh, never the tracked source file.
    """
    manifest = catalog.source_entry(load(id))["manifest"]
    if version_override is not None:
        if not catalog.valid_version(version_override):
            raise ValueError("invalid package version override: %r" % version_override)
        manifest = dict(manifest, version=version_override)
    return manifest


def dumps(m):
    return json.dumps(m, ensure_ascii=False, indent=2) + "\n"


def git(*args):
    """Run git in ROOT, capturing text output. Callers interpret the status; every caller must distinguish a name
    git does not know from git itself failing (issue #100). A bounded timeout keeps a hung git from wedging CI."""
    try:
        return subprocess.run(["git", "-C", ROOT, *args], capture_output=True, text=True, timeout=60)
    except subprocess.TimeoutExpired:
        sys.exit("git timed out after 60 seconds: %s" % " ".join(args))
    except OSError as e:
        sys.exit("could not run git: %s" % e)


def version_at(ref, id):
    """The version at a git ref, or None when the extension wasn't there (also under its pre-monorepo path).
    git failing for any reason besides that absence is fatal: taken for absence it would mark every extension
    new and release it all (issue #100)."""
    for p in ("extensions/%s/%s" % (id, NEW), "extensions/%s/%s" % (id, OLD), "%s/%s" % (id, OLD)):
        r = git("show", "%s:%s" % (ref, p))
        if r.returncode == 0:
            return json.loads(r.stdout).get("version")
        # show fails both for a path that is not at the ref and when git is broken (an unreadable object). ls-tree
        # tells them apart: an absent path lists nothing, a present one lists a line, a broken git fails itself.
        t = git("ls-tree", ref, "--", p)
        if t.returncode != 0:
            sys.exit("git could not read %s at %s: %s" % (p, ref, (t.stderr or r.stderr).strip() or "git gave no error"))
        if t.stdout.strip():
            sys.exit("git show %s:%s failed though that path is in the tree: %s"
                     % (ref, p, r.stderr.strip() or "git gave no error"))
    return None


def is_commit(ref):
    r = git("rev-parse", "--verify", "--quiet", "--end-of-options", ref + "^{commit}")
    if r.returncode == 0:
        return True
    # --quiet silences only "no such revision"; an operational failure (a broken git, an unreadable repository)
    # still explains itself on stderr. Surface it rather than passing a broken git off as an unknown ref (#100).
    why = r.stderr.strip()
    if why:
        sys.exit("git could not resolve %r as a commit: %s" % (ref, why))
    return False


def changed(ref):
    """The extensions whose version is not what it was at ref. A ref git doesn't have fails: version_at could not tell
    it from one where no extension was there yet, and every extension would count as new."""
    if not is_commit(ref):
        sys.exit("%r is not a git commit here" % ref)
    return [id for id in ids() if version_at(ref, id) != load(id)["version"]]


INDEXED = re.compile(r"^market: index after ([0-9a-f]{7,40})$")


def last_released():
    """The commit CI last released for: the one its newest "market: index after <sha>" commit names (the index commit
    the release job pushes, .github/workflows/ci.yml), "" when HEAD has none."""
    r = git("log", "--format=%s", "-n", "500", "HEAD")
    if r.returncode != 0:
        sys.exit("git could not read the history: %s" % (r.stderr.strip() or "git gave no error"))
    for subject in r.stdout.splitlines():
        m = INDEXED.match(subject.strip())
        if m and is_commit(m.group(1)):
            return git("rev-parse", "--verify", "--quiet", m.group(1) + "^{commit}").stdout.strip()
    return ""


def base(*refs):
    """The first of refs that names a commit HEAD descends from, or "" when none does: where a push to main's release
    diffs from. CI gives last_released(), then the push's "before": GitHub keeps one waiting run per concurrency group
    and drops the one before it, so a push whose release was dropped while it waited is released by the next one."""
    for ref in refs:
        if not ref or set(ref) == {"0"}:
            continue
        if git("merge-base", "--is-ancestor", ref, "HEAD").returncode == 0:
            return ref
    return ""


def selected(args):
    """The extensions to release for scripts/ci.sh release's arguments: an id as scripts/release.sh takes it, or a git
    ref to release what changed since. A misspelled id must fail, not pass for a ref and select every extension."""
    out = []
    for a in args:
        id = a.rstrip("/")
        id = id[len("extensions/"):] if id.startswith("extensions/") else id
        if id in ids():
            out.append(id)
        elif is_commit(a):
            out += changed(a)
        else:
            sys.exit("%r is not an extension in extensions/ nor a git commit" % a)
    return out


def check_version_bumps(base_ref):
    """Reject extension manifest versions lower than the PR base (issue #41041 downgrade guard).

    Only manifests changed between base_ref and HEAD are considered; a new extension may start at any
    valid version and a deleted extension is left to the publication removal inventory.
    """
    if not is_commit(base_ref):
        sys.exit("%r is not a git commit here" % base_ref)
    result = git("diff", "--name-only", "--diff-filter=ACMR", base_ref, "HEAD",
                 "--", "extensions/*/%s" % NEW, "extensions/*/%s" % OLD)
    if result.returncode != 0:
        sys.exit("git could not diff %s against HEAD: %s"
                 % (base_ref, (result.stderr or "git gave no error").strip()))
    errors = []
    for path in result.stdout.splitlines():
        parts = path.split("/")
        if len(parts) != 3 or parts[0] != "extensions" or parts[2] not in (NEW, OLD):
            continue
        extension_id = parts[1]
        if not os.path.isfile(os.path.join(ROOT, "extensions", extension_id, NEW)):
            continue
        try:
            new_version = load(extension_id).get("version")
        except (ValueError, OSError) as error:
            errors.append("%s: %s" % (path, error))
            continue
        old_version = version_at(base_ref, extension_id)
        if old_version is None:
            continue
        if not catalog.valid_version(new_version) or not catalog.valid_version(old_version):
            errors.append("%s: version %r is not valid semantic version (base %r)"
                         % (path, new_version, old_version))
            continue
        if catalog.version_key(new_version) < catalog.version_key(old_version):
            errors.append("%s: version downgrade %s -> %s is forbidden; keep or raise the version"
                         % (path, old_version, new_version))
    return errors


def referenced(m):
    """The package paths a manifest references, as (what, path, kind): kind "skill" is a directory with SKILL.md,
    "file" a file. The hub refuses a package without them at install (nwverse/persona server/internal/extension).
    A skill or instructions with "source": "data" lives in the extension's data directory, which the extension
    writes at run time, so the package does not carry it.

    Malformed nodes (a non-dict contributes object or a non-list/non-dict child) are skipped rather than raising
    AttributeError here: the schema checks name the shape, while this function only ever reads paths."""
    if not isinstance(m, dict):
        return []
    c = m.get("contributes")
    c = c if isinstance(c, dict) else {}
    out = []
    if "icon" in m:
        out.append(("icon", m["icon"], "icon"))
    skills = c.get("skills")
    if isinstance(skills, list):
        for s in skills:
            if isinstance(s, dict) and s.get("source") != "data":
                out.append(("skills %s: dir" % s.get("id"), s.get("dir"), "skill"))
    prompts = c.get("prompts")
    if isinstance(prompts, list):
        for p in prompts:
            if isinstance(p, dict) and p.get("kind") == "instructions" and p.get("source") != "data":
                out.append(("prompts %s: file" % p.get("id"), p.get("file"), "file"))
    assistants = c.get("assistant")
    if isinstance(assistants, list):
        for a in assistants:
            if not isinstance(a, dict):
                continue
            assistant_skills = a.get("skills")
            if isinstance(assistant_skills, list):
                for sk in assistant_skills:
                    out.append(("assistant %s: skills" % a.get("id"), sk, "skill"))
            for key in ("instructions", "gate"):
                if a.get(key):
                    out.append(("assistant %s: %s" % (a.get("id"), key), a.get(key), "file"))
    looks = c.get("looks")
    if isinstance(looks, list):
        for look in looks:
            if not isinstance(look, dict):
                continue
            avatar = look.get("avatar")
            if isinstance(avatar, dict):
                sizes = avatar.get("sizes")
                if isinstance(sizes, dict):
                    for size, p in sorted(sizes.items()):
                        out.append(("looks %s: avatar %s" % (look.get("id"), size), p, "file"))
            dot = look.get("dot")
            if isinstance(dot, dict):
                states = dot.get("states")
                if isinstance(states, dict):
                    for state, s in sorted(states.items()):
                        if isinstance(s, dict):
                            out.append(("looks %s: dot %s" % (look.get("id"), state), s.get("file"), "file"))
    return out


def inside(p):
    """A clean relative path inside the package, as the hub takes one (its checkPackagePath). Control bytes
    (including NUL) are rejected up front: handing a NUL path to os.path.isfile raises an uncaught ValueError."""
    return isinstance(p, str) and p not in ("", ".", "..") and not p.startswith(("/", "../")) and "\\" not in p \
        and posixpath.normpath(p) == p and not any(ord(ch) < 0x20 or ord(ch) == 0x7f for ch in p)


def _packaged_file_problem(root, rel):
    """Validate root/<rel> as a packaged file without following symlinks, matching icons.contained_file.

    Every segment, including the final file, must not be a symlink (even one resolving back inside the
    extension), so a symlinked parent directory cannot smuggle a reference out of the package. The target
    must then be a regular file whose resolved path stays under root. Returns None when safe, otherwise one
    of "missing", "symlink" or "escape"; callers own the user-facing wording. Never raises on a broken link
    or a path that does not exist."""
    if os.path.islink(root):
        return "symlink"
    current = root
    for part in rel.split("/"):
        current = os.path.join(current, part)
        if os.path.islink(current):
            return "symlink"
    if not os.path.isfile(current):
        return "missing"
    try:
        root_real = os.path.realpath(root)
        target_real = os.path.realpath(current)
    except OSError:
        return "escape"
    try:
        inside_real = os.path.commonpath([root_real, target_real]) == root_real
    except ValueError:
        inside_real = False
    return None if inside_real else "escape"


def check_files(id, m):
    """Each path the manifest references is inside the extension, under a directory scripts/package.sh copies, and
    there: a path anywhere else would be left out of the package without a word."""
    bad = []
    root = os.path.join(ROOT, "extensions", id)
    for what, p, kind in referenced(m):
        where = "extensions/%s: %s %r" % (id, what, p)
        if not inside(p):
            bad.append("%s is not a path inside the package" % where)
        elif p.split("/", 1)[0] not in PACKAGED_DIRS:
            bad.append("%s is not under %s/: scripts/package.sh would leave it out" % (where, "/ or ".join(PACKAGED_DIRS)))
        elif kind == "icon":
            try:
                icons.validate_icon(root, p)
            except (ValueError, OSError) as e:
                bad.append("%s: %s" % (where, e))
        elif kind == "skill":
            problem = _packaged_file_problem(root, posixpath.join(p, "SKILL.md"))
            if problem == "missing":
                bad.append("%s has no SKILL.md" % where)
            elif problem == "symlink":
                bad.append("%s reaches SKILL.md through a symlink path component; the skill directory and SKILL.md "
                           "must be real files inside the extension" % where)
            elif problem == "escape":
                bad.append("%s resolves outside the extension directory" % where)
        elif kind == "file":
            problem = _packaged_file_problem(root, p)
            if problem == "missing":
                bad.append("%s is not a file in the extension" % where)
            elif problem == "symlink":
                bad.append("%s is a symlink; referenced files must be real files inside the extension" % where)
            elif problem == "escape":
                bad.append("%s resolves outside the extension directory" % where)
    return bad


def reserved_feature(f):
    return isinstance(f, str) and (f == RESERVED_FEATURE or f.startswith(RESERVED_FEATURE_PREFIX))


def check_features(id, m):
    """No feature flag a manifest declares is a reserved module name: not in contributes.api[].features, nor in a
    "features" list of any other contribution, nor in a top-level "features" or "api". Only the hub says which
    modules are present (from its own build or an approved installed provider); an extension cannot claim one."""
    bad = []

    def scan(where, value):
        if isinstance(value, list):
            for f in value:
                if reserved_feature(f):
                    bad.append("extensions/%s: %s declares the reserved feature %r; only the hub announces "
                               "%r and %s<id> flags" % (id, where, f, RESERVED_FEATURE, RESERVED_FEATURE_PREFIX))

    scan("features", m.get("features"))
    api = m.get("api")
    if isinstance(api, dict):
        scan("api.features", api.get("features"))
    contributes = m.get("contributes")
    if isinstance(contributes, dict):
        for point, items in sorted(contributes.items()):
            for item in items if isinstance(items, list) else [items]:
                if isinstance(item, dict):
                    scan("contributes.%s %s: features" % (point, item.get("id")), item.get("features"))
    return bad


def check_reserved(id, m):
    """No extension names a first-party id as its "replaces" predecessor: the hub would move that id's installations,
    settings and trust over to it. Whether one exists here yet makes no difference."""
    p = m.get("replaces")
    if p in RESERVED_IDS:
        return ["extensions/%s: replaces the reserved first-party id %r; only its own extensions/%s/ carries it"
                % (id, p, p)]
    return []


def codeowners():
    """CODEOWNERS as (rule, owners) in file order, and what is wrong with it. An anchored directory "/<dir>/" owns
    what is inside it; an anchored path without the trailing slash owns a file or directory of that path, so
    "/extensions/office" and "/extensions/office/**" also cover the reserved directory. Anchored patterns support a
    `*` wildcard within one segment and a `**` segment for any number of segments (`/extensions/*/`). An unanchored
    single name (for example REVIEW.md) is GitHub's any-depth pattern, owning a reserved directory only when the name
    is one of its path segments. Rules with no owners are kept as resets: a path's owners are the last matching rule in
    file order (GitHub's last match wins), so a later reset clears earlier ownership. A pattern this cannot evaluate
    (a `?` or `[` wildcard, an unanchored path with a slash) is refused, not guessed at."""
    try:
        with open(CODEOWNERS, encoding="utf-8") as f:
            lines = f.read().splitlines()
    except OSError as e:
        return [], ["%s: %s" % (CODEOWNERS_NAME, e.strerror or e)]
    rules, bad = [], []
    for n, line in enumerate(lines, 1):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        pattern, *owners = line.split()
        where = "%s:%d" % (CODEOWNERS_NAME, n)
        is_dir = pattern.endswith("/")
        if "/" not in pattern and re.fullmatch(r"[A-Za-z0-9._-]+", pattern) and pattern not in (".", ".."):
            if owners and any(not re.fullmatch(r"@[A-Za-z0-9-]+(?:/[A-Za-z0-9._-]+)?", o) for o in owners):
                bad.append("%s: %s needs one or more @user or @org/team owners" % (where, pattern))
            else:
                rules.append((pattern, owners))
            continue
        segments = pattern[1:-1].split("/") if is_dir else pattern[1:].split("/")
        if (not re.fullmatch(r"/(?:[A-Za-z0-9._*-]+/)*(?:[A-Za-z0-9._*-]+/?)", pattern)
                or any(s in ("", ".", "..") for s in segments)):
            bad.append("%s: %r is not an anchored path like /scripts/extensions/" % (where, pattern))
        elif owners and any(not re.fullmatch(r"@[A-Za-z0-9-]+(?:/[A-Za-z0-9._-]+)?", o) for o in owners):
            bad.append("%s: %s needs one or more @user or @org/team owners" % (where, pattern))
        else:
            # Anchored directories keep the old stripped key; anchored file/glob rules keep the leading slash so a
            # root rule like /REVIEW.md never becomes an any-depth bare name.
            rules.append((pattern[1:] if is_dir else pattern, owners))
    return rules, bad


def _segments_match(pattern, path):
    """Whether pattern segments match path segments: `**` spans zero or more whole segments, except a trailing `**`
    (strictly below its prefix) needs at least one path segment, and any other segment uses fnmatch matching inside one
    path segment (so `*` never crosses `/`)."""
    if not pattern:
        return not path
    if pattern[0] == "**":
        if len(pattern) == 1:
            return bool(path)
        return _segments_match(pattern[1:], path) or (bool(path) and _segments_match(pattern, path[1:]))
    return bool(path) and fnmatch.fnmatchcase(path[0], pattern[0]) and _segments_match(pattern[1:], path[1:])


def _rule_kind(rule):
    """(kind, body) of a parsed rule: "bare" name, "dir" directory-only anchored rule (matches strictly below body),
    or "path" anchored file/glob rule (matches the path itself and, unless it has a wildcard, a directory below it)."""
    if rule.startswith("/"):
        return "path", rule[1:]
    if "/" in rule:
        return "dir", rule.rstrip("/")
    return "bare", rule


def _anchored_matches(pattern, reserved, recursive_tail=True):
    """Whether an anchored rule pattern covers a reserved directory (given with its trailing slash). A rule matching a
    directory also owns everything below it, so the pattern may match R or an ancestor of it. `recursive_tail` is the
    path-only trailing `/**` rule (its prefix may match R or an ancestor); a directory-only rule passes False and must
    match R or an ancestor with plain segment matching (so /extensions/office/**/ stops at direct child files)."""
    body = pattern.rstrip("/") if pattern.endswith("/") else pattern
    target = reserved.rstrip("/").split("/")
    if recursive_tail and body == "**":
        return True
    if recursive_tail and body.endswith("/**"):
        prefix = body[:-3]
        if not prefix:
            return True
        pseg = prefix.split("/")
        return any(_segments_match(pseg, target[:i]) for i in range(1, len(target) + 1))
    segments = body.split("/")
    return any(_segments_match(segments, target[:i]) for i in range(1, len(target) + 1))


def _owns_reserved(reserved, rule):
    """Whether a rule may cover the whole reserved subtree R like "extensions/office/" (conservative): it matches R or
    an ancestor of R (anchored directory/file/glob rules) or one of R's path segments (an unanchored bare name). Rules
    that only match paths inside R (for example /extensions/office/*, /extensions/office/go.mod or the bare name go.mod)
    do not. Ownerless resets use this conservative view, so /* and /extensions/* keep reporting a reset. A directory-only
    rule (dir kind) never gets the path-only trailing `/**` shortcut."""
    kind, body = _rule_kind(rule)
    if kind == "bare":
        return body in reserved.rstrip("/").split("/")
    return _anchored_matches(body, reserved, recursive_tail=kind != "dir")


def _recursively_owns_reserved(reserved, rule):
    """Whether an owning rule truly establishes or restores ownership of the whole reserved subtree R recursively: a
    bare name matching R, a trailing-slash directory rule (wildcards allowed, e.g. /extensions/*/ or /extensions/**/,
    matched with the same strict ancestor segment logic as files), a trailing `/**` path rule (/** or /extensions/**),
    or a literal anchored ancestor/directory path without wildcards (e.g. /extensions or /extensions/office). A
    single-level wildcard path (/*, /extensions/*, /extensions/off*, /extensions/office/*) is not a whole-tree owner
    and never clears internal gaps; nor is a trailing-/** directory rule like /extensions/office/**/ for direct child
    files of extensions/office."""
    kind, body = _rule_kind(rule)
    if kind == "bare":
        return body in reserved.rstrip("/").split("/")
    if kind == "dir":
        return _anchored_matches(body, reserved, recursive_tail=False)
    if body == "**" or body.endswith("/**"):
        return _anchored_matches(body, reserved)
    if _has_wildcard(body.split("/")):
        return False
    return _anchored_matches(body, reserved)


def _can_match_prefix(pattern, prefix):
    """Whether pattern segments can match a path that starts with prefix segments (possibly extending past it)."""
    def go(pi, si):
        if pi == len(pattern):
            return si == len(prefix)
        head = pattern[pi]
        if head == "**":
            return go(pi + 1, si) or (si < len(prefix) and go(pi, si + 1))
        if si < len(prefix):
            return fnmatch.fnmatchcase(prefix[si], head) and go(pi + 1, si + 1)
        return True  # the prefix is consumed; the rest of the pattern can match path segments inside R
    return go(0, 0)


def _pattern_segments(rule):
    """The anchored pattern's segments without its leading and trailing slash, or None for an unanchored name."""
    kind, body = _rule_kind(rule)
    return None if kind == "bare" else body.split("/")


def _matches_inside_reserved(rule, reserved):
    """Whether a rule that does not cover all of R can match some path inside R, now or in the future. A bare name
    that hits one of R's own segments is handled as a whole-tree rule; otherwise it can name any file or directory
    inside R, so every reserved tree records its internal gap."""
    kind, body = _rule_kind(rule)
    if kind == "bare":
        return True
    return _can_match_prefix(body.split("/"), reserved.rstrip("/").split("/"))


def _literal_segments(segments):
    """The segments before the first wildcard segment."""
    out = []
    for segment in segments:
        if any(ch in segment for ch in "*?["):
            break
        out.append(segment)
    return out


def _has_wildcard(segments):
    return any(any(ch in s for ch in "*?[") for s in segments)


def _min_path_segments(segments, kind):
    """The smallest number of path segments a rule with these segments can match. A trailing `**` and a directory-only
    rule each require at least one segment below the matched directory."""
    count = 0
    for i, segment in enumerate(segments):
        if segment == "**":
            if i == len(segments) - 1:
                count += 1
        else:
            count += 1
    return count + (1 if kind == "dir" else 0)


def _owner_covers_gap(owner_rule, gap_rule, reserved):
    """Whether an owning rule strictly covers an earlier internal reset pattern on R: the same rule, a bare owner
    naming a literal path inside R, a literal parent directory/file path, or a trailing `/**` rule covering everything
    strictly below its prefix (never a same-named non-directory file). A directory-only owner never covers a same-path
    file gap, and one-level wildcards only cover their own exact pattern."""
    if owner_rule == gap_rule:
        return True
    owner_kind, owner_body = _rule_kind(owner_rule)
    gap_kind, gap_body = _rule_kind(gap_rule)
    owner_segments = None if owner_kind == "bare" else owner_body.split("/")
    gap_segments = None if gap_kind == "bare" else gap_body.split("/")
    if owner_segments is None:
        if gap_segments is None or _has_wildcard(gap_segments):
            return False
        return owner_body in gap_segments
    if gap_segments is None:
        return False
    literal_gap = _literal_segments(gap_segments)
    if owner_kind == "path" and (owner_body == "**" or owner_body.endswith("/**")):
        prefix = [] if owner_body == "**" else owner_body[:-3].split("/")
        if _has_wildcard(prefix):
            return False
        if len(prefix) > len(literal_gap) or prefix != literal_gap[:len(prefix)]:
            return False
        return _min_path_segments(gap_segments, gap_kind) > len(prefix)
    if _has_wildcard(owner_segments):
        return False
    if len(owner_segments) > len(literal_gap) or owner_segments != literal_gap[:len(owner_segments)]:
        return False
    if gap_kind == "path" and not _has_wildcard(gap_segments) and len(owner_segments) == len(gap_segments):
        return owner_kind == "path"  # a directory-only rule never covers a same-path file gap
    return _min_path_segments(gap_segments, gap_kind) > len(owner_segments)


def _reserved_ownership(rules, reserved):
    """(whole-tree owners, internal gap patterns) of R after applying rules in file order.

    An ownerless rule that may cover the whole subtree resets it; an ownerless rule that only reaches inside R records
    an internal gap. Only a recursively whole-tree owner (or an owner strictly covering a gap pattern) restores it;
    a single-level wildcard owner never clears gaps or establishes whole-tree ownership."""
    whole, gaps = None, set()
    for rule, owners in rules:
        if owners:
            if _recursively_owns_reserved(reserved, rule):
                whole = owners
                gaps.clear()
            elif _matches_inside_reserved(rule, reserved):
                gaps = {gap for gap in gaps if not _owner_covers_gap(rule, gap, reserved)}
        elif _owns_reserved(reserved, rule):
            whole = None
            gaps.clear()
        elif _matches_inside_reserved(rule, reserved):
            gaps.add(rule)
    return whole, sorted(gaps)


def _rule_matches_file(rule, path):
    """Whether a parsed rule matches a repository file path under GitHub CODEOWNERS semantics."""
    segments = path.split("/")
    kind, body = _rule_kind(rule)
    if kind == "bare":
        return body in segments
    pseg = body.split("/")
    if kind == "dir":
        # Directory-only: strictly an ancestor directory, never a file at the same path.
        return any(_segments_match(pseg, segments[:i]) for i in range(1, len(segments)))
    if any(ch in body for ch in "*?["):
        # `*` stays inside one segment and a trailing `**` requires a path below its prefix: /extensions/office/*
        # matches direct child files only and does not cover nested files, while /extensions/office/** covers all
        # files below and does not match a same-named file /extensions/office/go.mod/** for go.mod.
        return _segments_match(pseg, segments)
    return _segments_match(pseg, segments) or (
        len(pseg) < len(segments) and _segments_match(pseg, segments[:len(pseg)]))


def _reserved_files(reserved):
    """Every existing file under R in the repository root (skipping .git and __pycache__), as repo-relative paths.
    A symlink to a directory is recorded as one leaf path and is never followed."""
    base = os.path.join(ROOT, reserved.rstrip("/"))
    if not os.path.isdir(base):
        return []
    files = []
    for dirpath, dirnames, filenames in os.walk(base):
        kept = []
        for name in sorted(dirnames):
            if name in (".git", "__pycache__"):
                continue
            full = os.path.join(dirpath, name)
            if os.path.islink(full):
                files.append(os.path.relpath(full, ROOT).replace(os.sep, "/"))
            else:
                kept.append(name)
        dirnames[:] = kept
        for name in sorted(filenames):
            if name in (".git", "__pycache__"):
                continue
            files.append(os.path.relpath(os.path.join(dirpath, name), ROOT).replace(os.sep, "/"))
    return files


def _unowned_reserved_files(rules, reserved):
    """Existing files under R whose final owner by last-match-wins is empty."""
    lost = []
    for path in _reserved_files(reserved):
        owners = None
        for rule, rule_owners in rules:
            if _rule_matches_file(rule, path):
                owners = rule_owners
        if not owners:
            lost.append(path)
    return lost


def check_codeowners():
    """CODEOWNERS owns every reserved path: each first-party extension's directory, scripts/ and .github/. The last
    matching rule wins: a later ownerless rule matching R or a path inside it clears ownership, including for future
    files when the reset only reaches inside R. Existing files under a reserved directory are also checked one by one
    so a reset on present files cannot hide behind the symbolic whole-tree invariant."""
    rules, bad = codeowners()
    for d in CODEOWNED:
        owners, gaps = _reserved_ownership(rules, d)
        lost = _unowned_reserved_files(rules, d)
        if not owners:
            message = "%s: no rule owns /%s; reserved first-party paths need code-owner review" % (CODEOWNERS_NAME, d)
            if lost:
                message += " (un-owned file(s): %s)" % ", ".join(lost)
            bad.append(message)
        elif gaps or lost:
            details = []
            if gaps:
                details.append("un-owned internal reset pattern(s): %s" % ", ".join(gaps))
            if lost:
                details.append("un-owned file(s): %s" % ", ".join(lost))
            bad.append("%s: reserved path /%s lost ownership inside (%s); reserved first-party paths need code-owner review"
                       % (CODEOWNERS_NAME, d, "; ".join(details)))
    return bad


def check_pack(id, m):
    """A pack's members from its own market (no "market" of their own) are extensions of this repository."""
    bad, here = [], ids()
    for e in m.get("extension_pack") or []:
        member = e.get("id") if isinstance(e, dict) else None
        if isinstance(e, dict) and e.get("market"):
            continue
        if member == id:
            bad.append("extensions/%s: extension_pack lists the pack itself" % id)
        elif member not in here:
            bad.append("extensions/%s: extension_pack member %r is not an extension in extensions/" % (id, member))
    return bad


def is_junk(name):
    return name in JUNK_NAMES or any(name.startswith(p) for p in JUNK_PREFIXES)


def check_junk(id):
    """No macOS/editor junk under the trees scripts/package.sh copies verbatim: the tar excludes these basenames,
    so shipping them silently drops files at install time; a top-level ._* also hides the manifest from the hub."""
    bad = []
    root = os.path.join(ROOT, "extensions", id)

    def raise_error(e):
        raise e  # an unreadable tree must fail the check, not scan as clean

    for d in (*PACKAGED_DIRS, "l10n"):
        top = os.path.join(root, d)
        if not os.path.isdir(top):
            continue  # most extensions have neither directory; os.walk's NotFound is not junk to report
        for dirpath, dirnames, filenames in os.walk(top, onerror=raise_error):
            kept = []
            for name in dirnames:
                if is_junk(name):
                    rel = os.path.relpath(os.path.join(dirpath, name), root)
                    bad.append("extensions/%s: %s is packaging junk (._* AppleDouble, .DS_Store, __pycache__); "
                               "remove it" % (id, rel))
                else:
                    kept.append(name)  # no point descending into a directory that is itself junk
            dirnames[:] = kept
            for name in filenames:
                if is_junk(name):
                    rel = os.path.relpath(os.path.join(dirpath, name), root)
                    bad.append("extensions/%s: %s is packaging junk (._* AppleDouble, .DS_Store, __pycache__); "
                               "remove it" % (id, rel))
    return bad


def check():
    previous = {}
    if catalog.CATALOG.exists():
        try:
            _, market = catalog.verified()
        except (ValueError, OSError, TypeError, KeyError, subprocess.SubprocessError) as error:
            print(f"could not verify the signed catalog for manifest compatibility: {error}", file=sys.stderr)
            return False
        previous = {entry["manifest"]["id"]: entry for entry in market["extensions"]}
    import hub_tools  # here, not at the top: scripts/package.sh's copies of this file (and their tests) never check
    try:
        tools = hub_tools.load()
        host_owners = hub_tools.load_host_tools()
    except (ValueError, OSError) as error:
        print(f"could not read the hub's tool ownership data (scripts/hub-tools.json, hub-host-tools.json): {error}",
              file=sys.stderr)
        return False
    bad, inventory, sources = [], [], []
    for id in ids():
        try:
            m = load(id)
        except ValueError as e:
            bad.append("extensions/%s: %s" % (id, e))
            continue
        sources.append(m)
        if m.get("id") != id:
            bad.append("extensions/%s: the manifest's id is %r, not the directory's name" % (id, m.get("id")))
        try:
            entry = catalog.source_entry(m)
            inventory.append(entry)
            catalog.check_repository_hosts_floor(m)  # needs no published catalog, so it holds in every PR
            if catalog.CATALOG.exists():
                prior_entry = previous.get(id)
                try:
                    # Validate the deterministic target the publisher will use: an automatic patch
                    # keeps the tracked version, so the source version alone can be older than the
                    # published one. When unchanged, validate the effective published version so an
                    # automatic-patched compatibility release does not fail against its own baseline.
                    resolved = catalog.resolve_release(entry, prior_entry, None)
                    if resolved is not None:
                        target = resolved[1]
                    elif prior_entry is not None:
                        target = dict(entry["manifest"],
                                      version=catalog.current_release(prior_entry)["manifest"]["version"])
                    else:
                        target = entry["manifest"]
                    catalog.check_source_release(target, prior_entry)
                except ValueError as e:
                    bad.append("extensions/%s: %s" % (id, e))
        except ValueError as e:
            bad.append("extensions/%s: %s" % (id, e))
        t = m.get("tags", [])
        if not isinstance(t, list) or len(t) > TAGS_MOST or any(not isinstance(x, str) or not 0 < len(x) <= TAG_LONGEST for x in t):
            bad.append("extensions/%s: tags must be at most %d strings of 1 to %d characters" % (id, TAGS_MOST, TAG_LONGEST))
        # Generated or folded into the manifest now: scripts/package.sh writes persona-plugin.json, tags are in it.
        for gone in (OLD, "market.json"):
            if os.path.exists(os.path.join(ROOT, "extensions", id, gone)):
                bad.append("extensions/%s: no %s (one manifest: %s; see docs/reference.md)" % (id, gone, NEW))
        bad += check_files(id, m) + check_pack(id, m) + check_junk(id) + check_features(id, m) + check_reserved(id, m)
        # A hub refuses these at install (HTTP 400), after the package is built and published (nwverse/persona
        # server/internal/extension/mcp_tools.go): catch them before merge.
        bad += hub_tools.check_manifest(id, m, tools, host_owners)
    bad += check_codeowners()
    try:
        icons.validate_registry(ROOT, sources)
    except (ValueError, OSError, KeyError, TypeError) as e:
        bad.append("icon-sources.json: %s" % e)
    try:
        catalog.validate_entry_identities(inventory)
    except ValueError as e:
        bad.append(str(e))
    for b in bad:
        print(b, file=sys.stderr)
    return not bad


if __name__ == "__main__":
    cmd = sys.argv[1] if len(sys.argv) > 1 else ""
    if cmd == "path":
        print(path(sys.argv[2]))
    elif cmd == "version":
        source = load(sys.argv[2])
        if source.get("id") != sys.argv[2] or not catalog.valid_version(source.get("version")):
            sys.exit("extension id mismatch or invalid version: %s" % sys.argv[2])
        print(source["version"])
    elif cmd == "packaged":
        override = sys.argv[3] if len(sys.argv) > 3 else os.environ.get("PERSONA_PACKAGE_VERSION")
        sys.stdout.write(dumps(packaged(sys.argv[2], override or None)))
    elif cmd == "validate-version":
        if not catalog.valid_version(sys.argv[2]):
            sys.exit("invalid version %r: expected MAJOR.MINOR.PATCH" % sys.argv[2])
    elif cmd == "check-bump":
        errors = check_version_bumps(sys.argv[2] if len(sys.argv) > 2 else "")
        for error in errors:
            print(error, file=sys.stderr)
        if errors:
            sys.exit(1)
    elif cmd == "ids":
        print("\n".join(ids()))
    elif cmd == "changed":
        print("\n".join(changed(sys.argv[2])))
    elif cmd == "base":
        print(base(*sys.argv[2:]))
    elif cmd == "last-released":
        print(last_released())
    elif cmd == "selected":
        print("\n".join(selected(sys.argv[2:])))
    elif cmd == "check":
        sys.exit(0 if check() else 1)
    else:
        sys.exit(__doc__)
