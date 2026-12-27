#!/usr/bin/env python3
"""The repository's layout rules: no package-manager file at the root, every Go extension is its own module, and no
compiled program is committed.

  scripts/check-layout.py           check, print what is wrong and exit 1 if anything is
  scripts/check-layout.py modules   the Go modules scripts/ci.sh vets and tests, one directory per line
                                    (pluginkit, tools, then extensions/<id>; sdk/go has its own step)

Dependencies belong to the extension that needs them, in extensions/<id>/ (go.mod and go.sum, package.json…), so each
extension builds, tests and packages on its own. Shared Go code lives in its own module (pluginkit/, the copied SDK in
sdk/go/), which an extension pulls in with a replace directive; repository-level Go tests live in tools/.
"""
import os
import re
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

# Names a package manager or its lockfile uses, for any language. Exact names, plus the patterns below.
FORBIDDEN = {
    # Go
    "go.mod", "go.sum", "go.work", "go.work.sum", "vendor",
    # JavaScript / TypeScript
    "package.json", "package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "pnpm-workspace.yaml",
    "yarn.lock", ".yarnrc.yml", ".pnp.cjs", "bun.lock", "bun.lockb", "deno.json", "deno.jsonc", "deno.lock",
    "node_modules",
    # Rust
    "Cargo.toml", "Cargo.lock",
    # Python
    "pyproject.toml", "setup.py", "setup.cfg", "Pipfile", "Pipfile.lock", "poetry.lock", "uv.lock", "pdm.lock",
    # Others
    "Gemfile", "Gemfile.lock", "composer.json", "composer.lock", "pom.xml", "build.gradle", "build.gradle.kts",
    "settings.gradle", "settings.gradle.kts", "Package.swift", "Package.resolved", "mix.exs", "mix.lock",
}
FORBIDDEN_PATTERNS = [re.compile(r"requirements.*\.txt"), re.compile(r".*\.csproj"), re.compile(r".*\.gemspec")]

SKIP_DIRS = {".git", "dist", "build", "node_modules", "testdata"}

# The official SDK runs this standard-library oracle explicitly with `go run <file>`.
# It is authoring tooling, not an extension package; no other orphan Go file is allowed.
SDK_STANDALONE_GO = {"sdk/ts/scripts/int64-oracle.go"}

# The first bytes of a compiled program: ELF (linux), Mach-O 64- and 32-bit (little- and big-endian), and Mach-O
# universal fat 32- and 64-bit (native and byte-swapped). A `go build` inside an extension's directory leaves one
# there; the release builds every program from source (scripts/package.sh), so one in the repository is only weight in
# every clone. A Windows program (PE) starts with "MZ" and holds at 0x3c the offset (>= 0x40) of its "PE\0\0"
# signature; both are checked, so a text file that happens to begin with "MZ" is not taken for one.
PROGRAM_MAGIC = (
    b"\x7fELF",
    b"\xcf\xfa\xed\xfe",
    b"\xce\xfa\xed\xfe",
    b"\xfe\xed\xfa\xcf",
    b"\xfe\xed\xfa\xce",
    b"\xca\xfe\xba\xbe",
    b"\xca\xfe\xba\xbf",
    b"\xbe\xba\xfe\xca",
    b"\xbf\xba\xfe\xca",
)
PE_MAGIC, PE_OFFSET_AT, PE_MIN_OFFSET, PE_SIGNATURE = b"MZ", 0x3c, 0x40, b"PE\0\0"
GIT_LS_FILES_TIMEOUT = 30

_SIMPLE_ESCAPES = {
    "\\": "\\",
    '"': '"',
    "a": "\a",
    "b": "\b",
    "f": "\f",
    "n": "\n",
    "r": "\r",
    "t": "\t",
    "v": "\v",
}


def forbidden(name):
    return name in FORBIDDEN or any(p.fullmatch(name) for p in FORBIDDEN_PATTERNS)


def has_go(d):
    for top, dirs, files in os.walk(d):
        dirs[:] = [x for x in dirs if x not in SKIP_DIRS and not (x == "authoring" and os.path.basename(top) == "package" and os.path.basename(os.path.dirname(top)) == "build")]
        if any(f.endswith(".go") for f in files):
            return True
    return False


def _strip_gomod_comment(line):
    in_double = False
    in_backtick = False
    escaped = False
    n = len(line)
    for i, ch in enumerate(line):
        if in_double:
            if escaped:
                escaped = False
            elif ch == "\\":
                escaped = True
            elif ch == '"':
                in_double = False
        elif in_backtick:
            if ch == "`":
                in_backtick = False
        else:
            if ch == '"':
                in_double = True
            elif ch == "`":
                in_backtick = True
            elif ch == "/" and i + 1 < n and line[i + 1] == "/":
                return line[:i]
    return line


def _unescape_gomod_quoted(raw):
    out = []
    i = 0
    n = len(raw)
    while i < n:
        ch = raw[i]
        if ch != "\\":
            out.append(ch)
            i += 1
            continue
        i += 1
        if i >= n:
            return None
        esc = raw[i]
        if esc in _SIMPLE_ESCAPES:
            out.append(_SIMPLE_ESCAPES[esc])
            i += 1
        elif esc == "x" and i + 2 < n:
            try:
                out.append(chr(int(raw[i + 1:i + 3], 16)))
            except ValueError:
                return None
            i += 3
        elif esc == "u" and i + 4 < n:
            try:
                code = int(raw[i + 1:i + 5], 16)
            except ValueError:
                return None
            if 0xD800 <= code <= 0xDFFF:
                return None
            out.append(chr(code))
            i += 5
        elif esc == "U" and i + 8 < n:
            try:
                code = int(raw[i + 1:i + 9], 16)
            except ValueError:
                return None
            if code > 0x10FFFF or 0xD800 <= code <= 0xDFFF:
                return None
            out.append(chr(code))
            i += 9
        elif "0" <= esc <= "7" and i + 2 < n and all("0" <= c <= "7" for c in raw[i:i + 3]):
            code = int(raw[i:i + 3], 8)
            if code > 0xFF:
                return None
            out.append(chr(code))
            i += 3
        else:
            return None
    return "".join(out)


def _parse_gomod_token(text):
    if not text:
        return None, None
    if text[0] == '"':
        escaped = False
        for i in range(1, len(text)):
            ch = text[i]
            if escaped:
                escaped = False
            elif ch == "\\":
                escaped = True
            elif ch == '"':
                val = _unescape_gomod_quoted(text[1:i])
                if not val:
                    return None, None
                return val, text[i + 1:].strip()
        return None, None
    if text[0] == "`":
        end = text.find("`", 1)
        if end == -1:
            return None, None
        val = text[1:end]
        if not val:
            return None, None
        return val, text[end + 1:].strip()
    i = 0
    while i < len(text) and not text[i].isspace() and text[i] not in '()"`':
        i += 1
    if i == 0:
        return None, None
    return text[:i], text[i:].strip()


def module_path(gomod):
    try:
        with open(gomod, encoding="utf-8-sig") as f:
            lines = f.readlines()
    except (OSError, UnicodeDecodeError):
        return None

    in_module_block = False
    block_path = None
    for raw_line in lines:
        line = _strip_gomod_comment(raw_line).strip()
        if not line:
            continue
        if in_module_block:
            if line == ")":
                return block_path
            if block_path is not None:
                return None
            val, rem = _parse_gomod_token(line)
            if not val:
                return None
            if rem == ")":
                return val
            if rem == "":
                block_path = val
                continue
            return None
        if line == "module":
            return None
        if line.startswith("module") and (line[6].isspace() or line[6] == "("):
            rest = line[6:].strip()
            if rest.startswith("("):
                inner = rest[1:].strip()
                if not inner:
                    in_module_block = True
                    continue
                if inner == ")":
                    return None
                val, rem = _parse_gomod_token(inner)
                if not val:
                    return None
                if rem == ")":
                    return val
                if rem == "":
                    in_module_block = True
                    block_path = val
                    continue
                return None
            val, rem = _parse_gomod_token(rest)
            if val and rem == "":
                return val
            return None
    return None


def extensions(root):
    d = os.path.join(root, "extensions")
    return sorted(e for e in os.listdir(d) if os.path.isdir(os.path.join(d, e))) if os.path.isdir(d) else []


def modules(root):
    out = [m for m in ("pluginkit", "tools") if os.path.isfile(os.path.join(root, m, "go.mod"))]
    out += [f"extensions/{e}" for e in extensions(root) if os.path.isfile(os.path.join(root, "extensions", e, "go.mod"))]
    return out


def committed(root, top):
    """The files under root/top, relative to root: the tracked ones in a git checkout (a local build stays untracked or
    ignored), every file otherwise."""
    if os.path.exists(os.path.join(root, ".git")):  # a directory, or a file in a worktree
        try:
            res = subprocess.run(
                ["git", "-C", root, "ls-files", "-z", "--", top],
                capture_output=True,
                timeout=GIT_LS_FILES_TIMEOUT,
            )
        except (OSError, subprocess.TimeoutExpired):  # no git or timed out: look at every file
            res = None
        if res is not None and res.returncode == 0:
            return sorted(n.decode("utf-8", "surrogateescape") for n in res.stdout.split(b"\0") if n)
    out = []
    for d, dirs, files in os.walk(os.path.join(root, top)):
        dirs[:] = [x for x in dirs if x not in SKIP_DIRS]
        out += [os.path.relpath(os.path.join(d, f), root) for f in files]
    return sorted(out)


def compiled(path):
    if os.path.islink(path) or not os.path.isfile(path):
        return False
    try:
        with open(path, "rb") as f:
            head = f.read(PE_OFFSET_AT + 4)
            if head[:4] in PROGRAM_MAGIC:
                return True
            if not head.startswith(PE_MAGIC) or len(head) < PE_OFFSET_AT + 4:
                return False
            pe_offset = int.from_bytes(head[PE_OFFSET_AT:], "little")
            if pe_offset < PE_MIN_OFFSET:
                return False
            f.seek(pe_offset)
            return f.read(4) == PE_SIGNATURE
    except (OSError, ValueError, OverflowError):
        return False


def problems(root):
    out = []
    for name in sorted(os.listdir(root)):
        if forbidden(name):
            out.append(f"{name}: package-manager files do not go at the repository root; "
                       "put dependencies in the extension that needs them (extensions/<id>/)")
    for e in extensions(root):
        d = os.path.join(root, "extensions", e)
        if not has_go(d):
            continue
        gomod = os.path.join(d, "go.mod")
        if not os.path.isfile(gomod):
            out.append(f"extensions/{e}: has Go code but no go.mod of its own")
            continue
        path = module_path(gomod)
        if not path or not path.endswith(f"/extensions/{e}"):
            out.append(f"extensions/{e}/go.mod: module path {path!r} does not end in /extensions/{e}")
    for name in committed(root, "extensions"):
        if compiled(os.path.join(root, name)):
            out.append(f"{name}: a compiled program; the release builds it from source, "
                       "so it does not go in the repository (go build -o elsewhere, or delete it)")
    # Go code outside a module: scan extension-ecosystem trees (and standalone test roots) only,
    # leaving unrelated monorepo platform trees (server/, integrations/, etc.) to their own checks.
    scan_roots = [os.path.join(root, d) for d in ("extensions", "pluginkit", "tools", "sdk/go", "sdk/ts", "scripts")
                  if os.path.isdir(os.path.join(root, d))]
    if not scan_roots:
        scan_roots = [root]
    for scan_root in scan_roots:
        for top, dirs, files in os.walk(scan_root):
            dirs[:] = [x for x in dirs if x not in SKIP_DIRS]
            go_files = [f for f in files if f.endswith(".go")
                        and os.path.relpath(os.path.join(top, f), root).replace(os.sep, "/") not in SDK_STANDALONE_GO]
            if not go_files:
                continue
            d = top
            while d != root and not os.path.isfile(os.path.join(d, "go.mod")):
                d = os.path.dirname(d)
            if d == root:
                out.append(f"{os.path.relpath(top, root)}: Go code that belongs to no module")
                dirs[:] = []
    return out


def main(argv):
    root = os.environ.get("LAYOUT_ROOT", ROOT)
    if argv[1:] == ["modules"]:
        print("\n".join(modules(root)))
        return 0
    if argv[1:]:
        print(__doc__.strip(), file=sys.stderr)
        return 2
    bad = problems(root)
    for p in bad:
        print(p)
    if bad:
        return 1
    print(f"layout: ok ({len(modules(root))} Go modules)")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
