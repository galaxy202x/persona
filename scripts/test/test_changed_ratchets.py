"""Regression tests for scripts/ci/changed_ratchets.py baseline parsing.

The merge-time parser for ``internal_temp_size.txt`` must read the same rows as the
Go archguard guard: ``listLine`` (server/internal/archguard/archguard_test.go) cuts
each line at its first ``#``, so an inline comment after a size row is ignored.
Without that cut the Python parser counted the comment tokens as fields and refused
a baseline the Go guard accepts (ma-review finding on PR #34382).

The partial-clone tests below cover the one batch fetch ``Repository._cat`` does
before reading blobs a blob:none checkout is missing (#45298).
"""
from pathlib import Path
import os
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts" / "ci"))

import changed_ratchets  # noqa: E402

TEMP_SIZE = changed_ratchets.INTERNAL_TEMP_SIZE


class InternalTempSizeInlineCommentTests(unittest.TestCase):
    def test_inline_comment_after_a_row_is_stripped(self):
        text = "lark internal/modules/lark 126 51466  # frozen production cap\n"
        self.assertEqual(
            changed_ratchets.internal_temp_size_counts(text),
            {"lark": {"files": 126, "lines": 51466}})

    def test_inline_comment_is_equivalent_to_the_row_without_it(self):
        row = "voice internal/modules/voice 72 32404"
        self.assertEqual(
            changed_ratchets.internal_temp_size_counts(row + " # moved out in 2026-12\n"),
            changed_ratchets.internal_temp_size_counts(row + "\n"))

    def test_comment_attached_to_the_last_field_is_cut_at_first_hash(self):
        # Go's listLine finds the first '#' anywhere, even without surrounding spaces.
        self.assertEqual(
            changed_ratchets.internal_temp_size_counts(
                "recording internal/modules/recording 70 25369#note\n"),
            {"recording": {"files": 70, "lines": 25369}})

    def test_full_line_comments_and_blank_lines_remain_ignored(self):
        text = ("# Production size caps.\n"
                "\n"
                "  # an indented full-line comment\n"
                "lark internal/modules/lark 126 51466\n")
        self.assertEqual(
            changed_ratchets.internal_temp_size_counts(text),
            {"lark": {"files": 126, "lines": 51466}})

    def test_baseline_counts_dispatch_reads_inline_comments(self):
        data = ("lark internal/modules/lark 126 51466 # cap\n"
                "voice internal/modules/voice 72 32404\n").encode("utf-8")
        self.assertEqual(
            changed_ratchets.baseline_counts(TEMP_SIZE, data),
            {"lark": {"files": 126, "lines": 51466},
             "voice": {"files": 72, "lines": 32404}})

    def test_a_malformed_row_with_a_comment_still_raises(self):
        # Stripping the comment must not hide a genuinely short row.
        with self.assertRaises(ValueError):
            changed_ratchets.internal_temp_size_counts(
                "lark internal/modules/lark 126 # missing the line count\n")


def _git(root, *args, input=None, env=None):
    return subprocess.run(["git", "-C", str(root), *args], input=input, capture_output=True,
                          check=True, timeout=60, env=env)


class PartialClonePrefetchTests(unittest.TestCase):
    """A blob:none clone with many missing package files fetches them once, before cat-file (#45298).

    The remote is a local file:// repository with filter and SHA-in-want enabled, so the test never
    touches the network. ``GIT_NO_LAZY_FETCH=1`` makes the old per-blob promisor fetch fail loudly
    while the explicit batch fetch the fix performs still succeeds.
    """

    FILE_COUNT = changed_ratchets.CAT_FILE_CHUNK + 100

    def setUp(self):
        # Without this, the old per-blob ``cat-file`` promisor fetch would succeed over file:// and the
        # regression would not fail when the batch fetch is removed. The explicit fetch the fix performs
        # still works with lazy fetch disabled.
        env_patch = mock.patch.dict(os.environ, {"GIT_NO_LAZY_FETCH": "1"})
        env_patch.start()
        self.addCleanup(env_patch.stop)
        self.temp = tempfile.TemporaryDirectory(prefix="changed-ratchets-partial-")
        self.addCleanup(self.temp.cleanup)
        base = Path(self.temp.name)
        remote = base / "remote.git"
        seed = base / "seed"
        self.clone = base / "partial"
        _git(base, "init", "-q", "--bare", "-b", "main", str(remote))
        _git(remote, "config", "uploadpack.allowFilter", "true")
        _git(remote, "config", "uploadpack.allowAnySHA1InWant", "true")
        _git(base, "init", "-q", "-b", "main", str(seed))
        _git(seed, "config", "user.email", "t@example.com")
        _git(seed, "config", "user.name", "t")
        package = seed / "server" / "internal" / "assistant"
        package.mkdir(parents=True)
        for index in range(self.FILE_COUNT):
            (package / f"file{index}.go").write_text(
                f"package assistant\n// fixture file {index}\n")
        _git(seed, "add", "-A")
        _git(seed, "commit", "-q", "-m", "init")
        _git(seed, "remote", "add", "origin", str(remote))
        _git(seed, "push", "-q", "origin", "main")
        _git(base, "clone", "-q", "--filter=blob:none", "--no-checkout",
             "file://" + str(remote), str(self.clone))
        self.oids = self._package_oids()

    def _package_oids(self):
        out = _git(self.clone, "ls-tree", "-r", "-z", "HEAD",
                   "--", "server/internal/assistant").stdout
        oids = []
        for record in out.split(b"\0"):
            if not record:
                continue
            meta, _path = record.split(b"\t", 1)
            fields = meta.split(b" ")
            if fields[1] == b"blob":
                oids.append(fields[2].decode("ascii"))
        return oids

    def _repo(self):
        return changed_ratchets.Repository(self.clone)

    def _run_with_calls(self, repo):
        calls = []
        original = repo.run

        def counting(args, data=None, env=None):
            calls.append((list(args), data))
            return original(args, data=data, env=env)

        with mock.patch.object(repo, "run", side_effect=counting):
            contents = repo._cat(self.oids)
        return contents, calls

    def test_many_missing_blobs_are_fetched_in_one_batch(self):
        # Prove the clone starts without the package blobs; the fix is what brings them.
        listed = _git(self.clone, "cat-file", "--batch-all-objects", "--batch-check").stdout
        local = {line.split(b" ", 1)[0].decode() for line in listed.splitlines()}
        self.assertFalse(set(self.oids) & local)

        repo = self._repo()
        contents, calls = self._run_with_calls(repo)

        fetch_calls = [data for args, data in calls if args[:2] == ["-c", "fetch.negotiationAlgorithm=noop"]]
        cat_calls = [data for args, data in calls if args[:2] == ["cat-file", "--batch"]]
        self.assertEqual(len(fetch_calls), 1)
        # The whole batch is fetched before the CAT_FILE_CHUNK-sized cat-file calls, not once per chunk.
        self.assertGreater(len(cat_calls), 1)
        self.assertEqual(fetch_calls[0], ("\n".join(self.oids) + "\n").encode("ascii"))
        self.assertEqual(len(contents), self.FILE_COUNT)
        first = self.oids[0]
        expected = _git(self.clone, "show", f"HEAD:server/internal/assistant/file0.go").stdout
        self.assertEqual(contents[first], expected)

    def test_a_second_read_needs_no_second_fetch(self):
        repo = self._repo()
        self._run_with_calls(repo)
        contents, calls = self._run_with_calls(repo)
        fetch_calls = [item for args, item in calls if args[:2] == ["-c", "fetch.negotiationAlgorithm=noop"]]
        self.assertEqual(fetch_calls, [])
        self.assertEqual(len(contents), self.FILE_COUNT)

    def test_a_full_clone_does_not_fetch(self):
        full = self.temp.name + "/full"
        _git(self.temp.name, "clone", "-q", str(self.temp.name + "/remote.git"), full)
        repo = changed_ratchets.Repository(full)
        self.assertIsNone(repo.promisor_remote())
        calls = []
        original = repo.run

        def counting(args, data=None, env=None):
            calls.append(list(args[:2]))
            return original(args, data=data, env=env)

        with mock.patch.object(repo, "run", side_effect=counting):
            contents = repo._cat(self.oids)
        self.assertEqual(len(contents), self.FILE_COUNT)
        self.assertFalse(any(args[:1] == ["-c"] or args[:1] == ["fetch"] for args in calls))

    def test_a_fetch_failure_is_reported_as_check_error(self):
        _git(self.clone, "remote", "set-url", "origin",
             str(self.temp.name) + "/does-not-exist.git")
        repo = self._repo()
        with self.assertRaises(changed_ratchets.CheckError):
            repo._cat(self.oids)


if __name__ == "__main__":
    unittest.main()
