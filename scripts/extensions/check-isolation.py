#!/usr/bin/env python3
"""Enforce strict import and dependency isolation for top-level extensions/<id>/.

Rules:
  1. An extension under extensions/<id>/ MUST NOT import or reference any outer
     repository folder (e.g. server/, web/, apple/, android/, harmony/, desktop/,
     integrations/, native/, site/, tools/, scripts/, catalog/) — only the public
     extension contracts are allowed:
       - Go:  sdk/go (github.com/nwverse/persona/sdk/go)
              pluginkit (github.com/nwverse/persona-extensions/pluginkit)
       - TS/JS: sdk/ts (@persona/extension)
  2. An extension under extensions/<id>/ MUST NOT import or depend on any other
     extension extensions/<other>/ (via Go imports, go.mod require/replace,
     JS/TS imports, package.json, tsconfig.json, Python imports, requirements,
     or symlinks).

Usage:
  python3 -I scripts/extensions/check-isolation.py [--root <dir>]
  python3 -I scripts/extensions/check-isolation.py --root <dir> --files-from <nul-file>
"""
from __future__ import annotations
import argparse
import ast
import json
import os
from pathlib import Path
import posixpath
import re
import sys

ROOT = Path(__file__).resolve().parents[2]

SKIP_DIRS = {".git", "node_modules", "dist", "build", "testdata", "__pycache__", ".venv", "venv"}

# Public Go modules outside extensions/<id>/ that extensions are allowed to import.
ALLOWED_GO_MODULES = (
    "github.com/nwverse/persona/sdk/go",
    "github.com/nwverse/persona-extensions/pluginkit",
)
# Repository-owned Go module prefixes subject to the allowlist.
REPO_GO_PREFIXES = (
    "github.com/nwverse/persona/",
    "github.com/nwverse/persona-extensions/",
)
# Allowed local replace targets (repo-relative posix paths) in extensions/<id>/go.mod.
ALLOWED_GOMOD_OUTER_DIRS = ("sdk/go", "pluginkit")
# Allowed outer repo-relative paths for JS/TS/package.json/tsconfig.json references.
ALLOWED_JS_OUTER_DIRS = ("sdk/ts",)
LOCAL_JS_SPEC_PREFIXES = ("file:", "link:", "portal:", "./", "../", "/")

JS_SUFFIXES = (".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs")
JS_IMPORT_RE = re.compile(
    r"""(?:^|[;\n{,])\s*(?:import|export)\s+(?:type\s+)?(?:[^"'`;]*?\s+from\s+)?["']([^"'\n]+)["']"""
    r"""|\b(?:require|import)\s*\(\s*["']([^"'\n]+)["']\s*\)""",
    re.MULTILINE,
)
# Matches JS/TS comments while preserving single/double/backtick strings so comment text is ignored.
JS_COMMENT_OR_STRING_RE = re.compile(
    r"""("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`)|//[^\n]*|/\*[\s\S]*?\*/"""
)
# Matches JSON double-quoted strings (preserved) or trailing commas before } or ] (stripped).
JSONC_STRING_OR_TRAILING_COMMA_RE = re.compile(r'("(?:\\.|[^"\\])*")|,(\s*[}\]])')
# Matches Go comments while preserving interpreted and raw strings.
GO_COMMENT_OR_STRING_RE = re.compile(
    r'''("(?:\\.|[^"\\])*"|`[^`]*`)|//[^\n]*|/\*[\s\S]*?\*/'''
)
GO_IMPORT_SINGLE_RE = re.compile(r'\bimport\s+(?:[A-Za-z_.\w]*\s+)?(?:"([^"\n]+)"|`([^`\n]+)`)')
GO_IMPORT_BLOCK_RE = re.compile(r'\bimport\s*\(([\s\S]*?)\)')
GO_STRING_LIT_RE = re.compile(r'"([^"\n]+)"|`([^`\n]+)`')
PY_REQ_OPTION_RE = re.compile(
    r'^(?:-(?:e|r|c|f)\s*|--(?:editable|requirement|constraint|find-links)(?:=|\s+))(.+)$'
)
PY_REQ_DIRECT_REF_RE = re.compile(r'^[^@#\s]+\s*@\s*(.+)$')
PY_LOCAL_PATH_RE = re.compile(r'^(?:\.{1,2}(?:/|$)|/|file:)')
PKG_EXT_SCOPE_RE = re.compile(r'@persona-extensions/([^/@\s]+)')


def _is_under(path: str, prefix: str) -> bool:
    return path == prefix or path.startswith(prefix + "/")


def _matches_module(imp: str, mod: str) -> bool:
    return imp == mod or imp.startswith(mod + "/")


def _strip_js_comments(text: str) -> str:
    return JS_COMMENT_OR_STRING_RE.sub(lambda m: m.group(1) if m.group(1) is not None else " ", text)


def _strip_jsonc_trailing_commas(text: str) -> str:
    return JSONC_STRING_OR_TRAILING_COMMA_RE.sub(
        lambda m: m.group(1) if m.group(1) is not None else m.group(2),
        text,
    )


def _strip_go_comments(text: str) -> str:
    return GO_COMMENT_OR_STRING_RE.sub(lambda m: m.group(1) if m.group(1) is not None else " ", text)


def _resolve_repo_path(rel_file: str, raw_target: str) -> str:
    raw = raw_target.split("?", 1)[0].split("#", 1)[0].strip()
    if raw.startswith("file://localhost/"):
        raw = raw[len("file://localhost"):]
    else:
        for prefix in ("file://", "file:", "link://", "link:", "portal://", "portal:"):
            if raw.startswith(prefix):
                raw = raw[len(prefix):]
                break
    if raw.startswith("/"):
        return posixpath.normpath(raw)
    return posixpath.normpath(posixpath.join(posixpath.dirname(rel_file), raw))


def _is_allowed_go_import(ext_id: str, imp: str) -> tuple[bool, str]:
    self_prefixes = (
        f"github.com/nwverse/persona-extensions/extensions/{ext_id}",
        f"github.com/nwverse/persona/extensions/{ext_id}",
    )
    if any(_matches_module(imp, p) for p in self_prefixes):
        return True, ""
    if any(_matches_module(imp, m) for m in ALLOWED_GO_MODULES):
        return True, ""
    if imp == "github.com/nwverse/persona" or imp == "github.com/nwverse/persona-extensions":
        return False, f"imports outer repository module {imp!r} (only sdk/go and pluginkit are allowed)"
    for ext_prefix in (
        "github.com/nwverse/persona-extensions/extensions/",
        "github.com/nwverse/persona/extensions/",
    ):
        if imp.startswith(ext_prefix):
            other = imp[len(ext_prefix):].split("/", 1)[0]
            if other and other != ext_id:
                return False, f"imports sibling extension {other!r} via {imp!r} (cross-extension imports are forbidden)"
    if imp.startswith(REPO_GO_PREFIXES):
        return False, f"imports outer repository package {imp!r} (only sdk/go and pluginkit are allowed)"
    return True, ""


def _check_go_file(rel_file: str, ext_id: str, text: str) -> list[str]:
    problems: list[str] = []
    cleaned = _strip_go_comments(text)
    imports: list[str] = []
    for m in GO_IMPORT_BLOCK_RE.finditer(cleaned):
        for sm in GO_STRING_LIT_RE.finditer(m.group(1)):
            imports.append(sm.group(1) if sm.group(1) is not None else sm.group(2))
    for m in GO_IMPORT_SINGLE_RE.finditer(cleaned):
        imports.append(m.group(1) if m.group(1) is not None else m.group(2))
    ext_prefix = f"extensions/{ext_id}"
    for imp in imports:
        if imp.startswith(".") or imp.startswith("/"):
            resolved = _resolve_repo_path(rel_file, imp)
            if not _is_under(resolved, ext_prefix):
                problems.append(
                    f"{rel_file}: forbidden relative Go import {imp!r} (resolves to {resolved!r}, outside {ext_prefix}/)"
                )
            continue
        ok, reason = _is_allowed_go_import(ext_id, imp)
        if not ok:
            problems.append(f"{rel_file}: {reason}")
    return problems


def _tokenize_gomod_line(raw_line: str) -> list[tuple[str, bool]]:
    """Tokenize a go.mod / go.work line into (value, is_quoted) pairs, stripping // comments."""
    tokens: list[tuple[str, bool]] = []
    i = 0
    n = len(raw_line)
    while i < n:
        ch = raw_line[i]
        if ch.isspace():
            i += 1
            continue
        if ch == "/" and i + 1 < n and raw_line[i + 1] == "/":
            break
        if ch == '"':
            i += 1
            buf: list[str] = []
            while i < n and raw_line[i] != '"':
                if raw_line[i] == "\\" and i + 1 < n:
                    i += 1
                buf.append(raw_line[i])
                i += 1
            if i < n and raw_line[i] == '"':
                i += 1
            tokens.append(("".join(buf), True))
            continue
        if ch == "`":
            i += 1
            start = i
            while i < n and raw_line[i] != "`":
                i += 1
            tokens.append((raw_line[start:i], True))
            if i < n and raw_line[i] == "`":
                i += 1
            continue
        if ch in ("(", ")"):
            tokens.append((ch, False))
            i += 1
            continue
        if ch == "=" and i + 1 < n and raw_line[i + 1] == ">":
            tokens.append(("=>", False))
            i += 2
            continue
        start = i
        while i < n:
            c = raw_line[i]
            if c.isspace() or c in ('"', "`", "(", ")"):
                break
            if c == "/" and i + 1 < n and raw_line[i + 1] == "/":
                break
            if c == "=" and i + 1 < n and raw_line[i + 1] == ">":
                break
            i += 1
        tokens.append((raw_line[start:i], False))
    return tokens


def _check_gomod_entry(
    rel_file: str,
    lineno: int,
    ext_id: str,
    ext_prefix: str,
    directive: str,
    tokens: list[tuple[str, bool]],
    problems: list[str],
) -> None:
    if not tokens:
        return
    if directive in ("require", "tool"):
        mod = tokens[0][0]
        ok, reason = _is_allowed_go_import(ext_id, mod)
        if not ok:
            label = "go.mod" if directive == "require" else "go.mod tool"
            problems.append(f"{rel_file}:{lineno}: {label} {reason}")
        return
    if directive == "replace":
        arrow_idx = next((idx for idx, (val, quoted) in enumerate(tokens) if not quoted and val == "=>"), None)
        if arrow_idx is None or arrow_idx == 0 or arrow_idx + 1 >= len(tokens):
            return
        lhs_mod = tokens[0][0]
        ok, reason = _is_allowed_go_import(ext_id, lhs_mod)
        if not ok:
            problems.append(f"{rel_file}:{lineno}: go.mod replace {reason}")
        rhs_target = tokens[arrow_idx + 1][0]
        if rhs_target.startswith(".") or rhs_target.startswith("/"):
            resolved = _resolve_repo_path(rel_file, rhs_target)
            if resolved.startswith("extensions/") and not _is_under(resolved, ext_prefix):
                other = resolved.split("/", 2)[1]
                problems.append(
                    f"{rel_file}:{lineno}: go.mod replace points to sibling extension {other!r} ({rhs_target!r})"
                )
            elif not _is_under(resolved, ext_prefix) and not any(
                _is_under(resolved, allowed) for allowed in ALLOWED_GOMOD_OUTER_DIRS
            ):
                problems.append(
                    f"{rel_file}:{lineno}: go.mod replace points to forbidden outer directory {resolved!r} "
                    f"({rhs_target!r}; only sdk/go and pluginkit are allowed)"
                )
        else:
            ok_rhs, reason_rhs = _is_allowed_go_import(ext_id, rhs_target)
            if not ok_rhs:
                problems.append(f"{rel_file}:{lineno}: go.mod replace target {reason_rhs}")


def _check_gomod(rel_file: str, ext_id: str, text: str) -> list[str]:
    problems: list[str] = []
    ext_prefix = f"extensions/{ext_id}"
    in_block: str | None = None  # "require" | "replace" | "tool" | None
    for lineno, raw_line in enumerate(text.splitlines(), 1):
        tokens = _tokenize_gomod_line(raw_line)
        if not tokens:
            continue
        if in_block:
            close_idx = next((idx for idx, (val, quoted) in enumerate(tokens) if not quoted and val == ")"), None)
            entry_tokens = tokens[:close_idx] if close_idx is not None else tokens
            _check_gomod_entry(rel_file, lineno, ext_id, ext_prefix, in_block, entry_tokens, problems)
            if close_idx is not None:
                in_block = None
            continue

        head_val, head_quoted = tokens[0]
        if head_quoted or head_val not in ("require", "replace", "tool"):
            continue
        rest = tokens[1:]
        if not rest:
            continue
        if not rest[0][1] and rest[0][0] == "(":
            in_block = head_val
            after_open = rest[1:]
            if after_open:
                close_idx = next(
                    (idx for idx, (val, quoted) in enumerate(after_open) if not quoted and val == ")"), None
                )
                entry_tokens = after_open[:close_idx] if close_idx is not None else after_open
                _check_gomod_entry(rel_file, lineno, ext_id, ext_prefix, in_block, entry_tokens, problems)
                if close_idx is not None:
                    in_block = None
            continue
        _check_gomod_entry(rel_file, lineno, ext_id, ext_prefix, head_val, rest, problems)
    return problems


def _check_gowork(rel_file: str, ext_id: str, text: str) -> list[str]:
    problems = _check_gomod(rel_file, ext_id, text)
    ext_prefix = f"extensions/{ext_id}"
    in_use = False
    for lineno, raw_line in enumerate(text.splitlines(), 1):
        tokens = _tokenize_gomod_line(raw_line)
        if not tokens:
            continue
        target: str | None = None
        if in_use:
            close_idx = next((idx for idx, (val, quoted) in enumerate(tokens) if not quoted and val == ")"), None)
            entry_tokens = tokens[:close_idx] if close_idx is not None else tokens
            if entry_tokens:
                target = entry_tokens[0][0]
            if close_idx is not None:
                in_use = False
        elif not tokens[0][1] and tokens[0][0] == "use":
            rest = tokens[1:]
            if not rest:
                continue
            if not rest[0][1] and rest[0][0] == "(":
                in_use = True
                after_open = rest[1:]
                if after_open:
                    close_idx = next(
                        (idx for idx, (val, quoted) in enumerate(after_open) if not quoted and val == ")"), None
                    )
                    entry_tokens = after_open[:close_idx] if close_idx is not None else after_open
                    if entry_tokens:
                        target = entry_tokens[0][0]
                    if close_idx is not None:
                        in_use = False
            else:
                target = rest[0][0]
        else:
            continue

        if target is None:
            continue
        resolved = _resolve_repo_path(rel_file, target)
        if not _is_under(resolved, ext_prefix) and not any(
            _is_under(resolved, allowed) for allowed in ALLOWED_GOMOD_OUTER_DIRS
        ):
            problems.append(
                f"{rel_file}:{lineno}: go.work use points outside {ext_prefix}/ ({target!r} -> {resolved!r})"
            )
    return problems


def _check_js_specifier(
    rel_file: str,
    ext_id: str,
    spec: str,
    context: str,
    *,
    treat_as_path: bool = False,
    base_file: str | None = None,
) -> str | None:
    ext_prefix = f"extensions/{ext_id}"
    scoped = spec[len("npm:"):] if spec.startswith("npm:@persona-extensions/") else spec
    if scoped.startswith("@persona-extensions/"):
        other = scoped.split("/", 2)[1].split("@", 1)[0]
        if other and other != ext_id:
            return f"{rel_file}: {context} imports sibling extension package {spec!r}"
        return None
    if treat_as_path or spec.startswith(LOCAL_JS_SPEC_PREFIXES) or spec in (".", ".."):
        resolved = _resolve_repo_path(base_file or rel_file, spec)
        if _is_under(resolved, ext_prefix):
            return None
        if any(_is_under(resolved, allowed) for allowed in ALLOWED_JS_OUTER_DIRS):
            return None
        if resolved.startswith("extensions/"):
            other = resolved.split("/", 2)[1]
            return f"{rel_file}: {context} references sibling extension {other!r} via {spec!r}"
        return (
            f"{rel_file}: {context} references forbidden outer path {resolved!r} via {spec!r} "
            f"(only sdk/ts is allowed outside {ext_prefix}/)"
        )
    return None


def _check_js_file(rel_file: str, ext_id: str, text: str) -> list[str]:
    problems: list[str] = []
    cleaned = _strip_js_comments(text)
    for m in JS_IMPORT_RE.finditer(cleaned):
        spec = m.group(1) or m.group(2)
        if not spec:
            continue
        err = _check_js_specifier(rel_file, ext_id, spec, "import/require")
        if err:
            problems.append(err)
    return problems


def _check_pkg_dep_map(
    rel_file: str,
    ext_id: str,
    mapping: dict,
    context: str,
    problems: list[str],
    *,
    allow_nested: bool = False,
) -> None:
    for pkg_name, ver in mapping.items():
        if isinstance(pkg_name, str):
            for match in PKG_EXT_SCOPE_RE.finditer(pkg_name):
                other = match.group(1)
                if other and other != ext_id:
                    problems.append(f"{rel_file}: {context} depends on sibling extension {pkg_name!r}")
                    break
        if isinstance(ver, str):
            if (
                ver.startswith(LOCAL_JS_SPEC_PREFIXES)
                or ver in (".", "..")
                or ver.startswith("npm:@persona-extensions/")
            ):
                err = _check_js_specifier(rel_file, ext_id, ver, f"{context}[{pkg_name!r}]")
                if err:
                    problems.append(err)
        elif allow_nested and isinstance(ver, dict):
            _check_pkg_dep_map(
                rel_file,
                ext_id,
                ver,
                f"{context}[{pkg_name!r}]",
                problems,
                allow_nested=True,
            )


def _check_package_json(rel_file: str, ext_id: str, text: str) -> list[str]:
    problems: list[str] = []
    try:
        data = json.loads(text)
    except ValueError:
        return problems
    if not isinstance(data, dict):
        return problems
    for section in ("dependencies", "devDependencies", "optionalDependencies", "peerDependencies"):
        deps = data.get(section)
        if isinstance(deps, dict):
            _check_pkg_dep_map(rel_file, ext_id, deps, section, problems)
    for section in ("overrides", "resolutions"):
        deps = data.get(section)
        if isinstance(deps, dict):
            _check_pkg_dep_map(rel_file, ext_id, deps, section, problems, allow_nested=True)
    pnpm_cfg = data.get("pnpm")
    if isinstance(pnpm_cfg, dict) and isinstance(pnpm_cfg.get("overrides"), dict):
        _check_pkg_dep_map(rel_file, ext_id, pnpm_cfg["overrides"], "pnpm.overrides", problems, allow_nested=True)
    return problems


def _check_tsconfig(rel_file: str, ext_id: str, text: str) -> list[str]:
    problems: list[str] = []
    cleaned = _strip_jsonc_trailing_commas(_strip_js_comments(text).lstrip("\ufeff"))
    try:
        data = json.loads(cleaned)
    except ValueError:
        return problems
    if not isinstance(data, dict):
        return problems

    ext_prefix = f"extensions/{ext_id}"
    candidates: list[tuple[str, str, str | None]] = []
    extends_val = data.get("extends")
    if isinstance(extends_val, str):
        candidates.append(("extends", extends_val, None))
    elif isinstance(extends_val, list):
        for item in extends_val:
            if isinstance(item, str):
                candidates.append(("extends", item, None))
    for key in ("include", "files"):
        val = data.get(key)
        if isinstance(val, list):
            for item in val:
                if isinstance(item, str):
                    candidates.append((key, item, None))
    if isinstance(data.get("references"), list):
        for ref in data["references"]:
            if isinstance(ref, dict) and isinstance(ref.get("path"), str):
                candidates.append(("references", ref["path"], None))
    comp = data.get("compilerOptions")
    if isinstance(comp, dict):
        paths_base_file: str | None = None
        for key in ("rootDir", "baseUrl"):
            val = comp.get(key)
            if isinstance(val, str):
                candidates.append((f"compilerOptions.{key}", val, None))
        base_url = comp.get("baseUrl")
        if isinstance(base_url, str) and base_url.strip():
            resolved_base = _resolve_repo_path(rel_file, base_url)
            if _is_under(resolved_base, ext_prefix):
                paths_base_file = posixpath.join(resolved_base, "_")
        for key in ("rootDirs", "typeRoots"):
            val = comp.get(key)
            if isinstance(val, list):
                for item in val:
                    if isinstance(item, str):
                        candidates.append((f"compilerOptions.{key}", item, None))
        if isinstance(comp.get("paths"), dict):
            for k, vals in comp["paths"].items():
                if isinstance(vals, list):
                    for item in vals:
                        if isinstance(item, str):
                            candidates.append((f"compilerOptions.paths[{k!r}]", item, paths_base_file))

    for ctx, raw, base_file in candidates:
        if raw.startswith("@persona-extensions/"):
            err = _check_js_specifier(rel_file, ext_id, raw, f"tsconfig {ctx}")
            if err:
                problems.append(err)
        elif raw.startswith((".", "/")) or ".." in raw.split("/"):
            err = _check_js_specifier(
                rel_file,
                ext_id,
                raw,
                f"tsconfig {ctx}",
                treat_as_path=True,
                base_file=base_file,
            )
            if err:
                problems.append(err)
    return problems


def _check_python_file(rel_file: str, ext_id: str, text: str) -> list[str]:
    problems: list[str] = []
    ext_prefix = f"extensions/{ext_id}"
    try:
        tree = ast.parse(text, filename=rel_file)
    except SyntaxError:
        return problems

    file_dir = posixpath.dirname(rel_file)
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            for alias in node.names:
                name = alias.name
                if name == "extensions" or name.startswith("extensions."):
                    problems.append(
                        f"{rel_file}:{node.lineno}: forbidden Python import {name!r} "
                        "(cross-extension / outer-root import)"
                    )
        elif isinstance(node, ast.ImportFrom):
            mod = node.module or ""
            if node.level == 0:
                if mod == "extensions" or mod.startswith("extensions."):
                    problems.append(
                        f"{rel_file}:{node.lineno}: forbidden Python import from {mod!r} "
                        "(cross-extension / outer-root import)"
                    )
            else:
                # level=1 stays in file_dir; level=k climbs (k-1) parent dirs.
                cur = file_dir
                escaped = False
                for _ in range(node.level - 1):
                    if cur in ("", "."):
                        escaped = True
                        break
                    cur = posixpath.dirname(cur)
                if escaped or not _is_under(cur, ext_prefix):
                    problems.append(
                        f"{rel_file}:{node.lineno}: relative Python import climbs outside {ext_prefix}/ "
                        f"(level={node.level}, target dir={cur or '.'!r})"
                    )
        elif isinstance(node, ast.Call):
            # Catch static os.path.join(..., "..", ..) calls inside sys.path.insert/append.
            func = node.func
            if isinstance(func, ast.Attribute) and func.attr in ("insert", "append"):
                owner = func.value
                if (
                    isinstance(owner, ast.Attribute)
                    and owner.attr == "path"
                    and isinstance(owner.value, ast.Name)
                    and owner.value.id == "sys"
                ):
                    arg = node.args[1] if func.attr == "insert" and len(node.args) >= 2 else (
                        node.args[0] if func.attr == "append" and len(node.args) >= 1 else None
                    )
                    joined = _extract_static_file_relative_path(arg)
                    if joined is not None:
                        resolved = posixpath.normpath(posixpath.join(file_dir, joined))
                        if not _is_under(resolved, ext_prefix):
                            problems.append(
                                f"{rel_file}:{node.lineno}: sys.path.{func.attr} escapes {ext_prefix}/ "
                                f"(resolves to {resolved!r})"
                            )
    return problems


def _extract_static_file_relative_path(expr) -> str | None:
    """If expr is os.path.join(os.path.dirname([os.path.abspath](__file__)), 'str', ...),
    return the joined relative path; otherwise None."""
    if not isinstance(expr, ast.Call):
        return None
    func = expr.func
    if not (isinstance(func, ast.Attribute) and func.attr == "join" and expr.args):
        return None
    base = expr.args[0]
    if not _is_dirname_of_file(base):
        return None
    parts = []
    for arg in expr.args[1:]:
        if isinstance(arg, ast.Constant) and isinstance(arg.value, str):
            parts.append(arg.value)
        else:
            return None
    return posixpath.join(*parts) if parts else "."


def _is_dirname_of_file(expr) -> bool:
    if not isinstance(expr, ast.Call):
        return False
    func = expr.func
    if not (isinstance(func, ast.Attribute) and func.attr == "dirname" and len(expr.args) == 1):
        return False
    inner = expr.args[0]
    if isinstance(inner, ast.Name) and inner.id == "__file__":
        return True
    if (
        isinstance(inner, ast.Call)
        and isinstance(inner.func, ast.Attribute)
        and inner.func.attr in ("abspath", "realpath")
        and len(inner.args) == 1
        and isinstance(inner.args[0], ast.Name)
        and inner.args[0].id == "__file__"
    ):
        return True
    return False


def _extract_requirement_local_target(line: str) -> str | None:
    """Extract a local path or file: URL target from a requirements.txt line, if any."""
    # Strip pip inline comments (preceded by whitespace) and trailing environment markers.
    cleaned = re.split(r'\s+#', line, maxsplit=1)[0].strip()
    if not cleaned or cleaned.startswith("#"):
        return None
    target: str | None = None
    m_opt = PY_REQ_OPTION_RE.match(cleaned)
    if m_opt:
        target = m_opt.group(1).strip()
    else:
        m_ref = PY_REQ_DIRECT_REF_RE.match(cleaned)
        if m_ref:
            target = m_ref.group(1).strip()
        else:
            target = cleaned
    if not target:
        return None
    # Strip trailing environment marker (e.g. '; python_version >= "3.10"') and extra pip flags.
    target = target.split(";", 1)[0].strip()
    if target.startswith(('"', "'")):
        quote = target[0]
        end = target.find(quote, 1)
        target = target[1:end] if end != -1 else target.strip(quote)
    else:
        target = target.split()[0]
    if not target:
        return None
    if PY_LOCAL_PATH_RE.match(target):
        return target
    if "://" not in target and ".." in target.split("/"):
        return target
    return None


def _iter_requirement_lines(text: str):
    """Yield (start_lineno, logical_line) pairs, joining backslash-continued lines."""
    buf: list[str] = []
    start_lineno = 1
    for lineno, raw_line in enumerate(text.splitlines(), 1):
        if not buf:
            start_lineno = lineno
        if raw_line.endswith("\\"):
            buf.append(raw_line[:-1])
            continue
        buf.append(raw_line)
        yield start_lineno, "".join(buf)
        buf = []
    if buf:
        yield start_lineno, "".join(buf)


def _check_requirements(rel_file: str, ext_id: str, text: str) -> list[str]:
    problems: list[str] = []
    ext_prefix = f"extensions/{ext_id}"
    for lineno, logical_line in _iter_requirement_lines(text):
        line = logical_line.strip()
        if not line or line.startswith("#"):
            continue
        raw = _extract_requirement_local_target(line)
        if not raw:
            continue
        resolved = _resolve_repo_path(rel_file, raw)
        if not _is_under(resolved, ext_prefix):
            problems.append(
                f"{rel_file}:{lineno}: requirement references path outside {ext_prefix}/ ({raw!r} -> {resolved!r})"
            )
    return problems


def _check_file(root: Path, rel_file: str) -> list[str]:
    parts = rel_file.split("/")
    if len(parts) < 2 or parts[0] != "extensions":
        return []
    ext_id = parts[1]
    ext_path = root / "extensions" / ext_id
    if ext_path.is_symlink():
        return [
            f"extensions/{ext_id}: extension root must not be a symlink (target {os.readlink(ext_path)!r})"
        ]
    if len(parts) < 3:
        return []
    if any(seg in SKIP_DIRS for seg in parts[2:-1]):
        return []
    ext_root = ext_path.resolve()
    full_path = root / rel_file
    if full_path.is_symlink():
        try:
            target = full_path.resolve(strict=False)
            target.relative_to(ext_root)
        except ValueError:
            return [
                f"{rel_file}: symlink target {os.readlink(full_path)!r} escapes extensions/{ext_id}/"
            ]
        return []
    if not full_path.is_file():
        return []

    name = parts[-1]
    try:
        text = full_path.read_text(encoding="utf-8", errors="ignore")
    except OSError:
        return []

    if name == "go.mod":
        return _check_gomod(rel_file, ext_id, text)
    if name == "go.work":
        return _check_gowork(rel_file, ext_id, text)
    if name.endswith(".go"):
        return _check_go_file(rel_file, ext_id, text)
    if name == "package.json":
        return _check_package_json(rel_file, ext_id, text)
    if name == "tsconfig.json":
        return _check_tsconfig(rel_file, ext_id, text)
    if name.endswith(JS_SUFFIXES):
        return _check_js_file(rel_file, ext_id, text)
    if name.endswith(".py"):
        return _check_python_file(rel_file, ext_id, text)
    if re.fullmatch(r"requirements.*\.txt", name):
        return _check_requirements(rel_file, ext_id, text)
    return []


def scan_root(root: Path, only_files: list[str] | None = None) -> tuple[list[str], int]:
    problems: list[str] = []
    checked = 0
    if only_files is not None:
        for rel in sorted(set(only_files)):
            if not rel.startswith("extensions/"):
                continue
            checked += 1
            problems.extend(_check_file(root, rel))
        return problems, checked

    ext_root = root / "extensions"
    if not ext_root.is_dir():
        return [], 0
    for ext_dir in sorted(ext_root.iterdir()):
        if ext_dir.is_symlink():
            rel = ext_dir.relative_to(root).as_posix()
            checked += 1
            problems.append(
                f"{rel}: extension root must not be a symlink (target {os.readlink(ext_dir)!r})"
            )
            continue
        if not ext_dir.is_dir():
            continue
        for dp, dirs, files in os.walk(ext_dir):
            kept_dirs = []
            for d in sorted(dirs):
                full_d = Path(dp) / d
                if full_d.is_symlink():
                    rel = full_d.relative_to(root).as_posix()
                    checked += 1
                    problems.extend(_check_file(root, rel))
                    continue
                if d not in SKIP_DIRS:
                    kept_dirs.append(d)
            dirs[:] = kept_dirs
            for fn in sorted(files):
                rel = (Path(dp) / fn).relative_to(root).as_posix()
                checked += 1
                problems.extend(_check_file(root, rel))
    return problems, checked


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=ROOT, help="Repository root directory")
    parser.add_argument(
        "--files-from",
        type=Path,
        default=None,
        help="Optional NUL-delimited file list (relative to --root) to check incrementally",
    )
    args = parser.parse_args(argv)
    only_files = None
    if args.files_from is not None:
        raw = args.files_from.read_bytes().decode("utf-8", "surrogateescape")
        only_files = [p for p in raw.split("\0") if p]

    problems, checked = scan_root(args.root, only_files)
    for p in problems:
        print(p, file=sys.stderr)
    if problems:
        print(
            f"extension isolation: FAILED ({len(problems)} violation(s) across {checked} file(s))",
            file=sys.stderr,
        )
        return 1
    print(f"extension isolation: ok ({checked} files checked)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
