#!/usr/bin/env python3
"""Tests for the local Markdown link checker: python3 -I scripts/test-docs.py."""
import contextlib
import importlib.util
import io
import pathlib
import subprocess
import tempfile
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location('check_docs', pathlib.Path(__file__).with_name('check-docs.py'))
docs = importlib.util.module_from_spec(spec)
spec.loader.exec_module(docs)


class LinkTests(unittest.TestCase):
    def check_files(self, files, only=None):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            for name, text in files.items():
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                if isinstance(text, bytes):
                    path.write_bytes(text)
                else:
                    path.write_text(text)
            paths = only if only is not None else [path for path in files if path.endswith('.md')]
            return docs.check(root, paths)

    def test_relative_directory_fragment_and_external(self):
        errors, count = self.check_files({
            'README.md': '[guide](docs/guide.md#setup) [directory](docs/) [site](https://example.com/missing) [mail](mailto:me@example.com)',
            'docs/guide.md': '# Guide\n## Setup\n[home](../README.md) [root](/README.md)',
        })
        self.assertEqual(errors, [])
        self.assertEqual(count, 4)

    def test_missing_file_heading_and_repository_escape(self):
        errors, _ = self.check_files({'README.md': '[file](missing.md) [heading](#absent) [escape](../outside.md)'})
        self.assertEqual(len(errors), 3)
        self.assertIn('missing target', errors[0])
        self.assertIn('missing heading', errors[1])
        self.assertIn('leaves repository', errors[2])

    def test_fenced_code_and_duplicate_headings(self):
        errors, count = self.check_files({'README.md': '# Title\n## Setup\n## Setup\n[again](#setup-1)\n```md\n[not a link](missing.md)\n## Hidden\n```\n'})
        self.assertEqual(errors, [])
        self.assertEqual(count, 1)
        self.assertNotIn('hidden', docs.anchors('~~~\n## Hidden\n~~~~\n'))

    def test_reference_and_collapsed_links(self):
        errors, count = self.check_files({'README.md': '# Home\n[home][root] [root][]\n[root]: #home\n'})
        self.assertEqual(errors, [])
        self.assertEqual(count, 1)
        errors, _ = self.check_files({'README.md': '[missing][unknown]'})
        self.assertIn('undefined reference', errors[0])

    def test_encoded_path_angle_target_and_unicode_heading(self):
        errors, count = self.check_files({
            'README.md': '[space](a%20b.md#setup) [angle](<a b.md#setup>) [unicode](#中文)\n## 中文\n',
            'a b.md': '## Setup\n',
        })
        self.assertEqual(errors, [])
        self.assertEqual(count, 3)

    def test_inline_code_is_not_a_link(self):
        errors, count = self.check_files({'README.md': '`^[a-z0-9][a-z0-9_-]{0,31}$` and `[example](missing.md)`'})
        self.assertEqual(errors, [])
        self.assertEqual(count, 0)

    def test_line_numbers_after_code_fences(self):
        errors, _ = self.check_files({'README.md': '```\nignored\n```\n[missing](missing.md)\n'})
        self.assertTrue(errors[0].startswith('README.md:4:'))

    def test_malformed_ipv6_and_invalid_port_links_are_reported(self):
        errors, count = self.check_files({
            'README.md': (
                '[bracket](http://[::1) [extra](http://[::1]]) '
                '[port-range](http://example.com:99999/) '
                '[port-text](http://example.com:notaport/) '
                '[good](https://example.com/ok)'
            ),
        })
        self.assertEqual(count, 0)
        self.assertEqual(len(errors), 4)
        self.assertTrue(all('invalid link URL' in error for error in errors))
        self.assertTrue(any('[::1' in error and 'Invalid IPv6' in error for error in errors))
        self.assertTrue(any('[::1]]' in error for error in errors))
        self.assertTrue(any('99999' in error and 'Port out of range' in error for error in errors))
        self.assertTrue(any('notaport' in error and 'port' in error.lower() for error in errors))

    def test_percent_encoded_nul_and_control_targets_are_rejected(self):
        errors, count = self.check_files({
            'README.md': '[encoded](evil%00.md) [literal](<dir\tname.md>)',
        })
        self.assertEqual(count, 2)
        self.assertEqual(len(errors), 2)
        self.assertTrue(all('control character' in error for error in errors))
        self.assertTrue(any('evil%00.md' in error for error in errors))
        self.assertTrue(any('dir\tname.md' in error for error in errors))

    def test_directory_named_as_markdown_with_fragment_is_reported(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            (root / 'section-dir.md').mkdir()
            (root / 'README.md').write_text('[jump](section-dir.md#heading)\n')
            errors, count = docs.check(root, ['README.md'])
        self.assertEqual(count, 1)
        self.assertEqual(len(errors), 1)
        self.assertIn('not a regular Markdown file', errors[0])
        self.assertIn('section-dir.md#heading', errors[0])

    def test_directory_without_fragment_is_still_allowed(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            (root / 'docs').mkdir()
            (root / 'README.md').write_text('[folder](docs/)\n')
            errors, count = docs.check(root, ['README.md'])
        self.assertEqual(errors, [])
        self.assertEqual(count, 1)

    def test_non_utf8_source_is_reported_and_other_files_still_checked(self):
        errors, count = self.check_files({
            'broken.md': b'[ok](present.md)\n\xff\xfe invalid bytes\n',
            'continues.md': '[gone](missing-target.md)\n',
        })
        self.assertEqual(count, 1)
        self.assertEqual(len(errors), 2)
        self.assertTrue(any('cannot read Markdown source' in error and 'broken.md' in error
                            for error in errors))
        self.assertTrue(any('missing target' in error and 'missing-target.md' in error
                            for error in errors))

    def test_non_utf8_target_is_reported_without_crash(self):
        errors, count = self.check_files({
            'README.md': '[bad](broken-target.md#heading) [gone](gone.md) [ok](present.md#heading)\n',
            'broken-target.md': b'# Heading\n\xff\xfe\n',
            'present.md': '# Heading\n',
        }, only=['README.md'])
        self.assertEqual(count, 3)
        self.assertEqual(len(errors), 2)
        self.assertTrue(any('cannot read Markdown target' in error
                            and 'broken-target.md#heading' in error for error in errors))
        self.assertTrue(any('missing target' in error and 'gone.md' in error for error in errors))

    def test_anchors_are_parsed_once_per_resolved_target(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            (root / 'guide.md').write_text('# Setup\n')
            (root / 'README.md').write_text('[first](guide.md#setup) [second](guide.md#setup)\n')
            with mock.patch.object(docs, 'anchors', wraps=docs.anchors) as spy:
                errors, count = docs.check(root, ['README.md'])
        self.assertEqual(errors, [])
        self.assertEqual(count, 2)
        self.assertEqual(spy.call_count, 1)


class MainGitTests(unittest.TestCase):
    def run_main_with_git_error(self, exc):
        stderr = io.StringIO()
        with mock.patch.object(docs.subprocess, 'check_output', side_effect=exc), \
                contextlib.redirect_stderr(stderr):
            result = docs.main()
        self.assertNotEqual(result, 0)
        message = stderr.getvalue()
        self.assertIn('git', message.lower())
        return message

    def test_git_timeout_returns_nonzero_with_clear_error(self):
        message = self.run_main_with_git_error(
            subprocess.TimeoutExpired(cmd='git', timeout=60))
        self.assertIn('cannot list Markdown files', message)

    def test_missing_git_binary_returns_nonzero_with_clear_error(self):
        message = self.run_main_with_git_error(FileNotFoundError('git not found'))
        self.assertIn('cannot list Markdown files', message)


if __name__ == '__main__':
    unittest.main()
