#!/usr/bin/env python3
"""Tests for the repository layout check: python3 -I scripts/test-layout.py."""
import importlib.util
import os
import pathlib
import subprocess
import tempfile
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location('check_layout', pathlib.Path(__file__).with_name('check-layout.py'))
layout = importlib.util.module_from_spec(spec)
spec.loader.exec_module(layout)

GOOD = {
    'README.md': '',
    'sdk/go/go.mod': 'module github.com/nwverse/persona/sdk/go\n',
    'sdk/go/ext/ext.go': 'package ext\n',
    'pluginkit/go.mod': 'module example.com/repo/pluginkit\n',
    'pluginkit/rpc.go': 'package pluginkit\n',
    'tools/go.mod': 'module example.com/repo/tools\n',
    'tools/manifests/manifests_test.go': 'package manifests\n',
    'extensions/alpha/go.mod': 'module example.com/repo/extensions/alpha\n',
    'extensions/alpha/go.sum': '',
    'extensions/alpha/main.go': 'package main\n',
    'extensions/alpha/internal/x/x.go': 'package x\n',
    'extensions/node-one/package.json': '{}',
    'extensions/node-one/src/main.mjs': '',
    'extensions/skills-only/persona-extension.json': '{}',
    'dist/alpha/stray.go': 'package stray\n',
    'extensions/node-one/build/package/authoring/sdk/ts/scripts/int64-oracle.go': 'package main\n',
    'extensions/node-one/build/output/stray.go': 'package stray\n',
}


def tree(files):
    tmp = tempfile.TemporaryDirectory()
    root = pathlib.Path(tmp.name)
    for name, text in files.items():
        path = root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
    return tmp, str(root)


class LayoutTests(unittest.TestCase):
    def problems(self, files):
        tmp, root = tree(files)
        with tmp:
            return layout.problems(root)

    def test_good_tree(self):
        self.assertEqual(self.problems(GOOD), [])

    def test_modules(self):
        tmp, root = tree(GOOD)
        with tmp:
            self.assertEqual(layout.modules(root), ['pluginkit', 'tools', 'extensions/alpha'])

    def test_root_package_files(self):
        for name in ['go.mod', 'go.sum', 'go.work', 'package.json', 'package-lock.json', 'pnpm-lock.yaml',
                     'yarn.lock', 'node_modules/x/index.js', 'Cargo.toml', 'pyproject.toml', 'requirements.txt',
                     'requirements-dev.txt', 'vendor/modules.txt']:
            with self.subTest(name=name):
                bad = self.problems({**GOOD, name: ''})
                self.assertEqual(len(bad), 1, bad)
                self.assertTrue(bad[0].startswith(name.split('/')[0] + ':'), bad)

    def test_same_names_inside_an_extension_are_fine(self):
        self.assertEqual(self.problems({**GOOD, 'extensions/node-one/package-lock.json': '',
                                        'extensions/py/pyproject.toml': ''}), [])

    def test_go_extension_without_its_module(self):
        files = {**GOOD, 'extensions/beta/main.go': 'package main\n'}
        self.assertEqual(self.problems(files), [
            'extensions/beta: has Go code but no go.mod of its own',
            'extensions/beta: Go code that belongs to no module',
        ])

    def test_module_path_names_the_extension(self):
        files = {**GOOD, 'extensions/alpha/go.mod': 'module example.com/repo\n'}
        self.assertEqual(len(self.problems(files)), 1)

    def test_official_sdk_standalone_oracle(self):
        files = {**GOOD, 'sdk/ts/scripts/int64-oracle.go': 'package main\nfunc main() {}\n'}
        self.assertEqual(self.problems(files), [])
        tmp, root = tree(files)
        with tmp:
            self.assertEqual(layout.modules(root), ['pluginkit', 'tools', 'extensions/alpha'])

    def test_sdk_standalone_rule_does_not_allow_other_go(self):
        for name in ['sdk/ts/scripts/other.go', 'sdk/ts/scripts/nested/main.go',
                     'sdk/ts/src/int64-oracle.go', 'scripts/int64-oracle.go']:
            with self.subTest(name=name):
                files = {**GOOD, 'sdk/ts/scripts/int64-oracle.go': 'package main\n', name: 'package main\n'}
                self.assertEqual(self.problems(files), [
                    str(pathlib.PurePosixPath(name).parent) + ': Go code that belongs to no module'])

    def test_go_outside_every_module(self):
        files = {**GOOD, 'scripts/gen/main.go': 'package main\n'}
        self.assertEqual(self.problems(files), ['scripts/gen: Go code that belongs to no module'])


    def test_compiled_program_in_an_extension(self):
        for magic in [b'\x7fELF\x02\x01\x01', b'\xcf\xfa\xed\xfe\x0c\x00', b'\xca\xfe\xba\xbe\x00']:
            with self.subTest(magic=magic):
                tmp, root = tree(GOOD)
                with tmp:
                    (pathlib.Path(root) / 'extensions/alpha/alpha').write_bytes(magic + b'\x00' * 64)
                    self.assertEqual(layout.problems(root), [
                        'extensions/alpha/alpha: a compiled program; the release builds it from source, '
                        'so it does not go in the repository (go build -o elsewhere, or delete it)'])

    def test_compiled_windows_program_in_an_extension(self):
        # A PE file: "MZ", the offset of its signature at 0x3c, and "PE\0\0" there.
        pe = b'MZ' + b'\x00' * 0x3a + (0x40).to_bytes(4, 'little') + b'PE\x00\x00' + b'\x00' * 64
        tmp, root = tree(GOOD)
        with tmp:
            (pathlib.Path(root) / 'extensions/alpha/alpha.exe').write_bytes(pe)
            self.assertEqual(layout.problems(root), [
                'extensions/alpha/alpha.exe: a compiled program; the release builds it from source, '
                'so it does not go in the repository (go build -o elsewhere, or delete it)'])
        # Text that merely starts with "MZ", or an MZ header whose offset points nowhere, is not a program.
        for data in [b'MZ notes\n', b'MZ', b'MZ' + b'\x00' * 0x3a + (0xffffffff).to_bytes(4, 'little'),
                     b'MZ' + b'\x00' * 0x3a + (0x40).to_bytes(4, 'little') + b'NE\x00\x00']:
            with self.subTest(data=data[:12]):
                tmp, root = tree(GOOD)
                with tmp:
                    (pathlib.Path(root) / 'extensions/alpha/notes.txt').write_bytes(data)
                    self.assertEqual(layout.problems(root), [])

    def test_untracked_program_in_a_checkout_is_fine(self):
        # A local `go build` in a git checkout leaves the program untracked: only what is committed counts.
        tmp, root = tree(GOOD)
        with tmp:
            subprocess.run(['git', 'init', '-q', root], check=True)
            subprocess.run(['git', '-C', root, 'add', '.'], check=True)
            (pathlib.Path(root) / 'extensions/alpha/alpha').write_bytes(b'\x7fELF' + b'\x00' * 64)
            self.assertEqual(layout.problems(root), [])
            subprocess.run(['git', '-C', root, 'add', 'extensions/alpha/alpha'], check=True)
            self.assertEqual(len(layout.problems(root)), 1)
    def test_source_authoring_outputs_do_not_become_go_modules(self):
        files = {**GOOD, 'extensions/source/persona-extension.json': '{"runtime":{"mode":"deno"}}\n',
                 'extensions/source/src/index.ts': '', 'extensions/source/build/package/authoring/sdk/ts/scripts/int64-oracle.go': 'package main\n'}
        self.assertEqual(self.problems(files), [])

    def test_source_code_does_not_exempt_real_go_files(self):
        files = {**GOOD, 'extensions/source/persona-extension.json': '{"runtime":{"mode":"deno"}}\n',
                 'extensions/source/main.go': 'package main\n'}
        self.assertTrue(any('extensions/source' in problem for problem in self.problems(files)))

    def test_module_path_valid_gomod_syntax(self):
        cases = [
            ('utf8_bom', '\ufeffmodule example.com/repo/extensions/alpha\n'),
            ('leading_indent', '  \tmodule example.com/repo/extensions/alpha\n'),
            ('double_quoted', 'module "example.com/repo/extensions/alpha"\n'),
            ('double_quoted_escaped', 'module "example.com/repo/extensions/\\x61lpha"\n'),
            ('backtick_quoted', 'module `example.com/repo/extensions/alpha`\n'),
            ('comment_attached_bare', 'module example.com/repo/extensions/alpha//inline comment\n'),
            ('comment_attached_quoted', 'module "example.com/repo/extensions/alpha"//inline comment\n'),
            ('comment_attached_backtick', 'module `example.com/repo/extensions/alpha`//inline comment\n'),
            ('comment_before_module', '// module example.com/wrong\n\tmodule example.com/repo/extensions/alpha // ok\n'),
            ('block_multiline_bare', 'module (\n\t// leading comment\n\texample.com/repo/extensions/alpha // inline\n)\n'),
            ('block_multiline_quoted', 'module (\n\t"example.com/repo/extensions/alpha"\n)\n'),
            ('block_multiline_backtick', 'module (\n\t`example.com/repo/extensions/alpha`\n)\n'),
            ('block_single_line', 'module ("example.com/repo/extensions/alpha") // ok\n'),
            ('block_closing_on_path_line', 'module (\n\t"example.com/repo/extensions/alpha")\n'),
        ]
        for label, content in cases:
            with self.subTest(label=label):
                files = {**GOOD, 'extensions/alpha/go.mod': content}
                self.assertEqual(self.problems(files), [])

    def test_module_path_fail_closed_on_invalid_or_corrupt_gomod(self):
        tmp, root = tree(GOOD)
        with tmp:
            gomod = pathlib.Path(root) / 'extensions/alpha/go.mod'
            gomod.write_bytes(b'\xff\xfe\x00invalid-utf8\n')
            self.assertIsNone(layout.module_path(str(gomod)))
            bad = layout.problems(root)
            self.assertEqual(len(bad), 1, bad)
            self.assertIn('extensions/alpha/go.mod', bad[0])

        self.assertIsNone(layout.module_path('/nonexistent/path/to/go.mod'))

        invalid_contents = [
            ('unclosed_double_quote', 'module "example.com/repo/extensions/alpha\n'),
            ('unclosed_backtick', 'module `example.com/repo/extensions/alpha\n'),
            ('invalid_escape', 'module "example.com/repo/extensions/\\qalpha"\n'),
            ('empty_quoted', 'module ""\n'),
            ('extra_trailing_token', 'module example.com/repo/extensions/alpha extra\n'),
            ('empty_block', 'module (\n)\n'),
            ('unclosed_block', 'module (\n\texample.com/repo/extensions/alpha\n'),
            ('multiple_block_entries', 'module (\n\texample.com/repo/extensions/alpha\n\texample.com/repo/extensions/beta\n)\n'),
            ('bare_module_keyword', 'module\n'),
        ]
        for label, content in invalid_contents:
            with self.subTest(label=label):
                files = {**GOOD, 'extensions/alpha/go.mod': content}
                bad = self.problems(files)
                self.assertEqual(len(bad), 1, bad)
                self.assertIn('extensions/alpha/go.mod', bad[0])

    def test_compiled_all_macho_and_fat_magics(self):
        magics = [
            ('elf', b'\x7fELF\x02\x01\x01'),
            ('macho64_le', b'\xcf\xfa\xed\xfe\x0c\x00'),
            ('macho32_le', b'\xce\xfa\xed\xfe\x07\x00'),
            ('macho64_be', b'\xfe\xed\xfa\xcf\x00\x00'),
            ('macho32_be', b'\xfe\xed\xfa\xce\x00\x00'),
            ('fat32_be', b'\xca\xfe\xba\xbe\x00\x00'),
            ('fat64_be', b'\xca\xfe\xba\xbf\x00\x00'),
            ('fat32_swapped', b'\xbe\xba\xfe\xca\x00\x00'),
            ('fat64_swapped', b'\xbf\xba\xfe\xca\x00\x00'),
        ]
        for label, magic in magics:
            with self.subTest(label=label):
                tmp, root = tree(GOOD)
                with tmp:
                    (pathlib.Path(root) / 'extensions/alpha/bin-artifact').write_bytes(magic + b'\x00' * 64)
                    bad = layout.problems(root)
                    self.assertEqual(len(bad), 1, bad)
                    self.assertIn('extensions/alpha/bin-artifact: a compiled program', bad[0])

    def test_compiled_rejects_pe_offset_inside_dos_header(self):
        for offset in [0x00, 0x04, 0x20, 0x38, 0x3f]:
            with self.subTest(offset=hex(offset)):
                buf = bytearray(0x80)
                buf[0:2] = b'MZ'
                buf[offset:offset + 4] = b'PE\x00\x00'
                buf[0x3c:0x40] = offset.to_bytes(4, 'little')
                tmp, root = tree(GOOD)
                with tmp:
                    (pathlib.Path(root) / 'extensions/alpha/forged.bin').write_bytes(bytes(buf))
                    self.assertEqual(layout.problems(root), [])

    def test_compiled_does_not_follow_symlinks(self):
        tmp, root = tree(GOOD)
        outside = tempfile.TemporaryDirectory()
        with tmp, outside:
            external_elf = pathlib.Path(outside.name) / 'external-bin'
            external_elf.write_bytes(b'\x7fELF' + b'\x00' * 64)
            ext_dir = pathlib.Path(root) / 'extensions/alpha'
            link_to_elf = ext_dir / 'linked-bin'
            os.symlink(external_elf, link_to_elf)
            dangling = ext_dir / 'dangling-link'
            os.symlink(pathlib.Path(outside.name) / 'missing-target', dangling)
            self.assertFalse(layout.compiled(str(link_to_elf)))
            self.assertFalse(layout.compiled(str(dangling)))
            self.assertEqual(layout.problems(root), [])

    def test_committed_timeout_falls_back_to_walk(self):
        tmp, root = tree(GOOD)
        with tmp:
            (pathlib.Path(root) / '.git').mkdir()
            with mock.patch.object(
                layout.subprocess,
                'run',
                side_effect=subprocess.TimeoutExpired(cmd=['git'], timeout=30),
            ) as mocked:
                files = layout.committed(root, 'extensions')
                mocked.assert_called_once()
                self.assertEqual(mocked.call_args.kwargs.get('timeout'), layout.GIT_LS_FILES_TIMEOUT)
                self.assertIn('extensions/alpha/go.mod', files)


if __name__ == '__main__':
    unittest.main()
