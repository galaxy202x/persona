#!/usr/bin/env python3
"""Unit tests for scripts/extensions/check-isolation.py.

Run: python3 -I scripts/extensions/test-isolation.py
"""
import importlib.util
import json
import os
from pathlib import Path
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().with_name("check-isolation.py")
_spec = importlib.util.spec_from_file_location("check_isolation", SCRIPT)
iso = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(iso)


class ExtensionIsolationTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="ext-iso-test-")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def write(self, rel: str, content: str):
        p = self.root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(content, encoding="utf-8")

    def scan(self):
        problems, _ = iso.scan_root(self.root)
        return problems

    def test_allowed_sdk_pluginkit_and_self_imports_pass(self):
        self.write(
            "extensions/alpha/go.mod",
            "module github.com/nwverse/persona-extensions/extensions/alpha\n\n"
            "go 1.27.1\n\n"
            "require (\n"
            "\tgithub.com/nwverse/persona/sdk/go v0.0.0\n"
            "\tgithub.com/nwverse/persona-extensions/pluginkit v0.0.0\n"
            ")\n\n"
            "replace github.com/nwverse/persona/sdk/go => ../../sdk/go\n"
            "replace github.com/nwverse/persona-extensions/pluginkit => ../../pluginkit\n",
        )
        self.write(
            "extensions/alpha/main.go",
            'package main\n\nimport (\n'
            '\t"github.com/nwverse/persona/sdk/go/ext"\n'
            '\t"github.com/nwverse/persona-extensions/pluginkit"\n'
            '\t"github.com/nwverse/persona-extensions/extensions/alpha/internal/sub"\n'
            ')\n'
            '// comment mentioning "github.com/nwverse/persona/server/internal/hub"\n',
        )
        self.write(
            "extensions/beta/package.json",
            json.dumps({"name": "@persona-extensions/beta", "dependencies": {"@persona/extension": "file:../../sdk/ts"}}),
        )
        self.write(
            "extensions/beta/scripts/build.mjs",
            'import { check } from "../../../sdk/ts/scripts/check-source-bundle.mjs";\n'
            'import local from "../src/index.ts";\n'
            '// import bad from "../../alpha/src/index.ts";\n',
        )
        self.write(
            "extensions/gamma/tests/test_app.py",
            'import os, sys\n'
            'sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))\n'
            'from ..src import app\n',
        )
        self.assertEqual(self.scan(), [])

    def test_go_outer_folder_import_rejected(self):
        self.write(
            "extensions/alpha/main.go",
            'package main\nimport "github.com/nwverse/persona/server/internal/hub"\n',
        )
        self.write(
            "extensions/alpha/other.go",
            'package main\nimport "github.com/nwverse/persona/integrations/runtime-sdk-go"\n',
        )
        probs = self.scan()
        self.assertEqual(len(probs), 2, probs)
        self.assertIn("server/internal/hub", probs[0])
        self.assertIn("integrations/runtime-sdk-go", probs[1])

    def test_go_sibling_extension_import_rejected(self):
        self.write(
            "extensions/alpha/main.go",
            'package main\nimport (\n'
            '\t"github.com/nwverse/persona-extensions/extensions/beta/pkg"\n'
            '\t"github.com/nwverse/persona/extensions/gamma"\n'
            ')\n',
        )
        probs = self.scan()
        self.assertEqual(len(probs), 2, probs)
        self.assertIn("sibling extension 'beta'", probs[0])
        self.assertIn("sibling extension 'gamma'", probs[1])

    def test_gomod_replace_outer_and_sibling_rejected(self):
        self.write(
            "extensions/alpha/go.mod",
            "module github.com/nwverse/persona-extensions/extensions/alpha\n\n"
            "replace (\n"
            "\tgithub.com/nwverse/persona/server => ../../server\n"
            "\tgithub.com/nwverse/persona-extensions/extensions/beta => ../beta\n"
            "\texample.com/tools => ../../tools\n"
            ")\n",
        )
        probs = self.scan()
        self.assertTrue(any("server" in p for p in probs), probs)
        self.assertTrue(any("sibling extension 'beta'" in p for p in probs), probs)
        self.assertTrue(any("outer directory 'tools'" in p for p in probs), probs)

    def test_js_ts_outer_and_sibling_imports_rejected(self):
        self.write(
            "extensions/alpha/src/index.ts",
            'import { x } from "../../../web/src/lib/api";\n'
            'import { y } from "../../beta/src/helper";\n'
            'const z = require("@persona-extensions/beta");\n',
        )
        probs = self.scan()
        self.assertEqual(len(probs), 3, probs)
        self.assertIn("web/src/lib/api", probs[0])
        self.assertIn("sibling extension 'beta'", probs[1])
        self.assertIn("@persona-extensions/beta", probs[2])

    def test_package_json_and_tsconfig_escapes_rejected(self):
        self.write(
            "extensions/alpha/package.json",
            json.dumps({
                "dependencies": {
                    "@persona-extensions/beta": "file:../beta",
                    "web-internal": "file:../../web",
                }
            }),
        )
        self.write(
            "extensions/alpha/tsconfig.json",
            json.dumps({
                "extends": "../../web/tsconfig.json",
                "compilerOptions": {"paths": {"@beta/*": ["../beta/src/*"]}},
            }),
        )
        probs = self.scan()
        self.assertTrue(any("sibling extension '@persona-extensions/beta'" in p for p in probs), probs)
        self.assertTrue(any("outer path 'web'" in p for p in probs), probs)
        self.assertTrue(any("web/tsconfig.json" in p for p in probs), probs)
        self.assertTrue(any("sibling extension 'beta'" in p for p in probs), probs)

    def test_python_outer_and_sibling_imports_rejected(self):
        self.write(
            "extensions/alpha/mod.py",
            "from ..beta import helper\n"
            "import extensions.beta.helper\n"
            "import os, sys\n"
            'sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "beta"))\n'
            'sys.path.append(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "scripts"))\n',
        )
        self.write("extensions/alpha/requirements.txt", "-e ../beta\n")
        probs = self.scan()
        self.assertEqual(len(probs), 5, probs)

    def test_symlink_escape_rejected(self):
        self.write("server/secret.go", "package server\n")
        link = self.root / "extensions/alpha/linked.go"
        link.parent.mkdir(parents=True, exist_ok=True)
        os.symlink("../../server/secret.go", link)
        probs = self.scan()
        self.assertEqual(len(probs), 1, probs)
        self.assertIn("escapes extensions/alpha/", probs[0])

    def test_gowork_outer_and_sibling_rejected(self):
        self.write(
            "extensions/alpha/go.work",
            "go 1.27.1\n\nuse (\n\t.\n\t../beta\n\t../../server\n)\n",
        )
        probs = self.scan()
        self.assertEqual(len(probs), 2, probs)
        self.assertIn("extensions/beta", probs[0])
        self.assertIn("server", probs[1])

    def test_incremental_files_from_mode(self):
        self.write("extensions/alpha/bad.go", 'package a\nimport "github.com/nwverse/persona/server/cmd"\n')
        self.write("extensions/beta/good.go", 'package b\nimport "fmt"\n')
        list_file = self.root / "changed.nul"
        list_file.write_bytes(b"extensions/beta/good.go\0")
        self.assertEqual(iso.main(["--root", str(self.root), "--files-from", str(list_file)]), 0)
        list_file.write_bytes(b"extensions/alpha/bad.go\0")
        self.assertEqual(iso.main(["--root", str(self.root), "--files-from", str(list_file)]), 1)

    def test_gomod_whitespace_quotes_and_tool_directives_table(self):
        cases = [
            (
                "require_no_space_block",
                "module github.com/nwverse/persona-extensions/extensions/alpha\n\n"
                "require(\n\tgithub.com/nwverse/persona/server v0.0.0\n)\n",
                ["server"],
            ),
            (
                "require_tab_block",
                "module github.com/nwverse/persona-extensions/extensions/alpha\n\n"
                "require\t(\n\tgithub.com/nwverse/persona-extensions/extensions/beta v0.0.0\n)\n",
                ["sibling extension 'beta'"],
            ),
            (
                "replace_no_space_and_quoted_paths",
                "module github.com/nwverse/persona-extensions/extensions/alpha\n\n"
                "replace(\n"
                '\t"github.com/nwverse/persona/server" => "../other-ext"\n'
                '\texample.com/foo => "../../tools"\n'
                ")\n",
                ["server", "sibling extension 'other-ext'", "outer directory 'tools'"],
            ),
            (
                "replace_tab_and_raw_backtick_quotes",
                "module github.com/nwverse/persona-extensions/extensions/alpha\n\n"
                "replace\t(\n"
                "\t`github.com/nwverse/persona/server` => `../beta`\n"
                ")\n",
                ["server", "sibling extension 'beta'"],
            ),
            (
                "tool_single_and_block_directives",
                "module github.com/nwverse/persona-extensions/extensions/alpha\n\n"
                "tool github.com/nwverse/persona/server/cmd/gen\n"
                "tool(\n"
                '\t"github.com/nwverse/persona-extensions/extensions/beta/cmd/cli"\n'
                ")\n"
                "tool\t(\n"
                "\tgithub.com/nwverse/persona/tools/lint\n"
                ")\n",
                ["go.mod tool", "server/cmd/gen", "sibling extension 'beta'", "tools/lint"],
            ),
            (
                "inline_parenthesized_single_line",
                "module github.com/nwverse/persona-extensions/extensions/alpha\n\n"
                'require("github.com/nwverse/persona/server" v0.0.0)\n',
                ["server"],
            ),
            (
                "allowed_quoted_sdk_and_tool",
                "module github.com/nwverse/persona-extensions/extensions/alpha\n\n"
                "require(\n"
                '\t"github.com/nwverse/persona/sdk/go" v0.0.0\n'
                '\t"github.com/nwverse/persona-extensions/pluginkit" v0.0.0\n'
                ")\n"
                "replace\t(\n"
                '\t"github.com/nwverse/persona/sdk/go" => "../../sdk/go"\n'
                '\t"github.com/nwverse/persona-extensions/pluginkit" => "../../pluginkit"\n'
                ")\n"
                "tool(\n"
                "\tgithub.com/nwverse/persona/sdk/go/cmd/helper\n"
                "\tgithub.com/nwverse/persona-extensions/extensions/alpha/cmd/gen\n"
                "\tgolang.org/x/tools/cmd/stringer\n"
                ")\n",
                [],
            ),
        ]
        for name, content, expected_substrings in cases:
            with self.subTest(case=name):
                probs = iso._check_gomod("extensions/alpha/go.mod", "alpha", content)
                if not expected_substrings:
                    self.assertEqual(probs, [])
                else:
                    for sub in expected_substrings:
                        self.assertTrue(any(sub in p for p in probs), f"{name}: missing {sub!r} in {probs}")

    def test_gowork_whitespace_quotes_and_closing_paren_table(self):
        cases = [
            (
                "use_no_space_block",
                "go 1.27.1\n\nuse(\n\t../beta\n)\n",
                ["extensions/beta"],
            ),
            (
                "use_tab_block_quoted_with_space",
                'go 1.27.1\n\nuse\t(\n\t"../other ext"\n\t"../../server"\n)\n',
                ["extensions/other ext", "server"],
            ),
            (
                "use_inline_closing_paren",
                'go 1.27.1\n\nuse ("../beta")\n',
                ["extensions/beta"],
            ),
            (
                "use_block_trailing_paren_on_entry_line",
                "go 1.27.1\n\nuse(\n\t../beta)\n",
                ["extensions/beta"],
            ),
            (
                "use_allowed_self_and_sdk",
                'go 1.27.1\n\nuse(\n\t"."\n\t"./sub dir"\n\t"../../sdk/go"\n\t"../../pluginkit"\n)\n',
                [],
            ),
        ]
        for name, content, expected_substrings in cases:
            with self.subTest(case=name):
                probs = iso._check_gowork("extensions/alpha/go.work", "alpha", content)
                if not expected_substrings:
                    self.assertEqual(probs, [])
                else:
                    for sub in expected_substrings:
                        self.assertTrue(any(sub in p for p in probs), f"{name}: missing {sub!r} in {probs}")

    def test_go_raw_string_imports_rejected_and_allowed(self):
        bad = (
            "package main\n"
            "import `github.com/nwverse/persona/server/internal/hub`\n"
            "import (\n\t`github.com/nwverse/persona-extensions/extensions/beta/pkg`\n)\n"
        )
        probs = iso._check_go_file("extensions/alpha/main.go", "alpha", bad)
        self.assertEqual(len(probs), 2, probs)
        self.assertTrue(any("server/internal/hub" in p for p in probs), probs)
        self.assertTrue(any("sibling extension 'beta'" in p for p in probs), probs)

        good = (
            "package main\n"
            "import `github.com/nwverse/persona/sdk/go/ext`\n"
            "import (\n\t`github.com/nwverse/persona-extensions/extensions/alpha/internal/sub`\n)\n"
        )
        self.assertEqual(iso._check_go_file("extensions/alpha/main.go", "alpha", good), [])

    def test_package_json_overrides_resolutions_and_protocols_table(self):
        cases = [
            (
                "link_and_portal_protocols",
                {
                    "dependencies": {
                        "sib": "link:../beta",
                        "srv": "portal:../../server",
                    }
                },
                ["sibling extension 'beta'", "outer path 'server'"],
            ),
            (
                "npm_alias_to_sibling_extension",
                {
                    "dependencies": {
                        "my-alias": "npm:@persona-extensions/beta@^1.0.0",
                    }
                },
                ["sibling extension package"],
            ),
            (
                "overrides_nested_and_flat",
                {
                    "overrides": {
                        "foo": "link:../beta",
                        "bar": {
                            ".": "portal:../../server",
                            "@persona-extensions/gamma@1.0.0": "1.0.0",
                        },
                    }
                },
                ["sibling extension 'beta'", "outer path 'server'", "sibling extension '@persona-extensions/gamma@1.0.0'"],
            ),
            (
                "resolutions_and_pnpm_overrides",
                {
                    "resolutions": {
                        "**/dep": "file:../beta",
                        "parent/@persona-extensions/delta": "1.0.0",
                    },
                    "pnpm": {
                        "overrides": {
                            "core": "portal:../../web",
                        }
                    },
                },
                ["sibling extension 'beta'", "sibling extension 'parent/@persona-extensions/delta'", "outer path 'web'"],
            ),
            (
                "allowed_link_portal_sdk_and_self",
                {
                    "dependencies": {
                        "@persona/extension": "link:../../sdk/ts",
                        "local-sub": "portal:./packages/sub",
                    },
                    "overrides": {
                        "@persona/extension": "file:../../sdk/ts",
                        "bar": {".": "link:./vendor/bar"},
                    },
                    "resolutions": {
                        "@persona-extensions/alpha": "1.0.0",
                    },
                },
                [],
            ),
        ]
        for name, payload, expected_substrings in cases:
            with self.subTest(case=name):
                probs = iso._check_package_json("extensions/alpha/package.json", "alpha", json.dumps(payload))
                if not expected_substrings:
                    self.assertEqual(probs, [])
                else:
                    for sub in expected_substrings:
                        self.assertTrue(any(sub in p for p in probs), f"{name}: missing {sub!r} in {probs}")

    def test_tsconfig_jsonc_trailing_commas_and_compiler_options_table(self):
        cases = [
            (
                "trailing_commas_and_comments_do_not_fail_open",
                """{
                  // comment with trailing comma below
                  "extends": "../../server/tsconfig.json",
                  "compilerOptions": {
                    "rootDir": "../beta",
                    "baseUrl": "../../web",
                    "typeRoots": [
                      "./types",
                      "../gamma/types",
                      "../../server/types",
                    ],
                  },
                }""",
                [
                    "server/tsconfig.json",
                    "sibling extension 'beta'",
                    "outer path 'web'",
                    "sibling extension 'gamma'",
                    "server/types",
                ],
            ),
            (
                "trailing_comma_inside_string_literal_preserved",
                """{
                  "compilerOptions": {
                    "rootDir": ".",
                    "paths": {
                      "weird, } key,]": ["../beta/src/*",],
                    },
                  },
                }""",
                ["sibling extension 'beta'"],
            ),
            (
                "extends_array_and_non_dot_prefixed_traversal",
                """{
                  "extends": ["./base.json", "../../server/tsconfig.json",],
                  "include": ["src/../../beta/index.ts",],
                }""",
                ["server/tsconfig.json", "sibling extension 'beta'"],
            ),
            (
                "base_url_inside_ext_paths_escape_vs_valid",
                """{
                  "compilerOptions": {
                    "baseUrl": "./src",
                    "paths": {
                      "@ok/*": ["../lib/*"],
                      "@bad/*": ["../../beta/*"],
                    },
                  },
                }""",
                ["sibling extension 'beta'"],
            ),
            (
                "allowed_tsconfig_with_trailing_commas_and_sdk",
                """{
                  "extends": "../../sdk/ts/tsconfig.json",
                  "compilerOptions": {
                    "rootDir": "./src",
                    "baseUrl": "./src",
                    "typeRoots": ["./types", "../../sdk/ts/types",],
                    "paths": {
                      "@lib/*": ["../lib/*",],
                      "@sdk/*": ["../../../sdk/ts/src/*",],
                    },
                  },
                  "include": ["src/**/*.ts",],
                }""",
                [],
            ),
        ]
        for name, content, expected_substrings in cases:
            with self.subTest(case=name):
                probs = iso._check_tsconfig("extensions/alpha/tsconfig.json", "alpha", content)
                if not expected_substrings:
                    self.assertEqual(probs, [])
                else:
                    self.assertEqual(len(probs), len(expected_substrings), f"{name}: unexpected problems {probs}")
                    for sub in expected_substrings:
                        self.assertTrue(any(sub in p for p in probs), f"{name}: missing {sub!r} in {probs}")

    def test_requirements_txt_escape_vectors_table(self):
        cases = [
            ("editable_escape", "-e ../beta\n", ["extensions/beta"]),
            ("editable_no_space", "-e../beta\n", ["extensions/beta"]),
            ("requirement_include_escape", "-r ../beta/requirements.txt\n", ["extensions/beta/requirements.txt"]),
            ("requirement_long_flag_eq", "--requirement=../../server/reqs.txt\n", ["server/reqs.txt"]),
            ("constraint_escape", "-c ../beta/constraints.txt\n", ["extensions/beta/constraints.txt"]),
            ("find_links_escape", "--find-links ../../tools/wheels\n", ["tools/wheels"]),
            ("pep508_direct_file_url", "other @ file:///abs/server/pkg\n", ["/abs/server/pkg"]),
            ("pep508_direct_relative_file", "other[extra] @ file:../beta\n", ["extensions/beta"]),
            ("pep508_direct_relative_path", "other @ ../beta ; python_version >= '3.10'\n", ["extensions/beta"]),
            ("backslash_continuation", "-r \\\n  ../beta/requirements.txt\n", ["extensions/beta/requirements.txt"]),
            ("non_dot_prefix_traversal", "-r sub/../../beta/requirements.txt\n", ["extensions/beta/requirements.txt"]),
            (
                "allowed_requirements",
                "# comment\n"
                "requests==2.32.5 \\\n"
                "  --hash=sha256:abcdef\n"
                "-r ./requirements-dev.txt\n"
                "-e ./local_pkg\n"
                "localpkg @ file:./vendor/localpkg\n",
                [],
            ),
        ]
        for name, content, expected_substrings in cases:
            with self.subTest(case=name):
                probs = iso._check_requirements("extensions/alpha/requirements.txt", "alpha", content)
                if not expected_substrings:
                    self.assertEqual(probs, [])
                else:
                    for sub in expected_substrings:
                        self.assertTrue(any(sub in p for p in probs), f"{name}: missing {sub!r} in {probs}")

    def test_directory_and_extension_root_symlink_escapes_rejected(self):
        self.write("server/internal/hub.go", "package internal\n")
        self.write("extensions/beta/pkg.go", "package beta\n")
        self.write("extensions/alpha/testdata/ok.txt", "ok\n")
        self.write("extensions/alpha/main.go", "package main\n")

        # Internal directory symlink (like imessage/internal/imessage/testdata -> ../../testdata) is allowed.
        internal_link = self.root / "extensions/alpha/internal/sub/testdata"
        internal_link.parent.mkdir(parents=True, exist_ok=True)
        os.symlink("../../testdata", internal_link)
        self.assertEqual(self.scan(), [])

        # Directory symlink escaping to server/ or sibling extension must be rejected even under SKIP_DIRS names.
        server_link = self.root / "extensions/alpha/linked_server"
        os.symlink("../../server", server_link)
        sibling_link = self.root / "extensions/alpha/internal/testdata"
        os.symlink("../../beta", sibling_link)
        probs = self.scan()
        self.assertEqual(len(probs), 2, probs)
        self.assertTrue(any("linked_server" in p and "escapes extensions/alpha/" in p for p in probs), probs)
        self.assertTrue(any("internal/testdata" in p and "escapes extensions/alpha/" in p for p in probs), probs)

        server_link.unlink()
        sibling_link.unlink()

        # Extension root itself as a symlink must be rejected in both full and incremental scans.
        ext_root_link = self.root / "extensions/gamma"
        os.symlink("../../server", ext_root_link)
        probs = self.scan()
        self.assertTrue(any("extensions/gamma" in p and "must not be a symlink" in p for p in probs), probs)
        inc_probs, _ = iso.scan_root(self.root, only_files=["extensions/gamma/internal/hub.go"])
        self.assertTrue(any("extensions/gamma" in p and "must not be a symlink" in p for p in inc_probs), inc_probs)


if __name__ == "__main__":
    unittest.main()
