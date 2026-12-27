#!/usr/bin/env python3
"""Pure guard regressions; these do not execute a local standalone rebuild."""
import gzip
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import tarfile
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("source_rebuild", ROOT / "scripts/extensions/source-rebuild.py")
rebuild = importlib.util.module_from_spec(spec)
spec.loader.exec_module(rebuild)


class SourceRebuildTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.extension = self.root / "extensions/example"
        self.extension.mkdir(parents=True)
        self.config = {"version": 1, "bundle": "source-reference/bundle.mjs", "build": "build:source",
                       "output": "build/example.mjs", "archive": "build/example.tar.gz",
                       "extracted_extension": "extensions/example", "extracted_sdk": "sdk/ts"}
        self.tracked = {"extensions/example/package.json", "extensions/example/source-rebuild.json",
                        "extensions/example/source-reference/bundle.mjs", "extensions/example/persona-extension.json"}
        (self.extension / "package.json").write_text(json.dumps({"scripts": {"build:source": "node scripts/build.mjs"}}))
        (self.extension / "persona-extension.json").write_text(json.dumps({"id": "example", "version": "0.1.0"}))
        (self.extension / "source-reference").mkdir()
        (self.extension / "source-reference/bundle.mjs").write_bytes(b'export default { version: "0.1.0" };\n')
        self.write_config()

    def write_config(self):
        (self.extension / "source-rebuild.json").write_text(json.dumps(self.config))

    def test_committed_source_profile_is_selected(self):
        self.assertEqual(rebuild.profiles(self.root, self.tracked), {"example": self.config})

    def test_reference_must_embed_the_manifest_version(self):
        (self.extension / "persona-extension.json").write_text(json.dumps({"id": "example", "version": "0.1.1"}))
        with self.assertRaisesRegex(ValueError, "does not embed the manifest version '0.1.1'"):
            rebuild.profiles(self.root, self.tracked)

    def test_new_source_cannot_omit_registration(self):
        self.tracked.remove("extensions/example/source-rebuild.json")
        with self.assertRaisesRegex(ValueError, "lacks a rebuild profile"):
            rebuild.profiles(self.root, self.tracked)

    def test_reference_cannot_be_an_uncommitted_build(self):
        self.tracked.remove("extensions/example/source-reference/bundle.mjs")
        with self.assertRaisesRegex(ValueError, "must be committed"):
            rebuild.profiles(self.root, self.tracked)
        self.config["bundle"] = "build/example.mjs"
        self.write_config()
        self.tracked.add("extensions/example/build/example.mjs")
        with self.assertRaisesRegex(ValueError, "must be committed"):
            rebuild.profiles(self.root, self.tracked)

    def test_invalid_profile_shape_and_build_fail(self):
        for field, value in (("version", True), ("version", 2), ("build", "test"), ("output", "../outside.mjs")):
            original = self.config[field]
            self.config[field] = value
            self.write_config()
            with self.subTest(field=field, value=value), self.assertRaises(ValueError):
                rebuild.profiles(self.root, self.tracked)
            self.config[field] = original
        self.config["unexpected"] = "ignored"
        self.write_config()
        with self.assertRaises(ValueError):
            rebuild.profiles(self.root, self.tracked)

    def test_reference_is_nonempty_and_bounded(self):
        bundle = self.extension / "source-reference/bundle.mjs"
        for data in (b"", b"x" * (rebuild.MAX_BUNDLE + 1)):
            bundle.write_bytes(data)
            with self.assertRaisesRegex(ValueError, "bundle size"):
                rebuild.profiles(self.root, self.tracked)

    def test_same_size_different_bytes_fail(self):
        actual = self.root / "actual.mjs"
        actual.write_bytes(b"one")
        self.assertEqual(rebuild.compare(b"one", actual, "fixture")["bytes"], 3)
        with self.assertRaisesRegex(ValueError, "byte-for-byte"):
            rebuild.compare(b"two", actual, "fixture")

    def test_paths_reject_escapes_and_symlinks(self):
        for name in ("../outside", "/absolute", "sdk/../outside", "sdk\\outside", "./sdk", "",
                     "sdk//ts", "sdk/", "sdk/\x00ts", "\x00", "sdk/./ts"):
            with self.subTest(name=name), self.assertRaises(ValueError):
                rebuild.contained(self.root, name, required=False)
        (self.root / "linked").symlink_to(self.extension, target_is_directory=True)
        with self.assertRaises(ValueError):
            rebuild.contained(self.root, "linked/package.json")

    def test_profiles_reject_overlapping_and_colliding_paths(self):
        cases = (
            ({"output": "source-reference/bundle.mjs"}, "must differ"),
            ({"output": "source-reference"}, "must differ"),
            ({"extracted_extension": "extensions/example", "extracted_sdk": "extensions/example"}, "overlap"),
            ({"extracted_extension": "extensions/example", "extracted_sdk": "extensions"}, "overlap"),
            ({"extracted_extension": "extensions/example", "extracted_sdk": "extensions/example/sdk"}, "overlap"),
        )
        for overrides, pattern in cases:
            original = dict(self.config)
            self.config.update(overrides)
            self.write_config()
            with self.subTest(overrides=overrides), self.assertRaisesRegex(ValueError, pattern):
                rebuild.profiles(self.root, self.tracked)
            self.config = original
            self.write_config()
        self.config["extracted_sdk"] = "extensions/example-sdk"
        self.write_config()
        self.assertEqual(rebuild.profiles(self.root, self.tracked), {"example": self.config})

    def test_bounded_reads_cap_bytes_in_profiles_and_compare(self):
        oversized = self.root / "oversized.mjs"
        oversized.write_bytes(b"a" * 1024)
        read_sizes = []
        real_open = Path.open

        def spy_open(path_self, mode="r", *args, **kwargs):
            handle = real_open(path_self, mode, *args, **kwargs)
            if path_self == oversized and "b" in mode:
                real_read = handle.read

                def bounded_spy(size=-1):
                    read_sizes.append(size)
                    return real_read(size)

                handle.read = bounded_spy
            return handle

        with patch.object(Path, "open", spy_open):
            with self.assertRaisesRegex(ValueError, "byte-for-byte"):
                rebuild.compare(b"abc", oversized, "fixture")
        self.assertEqual(read_sizes, [4])

        bundle = self.extension / "source-reference/bundle.mjs"
        bundle.write_bytes(b"b" * 1024)
        with patch.object(rebuild, "MAX_BUNDLE", 16):
            with self.assertRaisesRegex(ValueError, "bundle size"):
                rebuild.profiles(self.root, self.tracked)

    def archive(self, entries):
        path = self.root / "authoring.tar.gz"
        with tarfile.open(path, "w:gz", format=tarfile.PAX_FORMAT) as handle:
            for name, kind in entries:
                if "\x00" in name:
                    member = tarfile.TarInfo("placeholder")
                    member.pax_headers = {"path": name}
                else:
                    member = tarfile.TarInfo(name)
                member.type = kind
                if kind == tarfile.REGTYPE:
                    member.size = 3
                    handle.addfile(member, io.BytesIO(b"abc"))
                elif kind == tarfile.DIRTYPE:
                    member.size = 0
                    handle.addfile(member)
                else:
                    member.linkname = "../outside"
                    handle.addfile(member)
        target = self.root / "unpacked"
        target.mkdir()
        return path, target

    def test_archive_extracts_only_regular_contained_inputs(self):
        archive, target = self.archive([
            ("./", tarfile.DIRTYPE),
            ("sdk/", tarfile.DIRTYPE),
            ("./sdk/ts/package.json", tarfile.REGTYPE),
        ])
        rebuild.extract(archive, target)
        self.assertEqual((target / "sdk/ts/package.json").read_bytes(), b"abc")

    def test_archive_rejects_escape(self):
        archive, target = self.archive([("../outside", tarfile.REGTYPE)])
        with self.assertRaises(ValueError):
            rebuild.extract(archive, target)
        self.assertFalse((self.root.parent / "outside").exists())

    def test_archive_rejects_links_and_devices(self):
        for kind in (tarfile.SYMTYPE, tarfile.LNKTYPE, tarfile.CHRTYPE, tarfile.FIFOTYPE):
            archive, target = self.archive([("link", kind)])
            with self.subTest(kind=kind), self.assertRaises(ValueError):
                rebuild.extract(archive, target)
            target.rmdir()

    def test_archive_rejects_duplicate_files(self):
        archive, target = self.archive([("same", tarfile.REGTYPE), ("same", tarfile.REGTYPE)])
        with self.assertRaisesRegex(ValueError, "duplicate"):
            rebuild.extract(archive, target)

    def test_archive_rejects_double_slash_dot_slash_and_nul_members(self):
        cases = (
            ([("pkg/item.txt", tarfile.REGTYPE), ("pkg//item.txt", tarfile.REGTYPE)], "not contained"),
            ([("pkg/item.txt", tarfile.REGTYPE), ("./pkg/item.txt", tarfile.REGTYPE)], "duplicate"),
            ([("./pkg/item.txt", tarfile.REGTYPE), ("././pkg/item.txt", tarfile.REGTYPE)], "duplicate"),
            ([("pkg/bad\x00item.txt", tarfile.REGTYPE)], "invalid contained path"),
            ([("/", tarfile.DIRTYPE)], "invalid contained path"),
            ([("/abs", tarfile.DIRTYPE)], "not contained"),
            ([(".//pkg", tarfile.DIRTYPE)], "not contained"),
            ([("pkg/item.txt/", tarfile.REGTYPE)], "not contained"),
        )
        for entries, pattern in cases:
            with self.subTest(entries=entries):
                archive, target = self.archive(entries)
                try:
                    with self.assertRaisesRegex(ValueError, pattern):
                        rebuild.extract(archive, target)
                finally:
                    shutil.rmtree(target)

    def test_archive_rejects_file_dir_and_ancestor_conflicts(self):
        cases = (
            [("alpha/entry", tarfile.REGTYPE), ("alpha/entry/", tarfile.DIRTYPE)],
            [("alpha/entry/", tarfile.DIRTYPE), ("alpha/entry", tarfile.REGTYPE)],
            [("alpha/entry", tarfile.REGTYPE), ("alpha/entry/nested.txt", tarfile.REGTYPE)],
            [("alpha/entry", tarfile.REGTYPE), ("alpha/entry/nested/", tarfile.DIRTYPE)],
            [("alpha/entry/nested.txt", tarfile.REGTYPE), ("alpha/entry", tarfile.REGTYPE)],
        )
        for entries in cases:
            with self.subTest(entries=entries):
                archive, target = self.archive(entries)
                try:
                    with self.assertRaisesRegex(ValueError, "conflicting"):
                        rebuild.extract(archive, target)
                finally:
                    shutil.rmtree(target)

    def test_archive_rejects_oversized_extraction_and_stream_size_mismatch(self):
        class FakeArchive:
            def __init__(self, members):
                self._members = members

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

            def __iter__(self):
                return iter(item[0] for item in self._members)

            def extractfile(self, member):
                for item_member, stream in self._members:
                    if item_member is member:
                        return stream
                return None

        # 1. Stream yields more bytes than total MAX_ARCHIVE_BYTES even when header size is small.
        target = self.root / "unpacked-bomb"
        target.mkdir()
        bomb_member = tarfile.TarInfo("pkg/bomb.bin")
        bomb_member.type = tarfile.REGTYPE
        bomb_member.size = 16
        bomb_stream = io.BytesIO(b"z" * 128)
        with patch.object(rebuild, "MAX_ARCHIVE_BYTES", 32), \
             patch.object(rebuild.tarfile, "open", return_value=FakeArchive([(bomb_member, bomb_stream)])):
            with self.assertRaisesRegex(ValueError, "byte bound"):
                rebuild.extract(self.root / "unused.tar.gz", target)
        self.assertTrue(bomb_stream.closed)
        self.assertFalse((target / "pkg/bomb.bin").exists())

        # 2. Stream yields more bytes than forged member.size within global bound.
        over_member = tarfile.TarInfo("pkg/over.bin")
        over_member.type = tarfile.REGTYPE
        over_member.size = 4
        over_stream = io.BytesIO(b"abcdefgh")
        with patch.object(rebuild.tarfile, "open", return_value=FakeArchive([(over_member, over_stream)])):
            with self.assertRaisesRegex(ValueError, "size mismatch"):
                rebuild.extract(self.root / "unused.tar.gz", target)
        self.assertTrue(over_stream.closed)
        self.assertFalse((target / "pkg/over.bin").exists())

        # 3. Truncated stream yields fewer bytes than member.size (both mocked and real gzip-tar).
        short_member = tarfile.TarInfo("pkg/short.bin")
        short_member.type = tarfile.REGTYPE
        short_member.size = 20
        short_stream = io.BytesIO(b"short")
        with patch.object(rebuild.tarfile, "open", return_value=FakeArchive([(short_member, short_stream)])):
            with self.assertRaisesRegex(ValueError, "size mismatch"):
                rebuild.extract(self.root / "unused.tar.gz", target)
        self.assertTrue(short_stream.closed)
        self.assertFalse((target / "pkg/short.bin").exists())

        raw_tar = io.BytesIO()
        with tarfile.open(fileobj=raw_tar, mode="w") as raw_handle:
            trunc_info = tarfile.TarInfo("pkg/trunc.bin")
            trunc_info.size = 100
            raw_handle.addfile(trunc_info, io.BytesIO(b"x" * 100))
        truncated_gz = self.root / "truncated.tar.gz"
        with gzip.open(truncated_gz, "wb") as gz_out:
            # Keep full 512-byte header and only 10 bytes of payload.
            gz_out.write(raw_tar.getvalue()[:522])
        with self.assertRaises((ValueError, tarfile.TarError)):
            rebuild.extract(truncated_gz, target)
        self.assertFalse((target / "pkg/trunc.bin").exists())

        # 4. Unreadable member (extractfile returns None).
        none_member = tarfile.TarInfo("pkg/unreadable.bin")
        none_member.type = tarfile.REGTYPE
        none_member.size = 4
        with patch.object(rebuild.tarfile, "open", return_value=FakeArchive([(none_member, None)])):
            with self.assertRaisesRegex(ValueError, "unreadable"):
                rebuild.extract(self.root / "unused.tar.gz", target)

        # 5. Real >64 MiB gzip archive bomb fails closed on byte bound.
        big_gz = self.root / "oversized-real.tar.gz"
        half_plus = (32 << 20) + 1
        with tarfile.open(big_gz, "w:gz", compresslevel=1) as big_handle:
            for part_name in ("pkg/part-alpha.bin", "pkg/part-beta.bin"):
                info = tarfile.TarInfo(part_name)
                info.size = half_plus
                big_handle.addfile(info, io.BytesIO(b"\x00" * half_plus))
        real_target = self.root / "unpacked-real-bomb"
        real_target.mkdir()
        with self.assertRaisesRegex(ValueError, "byte bound"):
            rebuild.extract(big_gz, real_target)

    def test_local_and_self_hosted_rebuilds_are_refused_before_build(self):
        for action, environment in (("false", "github-hosted"), ("true", "self-hosted")):
            with patch.dict(os.environ, {"GITHUB_ACTIONS": action, "RUNNER_ENVIRONMENT": environment}):
                with patch.object(rebuild, "build") as build:
                    with self.assertRaisesRegex(ValueError, "fresh GitHub-hosted"):
                        rebuild.rebuild(self.root, "example", self.config, self.tracked, self.root)
                    build.assert_not_called()

    def test_source_assets_survive_both_archive_roots(self):
        source = {"id": "example", "version": "0.1.0", "icon": "assets/icon.svg"}
        (self.extension / "persona-extension.json").write_text(json.dumps(source))
        (self.extension / "assets").mkdir()
        unpacked = self.root / "unpacked"
        authoring = unpacked / self.config["extracted_extension"]
        for name, data in (("icon.svg", b"synthetic vector"), ("LICENSE", b"synthetic license"), ("icon-source.svg", b"synthetic original")):
            (self.extension / "assets" / name).write_bytes(data)
            for package_root in (unpacked, authoring):
                (package_root / "assets").mkdir(parents=True, exist_ok=True)
                (package_root / "assets" / name).write_bytes(data)
        rebuild.check_source_assets(self.root, "example", unpacked, self.config)
        for package_root in (unpacked, authoring):
            icon = package_root / "assets/icon.svg"
            icon.write_bytes(b"changed bytes")
            with self.assertRaisesRegex(ValueError, "assets differ"):
                rebuild.check_source_assets(self.root, "example", unpacked, self.config)
            icon.write_bytes(b"synthetic vector")
            icon.unlink()
            with self.assertRaisesRegex(ValueError, "missing"):
                rebuild.check_source_assets(self.root, "example", unpacked, self.config)
            icon.write_bytes(b"synthetic vector")

    def test_check_source_assets_and_rebuild_reject_extracted_symlinks(self):
        source = {"id": "example", "version": "0.1.0", "icon": "assets/icon.svg"}
        (self.extension / "persona-extension.json").write_text(json.dumps(source))
        (self.extension / "assets").mkdir()
        (self.extension / "assets/icon.svg").write_bytes(b"synthetic vector")

        unpacked_ext_link = self.root / "unpacked-ext-link"
        (unpacked_ext_link / "assets").mkdir(parents=True)
        (unpacked_ext_link / "assets/icon.svg").write_bytes(b"synthetic vector")
        (unpacked_ext_link / "extensions").mkdir()
        (unpacked_ext_link / "extensions/example").symlink_to(self.extension, target_is_directory=True)
        with self.assertRaisesRegex(ValueError, "symlinks are forbidden"):
            rebuild.check_source_assets(self.root, "example", unpacked_ext_link, self.config)

        unpacked_sdk_link = self.root / "unpacked-sdk-link"
        (unpacked_sdk_link / "assets").mkdir(parents=True)
        (unpacked_sdk_link / "assets/icon.svg").write_bytes(b"synthetic vector")
        (unpacked_sdk_link / "extensions/example/assets").mkdir(parents=True)
        (unpacked_sdk_link / "extensions/example/assets/icon.svg").write_bytes(b"synthetic vector")
        (unpacked_sdk_link / "sdk").mkdir()
        (unpacked_sdk_link / "sdk/ts").symlink_to(self.extension, target_is_directory=True)
        with self.assertRaisesRegex(ValueError, "symlinks are forbidden"):
            rebuild.check_source_assets(self.root, "example", unpacked_sdk_link, self.config)

        # Also verify rebuild() rejects a symlinked extracted_extension before the second build.
        (self.extension / "persona-extension.json").write_text(json.dumps({"id": "example", "version": "0.1.0"}))
        (self.root / "sdk/ts").mkdir(parents=True)
        (self.root / "sdk/ts/package.json").write_text("{}")
        self.tracked.add("sdk/ts/package.json")

        def fake_build(extension_dir, sdk_dir, script, workspace):
            (extension_dir / "build").mkdir(parents=True, exist_ok=True)
            (extension_dir / "build/example.mjs").write_bytes(b'export default { version: "0.1.0" };\n')
            (extension_dir / "build/example.tar.gz").write_bytes(b"placeholder")

        def fake_extract(archive_path, destination):
            (destination / "extensions").mkdir(parents=True, exist_ok=True)
            (destination / "extensions/example").symlink_to(self.extension, target_is_directory=True)

        workspace_parent = self.root / "rebuild-run"
        workspace_parent.mkdir()
        with patch.dict(os.environ, {"GITHUB_ACTIONS": "true", "RUNNER_ENVIRONMENT": "github-hosted"}), \
             patch.object(rebuild, "build", side_effect=fake_build) as mock_build, \
             patch.object(rebuild, "extract", side_effect=fake_extract):
            with self.assertRaisesRegex(ValueError, "symlinks are forbidden"):
                rebuild.rebuild(self.root, "example", self.config, self.tracked, workspace_parent)
            self.assertEqual(mock_build.call_count, 1)

    def test_monorepo_ci_keeps_source_rebuild_guards(self):
        workflow = (ROOT / ".github/workflows/extensions-ci.yml").read_text()
        self.assertIn("      - 'scripts/extensions/**'", workflow)
        guards = workflow.split("  guards:\n", 1)[1].split("  test-extension:\n", 1)[0]
        self.assertIn("python3 -I scripts/extensions/source-rebuild.py plan", guards)
        self.assertNotIn("scripts/source-rebuild.py", guards)
        self.assertNotIn("continue-on-error", guards)
        pipeline = (ROOT / "scripts/extensions/ci.sh").read_text()
        self.assertIn("python3 -I scripts/extensions/test-source-rebuild.py", pipeline)
        self.assertIn("python3 -I scripts/extensions/source-rebuild.py plan", pipeline)
        self.assertIn("go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12", pipeline)
        self.assertIn(".github/workflows/extensions-ci.yml", pipeline)
        self.assertIn(".github/workflows/extensions-publish.yml", pipeline)
        self.assertNotIn("scripts/test-source-rebuild.py", pipeline)


if __name__ == "__main__":
    unittest.main()
